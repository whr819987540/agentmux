package tree

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

func TestInactiveWorkspaceTrees_LifecyclePromptKeepReviveAndRePrompt(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := func(cid string) string { return "antigravity-cli:" + cid }

	// Seed a workspace with a two-node tree (root -> child) plus a legacy dead tree
	// and a pure-shell session.
	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name: "Sprint",
		Members: []store.WorkspaceMember{
			{MemberKey: "av:" + avID("root"), AVSessionID: avID("root"), LifecycleState: store.WorkspaceMemberLifecycleActive},
			{MemberKey: "av:" + avID("child"), AVSessionID: avID("child"), LifecycleState: store.WorkspaceMemberLifecycleActive},
			{MemberKey: "av:" + avID("legacy-dead"), AVSessionID: avID("legacy-dead"), LifecycleState: store.WorkspaceMemberLifecycleLegacy},
			{MemberKey: "tmux:$99:999", TmuxSessionID: "$99", TmuxCreatedAt: 999, LifecycleState: store.WorkspaceMemberLifecycleActive},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	reg := makeTestAGYRegistry(t, map[int]string{
		1001: "root",
		1002: "child",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "root", CreatedAt: 101, CCProject: "proj"},
			{ID: "$2", Name: "child", CreatedAt: 102, CCProject: "proj"},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001, CWD: "/work/proj"},
			{SessionID: "$2", PaneID: "%2", WindowActive: true, PaneActive: true, Command: "agy", PID: 1002, CWD: "/work/proj"},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID("root"):        {ID: avID("root"), Agent: "antigravity-cli", DisplayName: "Root Task", Project: "proj", StartedAt: "2026-01-01T00:00:00Z"},
			avID("child"):       {ID: avID("child"), Agent: "antigravity-cli", DisplayName: "Child Task", ParentSessionID: avID("root"), Project: "proj", StartedAt: "2026-01-01T01:00:00Z"},
			avID("legacy-dead"): {ID: avID("legacy-dead"), Agent: "antigravity-cli", DisplayName: "Ancient Dead", Project: "proj", StartedAt: "2025-12-01T00:00:00Z"},
		},
	}

	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(nil))

	// 1. Both live -> active tree in Roots, NO inactive workspace trees (legacy-dead & shell ignored).
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 1 || len(res.Tree.InactiveWorkspaceTrees) != 0 {
		t.Fatalf("while live: roots=%d inactive=%d, want 1 and 0", len(res.Tree.Roots), len(res.Tree.InactiveWorkspaceTrees))
	}

	// 2. Root exits, child still live -> tree still active, NO inactive workspace trees.
	tm.sessions = []tmux.Session{{ID: "$2", Name: "child", CreatedAt: 102, CCProject: "proj"}}
	tm.panes = []tmux.Pane{{SessionID: "$2", PaneID: "%2", WindowActive: true, PaneActive: true, Command: "agy", PID: 1002, CWD: "/work/proj"}}
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 1 || len(res.Tree.InactiveWorkspaceTrees) != 0 {
		t.Fatalf("with child still live: roots=%d inactive=%d, want 1 and 0", len(res.Tree.Roots), len(res.Tree.InactiveWorkspaceTrees))
	}

	// 3. Child also exits -> Roots empty, InactiveWorkspaceTrees has 1 pending pure-ghost tree (root -> child).
	tm.sessions = nil
	tm.panes = nil
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 0 {
		t.Fatalf("after all exit: roots=%d, want 0", len(res.Tree.Roots))
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("after all exit: inactive=%d, want 1", len(res.Tree.InactiveWorkspaceTrees))
	}
	inactive := res.Tree.InactiveWorkspaceTrees[0]
	if inactive.WorkspaceID != ws.ID || inactive.TreeKey != "av:"+avID("root") || inactive.Status != store.WorkspaceMemberLifecyclePending {
		t.Fatalf("unexpected inactive entry: %+v", inactive)
	}
	if inactive.Root.Kind != "ghost" || len(inactive.Root.Children) != 1 || inactive.Root.Children[0].AVSessionID != avID("child") {
		t.Fatalf("expected pure-ghost root->child tree, got %+v", inactive.Root)
	}

	// 4. User chooses "Keep in workspace" -> status becomes retained, stays visible as ghost tree.
	if _, err := st.SetWorkspaceMembersLifecycle(ctx, ws.ID, nil, []string{avID("root"), avID("child")}, store.WorkspaceMemberLifecycleRetained); err != nil {
		t.Fatal(err)
	}
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 || res.Tree.InactiveWorkspaceTrees[0].Status != store.WorkspaceMemberLifecycleRetained {
		t.Fatalf("after keep: got %+v, want 1 retained tree", res.Tree.InactiveWorkspaceTrees)
	}

	// 5. User revives child -> tree returns to Roots, members promoted back to active, InactiveWorkspaceTrees empty.
	tm.sessions = []tmux.Session{{ID: "$20", Name: "child-revived", CreatedAt: 202, CCProject: "proj"}}
	tm.panes = []tmux.Pane{{SessionID: "$20", PaneID: "%20", WindowActive: true, PaneActive: true, Command: "agy", PID: 1002, CWD: "/work/proj"}}
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 1 || len(res.Tree.InactiveWorkspaceTrees) != 0 {
		t.Fatalf("after revive: roots=%d inactive=%d, want 1 and 0", len(res.Tree.Roots), len(res.Tree.InactiveWorkspaceTrees))
	}

	// 6. Revived child exits again -> MUST prompt again (status = pending)!
	tm.sessions = nil
	tm.panes = nil
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 || res.Tree.InactiveWorkspaceTrees[0].Status != store.WorkspaceMemberLifecyclePending {
		t.Fatalf("after second exit: got %+v, want status=pending (ask again)", res.Tree.InactiveWorkspaceTrees)
	}
}

func TestInactiveWorkspaceTrees_SkipsCollapsedLostAndAVFailure(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := func(cid string) string { return "antigravity-cli:" + cid }

	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name: "Edge Cases",
		Members: []store.WorkspaceMember{
			{MemberKey: "av:" + avID("root-col"), AVSessionID: avID("root-col"), LifecycleState: store.WorkspaceMemberLifecycleActive},
			{MemberKey: "av:" + avID("child-col"), AVSessionID: avID("child-col"), LifecycleState: store.WorkspaceMemberLifecycleActive},
			{MemberKey: "av:" + avID("lost-sess"), AVSessionID: avID("lost-sess"), TmuxSessionID: "$50", TmuxCreatedAt: 500, LifecycleState: store.WorkspaceMemberLifecycleActive},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// child-col is still running in tmux, just collapsed (hidden in 已收起).
	if err := st.HideSession(ctx, store.HiddenSession{
		TmuxSessionID:   "$10",
		TmuxCreatedAt:   110,
		TmuxSessionName: "child-col",
	}); err != nil {
		t.Fatal(err)
	}

	// lost-sess was lost when the tmux server crashed (recoverable).
	now := time.Now().UTC()
	if err := st.ObserveArchiveSession(ctx, store.SessionArchive{
		TmuxSessionID: "$50",
		TmuxCreatedAt: 500,
		SessionName:   "lost-sess",
		AgentType:     "agy",
		AVSessionID:   avID("lost-sess"),
		RawCID:        "lost-sess",
		Status:        store.ArchiveActive,
	}, now); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListSessionArchive(ctx, store.ArchiveActive)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 active archive row, got %+v (%v)", rows, err)
	}
	if _, err := st.MarkSessionArchivesEnded(ctx, []store.ArchiveEnd{{
		ID:     rows[0].ID,
		Status: store.ArchiveLost,
		Reason: "server_gone",
	}}, now); err != nil {
		t.Fatal(err)
	}

	reg := makeTestAGYRegistry(t, map[int]string{1010: "child-col"})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$10", Name: "child-col", CreatedAt: 110, CCProject: "proj"}},
		panes:    []tmux.Pane{{SessionID: "$10", PaneID: "%10", WindowActive: true, PaneActive: true, Command: "agy", PID: 1010, CWD: "/work/proj"}},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID("root-col"):  {ID: avID("root-col"), Agent: "antigravity-cli", DisplayName: "Root Collapsed", Project: "proj"},
			avID("child-col"): {ID: avID("child-col"), Agent: "antigravity-cli", DisplayName: "Child Collapsed", ParentSessionID: avID("root-col"), Project: "proj"},
			avID("lost-sess"): {ID: avID("lost-sess"), Agent: "antigravity-cli", DisplayName: "Lost Session", Project: "proj"},
		},
	}

	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(nil))
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 0 {
		t.Fatalf("expected 0 inactive trees (collapsed child is live, lost-sess is recoverable), got %+v", res.Tree.InactiveWorkspaceTrees)
	}

	// Verify neither tree transitioned to pending in DB.
	loadedWS, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range loadedWS.Members {
		if m.LifecycleState != store.WorkspaceMemberLifecycleActive {
			t.Fatalf("member %s transitioned unexpectedly to %q", m.MemberKey, m.LifecycleState)
		}
	}

	// Now verify AgentsView failure does NOT transition active -> pending even when tmux is empty.
	tm.sessions = nil
	tm.panes = nil
	av.getByIDsErr = errors.New("agentsview offline")
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 0 {
		t.Fatalf("expected 0 inactive trees during AV failure, got %+v", res.Tree.InactiveWorkspaceTrees)
	}
	loadedWS, _ = st.GetWorkspace(ctx, ws.ID)
	for _, m := range loadedWS.Members {
		if m.LifecycleState != store.WorkspaceMemberLifecycleActive {
			t.Fatalf("member %s transitioned during AV failure to %q", m.MemberKey, m.LifecycleState)
		}
	}
}

func TestInactiveWorkspaceTrees_MultiWorkspaceIndependence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := func(cid string) string { return "antigravity-cli:" + cid }
	wsA, err := st.CreateWorkspace(ctx, store.Workspace{
		Name:    "WS A",
		Members: []store.WorkspaceMember{{MemberKey: "av:" + avID("shared"), AVSessionID: avID("shared"), LifecycleState: store.WorkspaceMemberLifecycleActive}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := st.CreateWorkspace(ctx, store.Workspace{
		Name:    "WS B",
		Members: []store.WorkspaceMember{{MemberKey: "av:" + avID("shared"), AVSessionID: avID("shared"), LifecycleState: store.WorkspaceMemberLifecycleActive}},
	})
	if err != nil {
		t.Fatal(err)
	}

	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID("shared"): {ID: avID("shared"), Agent: "antigravity-cli", DisplayName: "Shared Tree", Project: "proj"},
		},
	}
	b := NewBuilder(&mockTmux{}, av, st, makeTestAGYRegistry(t, nil), &config.ProjectRegistry{}, state.NewMachine(nil))

	// Both workspaces get independent pending entries.
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 2 {
		t.Fatalf("expected 2 inactive entries (one per workspace), got %d", len(res.Tree.InactiveWorkspaceTrees))
	}

	// Keep in WS A, remove from WS B -> only WS A remains as retained.
	if _, err := st.SetWorkspaceMembersLifecycle(ctx, wsA.ID, nil, []string{avID("shared")}, store.WorkspaceMemberLifecycleRetained); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RemoveWorkspaceMembers(ctx, wsB.ID, nil, []string{avID("shared")}, nil); err != nil {
		t.Fatal(err)
	}

	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("expected 1 inactive entry after removing from WS B, got %+v", res.Tree.InactiveWorkspaceTrees)
	}
	if res.Tree.InactiveWorkspaceTrees[0].WorkspaceID != wsA.ID || res.Tree.InactiveWorkspaceTrees[0].Status != store.WorkspaceMemberLifecycleRetained {
		t.Fatalf("unexpected remaining inactive entry: %+v", res.Tree.InactiveWorkspaceTrees[0])
	}
}

func TestInactiveWorkspaceTrees_RootOnlyBackfillConversationSwitchAndKill(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := func(cid string) string { return "antigravity-cli:" + cid }

	// Root-only session created directly inside a workspace starts as a tmux-only member.
	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name: "Solo Root WS",
		Members: []store.WorkspaceMember{
			{
				MemberKey:      "tmux:$1:101",
				TmuxSessionID:  "$1",
				TmuxCreatedAt:  101,
				LifecycleState: store.WorkspaceMemberLifecycleActive,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	sm := state.NewMachine(nil)
	_, subCh, unsub := sm.Subscribe()
	defer unsub()

	drainReasons := func() []string {
		var reasons []string
		for {
			select {
			case ev := <-subCh:
				if ev.Event == "tree_updated" {
					if payload, ok := ev.Data.(state.TreeUpdatedPayload); ok && payload.Reason != "" {
						reasons = append(reasons, payload.Reason)
					}
				}
			default:
				return reasons
			}
		}
	}

	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "solo-root", CreatedAt: 101, CCProject: "proj"}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001, CWD: "/work/proj"}},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID("root-v2"): {ID: avID("root-v2"), Agent: "antigravity-cli", DisplayName: "Root V2", Project: "proj", StartedAt: "2026-01-01T01:00:00Z"},
		},
	}

	// 1. Agent first starts with root-v1 (e.g. initial conversation before /clear).
	b := NewBuilder(tm, av, st, makeTestAGYRegistry(t, map[int]string{1001: "root-v1"}), &config.ProjectRegistry{}, sm)
	if _, err := b.Build(ctx, true); err != nil {
		t.Fatal(err)
	}
	reasons := drainReasons()
	foundWSBroadcast := false
	for _, r := range reasons {
		if r == "workspaces_updated" {
			foundWSBroadcast = true
		}
	}
	if !foundWSBroadcast {
		t.Fatalf("expected workspaces_updated broadcast after backfilling root-only AV ID, got %v", reasons)
	}
	loadedWS, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil || len(loadedWS.Members) != 1 || loadedWS.Members[0].AVSessionID != avID("root-v1") {
		t.Fatalf("after initial backfill: members=%+v err=%v", loadedWS.Members, err)
	}

	// 2. Agent switches to root-v2 (/clear or /new) inside the same tmux session.
	b.registry = makeTestAGYRegistry(t, map[int]string{1001: "root-v2"})
	if _, err := b.Build(ctx, true); err != nil {
		t.Fatal(err)
	}
	reasons = drainReasons()
	foundWSBroadcast = false
	for _, r := range reasons {
		if r == "workspaces_updated" {
			foundWSBroadcast = true
		}
	}
	if !foundWSBroadcast {
		t.Fatalf("expected workspaces_updated broadcast after tmux-keyed root switched conversation, got %v", reasons)
	}
	loadedWS, err = st.GetWorkspace(ctx, ws.ID)
	if err != nil || len(loadedWS.Members) != 1 || loadedWS.Members[0].AVSessionID != avID("root-v2") {
		t.Fatalf("after conversation switch: members=%+v err=%v", loadedWS.Members, err)
	}

	// 3. Root-only session is destroyed -> must produce 1 pending inactive workspace tree for root-v2.
	tm.sessions = nil
	tm.panes = nil
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 0 {
		t.Fatalf("after kill: roots=%d, want 0", len(res.Tree.Roots))
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("after kill: inactive=%d, want 1", len(res.Tree.InactiveWorkspaceTrees))
	}
	entry := res.Tree.InactiveWorkspaceTrees[0]
	if entry.WorkspaceID != ws.ID || entry.TreeKey != "av:"+avID("root-v2") || entry.Status != store.WorkspaceMemberLifecyclePending {
		t.Fatalf("unexpected root-only inactive entry: %+v", entry)
	}
	if entry.Root == nil || entry.Root.Kind != "ghost" || entry.Root.AVSessionID != avID("root-v2") || len(entry.Root.Children) != 0 {
		t.Fatalf("unexpected root-only ghost node: %+v", entry.Root)
	}
}

func TestInactiveWorkspaceTrees_RootWithUncreatedForkedChildBothExit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := func(cid string) string { return "antigravity-cli:" + cid }

	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name: "Forked Uncreated Child WS",
		Members: []store.WorkspaceMember{
			{
				MemberKey:      "tmux:$1:101",
				TmuxSessionID:  "$1",
				TmuxCreatedAt:  101,
				LifecycleState: store.WorkspaceMemberLifecycleActive,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Forked child $2 has a pending continuation under root, but no conversation created yet (no AV ID).
	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$2",
		TmuxSessionName:   "child-uncreated",
		TmuxCreatedAt:     202,
		AgentType:         "agy",
		ProfileID:         "agy",
		ParentAVSessionID: avID("root"),
		Status:            "pending",
	}); err != nil {
		t.Fatal(err)
	}

	reg := makeTestAGYRegistry(t, map[int]string{1001: "root"})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "root", CreatedAt: 101, CCProject: "proj"},
			{ID: "$2", Name: "child-uncreated", CreatedAt: 202, CCProject: "proj"},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001, CWD: "/work/proj"},
			{SessionID: "$2", PaneID: "%2", WindowActive: true, PaneActive: true, Command: "agy", PID: 1002, CWD: "/work/proj"},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID("root"): {ID: avID("root"), Agent: "antigravity-cli", DisplayName: "Root Task", Project: "proj", StartedAt: "2026-01-01T00:00:00Z"},
		},
	}

	sm := state.NewMachine(nil)
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, sm)

	// 1. Both live -> 1 active tree (root -> uncreated child), 0 inactive trees.
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 1 || len(res.Tree.Roots[0].Children) != 1 || len(res.Tree.InactiveWorkspaceTrees) != 0 {
		t.Fatalf("while live: roots=%+v inactive=%d", res.Tree.Roots, len(res.Tree.InactiveWorkspaceTrees))
	}

	// 2. Uncreated child exits first -> poller broadcasts sessions_changed, root still live, 0 inactive trees.
	tm.sessions = []tmux.Session{{ID: "$1", Name: "root", CreatedAt: 101, CCProject: "proj"}}
	tm.panes = []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001, CWD: "/work/proj"}}
	sm.BroadcastTreeUpdated("sessions_changed")
	res, err = b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 1 || len(res.Tree.InactiveWorkspaceTrees) != 0 {
		t.Fatalf("after child exit: roots=%d inactive=%d, want 1 and 0", len(res.Tree.Roots), len(res.Tree.InactiveWorkspaceTrees))
	}

	// 3. Root also exits -> poller broadcasts sessions_changed, must prompt with 1 pending pure-ghost tree for root.
	tm.sessions = nil
	tm.panes = nil
	sm.BroadcastTreeUpdated("sessions_changed")
	res, err = b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 0 || len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("after both exit: roots=%d inactive=%d, want 0 and 1", len(res.Tree.Roots), len(res.Tree.InactiveWorkspaceTrees))
	}
	entry := res.Tree.InactiveWorkspaceTrees[0]
	if entry.WorkspaceID != ws.ID || entry.TreeKey != "av:"+avID("root") || entry.Status != store.WorkspaceMemberLifecyclePending {
		t.Fatalf("unexpected inactive entry after root+uncreated-child exit: %+v", entry)
	}
}

type negativeCachingMockAV struct {
	*mockAV
	unknown map[string]bool
}

func (m *negativeCachingMockAV) GetSessionsByIDs(ctx context.Context, ids []string) ([]agentsview.Session, error) {
	filtered := make([]string, 0, len(ids))
	for _, id := range ids {
		if m.unknown[id] {
			continue
		}
		filtered = append(filtered, id)
	}
	return m.mockAV.GetSessionsByIDs(ctx, filtered)
}

func (m *negativeCachingMockAV) InvalidateUnknown(ids []string) {
	for _, id := range ids {
		delete(m.unknown, id)
	}
}

func TestInactiveWorkspaceTrees_BypassesUnknownAVCacheOnExit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := "antigravity-cli:fresh-root"
	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name: "Fresh Root WS",
		Members: []store.WorkspaceMember{
			{MemberKey: "av:" + avID, AVSessionID: avID, LifecycleState: store.WorkspaceMemberLifecycleActive},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate an earlier poll before AgentsView indexed fresh-root putting it in unknownCache.
	av := &negativeCachingMockAV{
		mockAV: &mockAV{
			sessions: map[string]agentsview.Session{
				avID: {ID: avID, Agent: "antigravity-cli", DisplayName: "Fresh Root", Project: "proj"},
			},
		},
		unknown: map[string]bool{avID: true},
	}

	b := NewBuilder(&mockTmux{}, av, st, makeTestAGYRegistry(t, nil), &config.ProjectRegistry{}, state.NewMachine(nil))

	// Non-refresh build (as triggered when a user exits the terminal) must bypass unknownCache.
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("expected 1 inactive tree after bypassing unknownCache, got %+v", res.Tree.InactiveWorkspaceTrees)
	}
	if res.Tree.InactiveWorkspaceTrees[0].WorkspaceID != ws.ID || res.Tree.InactiveWorkspaceTrees[0].Status != store.WorkspaceMemberLifecyclePending {
		t.Fatalf("unexpected entry: %+v", res.Tree.InactiveWorkspaceTrees[0])
	}
}

func TestInactiveWorkspaceTrees_SupersededArchiveLostDoesNotBlockPrompt(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := "antigravity-cli:revived-root"
	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name: "Superseded Lost WS",
		Members: []store.WorkspaceMember{
			{MemberKey: "av:" + avID, AVSessionID: avID, TmuxSessionID: "$1", TmuxCreatedAt: 100, LifecycleState: store.WorkspaceMemberLifecycleActive},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	// Earlier generation $1 was lost in a tmux server crash and never dismissed.
	if err := st.ObserveArchiveSession(ctx, store.SessionArchive{
		TmuxSessionID: "$1",
		TmuxCreatedAt: 100,
		SessionName:   "root-old",
		AgentType:     "agy",
		AVSessionID:   avID,
		RawCID:        "revived-root",
		Status:        store.ArchiveActive,
	}, now); err != nil {
		t.Fatal(err)
	}
	rows, _ := st.ListSessionArchive(ctx, store.ArchiveActive)
	if _, err := st.MarkSessionArchivesEnded(ctx, []store.ArchiveEnd{{
		ID:     rows[0].ID,
		Status: store.ArchiveLost,
		Reason: "server_gone",
	}}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}

	// Later generation $10 revived the same conversation and was cleanly killed by the user.
	if err := st.ObserveArchiveSession(ctx, store.SessionArchive{
		TmuxSessionID: "$10",
		TmuxCreatedAt: 200,
		SessionName:   "root-new",
		AgentType:     "agy",
		AVSessionID:   avID,
		RawCID:        "revived-root",
		Status:        store.ArchiveActive,
	}, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkSessionArchiveKilled(ctx, "$10", 200, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}

	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID: {ID: avID, Agent: "antigravity-cli", DisplayName: "Revived Root", Project: "proj"},
		},
	}
	b := NewBuilder(&mockTmux{}, av, st, makeTestAGYRegistry(t, nil), &config.ProjectRegistry{}, state.NewMachine(nil))

	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("expected 1 inactive tree when ArchiveLost was superseded by ArchiveKilled, got %+v", res.Tree.InactiveWorkspaceTrees)
	}
	if res.Tree.InactiveWorkspaceTrees[0].WorkspaceID != ws.ID || res.Tree.InactiveWorkspaceTrees[0].Status != store.WorkspaceMemberLifecyclePending {
		t.Fatalf("unexpected entry: %+v", res.Tree.InactiveWorkspaceTrees[0])
	}
}

func TestInactiveWorkspaceTrees_LegacyPromotedDuringPollBeforeExit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	avID := "antigravity-cli:legacy-live-root"
	ws, err := st.CreateWorkspace(ctx, store.Workspace{
		Name: "Upgraded WS",
		Members: []store.WorkspaceMember{
			{MemberKey: "av:" + avID, AVSessionID: avID, LifecycleState: store.WorkspaceMemberLifecycleLegacy},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "root", CreatedAt: 101, CCProject: "proj"}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 1001, CWD: "/work/proj"}},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID: {ID: avID, Agent: "antigravity-cli", DisplayName: "Upgraded Root", Project: "proj"},
		},
	}
	b := NewBuilder(tm, av, st, makeTestAGYRegistry(t, map[int]string{1001: "legacy-live-root"}), &config.ProjectRegistry{}, state.NewMachine(nil))

	// Only PollLiveSessions runs while live (no Build yet), then session exits before first Build.
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	tm.sessions = nil
	tm.panes = nil

	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("expected 1 pending inactive tree after poll promoted legacy member, got %+v", res.Tree.InactiveWorkspaceTrees)
	}
	if res.Tree.InactiveWorkspaceTrees[0].WorkspaceID != ws.ID || res.Tree.InactiveWorkspaceTrees[0].Status != store.WorkspaceMemberLifecyclePending {
		t.Fatalf("unexpected entry: %+v", res.Tree.InactiveWorkspaceTrees[0])
	}
}
