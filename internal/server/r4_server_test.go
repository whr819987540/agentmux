package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/store"
)

func noteAnchor(t *testing.T, st *store.Store, id string) store.NoteAnchor {
	t.Helper()
	n, err := st.GetNote(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return n.Anchor
}

// R4-server-03 / R4-tree-09: a restored session kept its workspaces and its place, but
// its notes stayed anchored to the lost tmux session and became orphans.
func TestR4_RestoreMovesNotesToTheNewSession(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	const cid = "11111111-2222-4333-8444-666666666666"

	shell := addLostArchive(t, env.st, store.SessionArchive{
		TmuxSessionID: "$70", TmuxCreatedAt: 1600000070, SessionName: "scratch", AgentType: "shell", CWD: env.dataDir,
	})
	// The conversation of $71 already runs again in $72: restoring $71 starts nothing.
	claude := addLostArchive(t, env.st, store.SessionArchive{
		TmuxSessionID: "$71", TmuxCreatedAt: 1600000071, SessionName: "claude-old", AgentType: "claude", ProfileID: "claude",
		RawCID: cid, CWD: env.dataDir,
	})
	if err := env.st.RecordSessionLaunch(ctx, store.SessionArchive{
		TmuxSessionID: "$72", TmuxCreatedAt: 1600000072, SessionName: "claude-new", AgentType: "claude", ProfileID: "claude", RawCID: cid,
	}, time.Now()); err != nil {
		t.Fatal(err)
	}

	addNote := func(anchor store.NoteAnchor) string {
		t.Helper()
		n, err := env.st.CreateNote(ctx, anchor, "n", "text")
		if err != nil {
			t.Fatal(err)
		}
		return n.ID
	}
	onShell := addNote(store.NoteAnchor{TmuxSessionID: "$70", TmuxCreatedAt: 1600000070, Title: "scratch"})
	onClaude := addNote(store.NoteAnchor{TmuxSessionID: "$71", TmuxCreatedAt: 1600000071})
	otherGeneration := addNote(store.NoteAnchor{TmuxSessionID: "$70", TmuxCreatedAt: 1500000070})
	// The poller stopped looking for conversation IDs when $70 and $71 disappeared.
	env.st.SettleNotesAVBackfill(env.st.NoteAnchorGen())

	_, events, cancel := env.sm.Subscribe()
	defer cancel()
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{"ids": []int64{shell.ID, claude.ID}})
	var resp restoreArchiveResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil || resp.Failed != 0 || len(resp.Results) != 2 {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}

	live := liveSessionByName(t, env, "scratch")
	if a := noteAnchor(t, env.st, onShell); a.TmuxSessionID != live.ID || a.TmuxCreatedAt != live.CreatedAt || a.Title != "scratch" {
		t.Fatalf("note of the restored shell is anchored to %+v, want %s/%d", a, live.ID, live.CreatedAt)
	}
	if a := noteAnchor(t, env.st, onClaude); a.TmuxSessionID != "$72" || a.TmuxCreatedAt != 1600000072 {
		t.Fatalf("note of the conversation running elsewhere is anchored to %+v, want $72", a)
	}
	if a := noteAnchor(t, env.st, otherGeneration); a.TmuxSessionID != "$70" || a.TmuxCreatedAt != 1500000070 {
		t.Fatalf("note of another $70 moved to %+v", a)
	}
	expectNotesEvent(t, events, "reanchored")

	// The poller looks for the conversation IDs of the new sessions again.
	awaiting, err := env.st.NotesAwaitingAVID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[store.TmuxIdentity]bool{}
	for _, id := range awaiting {
		found[id] = true
	}
	if !found[store.TmuxIdentity{TmuxSessionID: live.ID, TmuxCreatedAt: live.CreatedAt}] || !found[store.TmuxIdentity{TmuxSessionID: "$72", TmuxCreatedAt: 1600000072}] {
		t.Fatalf("notes awaiting a conversation ID = %+v, want the new sessions", awaiting)
	}
}

// R4-server-06: a PostToolUse event with a large tool_response (a screenshot as base64)
// was cut at 1 MiB and rejected as malformed JSON.
func TestR4_LargeHookPayload(t *testing.T) {
	env := setupTestEnv(t)
	post := func(responseBytes int) *httptest.ResponseRecorder {
		body := `{"hook_event_name":"PostToolUse","session_id":"s-1","tool_name":"Read","tool_response":"` + strings.Repeat("A", responseBytes) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/hooks/claude", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:40000"
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := post(5 << 20); rec.Code != http.StatusOK {
		t.Fatalf("5 MiB hook = %d %s, want 200", rec.Code, rec.Body.String())
	}
	if rec := post(16 << 20); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("hook over 16 MiB = %d %s, want 413", rec.Code, rec.Body.String())
	}
}
