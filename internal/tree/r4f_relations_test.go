package tree

import (
	"context"
	"slices"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// addPane adds a second pane running cid to the env's first session.
func (e *r4Env) addPane(paneID, cid string) {
	p := e.tm.panes[0]
	p.PaneID, p.PID, p.PaneActive = paneID, r4PID[cid], false
	e.tm.panes = append(e.tm.panes, p)
}

func (e *r4Env) setPanes(edit func(panes []tmux.Pane)) {
	e.tm.panes = slices.Clone(e.tm.panes)
	edit(e.tm.panes)
}

func (e *r4Env) nodeOf(tr *TreeResponse, tmuxID string) *TreeNode {
	e.t.Helper()
	for _, r := range tr.Roots {
		for _, n := range collectFlatTreeNodes(r) {
			if n.TmuxSessionID == tmuxID {
				return n
			}
		}
	}
	e.t.Fatalf("%s is not in the tree", tmuxID)
	return nil
}

// R4F-09: the relation stays with the derived conversation while that runs, whichever pane
// is active, and still follows it through /clear.
func TestR4F09_PendingRelationStaysWithRunningChild(t *testing.T) {
	ctx := context.Background()
	e := newR4Env(t, "p", "z", "y")
	e.av.putFn = func(string, string) error { return &agentsview.APIError{StatusCode: 404} }
	sy := NewContinuationSyncer(e.st, e.av, e.tm, e.b.registry, nil)
	e.unsynced("$1", "x", "p", "pending", "")
	step := func(when, child, node, parent string) *TreeNode {
		t.Helper()
		tr := e.poll()
		if err := sy.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := e.st.ListPendingContinuations(ctx)
		if err != nil || len(rows) != 1 || rows[0].ChildAVSessionID != r4AV(child) {
			t.Fatalf("%s: rows = %+v, %v, want the child to be %s", when, rows, err, child)
		}
		n := e.nodeOf(tr, "$1")
		if n.AVSessionID != r4AV(node) || (n.ParentNodeKey == "av:"+r4AV("p")) != (parent == "p") || n.PendingSync != (parent == "p") {
			t.Fatalf("%s: node = %+v, want %s, under p with a marker: %v", when, n, node, parent == "p")
		}
		return n
	}

	e.live("$1:x", "$4:p")
	first := e.tm.panes[0].PaneID
	step("x alone", "x", "x", "p")
	e.addPane("%2", "z")
	step("z in a second pane", "x", "x", "p")
	e.setPanes(func(p []tmux.Pane) { p[0].PaneActive, p[2].PaneActive = false, true })
	step("z's pane active", "x", "z", "")
	e.setPanes(func(p []tmux.Pane) { p[0].PaneActive, p[2].PaneActive = true, false })
	step("back to x", "x", "x", "p")
	e.setPanes(func(p []tmux.Pane) { p[0].PID = r4PID["y"] })
	step("/clear in x's pane", "y", "y", "p")
	rows, _ := e.st.ListPendingContinuations(ctx)
	if rows[0].ChildPaneID != first {
		t.Fatalf("child pane = %q, want %q", rows[0].ChildPaneID, first)
	}

	// Without the pane of y there is nothing left to follow: z is still not the child.
	e.tm.panes = []tmux.Pane{e.tm.panes[1], e.tm.panes[2]}
	e.setPanes(func(p []tmux.Pane) { p[1].PaneActive = true })
	step("y's pane closed", "y", "z", "")
}

func TestNextChild(t *testing.T) {
	pane := func(id, av string) paneCandidate {
		return paneCandidate{pane: tmux.Pane{PaneID: id}, detected: &provider.DetectedSession{AgentType: "agy", AVSessionID: av}}
	}
	for _, tc := range []struct {
		name, child, paneID string
		panes               []paneCandidate // ranked
		want                string          // "" = stays
		shown               bool            // pending relation shown on the first pane's node
	}{
		{"runs in the best pane", "x", "", []paneCandidate{pane("%1", "x"), pane("%2", "z")}, "", true},
		{"runs in another pane", "x", "", []paneCandidate{pane("%2", "z"), pane("%1", "x")}, "", false},
		{"/clear in its pane", "x", "%1", []paneCandidate{pane("%1", "y")}, "y", true},
		{"/clear in its pane, another one active", "x", "%1", []paneCandidate{pane("%2", "z"), pane("%1", "y")}, "y", false},
		{"its pane has no conversation", "x", "%1", []paneCandidate{pane("%2", "z"), pane("%1", "")}, "", false},
		{"its pane went to the parent", "x", "%1", []paneCandidate{pane("%1", "p"), pane("%2", "z")}, "", true},
		{"its pane is closed", "x", "%1", []paneCandidate{pane("%2", "z")}, "", false},
		{"pane unknown", "x", "", []paneCandidate{pane("%2", ""), pane("%3", "z")}, "z", true},
		{"no child yet", "", "%1", []paneCandidate{pane("%2", "z"), pane("%1", "")}, "", false},
		{"no child yet, started", "", "%1", []paneCandidate{pane("%2", "z"), pane("%1", "c")}, "c", false},
		{"no child yet, pane closed", "", "%1", []paneCandidate{pane("%2", "z")}, "z", true},
		{"no child yet, pane unknown", "", "", []paneCandidate{pane("%2", ""), pane("%1", "c")}, "c", true},
	} {
		row := store.PendingContinuation{Status: "pending", ChildAVSessionID: tc.child, ChildPaneID: tc.paneID, ParentAVSessionID: "p"}
		got := ""
		if next := nextChild(row, tc.panes); next != nil {
			got = next.detected.AVSessionID
		}
		if got != tc.want {
			t.Errorf("%s: next child = %q, want %q", tc.name, got, tc.want)
		}
		if shown := RelationShown(row, paneConversations(tc.panes)); shown != tc.shown {
			t.Errorf("%s: shown = %v, want %v", tc.name, shown, tc.shown)
		}
	}
}

// R4F-08: a relation detached from its terminal is still pushed until AgentsView has it, and
// counts for the tree meanwhile.
func TestR4F08_DetachedRelationIsStillSynced(t *testing.T) {
	ctx := context.Background()
	for _, status := range []string{"pending", "failed"} {
		t.Run(status, func(t *testing.T) {
			e := newR4Env(t, "p", "z", "x", "y")
			e.unsynced("$1", "x", "p", status, "")
			e.live("$1:y", "$4:p")
			if _, err := e.st.EnqueueContinuation(ctx, store.PendingContinuation{
				TmuxSessionID: "$1", TmuxCreatedAt: 101, AgentType: "agy", ChildAVSessionID: r4AV("y"), ParentAVSessionID: r4AV("z"), Status: "pending",
			}, func(store.PendingContinuation) bool { return false }); err != nil {
				t.Fatal(err)
			}
			if n := e.nodeOf(e.poll(), "$1"); n.ParentNodeKey != "av:"+r4AV("z") || !n.PendingSync {
				t.Fatalf("y = %+v, want it under z with a marker", n)
			}
			res, err := e.b.BuildWithOptions(ctx, BuildOptions{Refresh: true, IncludeExitedChildren: true})
			if err != nil {
				t.Fatal(err)
			}
			if p := e.nodeOf(res.Tree, "$4"); len(p.Children) != 1 || p.Children[0].AVSessionID != r4AV("x") {
				t.Fatalf("children of p = %+v, want the exited x", p.Children)
			}

			var pushed [][2]string
			e.av.putFn = func(child, parent string) error {
				pushed = append(pushed, [2]string{child, parent})
				return nil
			}
			sy := NewContinuationSyncer(e.st, e.av, e.tm, e.b.registry, nil)
			if err := sy.SyncOnce(ctx); err != nil {
				t.Fatal(err)
			}
			sy.maybeRetryFailed(ctx)
			slices.SortFunc(pushed, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
			if want := [][2]string{{r4AV("x"), r4AV("p")}, {r4AV("y"), r4AV("z")}}; !slices.Equal(pushed, want) {
				t.Fatalf("pushed %v, want %v", pushed, want)
			}
			if rows, err := e.st.ListPendingContinuations(ctx, "pending", "failed"); err != nil || len(rows) != 0 {
				t.Fatalf("left unsynced: %+v, %v", rows, err)
			}
		})
	}
}
