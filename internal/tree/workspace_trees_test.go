package tree

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/whr-pc/agentmux/internal/store"
)

func TestWorkspaceTreeMembers_ListsEveryNodeOfMultiNodeTrees(t *testing.T) {
	leaf := &TreeNode{NodeKey: "tmux:$3:300", TmuxSessionID: "$3", TmuxCreatedAt: 300}
	child := &TreeNode{NodeKey: "av:child", AVSessionID: "child", TmuxSessionID: "$2", TmuxCreatedAt: 200, Children: []*TreeNode{leaf}}
	root := &TreeNode{NodeKey: "av:root", AVSessionID: "root", Kind: "ghost", Children: []*TreeNode{child}}
	lone := &TreeNode{NodeKey: "av:lone", AVSessionID: "lone"}

	trees := workspaceTreeMembers([]*TreeNode{root, lone})
	if len(trees) != 1 || len(trees[0]) != 3 {
		t.Fatalf("trees = %+v", trees)
	}
	want := []store.WorkspaceMember{
		{MemberKey: "av:root", AVSessionID: "root"},
		{MemberKey: "av:child", AVSessionID: "child", TmuxSessionID: "$2", TmuxCreatedAt: 200},
		{MemberKey: "tmux:$3:300", TmuxSessionID: "$3", TmuxCreatedAt: 300},
	}
	for i, m := range trees[0] {
		if m != want[i] {
			t.Fatalf("node %d = %+v, want %+v", i, m, want[i])
		}
	}
}

func TestBuilderExpandWorkspaceTrees_AddsForkedChildren(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name:    "auth",
		Members: []store.WorkspaceMember{{MemberKey: "av:root", AVSessionID: "root"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	b := &Builder{store: st}
	child := &TreeNode{NodeKey: "av:child", AVSessionID: "child", TmuxSessionID: "$2", TmuxCreatedAt: 200}
	root := &TreeNode{NodeKey: "av:root", AVSessionID: "root", TmuxSessionID: "$1", TmuxCreatedAt: 100, Children: []*TreeNode{child}}
	b.expandWorkspaceTrees(ctx, []*TreeNode{root})

	got, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Members) != 2 {
		t.Fatalf("members = %+v", got.Members)
	}
}
