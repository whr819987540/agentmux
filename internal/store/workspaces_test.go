package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestWorkspacesCRUD_And_Backfill(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Create workspace with mixed AV + transient tmux members
	ws, err := st.CreateWorkspace(ctx, Workspace{
		Name:        "Cross-Project Sprint",
		Color:       "#34d399",
		Description: "Backend + Frontend",
		Members: []WorkspaceMember{
			{MemberKey: "av:antigravity-cli:root-a", AVSessionID: "antigravity-cli:root-a"},
			{MemberKey: "tmux:$25:1700000025", TmuxSessionID: "$25", TmuxCreatedAt: 1700000025},
		},
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if ws.ID == "" || ws.Name != "Cross-Project Sprint" || len(ws.Members) != 2 {
		t.Fatalf("unexpected created workspace: %+v", ws)
	}

	// Backfill discovered AV ID for transient tmux member
	if err := st.BackfillWorkspaceMemberAVID(ctx, "$25", 1700000025, "antigravity-cli:child-25"); err != nil {
		t.Fatalf("BackfillWorkspaceMemberAVID: %v", err)
	}
	loaded, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatalf("GetWorkspace: %v", err)
	}
	foundBackfilled := false
	for _, m := range loaded.Members {
		if m.TmuxSessionID == "$25" && m.AVSessionID == "antigravity-cli:child-25" {
			foundBackfilled = true
		}
	}
	if !foundBackfilled {
		t.Fatalf("expected backfilled av_session_id on $25 member, got %+v", loaded.Members)
	}

	// Add member idempotently
	updated, err := st.AddWorkspaceMembers(ctx, ws.ID, []WorkspaceMember{
		{MemberKey: "av:antigravity-cli:root-b", AVSessionID: "antigravity-cli:root-b"},
		{MemberKey: "av:antigravity-cli:root-a", AVSessionID: "antigravity-cli:root-a"},
	})
	if err != nil {
		t.Fatalf("AddWorkspaceMembers: %v", err)
	}
	if len(updated.Members) != 3 {
		t.Fatalf("expected 3 members after idempotent add, got %d", len(updated.Members))
	}

	// Remove by AV session ID clears matching row even if member_key was tmux:...
	afterRemove, err := st.RemoveWorkspaceMembers(ctx, ws.ID, nil, []string{"antigravity-cli:child-25"}, nil)
	if err != nil {
		t.Fatalf("RemoveWorkspaceMembers: %v", err)
	}
	if len(afterRemove.Members) != 2 {
		t.Fatalf("expected 2 members after remove, got %+v", afterRemove.Members)
	}

	// Rename & replace members
	newName := "Unified Workspace"
	newMembers := []WorkspaceMember{{MemberKey: "av:antigravity-cli:only-one", AVSessionID: "antigravity-cli:only-one"}}
	patched, err := st.UpdateWorkspace(ctx, ws.ID, &newName, nil, nil, &newMembers)
	if err != nil {
		t.Fatalf("UpdateWorkspace: %v", err)
	}
	if patched.Name != "Unified Workspace" || len(patched.Members) != 1 {
		t.Fatalf("unexpected patched workspace: %+v", patched)
	}

	// ListWorkspaces returns 1 workspace
	list, err := st.ListWorkspaces(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListWorkspaces = (%d, %v), want 1", len(list), err)
	}

	// Delete cascades members and returns ErrNotFound on second delete
	if err := st.DeleteWorkspace(ctx, ws.ID); err != nil {
		t.Fatalf("DeleteWorkspace: %v", err)
	}
	if err := st.DeleteWorkspace(ctx, ws.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second DeleteWorkspace err = %v, want ErrNotFound", err)
	}

	// Verify detach_other_clients preference default false and roundtrip true
	prefs, err := st.GetPreferences(ctx)
	if err != nil || prefs.DetachOtherClients {
		t.Fatalf("default DetachOtherClients = %v (err=%v), want false", prefs.DetachOtherClients, err)
	}
	prefs, err = st.UpdatePreferences(ctx, map[string]any{"detach_other_clients": true})
	if err != nil || !prefs.DetachOtherClients {
		t.Fatalf("updated DetachOtherClients = %v (err=%v), want true", prefs.DetachOtherClients, err)
	}
}
