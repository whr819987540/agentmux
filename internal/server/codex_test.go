package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
)

func TestCodexDeriveReviveHooksAndDiagnostics(t *testing.T) {
	env := setupTestEnv(t)
	threadID := "019d0000-0000-7000-8000-000000000001"
	rolloutID := "019d0000-0000-7000-8000-000000000099"
	revertAVID := "codex:" + threadID + "_" + rolloutID

	env.av.sessions[revertAVID] = agentsview.Session{
		ID:           revertAVID,
		Agent:        "codex",
		Project:      "agentmux",
		FirstMessage: "Fix Codex support",
		CWD:          "/tmp/proj",
	}

	// 1. Derive a Codex child session from a Codex parent creates a pending continuation.
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"agent_type":           "codex",
		"parent_av_session_id": revertAVID,
		"cwd":                  "/tmp/proj",
		"project":              "agentmux",
		"initial_task":         "Run tests",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("derive codex = %d (%s)", rec.Code, rec.Body.String())
	}
	var deriveResp deriveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &deriveResp); err != nil {
		t.Fatal(err)
	}
	if deriveResp.PendingContinuationID == 0 {
		t.Fatalf("expected pending continuation for derived codex session, got %+v", deriveResp)
	}
	if len(env.tmux.newCalls) == 0 || !strings.Contains(env.tmux.newCalls[0].Command, "codex ") {
		t.Fatalf("derive command = %+v", env.tmux.newCalls)
	}

	// 2. Revive a Codex revert-page ghost session uses `codex resume <threadID>` (not --resume).
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": revertAVID,
		"cwd":           "/tmp/proj",
		"project":       "agentmux",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("revive codex = %d (%s)", rec.Code, rec.Body.String())
	}
	lastCmd := env.tmux.newCalls[len(env.tmux.newCalls)-1].Command
	if !strings.Contains(lastCmd, "codex resume ") || !strings.Contains(lastCmd, threadID) || strings.Contains(lastCmd, "--resume") || strings.Contains(lastCmd, rolloutID) {
		t.Fatalf("revive codex command = %q", lastCmd)
	}

	// 3. POST /api/hooks/codex accepts Codex hook payloads and shows up in /api/diagnostics.
	hookReq := httptest.NewRequest(http.MethodPost, "/api/hooks/codex", strings.NewReader(`{"hook_event_name":"Interrupt","session_id":"`+threadID+`"}`))
	hookReq.Header.Set("Content-Type", "application/json")
	hookReq.RemoteAddr = "127.0.0.1:41234"
	if hrec := serve(env.handler, hookReq); hrec.Code != http.StatusOK {
		t.Fatalf("codex hook = %d (%s)", hrec.Code, hrec.Body.String())
	}

	diagRec := doAuthReq(t, env.handler, http.MethodGet, "/api/diagnostics", env.token, nil)
	if diagRec.Code != http.StatusOK {
		t.Fatalf("diagnostics = %d (%s)", diagRec.Code, diagRec.Body.String())
	}
	var diag diagnosticsResponse
	if err := json.Unmarshal(diagRec.Body.Bytes(), &diag); err != nil {
		t.Fatal(err)
	}
	if c, ok := diag.Hooks["codex"]; !ok || c.LastHookAt == "" {
		t.Fatalf("diagnostics hooks = %+v, want codex with LastHookAt", diag.Hooks)
	}
}
