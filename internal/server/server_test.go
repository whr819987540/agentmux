package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/pty"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
	"github.com/whr-pc/agentmux/internal/webui"
)

type mockTmux struct {
	mu       sync.Mutex
	nextID   int
	sessions []tmux.Session
	panes    []tmux.Pane
	captures map[string]string

	newCalls      []tmux.NewSessionOpts
	renameCalls   [][2]string
	killCalls     []string
	sendLiteral   [][2]string
}

func newMockTmux() *mockTmux {
	return &mockTmux{
		nextID:   200,
		captures: make(map[string]string),
	}
}

func (m *mockTmux) Bin() string    { return "tmux" }
func (m *mockTmux) Socket() string { return "" }

func (m *mockTmux) ListSessions(_ context.Context) ([]tmux.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]tmux.Session(nil), m.sessions...), nil
}

func (m *mockTmux) ListPanes(_ context.Context) ([]tmux.Pane, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]tmux.Pane(nil), m.panes...), nil
}

func (m *mockTmux) NewSession(_ context.Context, opts tmux.NewSessionOpts) (tmux.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	id := fmt.Sprintf("$%d", m.nextID)
	paneID := fmt.Sprintf("%%%d", m.nextID+100)
	s := tmux.Session{
		ID:         id,
		Name:       opts.Name,
		CreatedAt:  1700000000 + int64(m.nextID),
		ActivityAt: 1700000000 + int64(m.nextID),
		CCProject:  opts.CCProject,
		NameOrigin: opts.NameOrigin,
	}
	m.sessions = append(m.sessions, s)
	m.panes = append(m.panes, tmux.Pane{
		SessionID:    id,
		WindowID:     "@1",
		WindowActive: true,
		PaneID:       paneID,
		PaneActive:   true,
		Command:      "zsh",
		PID:          0,
		CWD:          opts.CWD,
	})
	m.captures[paneID] = "❯ "
	m.newCalls = append(m.newCalls, opts)
	return s, nil
}

func (m *mockTmux) RenameSession(_ context.Context, tmuxID, newName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renameCalls = append(m.renameCalls, [2]string{tmuxID, newName})
	for i := range m.sessions {
		if m.sessions[i].ID == tmuxID {
			m.sessions[i].Name = newName
		}
	}
	return nil
}

func (m *mockTmux) KillSession(_ context.Context, tmuxID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.killCalls = append(m.killCalls, tmuxID)
	kept := m.sessions[:0]
	for _, s := range m.sessions {
		if s.ID != tmuxID {
			kept = append(kept, s)
		}
	}
	m.sessions = kept
	return nil
}

func (m *mockTmux) SendKeysLiteral(_ context.Context, target, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sendLiteral = append(m.sendLiteral, [2]string{target, text})
	return nil
}

func (m *mockTmux) SendKeys(_ context.Context, _ string, _ ...string) error { return nil }

func (m *mockTmux) CapturePane(_ context.Context, paneID string, _ int) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.captures[paneID], nil
}

func (m *mockTmux) SetOption(_ context.Context, tmuxID, key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.sessions {
		if m.sessions[i].ID == tmuxID {
			switch key {
			case tmux.OptionCCProject:
				m.sessions[i].CCProject = value
			case tmux.OptionNameOrigin:
				m.sessions[i].NameOrigin = value
			}
		}
	}
	return nil
}

type mockAV struct {
	mu            sync.Mutex
	sessions      map[string]agentsview.Session
	continuations []agentsview.Continuation
	putErr        error
	putCalls      [][2]string
	delCalls      []string
}

func newMockAV() *mockAV {
	return &mockAV{
		sessions: make(map[string]agentsview.Session),
	}
}

func (m *mockAV) InvalidateCache() {}

func (m *mockAV) GetSessionsByIDs(_ context.Context, ids []string) ([]agentsview.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []agentsview.Session
	for _, id := range ids {
		if s, ok := m.sessions[id]; ok {
			out = append(out, s)
		}
	}
	return out, nil
}

func (m *mockAV) GetSession(_ context.Context, id string) (*agentsview.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		cp := s
		return &cp, nil
	}
	return nil, &agentsview.APIError{StatusCode: 404, Message: "not found"}
}

func (m *mockAV) GetContinuations(_ context.Context) ([]agentsview.Continuation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]agentsview.Continuation(nil), m.continuations...), nil
}

func (m *mockAV) PutContinuation(_ context.Context, sessionID, previousSessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putCalls = append(m.putCalls, [2]string{sessionID, previousSessionID})
	if m.putErr != nil {
		return m.putErr
	}
	return nil
}

func (m *mockAV) DeleteContinuation(_ context.Context, sessionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delCalls = append(m.delCalls, sessionID)
	return nil
}

type stubPTYSession struct {
	readCh  chan []byte
	closeCh chan struct{}
	once    sync.Once
}

func newStubPTYSession() *stubPTYSession {
	return &stubPTYSession{
		readCh:  make(chan []byte, 4),
		closeCh: make(chan struct{}),
	}
}

func (s *stubPTYSession) Read(p []byte) (int, error) {
	select {
	case b, ok := <-s.readCh:
		if !ok {
			return 0, io.EOF
		}
		return copy(p, b), nil
	case <-s.closeCh:
		return 0, io.EOF
	}
}
func (s *stubPTYSession) Write(p []byte) (int, error) { return len(p), nil }
func (s *stubPTYSession) Resize(_, _ uint16) error    { return nil }
func (s *stubPTYSession) Close() error {
	s.once.Do(func() { close(s.closeCh) })
	return nil
}
func (s *stubPTYSession) Wait() error      { return nil }
func (s *stubPTYSession) Terminate() error { return s.Close() }

type testEnv struct {
	srv      *Server
	handler  http.Handler
	st       *store.Store
	tmux     *mockTmux
	av       *mockAV
	sm       *state.Machine
	dataDir  string
	token    string
	ptyStub  *stubPTYSession
}

func setupTestEnv(t *testing.T) *testEnv {
	t.Helper()
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mt := newMockTmux()
	mt.sessions = []tmux.Session{
		{ID: "$10", Name: "agentmux-1", CreatedAt: 1700000010, ActivityAt: 1700000010, CCProject: "agentmux"},
	}
	mt.panes = []tmux.Pane{
		{SessionID: "$10", WindowID: "@1", WindowActive: true, PaneID: "%10", PaneActive: true, Command: "zsh", CWD: "/tmp/proj"},
	}

	av := newMockAV()
	reg := provider.NewRegistry(
		provider.NewAGYProvider(provider.AGYOptions{MainDir: tmpDir, ProfilesDir: tmpDir, BinDir: tmpDir, ProcRoot: tmpDir}),
		provider.NewClaudeProvider(tmpDir),
	)
	proj := &config.ProjectRegistry{
		Projects: []config.ProjectInfo{
			{Name: "agentmux", Path: "/tmp/proj", ExpandedPath: "/tmp/proj", Color: "#1565C0"},
		},
		ByName: map[string]config.ProjectInfo{
			"agentmux": {Name: "agentmux", Path: "/tmp/proj", ExpandedPath: "/tmp/proj", Color: "#1565C0"},
		},
	}

	sm := state.NewMachine(st)
	builder := tree.NewBuilder(mt, av, st, reg, proj, sm)
	syncer := tree.NewContinuationSyncer(st, av, mt, reg, func(reason string) {
		sm.BroadcastTreeUpdated(reason)
	})
	stubPTY := newStubPTYSession()
	ptyMgr := pty.NewManagerWithStarter(func(_ context.Context, _ string, _, _ uint16) (pty.Session, error) {
		return stubPTY, nil
	})

	const tok = "secret-test-token-123"
	srv := New(Deps{
		AuthToken:           tok,
		DataDir:             tmpDir,
		AgentsViewPublicURL: "https://av.whrpc",
		Store:               st,
		Tmux:                mt,
		AV:                  av,
		Registry:            reg,
		Projects:            proj,
		Builder:             builder,
		Syncer:              syncer,
		StateMachine:        sm,
		PTYManager:          ptyMgr,
		WebUI:               webui.Handler(),
	})

	return &testEnv{
		srv:     srv,
		handler: srv.Handler(),
		st:      st,
		tmux:    mt,
		av:      av,
		sm:      sm,
		dataDir: tmpDir,
		token:   tok,
		ptyStub: stubPTY,
	}
}

func doAuthReq(t *testing.T, h http.Handler, method, target, token string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, target, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAuthMiddleware_And_LoopbackHooks(t *testing.T) {
	env := setupTestEnv(t)

	// /api/health requires NO auth
	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/health", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("health status = %d, want 200", rec.Code)
	}

	// Protected routes return 401 without token or with bad token
	for _, path := range []string{"/api/auth/check", "/api/tree", "/api/preferences", "/api/events"} {
		r1 := doAuthReq(t, env.handler, http.MethodGet, path, "", nil)
		if r1.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s without token = %d, want 401", path, r1.Code)
		}
		r2 := doAuthReq(t, env.handler, http.MethodGet, path, "wrong-token", nil)
		if r2.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s with wrong token = %d, want 401", path, r2.Code)
		}
	}

	// Valid Bearer token works
	recAuth := doAuthReq(t, env.handler, http.MethodGet, "/api/auth/check", env.token, nil)
	if recAuth.Code != http.StatusOK {
		t.Fatalf("auth/check with valid token = %d, want 200", recAuth.Code)
	}

	// Unknown /api/ route returns JSON 404 (not SPA HTML) when authenticated
	rec404 := doAuthReq(t, env.handler, http.MethodGet, "/api/does-not-exist", env.token, nil)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("unknown api route = %d, want 404", rec404.Code)
	}

	// Hooks loopback guard: non-loopback -> 403
	hookBody := `{"hookEventName":"PreInvocation","conversationId":"cid-1"}`
	reqRemote := httptest.NewRequest(http.MethodPost, "/api/hooks/agy", strings.NewReader(hookBody))
	reqRemote.RemoteAddr = "100.64.0.5:54321"
	recRemote := httptest.NewRecorder()
	env.handler.ServeHTTP(recRemote, reqRemote)
	if recRemote.Code != http.StatusForbidden {
		t.Fatalf("non-loopback hook = %d, want 403", recRemote.Code)
	}

	// Hooks loopback guard: X-Forwarded-For / X-Real-IP / Forwarded -> 403 even from 127.0.0.1
	for _, hdr := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		reqFwd := httptest.NewRequest(http.MethodPost, "/api/hooks/agy", strings.NewReader(hookBody))
		reqFwd.RemoteAddr = "127.0.0.1:54321"
		reqFwd.Header.Set(hdr, "100.64.0.5")
		recFwd := httptest.NewRecorder()
		env.handler.ServeHTTP(recFwd, reqFwd)
		if recFwd.Code != http.StatusForbidden {
			t.Fatalf("hook with %s = %d, want 403", hdr, recFwd.Code)
		}
	}

	// Hooks from 127.0.0.1 or ::1 without forwarding headers -> 200 in <50ms
	for _, raddr := range []string{"127.0.0.1:54321", "[::1]:54321"} {
		reqOK := httptest.NewRequest(http.MethodPost, "/api/hooks/agy", strings.NewReader(hookBody))
		reqOK.RemoteAddr = raddr
		recOK := httptest.NewRecorder()
		start := time.Now()
		env.handler.ServeHTTP(recOK, reqOK)
		elapsed := time.Since(start)
		if recOK.Code != http.StatusOK {
			t.Fatalf("loopback hook (%s) = %d, want 200 (%s)", raddr, recOK.Code, recOK.Body.String())
		}
		if elapsed > 50*time.Millisecond {
			t.Fatalf("hook latency = %v, exceeded 50ms budget", elapsed)
		}
	}
}

func TestHooksToSSEStream(t *testing.T) {
	env := setupTestEnv(t)

	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Connect SSE via ?token= query param
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpSrv.URL+"/api/events?token="+env.token, nil)
	if err != nil {
		t.Fatalf("new sse request: %v", err)
	}
	resp, err := httpSrv.Client().Do(req)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sse status = %d, want 200", resp.StatusCode)
	}

	reader := bufio.NewReader(resp.Body)
	readEvent := func() (string, string) {
		var evName, evData string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read sse line: %v", err)
			}
			line = strings.TrimRight(line, "\r\n")
			if line == "" {
				if evName != "" || evData != "" {
					return evName, evData
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				evName = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				evData = strings.TrimPrefix(line, "data: ")
			}
		}
	}

	ev1, data1 := readEvent()
	if ev1 != "snapshot" || !strings.Contains(data1, `"tree"`) {
		t.Fatalf("first SSE event = (%q, %s), want snapshot", ev1, data1)
	}

	// Register live tmux session for cid-sse-1 so canonical live notifications fire
	env.sm.SyncLiveSessions([]state.LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:cid-sse-1",
			TmuxSessionID: "$42",
			TmuxCreatedAt: 1700000042,
			AVSessionID:   "antigravity-cli:cid-sse-1",
			AgentType:     "agy",
		},
	})

	// Send hook via localhost directly on handler (or httpSrv which is 127.0.0.1)
	hookReq, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/api/hooks/agy", strings.NewReader(`{
		"hookEventName": "PreToolUse",
		"conversationId": "cid-sse-1",
		"toolCall": {"name": "ask_question", "args": {"question": "Deploy now?"}}
	}`))
	hookResp, err := httpSrv.Client().Do(hookReq)
	if err != nil {
		t.Fatalf("post hook: %v", err)
	}
	_ = hookResp.Body.Close()
	if hookResp.StatusCode != http.StatusOK {
		t.Fatalf("hook status = %d, want 200", hookResp.StatusCode)
	}

	ev2, data2 := readEvent()
	if ev2 != "state_changed" {
		t.Fatalf("second SSE event = %q, want state_changed (%s)", ev2, data2)
	}
	var payload state.StateChangedPayload
	if err := json.Unmarshal([]byte(data2), &payload); err != nil {
		t.Fatalf("unmarshal state_changed: %v", err)
	}
	if payload.State != state.StateWaitingInput || payload.Detail != "Deploy now?" || !payload.ShouldNotify {
		t.Fatalf("unexpected state_changed payload: %+v", payload)
	}

	// Non-tmux external hook must NOT set should_notify=true
	extReq, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/api/hooks/agy", strings.NewReader(`{
		"hookEventName": "Stop",
		"conversationId": "cid-external-subagent"
	}`))
	extResp, err := httpSrv.Client().Do(extReq)
	if err != nil {
		t.Fatalf("post external hook: %v", err)
	}
	_ = extResp.Body.Close()
	ev3, data3 := readEvent()
	if ev3 != "state_changed" {
		t.Fatalf("third SSE event = %q, want state_changed (%s)", ev3, data3)
	}
	var extPayload state.StateChangedPayload
	if err := json.Unmarshal([]byte(data3), &extPayload); err != nil {
		t.Fatalf("unmarshal external state_changed: %v", err)
	}
	if extPayload.ShouldNotify {
		t.Fatalf("external non-tmux hook should not set should_notify=true: %+v", extPayload)
	}
}

func TestSessionLifecycle_Derive_Revive_Rename_Collapse_Kill(t *testing.T) {
	env := setupTestEnv(t)

	// Derive AGY child with parent_av_session_id and inject_context (empty initial_task -> background prefill)
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"parent_av_session_id": "antigravity-cli:parent-1",
		"project":              "agentmux",
		"cwd":                  "/tmp/proj",
		"agent_type":           "agy",
		"profile_id":           "agy2",
		"launch_mode":          "shell",
		"inject_context":       true,
		"context_prompt":       "前序会话 ID: parent-1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("derive status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var dResp deriveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &dResp); err != nil {
		t.Fatalf("decode derive: %v", err)
	}
	if dResp.PendingContinuationID == 0 {
		t.Fatalf("expected non-zero pending_continuation_id for AGY child with parent")
	}

	// Verify prefill text sent in shell mode
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		env.tmux.mu.Lock()
		n := len(env.tmux.sendLiteral)
		env.tmux.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	env.tmux.mu.Lock()
	if len(env.tmux.sendLiteral) == 0 || !strings.Contains(env.tmux.sendLiteral[0][1], "前序会话 ID: parent-1") {
		t.Fatalf("expected prefill SendKeysLiteral, got %v", env.tmux.sendLiteral)
	}
	env.tmux.mu.Unlock()

	// Derive standalone shell without parent_av_session_id -> skips pending_continuations
	recShell := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"project":    "agentmux",
		"cwd":        "/tmp/proj",
		"agent_type": "shell",
	})
	if recShell.Code != http.StatusOK {
		t.Fatalf("derive shell status = %d, body=%s", recShell.Code, recShell.Body.String())
	}
	var shellResp deriveResponse
	_ = json.Unmarshal(recShell.Body.Bytes(), &shellResp)
	if shellResp.PendingContinuationID != 0 {
		t.Fatalf("expected 0 pending_continuation_id for standalone shell, got %d", shellResp.PendingContinuationID)
	}

	// Rename with project prefix convention (full=false) and full=true
	recRename := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/$10/rename", env.token, map[string]any{
		"name": "auth-fix",
		"full": false,
	})
	if recRename.Code != http.StatusNoContent {
		t.Fatalf("rename status = %d, body=%s", recRename.Code, recRename.Body.String())
	}
	env.tmux.mu.Lock()
	lastRename := env.tmux.renameCalls[len(env.tmux.renameCalls)-1]
	env.tmux.mu.Unlock()
	if lastRename[1] != "agentmux-auth-fix" {
		t.Fatalf("renamed to %q, want %q", lastRename[1], "agentmux-auth-fix")
	}

	// Collapse -> check tree -> Restore -> check tree
	recCol := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$10/collapse", env.token, nil)
	if recCol.Code != http.StatusNoContent {
		t.Fatalf("collapse status = %d", recCol.Code)
	}
	recTree := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
	var tr tree.TreeResponse
	_ = json.Unmarshal(recTree.Body.Bytes(), &tr)
	if len(tr.Collapsed) != 1 || tr.Collapsed[0].TmuxSessionID != "$10" {
		t.Fatalf("expected $10 in collapsed, got %+v", tr.Collapsed)
	}

	recRest := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$10/restore", env.token, nil)
	if recRest.Code != http.StatusNoContent {
		t.Fatalf("restore status = %d", recRest.Code)
	}

	// Revive
	recRev := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "antigravity-cli:dead-cid-9",
		"raw_cid":       "dead-cid-9",
		"profile_id":    "agy",
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
	})
	if recRev.Code != http.StatusOK {
		t.Fatalf("revive status = %d, body=%s", recRev.Code, recRev.Body.String())
	}
	env.tmux.mu.Lock()
	lastCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	env.tmux.mu.Unlock()
	if !strings.Contains(lastCmd, "--resume") || !strings.Contains(lastCmd, "dead-cid-9") {
		t.Fatalf("revive command missing --resume dead-cid-9: %q", lastCmd)
	}

	// Kill
	recKill := doAuthReq(t, env.handler, http.MethodDelete, "/api/sessions/$10", env.token, nil)
	if recKill.Code != http.StatusNoContent {
		t.Fatalf("kill status = %d", recKill.Code)
	}
}

func TestContinuations_PutAndDelete_202_And_400(t *testing.T) {
	env := setupTestEnv(t)

	// Case 1: Live tmux session without av_session_id yet -> 202 Accepted (pending_continuations)
	recPending := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/tmux:$10:1700000010", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-a",
	})
	if recPending.Code != http.StatusAccepted {
		t.Fatalf("PUT live tmux without AV ID status = %d, want 202 (%s)", recPending.Code, recPending.Body.String())
	}

	// Case 2: Live tmux session with AV ID where AV returns 404 -> 202 Accepted (pending)
	const liveCID = "deadbeef-1234-5678-9abc-def012345678"
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions, tmux.Session{
		ID: "$11", Name: "agentmux-2", CreatedAt: 1700000011, CCProject: "agentmux",
	})
	env.tmux.panes = append(env.tmux.panes, tmux.Pane{
		SessionID: "$11", WindowID: "@2", WindowActive: true, PaneID: "%11", PaneActive: true,
		Command: "agy", Title: "--conversation=" + liveCID, CWD: "/tmp/proj",
	})
	env.tmux.mu.Unlock()
	env.av.putErr = &agentsview.APIError{StatusCode: 404, Message: "session not ingested yet"}
	rec404Live := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/antigravity-cli:"+liveCID, env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-a",
	})
	if rec404Live.Code != http.StatusAccepted {
		t.Fatalf("PUT live session with AV 404 = %d, want 202 (%s)", rec404Live.Code, rec404Live.Body.String())
	}

	// Case 3: Ghost session (not in tmux) where AV returns 404 -> 404 Not Found
	rec404Ghost := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/antigravity-cli:ghost-missing", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-a",
	})
	if rec404Ghost.Code != http.StatusNotFound {
		t.Fatalf("PUT ghost with AV 404 = %d, want 404 (%s)", rec404Ghost.Code, rec404Ghost.Body.String())
	}

	// Case 4: AV returns 400 (cycle / native parent) -> surface 400 clearly
	env.av.putErr = &agentsview.APIError{StatusCode: 400, Message: "cycle detected"}
	rec400 := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/antigravity-cli:child-1", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-1",
	})
	if rec400.Code != http.StatusBadRequest || !strings.Contains(rec400.Body.String(), "cycle detected") {
		t.Fatalf("expected 400 with cycle detected, got %d %s", rec400.Code, rec400.Body.String())
	}

	// Case 3: AV returns 200 -> synced
	env.av.putErr = nil
	rec200 := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/antigravity-cli:child-1", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-1",
	})
	if rec200.Code != http.StatusOK {
		t.Fatalf("expected 200 synced, got %d %s", rec200.Code, rec200.Body.String())
	}

	// Delete continuation
	recDel := doAuthReq(t, env.handler, http.MethodDelete, "/api/continuations/antigravity-cli:child-1", env.token, nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("expected 204 delete, got %d", recDel.Code)
	}
}

func TestPreferences_Focus_JumpNext_UploadImage_And_WSAuth(t *testing.T) {
	env := setupTestEnv(t)

	// GET preferences returns preferences, profiles, projects
	recPref := doAuthReq(t, env.handler, http.MethodGet, "/api/preferences", env.token, nil)
	if recPref.Code != http.StatusOK {
		t.Fatalf("GET preferences = %d", recPref.Code)
	}
	var prefResp map[string]any
	_ = json.Unmarshal(recPref.Body.Bytes(), &prefResp)
	if prefResp["preferences"] == nil || prefResp["profiles"] == nil || prefResp["projects"] == nil {
		t.Fatalf("preferences response missing fields: %s", recPref.Body.String())
	}

	// PUT preferences (including show_project_tags and custom shortcuts)
	recPut := doAuthReq(t, env.handler, http.MethodPut, "/api/preferences", env.token, map[string]any{
		"theme":             "light",
		"font_size":         16,
		"show_project_tags": false,
		"shortcuts": map[string]string{
			"toggle_sidebar":      "Ctrl+Shift+B",
			"toggle_project_tags": "Ctrl+P",
		},
	})
	if recPut.Code != http.StatusOK || !strings.Contains(recPut.Body.String(), `"light"`) || !strings.Contains(recPut.Body.String(), `"Ctrl+Shift+B"`) || !strings.Contains(recPut.Body.String(), `"show_project_tags":false`) || !strings.Contains(recPut.Body.String(), `"toggle_project_tags":"Ctrl+P"`) {
		t.Fatalf("PUT preferences = %d %s", recPut.Code, recPut.Body.String())
	}

	// PUT preferences rejects conflicting shortcuts with 400
	recDup := doAuthReq(t, env.handler, http.MethodPut, "/api/preferences", env.token, map[string]any{
		"shortcuts": map[string]string{
			"nav_back":    "Alt+J",
			"nav_forward": "Alt+J",
		},
	})
	if recDup.Code != http.StatusBadRequest {
		t.Fatalf("PUT duplicate shortcuts = %d, want 400: %s", recDup.Code, recDup.Body.String())
	}

	// Sync live session into state machine, trigger done via hook, verify jump-next and focus clearing done
	env.sm.SyncLiveSessions([]state.LiveSessionInfo{
		{NodeKey: "av:antigravity-cli:c1", TmuxSessionID: "$10", TmuxCreatedAt: 1700000010, AgentType: "agy", AVSessionID: "antigravity-cli:c1"},
	})
	_ = env.sm.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "stop",
	})

	recJump := doAuthReq(t, env.handler, http.MethodGet, "/api/jump-next", env.token, nil)
	if recJump.Code != http.StatusOK || !strings.Contains(recJump.Body.String(), `"done"`) {
		t.Fatalf("jump-next = %d %s", recJump.Code, recJump.Body.String())
	}

	recFocus := doAuthReq(t, env.handler, http.MethodPost, "/api/focus", env.token, map[string]any{
		"client_id":       "web-1",
		"tmux_session_id": "$10",
	})
	if recFocus.Code != http.StatusOK || !strings.Contains(recFocus.Body.String(), `"idle"`) {
		t.Fatalf("focus = %d %s", recFocus.Code, recFocus.Body.String())
	}

	// Clearing focus via POST /api/focus { clear: true } allows subsequent Stop hook to emit done
	recClear := doAuthReq(t, env.handler, http.MethodPost, "/api/focus", env.token, map[string]any{
		"client_id": "web-1",
		"clear":     true,
	})
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear focus = %d %s", recClear.Code, recClear.Body.String())
	}
	_ = env.sm.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "pre_invocation",
	})
	_ = env.sm.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "stop",
	})
	if st := env.sm.GetNodeState("av:antigravity-cli:c1", "$10", "antigravity-cli:c1", "agy"); st.State != state.StateDone {
		t.Fatalf("expected done after clearing focus via POST /api/focus, got %+v", st)
	}

	// Refocus then clear via DELETE /api/focus
	_ = doAuthReq(t, env.handler, http.MethodPost, "/api/focus", env.token, map[string]any{
		"client_id":       "web-1",
		"tmux_session_id": "$10",
	})
	recDelFocus := doAuthReq(t, env.handler, http.MethodDelete, "/api/focus?client_id=web-1", env.token, nil)
	if recDelFocus.Code != http.StatusOK {
		t.Fatalf("delete focus = %d %s", recDelFocus.Code, recDelFocus.Body.String())
	}
	_ = env.sm.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "pre_invocation",
	})
	_ = env.sm.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "stop",
	})
	if st := env.sm.GetNodeState("av:antigravity-cli:c1", "$10", "antigravity-cli:c1", "agy"); st.State != state.StateDone {
		t.Fatalf("expected done after DELETE /api/focus, got %+v", st)
	}

	// Transition to waiting_input and verify manual POST /api/sessions/$10/clear-pending clears it to idle
	_ = env.sm.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "pre_tool",
		ToolName:    "ask_question",
		WaitingHint: true,
		Detail:      "Confirm?",
	})
	recClearPending := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$10/clear-pending", env.token, map[string]any{
		"node_key": "av:antigravity-cli:c1",
	})
	if recClearPending.Code != http.StatusOK {
		t.Fatalf("clear-pending = %d %s", recClearPending.Code, recClearPending.Body.String())
	}
	var clearResp struct {
		OK          bool   `json:"ok"`
		Cleared     bool   `json:"cleared"`
		State       string `json:"state"`
		UnreadCount int    `json:"unread_count"`
	}
	if err := json.Unmarshal(recClearPending.Body.Bytes(), &clearResp); err != nil {
		t.Fatalf("decode clear-pending resp: %v", err)
	}
	if !clearResp.OK || !clearResp.Cleared || clearResp.State != state.StateIdle || clearResp.UnreadCount != 0 {
		t.Fatalf("unexpected clear-pending response: %+v", clearResp)
	}
	if st := env.sm.GetNodeState("av:antigravity-cli:c1", "$10", "antigravity-cli:c1", "agy"); st.State != state.StateIdle {
		t.Fatalf("expected idle after clear-pending, got %+v", st)
	}

	// Multipart image upload (PNG magic bytes)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "clip.png")
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	_, _ = fw.Write(pngBytes)
	_ = mw.Close()

	reqUp := httptest.NewRequest(http.MethodPost, "/api/uploads/image", &body)
	reqUp.Header.Set("Authorization", "Bearer "+env.token)
	reqUp.Header.Set("Content-Type", mw.FormDataContentType())
	recUp := httptest.NewRecorder()
	env.handler.ServeHTTP(recUp, reqUp)
	if recUp.Code != http.StatusOK {
		t.Fatalf("upload image = %d %s", recUp.Code, recUp.Body.String())
	}
	var upResp struct {
		Path string `json:"path"`
	}
	_ = json.Unmarshal(recUp.Body.Bytes(), &upResp)
	if !strings.HasPrefix(upResp.Path, filepath.Join(env.dataDir, "uploads")) || !strings.HasSuffix(upResp.Path, ".png") {
		t.Fatalf("unexpected upload path: %q", upResp.Path)
	}
	stInfo, err := os.Stat(upResp.Path)
	if err != nil || stInfo.Mode().Perm() != 0o600 {
		t.Fatalf("uploaded file mode err=%v mode=%v, want 0600", err, stInfo.Mode().Perm())
	}

	// Raw image/png upload (non-multipart)
	reqRawUp := httptest.NewRequest(http.MethodPost, "/api/uploads/image", bytes.NewReader(pngBytes))
	reqRawUp.Header.Set("Authorization", "Bearer "+env.token)
	reqRawUp.Header.Set("Content-Type", "image/png")
	recRawUp := httptest.NewRecorder()
	env.handler.ServeHTTP(recRawUp, reqRawUp)
	if recRawUp.Code != http.StatusOK || !strings.Contains(recRawUp.Body.String(), ".png") {
		t.Fatalf("raw png upload = %d %s", recRawUp.Code, recRawUp.Body.String())
	}

	// Non-image upload rejected with 400
	reqBadUp := httptest.NewRequest(http.MethodPost, "/api/uploads/image", strings.NewReader("hello plain text"))
	reqBadUp.Header.Set("Authorization", "Bearer "+env.token)
	reqBadUp.Header.Set("Content-Type", "text/plain")
	recBadUp := httptest.NewRecorder()
	env.handler.ServeHTTP(recBadUp, reqBadUp)
	if recBadUp.Code != http.StatusBadRequest {
		t.Fatalf("non-image upload = %d, want 400", recBadUp.Code)
	}

	// WebSocket PTY endpoint with ?token= query param
	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()
	wsURL := "ws" + httpSrv.URL[len("http"):] + "/ws/pty/$10?token=" + env.token + "&cols=80&rows=24"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	wsConn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws with ?token=: %v", err)
	}
	env.ptyStub.readCh <- []byte("hello pty")
	mt, msg, err := wsConn.Read(ctx)
	if err != nil || mt != websocket.MessageBinary || string(msg) != "hello pty" {
		t.Fatalf("ws read = mt=%v msg=%q err=%v", mt, string(msg), err)
	}
	_ = wsConn.Close(websocket.StatusNormalClosure, "done")
}

func TestUploadImageRejectsSpoofedMIME(t *testing.T) {
	env := setupTestEnv(t)

	// 1. Spoofed Content-Type: image/png with non-image body must be rejected (400)
	reqSpoof := httptest.NewRequest(http.MethodPost, "/api/uploads/image", strings.NewReader("#!/bin/sh\necho not-an-image\n"))
	reqSpoof.Header.Set("Authorization", "Bearer "+env.token)
	reqSpoof.Header.Set("Content-Type", "image/png")
	recSpoof := httptest.NewRecorder()
	env.handler.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusBadRequest {
		t.Fatalf("spoofed image/png with shell script = %d (%s), want 400", recSpoof.Code, recSpoof.Body.String())
	}

	// 2. Multipart spoofed image/png part with non-image body must also be rejected (400)
	var mbuf bytes.Buffer
	mw := multipart.NewWriter(&mbuf)
	h := make(map[string][]string)
	h["Content-Disposition"] = []string{`form-data; name="file"; filename="evil.png"`}
	h["Content-Type"] = []string{"image/png"}
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte("plain text not png"))
	_ = mw.Close()

	reqMultiSpoof := httptest.NewRequest(http.MethodPost, "/api/uploads/image", &mbuf)
	reqMultiSpoof.Header.Set("Authorization", "Bearer "+env.token)
	reqMultiSpoof.Header.Set("Content-Type", mw.FormDataContentType())
	recMultiSpoof := httptest.NewRecorder()
	env.handler.ServeHTTP(recMultiSpoof, reqMultiSpoof)
	if recMultiSpoof.Code != http.StatusBadRequest {
		t.Fatalf("multipart spoofed image/png = %d (%s), want 400", recMultiSpoof.Code, recMultiSpoof.Body.String())
	}
}

func TestSecurity_UploadLimits_TmuxInjection_ConcurrentHooksBurst(t *testing.T) {
	env := setupTestEnv(t)

	// 1. Oversized upload (> 15 MiB) rejected with 413
	oversized := make([]byte, maxImageUploadBytes+1)
	copy(oversized, []byte("\x89PNG\r\n\x1a\n"))
	reqBig := httptest.NewRequest(http.MethodPost, "/api/uploads/image", bytes.NewReader(oversized))
	reqBig.Header.Set("Authorization", "Bearer "+env.token)
	reqBig.Header.Set("Content-Type", "image/png")
	recBig := httptest.NewRecorder()
	env.handler.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload = %d, want 413", recBig.Code)
	}

	// 4. Invalid tmuxID injection & path traversal rejected with 400
	for _, badID := range []string{"$1;rm", "%1", "abc", "$1a"} {
		esc := url.PathEscape(badID)
		for _, route := range []struct {
			method string
			path   string
		}{
			{http.MethodDelete, "/api/sessions/" + esc},
			{http.MethodPost, "/api/sessions/" + esc + "/collapse"},
			{http.MethodPost, "/api/sessions/" + esc + "/restore"},
			{http.MethodPatch, "/api/sessions/" + esc + "/rename"},
			{http.MethodGet, "/ws/pty/" + esc},
		} {
			recBad := doAuthReq(t, env.handler, route.method, route.path, env.token, map[string]string{"name": "ok"})
			if recBad.Code != http.StatusBadRequest {
				t.Fatalf("%s %s = %d, want 400", route.method, route.path, recBad.Code)
			}
		}
	}

	// 5. Query ?token= must NOT authenticate REST endpoints like /api/tree or POST /api/sessions/derive
	recTreeQuery := doAuthReq(t, env.handler, http.MethodGet, "/api/tree?token="+env.token, "", nil)
	if recTreeQuery.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/tree?token= = %d, want 401", recTreeQuery.Code)
	}

	// 5b. Path traversal through /api/hooks/../tree must NOT bypass authMiddleware
	reqTrav := httptest.NewRequest(http.MethodGet, "/api/hooks/../tree", nil)
	reqTrav.RemoteAddr = "127.0.0.1:40000"
	recTrav := httptest.NewRecorder()
	env.handler.ServeHTTP(recTrav, reqTrav)
	if recTrav.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/hooks/../tree without token = %d, want 401", recTrav.Code)
	}

	// 5c. Empty tree returns "roots":[] (never null)
	env.tmux.mu.Lock()
	env.tmux.sessions = nil
	env.tmux.panes = nil
	env.tmux.mu.Unlock()
	recEmptyTree := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
	if recEmptyTree.Code != http.StatusOK {
		t.Fatalf("GET /api/tree empty = %d %s", recEmptyTree.Code, recEmptyTree.Body.String())
	}
	if !strings.Contains(recEmptyTree.Body.String(), `"roots":[]`) {
		t.Fatalf("expected \"roots\":[] in empty tree JSON, got: %s", recEmptyTree.Body.String())
	}

	// 6. Concurrent hook burst stays < 50ms per request
	var wg sync.WaitGroup
	errs := make(chan string, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			body := fmt.Sprintf(`{"hookEventName":"PreInvocation","conversationId":"burst-%d"}`, idx)
			req := httptest.NewRequest(http.MethodPost, "/api/hooks/agy", strings.NewReader(body))
			req.RemoteAddr = "127.0.0.1:40000"
			rec := httptest.NewRecorder()
			start := time.Now()
			env.handler.ServeHTTP(rec, req)
			dur := time.Since(start)
			if rec.Code != http.StatusOK {
				errs <- fmt.Sprintf("hook %d status=%d", idx, rec.Code)
			} else if dur > 50*time.Millisecond {
				errs <- fmt.Sprintf("hook %d latency=%v > 50ms", idx, dur)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

func TestTitlePriority_DeriveCustomName_AutoName_And_Rename(t *testing.T) {
	env := setupTestEnv(t)

	// 1. Derive with explicit custom name (even one shaped like "<project>-99") -> manual origin wins over AV/Agent title.
	recManual := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"project":    "agentmux",
		"cwd":        "/tmp/proj",
		"agent_type": "agy",
		"name":       "agentmux-99",
	})
	if recManual.Code != http.StatusOK {
		t.Fatalf("derive manual status = %d body=%s", recManual.Code, recManual.Body.String())
	}
	var manualResp deriveResponse
	if err := json.Unmarshal(recManual.Body.Bytes(), &manualResp); err != nil {
		t.Fatal(err)
	}

	// 2. Derive without custom name -> auto origin lets Agent/AV title take precedence.
	recAuto := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"project":    "agentmux",
		"cwd":        "/tmp/proj",
		"agent_type": "agy",
	})
	if recAuto.Code != http.StatusOK {
		t.Fatalf("derive auto status = %d body=%s", recAuto.Code, recAuto.Body.String())
	}
	var autoResp deriveResponse
	if err := json.Unmarshal(recAuto.Body.Bytes(), &autoResp); err != nil {
		t.Fatal(err)
	}

	// Attach AGY conversation IDs + AgentsView titles to both derived sessions.
	const manualCID = "11111111-1111-1111-1111-111111111111"
	const autoCID = "22222222-2222-2222-2222-222222222222"
	env.tmux.mu.Lock()
	for i := range env.tmux.panes {
		switch env.tmux.panes[i].SessionID {
		case manualResp.TmuxSessionID:
			env.tmux.panes[i].Command = "agy"
			env.tmux.panes[i].Title = "--conversation=" + manualCID
		case autoResp.TmuxSessionID:
			env.tmux.panes[i].Command = "agy"
			env.tmux.panes[i].Title = "--conversation=" + autoCID
		}
	}
	env.tmux.mu.Unlock()

	env.av.mu.Lock()
	env.av.sessions["antigravity-cli:"+manualCID] = agentsview.Session{
		ID:          "antigravity-cli:" + manualCID,
		Agent:       "antigravity-cli",
		DisplayName: "AV Manual Should Lose",
	}
	env.av.sessions["antigravity-cli:"+autoCID] = agentsview.Session{
		ID:          "antigravity-cli:" + autoCID,
		Agent:       "antigravity-cli",
		DisplayName: "AV Auto Should Win",
	}
	env.av.mu.Unlock()

	getTitles := func() map[string]string {
		rec := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/tree = %d %s", rec.Code, rec.Body.String())
		}
		var tr tree.TreeResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
			t.Fatal(err)
		}
		out := make(map[string]string)
		for _, n := range tr.Roots {
			out[n.TmuxSessionID] = n.Title
		}
		return out
	}

	titles := getTitles()
	if got := titles[manualResp.TmuxSessionID]; got != "agentmux-99" {
		t.Fatalf("manual derived session title = %q, want %q", got, "agentmux-99")
	}
	if got := titles[autoResp.TmuxSessionID]; got != "AV Auto Should Win" {
		t.Fatalf("auto derived session title = %q, want %q", got, "AV Auto Should Win")
	}

	// 3. Rename the auto-named session -> sets manual origin and overrides AV title immediately.
	recRename := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/"+autoResp.TmuxSessionID+"/rename", env.token, map[string]any{
		"name": "my-priority-task",
		"full": true,
	})
	if recRename.Code != http.StatusNoContent {
		t.Fatalf("rename status = %d body=%s", recRename.Code, recRename.Body.String())
	}

	titlesAfterRename := getTitles()
	if got := titlesAfterRename[autoResp.TmuxSessionID]; got != "my-priority-task" {
		t.Fatalf("renamed session title = %q, want %q", got, "my-priority-task")
	}
}
