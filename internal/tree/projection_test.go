package tree

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

type mockTmux struct {
	sessions []tmux.Session
	panes    []tmux.Pane
}

func (m *mockTmux) ListSessions(context.Context) ([]tmux.Session, error) { return m.sessions, nil }
func (m *mockTmux) ListPanes(context.Context) ([]tmux.Pane, error)       { return m.panes, nil }
func (m *mockTmux) NewSession(context.Context, tmux.NewSessionOpts) (tmux.Session, error) {
	return tmux.Session{}, nil
}
func (m *mockTmux) RenameSession(context.Context, string, string) error     { return nil }
func (m *mockTmux) KillSession(context.Context, string) error               { return nil }
func (m *mockTmux) SendKeysLiteral(context.Context, string, string) error   { return nil }
func (m *mockTmux) SendKeys(context.Context, string, ...string) error       { return nil }
func (m *mockTmux) CapturePane(context.Context, string, int) (string, error) { return "", nil }
func (m *mockTmux) SetOption(context.Context, string, string, string) error { return nil }
func (m *mockTmux) Bin() string                                             { return "tmux" }
func (m *mockTmux) Socket() string                                          { return "" }

type mockAV struct {
	sessions      map[string]agentsview.Session
	continuations []agentsview.Continuation
	putFn         func(sessionID, prevID string) error
}

func (m *mockAV) GetSessionsByIDs(_ context.Context, ids []string) ([]agentsview.Session, error) {
	var out []agentsview.Session
	for _, id := range ids {
		if s, ok := m.sessions[id]; ok {
			out = append(out, s)
		}
	}
	return out, nil
}
func (m *mockAV) GetSession(_ context.Context, id string) (*agentsview.Session, error) {
	s, ok := m.sessions[id]
	if !ok {
		return nil, &agentsview.APIError{StatusCode: 404, Message: "not found"}
	}
	return &s, nil
}
func (m *mockAV) GetContinuations(context.Context) ([]agentsview.Continuation, error) {
	return m.continuations, nil
}
func (m *mockAV) PutContinuation(_ context.Context, sid, prev string) error {
	if m.putFn != nil {
		return m.putFn(sid, prev)
	}
	return nil
}
func (m *mockAV) DeleteContinuation(context.Context, string) error { return nil }
func (m *mockAV) InvalidateCache()                                 {}

func makeTestAGYRegistry(t *testing.T, pidCID map[int]string) *provider.Registry {
	t.Helper()
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	procRoot := filepath.Join(tmp, "proc")
	if err := os.MkdirAll(filepath.Join(mainDir, "presence"), 0o755); err != nil {
		t.Fatal(err)
	}
	for pid, cid := range pidCID {
		pidDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
		_ = os.MkdirAll(filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), 0o755)
		_ = os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755)
		_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("agy\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("agy\x00"), 0o644)
		if cid != "" {
			_ = os.Symlink(filepath.Join(mainDir, "presence", cid+".lock"), filepath.Join(pidDir, "fd", "10"))
		}
	}
	agy := provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: filepath.Join(tmp, "profiles"),
		BinDir:      filepath.Join(tmp, "bin"),
		ProcRoot:    procRoot,
	})
	return provider.NewRegistry(agy, provider.NewClaudeProvider(procRoot))
}

func TestProjectionSkeletonPruningOrphansPendingAndCollapsed(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Chain in AV:
	// root -> mid -> liveChild ($10, cid-live)
	// root -> deadBranch -> deadLeaf (must be pruned!)
	// collapsedAncestor ($20, cid-collapsed-anc) -> liveGrandchild ($21, cid-grandchild)
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:root": {
				ID:          "antigravity-cli:root",
				Agent:       "antigravity-cli",
				DisplayName: "Root Task",
				Project:     "todolist",
				StartedAt:   "2026-12-01T00:00:00Z",
			},
			"antigravity-cli:mid": {
				ID:              "antigravity-cli:mid",
				Agent:           "antigravity-cli",
				DisplayName:     "Mid Skeleton",
				ParentSessionID: "antigravity-cli:root",
				StartedAt:       "2026-12-02T00:00:00Z",
			},
			"antigravity-cli:live": {
				ID:          "antigravity-cli:live",
				Agent:       "antigravity-cli",
				DisplayName: "Active Child",
				StartedAt:   "2026-12-03T00:00:00Z",
			},
			"antigravity-cli:dead1": {
				ID:              "antigravity-cli:dead1",
				Agent:           "antigravity-cli",
				DisplayName:     "Dead Branch",
				ParentSessionID: "antigravity-cli:root",
			},
			"antigravity-cli:collapsed-anc": {
				ID:          "antigravity-cli:collapsed-anc",
				Agent:       "antigravity-cli",
				DisplayName: "Collapsed Ancestor",
				StartedAt:   "2026-12-04T00:00:00Z",
			},
			"antigravity-cli:grandchild": {
				ID:          "antigravity-cli:grandchild",
				Agent:       "antigravity-cli",
				DisplayName: "Live Grandchild",
				StartedAt:   "2026-12-05T00:00:00Z",
			},
		},
		continuations: []agentsview.Continuation{
			{SessionID: "antigravity-cli:live", PreviousSessionID: "antigravity-cli:mid"},
			{SessionID: "antigravity-cli:grandchild", PreviousSessionID: "antigravity-cli:collapsed-anc"},
		},
	}

	reg := makeTestAGYRegistry(t, map[int]string{
		101: "live",
		201: "collapsed-anc",
		211: "grandchild",
		301: "", // pending agy session without cid yet
	})

	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$10", Name: "todolist-10", CreatedAt: 1000, CCProject: "todolist"},
			{ID: "$20", Name: "todolist-2", CreatedAt: 1001, CCProject: "todolist"},
			{ID: "$21", Name: "todolist-21", CreatedAt: 1002, CCProject: "todolist"},
			{ID: "$30", Name: "pending-child", CreatedAt: 1003, CCProject: "todolist"},
			{ID: "$40", Name: "orphan-shell", CreatedAt: 1004},
		},
		panes: []tmux.Pane{
			{SessionID: "$10", WindowID: "@1", WindowActive: true, PaneID: "%10", PaneActive: true, Command: "agy", PID: 101},
			{SessionID: "$20", WindowID: "@2", WindowActive: true, PaneID: "%20", PaneActive: true, Command: "agy", PID: 201},
			{SessionID: "$21", WindowID: "@3", WindowActive: true, PaneID: "%21", PaneActive: true, Command: "agy", PID: 211},
			{SessionID: "$30", WindowID: "@4", WindowActive: true, PaneID: "%30", PaneActive: true, Command: "zsh", PID: 301},
			{SessionID: "$40", WindowID: "@5", WindowActive: true, PaneID: "%40", PaneActive: true, Command: "zsh", PID: 401},
		},
	}

	// Hide $20 (which is also an ancestor of live $21!)
	if err := st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$20", TmuxCreatedAt: 1001, TmuxSessionName: "todolist-2"}); err != nil {
		t.Fatal(err)
	}
	// Pending continuation: $30 -> antigravity-cli:mid (0ms tree attachment before cid exists)
	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$30",
		TmuxSessionName:   "pending-child",
		TmuxCreatedAt:     1003,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:mid",
	}); err != nil {
		t.Fatal(err)
	}

	sm := state.NewMachine(st)
	builder := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, sm)
	res, err := builder.Build(ctx, true)
	if err != nil {
		t.Fatalf("Build error = %v", err)
	}

	// Roots should have:
	// 1. antigravity-cli:collapsed-anc (ghost, Collapsed: true) -> antigravity-cli:grandchild (live)
	// 2. orphan-shell (live shell)
	// 3. antigravity-cli:root (ghost) -> antigravity-cli:mid (ghost, NO compression) -> [Active Child (live), pending-child (live, PendingSync=true)]
	if len(res.Tree.Roots) != 3 {
		t.Fatalf("len(Roots) = %d, want 3: %+v", len(res.Tree.Roots), res.Tree.Roots)
	}
	if len(res.Tree.Collapsed) != 1 || res.Tree.Collapsed[0].TmuxSessionID != "$20" {
		t.Fatalf("unexpected Collapsed: %+v", res.Tree.Collapsed)
	}

	var rootNode, collapsedAncNode, orphanNode *TreeNode
	for _, r := range res.Tree.Roots {
		switch r.AVSessionID {
		case "antigravity-cli:root":
			rootNode = r
		case "antigravity-cli:collapsed-anc":
			collapsedAncNode = r
		default:
			if r.TmuxSessionID == "$40" {
				orphanNode = r
			}
		}
	}

	if rootNode == nil || rootNode.Kind != "ghost" {
		t.Fatalf("expected ghost rootNode, got %+v", rootNode)
	}
	// Dead branch must be pruned: rootNode has only 1 child (mid)
	if len(rootNode.Children) != 1 || rootNode.Children[0].AVSessionID != "antigravity-cli:mid" {
		t.Fatalf("expected only mid child under root (dead branch pruned), got %+v", rootNode.Children)
	}
	mid := rootNode.Children[0]
	if mid.Kind != "ghost" || len(mid.Children) != 2 {
		t.Fatalf("expected ghost mid with 2 live children (Active Child + pending-child), got %+v", mid)
	}
	var sawPending bool
	for _, ch := range mid.Children {
		if ch.TmuxSessionID == "$30" {
			sawPending = true
			if !ch.PendingSync || ch.PendingStatus != "pending" {
				t.Errorf("expected PendingSync=true on $30, got %+v", ch)
			}
		}
	}
	if !sawPending {
		t.Errorf("pending continuation child $30 missing under mid")
	}

	if collapsedAncNode == nil || collapsedAncNode.Kind != "ghost" || !collapsedAncNode.Collapsed ||
		len(collapsedAncNode.Children) != 1 || collapsedAncNode.Children[0].TmuxSessionID != "$21" {
		t.Fatalf("collapsed ancestor edge case failed: %+v", collapsedAncNode)
	}

	if orphanNode == nil || orphanNode.AgentType != "shell" {
		t.Fatalf("expected orphan shell root, got %+v", orphanNode)
	}
}

func TestNaturalLessAndDuplicateAVSession(t *testing.T) {
	if !NaturalLess("todolist-2", "todolist-10") {
		t.Errorf("expected todolist-2 < todolist-10")
	}
	if NaturalLess("todolist-10", "todolist-2") {
		t.Errorf("expected todolist-10 > todolist-2")
	}

	ctx := context.Background()
	reg := makeTestAGYRegistry(t, map[int]string{101: "dup", 102: "dup"})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "s1", CreatedAt: 100},
			{ID: "$2", Name: "s2", CreatedAt: 200},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 102},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:dup": {ID: "antigravity-cli:dup", Agent: "antigravity-cli", DisplayName: "Shared"},
		},
	}
	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, nil)
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 2 {
		t.Fatalf("expected both duplicate live sessions preserved, got %d", len(res.Tree.Roots))
	}
	if res.Tree.Roots[0].NodeKey == res.Tree.Roots[1].NodeKey {
		t.Fatalf("duplicate sessions must have distinct node_key values: %+v", res.Tree.Roots)
	}
}

func TestMultiPaneBellAggregationAndAgentPaneSelection(t *testing.T) {
	ctx := context.Background()
	reg := makeTestAGYRegistry(t, map[int]string{
		101: "cid-pane-agent",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$50", Name: "multi-1", CreatedAt: 500},
		},
		panes: []tmux.Pane{
			// Active window/pane running zsh
			{SessionID: "$50", WindowID: "@1", WindowActive: true, WindowBellFlag: false, PaneID: "%1", PaneActive: true, Command: "zsh", PID: 100, CWD: "/tmp"},
			// Background window/pane running agy with bell flag set
			{SessionID: "$50", WindowID: "@2", WindowActive: false, WindowBellFlag: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 101, CWD: "/tmp"},
		},
	}

	b := NewBuilder(tm, nil, nil, reg, &config.ProjectRegistry{}, nil)
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Tree.Roots) != 1 {
		t.Fatalf("expected 1 root, got %d", len(res.Tree.Roots))
	}
	root := res.Tree.Roots[0]
	if root.AgentPaneID != "%2" || root.AgentType != "agy" {
		t.Errorf("expected background agent pane %%2 selected over active shell %%1, got pane=%q type=%q", root.AgentPaneID, root.AgentType)
	}
	if len(res.LiveSessions) != 1 || !res.LiveSessions[0].BellFlag {
		t.Errorf("expected BellFlag=true aggregated across windows, got %+v", res.LiveSessions)
	}
}

func TestCycleInGhostAncestorsSharedByTwoLiveBranches(t *testing.T) {
	ctx := context.Background()
	reg := makeTestAGYRegistry(t, map[int]string{
		101: "l1",
		102: "l2",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "live-1", CreatedAt: 100},
			{ID: "$2", Name: "live-2", CreatedAt: 200},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 102},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:g1": {ID: "antigravity-cli:g1", Agent: "antigravity-cli", DisplayName: "Ghost 1", ParentSessionID: "antigravity-cli:g2", StartedAt: "2026-12-01T00:00:00Z"},
			"antigravity-cli:g2": {ID: "antigravity-cli:g2", Agent: "antigravity-cli", DisplayName: "Ghost 2", ParentSessionID: "antigravity-cli:g1", StartedAt: "2026-12-02T00:00:00Z"},
			"antigravity-cli:l1": {ID: "antigravity-cli:l1", Agent: "antigravity-cli", DisplayName: "Live 1", ParentSessionID: "antigravity-cli:g1"},
			"antigravity-cli:l2": {ID: "antigravity-cli:l2", Agent: "antigravity-cli", DisplayName: "Live 2", ParentSessionID: "antigravity-cli:g2"},
		},
	}

	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, nil)
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	// Pruning invariant: no ghost root may exist without at least one live descendant,
	// and live nodes must retain their reachable skeleton ancestors despite the G1<->G2 cycle.
	var hasLiveDescendant func(n *TreeNode) bool
	hasLiveDescendant = func(n *TreeNode) bool {
		if n.Kind == "live" {
			return true
		}
		for _, ch := range n.Children {
			if hasLiveDescendant(ch) {
				return true
			}
		}
		return false
	}

	for _, r := range res.Tree.Roots {
		if !hasLiveDescendant(r) {
			t.Fatalf("root %s (kind=%s) has no live descendants (violates pruning invariant); roots=%+v", r.NodeKey, r.Kind, res.Tree.Roots)
		}
	}

	// Neither l1 nor l2 should be detached to a top-level root when its parent g1/g2 exists.
	for _, r := range res.Tree.Roots {
		if r.NodeKey == "av:antigravity-cli:l1" || r.NodeKey == "av:antigravity-cli:l2" {
			t.Fatalf("live node %s was detached from its ghost ancestor due to ancestor cycle", r.NodeKey)
		}
	}
}

func TestCollapsedIntermediateAncestorWithPendingContinuation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{
		201: "collapsed-parent",
		211: "active-child",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$20", Name: "collapsed-p", CreatedAt: 1001},
			{ID: "$21", Name: "active-c", CreatedAt: 1002},
		},
		panes: []tmux.Pane{
			{SessionID: "$20", WindowID: "@1", WindowActive: true, PaneID: "%20", PaneActive: true, Command: "agy", PID: 201},
			{SessionID: "$21", WindowID: "@2", WindowActive: true, PaneID: "%21", PaneActive: true, Command: "agy", PID: 211},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:grandparent":      {ID: "antigravity-cli:grandparent", Agent: "antigravity-cli", DisplayName: "Grandparent"},
			"antigravity-cli:collapsed-parent": {ID: "antigravity-cli:collapsed-parent", Agent: "antigravity-cli", DisplayName: "Collapsed Parent"},
			"antigravity-cli:active-child":     {ID: "antigravity-cli:active-child", Agent: "antigravity-cli", DisplayName: "Active Child"},
		},
		continuations: []agentsview.Continuation{
			{SessionID: "antigravity-cli:active-child", PreviousSessionID: "antigravity-cli:collapsed-parent"},
		},
	}

	// Collapse $20, while $20 itself has a pending_continuation to grandparent.
	if err := st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$20", TmuxCreatedAt: 1001, TmuxSessionName: "collapsed-p"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$20",
		TmuxSessionName:   "collapsed-p",
		TmuxCreatedAt:     1001,
		AgentType:         "agy",
		ChildCID:          "collapsed-parent",
		ChildAVSessionID:  "antigravity-cli:collapsed-parent",
		ParentAVSessionID: "antigravity-cli:grandparent",
	}); err != nil {
		t.Fatal(err)
	}

	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatalf("Build error: %v", err)
	}

	if len(res.Tree.Roots) != 1 || res.Tree.Roots[0].AVSessionID != "antigravity-cli:grandparent" {
		t.Fatalf("expected grandparent ghost root preserving full chain above collapsed intermediate ancestor, got %+v", res.Tree.Roots)
	}
	gp := res.Tree.Roots[0]
	if len(gp.Children) != 1 || gp.Children[0].AVSessionID != "antigravity-cli:collapsed-parent" || !gp.Children[0].Collapsed {
		t.Fatalf("expected collapsed-parent ghost under grandparent, got %+v", gp.Children)
	}
}

func TestEmptyAndAllCollapsedTreeJSONRootsNotNull(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Empty tmux
	b := NewBuilder(&mockTmux{}, nil, st, makeTestAGYRegistry(t, nil), &config.ProjectRegistry{}, nil)
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(res.Tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"roots":[]`) {
		t.Fatalf("expected JSON to encode empty roots as [] (not null), got %s", string(raw))
	}

	// All sessions collapsed
	_ = st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$1", TmuxCreatedAt: 100, TmuxSessionName: "s1"})
	b2 := NewBuilder(&mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "s1", CreatedAt: 100}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", Command: "zsh", PID: 100}},
	}, nil, st, makeTestAGYRegistry(t, nil), &config.ProjectRegistry{}, nil)
	res2, err := b2.Build(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := json.Marshal(res2.Tree)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw2), `"roots":[]`) {
		t.Fatalf("expected all-collapsed JSON to encode roots as [] (not null), got %s", string(raw2))
	}
}

func makeTestAGYRegistryWithTitles(t *testing.T, pidCID map[int]string, cidTitle map[string]string) *provider.Registry {
	t.Helper()
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	procRoot := filepath.Join(tmp, "proc")
	if err := os.MkdirAll(filepath.Join(mainDir, "presence"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(mainDir, "annotations"), 0o755); err != nil {
		t.Fatal(err)
	}
	for cid, title := range cidTitle {
		content := fmt.Sprintf("title:%q\n", title)
		if err := os.WriteFile(filepath.Join(mainDir, "annotations", cid+".pbtxt"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for pid, cid := range pidCID {
		pidDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
		_ = os.MkdirAll(filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), 0o755)
		_ = os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755)
		_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("agy\n"), 0o644)
		_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("agy\x00"), 0o644)
		if cid != "" {
			_ = os.Symlink(filepath.Join(mainDir, "presence", cid+".lock"), filepath.Join(pidDir, "fd", "10"))
		}
	}
	agy := provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: filepath.Join(tmp, "profiles"),
		BinDir:      filepath.Join(tmp, "bin"),
		ProcRoot:    procRoot,
	})
	return provider.NewRegistry(agy, provider.NewClaudeProvider(procRoot))
}

func TestLiveTitleResolutionPriority(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistryWithTitles(t,
		map[int]string{
			101: "cid-manual-explicit",
			102: "cid-auto-cli-renamed",
			103: "cid-auto-pbtxt",
			104: "cid-auto-av-display",
			105: "cid-auto-av-firstmsg",
			106: "cid-auto-fallback",
			107: "cid-legacy-auto",
			108: "cid-legacy-manual",
			109: "cid-legacy-numeric",
			110: "cid-legacy-sprint",
			111: "cid-collapsed-manual",
			112: "cid-collapsed-child",
		},
		map[string]string{
			"cid-manual-explicit":  "AGY Title Should Lose To Manual",
			"cid-auto-cli-renamed": "AGY Title Should Lose To CLI Rename",
			"cid-auto-pbtxt":       "AGY Live Title",
			"cid-legacy-auto":      "Legacy Auto Uses AGY Title",
			"cid-legacy-manual":    "AGY Title Should Lose To Legacy Manual",
			"cid-legacy-numeric":   "Numeric Tmux Uses AGY Title",
			"cid-legacy-sprint":    "AGY Title Should Lose To Non-Project Numbered Name",
			"cid-collapsed-manual": "AGY Title Should Lose On Collapsed Manual",
		},
	)

	proj := &config.ProjectRegistry{
		Projects: []config.ProjectInfo{
			{Name: "agentmux", Path: "/work/agentmux", ExpandedPath: "/work/agentmux"},
		},
		ByName: map[string]config.ProjectInfo{
			"agentmux": {Name: "agentmux", Path: "/work/agentmux", ExpandedPath: "/work/agentmux"},
		},
	}

	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:cid-manual-explicit":  {ID: "antigravity-cli:cid-manual-explicit", Agent: "antigravity-cli", DisplayName: "AV Display"},
			"antigravity-cli:cid-auto-pbtxt":       {ID: "antigravity-cli:cid-auto-pbtxt", Agent: "antigravity-cli", DisplayName: "AV Display Lower Than AGY"},
			"antigravity-cli:cid-auto-av-display":  {ID: "antigravity-cli:cid-auto-av-display", Agent: "antigravity-cli", DisplayName: "AV Display Title", FirstMessage: "AV First Msg"},
			"antigravity-cli:cid-auto-av-firstmsg": {ID: "antigravity-cli:cid-auto-av-firstmsg", Agent: "antigravity-cli", FirstMessage: "AV First Message Title"},
			"antigravity-cli:cid-collapsed-manual": {ID: "antigravity-cli:cid-collapsed-manual", Agent: "antigravity-cli", DisplayName: "AV Collapsed Ancestor"},
			"antigravity-cli:cid-collapsed-child":  {ID: "antigravity-cli:cid-collapsed-child", Agent: "antigravity-cli", DisplayName: "Active Child Under Manual Ancestor"},
		},
		continuations: []agentsview.Continuation{
			{SessionID: "antigravity-cli:cid-collapsed-child", PreviousSessionID: "antigravity-cli:cid-collapsed-manual"},
		},
	}

	tm := &mockTmux{
		sessions: []tmux.Session{
			// 1. Explicitly manual name (even matching <project>-<digits>!) -> manual wins
			{ID: "$1", Name: "agentmux-99", CreatedAt: 1001, CCProject: "agentmux", NameOrigin: tmux.ManualNameOrigin("agentmux-99")},
			// 2. Auto-named initially, then renamed via tmux CLI -> manual wins
			{ID: "$2", Name: "cli-renamed", CreatedAt: 1002, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-2")},
			// 3. Auto-named with AGY pbtxt + AV DisplayName -> AGY live title wins
			{ID: "$3", Name: "agentmux-3", CreatedAt: 1003, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-3")},
			// 4. Auto-named without AGY pbtxt, with AV DisplayName -> AV DisplayName wins
			{ID: "$4", Name: "agentmux-4", CreatedAt: 1004, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-4")},
			// 5. Auto-named without AGY pbtxt or AV DisplayName, with AV FirstMessage -> AV FirstMessage wins
			{ID: "$5", Name: "agentmux-5", CreatedAt: 1005, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-5")},
			// 6. Auto-named with neither AGY nor AV title -> falls back to default tmux session name
			{ID: "$6", Name: "agentmux-6", CreatedAt: 1006, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-6")},
			// 7. Legacy (unset NameOrigin) "<project>-<digits>" -> treated as auto -> AGY title wins
			{ID: "$7", Name: "agentmux-7", CreatedAt: 1007, CCProject: "agentmux"},
			// 8. Legacy (unset NameOrigin) custom name -> treated as manual -> tmux name wins
			{ID: "$8", Name: "fix-auth-flow", CreatedAt: 1008, CCProject: "agentmux"},
			// 9. Legacy pure numeric tmux default ("0") -> treated as auto -> AGY title wins
			{ID: "$9", Name: "0", CreatedAt: 1009, CCProject: "agentmux"},
			// 10. Legacy external "sprint-2" in project "agentmux" -> prefix != project -> manual wins
			{ID: "$10", Name: "sprint-2", CreatedAt: 1010, CCProject: "agentmux"},
			// 11 & 12. Collapsed ancestor with manual name -> keeps manual name in Collapsed & Ghost skeleton
			{ID: "$11", Name: "epic-root", CreatedAt: 1011, CCProject: "agentmux", NameOrigin: tmux.ManualNameOrigin("epic-root")},
			{ID: "$12", Name: "agentmux-12", CreatedAt: 1012, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-12")},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101, CWD: "/work/agentmux"},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 102, CWD: "/work/agentmux"},
			{SessionID: "$3", WindowID: "@3", WindowActive: true, PaneID: "%3", PaneActive: true, Command: "agy", PID: 103, CWD: "/work/agentmux"},
			{SessionID: "$4", WindowID: "@4", WindowActive: true, PaneID: "%4", PaneActive: true, Command: "agy", PID: 104, CWD: "/work/agentmux"},
			{SessionID: "$5", WindowID: "@5", WindowActive: true, PaneID: "%5", PaneActive: true, Command: "agy", PID: 105, CWD: "/work/agentmux"},
			{SessionID: "$6", WindowID: "@6", WindowActive: true, PaneID: "%6", PaneActive: true, Command: "agy", PID: 106, CWD: "/work/agentmux"},
			{SessionID: "$7", WindowID: "@7", WindowActive: true, PaneID: "%7", PaneActive: true, Command: "agy", PID: 107, CWD: "/work/agentmux"},
			{SessionID: "$8", WindowID: "@8", WindowActive: true, PaneID: "%8", PaneActive: true, Command: "agy", PID: 108, CWD: "/work/agentmux"},
			{SessionID: "$9", WindowID: "@9", WindowActive: true, PaneID: "%9", PaneActive: true, Command: "agy", PID: 109, CWD: "/work/agentmux"},
			{SessionID: "$10", WindowID: "@10", WindowActive: true, PaneID: "%10", PaneActive: true, Command: "agy", PID: 110, CWD: "/work/agentmux"},
			{SessionID: "$11", WindowID: "@11", WindowActive: true, PaneID: "%11", PaneActive: true, Command: "agy", PID: 111, CWD: "/work/agentmux"},
			{SessionID: "$12", WindowID: "@12", WindowActive: true, PaneID: "%12", PaneActive: true, Command: "agy", PID: 112, CWD: "/work/agentmux"},
		},
	}

	if err := st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$11", TmuxCreatedAt: 1011, TmuxSessionName: "epic-root"}); err != nil {
		t.Fatal(err)
	}

	b := NewBuilder(tm, av, st, reg, proj, state.NewMachine(st))
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatalf("Build error: %v", err)
	}

	nodesByTmux := make(map[string]*TreeNode)
	nodesByAV := make(map[string]*TreeNode)
	var walk func([]*TreeNode)
	walk = func(list []*TreeNode) {
		for _, n := range list {
			if n.TmuxSessionID != "" {
				nodesByTmux[n.TmuxSessionID] = n
			}
			if n.AVSessionID != "" {
				nodesByAV[n.AVSessionID] = n
			}
			walk(n.Children)
		}
	}
	walk(res.Tree.Roots)

	wantByTmux := map[string]string{
		"$1":  "agentmux-99",
		"$2":  "cli-renamed",
		"$3":  "AGY Live Title",
		"$4":  "AV Display Title",
		"$5":  "AV First Message Title",
		"$6":  "agentmux-6",
		"$7":  "Legacy Auto Uses AGY Title",
		"$8":  "fix-auth-flow",
		"$9":  "Numeric Tmux Uses AGY Title",
		"$10": "sprint-2",
		"$12": "Active Child Under Manual Ancestor",
	}
	for sid, want := range wantByTmux {
		n, ok := nodesByTmux[sid]
		if !ok {
			t.Fatalf("missing node for tmux %s", sid)
		}
		if n.Title != want {
			t.Errorf("tmux %s Title = %q, want %q", sid, n.Title, want)
		}
	}

	// Collapsed manual ancestor keeps manual title in both Collapsed and Ghost root.
	if len(res.Tree.Collapsed) != 1 || res.Tree.Collapsed[0].Title != "epic-root" {
		t.Fatalf("collapsed manual node = %+v, want Title=epic-root", res.Tree.Collapsed)
	}
	if ghostAnc := nodesByAV["antigravity-cli:cid-collapsed-manual"]; ghostAnc == nil || ghostAnc.Title != "epic-root" {
		t.Fatalf("collapsed ghost ancestor = %+v, want Title=epic-root", ghostAnc)
	}

	// Verify LiveSessions (used by state machine & notifications) also respect manual title priority.
	liveByTmux := make(map[string]state.LiveSessionInfo, len(res.LiveSessions))
	for _, ls := range res.LiveSessions {
		liveByTmux[ls.TmuxSessionID] = ls
	}
	if got := liveByTmux["$1"].Title; got != "agentmux-99" {
		t.Errorf("LiveSession $1 Title = %q, want agentmux-99", got)
	}
	if got := liveByTmux["$3"].Title; got != "AGY Live Title" {
		t.Errorf("LiveSession $3 Title = %q, want AGY Live Title", got)
	}
	if got := liveByTmux["$8"].Title; got != "fix-auth-flow" {
		t.Errorf("LiveSession $8 Title = %q, want fix-auth-flow", got)
	}
}

func TestBuildUpdatesPendingCIDOnSwitchButLeavesFailedUntouched(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{
		101: "cid-new",
		102: "cid-after-fail",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "pending-switch", CreatedAt: 1000},
			{ID: "$2", Name: "failed-row", CreatedAt: 1001},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 102},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:parent": {ID: "antigravity-cli:parent", Agent: "antigravity-cli", DisplayName: "Parent"},
		},
	}

	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$1",
		TmuxSessionName:   "pending-switch",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ChildCID:          "cid-old",
		ChildAVSessionID:  "antigravity-cli:cid-old",
		ParentAVSessionID: "antigravity-cli:parent",
		Status:            "pending",
	}); err != nil {
		t.Fatal(err)
	}
	failedID, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$2",
		TmuxSessionName:   "failed-row",
		TmuxCreatedAt:     1001,
		AgentType:         "agy",
		ChildCID:          "cid-failed",
		ChildAVSessionID:  "antigravity-cli:cid-failed",
		ParentAVSessionID: "antigravity-cli:parent",
		Status:            "pending",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, failedID, "400 bad request"); err != nil {
		t.Fatal(err)
	}

	var triggered int
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
	b.SetOnPendingCIDCallback(func() { triggered++ })

	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatalf("Build error = %v", err)
	}
	if triggered != 1 {
		t.Fatalf("expected onPendingCID triggered once for switched pending row, got %d", triggered)
	}

	pendingRows, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pendingRows) != 1 || pendingRows[0].ChildAVSessionID != "antigravity-cli:cid-new" {
		t.Fatalf("expected pending row updated to cid-new, got %+v", pendingRows)
	}
	failedRows, _ := st.ListPendingContinuations(ctx, "failed")
	if len(failedRows) != 1 || failedRows[0].ChildAVSessionID != "antigravity-cli:cid-failed" {
		t.Fatalf("expected failed row untouched, got %+v", failedRows)
	}

	// Verify $1 (cid-new) is attached under Parent in the projected tree.
	if len(res.Tree.Roots) != 1 || res.Tree.Roots[0].AVSessionID != "antigravity-cli:parent" {
		t.Fatalf("expected Parent root with switched child attached, got %+v", res.Tree.Roots)
	}
	foundNewChild := false
	for _, ch := range res.Tree.Roots[0].Children {
		if ch.AVSessionID == "antigravity-cli:cid-new" && ch.PendingSync {
			foundNewChild = true
		}
	}
	if !foundNewChild {
		t.Fatalf("expected cid-new attached as pending child under parent, children = %+v", res.Tree.Roots[0].Children)
	}
}
