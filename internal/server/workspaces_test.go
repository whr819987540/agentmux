package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

func TestWorkspacesAPI_And_DeriveAutoJoin(t *testing.T) {
	env := setupTestEnv(t)

	// 1. Create workspace with default_project and default_cwd
	recCreate := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces", env.token, map[string]any{
		"name":            "Fullstack Feature",
		"color":           "#f59e0b",
		"description":     "API + Web",
		"default_project": "fedlora_sec",
		"default_cwd":     "~/projects/fedlora_sec",
		"members": []map[string]any{
			{"member_key": "av:antigravity-cli:tree-1", "av_session_id": "antigravity-cli:tree-1"},
		},
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("POST /api/workspaces = %d %s", recCreate.Code, recCreate.Body.String())
	}
	var created store.Workspace
	if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}
	if created.ID == "" || len(created.Members) != 1 || created.DefaultProject != "fedlora_sec" || created.DefaultCWD != "~/projects/fedlora_sec" {
		t.Fatalf("unexpected created workspace: %+v", created)
	}

	// 2. Derive a new root session inside this workspace -> automatically added
	recDerive := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"project":      "agentmux",
		"cwd":          "/tmp/proj",
		"agent_type":   "shell",
		"workspace_id": created.ID,
	})
	if recDerive.Code != http.StatusOK {
		t.Fatalf("POST /api/sessions/derive = %d %s", recDerive.Code, recDerive.Body.String())
	}
	var dResp deriveResponse
	_ = json.Unmarshal(recDerive.Body.Bytes(), &dResp)

	// 3. List workspaces shows both original member and newly derived session
	recList := doAuthReq(t, env.handler, http.MethodGet, "/api/workspaces", env.token, nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /api/workspaces = %d", recList.Code)
	}
	var listResp struct {
		Workspaces []store.Workspace `json:"workspaces"`
	}
	_ = json.Unmarshal(recList.Body.Bytes(), &listResp)
	if len(listResp.Workspaces) != 1 || len(listResp.Workspaces[0].Members) != 2 {
		t.Fatalf("expected 1 workspace with 2 members, got %+v", listResp.Workspaces)
	}

	// 4. Add member via /members and remove whole-tree keys via /members/remove
	recAdd := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/"+created.ID+"/members", env.token, map[string]any{
		"members": []map[string]any{
			{"member_key": "av:antigravity-cli:tree-2", "av_session_id": "antigravity-cli:tree-2"},
		},
	})
	if recAdd.Code != http.StatusOK {
		t.Fatalf("POST /members = %d %s", recAdd.Code, recAdd.Body.String())
	}

	recRem := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/"+created.ID+"/members/remove", env.token, map[string]any{
		"member_keys":      []string{dResp.NodeKey},
		"av_session_ids":   []string{"antigravity-cli:tree-1"},
		"tmux_session_ids": []string{dResp.TmuxSessionID},
	})
	if recRem.Code != http.StatusOK {
		t.Fatalf("POST /members/remove = %d %s", recRem.Code, recRem.Body.String())
	}
	var afterRem store.Workspace
	_ = json.Unmarshal(recRem.Body.Bytes(), &afterRem)
	if len(afterRem.Members) != 1 || afterRem.Members[0].AVSessionID != "antigravity-cli:tree-2" {
		t.Fatalf("expected only tree-2 left, got %+v", afterRem.Members)
	}

	// 5. Patch metadata preserves omitted defaults, updates defaults, clears them, then deletes workspace
	recPatch := doAuthReq(t, env.handler, http.MethodPatch, "/api/workspaces/"+created.ID, env.token, map[string]any{
		"name": "Renamed Workspace",
	})
	if recPatch.Code != http.StatusOK {
		t.Fatalf("PATCH workspace = %d %s", recPatch.Code, recPatch.Body.String())
	}
	var patched store.Workspace
	_ = json.Unmarshal(recPatch.Body.Bytes(), &patched)
	if patched.Name != "Renamed Workspace" || patched.DefaultProject != "fedlora_sec" || patched.DefaultCWD != "~/projects/fedlora_sec" {
		t.Fatalf("omitted defaults should stay intact on PATCH, got %+v", patched)
	}

	recPatchDefaults := doAuthReq(t, env.handler, http.MethodPatch, "/api/workspaces/"+created.ID, env.token, map[string]any{
		"default_project": "agentmux",
		"default_cwd":     "~/projects/agentmux",
	})
	if recPatchDefaults.Code != http.StatusOK {
		t.Fatalf("PATCH workspace defaults = %d %s", recPatchDefaults.Code, recPatchDefaults.Body.String())
	}
	_ = json.Unmarshal(recPatchDefaults.Body.Bytes(), &patched)
	if patched.DefaultProject != "agentmux" || patched.DefaultCWD != "~/projects/agentmux" {
		t.Fatalf("expected updated defaults, got %+v", patched)
	}

	recClearDefaults := doAuthReq(t, env.handler, http.MethodPatch, "/api/workspaces/"+created.ID, env.token, map[string]any{
		"default_project": "",
		"default_cwd":     "",
	})
	if recClearDefaults.Code != http.StatusOK {
		t.Fatalf("PATCH workspace clear defaults = %d %s", recClearDefaults.Code, recClearDefaults.Body.String())
	}
	_ = json.Unmarshal(recClearDefaults.Body.Bytes(), &patched)
	if patched.DefaultProject != "" || patched.DefaultCWD != "" {
		t.Fatalf("expected cleared defaults, got %+v", patched)
	}

	// 6. Validation rejects control chars and overlong default_project / default_cwd
	badPayloads := []map[string]any{
		{"name": "Bad1", "default_project": "bad\nproj"},
		{"name": "Bad2", "default_project": strings.Repeat("p", maxProjectNameLen+1)},
		{"name": "Bad3", "default_cwd": "/tmp/bad\x00dir"},
		{"name": "Bad4", "default_cwd": strings.Repeat("a", maxWorkspaceCWDLen+1)},
	}
	for _, body := range badPayloads {
		recBadPost := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces", env.token, body)
		if recBadPost.Code != http.StatusBadRequest {
			t.Fatalf("POST invalid defaults %+v = %d, want 400", body, recBadPost.Code)
		}
		recBadPatch := doAuthReq(t, env.handler, http.MethodPatch, "/api/workspaces/"+created.ID, env.token, body)
		if recBadPatch.Code != http.StatusBadRequest {
			t.Fatalf("PATCH invalid defaults %+v = %d, want 400", body, recBadPatch.Code)
		}
	}

	recDel := doAuthReq(t, env.handler, http.MethodDelete, "/api/workspaces/"+created.ID, env.token, nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE workspace = %d", recDel.Code)
	}
}

func TestWorkspacesAPI_KeepInactiveTree(t *testing.T) {
	env := setupTestEnv(t)

	recCreate := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces", env.token, map[string]any{
		"name": "Inactive Keep WS",
		"members": []map[string]any{
			{"member_key": "av:antigravity-cli:root-1", "av_session_id": "antigravity-cli:root-1", "lifecycle_state": "pending"},
			{"member_key": "av:antigravity-cli:child-1", "av_session_id": "antigravity-cli:child-1", "lifecycle_state": "pending"},
		},
	})
	if recCreate.Code != http.StatusCreated {
		t.Fatalf("POST /api/workspaces = %d %s", recCreate.Code, recCreate.Body.String())
	}
	var ws store.Workspace
	if err := json.Unmarshal(recCreate.Body.Bytes(), &ws); err != nil {
		t.Fatalf("decode workspace: %v", err)
	}

	// Empty payload rejected with 400
	recBad := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/"+ws.ID+"/inactive-trees/keep", env.token, map[string]any{})
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("POST empty keep = %d, want 400", recBad.Code)
	}

	// Missing workspace returns 404
	recNotFound := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/ws_missing/inactive-trees/keep", env.token, map[string]any{
		"av_session_ids": []string{"antigravity-cli:root-1"},
	})
	if recNotFound.Code != http.StatusNotFound {
		t.Fatalf("POST missing ws keep = %d, want 404", recNotFound.Code)
	}

	// Keep transitions matching members to retained
	recKeep := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/"+ws.ID+"/inactive-trees/keep", env.token, map[string]any{
		"member_keys":    []string{"av:antigravity-cli:root-1", "av:antigravity-cli:child-1"},
		"av_session_ids": []string{"antigravity-cli:root-1", "antigravity-cli:child-1"},
	})
	if recKeep.Code != http.StatusOK {
		t.Fatalf("POST keep = %d %s", recKeep.Code, recKeep.Body.String())
	}
	var updated store.Workspace
	if err := json.Unmarshal(recKeep.Body.Bytes(), &updated); err != nil {
		t.Fatalf("decode updated workspace: %v", err)
	}
	for _, m := range updated.Members {
		if m.LifecycleState != store.WorkspaceMemberLifecycleRetained {
			t.Fatalf("member %s lifecycle = %q, want retained", m.MemberKey, m.LifecycleState)
		}
	}
}

// Removing a tree through the API removes its exited children as well (the client does not
// show them), and tells every window to reload the tree, not just the workspaces: the tree
// response lists the inactive trees and the "all exited" prompt comes from there.
func TestWorkspacesAPI_RemoveWholeTreeReloadsTree(t *testing.T) {
	env := setupTestEnv(t)
	for _, s := range []agentsview.Session{
		{ID: "claude:root"},
		{ID: "claude:exited", ParentSessionID: "claude:root"},
		{ID: "claude:other"},
	} {
		env.av.sessions[s.ID] = s
	}
	member := func(id string) store.WorkspaceMember {
		return store.WorkspaceMember{MemberKey: "av:" + id, AVSessionID: id}
	}
	ws, err := env.st.CreateWorkspace(t.Context(), store.Workspace{Name: "W", Members: []store.WorkspaceMember{
		member("claude:root"), member("claude:exited"), member("claude:other"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, events, unsubscribe := env.sm.Subscribe()
	defer unsubscribe()
	reasons := func() (out []string) {
		for {
			select {
			case ev := <-events:
				if p, ok := ev.Data.(state.TreeUpdatedPayload); ok {
					out = append(out, p.Reason)
				}
			default:
				return out
			}
		}
	}

	rec := doAuthReq(t, env.handler, http.MethodPatch, "/api/workspaces/"+ws.ID, env.token, map[string]any{"name": "W2"})
	if got := reasons(); rec.Code != http.StatusOK || len(got) != 1 || got[0] != "workspaces_updated" {
		t.Fatalf("rename = %d, reasons %v", rec.Code, got)
	}

	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces/"+ws.ID+"/members/remove", env.token, map[string]any{
		"member_keys": []string{"av:claude:root"}, "av_session_ids": []string{"claude:root"},
	})
	var got store.Workspace
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body.String())
	}
	if len(got.Members) != 1 || got.Members[0].AVSessionID != "claude:other" {
		t.Fatalf("members after removing the tree = %+v", got.Members)
	}
	if r := reasons(); len(r) != 1 || r[0] != "workspace_inactive_updated" {
		t.Fatalf("removal reasons = %v", r)
	}
}
