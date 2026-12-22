package tree

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

func agyLive(id string, created int64, pid int) (tmux.Session, tmux.Pane) {
	return tmux.Session{ID: id, Name: "s" + id, CreatedAt: created, CCProject: "proj"},
		tmux.Pane{SessionID: id, PaneID: "%" + id, WindowActive: true, PaneActive: true, Command: "agy", PID: pid, CWD: "/work/proj"}
}

// Removing a tree takes along its members the tree does not show: exited children and
// collapsed sessions, whose rows used to bring the tree back once everything had exited.
func TestMembersOfSameTrees_RemovedTreeStaysRemoved(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	avID := func(cid string) string { return "antigravity-cli:" + cid }
	sess := func(cid, parent string) agentsview.Session {
		s := agentsview.Session{ID: avID(cid), Agent: "antigravity-cli", Project: "proj"}
		if parent != "" {
			s.ParentSessionID = avID(parent)
		}
		return s
	}

	// root -> shown, exited -> exited-grandchild (logical continuation), collapsed; other tree.
	av := &mockAV{sessions: map[string]agentsview.Session{}}
	for _, s := range []agentsview.Session{
		sess("root", ""), sess("shown", "root"), sess("exited", "root"), sess("grandchild", ""),
		sess("collapsed", "root"), sess("other", ""), sess("other-exited", "other"),
	} {
		av.sessions[s.ID] = s
	}
	av.continuations = []agentsview.Continuation{{SessionID: avID("grandchild"), PreviousSessionID: avID("exited")}}

	reg := makeTestAGYRegistry(t, map[int]string{1: "root", 2: "shown", 3: "exited", 4: "grandchild", 5: "collapsed", 6: "other", 7: "other-exited"})
	tm := &mockTmux{}
	live := func(ids ...int) {
		tm.sessions, tm.panes = nil, nil
		for _, i := range ids {
			s, p := agyLive("$"+string(rune('0'+i)), int64(100+i), i)
			tm.sessions, tm.panes = append(tm.sessions, s), append(tm.panes, p)
		}
	}
	ws, err := st.CreateWorkspace(ctx, store.Workspace{Name: "W", Members: []store.WorkspaceMember{
		{MemberKey: "av:" + avID("root"), AVSessionID: avID("root")},
		{MemberKey: "av:" + avID("other"), AVSessionID: avID("other")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(nil))
	build := func() *TreeResponse {
		t.Helper()
		res, err := b.Build(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		return res.Tree
	}
	live(1, 2, 3, 4, 5, 6, 7)
	build()
	if got, _ := st.GetWorkspace(ctx, ws.ID); len(got.Members) != 7 {
		t.Fatalf("setup: members = %+v, want all 7 nodes", got.Members)
	}
	if err := st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$5", TmuxCreatedAt: 105, TmuxSessionName: "s$5"}); err != nil {
		t.Fatal(err)
	}
	live(1, 2, 5, 6)

	var listed []string
	for _, r := range build().Roots {
		if r.AVSessionID != avID("root") {
			continue
		}
		for _, n := range collectFlatTreeNodes(r) {
			listed = append(listed, n.AVSessionID)
		}
	}
	slices.Sort(listed)
	if want := []string{avID("root"), avID("shown")}; !slices.Equal(listed, want) {
		t.Fatalf("setup: shown nodes = %v, want %v", listed, want)
	}

	got, _ := st.GetWorkspace(ctx, ws.ID)
	extra, err := b.MembersOfSameTrees(ctx, got.Members, listed)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(extra)
	if want := []string{avID("collapsed"), avID("exited"), avID("grandchild")}; !slices.Equal(extra, want) {
		t.Fatalf("MembersOfSameTrees = %v, want %v", extra, want)
	}
	if _, err := st.RemoveWorkspaceMembers(ctx, ws.ID, nil, append(listed, extra...), nil); err != nil {
		t.Fatal(err)
	}

	live(6)
	if inactive := build().InactiveWorkspaceTrees; len(inactive) != 0 {
		t.Fatalf("removed tree came back after its sessions exited: %+v", inactive[0].Root)
	}
	left, _ := st.GetWorkspace(ctx, ws.ID)
	if len(left.Members) != 2 {
		t.Fatalf("members left = %+v, want the other tree's two", left.Members)
	}

	// Without AgentsView the caller hears about it and falls back to the listed nodes.
	av.getContsErr = context.DeadlineExceeded
	if _, err := b.MembersOfSameTrees(ctx, left.Members, []string{avID("other")}); err == nil {
		t.Fatal("want an error when AgentsView is unavailable")
	}
}

// A terminal that switched to another conversation (/clear) keeps that one in the workspace,
// also when the membership is keyed by the conversation it left.
func TestWorkspaceFollowsConversationSwitch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	old, cur := "antigravity-cli:old", "antigravity-cli:new"
	ws, err := st.CreateWorkspace(ctx, store.Workspace{Name: "W", Members: []store.WorkspaceMember{
		{MemberKey: "av:" + old, AVSessionID: old, TmuxSessionID: "$5", TmuxCreatedAt: 105},
	}})
	if err != nil {
		t.Fatal(err)
	}
	av := &mockAV{sessions: map[string]agentsview.Session{
		old: {ID: old, Agent: "antigravity-cli", Project: "proj"},
		cur: {ID: cur, Agent: "antigravity-cli", Project: "proj"},
	}}
	s, p := agyLive("$5", 105, 5)
	tm := &mockTmux{sessions: []tmux.Session{s}, panes: []tmux.Pane{p}}
	b := NewBuilder(tm, av, st, makeTestAGYRegistry(t, map[int]string{5: "new"}), &config.ProjectRegistry{}, state.NewMachine(nil))
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.GetWorkspace(ctx, ws.ID); len(got.Members) != 1 || got.Members[0].MemberKey != "av:"+cur || got.Members[0].AVSessionID != cur {
		t.Fatalf("members after the switch = %+v, want only %s", got.Members, cur)
	}

	tm.sessions, tm.panes = nil, nil
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if in := res.Tree.InactiveWorkspaceTrees; len(in) != 1 || in[0].Root.AVSessionID != cur {
		t.Fatalf("inactive trees after exit = %+v, want the current conversation", in)
	}
}
