package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/whr-pc/agentmux/internal/store"
)

func TestWorkspacesAPI_And_DeriveAutoJoin(t *testing.T) {
	env := setupTestEnv(t)

	// 1. Create workspace
	recCreate := doAuthReq(t, env.handler, http.MethodPost, "/api/workspaces", env.token, map[string]any{
		"name":        "Fullstack Feature",
		"color":       "#f59e0b",
		"description": "API + Web",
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
	if created.ID == "" || len(created.Members) != 1 {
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

	// 5. Patch metadata & delete workspace
	recPatch := doAuthReq(t, env.handler, http.MethodPatch, "/api/workspaces/"+created.ID, env.token, map[string]any{
		"name": "Renamed Workspace",
	})
	if recPatch.Code != http.StatusOK {
		t.Fatalf("PATCH workspace = %d %s", recPatch.Code, recPatch.Body.String())
	}

	recDel := doAuthReq(t, env.handler, http.MethodDelete, "/api/workspaces/"+created.ID, env.token, nil)
	if recDel.Code != http.StatusNoContent {
		t.Fatalf("DELETE workspace = %d", recDel.Code)
	}
}
