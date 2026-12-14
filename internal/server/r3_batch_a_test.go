package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/whr-pc/agentmux/internal/pty"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// cancelAfterTmux cancels the request context right after tmux acted (the browser
// closed the page, the network dropped, or AgentMux began shutting down).
type cancelAfterTmux struct {
	*mockTmux
	cancel  context.CancelFunc
	newErr  error
	mu      sync.Mutex
	newSeen int
}

func (c *cancelAfterTmux) NewSession(ctx context.Context, opts tmux.NewSessionOpts) (tmux.Session, error) {
	c.mu.Lock()
	c.newSeen++
	c.mu.Unlock()
	if c.newErr != nil {
		return tmux.Session{}, c.newErr
	}
	s, err := c.mockTmux.NewSession(ctx, opts)
	if c.cancel != nil {
		c.cancel()
	}
	return s, err
}

func (c *cancelAfterTmux) KillSession(ctx context.Context, tmuxID string) error {
	err := c.mockTmux.KillSession(ctx, tmuxID)
	if c.cancel != nil {
		c.cancel()
	}
	return err
}

const testCID = "11111111-2222-4333-8444-555555555555"

func lostClaude(t *testing.T, env *testEnv, id string, created int64, name string) store.SessionArchive {
	t.Helper()
	return addLostArchive(t, env.st, store.SessionArchive{
		TmuxSessionID: id, TmuxCreatedAt: created, SessionName: name, NameOrigin: "manual:" + name,
		Project: "agentmux", CWD: env.dataDir, AgentType: "claude", ProfileID: "claude",
		AVSessionID: testCID, RawCID: testCID,
	})
}

// R3-M-01: the restore's bookkeeping ran on the request context. A request
// cancelled once tmux had created the session left the row lost, and restoring it
// again started a second agent resuming the same conversation.
func TestRestoreCancelledAfterNewSessionStillRecordsTheRestore(t *testing.T) {
	env := setupTestEnv(t)
	row := lostClaude(t, env, "$1", 1600000001, "fix-login")

	reqCtx, cancel := context.WithCancel(context.Background())
	env.srv.deps.Tmux = &cancelAfterTmux{mockTmux: env.tmux, cancel: cancel}
	res, err := env.srv.restoreArchivedSessions(reqCtx, []int64{row.ID}, false, nil)
	if err != nil || len(res) != 1 || !res[0].OK {
		t.Fatalf("restore = %+v, %v", res, err)
	}
	live := liveSessionByName(t, env, "fix-login")
	if got := archiveRow(t, env.st, "$1", 1600000001); got.Status != store.ArchiveRestored || got.RestoredTmuxSessionID != live.ID {
		t.Fatalf("row after a cancelled restore request = %+v", got)
	}
	if got := archiveRow(t, env.st, live.ID, live.CreatedAt); got.Status != store.ArchiveActive || got.LaunchSource != store.LaunchSourceRestore {
		t.Fatalf("restored session not archived: %+v", got)
	}

	env.srv.deps.Tmux = env.tmux
	res2, _ := env.srv.restoreArchivedSessions(context.Background(), []int64{row.ID}, false, nil)
	if len(res2) != 1 || res2[0].OK || len(env.tmux.newCalls) != 1 {
		t.Fatalf("second restore = %+v (new-session calls %d), want refused", res2, len(env.tmux.newCalls))
	}
}

// R3-M-01: a conversation that already runs (revived from the tree, or restored
// from another lost row) is not resumed a second time; the lost row resolves to
// the running session.
func TestRestoreDoesNotResumeAConversationThatAlreadyRuns(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	row := lostClaude(t, env, "$1", 1600000001, "fix-login")
	// The user revived the conversation by hand in the new server.
	if err := env.st.RecordSessionLaunch(ctx, store.SessionArchive{
		TmuxSessionID: "$10", TmuxCreatedAt: 1700000010, SessionName: "agentmux-1", AgentType: "claude",
		ProfileID: "claude", AVSessionID: testCID, RawCID: testCID, LaunchSource: store.LaunchSourceRevive,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}

	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{"all": true})
	var resp restoreArchiveResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}
	if len(env.tmux.newCalls) != 0 {
		t.Fatalf("conversation resumed again: %+v", env.tmux.newCalls)
	}
	if resp.Restored != 1 || len(resp.Results) != 1 || !resp.Results[0].AlreadyRunning || resp.Results[0].TmuxSessionID != "$10" {
		t.Fatalf("restore response = %+v", resp)
	}
	if got := archiveRow(t, env.st, row.TmuxSessionID, row.TmuxCreatedAt); got.Status != store.ArchiveRestored || got.RestoredTmuxSessionID != "$10" {
		t.Fatalf("lost row = %+v, want restored into the running $10", got)
	}
}

// R3-M-01: several lost generations of one conversation are restored once, from
// the newest generation; the older rows resolve to that session.
func TestRestoreSameConversationOnlyOnceFromTheNewestGeneration(t *testing.T) {
	env := setupTestEnv(t)
	older := lostClaude(t, env, "$1", 1600000001, "first-try")
	newer := lostClaude(t, env, "$4", 1650000004, "second-try")

	res, err := env.srv.restoreArchivedSessions(context.Background(), nil, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(env.tmux.newCalls) != 1 || env.tmux.newCalls[0].Name != "second-try" {
		t.Fatalf("new-session calls = %+v, want one for the newest generation", env.tmux.newCalls)
	}
	live := liveSessionByName(t, env, "second-try")
	for _, r := range []store.SessionArchive{older, newer} {
		if got := archiveRow(t, env.st, r.TmuxSessionID, r.TmuxCreatedAt); got.Status != store.ArchiveRestored || got.RestoredTmuxSessionID != live.ID {
			t.Fatalf("row %s = %+v, want restored into %s", r.TmuxSessionID, got, live.ID)
		}
	}
	if len(res) != 2 || !res[0].OK || !res[1].OK {
		t.Fatalf("results = %+v", res)
	}
}

// R3-M-01: a restore that fails to create its tmux session hands the row back.
func TestRestoreReleasesTheRowWhenNewSessionFails(t *testing.T) {
	env := setupTestEnv(t)
	row := lostClaude(t, env, "$1", 1600000001, "fix-login")
	env.srv.deps.Tmux = &cancelAfterTmux{mockTmux: env.tmux, newErr: errors.New("tmux: server exited unexpectedly")}
	res, err := env.srv.restoreArchivedSessions(context.Background(), []int64{row.ID}, false, nil)
	if err != nil || len(res) != 1 || res[0].OK || !strings.Contains(res[0].Error, "create tmux session") {
		t.Fatalf("restore = %+v, %v", res, err)
	}
	if got := archiveRow(t, env.st, "$1", 1600000001); got.Status != store.ArchiveLost {
		t.Fatalf("row after a failed restore = %+v, want lost", got)
	}
}

// R3-M-01: derive and kill finish their bookkeeping after tmux acted even when the
// request is cancelled.
func TestDeriveAndKillBookkeepingSurvivesCancelledRequest(t *testing.T) {
	env := setupTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	env.srv.deps.Tmux = &cancelAfterTmux{mockTmux: env.tmux, cancel: cancel}
	body := strings.NewReader(`{"parent_av_session_id":"antigravity-cli:parent-1","project":"agentmux","agent_type":"agy","profile_id":"agy","name":"child-task"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/sessions/derive", body).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+env.token)
	req.Header.Set("Content-Type", "application/json")
	env.handler.ServeHTTP(httptest.NewRecorder(), req)

	child := liveSessionByName(t, env, "child-task")
	if got := archiveRow(t, env.st, child.ID, child.CreatedAt); got.LaunchSource != store.LaunchSourceDerive {
		t.Fatalf("derived session not archived: %+v", got)
	}
	pend, _ := env.st.ListPendingContinuations(context.Background())
	if len(pend) != 1 || pend[0].TmuxSessionID != child.ID || pend[0].ParentAVSessionID != "antigravity-cli:parent-1" {
		t.Fatalf("pending continuation after a cancelled derive = %+v", pend)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	env.srv.deps.Tmux = &cancelAfterTmux{mockTmux: env.tmux, cancel: cancel2}
	req = httptest.NewRequest(http.MethodDelete, "/api/sessions/"+child.ID, nil).WithContext(ctx2)
	req.Header.Set("Authorization", "Bearer "+env.token)
	env.handler.ServeHTTP(httptest.NewRecorder(), req)
	if got := archiveRow(t, env.st, child.ID, child.CreatedAt); got.Status != store.ArchiveKilled {
		t.Fatalf("killed session after a cancelled request = %+v, want killed", got)
	}
}

// R3-M-04: /ws/pty/{tmuxID} takes an optional created_at (the tree node's
// tmux_created_at, Unix seconds). When it does not match the session that now owns
// the tmux ID (a new tmux server reused "$N"), the connection is closed exactly as
// for a session that ended: a {"type":"closed","reason":"session_ended"} frame,
// then close code 1000 with reason "session_ended". Without the parameter nothing
// changes.
func TestPTYWebSocketCreatedAtGuard(t *testing.T) {
	env := setupTestEnv(t)
	var attached []string
	var attachMu sync.Mutex
	env.srv.deps.PTYManager = pty.NewManagerWithStarter(func(_ context.Context, tmuxID string, _, _ uint16) (pty.Session, error) {
		attachMu.Lock()
		attached = append(attached, tmuxID)
		attachMu.Unlock()
		return newStubPTYSession(), nil
	})
	ts := httptest.NewServer(env.handler)
	defer ts.Close()
	base := "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/pty/$10?cols=80&rows=24&token=" + env.token

	dial := func(t *testing.T, query string) *websocket.Conn {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, _, err := websocket.Dial(ctx, base+query, nil)
		if err != nil {
			t.Fatalf("dial %s: %v", query, err)
		}
		return c
	}
	expectBridge := func(t *testing.T, c *websocket.Conn) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
			t.Fatalf("write ping: %v", err)
		}
		if _, data, err := c.Read(ctx); err != nil || !strings.Contains(string(data), `"pong"`) {
			t.Fatalf("bridge not attached: %q %v", data, err)
		}
		_ = c.Close(websocket.StatusNormalClosure, "")
	}

	t.Run("stale generation", func(t *testing.T) {
		c := dial(t, "&created_at=1600000010")
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		mt, data, err := c.Read(ctx)
		if err != nil || mt != websocket.MessageText || string(data) != `{"type":"closed","reason":"session_ended"}` {
			t.Fatalf("first frame = %v %q %v", mt, data, err)
		}
		_, _, err = c.Read(ctx)
		var ce websocket.CloseError
		if !errors.As(err, &ce) || ce.Code != websocket.StatusNormalClosure || ce.Reason != "session_ended" {
			t.Fatalf("close = %v, want 1000 session_ended", err)
		}
	})
	t.Run("missing session", func(t *testing.T) {
		c, _, err := websocket.Dial(context.Background(), strings.Replace(base, "$10", "$99", 1)+"&created_at=1700000099", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, data, err := c.Read(ctx); err != nil || !strings.Contains(string(data), `"session_ended"`) {
			t.Fatalf("first frame = %q %v", data, err)
		}
	})
	attachMu.Lock()
	rejected := len(attached)
	attachMu.Unlock()
	if rejected != 0 {
		t.Fatalf("stale / missing generations were attached: %v", attached)
	}
	t.Run("matching generation", func(t *testing.T) { expectBridge(t, dial(t, "&created_at=1700000010")) })
	t.Run("no parameter", func(t *testing.T) { expectBridge(t, dial(t, "")) })
	t.Run("unparsable parameter is ignored", func(t *testing.T) { expectBridge(t, dial(t, "&created_at=abc")) })
}
