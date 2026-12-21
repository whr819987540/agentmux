package tree

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

type mockAVWithChildren struct {
	*mockAV
	childrenByParent map[string][]agentsview.Session
	childrenErr      map[string]error
	childCalls       atomic.Int64 // GetChildSessions runs on concurrent fetchers
}

func (m *mockAVWithChildren) GetChildSessions(_ context.Context, parentID string) ([]agentsview.Session, error) {
	m.childCalls.Add(1)
	if m.childrenErr != nil {
		if err, ok := m.childrenErr[parentID]; ok && err != nil {
			return nil, err
		}
	}
	return append([]agentsview.Session(nil), m.childrenByParent[parentID]...), nil
}

func TestExpandExitedChildrenLogicalAndNativeMultiGeneration(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Tree structure:
	//   ghost-root (exited ancestor)
	//   ├── live-parent (live)
	//   │   ├── live-child (live)
	//   │   ├── exited-logical (exited via logical continuation)
	//   │   │   └── exited-grandchild-native (exited via native fork under exited-logical)
	//   │   ├── exited-fork (exited via native fork under live-parent)
	//   │   │   └── exited-grandchild-logical (exited via logical continuation under exited-fork)
	//   │   ├── internal-subagent (native relationship_type=subagent -> MUST be skipped)
	//   │   ├── logical-subagent (logical continuation whose session is subagent -> MUST be skipped)
	//   │   ├── deleted-child (deleted_at != "" -> MUST be skipped)
	//   │   └── collapsed-live-child (hidden in 已收起 -> MUST NOT become a ghost leaf)
	//   └── exited-uncle (exited sibling branch under ghost-root -> MUST be pulled in)
	//
	// Plus an unrelated dead branch (unrelated-root -> unrelated-child) with NO live node -> MUST NOT appear.
	if err := st.HideSession(ctx, store.HiddenSession{
		TmuxSessionID:   "$3",
		TmuxCreatedAt:   103,
		TmuxSessionName: "collapsed-child",
	}); err != nil {
		t.Fatal(err)
	}

	reg := makeTestAGYRegistry(t, map[int]string{
		1001: "live-parent",
		1002: "live-child",
		1003: "collapsed-live-child",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "proj-1", CreatedAt: 101, CCProject: "proj"},
			{ID: "$2", Name: "proj-2", CreatedAt: 102, CCProject: "proj"},
			{ID: "$3", Name: "collapsed-child", CreatedAt: 103, CCProject: "proj"},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001, CWD: "/work/proj"},
			{SessionID: "$2", PaneID: "%2", WindowActive: true, PaneActive: true, Command: "agy", PID: 1002, CWD: "/work/proj"},
			{SessionID: "$3", PaneID: "%3", WindowActive: true, PaneActive: true, Command: "agy", PID: 1003, CWD: "/work/proj"},
		},
	}

	avID := func(cid string) string { return "antigravity-cli:" + cid }
	baseAV := &mockAV{
		sessions: map[string]agentsview.Session{
			avID("ghost-root"):                {ID: avID("ghost-root"), Agent: "antigravity-cli", DisplayName: "Ghost Root", Project: "proj", StartedAt: "2026-01-01T00:00:00Z"},
			avID("live-parent"):               {ID: avID("live-parent"), Agent: "antigravity-cli", DisplayName: "Live Parent", Project: "proj", StartedAt: "2026-01-01T01:00:00Z"},
			avID("live-child"):                {ID: avID("live-child"), Agent: "antigravity-cli", DisplayName: "Live Child", Project: "proj", StartedAt: "2026-01-01T02:00:00Z"},
			avID("collapsed-live-child"):      {ID: avID("collapsed-live-child"), Agent: "antigravity-cli", DisplayName: "Collapsed Live Child", Project: "proj", StartedAt: "2026-01-01T02:30:00Z"},
			avID("exited-logical"):            {ID: avID("exited-logical"), Agent: "antigravity-cli", DisplayName: "Exited Logical", Project: "proj", StartedAt: "2026-01-01T03:00:00Z", MessageCount: 8},
			avID("exited-grandchild-logical"): {ID: avID("exited-grandchild-logical"), Agent: "antigravity-cli", DisplayName: "Exited Grandchild Logical", Project: "proj", StartedAt: "2026-01-01T05:00:00Z"},
			avID("logical-subagent"):          {ID: avID("logical-subagent"), Agent: "antigravity-cli", DisplayName: "Logical Subagent", RelationshipType: "subagent", Project: "proj"},
			avID("deleted-child"):             {ID: avID("deleted-child"), Agent: "antigravity-cli", DisplayName: "Deleted Child", DeletedAt: "2026-01-02T00:00:00Z"},
			avID("exited-uncle"):              {ID: avID("exited-uncle"), Agent: "antigravity-cli", DisplayName: "Exited Uncle", Project: "proj", StartedAt: "2026-01-01T01:30:00Z"},
			avID("unrelated-root"):            {ID: avID("unrelated-root"), Agent: "antigravity-cli", DisplayName: "Unrelated Root"},
			avID("unrelated-child"):           {ID: avID("unrelated-child"), Agent: "antigravity-cli", DisplayName: "Unrelated Child"},
		},
		continuations: []agentsview.Continuation{
			{SessionID: avID("live-parent"), PreviousSessionID: avID("ghost-root")},
			{SessionID: avID("live-child"), PreviousSessionID: avID("live-parent")},
			{SessionID: avID("collapsed-live-child"), PreviousSessionID: avID("live-parent")},
			{SessionID: avID("exited-logical"), PreviousSessionID: avID("live-parent")},
			{SessionID: avID("exited-grandchild-logical"), PreviousSessionID: avID("exited-fork")},
			{SessionID: avID("logical-subagent"), PreviousSessionID: avID("live-parent")},
			{SessionID: avID("deleted-child"), PreviousSessionID: avID("live-parent")},
			{SessionID: avID("exited-uncle"), PreviousSessionID: avID("ghost-root")},
			{SessionID: avID("unrelated-child"), PreviousSessionID: avID("unrelated-root")},
		},
	}
	av := &mockAVWithChildren{
		mockAV: baseAV,
		childrenByParent: map[string][]agentsview.Session{
			avID("live-parent"): {
				{
					ID:               avID("exited-fork"),
					Agent:            "antigravity-cli",
					ParentSessionID:  avID("live-parent"),
					RelationshipType: "fork",
					DisplayName:      "Exited Fork",
					Project:          "proj",
					StartedAt:        "2026-01-01T04:00:00Z",
				},
				{
					ID:               avID("internal-subagent"),
					Agent:            "antigravity-cli",
					ParentSessionID:  avID("live-parent"),
					RelationshipType: "subagent",
					DisplayName:      "Internal Subagent",
				},
			},
			avID("exited-logical"): {
				{
					ID:               avID("exited-grandchild-native"),
					Agent:            "antigravity-cli",
					ParentSessionID:  avID("exited-logical"),
					RelationshipType: "fork",
					DisplayName:      "Exited Grandchild Native",
					Project:          "proj",
					StartedAt:        "2026-01-01T03:30:00Z",
				},
			},
		},
	}

	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(nil))

	// 1. Default build (IncludeExitedChildren: false) must NOT include any exited leaf children.
	defaultRes, err := b.Build(ctx, false)
	if err != nil {
		t.Fatalf("default Build error = %v", err)
	}
	if defaultRes.Tree.IncludeExitedChildren {
		t.Fatal("default Build should have IncludeExitedChildren=false")
	}
	if av.childCalls.Load() != 0 {
		t.Fatalf("default Build should not call GetChildSessions, got %d calls", av.childCalls.Load())
	}
	defaultNodes := flattenByAV(defaultRes.Tree.Roots)
	if len(defaultNodes) != 3 {
		t.Fatalf("default Build expected 3 nodes (ghost-root, live-parent, live-child), got %d: %v", len(defaultNodes), keysOf(defaultNodes))
	}

	// 2. Expanded build (IncludeExitedChildren: true) pulls in all exited descendants as ghost nodes.
	expandedRes, err := b.BuildWithOptions(ctx, BuildOptions{IncludeExitedChildren: true})
	if err != nil {
		t.Fatalf("expanded BuildWithOptions error = %v", err)
	}
	if !expandedRes.Tree.IncludeExitedChildren {
		t.Fatal("expanded BuildWithOptions should report IncludeExitedChildren=true")
	}
	if expandedRes.Tree.AgentsViewOK == nil || !*expandedRes.Tree.AgentsViewOK {
		t.Fatalf("expected AgentsViewOK=true, got %+v (%q)", expandedRes.Tree.AgentsViewOK, expandedRes.Tree.AgentsViewError)
	}
	if len(expandedRes.Tree.Roots) != 1 || expandedRes.Tree.Roots[0].AVSessionID != avID("ghost-root") {
		t.Fatalf("expected single root ghost-root, got %+v", expandedRes.Tree.Roots)
	}

	nodes := flattenByAV(expandedRes.Tree.Roots)
	wantIncluded := []string{
		avID("ghost-root"),
		avID("live-parent"),
		avID("live-child"),
		avID("exited-logical"),
		avID("exited-grandchild-native"),
		avID("exited-fork"),
		avID("exited-grandchild-logical"),
		avID("exited-uncle"),
	}
	for _, id := range wantIncluded {
		if nodes[id] == nil {
			t.Errorf("expected %s in expanded tree, present=%v", id, keysOf(nodes))
		}
	}

	wantExcluded := []string{
		avID("internal-subagent"),
		avID("logical-subagent"),
		avID("deleted-child"),
		avID("collapsed-live-child"),
		avID("unrelated-root"),
		avID("unrelated-child"),
	}
	for _, id := range wantExcluded {
		if nodes[id] != nil {
			t.Errorf("unexpected %s in expanded tree", id)
		}
	}

	// Verify kinds and parent-child wiring.
	exitedLogical := nodes[avID("exited-logical")]
	if exitedLogical.Kind != "ghost" || exitedLogical.State != state.StateGhost || exitedLogical.ParentNodeKey != "av:"+avID("live-parent") || exitedLogical.MessageCount != 8 {
		t.Fatalf("unexpected exited-logical node: %+v", exitedLogical)
	}
	if len(exitedLogical.Children) != 1 || exitedLogical.Children[0].AVSessionID != avID("exited-grandchild-native") {
		t.Fatalf("unexpected children under exited-logical: %+v", exitedLogical.Children)
	}
	exitedFork := nodes[avID("exited-fork")]
	if exitedFork.Kind != "ghost" || exitedFork.ParentNodeKey != "av:"+avID("live-parent") {
		t.Fatalf("unexpected exited-fork node: %+v", exitedFork)
	}
	if len(exitedFork.Children) != 1 || exitedFork.Children[0].AVSessionID != avID("exited-grandchild-logical") {
		t.Fatalf("unexpected children under exited-fork: %+v", exitedFork.Children)
	}
	// Collapsed live child remains in Collapsed drawer only.
	if len(expandedRes.Tree.Collapsed) != 1 || expandedRes.Tree.Collapsed[0].AVSessionID != avID("collapsed-live-child") {
		t.Fatalf("expected collapsed-live-child in Collapsed list, got %+v", expandedRes.Tree.Collapsed)
	}
	// Ghost nodes must never inflate unread count.
	if expandedRes.Tree.UnreadCount != 0 {
		t.Fatalf("expected UnreadCount=0, got %d", expandedRes.Tree.UnreadCount)
	}
}

func TestExpandExitedChildrenRespectsAuthoritativeParentAndCycles(t *testing.T) {
	ctx := context.Background()
	avID := func(cid string) string { return "antigravity-cli:" + cid }

	reg := makeTestAGYRegistry(t, map[int]string{1001: "p1"})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "p1", CreatedAt: 101}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001}},
	}
	av := &mockAVWithChildren{
		mockAV: &mockAV{
			sessions: map[string]agentsview.Session{
				avID("p1"):         {ID: avID("p1"), Agent: "antigravity-cli", DisplayName: "P1"},
				avID("overridden"): {ID: avID("overridden"), Agent: "antigravity-cli", ParentSessionID: avID("other-root"), DisplayName: "Overridden"},
				avID("cycle-a"):    {ID: avID("cycle-a"), Agent: "antigravity-cli", DisplayName: "Cycle A"},
				avID("cycle-b"):    {ID: avID("cycle-b"), Agent: "antigravity-cli", DisplayName: "Cycle B"},
			},
			continuations: []agentsview.Continuation{
				// Stale logical link pointing to p1 while native parent_session_id points to other-root.
				{SessionID: avID("overridden"), PreviousSessionID: avID("p1")},
				// Cycle: p1 -> cycle-a -> cycle-b -> cycle-a (and cycle-a -> p1).
				{SessionID: avID("cycle-a"), PreviousSessionID: avID("p1")},
				{SessionID: avID("cycle-b"), PreviousSessionID: avID("cycle-a")},
				{SessionID: avID("p1"), PreviousSessionID: avID("cycle-b")},
			},
		},
	}

	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, state.NewMachine(nil))
	res, err := b.BuildWithOptions(ctx, BuildOptions{IncludeExitedChildren: true})
	if err != nil {
		t.Fatalf("BuildWithOptions error = %v", err)
	}
	nodes := flattenByAV(res.Tree.Roots)
	if nodes[avID("overridden")] != nil {
		t.Fatalf("session whose native parent overrides stale logical link must not attach under p1")
	}
	if nodes[avID("p1")] == nil {
		t.Fatal("live p1 must stay in tree despite continuation cycle")
	}
}

func TestExpandExitedChildrenSharedBuildCacheIsolationAndErrorReporting(t *testing.T) {
	ctx := context.Background()
	avID := func(cid string) string { return "antigravity-cli:" + cid }

	reg := makeTestAGYRegistry(t, map[int]string{1001: "p1"})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "p1", CreatedAt: 101}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001}},
	}
	av := &mockAVWithChildren{
		mockAV: &mockAV{
			sessions: map[string]agentsview.Session{
				avID("p1"): {ID: avID("p1"), Agent: "antigravity-cli", DisplayName: "P1"},
				avID("c1"): {ID: avID("c1"), Agent: "antigravity-cli", DisplayName: "Exited C1"},
			},
			continuations: []agentsview.Continuation{
				{SessionID: avID("c1"), PreviousSessionID: avID("p1")},
			},
		},
	}

	sm := state.NewMachine(nil)
	now := time.Unix(1700000000, 0)
	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, sm)
	b.nowFn = func() time.Time { return now }

	// Normal build then expanded build within TTL must NOT return the normal cached tree.
	resPlain, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	resExpanded, err := b.BuildWithOptions(ctx, BuildOptions{IncludeExitedChildren: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(flattenByAV(resPlain.Tree.Roots)) != 1 {
		t.Fatalf("plain build should have 1 node, got %d", len(flattenByAV(resPlain.Tree.Roots)))
	}
	if len(flattenByAV(resExpanded.Tree.Roots)) != 2 {
		t.Fatalf("expanded build should have 2 nodes, got %d", len(flattenByAV(resExpanded.Tree.Roots)))
	}

	// Second expanded build within TTL reuses the cached expanded result.
	callsBefore := av.childCalls.Load()
	resExpanded2, err := b.BuildWithOptions(ctx, BuildOptions{IncludeExitedChildren: true})
	if err != nil {
		t.Fatal(err)
	}
	if resExpanded2 != resExpanded || av.childCalls.Load() != callsBefore {
		t.Fatalf("expected shared expanded build within TTL")
	}

	// Native GetChildSessions error reports AgentsViewOK=false while still expanding logical continuations.
	av.childrenErr = map[string]error{avID("p1"): errors.New("connection refused")}
	resErr, err := b.BuildWithOptions(ctx, BuildOptions{Refresh: true, IncludeExitedChildren: true})
	if err != nil {
		t.Fatalf("BuildWithOptions with child error should degrade gracefully, got %v", err)
	}
	if resErr.Tree.AgentsViewOK == nil || *resErr.Tree.AgentsViewOK {
		t.Fatalf("expected AgentsViewOK=false on child fetch error, got %+v", resErr.Tree.AgentsViewOK)
	}
	if flattenByAV(resErr.Tree.Roots)[avID("c1")] == nil {
		t.Fatal("logical continuation child should still expand when native GetChildSessions fails")
	}
}

func flattenByAV(roots []*TreeNode) map[string]*TreeNode {
	out := make(map[string]*TreeNode)
	var walk func([]*TreeNode)
	walk = func(nodes []*TreeNode) {
		for _, n := range nodes {
			if n.AVSessionID != "" {
				out[n.AVSessionID] = n
			}
			walk(n.Children)
		}
	}
	walk(roots)
	return out
}

func keysOf(m map[string]*TreeNode) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
