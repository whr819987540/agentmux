package tree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
