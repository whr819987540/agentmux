package server

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

func expectFoldersEvent(t *testing.T, ch <-chan state.SSEEvent, reason string) state.FoldersUpdatedPayload {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case evt, ok := <-ch:
			if !ok {
				t.Fatal("SSE channel closed")
			}
			if evt.Event != "folders_updated" {
				continue
			}
			p, ok := evt.Data.(state.FoldersUpdatedPayload)
			if !ok {
				t.Fatalf("folders_updated payload type %T", evt.Data)
			}
			if p.Reason != reason {
				t.Fatalf("folders_updated reason = %q, want %q", p.Reason, reason)
			}
			return p
		case <-deadline:
			t.Fatalf("no folders_updated %q event", reason)
		}
	}
}

func TestFoldersAPI_CRUDReorderMembershipAndEvents(t *testing.T) {
	env := setupTestEnv(t)
	_, events, cancel := env.sm.Subscribe()
	defer cancel()

	// Initial empty list.
	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/folders", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/folders = %d %s", rec.Code, rec.Body.String())
	}
	var snap store.FolderSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Folders) != 0 || len(snap.Items) != 0 {
		t.Fatalf("initial snap = %+v", snap)
	}

	// Empty name rejected.
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/folders", env.token, map[string]any{"name": " "})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST empty name = %d", rec.Code)
	}

	// Create two root folders + one nested folder.
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/folders", env.token, map[string]any{
		"name":                 "核心架构",
		"color":                "#6e8efb",
		"created_workspace_id": "ws_alpha",
		"client_id":            "c1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST root folder A = %d %s", rec.Code, rec.Body.String())
	}
	var fA store.SessionFolder
	_ = json.Unmarshal(rec.Body.Bytes(), &fA)
	if p := expectFoldersEvent(t, events, "created"); p.FolderID != fA.ID || p.ClientID != "c1" {
		t.Fatalf("created event = %+v", p)
	}

	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/folders", env.token, map[string]any{
		"name":      "实验分支",
		"client_id": "c1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST root folder B = %d %s", rec.Code, rec.Body.String())
	}
	var fB store.SessionFolder
	_ = json.Unmarshal(rec.Body.Bytes(), &fB)
	_ = expectFoldersEvent(t, events, "created")

	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/folders", env.token, map[string]any{
		"name":             "UI 子目录",
		"parent_folder_id": fA.ID,
		"client_id":        "c1",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST nested folder = %d %s", rec.Code, rec.Body.String())
	}
	var fSub store.SessionFolder
	_ = json.Unmarshal(rec.Body.Bytes(), &fSub)
	_ = expectFoldersEvent(t, events, "created")

	// Cycle on PATCH returns 409 Conflict.
	rec = doAuthReq(t, env.handler, http.MethodPatch, "/api/folders/"+fA.ID, env.token, map[string]any{
		"parent_folder_id": fSub.ID,
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("PATCH cycle = %d, want 409", rec.Code)
	}

	// Rename + recolor.
	rec = doAuthReq(t, env.handler, http.MethodPatch, "/api/folders/"+fA.ID, env.token, map[string]any{
		"name":      "核心模块",
		"color":     "#22c55e",
		"client_id": "c2",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH folder = %d %s", rec.Code, rec.Body.String())
	}
	if p := expectFoldersEvent(t, events, "updated"); p.FolderID != fA.ID || p.ClientID != "c2" {
		t.Fatalf("updated event = %+v", p)
	}

	// Reorder fB before fA.
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/folders/reorder", env.token, map[string]any{
		"folder_id": fB.ID,
		"target_id": fA.ID,
		"placement": "before",
		"client_id": "c1",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST reorder = %d %s", rec.Code, rec.Body.String())
	}
	_ = expectFoldersEvent(t, events, "reordered")

	// Assign session to fSub.
	rec = doAuthReq(t, env.handler, http.MethodPut, "/api/folders/membership", env.token, map[string]any{
		"folder_id":       fSub.ID,
		"av_session_id":   "av-sess-1",
		"tmux_session_id": "$10",
		"tmux_created_at": 1700000010,
		"client_id":       "c1",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT membership = %d %s", rec.Code, rec.Body.String())
	}
	_ = expectFoldersEvent(t, events, "membership_updated")

	// Delete nested folder fSub -> promotes av-sess-1 to fA.
	rec = doAuthReq(t, env.handler, http.MethodDelete, "/api/folders/"+fSub.ID+"?client_id=c1", env.token, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE folder = %d %s", rec.Code, rec.Body.String())
	}
	if p := expectFoldersEvent(t, events, "deleted"); p.FolderID != fSub.ID || p.ClientID != "c1" {
		t.Fatalf("deleted event = %+v", p)
	}

	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/folders", env.token, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &snap)
	if len(snap.Items) != 1 || snap.Items[0].FolderID != fA.ID {
		t.Fatalf("after dissolve snap = %+v, want av-sess-1 in %s", snap, fA.ID)
	}

	// Unassign session (folder_id: "").
	rec = doAuthReq(t, env.handler, http.MethodPut, "/api/folders/membership", env.token, map[string]any{
		"folder_id":     "",
		"av_session_id": "av-sess-1",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT unassign = %d %s", rec.Code, rec.Body.String())
	}
	_ = expectFoldersEvent(t, events, "membership_updated")
	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/folders", env.token, nil)
	_ = json.Unmarshal(rec.Body.Bytes(), &snap)
	if len(snap.Items) != 0 {
		t.Fatalf("expected 0 items after unassign, got %+v", snap.Items)
	}
}

func TestFoldersAPI_ReparentClearsStaleFolderMembership(t *testing.T) {
	env := setupTestEnv(t)

	// Create an in-tree folder under av-parent-1 and assign av-child to it.
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/folders", env.token, map[string]any{
		"name":  "旧分组",
		"scope": map[string]any{"av_session_id": "av-parent-1"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST in-tree folder = %d %s", rec.Code, rec.Body.String())
	}
	var fInTree store.SessionFolder
	_ = json.Unmarshal(rec.Body.Bytes(), &fInTree)

	rec = doAuthReq(t, env.handler, http.MethodPut, "/api/folders/membership", env.token, map[string]any{
		"folder_id":     fInTree.ID,
		"av_session_id": "av-child",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PUT membership = %d", rec.Code)
	}

	// Reparent av-child to av-parent-2 -> old membership under av-parent-1 must be cleared.
	rec = doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/av:av-child", env.token, map[string]any{
		"previous_session_id": "av-parent-2",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT continuation = %d %s", rec.Code, rec.Body.String())
	}

	snap := env.st.ListFolders()
	if len(snap.Items) != 0 {
		t.Fatalf("stale folder item should be cleared on reparent, got %+v", snap.Items)
	}
}
