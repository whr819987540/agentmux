package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// POST /api/sessions/{tmuxID}/sync-continuation pushes a failed relation again.
func TestSyncSessionContinuationHandler(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions, tmux.Session{ID: "$41", Name: "late-child", CreatedAt: 4100})
	env.tmux.mu.Unlock()

	id, err := env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$41", TmuxSessionName: "late-child", TmuxCreatedAt: 4100, AgentType: "claude",
		ChildCID: "child-41", ChildAVSessionID: "child-41", ParentAVSessionID: "parent-41",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.st.MarkPendingContinuationFailed(ctx, id, "timed out waiting for agentsview ingestion (404)"); err != nil {
		t.Fatal(err)
	}

	decode := func(code int, body []byte) map[string]string {
		t.Helper()
		if code != http.StatusOK {
			t.Fatalf("status = %d, body %s", code, body)
		}
		var out map[string]string
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// AgentsView still answers 404: pending again.
	env.av.mu.Lock()
	env.av.putErr = &agentsview.APIError{StatusCode: http.StatusNotFound}
	env.av.mu.Unlock()
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$41/sync-continuation", env.token, map[string]any{"tmux_created_at": 4100})
	if got := decode(rec.Code, rec.Body.Bytes()); got["status"] != "pending" {
		t.Fatalf("want pending, got %v", got)
	}

	// Ingested now: synced, pushed with the stored pair.
	env.av.mu.Lock()
	env.av.putErr = nil
	env.av.putCalls = nil
	env.av.mu.Unlock()
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$41/sync-continuation", env.token, nil)
	if got := decode(rec.Code, rec.Body.Bytes()); got["status"] != "synced" {
		t.Fatalf("want synced, got %v", got)
	}
	env.av.mu.Lock()
	calls := append([][2]string(nil), env.av.putCalls...)
	env.av.mu.Unlock()
	if len(calls) != 1 || calls[0] != [2]string{"child-41", "parent-41"} {
		t.Fatalf("put calls = %v", calls)
	}

	// Nothing unsynced left.
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$41/sync-continuation", env.token, nil)
	if got := decode(rec.Code, rec.Body.Bytes()); got["status"] != "cleared" {
		t.Fatalf("want cleared, got %v", got)
	}

	// A 400 on the manual push is reported with its error.
	id2, err := env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$42", TmuxSessionName: "bad", TmuxCreatedAt: 4200, AgentType: "claude",
		ChildCID: "child-42", ChildAVSessionID: "child-42", ParentAVSessionID: "parent-42",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.st.MarkPendingContinuationFailed(ctx, id2, "timed out waiting for agentsview ingestion (404)"); err != nil {
		t.Fatal(err)
	}
	env.av.mu.Lock()
	env.av.putErr = &agentsview.APIError{StatusCode: http.StatusBadRequest, Message: "cycle"}
	env.av.mu.Unlock()
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/$42/sync-continuation", env.token, nil)
	got := decode(rec.Code, rec.Body.Bytes())
	if got["status"] != "failed" || got["error"] == "" {
		t.Fatalf("want failed with error, got %v", got)
	}

	// Bad tmux ID.
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/nope/sync-continuation", env.token, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad tmux id status = %d", rec.Code)
	}
}
