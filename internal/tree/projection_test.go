package tree

import (
	"context"
	"encoding/json"
	"errors"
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
	getByIDsErr   error
	getByIDsCalls int
	getContsErr   error
	getContsCalls int
}

func (m *mockAV) GetSessionsByIDs(_ context.Context, ids []string) ([]agentsview.Session, error) {
	m.getByIDsCalls++
	if m.getByIDsErr != nil {
		return nil, m.getByIDsErr
	}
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
	m.getContsCalls++
	if m.getContsErr != nil {
		return nil, m.getContsErr
	}
	return m.continuations, nil
}
func (m *mockAV) PutContinuation(_ context.Context, sid, prev string) error {
	if m.putFn != nil {
		return m.putFn(sid, prev)
	}
	return nil
}
func (m *mockAV) DeleteContinuation(context.Context, string) error { return nil }
func (m *mockAV) RenameSession(_ context.Context, id, name string) (*agentsview.Session, error) {
	s, ok := m.sessions[id]
	if !ok {
		return nil, &agentsview.APIError{StatusCode: 404, Message: "not found"}
	}
	s.DisplayName = name
	m.sessions[id] = s
	return &s, nil
}
func (m *mockAV) GetMessages(context.Context, string, agentsview.MessageQuery) ([]agentsview.Message, error) {
	return []agentsview.Message{}, nil
}
func (m *mockAV) InvalidateCache() {}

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
			113: "cid-auto-pbtxt-vs-firstmsg",
		},
		map[string]string{
			"cid-manual-explicit":        "AGY Title Should Lose To Manual",
			"cid-auto-cli-renamed":       "AGY Title Should Lose To CLI Rename",
			"cid-auto-pbtxt":             "AGY Live Title",
			"cid-legacy-auto":            "Legacy Auto Uses AGY Title",
			"cid-legacy-manual":          "AGY Title Should Lose To Legacy Manual",
			"cid-legacy-numeric":         "Numeric Tmux Uses AGY Title",
			"cid-legacy-sprint":          "AGY Title Should Lose To Non-Project Numbered Name",
			"cid-collapsed-manual":       "AGY Title Should Lose On Collapsed Manual",
			"cid-auto-pbtxt-vs-firstmsg": "AGY Title Beats AV FirstMessage",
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
			"antigravity-cli:cid-manual-explicit":        {ID: "antigravity-cli:cid-manual-explicit", Agent: "antigravity-cli", DisplayName: "AV Display"},
			"antigravity-cli:cid-auto-pbtxt":             {ID: "antigravity-cli:cid-auto-pbtxt", Agent: "antigravity-cli", DisplayName: "AV Display Wins Over AGY"},
			"antigravity-cli:cid-auto-av-display":        {ID: "antigravity-cli:cid-auto-av-display", Agent: "antigravity-cli", DisplayName: "AV Display Title", FirstMessage: "AV First Msg"},
			"antigravity-cli:cid-auto-av-firstmsg":       {ID: "antigravity-cli:cid-auto-av-firstmsg", Agent: "antigravity-cli", FirstMessage: "AV First Message Title"},
			"antigravity-cli:cid-collapsed-manual":       {ID: "antigravity-cli:cid-collapsed-manual", Agent: "antigravity-cli", DisplayName: "AV Collapsed Ancestor"},
			"antigravity-cli:cid-collapsed-child":        {ID: "antigravity-cli:cid-collapsed-child", Agent: "antigravity-cli", DisplayName: "Active Child Under Manual Ancestor"},
			"antigravity-cli:cid-auto-pbtxt-vs-firstmsg": {ID: "antigravity-cli:cid-auto-pbtxt-vs-firstmsg", Agent: "antigravity-cli", FirstMessage: "AV FirstMsg Should Lose To AGY"},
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
			// 3. Auto-named with AGY pbtxt + AV DisplayName -> AV DisplayName wins over AGY live title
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
			// 13. Auto-named with AGY pbtxt + AV FirstMessage (no DisplayName) -> AGY live title beats AV FirstMessage
			{ID: "$13", Name: "agentmux-13", CreatedAt: 1013, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-13")},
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
			{SessionID: "$13", WindowID: "@13", WindowActive: true, PaneID: "%13", PaneActive: true, Command: "agy", PID: 113, CWD: "/work/agentmux"},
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
		"$3":  "AV Display Wins Over AGY",
		"$4":  "AV Display Title",
		"$5":  "AV First Message Title",
		"$6":  "agentmux-6",
		"$7":  "Legacy Auto Uses AGY Title",
		"$8":  "fix-auth-flow",
		"$9":  "Numeric Tmux Uses AGY Title",
		"$10": "sprint-2",
		"$12": "Active Child Under Manual Ancestor",
		"$13": "AGY Title Beats AV FirstMessage",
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

	// Verify LiveSessions (used by state machine & notifications) match manual > AV DisplayName > AGY priority.
	liveByTmux := make(map[string]state.LiveSessionInfo, len(res.LiveSessions))
	for _, ls := range res.LiveSessions {
		liveByTmux[ls.TmuxSessionID] = ls
	}
	if got := liveByTmux["$1"].Title; got != "agentmux-99" {
		t.Errorf("LiveSession $1 Title = %q, want agentmux-99", got)
	}
	if got := liveByTmux["$1"].AVDisplayName; got != "" {
		t.Errorf("LiveSession $1 AVDisplayName = %q, want empty for manual tmux name", got)
	}
	if got := liveByTmux["$3"].Title; got != "AV Display Wins Over AGY" {
		t.Errorf("LiveSession $3 Title = %q, want AV Display Wins Over AGY", got)
	}
	if got := liveByTmux["$3"].AVDisplayName; got != "AV Display Wins Over AGY" {
		t.Errorf("LiveSession $3 AVDisplayName = %q, want AV Display Wins Over AGY", got)
	}
	if got := liveByTmux["$8"].Title; got != "fix-auth-flow" {
		t.Errorf("LiveSession $8 Title = %q, want fix-auth-flow", got)
	}
	if got := liveByTmux["$13"].Title; got != "AGY Title Beats AV FirstMessage" {
		t.Errorf("LiveSession $13 Title = %q, want AGY Title Beats AV FirstMessage", got)
	}
}

func TestPollLiveSessionsRefreshesAVDisplayNameAndBroadcastsTreeUpdated(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const cid = "cid-poll-av-rename"
	const avID = "antigravity-cli:" + cid
	reg := makeTestAGYRegistryWithTitles(t,
		map[int]string{101: cid},
		map[string]string{cid: "AGY Local Auto Title"},
	)
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "agentmux-1", CreatedAt: 1001, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-1")},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101, CWD: "/work/agentmux"},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			avID: {ID: avID, Agent: "antigravity-cli", DisplayName: ""},
		},
	}
	sm := state.NewMachine(st)
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, sm)

	_, subCh, cancel := sm.Subscribe()
	defer cancel()
	drainTreeUpdated := func() []state.TreeUpdatedPayload {
		var out []state.TreeUpdatedPayload
		for {
			select {
			case evt := <-subCh:
				if evt.Event == "tree_updated" {
					if p, ok := evt.Data.(state.TreeUpdatedPayload); ok {
						out = append(out, p)
					}
				}
			default:
				return out
			}
		}
	}

	// 1. Initial poll: AV DisplayName empty -> falls back to AGY local title; establishes baseline without tree_updated.
	live, err := b.PollLiveSessions(ctx)
	if err != nil || len(live) != 1 {
		t.Fatalf("PollLiveSessions(1) = %+v, %v", live, err)
	}
	if live[0].Title != "AGY Local Auto Title" || live[0].AVDisplayName != "" {
		t.Fatalf("initial live = %+v, want Title='AGY Local Auto Title' AVDisplayName=''", live[0])
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("initial PollTick emitted unexpected tree_updated: %+v", evts)
	}

	// 2. Rename in AgentsView -> PollLiveSessions picks up DisplayName and PollTick emits tree_updated.
	av.sessions[avID] = agentsview.Session{ID: avID, Agent: "antigravity-cli", DisplayName: "执行审阅文档建议"}
	live, err = b.PollLiveSessions(ctx)
	if err != nil || len(live) != 1 {
		t.Fatalf("PollLiveSessions(2) = %+v, %v", live, err)
	}
	if live[0].Title != "执行审阅文档建议" || live[0].AVDisplayName != "执行审阅文档建议" {
		t.Fatalf("renamed live = %+v, want Title & AVDisplayName='执行审阅文档建议'", live[0])
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdated(); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected 1 sessions_changed after AV rename, got %+v", evts)
	}

	// 3. ScanLiveSessions must NOT hit AgentsView over network, yet keeps cached AV DisplayName.
	callsBeforeScan := av.getByIDsCalls
	scanned, err := b.ScanLiveSessions(ctx)
	if err != nil || len(scanned) != 1 {
		t.Fatalf("ScanLiveSessions = %+v, %v", scanned, err)
	}
	if av.getByIDsCalls != callsBeforeScan {
		t.Fatalf("ScanLiveSessions unexpectedly called GetSessionsByIDs (%d -> %d)", callsBeforeScan, av.getByIDsCalls)
	}
	if scanned[0].Title != "执行审阅文档建议" || scanned[0].AVDisplayName != "执行审阅文档建议" {
		t.Fatalf("ScanLiveSessions did not reuse cached AV DisplayName: %+v", scanned[0])
	}

	// 4. Transient AgentsView outage -> falls back to cached AV DisplayName without flapping tree_updated.
	av.getByIDsErr = errors.New("agentsview unavailable")
	live, err = b.PollLiveSessions(ctx)
	if err != nil || len(live) != 1 {
		t.Fatalf("PollLiveSessions(4) = %+v, %v", live, err)
	}
	if live[0].Title != "执行审阅文档建议" || live[0].AVDisplayName != "执行审阅文档建议" {
		t.Fatalf("transient AV failure flapped title: %+v", live[0])
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("transient AV outage unexpectedly emitted tree_updated: %+v", evts)
	}

	// 5. AgentsView recovers and clears DisplayName -> reverts to AGY local title and emits tree_updated.
	av.getByIDsErr = nil
	av.sessions[avID] = agentsview.Session{ID: avID, Agent: "antigravity-cli", DisplayName: ""}
	live, err = b.PollLiveSessions(ctx)
	if err != nil || len(live) != 1 {
		t.Fatalf("PollLiveSessions(5) = %+v, %v", live, err)
	}
	if live[0].Title != "AGY Local Auto Title" || live[0].AVDisplayName != "" {
		t.Fatalf("cleared AV DisplayName did not revert to AGY title: %+v", live[0])
	}
	sm.PollTick(ctx, tm, live)
	if evts := drainTreeUpdated(); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected 1 sessions_changed after clearing AV DisplayName, got %+v", evts)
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

	// Verify $1 (cid-new) is attached under Parent in the projected tree. $2 has left the
	// child its relation failed for, so cid-after-fail is a root of its own (R4-tree-05).
	if len(res.Tree.Roots) != 2 {
		t.Fatalf("expected Parent and cid-after-fail as roots, got %+v", res.Tree.Roots)
	}
	parent, other := res.Tree.Roots[0], res.Tree.Roots[1]
	if parent.AVSessionID != "antigravity-cli:parent" {
		parent, other = other, parent
	}
	if parent.AVSessionID != "antigravity-cli:parent" || other.AVSessionID != "antigravity-cli:cid-after-fail" || other.PendingSync {
		t.Fatalf("expected Parent and an unmarked cid-after-fail as roots, got %+v and %+v", parent, other)
	}
	foundNewChild := false
	for _, ch := range parent.Children {
		if ch.AVSessionID == "antigravity-cli:cid-new" && ch.PendingSync {
			foundNewChild = true
		}
	}
	if !foundNewChild {
		t.Fatalf("expected cid-new attached as pending child under parent, children = %+v", parent.Children)
	}
}

func TestAssignLiveNodeKeysConsistencyBetweenBuildAndScan(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Intentionally list collapsed $1 BEFORE active $2 sharing the same AV session,
	// plus duplicate active $3 sharing that AV session, and two collapsed sessions ($4, $5)
	// sharing another AV session with no active owner.
	reg := makeTestAGYRegistry(t, map[int]string{
		101: "shared",
		102: "shared",
		103: "shared",
		104: "collapsed-dup",
		105: "collapsed-dup",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "collapsed-earlier", CreatedAt: 100},
			{ID: "$3", Name: "active-later", CreatedAt: 300},
			{ID: "$2", Name: "active-earlier", CreatedAt: 200},
			{ID: "$5", Name: "collapsed-dup-later", CreatedAt: 150},
			{ID: "$4", Name: "collapsed-dup-earlier", CreatedAt: 50},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101},
			{SessionID: "$2", WindowID: "@2", WindowActive: true, PaneID: "%2", PaneActive: true, Command: "agy", PID: 102},
			{SessionID: "$3", WindowID: "@3", WindowActive: true, PaneID: "%3", PaneActive: true, Command: "agy", PID: 103},
			{SessionID: "$4", WindowID: "@4", WindowActive: true, PaneID: "%4", PaneActive: true, Command: "agy", PID: 104},
			{SessionID: "$5", WindowID: "@5", WindowActive: true, PaneID: "%5", PaneActive: true, Command: "agy", PID: 105},
		},
	}

	for _, h := range []store.HiddenSession{
		{TmuxSessionID: "$1", TmuxCreatedAt: 100, TmuxSessionName: "collapsed-earlier"},
		{TmuxSessionID: "$4", TmuxCreatedAt: 50, TmuxSessionName: "collapsed-dup-earlier"},
		{TmuxSessionID: "$5", TmuxCreatedAt: 150, TmuxSessionName: "collapsed-dup-later"},
	} {
		if err := st.HideSession(ctx, h); err != nil {
			t.Fatal(err)
		}
	}

	b := NewBuilder(tm, &mockAV{}, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
	buildRes, err := b.Build(ctx, true)
	if err != nil {
		t.Fatalf("Build error = %v", err)
	}
	scanned, err := b.ScanLiveSessions(ctx)
	if err != nil {
		t.Fatalf("ScanLiveSessions error = %v", err)
	}

	wantKeys := map[string]string{
		"$2": "av:antigravity-cli:shared",        // earliest active wins av:
		"$3": "tmux:$3:300",                      // duplicate active gets unique tmux key
		"$1": "tmux:$1:100",                      // collapsed sharing active AV gets unique tmux key
		"$4": "av:antigravity-cli:collapsed-dup", // earliest collapsed wins unclaimed av:
		"$5": "tmux:$5:150",                      // second collapsed sharing same AV gets unique tmux key
	}

	buildKeys := make(map[string]string, len(buildRes.LiveSessions))
	for _, ls := range buildRes.LiveSessions {
		buildKeys[ls.TmuxSessionID] = ls.NodeKey
	}
	scanKeys := make(map[string]string, len(scanned))
	for _, ls := range scanned {
		scanKeys[ls.TmuxSessionID] = ls.NodeKey
	}

	for sid, want := range wantKeys {
		if got := buildKeys[sid]; got != want {
			t.Errorf("Build LiveSessions[%s].NodeKey = %q, want %q", sid, got, want)
		}
		if got := scanKeys[sid]; got != want {
			t.Errorf("ScanLiveSessions[%s].NodeKey = %q, want %q", sid, got, want)
		}
	}

	// Verify TreeResponse.Collapsed has strictly unique node_key values and none collide with active roots.
	seenCollapsed := make(map[string]string, len(buildRes.Tree.Collapsed))
	for _, c := range buildRes.Tree.Collapsed {
		if prev, dup := seenCollapsed[c.NodeKey]; dup {
			t.Fatalf("duplicate node_key %q in TreeResponse.Collapsed (sessions %s and %s)", c.NodeKey, prev, c.TmuxSessionID)
		}
		seenCollapsed[c.NodeKey] = c.TmuxSessionID
		if want := wantKeys[c.TmuxSessionID]; c.NodeKey != want {
			t.Errorf("Collapsed[%s].NodeKey = %q, want %q", c.TmuxSessionID, c.NodeKey, want)
		}
	}
	if len(buildRes.Tree.Collapsed) != 3 {
		t.Fatalf("len(Collapsed) = %d, want 3", len(buildRes.Tree.Collapsed))
	}
	for _, r := range buildRes.Tree.Roots {
		if _, collision := seenCollapsed[r.NodeKey]; collision {
			t.Fatalf("active root %q collides with Collapsed node_key", r.NodeKey)
		}
	}
}

type recordingMockAV struct {
	mockAV
	requestedIDs []string
}

func (m *recordingMockAV) GetSessionsByIDs(ctx context.Context, ids []string) ([]agentsview.Session, error) {
	m.requestedIDs = append(m.requestedIDs, ids...)
	return m.mockAV.GetSessionsByIDs(ctx, ids)
}

func TestBFSCollapsedPendingAncestorMultiHopAndReparentPriority(t *testing.T) {
	t.Run("multi_hop_uningested_collapsed_pending_chain", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		// Chain:
		//   ggp (in AV) <- gp (in AV) <- c2 (collapsed, NOT in AV, pending -> gp)
		//     <- c1 (collapsed, NOT in AV, pending -> c2) <- activeChild (live, pending -> c1)
		reg := makeTestAGYRegistry(t, map[int]string{
			101: "active-child",
			102: "c1",
			103: "c2",
		})
		tm := &mockTmux{
			sessions: []tmux.Session{
				{ID: "$10", Name: "child", CreatedAt: 1000},
				{ID: "$11", Name: "collapsed-1", CreatedAt: 1001},
				{ID: "$12", Name: "collapsed-2", CreatedAt: 1002},
			},
			panes: []tmux.Pane{
				{SessionID: "$10", WindowID: "@1", WindowActive: true, PaneID: "%10", PaneActive: true, Command: "agy", PID: 101},
				{SessionID: "$11", WindowID: "@2", WindowActive: true, PaneID: "%11", PaneActive: true, Command: "agy", PID: 102},
				{SessionID: "$12", WindowID: "@3", WindowActive: true, PaneID: "%12", PaneActive: true, Command: "agy", PID: 103},
			},
		}
		av := &recordingMockAV{
			mockAV: mockAV{
				sessions: map[string]agentsview.Session{
					"antigravity-cli:ggp": {
						ID:          "antigravity-cli:ggp",
						Agent:       "antigravity-cli",
						DisplayName: "Great Grandparent",
						StartedAt:   "2026-12-01T00:00:00Z",
					},
					"antigravity-cli:gp": {
						ID:              "antigravity-cli:gp",
						Agent:           "antigravity-cli",
						DisplayName:     "Grandparent",
						ParentSessionID: "antigravity-cli:ggp",
						StartedAt:       "2026-12-02T00:00:00Z",
					},
				},
			},
		}

		for _, h := range []store.HiddenSession{
			{TmuxSessionID: "$11", TmuxCreatedAt: 1001, TmuxSessionName: "collapsed-1"},
			{TmuxSessionID: "$12", TmuxCreatedAt: 1002, TmuxSessionName: "collapsed-2"},
		} {
			if err := st.HideSession(ctx, h); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range []store.PendingContinuation{
			{TmuxSessionID: "$10", TmuxSessionName: "child", TmuxCreatedAt: 1000, AgentType: "agy", ChildCID: "active-child", ChildAVSessionID: "antigravity-cli:active-child", ParentAVSessionID: "antigravity-cli:c1"},
			{TmuxSessionID: "$11", TmuxSessionName: "collapsed-1", TmuxCreatedAt: 1001, AgentType: "agy", ChildCID: "c1", ChildAVSessionID: "antigravity-cli:c1", ParentAVSessionID: "antigravity-cli:c2"},
			{TmuxSessionID: "$12", TmuxSessionName: "collapsed-2", TmuxCreatedAt: 1002, AgentType: "agy", ChildCID: "c2", ChildAVSessionID: "antigravity-cli:c2", ParentAVSessionID: "antigravity-cli:gp"},
		} {
			if _, err := st.UpsertPendingContinuation(ctx, p); err != nil {
				t.Fatal(err)
			}
		}

		b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
		res, err := b.Build(ctx, true)
		if err != nil {
			t.Fatalf("Build error = %v", err)
		}

		if len(res.Tree.Roots) != 1 || res.Tree.Roots[0].AVSessionID != "antigravity-cli:ggp" {
			t.Fatalf("expected root ggp, got %+v", res.Tree.Roots)
		}
		ggp := res.Tree.Roots[0]
		if len(ggp.Children) != 1 || ggp.Children[0].AVSessionID != "antigravity-cli:gp" {
			t.Fatalf("expected gp under ggp, got %+v", ggp.Children)
		}
		gp := ggp.Children[0]
		if len(gp.Children) != 1 || gp.Children[0].AVSessionID != "antigravity-cli:c2" || !gp.Children[0].Collapsed {
			t.Fatalf("expected collapsed c2 under gp, got %+v", gp.Children)
		}
		c2 := gp.Children[0]
		if len(c2.Children) != 1 || c2.Children[0].AVSessionID != "antigravity-cli:c1" || !c2.Children[0].Collapsed {
			t.Fatalf("expected collapsed c1 under c2, got %+v", c2.Children)
		}
		c1 := c2.Children[0]
		if len(c1.Children) != 1 || c1.Children[0].AVSessionID != "antigravity-cli:active-child" || c1.Children[0].Kind != "live" {
			t.Fatalf("expected live active-child under c1, got %+v", c1.Children)
		}
	})

	t.Run("collapsed_reparent_overrides_av_parent_in_bfs_and_tree", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		// Collapsed c1 already exists in AV with ParentSessionID = old-gp,
		// AND locally has a pending reparent to new-gp (whose parent is new-ggp).
		// Both BFS and ensureAncestorChain must prefer new-gp over old-gp.
		reg := makeTestAGYRegistry(t, map[int]string{
			201: "active-child",
			202: "c1",
		})
		tm := &mockTmux{
			sessions: []tmux.Session{
				{ID: "$20", Name: "child", CreatedAt: 2000},
				{ID: "$21", Name: "collapsed-reparented", CreatedAt: 2001},
			},
			panes: []tmux.Pane{
				{SessionID: "$20", WindowID: "@1", WindowActive: true, PaneID: "%20", PaneActive: true, Command: "agy", PID: 201},
				{SessionID: "$21", WindowID: "@2", WindowActive: true, PaneID: "%21", PaneActive: true, Command: "agy", PID: 202},
			},
		}
		av := &recordingMockAV{
			mockAV: mockAV{
				sessions: map[string]agentsview.Session{
					"antigravity-cli:old-gp": {
						ID:          "antigravity-cli:old-gp",
						Agent:       "antigravity-cli",
						DisplayName: "Old Grandparent",
					},
					"antigravity-cli:new-ggp": {
						ID:          "antigravity-cli:new-ggp",
						Agent:       "antigravity-cli",
						DisplayName: "New Great Grandparent",
					},
					"antigravity-cli:new-gp": {
						ID:              "antigravity-cli:new-gp",
						Agent:           "antigravity-cli",
						DisplayName:     "New Grandparent",
						ParentSessionID: "antigravity-cli:new-ggp",
					},
					"antigravity-cli:c1": {
						ID:              "antigravity-cli:c1",
						Agent:           "antigravity-cli",
						DisplayName:     "Collapsed C1",
						ParentSessionID: "antigravity-cli:old-gp",
					},
					"antigravity-cli:active-child": {
						ID:              "antigravity-cli:active-child",
						Agent:           "antigravity-cli",
						DisplayName:     "Active Child",
						ParentSessionID: "antigravity-cli:c1",
					},
				},
				continuations: []agentsview.Continuation{
					{SessionID: "antigravity-cli:c1", PreviousSessionID: "antigravity-cli:old-gp"},
				},
			},
		}

		if err := st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$21", TmuxCreatedAt: 2001, TmuxSessionName: "collapsed-reparented"}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$21",
			TmuxSessionName:   "collapsed-reparented",
			TmuxCreatedAt:     2001,
			AgentType:         "agy",
			ChildCID:          "c1",
			ChildAVSessionID:  "antigravity-cli:c1",
			ParentAVSessionID: "antigravity-cli:new-gp",
		}); err != nil {
			t.Fatal(err)
		}

		b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
		res, err := b.Build(ctx, true)
		if err != nil {
			t.Fatalf("Build error = %v", err)
		}

		if len(res.Tree.Roots) != 1 || res.Tree.Roots[0].AVSessionID != "antigravity-cli:new-ggp" {
			t.Fatalf("expected root new-ggp (following local reparent priority), got %+v", res.Tree.Roots)
		}
		newGGP := res.Tree.Roots[0]
		if len(newGGP.Children) != 1 || newGGP.Children[0].AVSessionID != "antigravity-cli:new-gp" {
			t.Fatalf("expected new-gp under new-ggp, got %+v", newGGP.Children)
		}
		newGP := newGGP.Children[0]
		if len(newGP.Children) != 1 || newGP.Children[0].AVSessionID != "antigravity-cli:c1" {
			t.Fatalf("expected c1 under new-gp, got %+v", newGP.Children)
		}
		c1 := newGP.Children[0]
		if len(c1.Children) != 1 || c1.Children[0].AVSessionID != "antigravity-cli:active-child" {
			t.Fatalf("expected active-child under c1, got %+v", c1.Children)
		}

		for _, reqID := range av.requestedIDs {
			if reqID == "antigravity-cli:old-gp" {
				t.Errorf("BFS should not have fetched superseded AV parent old-gp; requested=%v", av.requestedIDs)
			}
		}
	})
}

func TestSortTreeRecursiveStrictWeakOrdering(t *testing.T) {
	// Include nodes that previously formed the cycle G1 < G2 < L1 < G1:
	//   G1: ghost, Title="Zebra", StartedAt="2026-01-01"
	//   G2: ghost, Title="Alpha", StartedAt="2026-01-02"
	//   L1: live,  Title="Middle"
	nodes := []*TreeNode{
		{NodeKey: "av:g1", Kind: "ghost", Title: "Zebra", StartedAt: "2026-01-01T00:00:00Z"},
		{NodeKey: "av:g2", Kind: "ghost", Title: "Alpha", StartedAt: "2026-01-02T00:00:00Z"},
		{NodeKey: "av:g3", Kind: "ghost", Title: "Beta", StartedAt: ""},
		{NodeKey: "av:g4", Kind: "ghost", Title: "Gamma", StartedAt: ""},
		{NodeKey: "av:g5", Kind: "ghost", Title: "SameTime-2", StartedAt: "2026-01-02T00:00:00Z"},
		{NodeKey: "av:l1", Kind: "live", Title: "Middle"},
		{NodeKey: "av:l2", Kind: "live", Title: "Alpha"},
		{NodeKey: "av:l3", Kind: "live", Title: "alpha"},
		{NodeKey: "av:l4", Kind: "live", Title: "proj-10"},
		{NodeKey: "av:l5", Kind: "live", Title: "proj-2"},
		{NodeKey: "tmux:$1:1", Kind: "live", Title: "", TmuxSessionName: "fallback-2"},
		{NodeKey: "tmux:$2:2", Kind: "live", Title: "", TmuxSessionName: "fallback-10"},
		{NodeKey: "av:l6", Kind: "live", Title: "任务-2"},
		{NodeKey: "av:l7", Kind: "live", Title: "任务-10"},
		{NodeKey: "av:l8", Kind: "live", Title: "Éclair"},
		{NodeKey: "av:m2", Kind: "live", Title: "Aardvark", manualPos: 2},
		{NodeKey: "av:m1", Kind: "ghost", Title: "Zulu", manualPos: 1},
	}

	// Exhaustively check strict weak ordering axioms over all triples.
	equiv := func(a, b *TreeNode) bool {
		return !compareTreeNodes(a, b) && !compareTreeNodes(b, a)
	}
	for i, a := range nodes {
		if compareTreeNodes(a, a) {
			t.Fatalf("irreflexivity violated for node[%d]=%s", i, a.NodeKey)
		}
		for j, b := range nodes {
			ab := compareTreeNodes(a, b)
			ba := compareTreeNodes(b, a)
			if ab && ba {
				t.Fatalf("asymmetry violated for (%s, %s)", a.NodeKey, b.NodeKey)
			}
			for k, c := range nodes {
				bc := compareTreeNodes(b, c)
				ac := compareTreeNodes(a, c)
				if ab && bc && !ac {
					t.Fatalf("transitivity violated: %s < %s < %s but !(%s < %s)",
						a.NodeKey, b.NodeKey, c.NodeKey, a.NodeKey, c.NodeKey)
				}
				if equiv(a, b) && equiv(b, c) && !equiv(a, c) {
					t.Fatalf("equivalence transitivity violated for (%d,%d,%d)", i, j, k)
				}
			}
		}
	}

	// Verify sortTreeRecursive produces identical output across different input orderings:
	// arranged nodes first, then the others by title whether they are live or not.
	orderFrom := func(in []*TreeNode) []string {
		cp := make([]*TreeNode, len(in))
		copy(cp, in)
		sortTreeRecursive(cp)
		keys := make([]string, len(cp))
		for idx, n := range cp {
			keys[idx] = n.NodeKey
		}
		return keys
	}

	baseline := orderFrom(nodes)
	if got, want := strings.Join(baseline[:5], ","), "av:m1,av:m2,av:g2,av:l2,av:l3"; got != want {
		t.Fatalf("sorted output starts with %s, want %s", got, want)
	}
	reversed := make([]*TreeNode, len(nodes))
	for i := range nodes {
		reversed[len(nodes)-1-i] = nodes[i]
	}
	rotated := append(append([]*TreeNode(nil), nodes[5:]...), nodes[:5]...)

	for name, perm := range map[string][]*TreeNode{
		"reversed": reversed,
		"rotated":  rotated,
	} {
		got := orderFrom(perm)
		if strings.Join(got, ",") != strings.Join(baseline, ",") {
			t.Fatalf("permutation %s sorted differently:\ngot:  %v\nwant: %v", name, got, baseline)
		}
	}
}

func TestNaturalLessUTF8AndLargeNumbers(t *testing.T) {
	orderedPairs := [][2]string{
		{"proj-0", "proj-00"},
		{"proj-0", "proj-1"},
		{"proj-1", "proj-01"},
		{"proj-2", "proj-10"},
		// >19-digit numbers that overflow uint64 must still sort numerically.
		{"id-1", "id-18446744073709551615"},
		{"id-18446744073709551615", "id-18446744073709551616"},
		{"id-18446744073709551616", "id-99999999999999999999"},
		{"id-99999999999999999999", "id-100000000000000000000"},
		{"id-100000000000000000000", "id-0100000000000000000000"},
		// UTF-8 accented Latin must NOT be byte-folded into CJK/Hiragana leading bytes.
		{"Éclair", "éclair"},
		{"Éclair", "中文字"},
		{"Übung", "あいう"},
		{"任务-2", "任务-10"},
		// Case-folding rune length mismatch (Kelvin U+212A is 3 UTF-8 bytes -> 'k' is 1 byte).
		{"k", "K"},
		{"K", "ka"},
		{"Ka", "kb"},
	}
	for _, pair := range orderedPairs {
		if !NaturalLess(pair[0], pair[1]) {
			t.Errorf("expected NaturalLess(%q, %q) == true", pair[0], pair[1])
		}
		if NaturalLess(pair[1], pair[0]) {
			t.Errorf("expected NaturalLess(%q, %q) == false", pair[1], pair[0])
		}
	}

	corpus := []string{
		"", "!", "-", "0", "00", "1", "01", "2", "10", ":",
		"A", "a", "Alpha", "alpha",
		"k", "K", "K", "ka", "Ka", "kb",
		"i", "I", "İ", "ia", "İa",
		"Éclair", "éclair", "Übung", "übung", "あいう", "任务-1", "任务-2", "任务-10", "中文字",
		"id-1", "id-18446744073709551615", "id-18446744073709551616",
		"id-99999999999999999999", "id-100000000000000000000",
		"\xef\xbf\xbd", "\xfe", "\xff",
	}
	for _, a := range corpus {
		if NaturalLess(a, a) {
			t.Fatalf("NaturalLess(%q, %q) violated irreflexivity", a, a)
		}
		for _, b := range corpus {
			ab := NaturalLess(a, b)
			ba := NaturalLess(b, a)
			if a != b && ab == ba {
				t.Fatalf("NaturalLess violated strict total order for (%q, %q): ab=%v ba=%v", a, b, ab, ba)
			}
			for _, c := range corpus {
				if ab && NaturalLess(b, c) && !NaturalLess(a, c) {
					t.Fatalf("NaturalLess violated transitivity for (%q, %q, %q)", a, b, c)
				}
			}
		}
	}
}

func TestInactiveNonAgentWindowBellDoesNotLeak(t *testing.T) {
	ctx := context.Background()
	reg := makeTestAGYRegistry(t, map[int]string{
		101: "cid-active-agent",
		102: "cid-same-win-agent",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$60", Name: "agent-plus-noisy-shell", CreatedAt: 600},
			{ID: "$61", Name: "shell-plus-noisy-bg-shell", CreatedAt: 601},
			{ID: "$62", Name: "same-window-split-bell", CreatedAt: 602},
		},
		panes: []tmux.Pane{
			// $60: active agent in @1 (no bell), unrelated inactive shell in @2 (stale bell) -> BellFlag MUST be false
			{SessionID: "$60", WindowID: "@1", WindowActive: true, WindowBellFlag: false, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101},
			{SessionID: "$60", WindowID: "@2", WindowActive: false, WindowBellFlag: true, PaneID: "%2", PaneActive: true, Command: "zsh", PID: 201},
			// $61: active shell in @3 (no bell), unrelated inactive shell in @4 (stale bell) -> BellFlag MUST be false
			{SessionID: "$61", WindowID: "@3", WindowActive: true, WindowBellFlag: false, PaneID: "%3", PaneActive: true, Command: "zsh", PID: 202},
			{SessionID: "$61", WindowID: "@4", WindowActive: false, WindowBellFlag: true, PaneID: "%4", PaneActive: true, Command: "zsh", PID: 203},
			// $62: agent pane %5 in @5 shares window @5 with bell flag -> BellFlag MUST be true
			{SessionID: "$62", WindowID: "@5", WindowActive: true, WindowBellFlag: false, PaneID: "%5", PaneActive: true, Command: "agy", PID: 102},
			{SessionID: "$62", WindowID: "@5", WindowActive: true, WindowBellFlag: true, PaneID: "%6", PaneActive: false, Command: "zsh", PID: 204},
		},
	}

	b := NewBuilder(tm, nil, nil, reg, &config.ProjectRegistry{}, nil)
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatalf("Build error = %v", err)
	}
	scanned, err := b.ScanLiveSessions(ctx)
	if err != nil {
		t.Fatalf("ScanLiveSessions error = %v", err)
	}

	wantBell := map[string]bool{
		"$60": false,
		"$61": false,
		"$62": true,
	}
	for label, list := range map[string][]state.LiveSessionInfo{
		"Build":            res.LiveSessions,
		"ScanLiveSessions": scanned,
	} {
		got := make(map[string]bool, len(list))
		for _, ls := range list {
			got[ls.TmuxSessionID] = ls.BellFlag
		}
		for sid, want := range wantBell {
			if got[sid] != want {
				t.Errorf("%s[%s].BellFlag = %v, want %v", label, sid, got[sid], want)
			}
		}
	}
}

func TestClaudeGhostProfileAndRevivalMerge(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cfgDir := filepath.Join(tmp, ".claude")
	if err := os.MkdirAll(filepath.Join(cfgDir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}

	const (
		parentUUID = "aaaaaaaa-1111-4111-8111-111111111111"
		childUUID  = "bbbbbbbb-2222-4222-8222-222222222222"
	)

	mkClaudePID := func(pid int, sid string) {
		pidDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
		if err := os.MkdirAll(filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte("claude\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("claude\x00--resume\x00"+sid+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(cfgDir, "sessions", fmt.Sprintf("%d.json", pid)),
			[]byte(fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":"/tmp/proj"}`, pid, sid)),
			0o644,
		); err != nil {
			t.Fatal(err)
		}
	}

	// Only the child is live initially; parent is an AgentsView Claude ghost.
	mkClaudePID(801, childUUID)
	reg := provider.NewRegistry(
		provider.NewAGYProvider(provider.AGYOptions{ProcRoot: procRoot}),
		provider.NewClaudeProviderWithOptions(provider.ClaudeOptions{ProcRoot: procRoot, ConfigDir: cfgDir}),
	)

	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$81", Name: "proj-child", CreatedAt: 1001, CCProject: "proj"},
		},
		panes: []tmux.Pane{
			{SessionID: "$81", WindowID: "@81", WindowActive: true, PaneID: "%81", PaneActive: true, Command: "claude", PID: 801, CWD: "/tmp/proj"},
		},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			parentUUID: {
				ID:          parentUUID,
				Agent:       "claude",
				DisplayName: "Claude Parent Session",
				Project:     "proj",
				CWD:         "/tmp/proj",
				StartedAt:   "2026-12-01T00:00:00Z",
			},
			childUUID: {
				ID:          childUUID,
				Agent:       "claude",
				DisplayName: "Claude Child Session",
				Project:     "proj",
				CWD:         "/tmp/proj",
				StartedAt:   "2026-12-02T00:00:00Z",
			},
		},
		continuations: []agentsview.Continuation{
			{SessionID: childUUID, PreviousSessionID: parentUUID},
		},
	}

	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, nil)

	// Step 1: Before revival, parent is a Claude ghost with profile_id="claude", profile_color="#D97706", node_key="av:<parentUUID>".
	resBefore, err := b.Build(ctx, false)
	if err != nil {
		t.Fatalf("Build(before) error = %v", err)
	}
	if len(resBefore.Tree.Roots) != 1 {
		t.Fatalf("expected 1 root before revival, got %d: %+v", len(resBefore.Tree.Roots), resBefore.Tree.Roots)
	}
	ghostParent := resBefore.Tree.Roots[0]
	if ghostParent.Kind != "ghost" || ghostParent.AgentType != "claude" ||
		ghostParent.ProfileID != "claude" || ghostParent.ProfileColor != "#D97706" ||
		ghostParent.NodeKey != "av:"+parentUUID || ghostParent.RawCID != parentUUID {
		t.Fatalf("unexpected Claude ghost parent: %+v", ghostParent)
	}
	if len(ghostParent.Children) != 1 || ghostParent.Children[0].NodeKey != "av:"+childUUID || ghostParent.Children[0].Kind != "live" {
		t.Fatalf("unexpected children under Claude ghost parent: %+v", ghostParent.Children)
	}

	// Step 2: Parent is revived in tmux ($80) running `claude --resume <parentUUID>`.
	// Builder.Build MUST merge into a single live node at "av:<parentUUID>" with zero split and children preserved!
	mkClaudePID(800, parentUUID)
	tm.sessions = append(tm.sessions, tmux.Session{ID: "$80", Name: "proj-revived", CreatedAt: 1002, CCProject: "proj"})
	tm.panes = append(tm.panes, tmux.Pane{
		SessionID: "$80", WindowID: "@80", WindowActive: true,
		PaneID: "%80", PaneActive: true, Command: "claude", PID: 800, CWD: "/tmp/proj",
	})

	resAfter, err := b.Build(ctx, false)
	if err != nil {
		t.Fatalf("Build(after) error = %v", err)
	}
	if len(resAfter.Tree.Roots) != 1 {
		t.Fatalf("expected 1 merged live root after revival (no split), got %d: %+v", len(resAfter.Tree.Roots), resAfter.Tree.Roots)
	}
	liveParent := resAfter.Tree.Roots[0]
	if liveParent.Kind != "live" || liveParent.AgentType != "claude" ||
		liveParent.NodeKey != "av:"+parentUUID || liveParent.TmuxSessionID != "$80" ||
		liveParent.ProfileID != "claude" || liveParent.ProfileColor != "#D97706" {
		t.Fatalf("unexpected revived merged live parent: %+v", liveParent)
	}
	if len(liveParent.Children) != 1 || liveParent.Children[0].NodeKey != "av:"+childUUID || liveParent.Children[0].Kind != "live" {
		t.Fatalf("revival lost child node under parent: %+v", liveParent.Children)
	}
}

func TestGhostNodeDetectsAGYProfileFromLocalConversationsDB(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main")
	profilesDir := filepath.Join(tmp, "agy-profiles")
	binDir := filepath.Join(tmp, "bin")
	procRoot := filepath.Join(tmp, "proc")

	for _, dir := range []string{
		filepath.Join(mainDir, "conversations"),
		filepath.Join(profilesDir, "acc4", "conversations"),
		filepath.Join(profilesDir, "acc4", "presence"),
		binDir,
		procRoot,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, bin := range []string{"agy", "agy4"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	parentAcc4CID := "da5e2417-9a71-403e-9b0b-95fffd087fd4"
	parentMissingCID := "99999999-9999-9999-9999-999999999999"
	child1CID := "11111111-1111-1111-1111-111111111111"
	child2CID := "22222222-2222-2222-2222-222222222222"

	// Put parentAcc4CID's conversation DB in acc4 only.
	if err := os.WriteFile(filepath.Join(profilesDir, "acc4", "conversations", parentAcc4CID+".db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Setup two live child AGY processes in procRoot.
	mkLiveAGYPID := func(pid int, cid string) {
		fdDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid), "fd")
		if err := os.MkdirAll(fdDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procRoot, fmt.Sprintf("%d", pid), "comm"), []byte("agy\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		lockPath := filepath.Join(profilesDir, "acc4", "presence", cid+".lock")
		if err := os.WriteFile(lockPath, []byte("lock"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(lockPath, filepath.Join(fdDir, "18")); err != nil {
			t.Fatal(err)
		}
	}
	mkLiveAGYPID(901, child1CID)
	mkLiveAGYPID(902, child2CID)

	agyProv := provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: profilesDir,
		BinDir:      binDir,
		ProcRoot:    procRoot,
	})
	reg := provider.NewRegistry(agyProv)

	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$91", Name: "autodl-tmp-1", CreatedAt: 1001, CCProject: "autodl-tmp"},
			{ID: "$92", Name: "autodl-tmp-2", CreatedAt: 1002, CCProject: "autodl-tmp"},
		},
		panes: []tmux.Pane{
			{SessionID: "$91", WindowID: "@91", WindowActive: true, PaneID: "%91", PaneActive: true, Command: "agy", PID: 901, CWD: "/tmp/proj"},
			{SessionID: "$92", WindowID: "@92", WindowActive: true, PaneID: "%92", PaneActive: true, Command: "agy", PID: 902, CWD: "/tmp/proj"},
		},
	}

	av := &mockAV{
		sessions: map[string]agentsview.Session{
			"antigravity-cli:" + parentAcc4CID: {
				ID:          "antigravity-cli:" + parentAcc4CID,
				Agent:       "antigravity-cli",
				DisplayName: "Acc4 Ghost Parent",
				Project:     "autodl-tmp",
				CWD:         "/tmp/proj",
			},
			"antigravity-cli:" + parentMissingCID: {
				ID:          "antigravity-cli:" + parentMissingCID,
				Agent:       "antigravity-cli",
				DisplayName: "Unknown Ghost Parent",
				Project:     "autodl-tmp",
				CWD:         "/tmp/proj",
			},
			"antigravity-cli:" + child1CID: {
				ID:          "antigravity-cli:" + child1CID,
				Agent:       "antigravity-cli",
				DisplayName: "Child 1",
				Project:     "autodl-tmp",
				CWD:         "/tmp/proj",
			},
			"antigravity-cli:" + child2CID: {
				ID:          "antigravity-cli:" + child2CID,
				Agent:       "antigravity-cli",
				DisplayName: "Child 2",
				Project:     "autodl-tmp",
				CWD:         "/tmp/proj",
			},
		},
		continuations: []agentsview.Continuation{
			{SessionID: "antigravity-cli:" + child1CID, PreviousSessionID: "antigravity-cli:" + parentAcc4CID},
			{SessionID: "antigravity-cli:" + child2CID, PreviousSessionID: "antigravity-cli:" + parentMissingCID},
		},
	}

	b := NewBuilder(tm, av, nil, reg, &config.ProjectRegistry{}, nil)
	res, err := b.Build(ctx, false)
	if err != nil {
		t.Fatalf("Build error = %v", err)
	}

	byKey := make(map[string]*TreeNode)
	for _, r := range res.Tree.Roots {
		byKey[r.NodeKey] = r
	}

	acc4Ghost := byKey["av:antigravity-cli:"+parentAcc4CID]
	if acc4Ghost == nil {
		t.Fatalf("missing acc4 ghost root; got %+v", res.Tree.Roots)
	}
	if acc4Ghost.ProfileID != "agy4" || acc4Ghost.ProfileColor != provider.AGYColors[3] || !acc4Ghost.ProfileDetected {
		t.Fatalf("acc4 ghost = %+v, want profile_id=agy4 color=%s detected=true", acc4Ghost, provider.AGYColors[3])
	}

	missingGhost := byKey["av:antigravity-cli:"+parentMissingCID]
	if missingGhost == nil {
		t.Fatalf("missing fallback ghost root; got %+v", res.Tree.Roots)
	}
	if missingGhost.ProfileID != "agy" || missingGhost.ProfileColor != provider.AGYColors[0] || missingGhost.ProfileDetected {
		t.Fatalf("missing ghost = %+v, want fallback profile_id=agy color=%s detected=false", missingGhost, provider.AGYColors[0])
	}
}
