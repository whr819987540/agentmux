package store

import (
	"context"
	"path/filepath"
	"sort"
	"testing"
)

func memberKeys(ws *Workspace) []string {
	keys := make([]string, 0, len(ws.Members))
	for _, m := range ws.Members {
		keys = append(keys, m.MemberKey)
	}
	sort.Strings(keys)
	return keys
}

func TestExpandWorkspaceTrees_AddsUncoveredNodesOfMemberTrees(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	ws, err := st.CreateWorkspace(ctx, Workspace{
		Name:    "auth",
		Members: []WorkspaceMember{{MemberKey: "av:root", AVSessionID: "root", TmuxSessionID: "$1", TmuxCreatedAt: 100}},
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateWorkspace(ctx, Workspace{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}

	inTree := []WorkspaceMember{
		{MemberKey: "av:root", AVSessionID: "root", TmuxSessionID: "$1", TmuxCreatedAt: 100},
		{MemberKey: "av:child", AVSessionID: "child", TmuxSessionID: "$2", TmuxCreatedAt: 200},
		{MemberKey: "tmux:$3:300", TmuxSessionID: "$3", TmuxCreatedAt: 300},
	}
	unrelated := []WorkspaceMember{
		{MemberKey: "av:x", AVSessionID: "x"},
		{MemberKey: "av:y", AVSessionID: "y"},
	}
	changed, err := st.ExpandWorkspaceTrees(ctx, [][]WorkspaceMember{inTree, unrelated})
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0] != ws.ID {
		t.Fatalf("changed = %v, want [%s]", changed, ws.ID)
	}
	got, _ := st.GetWorkspace(ctx, ws.ID)
	if keys := memberKeys(got); len(keys) != 3 || keys[0] != "av:child" || keys[1] != "av:root" || keys[2] != "tmux:$3:300" {
		t.Fatalf("members = %v", keys)
	}
	if o, _ := st.GetWorkspace(ctx, other.ID); len(o.Members) != 0 {
		t.Fatalf("unrelated workspace gained members: %+v", o.Members)
	}

	// Covered trees write nothing.
	if changed, err := st.ExpandWorkspaceTrees(ctx, [][]WorkspaceMember{inTree, unrelated}); err != nil || len(changed) != 0 {
		t.Fatalf("second expand = %v, %v", changed, err)
	}

	// The root is gone and its children are separate trees now: each is still covered,
	// and a grandchild forked under one of them joins as well.
	split := [][]WorkspaceMember{
		{
			{MemberKey: "av:child", AVSessionID: "child", TmuxSessionID: "$2", TmuxCreatedAt: 200},
			{MemberKey: "av:grandchild", AVSessionID: "grandchild", TmuxSessionID: "$4", TmuxCreatedAt: 400},
		},
	}
	if changed, err := st.ExpandWorkspaceTrees(ctx, split); err != nil || len(changed) != 1 {
		t.Fatalf("split expand = %v, %v", changed, err)
	}
	got, _ = st.GetWorkspace(ctx, ws.ID)
	if keys := memberKeys(got); len(keys) != 4 {
		t.Fatalf("members after split = %v", keys)
	}
}

func TestExpandWorkspaceTrees_TmuxGenerationMustMatch(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()

	ws, err := st.CreateWorkspace(ctx, Workspace{
		Name:    "shells",
		Members: []WorkspaceMember{{MemberKey: "tmux:$1:100", TmuxSessionID: "$1", TmuxCreatedAt: 100}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// $1 recycled by a newer tmux generation: not the member's tree.
	tree := []WorkspaceMember{
		{MemberKey: "tmux:$1:999", TmuxSessionID: "$1", TmuxCreatedAt: 999},
		{MemberKey: "av:c", AVSessionID: "c"},
	}
	if changed, err := st.ExpandWorkspaceTrees(ctx, [][]WorkspaceMember{tree}); err != nil || len(changed) != 0 {
		t.Fatalf("expand = %v, %v", changed, err)
	}
	if got, _ := st.GetWorkspace(ctx, ws.ID); len(got.Members) != 1 {
		t.Fatalf("members = %+v", got.Members)
	}
}
