package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

func expectNotesEvent(t *testing.T, ch <-chan state.SSEEvent, reason string) state.NotesUpdatedPayload {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case evt, ok := <-ch:
			if !ok {
				t.Fatal("SSE channel closed")
			}
			if evt.Event != "notes_updated" {
				continue
			}
			p, ok := evt.Data.(state.NotesUpdatedPayload)
			if !ok {
				t.Fatalf("notes_updated payload type %T", evt.Data)
			}
			if p.Reason != reason {
				t.Fatalf("notes_updated reason = %q, want %q", p.Reason, reason)
			}
			return p
		case <-deadline:
			t.Fatalf("no notes_updated %q event", reason)
		}
	}
}

func TestNotesAPI_CRUDConflictAndEvents(t *testing.T) {
	env := setupTestEnv(t)
	_, events, cancel := env.sm.Subscribe()
	defer cancel()

	// Anchor required.
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/notes", env.token, map[string]any{"title": "x"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST without anchor = %d %s", rec.Code, rec.Body.String())
	}

	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/notes", env.token, map[string]any{
		"anchor":    map[string]any{"tmux_session_id": "$10", "tmux_created_at": 1700000010, "title": "agentmux-1"},
		"title":     "设计笔记",
		"content":   "# Hello",
		"client_id": "c1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/notes = %d %s", rec.Code, rec.Body.String())
	}
	var created store.Note
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.Revision != 1 || created.Content != "# Hello" || created.Anchor.TmuxSessionID != "$10" {
		t.Fatalf("created = %+v", created)
	}
	if p := expectNotesEvent(t, events, "created"); p.NoteID != created.ID || p.ClientID != "c1" {
		t.Fatalf("created event = %+v", p)
	}

	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/notes", env.token, nil)
	var list struct {
		Notes []map[string]any `json:"notes"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != http.StatusOK || len(list.Notes) != 1 {
		t.Fatalf("GET /api/notes = %d %s", rec.Code, rec.Body.String())
	}
	if _, hasContent := list.Notes[0]["content"]; hasContent {
		t.Fatal("note list must not carry content")
	}

	rec = doAuthReq(t, env.handler, http.MethodPatch, "/api/notes/"+created.ID, env.token, map[string]any{
		"content": "# Hello\n\n- [x] done",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PATCH without base_revision = %d", rec.Code)
	}

	rec = doAuthReq(t, env.handler, http.MethodPatch, "/api/notes/"+created.ID, env.token, map[string]any{
		"base_revision": 1,
		"content":       "# Hello\n\n- [x] done",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s", rec.Code, rec.Body.String())
	}
	if p := expectNotesEvent(t, events, "updated"); p.Revision != 2 {
		t.Fatalf("updated event = %+v", p)
	}

	rec = doAuthReq(t, env.handler, http.MethodPatch, "/api/notes/"+created.ID, env.token, map[string]any{
		"base_revision": 1,
		"content":       "stale",
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale PATCH = %d %s", rec.Code, rec.Body.String())
	}
	var conflict struct {
		Current store.Note `json:"current"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &conflict)
	if conflict.Current.Revision != 2 || !strings.Contains(conflict.Current.Content, "[x] done") {
		t.Fatalf("conflict body = %s", rec.Body.String())
	}

	rec = doAuthReq(t, env.handler, http.MethodPatch, "/api/notes/"+created.ID, env.token, map[string]any{
		"base_revision": 2,
		"anchor":        map[string]any{"av_session_id": "claude:x", "title": "other"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("re-anchor PATCH = %d %s", rec.Code, rec.Body.String())
	}
	expectNotesEvent(t, events, "reanchored")

	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/notes/"+created.ID, env.token, nil)
	var got store.Note
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != http.StatusOK || got.Anchor.AVSessionID != "claude:x" || got.Anchor.TmuxSessionID != "" || got.Revision != 3 {
		t.Fatalf("GET note = %d %+v", rec.Code, got)
	}

	rec = doAuthReq(t, env.handler, http.MethodDelete, "/api/notes/"+created.ID+"?client_id=c1", env.token, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d", rec.Code)
	}
	expectNotesEvent(t, events, "deleted")

	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/notes/"+created.ID, env.token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET deleted = %d", rec.Code)
	}
}

func TestNotesAPI_RequiresAuthAndLimitsSize(t *testing.T) {
	env := setupTestEnv(t)
	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/notes", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/notes = %d", rec.Code)
	}
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/notes", env.token, map[string]any{
		"anchor":  map[string]any{"av_session_id": "claude:a"},
		"content": strings.Repeat("a", store.MaxNoteBytes+1),
	})
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized note = %d %s", rec.Code, rec.Body.String())
	}
}
