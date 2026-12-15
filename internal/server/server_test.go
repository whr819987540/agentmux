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
	"sort"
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
	// contBlock, when non-nil, makes GetContinuations block until it is closed
	// or the request context ends (simulates a slow AgentsView).
	contBlock chan struct{}
	putErr        error
	putCalls      [][2]string
	delCalls      []string
	renameErr     error
	renameCalls   [][2]string
	// messages holds each session's transcript rows, any order.
	messages    map[string][]agentsview.Message
	messagesErr error
	msgCalls    []agentsview.MessageQuery
	// tooLargeAbove, when > 0, fails pages with more rows than this with
	// agentsview.ErrResponseTooLarge.
	tooLargeAbove int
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

func (m *mockAV) GetContinuations(ctx context.Context) ([]agentsview.Continuation, error) {
	m.mu.Lock()
	block := m.contBlock
	m.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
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

func (m *mockAV) RenameSession(_ context.Context, sessionID, displayName string) (*agentsview.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.renameCalls = append(m.renameCalls, [2]string{sessionID, displayName})
	if m.renameErr != nil {
		return nil, m.renameErr
	}
	s, ok := m.sessions[sessionID]
	if !ok {
		return nil, &agentsview.APIError{StatusCode: 404, Message: "session not found"}
	}
	s.DisplayName = displayName
	if displayName == "" {
		s.DisplayName = "agent-own-title"
	}
	m.sessions[sessionID] = s
	cp := s
	return &cp, nil
}

// GetMessages mimics AgentsView's descending page: ordinal < Before, newest
// first, at most Limit (default 100) rows.
func (m *mockAV) GetMessages(_ context.Context, sessionID string, q agentsview.MessageQuery) ([]agentsview.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgCalls = append(m.msgCalls, q)
	if m.messagesErr != nil {
		return nil, m.messagesErr
	}
	if m.tooLargeAbove > 0 && (q.Limit <= 0 || q.Limit > m.tooLargeAbove) {
		return nil, fmt.Errorf("%w: test", agentsview.ErrResponseTooLarge)
	}
	rows, ok := m.messages[sessionID]
	if !ok {
		return nil, &agentsview.APIError{StatusCode: 404, Message: "session not found"}
	}
	sorted := append([]agentsview.Message(nil), rows...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Ordinal > sorted[j].Ordinal })
	limit := q.Limit
	if limit <= 0 {
		limit = 100
	}
	out := []agentsview.Message{}
	for _, msg := range sorted {
		if q.Before != nil && msg.Ordinal >= *q.Before {
			continue
		}
		if len(out) == limit {
			break
		}
		out = append(out, msg)
	}
	return out, nil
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
		provider.NewCodexProviderWithOptions(provider.CodexOptions{ProcRoot: tmpDir, CodexHome: tmpDir}),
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
	reqRemote.Header.Set("Content-Type", "application/json")
	reqRemote.RemoteAddr = "100.64.0.5:54321"
	recRemote := httptest.NewRecorder()
	env.handler.ServeHTTP(recRemote, reqRemote)
	if recRemote.Code != http.StatusForbidden {
		t.Fatalf("non-loopback hook = %d, want 403", recRemote.Code)
	}

	// Hooks loopback guard: X-Forwarded-For / X-Real-IP / Forwarded -> 403 even from 127.0.0.1
	for _, hdr := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		reqFwd := httptest.NewRequest(http.MethodPost, "/api/hooks/agy", strings.NewReader(hookBody))
		reqFwd.Header.Set("Content-Type", "application/json")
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
		reqOK.Header.Set("Content-Type", "application/json")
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
	hookReq.Header.Set("Content-Type", "application/json")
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

	// Non-tmux external hook must NOT broadcast state_changed over SSE (M-01).
	extReq, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/api/hooks/agy", strings.NewReader(`{
		"hookEventName": "Stop",
		"conversationId": "cid-external-subagent"
	}`))
	extReq.Header.Set("Content-Type", "application/json")
	extResp, err := httpSrv.Client().Do(extReq)
	if err != nil {
		t.Fatalf("post external hook: %v", err)
	}
	_ = extResp.Body.Close()
	if extResp.StatusCode != http.StatusOK {
		t.Fatalf("external hook status = %d, want 200", extResp.StatusCode)
	}

	// Immediately follow with a live tmux session hook: the very next SSE event
	// must be for cid-sse-1 (proving cid-external-subagent did not emit state_changed).
	liveStopReq, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/api/hooks/agy", strings.NewReader(`{
		"hookEventName": "Stop",
		"conversationId": "cid-sse-1"
	}`))
	liveStopReq.Header.Set("Content-Type", "application/json")
	liveStopResp, err := httpSrv.Client().Do(liveStopReq)
	if err != nil {
		t.Fatalf("post live stop hook: %v", err)
	}
	_ = liveStopResp.Body.Close()
	ev3, data3 := readEvent()
	if ev3 != "state_changed" {
		t.Fatalf("third SSE event = %q, want state_changed (%s)", ev3, data3)
	}
	var stopPayload state.StateChangedPayload
	if err := json.Unmarshal([]byte(data3), &stopPayload); err != nil {
		t.Fatalf("unmarshal live stop state_changed: %v", err)
	}
	if stopPayload.AVSessionID != "antigravity-cli:cid-sse-1" || stopPayload.State != state.StateDone {
		t.Fatalf("expected live cid-sse-1 done event (no orphan broadcast before it), got %+v", stopPayload)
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

	// Case 1a (M-08): Plain shell tmux session ($10 running zsh) must be rejected with 400.
	recShell := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/tmux:$10:1700000010", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-a",
	})
	if recShell.Code != http.StatusBadRequest {
		t.Fatalf("PUT live shell tmux status = %d, want 400 (%s)", recShell.Code, recShell.Body.String())
	}

	// Case 1b (M-08): Plain "other" tmux session ($12 running vim) must also be rejected with 400.
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions,
		tmux.Session{ID: "$12", Name: "agentmux-vim", CreatedAt: 1700000012, CCProject: "agentmux"},
		tmux.Session{ID: "$13", Name: "agentmux-agy", CreatedAt: 1700000013, CCProject: "agentmux"},
		tmux.Session{ID: "$14", Name: "agentmux-claude", CreatedAt: 1700000014, CCProject: "agentmux"},
	)
	env.tmux.panes = append(env.tmux.panes,
		tmux.Pane{SessionID: "$12", WindowID: "@12", WindowActive: true, PaneID: "%12", PaneActive: true, Command: "vim", CWD: "/tmp/proj"},
		tmux.Pane{SessionID: "$13", WindowID: "@13", WindowActive: true, PaneID: "%13", PaneActive: true, Command: "agy", CWD: "/tmp/proj"},
		tmux.Pane{SessionID: "$14", WindowID: "@14", WindowActive: true, PaneID: "%14", PaneActive: true, Command: "claude", CWD: "/tmp/proj"},
	)
	env.tmux.mu.Unlock()

	recOther := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/tmux:$12:1700000012", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-a",
	})
	if recOther.Code != http.StatusBadRequest {
		t.Fatalf("PUT live other tmux status = %d, want 400 (%s)", recOther.Code, recOther.Body.String())
	}
	if pending, err := env.st.ListPendingContinuations(context.Background()); err != nil || len(pending) != 0 {
		t.Fatalf("expected 0 pending continuations after shell/other rejections, got %+v (err=%v)", pending, err)
	}

	// Case 1c: Live agy tmux session without av_session_id yet -> 202 Accepted (pending_continuations)
	recPending := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/tmux:$13:1700000013", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-a",
	})
	if recPending.Code != http.StatusAccepted {
		t.Fatalf("PUT live agy tmux without AV ID status = %d, want 202 (%s)", recPending.Code, recPending.Body.String())
	}

	// Case 1d: Live claude tmux session without av_session_id yet -> 202 Accepted
	recClaude := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/tmux:$14:1700000014", env.token, map[string]string{
		"previous_session_id": "claude-code:parent-c",
	})
	if recClaude.Code != http.StatusAccepted {
		t.Fatalf("PUT live claude tmux without AV ID status = %d, want 202 (%s)", recClaude.Code, recClaude.Body.String())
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

	// PUT preferences (including custom shortcuts)
	recPut := doAuthReq(t, env.handler, http.MethodPut, "/api/preferences", env.token, map[string]any{
		"theme":     "light",
		"font_size": 16,
		"shortcuts": map[string]string{
			"toggle_sidebar":      "Ctrl+Shift+B",
			"toggle_project_tags": "Ctrl+P",
		},
	})
	if recPut.Code != http.StatusOK || !strings.Contains(recPut.Body.String(), `"light"`) || !strings.Contains(recPut.Body.String(), `"Ctrl+Shift+B"`) || strings.Contains(recPut.Body.String(), `show_project_tags`) || !strings.Contains(recPut.Body.String(), `"toggle_project_tags":"Ctrl+P"`) {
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
			req.Header.Set("Content-Type", "application/json")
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

func TestResolveChildTarget_CreatedAtMismatch_And_ActivePanePriority(t *testing.T) {
	env := setupTestEnv(t)

	const (
		inactiveCID = "11111111-2222-3333-4444-555555555555"
		activeCID   = "66666666-7777-8888-9999-aaaaaaaaaaaa"
		agentCID    = "bbbbbbbb-cccc-dddd-eeee-ffffffffffff"
	)

	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions,
		tmux.Session{ID: "$20", Name: "agentmux-multi", CreatedAt: 1700000020, CCProject: "agentmux"},
		tmux.Session{ID: "$21", Name: "agentmux-mixed", CreatedAt: 1700000021, CCProject: "agentmux"},
	)
	env.tmux.panes = append(env.tmux.panes,
		// $20: inactive agent pane appears first, active agent pane appears second
		tmux.Pane{SessionID: "$20", WindowID: "@20a", WindowActive: false, PaneID: "%201", PaneActive: false, Command: "agy", Title: "--conversation=" + inactiveCID, CWD: "/tmp/proj"},
		tmux.Pane{SessionID: "$20", WindowID: "@20b", WindowActive: true, PaneID: "%202", PaneActive: true, Command: "agy", Title: "--conversation=" + activeCID, CWD: "/tmp/proj"},
		// $21: active shell pane vs inactive agent pane (agent pane must still win, matching rankSessionPanes)
		tmux.Pane{SessionID: "$21", WindowID: "@21a", WindowActive: true, PaneID: "%211", PaneActive: true, Command: "zsh", CWD: "/tmp/proj"},
		tmux.Pane{SessionID: "$21", WindowID: "@21b", WindowActive: false, PaneID: "%212", PaneActive: false, Command: "agy", Title: "--conversation=" + agentCID, CWD: "/tmp/proj"},
	)
	env.tmux.mu.Unlock()

	ctx := context.Background()

	// 1. Recycled/mismatched created_at must NOT match live $20.
	mismatch := env.srv.resolveChildTarget(ctx, "tmux:$20:9999999")
	if mismatch.hasLiveTmux || mismatch.avID != "" {
		t.Fatalf("mismatched created_at should not match live session, got %+v", mismatch)
	}
	recMismatch := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/tmux:$20:9999999", env.token, map[string]string{
		"previous_session_id": "antigravity-cli:parent-1",
	})
	if recMismatch.Code != http.StatusNotFound {
		t.Fatalf("PUT with mismatched created_at = %d, want 404 (%s)", recMismatch.Code, recMismatch.Body.String())
	}

	// Non-numeric created_at suffix must return empty target (including empty tmuxID so DELETE cannot match).
	badTS := env.srv.resolveChildTarget(ctx, "tmux:$20:notanumber")
	if badTS.hasLiveTmux || badTS.avID != "" || badTS.tmuxID != "" {
		t.Fatalf("invalid created_at suffix should return empty target, got %+v", badTS)
	}

	// 2. Matching created_at picks the active window/pane agent (%202), not the first pane (%201).
	matched := env.srv.resolveChildTarget(ctx, "tmux:$20:1700000020")
	if !matched.hasLiveTmux || matched.agentType != "agy" || matched.avID != "antigravity-cli:"+activeCID {
		t.Fatalf("expected active pane agent %q, got %+v", "antigravity-cli:"+activeCID, matched)
	}

	// 3. Inactive agent pane beats active shell pane (tier 3 > tier 2).
	mixed := env.srv.resolveChildTarget(ctx, "tmux:$21:1700000021")
	if !mixed.hasLiveTmux || mixed.agentType != "agy" || mixed.avID != "antigravity-cli:"+agentCID {
		t.Fatalf("expected agent pane %q over active shell, got %+v", "antigravity-cli:"+agentCID, mixed)
	}
}

func TestPrefillWhenReady_MultilineDirectBracketedPaste_And_EmptyPaneFallback(t *testing.T) {
	// Unit test formatPrefillForSend directly
	if got := formatPrefillForSend("direct", "single line"); got != "single line" {
		t.Fatalf("single-line direct = %q, want unchanged", got)
	}
	if got := formatPrefillForSend("shell", "'agy' -i 'line1\nline2'"); got != "'agy' -i 'line1\nline2'" {
		t.Fatalf("shell mode = %q, want unchanged", got)
	}
	if got := formatPrefillForSend("direct", "line1\r\nline2\x1b[201~tail"); got != "\x1b[200~line1\nline2tail\x1b[201~" {
		t.Fatalf("multiline direct = %q, want bracketed paste with stripped end marker", got)
	}

	// Test prefillWhenReady with paneID=="" fallback in direct mode with multiline text
	env := setupTestEnv(t)
	const readyCID = "12345678-1234-1234-1234-1234567890ab"
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions, tmux.Session{
		ID: "$25", Name: "agentmux-prefill", CreatedAt: 1700000025, CCProject: "agentmux",
	})
	env.tmux.panes = append(env.tmux.panes,
		tmux.Pane{SessionID: "$25", WindowID: "@25a", WindowActive: false, PaneID: "%250", PaneActive: false, Command: "zsh", CWD: "/tmp/proj"},
		tmux.Pane{SessionID: "$25", WindowID: "@25b", WindowActive: true, PaneID: "%251", PaneActive: true, Command: "agy", Title: "--conversation=" + readyCID, CWD: "/tmp/proj"},
	)
	env.tmux.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		env.srv.prefillWhenReady("$25", "", "agy", "direct", "Line 1: context\nLine 2: next step")
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("prefillWhenReady timed out")
	}

	env.tmux.mu.Lock()
	defer env.tmux.mu.Unlock()
	if len(env.tmux.sendLiteral) != 1 {
		t.Fatalf("sendLiteral calls = %+v, want 1 call", env.tmux.sendLiteral)
	}
	if env.tmux.sendLiteral[0][0] != "%251" {
		t.Fatalf("prefill target pane = %q, want active pane %%251", env.tmux.sendLiteral[0][0])
	}
	wantText := "\x1b[200~Line 1: context\nLine 2: next step\x1b[201~"
	if env.tmux.sendLiteral[0][1] != wantText {
		t.Fatalf("prefill text = %q, want %q", env.tmux.sendLiteral[0][1], wantText)
	}
}

func TestKillCollapseRestore_SyncsStateMachine(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	const (
		avID    = "antigravity-cli:c-l13"
		nodeKey = "av:" + avID
	)

	env.sm.SyncLiveSessions([]state.LiveSessionInfo{
		{
			NodeKey:       nodeKey,
			TmuxSessionID: "$10",
			TmuxCreatedAt: 1700000010,
			AVSessionID:   avID,
			AgentType:     "agy",
		},
	})
	_ = env.sm.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: avID,
		EventName:   "pre_tool",
		ToolName:    "ask_question",
		WaitingHint: true,
		Detail:      "Proceed?",
	})
	if j := env.sm.JumpNext(); j == nil || j.TmuxSessionID != "$10" {
		t.Fatalf("expected $10 in JumpNext before collapse, got %+v", j)
	}

	// Collapse -> immediately marks hidden in StateMachine (excluded from JumpNext)
	recCol := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$10/collapse", env.token, nil)
	if recCol.Code != http.StatusNoContent {
		t.Fatalf("collapse status = %d, want 204 (%s)", recCol.Code, recCol.Body.String())
	}
	if j := env.sm.JumpNext(); j != nil {
		t.Fatalf("expected JumpNext to skip collapsed $10, got %+v", j)
	}

	// Restore -> immediately un-hides in StateMachine (back in JumpNext)
	recRest := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$10/restore", env.token, nil)
	if recRest.Code != http.StatusNoContent {
		t.Fatalf("restore status = %d, want 204 (%s)", recRest.Code, recRest.Body.String())
	}
	if j := env.sm.JumpNext(); j == nil || j.TmuxSessionID != "$10" {
		t.Fatalf("expected $10 back in JumpNext after restore, got %+v", j)
	}

	// Seed runtime_state, hidden_session, and pending_continuation rows in SQLite for $10
	_ = env.st.UpsertRuntimeState(ctx, store.RuntimeState{
		SessionKey:    nodeKey,
		AVSessionID:   avID,
		TmuxSessionID: "$10",
		AgentType:     "agy",
		State:         state.StateWaitingInput,
		Detail:        "Proceed?",
	})
	_, _ = env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$10",
		TmuxSessionName:   "agentmux-1",
		TmuxCreatedAt:     1700000010,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:parent-l13",
		Status:            "pending",
	})

	// Kill -> immediately removes $10 from StateMachine memory & cleans Store
	recKill := doAuthReq(t, env.handler, http.MethodDelete, "/api/sessions/$10", env.token, nil)
	if recKill.Code != http.StatusNoContent {
		t.Fatalf("kill status = %d, want 204 (%s)", recKill.Code, recKill.Body.String())
	}
	if j := env.sm.JumpNext(); j != nil {
		t.Fatalf("expected nil JumpNext after kill, got %+v", j)
	}
	if snap := env.sm.SnapshotStates(); len(snap) != 0 {
		t.Fatalf("expected empty StateMachine snapshot after kill, got %+v", snap)
	}
	if st := env.sm.GetNodeState(nodeKey, "$10", avID, "agy"); st.State != state.StateIdle {
		t.Fatalf("expected idle fallback state after kill, got %+v", st)
	}
	if rows, err := env.st.ListRuntimeStates(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("expected 0 runtime_states after kill, got %+v (err=%v)", rows, err)
	}
	if rows, err := env.st.ListPendingContinuations(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("expected 0 pending_continuations after kill, got %+v (err=%v)", rows, err)
	}
}

func TestRename_DottedAndSpacedProjectNoPrefixDuplication(t *testing.T) {
	env := setupTestEnv(t)

	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions,
		tmux.Session{ID: "$30", Name: "my-project-1", CreatedAt: 1700000030, CCProject: "my.project"},
		tmux.Session{ID: "$31", Name: "team-app-1", CreatedAt: 1700000031, CCProject: "team app"},
	)
	env.tmux.mu.Unlock()

	cases := []struct {
		tmuxID string
		input  string
		want   string
	}{
		{"$30", "task", "my-project-task"},
		{"$30", "my-project-task", "my-project-task"},
		{"$30", "my.project-task", "my-project-task"},
		{"$30", "my-project", "my-project"},
		{"$31", "v2", "team-app-v2"},
		{"$31", "team-app-v2", "team-app-v2"},
		{"$31", "team app-v2", "team-app-v2"},
	}

	for _, tc := range cases {
		rec := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/"+tc.tmuxID+"/rename", env.token, map[string]any{
			"name": tc.input,
			"full": false,
		})
		if rec.Code != http.StatusNoContent {
			t.Fatalf("rename %s -> %q status = %d (%s)", tc.tmuxID, tc.input, rec.Code, rec.Body.String())
		}
		env.tmux.mu.Lock()
		got := env.tmux.renameCalls[len(env.tmux.renameCalls)-1][1]
		env.tmux.mu.Unlock()
		if got != tc.want {
			t.Errorf("rename %s with input %q = %q, want %q", tc.tmuxID, tc.input, got, tc.want)
		}
	}
}

func TestWorkspaceRemoveMembers_PreservesRecycledTmuxCreatedAt(t *testing.T) {
	env := setupTestEnv(t)

	// Create workspace with a recycled $10 (created_at=100) AND the live $10 (created_at=1700000010).
	recCreate := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces", env.token, map[string]any{
		"name": "L17 Workspace",
		"members": []map[string]any{
			{"member_key": "tmux:$10:100", "tmux_session_id": "$10", "tmux_created_at": 100},
			{"member_key": "tmux:$10:1700000010", "tmux_session_id": "$10", "tmux_created_at": 1700000010},
			{"member_key": "av:cid-live", "av_session_id": "cid-live", "tmux_session_id": "$10", "tmux_created_at": 1700000010},
		},
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("create workspace = %d (%s)", recCreate.Code, recCreate.Body.String())
	}
	var ws store.Workspace
	if err := json.Unmarshal(recCreate.Body.Bytes(), &ws); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}

	// Remove AV-backed live node using Web client's payload shape: bare tmux_session_ids: ["$10"].
	// Handler resolves live $10 -> CreatedAt 1700000010 so recycled $10@100 is strictly preserved.
	recRem1 := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/"+ws.ID+"/members/remove", env.token, map[string]any{
		"member_keys":      []string{"av:cid-live"},
		"av_session_ids":   []string{"cid-live"},
		"tmux_session_ids": []string{"$10"},
	})
	if recRem1.Code != http.StatusOK {
		t.Fatalf("remove live member = %d (%s)", recRem1.Code, recRem1.Body.String())
	}
	var after1 store.Workspace
	if err := json.Unmarshal(recRem1.Body.Bytes(), &after1); err != nil {
		t.Fatalf("decode after1: %v", err)
	}
	if len(after1.Members) != 1 || after1.Members[0].MemberKey != "tmux:$10:100" {
		t.Fatalf("expected recycled tmux:$10:100 preserved after removing live $10, got %+v", after1.Members)
	}

	// Explicit tmux_identities removes the recycled $10@100 cleanly.
	recRem2 := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/"+ws.ID+"/members/remove", env.token, map[string]any{
		"tmux_identities": []map[string]any{
			{"tmux_session_id": "$10", "tmux_created_at": 100},
		},
	})
	if recRem2.Code != http.StatusOK {
		t.Fatalf("remove recycled identity = %d (%s)", recRem2.Code, recRem2.Body.String())
	}
	var after2 store.Workspace
	if err := json.Unmarshal(recRem2.Body.Bytes(), &after2); err != nil {
		t.Fatalf("decode after2: %v", err)
	}
	if len(after2.Members) != 0 {
		t.Fatalf("expected 0 members remaining after removing $10@100, got %+v", after2.Members)
	}
}

type claudeE2EEnv struct {
	*testEnv
	procRoot  string
	configDir string
	builder   *tree.Builder
	syncer    *tree.ContinuationSyncer
}

func setupClaudeE2EEnv(t *testing.T) *claudeE2EEnv {
	t.Helper()
	tmpDir := t.TempDir()
	procRoot := filepath.Join(tmpDir, "proc")
	configDir := filepath.Join(tmpDir, ".claude")
	if err := os.MkdirAll(filepath.Join(configDir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(procRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(tmpDir, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mt := newMockTmux()
	av := newMockAV()
	reg := provider.NewRegistry(
		provider.NewAGYProvider(provider.AGYOptions{MainDir: tmpDir, ProfilesDir: tmpDir, BinDir: tmpDir, ProcRoot: procRoot}),
		provider.NewClaudeProviderWithOptions(provider.ClaudeOptions{ProcRoot: procRoot, ConfigDir: configDir}),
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
	builder.SetOnPendingCIDCallback(syncer.Trigger)

	const tok = "claude-e2e-token"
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
		WebUI:               webui.Handler(),
	})

	return &claudeE2EEnv{
		testEnv: &testEnv{
			srv:     srv,
			handler: srv.Handler(),
			st:      st,
			tmux:    mt,
			av:      av,
			sm:      sm,
			dataDir: tmpDir,
			token:   tok,
		},
		procRoot:  procRoot,
		configDir: configDir,
		builder:   builder,
		syncer:    syncer,
	}
}

func (e *claudeE2EEnv) writeFakeClaudePID(t *testing.T, pid int, sessionID, cwd string, args []string) {
	t.Helper()
	pidDir := filepath.Join(e.procRoot, fmt.Sprintf("%d", pid))
	if err := os.MkdirAll(filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte("2.1.336\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(pidDir, "exe"))
	if err := os.Symlink("/home/u/.local/share/claude/versions/2.1.336", filepath.Join(pidDir, "exe")); err != nil {
		t.Fatal(err)
	}
	if len(args) == 0 {
		args = []string{"/home/u/.local/share/claude/versions/2.1.336"}
	}
	if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte("CLAUDE_CONFIG_DIR="+e.configDir+"\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if sessionID != "" {
		if err := os.WriteFile(
			filepath.Join(e.configDir, "sessions", fmt.Sprintf("%d.json", pid)),
			[]byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q}`, pid, sessionID, cwd)),
			0o644,
		); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClaudeE2E_ChainA_HookToSSENotifyAndPaneFallback(t *testing.T) {
	env := setupClaudeE2EEnv(t)
	ctx := context.Background()

	const (
		cidLive    = "11111111-aaaa-4aaa-8aaa-111111111111"
		cidPrePoll = "22222222-bbbb-4bbb-8bbb-222222222222"
	)

	// Session $10: already detected with bare UUID cidLive via sessions/<pid>.json.
	// Session $11: freshly spawned Claude pane without session file yet (pre-poll pane fallback test).
	env.writeFakeClaudePID(t, 1001, cidLive, "/tmp/proj", nil)
	env.writeFakeClaudePID(t, 1002, "", "/tmp/proj", nil)

	env.tmux.mu.Lock()
	env.tmux.sessions = []tmux.Session{
		{ID: "$10", Name: "agentmux-1", CreatedAt: 1700000010, CCProject: "agentmux"},
		{ID: "$11", Name: "agentmux-2", CreatedAt: 1700000011, CCProject: "agentmux"},
	}
	env.tmux.panes = []tmux.Pane{
		{SessionID: "$10", WindowID: "@10", WindowActive: true, PaneID: "%10", PaneActive: true, Command: "2.1.336", PID: 1001, CWD: "/tmp/proj"},
		{SessionID: "$11", WindowID: "@11", WindowActive: true, PaneID: "%11", PaneActive: true, Command: "2.1.336", PID: 1002, CWD: "/tmp/proj"},
	}
	env.tmux.mu.Unlock()

	live, err := env.builder.ScanLiveSessions(ctx)
	if err != nil {
		t.Fatalf("ScanLiveSessions: %v", err)
	}
	env.sm.SyncLiveSessions(live)

	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()

	sseCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, httpSrv.URL+"/api/events?token="+env.token, nil)
	sseResp, err := httpSrv.Client().Do(sseReq)
	if err != nil {
		t.Fatalf("connect sse: %v", err)
	}
	defer sseResp.Body.Close()

	reader := bufio.NewReader(sseResp.Body)
	readEvent := func() (string, string) {
		var evName, evData string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read sse: %v", err)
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

	evSnap, _ := readEvent()
	if evSnap != "snapshot" {
		t.Fatalf("first SSE event = %q, want snapshot", evSnap)
	}

	postHook := func(body string, headers map[string]string) {
		req, _ := http.NewRequest(http.MethodPost, httpSrv.URL+"/api/hooks/claude", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := httpSrv.Client().Do(req)
		if err != nil {
			t.Fatalf("post claude hook: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("claude hook status = %d, want 200", resp.StatusCode)
		}
	}

	readStateChanged := func() state.StateChangedPayload {
		ev, data := readEvent()
		if ev != "state_changed" {
			t.Fatalf("expected state_changed, got %q (%s)", ev, data)
		}
		var p state.StateChangedPayload
		if err := json.Unmarshal([]byte(data), &p); err != nil {
			t.Fatalf("unmarshal state_changed: %v", err)
		}
		return p
	}

	// 1. UserPromptSubmit -> working
	postHook(fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":%q}`, cidLive), nil)
	if p := readStateChanged(); p.State != state.StateWorking || p.AVSessionID != cidLive || p.ShouldNotify {
		t.Fatalf("UserPromptSubmit payload = %+v, want working (no notify)", p)
	}

	// 2. Ignored informational Notification (auth_success) -> NO SSE event, NO state change!
	postHook(fmt.Sprintf(`{"hook_event_name":"Notification","session_id":%q,"notification_type":"auth_success","message":"ok"}`, cidLive), nil)

	// 3. PreToolUse AskUserQuestion -> waiting_input with ShouldNotify=true (must be the very next SSE event!)
	postHook(fmt.Sprintf(`{
		"hook_event_name":"PreToolUse",
		"session_id":%q,
		"tool_name":"AskUserQuestion",
		"tool_input":{"questions":[{"question":"Ship v0.3.0?"}]}
	}`, cidLive), nil)
	if p := readStateChanged(); p.State != state.StateWaitingInput || !p.ShouldNotify || p.Detail != "Ship v0.3.0?" {
		t.Fatalf("PreToolUse AskUserQuestion payload = %+v, want waiting_input ShouldNotify=true", p)
	}

	// 4. Stop -> done with ShouldNotify=true
	postHook(fmt.Sprintf(`{"hook_event_name":"Stop","session_id":%q}`, cidLive), nil)
	if p := readStateChanged(); p.State != state.StateDone || !p.ShouldNotify || !p.UnreadDone {
		t.Fatalf("Stop payload = %+v, want done ShouldNotify=true", p)
	}

	// 5. SessionEnd -> idle with ShouldNotify=false
	postHook(fmt.Sprintf(`{"hook_event_name":"SessionEnd","session_id":%q}`, cidLive), nil)
	if p := readStateChanged(); p.State != state.StateIdle || p.ShouldNotify || p.UnreadDone {
		t.Fatalf("SessionEnd payload = %+v, want idle ShouldNotify=false", p)
	}

	// 6. Pre-poll X-Tmux-Pane fallback on $11 (%11) before InspectPane discovered cidPrePoll
	postHook(fmt.Sprintf(`{"hook_event_name":"Stop","session_id":%q}`, cidPrePoll), map[string]string{
		"X-Tmux-Pane": "%11",
	})
	if p := readStateChanged(); p.TmuxSessionID != "$11" || p.AVSessionID != cidPrePoll || p.State != state.StateDone || !p.ShouldNotify {
		t.Fatalf("pre-poll X-Tmux-Pane Stop payload = %+v, want $11 done ShouldNotify=true", p)
	}
}

func TestClaudeE2E_ChainB_DeriveAndContinuationSyncer(t *testing.T) {
	env := setupClaudeE2EEnv(t)
	ctx := context.Background()

	const (
		parentUUID = "33333333-cccc-4ccc-8ccc-333333333333"
		childUUID  = "44444444-dddd-4ddd-8ddd-444444444444"
	)

	// 1. POST /api/sessions/derive with agent_type="claude" and bare parent UUID
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"parent_av_session_id": parentUUID,
		"project":              "agentmux",
		"cwd":                  "/tmp/proj",
		"agent_type":           "claude",
		"launch_mode":          "direct",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("derive claude status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var dResp deriveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &dResp); err != nil {
		t.Fatalf("decode derive response: %v", err)
	}
	if dResp.PendingContinuationID == 0 {
		t.Fatalf("expected non-zero pending_continuation_id for derived Claude session")
	}

	// Verify pending_continuations row created with bare parent UUID
	pending, err := env.st.ListPendingContinuations(ctx, "pending")
	if err != nil || len(pending) != 1 || pending[0].ParentAVSessionID != parentUUID || pending[0].AgentType != "claude" {
		t.Fatalf("unexpected pending continuations after derive: %+v (err=%v)", pending, err)
	}

	// 2. Simulate Claude process starting in the derived tmux pane and writing sessions/<pid>.json
	env.writeFakeClaudePID(t, 2001, childUUID, "/tmp/proj", nil)
	env.tmux.mu.Lock()
	for i := range env.tmux.panes {
		if env.tmux.panes[i].SessionID == dResp.TmuxSessionID {
			env.tmux.panes[i].Command = "2.1.336"
			env.tmux.panes[i].PID = 2001
		}
	}
	env.tmux.mu.Unlock()

	// 3. Run ContinuationSyncer.SyncOnce -> detects bare childUUID via InspectPane -> calls PutContinuation -> synced
	if err := env.syncer.SyncOnce(ctx); err != nil {
		t.Fatalf("SyncOnce error = %v", err)
	}

	env.av.mu.Lock()
	putCalls := append([][2]string(nil), env.av.putCalls...)
	env.av.mu.Unlock()
	if len(putCalls) != 1 || putCalls[0][0] != childUUID || putCalls[0][1] != parentUUID {
		t.Fatalf("PutContinuation calls = %+v, want [[%q %q]]", putCalls, childUUID, parentUUID)
	}

	synced, err := env.st.ListPendingContinuations(ctx, "synced")
	if err != nil || len(synced) != 1 || synced[0].ID != dResp.PendingContinuationID || synced[0].ChildAVSessionID != childUUID {
		t.Fatalf("expected pending row %d marked synced with bare child UUID %q, got %+v (err=%v)",
			dResp.PendingContinuationID, childUUID, synced, err)
	}
}

func TestClaudeE2E_ChainC_GhostRevivalMergeAndLegacyNormalization(t *testing.T) {
	env := setupClaudeE2EEnv(t)

	const (
		parentUUID = "55555555-eeee-4eee-8eee-555555555555"
		childUUID  = "66666666-ffff-4fff-8fff-666666666666"
		legacyUUID = "77777777-1111-4111-8111-777777777777"
	)

	// Setup AgentsView: Claude ghost parent -> live Claude child.
	env.av.mu.Lock()
	env.av.sessions[parentUUID] = agentsview.Session{
		ID:          parentUUID,
		Agent:       "claude",
		DisplayName: "Claude Ghost Root",
		Project:     "agentmux",
		CWD:         "/tmp/proj",
		StartedAt:   "2026-12-01T00:00:00Z",
	}
	env.av.sessions[childUUID] = agentsview.Session{
		ID:          childUUID,
		Agent:       "claude",
		DisplayName: "Claude Live Child",
		Project:     "agentmux",
		CWD:         "/tmp/proj",
		StartedAt:   "2026-12-02T00:00:00Z",
	}
	env.av.continuations = []agentsview.Continuation{
		{SessionID: childUUID, PreviousSessionID: parentUUID},
	}
	env.av.mu.Unlock()

	env.writeFakeClaudePID(t, 3001, childUUID, "/tmp/proj", nil)
	env.tmux.mu.Lock()
	env.tmux.sessions = []tmux.Session{
		{ID: "$30", Name: "agentmux-child", CreatedAt: 1700000030, CCProject: "agentmux"},
	}
	env.tmux.panes = []tmux.Pane{
		{SessionID: "$30", WindowID: "@30", WindowActive: true, PaneID: "%30", PaneActive: true, Command: "2.1.336", PID: 3001, CWD: "/tmp/proj"},
	}
	env.tmux.mu.Unlock()

	// 1. GET /api/tree -> Claude ghost root has profile_id="claude", profile_color="#D97706", node_key="av:<parentUUID>".
	recBefore := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
	if recBefore.Code != http.StatusOK {
		t.Fatalf("GET /api/tree (before) = %d %s", recBefore.Code, recBefore.Body.String())
	}
	var treeBefore tree.TreeResponse
	if err := json.Unmarshal(recBefore.Body.Bytes(), &treeBefore); err != nil {
		t.Fatal(err)
	}
	if len(treeBefore.Roots) != 1 {
		t.Fatalf("expected 1 root before revive, got %+v", treeBefore.Roots)
	}
	ghost := treeBefore.Roots[0]
	if ghost.Kind != "ghost" || ghost.AgentType != "claude" || ghost.ProfileID != "claude" ||
		ghost.ProfileColor != "#D97706" || ghost.NodeKey != "av:"+parentUUID || len(ghost.Children) != 1 {
		t.Fatalf("unexpected Claude ghost before revive: %+v", ghost)
	}

	// 2. POST /api/sessions/revive WITHOUT profile_id or agent_type -> probes AgentsView -> launches `claude --resume <parentUUID>`!
	recRev := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": parentUUID,
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
	})
	if recRev.Code != http.StatusOK {
		t.Fatalf("POST /api/sessions/revive (probed) = %d %s", recRev.Code, recRev.Body.String())
	}
	var revResp reviveResponse
	if err := json.Unmarshal(recRev.Body.Bytes(), &revResp); err != nil {
		t.Fatal(err)
	}
	if revResp.NodeKey != "av:"+parentUUID {
		t.Fatalf("revive NodeKey = %q, want %q", revResp.NodeKey, "av:"+parentUUID)
	}
	env.tmux.mu.Lock()
	revCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	env.tmux.mu.Unlock()
	if !strings.Contains(revCmd, "claude --resume ") || !strings.Contains(revCmd, parentUUID) || strings.Contains(revCmd, "claude-code:") {
		t.Fatalf("revive command = %q, want claude --resume with bare %s", revCmd, parentUUID)
	}

	// 3. Simulate the revived tmux pane actually running `claude --resume <parentUUID>` -> GET /api/tree merges cleanly!
	env.writeFakeClaudePID(t, 3002, parentUUID, "/tmp/proj", []string{"claude", "--resume", parentUUID})
	env.tmux.mu.Lock()
	for i := range env.tmux.panes {
		if env.tmux.panes[i].SessionID == revResp.TmuxSessionID {
			env.tmux.panes[i].Command = "2.1.336"
			env.tmux.panes[i].PID = 3002
		}
	}
	env.tmux.mu.Unlock()

	recAfter := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
	if recAfter.Code != http.StatusOK {
		t.Fatalf("GET /api/tree (after) = %d %s", recAfter.Code, recAfter.Body.String())
	}
	var treeAfter tree.TreeResponse
	if err := json.Unmarshal(recAfter.Body.Bytes(), &treeAfter); err != nil {
		t.Fatal(err)
	}
	if len(treeAfter.Roots) != 1 {
		t.Fatalf("expected 1 merged live root after revive (zero split), got %d: %+v", len(treeAfter.Roots), treeAfter.Roots)
	}
	merged := treeAfter.Roots[0]
	if merged.Kind != "live" || merged.NodeKey != "av:"+parentUUID || merged.TmuxSessionID != revResp.TmuxSessionID ||
		merged.ProfileID != "claude" || len(merged.Children) != 1 || merged.Children[0].NodeKey != "av:"+childUUID {
		t.Fatalf("unexpected merged live root after revive: %+v", merged)
	}

	// 4. Revive with explicit profile_id="claude" and legacy "claude-code:" prefix (on both av_session_id and raw_cid)
	// normalizes NodeKey and --resume argument to bare UUID.
	recLegacy := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "claude-code:" + legacyUUID,
		"raw_cid":       "claude-code:" + legacyUUID,
		"profile_id":    "claude",
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
	})
	if recLegacy.Code != http.StatusOK {
		t.Fatalf("POST /api/sessions/revive (legacy) = %d %s", recLegacy.Code, recLegacy.Body.String())
	}
	var legacyResp reviveResponse
	if err := json.Unmarshal(recLegacy.Body.Bytes(), &legacyResp); err != nil {
		t.Fatal(err)
	}
	if legacyResp.NodeKey != "av:"+legacyUUID {
		t.Fatalf("legacy claude-code revive NodeKey = %q, want bare %q", legacyResp.NodeKey, "av:"+legacyUUID)
	}
	env.tmux.mu.Lock()
	legacyCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	env.tmux.mu.Unlock()
	if !strings.Contains(legacyCmd, "claude --resume ") || !strings.Contains(legacyCmd, legacyUUID) || strings.Contains(legacyCmd, "claude-code:") {
		t.Fatalf("legacy revive command = %q, want claude --resume with bare %s", legacyCmd, legacyUUID)
	}
}

func TestMarkUnreadSessionEndpoint_AndJumpNextFlow(t *testing.T) {
	env := setupTestEnv(t)

	// Add a shell session ($20) and an agy session ($10) in fake tmux; do NOT pre-sync $20
	// so we also verify the ScanLiveSessions fallback in handleMarkUnreadSession.
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions, tmux.Session{
		ID:        "$20",
		Name:      "agentmux-shell",
		CreatedAt: 2000,
	})
	env.tmux.panes = append(env.tmux.panes, tmux.Pane{
		SessionID:    "$20",
		WindowID:     "@20",
		WindowActive: true,
		PaneID:       "%20",
		PaneActive:   true,
		Command:      "bash",
		CWD:          "/tmp/proj",
		PID:          2020,
	})
	env.tmux.mu.Unlock()

	// Invalid tmux ID -> 400
	recBad := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/bad-id/mark-unread", env.token, map[string]any{})
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("mark-unread bad id = %d %s, want 400", recBad.Code, recBad.Body.String())
	}

	// Nonexistent live session -> 404
	recMissing := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$999/mark-unread", env.token, map[string]any{})
	if recMissing.Code != http.StatusNotFound {
		t.Fatalf("mark-unread missing = %d %s, want 404", recMissing.Code, recMissing.Body.String())
	}

	// Mark $20 unread before any GET /api/tree call (exercises ScanLiveSessions fallback)
	recMark := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$20/mark-unread", env.token, map[string]any{
		"node_key": "tmux:$20:2000",
	})
	if recMark.Code != http.StatusOK {
		t.Fatalf("mark-unread $20 = %d %s", recMark.Code, recMark.Body.String())
	}
	var markResp struct {
		OK          bool   `json:"ok"`
		Marked      bool   `json:"marked"`
		State       string `json:"state"`
		UnreadDone  bool   `json:"unread_done"`
		UnreadCount int    `json:"unread_count"`
	}
	if err := json.Unmarshal(recMark.Body.Bytes(), &markResp); err != nil {
		t.Fatalf("decode mark-unread resp: %v", err)
	}
	if !markResp.OK || !markResp.Marked || markResp.State != state.StateDone || !markResp.UnreadDone || markResp.UnreadCount != 1 {
		t.Fatalf("unexpected mark-unread response: %+v", markResp)
	}

	// GET /api/jump-next returns $20
	recJump := doAuthReq(t, env.handler, http.MethodGet, "/api/jump-next", env.token, nil)
	if recJump.Code != http.StatusOK {
		t.Fatalf("jump-next = %d %s", recJump.Code, recJump.Body.String())
	}
	var jumpResp state.JumpTarget
	if err := json.Unmarshal(recJump.Body.Bytes(), &jumpResp); err != nil {
		t.Fatalf("decode jump-next: %v", err)
	}
	if jumpResp.TmuxSessionID != "$20" || jumpResp.State != state.StateDone {
		t.Fatalf("jump-next = %+v, want $20/done", jumpResp)
	}

	// GET /api/tree reflects unread_count = 1 and unread_done = true on $20
	recTree := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
	if recTree.Code != http.StatusOK {
		t.Fatalf("GET /api/tree = %d %s", recTree.Code, recTree.Body.String())
	}
	var treeResp tree.TreeResponse
	if err := json.Unmarshal(recTree.Body.Bytes(), &treeResp); err != nil {
		t.Fatalf("decode tree: %v", err)
	}
	if treeResp.UnreadCount != 1 {
		t.Fatalf("tree.UnreadCount = %d, want 1", treeResp.UnreadCount)
	}
	var foundShell *tree.TreeNode
	for _, r := range treeResp.Roots {
		if r.TmuxSessionID == "$20" {
			foundShell = r
			break
		}
	}
	if foundShell == nil || foundShell.State != state.StateDone || !foundShell.UnreadDone {
		t.Fatalf("expected $20 node to be done+unread in tree, got %+v", foundShell)
	}

	// Focusing $20 clears unread and restores shell state
	recFocus := doAuthReq(t, env.handler, http.MethodPost, "/api/focus", env.token, map[string]any{
		"client_id":       "web-1",
		"node_key":        foundShell.NodeKey,
		"tmux_session_id": "$20",
	})
	if recFocus.Code != http.StatusOK {
		t.Fatalf("POST /api/focus = %d %s", recFocus.Code, recFocus.Body.String())
	}
	var focusResp struct {
		UnreadCount int    `json:"unread_count"`
		State       string `json:"state"`
	}
	if err := json.Unmarshal(recFocus.Body.Bytes(), &focusResp); err != nil {
		t.Fatalf("decode focus resp: %v", err)
	}
	if focusResp.UnreadCount != 0 || focusResp.State != state.StateShell {
		t.Fatalf("focus resp = %+v, want unread_count=0 state=shell", focusResp)
	}
}

func TestReviveSession_AutoDetectAGYProfile_CustomCommand_AndShellMode(t *testing.T) {
	env := setupTestEnv(t)

	// Re-configure Registry with multi-account AGY directories under a clean temp root.
	agyRoot := t.TempDir()
	mainDir := filepath.Join(agyRoot, "main")
	profilesDir := filepath.Join(agyRoot, "agy-profiles")
	binDir := filepath.Join(agyRoot, "bin")
	for _, dir := range []string{
		filepath.Join(mainDir, "conversations"),
		filepath.Join(profilesDir, "acc2", "conversations"),
		filepath.Join(profilesDir, "acc4", "conversations"),
		binDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, bin := range []string{"agy", "agy2", "agy4"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cidAcc4 := "da5e2417-9a71-403e-9b0b-95fffd087fd4"
	if err := os.WriteFile(filepath.Join(profilesDir, "acc4", "conversations", cidAcc4+".db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	reg := provider.NewRegistry(
		provider.NewAGYProvider(provider.AGYOptions{
			MainDir:     mainDir,
			ProfilesDir: profilesDir,
			BinDir:      binDir,
			ProcRoot:    filepath.Join(agyRoot, "proc"),
		}),
		provider.NewClaudeProvider(filepath.Join(agyRoot, "proc")),
	)
	env.srv.deps.Registry = reg

	// 1. Revive WITHOUT profile_id -> auto-detects acc4 -> agy4 --resume <cidAcc4>
	recAuto := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "antigravity-cli:" + cidAcc4,
		"raw_cid":       cidAcc4,
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
	})
	if recAuto.Code != http.StatusOK {
		t.Fatalf("POST /api/sessions/revive (auto) = %d %s", recAuto.Code, recAuto.Body.String())
	}
	env.tmux.mu.Lock()
	autoCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	env.tmux.mu.Unlock()
	if !strings.Contains(autoCmd, filepath.Join(binDir, "agy4")) || !strings.Contains(autoCmd, "--resume") || !strings.Contains(autoCmd, cidAcc4) {
		t.Fatalf("auto-detected revive command = %q, want agy4 --resume %s", autoCmd, cidAcc4)
	}

	// 2. Revive with explicit profile_id="agy2" overrides auto-detection
	recExplicit := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "antigravity-cli:" + cidAcc4,
		"raw_cid":       cidAcc4,
		"profile_id":    "agy2",
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
	})
	if recExplicit.Code != http.StatusOK {
		t.Fatalf("POST /api/sessions/revive (explicit) = %d %s", recExplicit.Code, recExplicit.Body.String())
	}
	env.tmux.mu.Lock()
	explicitCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	env.tmux.mu.Unlock()
	if !strings.Contains(explicitCmd, filepath.Join(binDir, "agy2")) || !strings.Contains(explicitCmd, cidAcc4) {
		t.Fatalf("explicit profile revive command = %q, want agy2 --resume %s", explicitCmd, cidAcc4)
	}

	// 3. Revive with custom command in direct mode
	customCmd := "AGY4_PROXY_PROFILE=none agy4 --resume " + cidAcc4 + " --model pro"
	recCustom := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "antigravity-cli:" + cidAcc4,
		"raw_cid":       cidAcc4,
		"profile_id":    "agy4",
		"command":       customCmd,
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
	})
	if recCustom.Code != http.StatusOK {
		t.Fatalf("POST /api/sessions/revive (custom) = %d %s", recCustom.Code, recCustom.Body.String())
	}
	env.tmux.mu.Lock()
	gotCustomCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	env.tmux.mu.Unlock()
	if !strings.Contains(gotCustomCmd, customCmd) || !strings.Contains(gotCustomCmd, "[agentmux] exited with status") {
		t.Fatalf("custom direct revive command = %q, want resilient wrapper around %q", gotCustomCmd, customCmd)
	}

	// 4. Revive in shell mode with workspace_id -> opens plain shell, returns tmux nodeKey, adds workspace member, and prefills command
	ws, err := env.st.CreateWorkspace(context.Background(), store.Workspace{Name: "ReviveWS", Color: "#00838F"})
	if err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	recShell := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "antigravity-cli:" + cidAcc4,
		"raw_cid":       cidAcc4,
		"profile_id":    "agy4",
		"launch_mode":   "shell",
		"command":       customCmd,
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
		"workspace_id":  ws.ID,
	})
	if recShell.Code != http.StatusOK {
		t.Fatalf("POST /api/sessions/revive (shell) = %d %s", recShell.Code, recShell.Body.String())
	}
	var shellResp reviveResponse
	if err := json.Unmarshal(recShell.Body.Bytes(), &shellResp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(shellResp.NodeKey, "tmux:"+shellResp.TmuxSessionID+":") {
		t.Fatalf("shell revive NodeKey = %q, want tmux:%s:...", shellResp.NodeKey, shellResp.TmuxSessionID)
	}
	env.tmux.mu.Lock()
	shellCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	env.tmux.mu.Unlock()
	if shellCmd != "" {
		t.Fatalf("shell mode revive Command = %q, want empty string", shellCmd)
	}

	// Verify workspace membership was recorded
	gotWS, err := env.st.GetWorkspace(context.Background(), ws.ID)
	if err != nil {
		t.Fatalf("get workspace: %v", err)
	}
	foundMember := false
	for _, m := range gotWS.Members {
		if m.TmuxSessionID == shellResp.TmuxSessionID && m.AVSessionID == "antigravity-cli:"+cidAcc4 {
			foundMember = true
			break
		}
	}
	if !foundMember {
		t.Fatalf("expected revived session %s in workspace members, got %+v", shellResp.TmuxSessionID, gotWS.Members)
	}

	// Wait briefly for prefillWhenReady goroutine to send keys in shell mode
	deadline := time.Now().Add(2 * time.Second)
	var prefilled string
	for time.Now().Before(deadline) {
		env.tmux.mu.Lock()
		for _, call := range env.tmux.sendLiteral {
			if strings.Contains(call[1], customCmd) {
				prefilled = call[1]
				break
			}
		}
		env.tmux.mu.Unlock()
		if prefilled != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if prefilled != customCmd {
		t.Fatalf("expected shell mode prefill %q, got %q", customCmd, prefilled)
	}

	// 5. Reject command containing NUL byte
	recBad := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "antigravity-cli:" + cidAcc4,
		"raw_cid":       cidAcc4,
		"command":       "agy4 --resume \x00bad",
	})
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for NUL command, got %d %s", recBad.Code, recBad.Body.String())
	}
}

func TestHighlightSessionEndpoint_TreeProjectionAndValidation(t *testing.T) {
	env := setupTestEnv(t)

	// Add a quiet shell session ($21) without pre-syncing to exercise the ScanLiveSessions fallback.
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions, tmux.Session{
		ID:        "$21",
		Name:      "bg-monitor-shell",
		CreatedAt: 2100,
	})
	env.tmux.panes = append(env.tmux.panes, tmux.Pane{
		SessionID:    "$21",
		WindowID:     "@21",
		WindowActive: true,
		PaneID:       "%21",
		PaneActive:   true,
		Command:      "bash",
		CWD:          "/tmp/proj",
		PID:          2121,
	})
	env.tmux.mu.Unlock()

	// Invalid tmux ID -> 400
	recBadID := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/bad-id/highlight", env.token, map[string]any{
		"highlighted": true,
	})
	if recBadID.Code != http.StatusBadRequest {
		t.Fatalf("highlight bad id = %d %s, want 400", recBadID.Code, recBadID.Body.String())
	}

	// Missing highlighted bool -> 400
	recMissingField := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$21/highlight", env.token, map[string]any{})
	if recMissingField.Code != http.StatusBadRequest {
		t.Fatalf("highlight missing field = %d %s, want 400", recMissingField.Code, recMissingField.Body.String())
	}

	// Unknown live session -> 404
	recNotFound := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$999/highlight", env.token, map[string]any{
		"highlighted": true,
	})
	if recNotFound.Code != http.StatusNotFound {
		t.Fatalf("highlight unknown session = %d %s, want 404", recNotFound.Code, recNotFound.Body.String())
	}

	// Highlight $21 before GET /api/tree (exercises ScanLiveSessions fallback)
	recOn := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$21/highlight", env.token, map[string]any{
		"node_key":    "tmux:$21:2100",
		"highlighted": true,
	})
	if recOn.Code != http.StatusOK {
		t.Fatalf("highlight $21 on = %d %s", recOn.Code, recOn.Body.String())
	}
	var resp struct {
		OK          bool   `json:"ok"`
		Changed     bool   `json:"changed"`
		Highlighted bool   `json:"highlighted"`
		State       string `json:"state"`
		UnreadCount int    `json:"unread_count"`
	}
	if err := json.Unmarshal(recOn.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode highlight resp: %v", err)
	}
	if !resp.OK || !resp.Changed || !resp.Highlighted || resp.State != state.StateShell || resp.UnreadCount != 0 {
		t.Fatalf("unexpected highlight on response: %+v", resp)
	}

	// GET /api/tree shows highlighted=true on $21 with unread_count=0
	findNode := func(tmuxID string) *tree.TreeNode {
		t.Helper()
		recTree := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
		if recTree.Code != http.StatusOK {
			t.Fatalf("GET /api/tree = %d %s", recTree.Code, recTree.Body.String())
		}
		var treeResp tree.TreeResponse
		if err := json.Unmarshal(recTree.Body.Bytes(), &treeResp); err != nil {
			t.Fatalf("decode tree: %v", err)
		}
		if treeResp.UnreadCount != 0 {
			t.Fatalf("tree.UnreadCount = %d, want 0", treeResp.UnreadCount)
		}
		for _, r := range treeResp.Roots {
			if r.TmuxSessionID == tmuxID {
				return r
			}
		}
		return nil
	}

	node := findNode("$21")
	if node == nil || !node.Highlighted || node.State != state.StateShell {
		t.Fatalf("expected $21 in tree with highlighted=true and state=shell, got %+v", node)
	}

	// Turn highlight off -> 200 and GET /api/tree reflects highlighted=false
	recOff := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$21/highlight", env.token, map[string]any{
		"node_key":    "tmux:$21:2100",
		"highlighted": false,
	})
	if recOff.Code != http.StatusOK {
		t.Fatalf("highlight $21 off = %d %s", recOff.Code, recOff.Body.String())
	}
	resp = struct {
		OK          bool   `json:"ok"`
		Changed     bool   `json:"changed"`
		Highlighted bool   `json:"highlighted"`
		State       string `json:"state"`
		UnreadCount int    `json:"unread_count"`
	}{}
	if err := json.Unmarshal(recOff.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode highlight off resp: %v", err)
	}
	if !resp.OK || !resp.Changed || resp.Highlighted {
		t.Fatalf("unexpected highlight off response: %+v", resp)
	}
	node = findNode("$21")
	if node == nil || node.Highlighted {
		t.Fatalf("expected $21 in tree with highlighted=false, got %+v", node)
	}
}
