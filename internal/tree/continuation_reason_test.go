package tree

import (
	"context"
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

func TestDirWatched(t *testing.T) {
	cases := []struct {
		dir     string
		watched []string
		want    bool
	}{
		{"/h/.rec/claude/accounts/60147/config/projects", []string{"/h/.rec/claude/accounts/60147/config/projects"}, true},
		{"/h/.rec/claude/accounts/60147/config/projects", []string{"/h/.rec/claude/accounts/60002/config/projects"}, false},
		{"/h/a/projects", []string{"/h/a"}, true},              // an ancestor is watched
		{"/h/a/projects", []string{"/h/a/projects/-x-y"}, true}, // partial: not reported
		{"/h/a/projects", []string{"/h/a/projects-old", ""}, false},
		{"/h/a/projects", nil, false},
	}
	for _, c := range cases {
		if got := dirWatched(c.dir, c.watched); got != c.want {
			t.Errorf("dirWatched(%q, %v) = %v, want %v", c.dir, c.watched, got, c.want)
		}
	}
}

func TestFailedContinuationReason(t *testing.T) {
	row := store.PendingContinuation{AgentType: "claude", ChildAVSessionID: "c1", ErrorMessage: errIngestTimeout}
	det := &provider.DetectedSession{AVSessionID: "c1", SourceDir: "/cfg/projects"}

	reason, dir := failedContinuationReason(row, det, map[string][]string{"claude": {"/other/projects"}})
	if dir != "/cfg/projects" || !strings.Contains(reason, "没有导入") || !strings.Contains(reason, "/cfg/projects") {
		t.Fatalf("unwatched dir: reason %q dir %q", reason, dir)
	}
	// Watched (or unknown) directory: generic not-ingested reason, no directory.
	for _, dirs := range []map[string][]string{{"claude": {"/cfg/projects"}}, nil} {
		reason, dir = failedContinuationReason(row, det, dirs)
		if dir != "" || !strings.Contains(reason, "一直没有收录") {
			t.Fatalf("dirs %v: reason %q dir %q", dirs, reason, dir)
		}
	}
	// The pane shows another conversation: its directory says nothing about the child.
	reason, dir = failedContinuationReason(row, &provider.DetectedSession{AVSessionID: "c2", SourceDir: "/cfg/projects"}, map[string][]string{})
	if dir != "" {
		t.Fatalf("other child: reason %q dir %q", reason, dir)
	}
	// AGY maps to AgentsView's antigravity-cli.
	agyRow := store.PendingContinuation{AgentType: "agy", ChildAVSessionID: "antigravity-cli:x", ErrorMessage: errIngestTimeout}
	agyDet := &provider.DetectedSession{AVSessionID: "antigravity-cli:x", SourceDir: "/p/acc4"}
	if _, dir := failedContinuationReason(agyRow, agyDet, map[string][]string{"antigravity-cli": {"/p/acc4"}}); dir != "" {
		t.Fatalf("watched AGY profile reported missing: %q", dir)
	}

	if reason, _ := failedContinuationReason(store.PendingContinuation{ErrorMessage: errNoChildTimeout}, nil, nil); !strings.Contains(reason, "还没有开始对话") {
		t.Fatalf("no child: %q", reason)
	}
	bad := store.PendingContinuation{ChildAVSessionID: "c1", ErrorMessage: "agentsview HTTP 400: cycle"}
	if reason, dir := failedContinuationReason(bad, det, map[string][]string{}); dir != "" || !strings.Contains(reason, "拒绝") {
		t.Fatalf("400: reason %q dir %q", reason, dir)
	}
	other := store.PendingContinuation{ChildAVSessionID: "c1", ErrorMessage: "agentsview HTTP 502"}
	if reason, _ := failedContinuationReason(other, nil, nil); !strings.Contains(reason, "agentsview HTTP 502") {
		t.Fatalf("other error: %q", reason)
	}
}

// mockAVWithDirs adds AgentsView's watched directories to mockAV.
type mockAVWithDirs struct {
	*mockAV
	dirs  map[string][]string
	calls int
}

func (m *mockAVWithDirs) GetAgentDirs(context.Context) (map[string][]string, error) {
	m.calls++
	return m.dirs, nil
}

var _ agentsview.AgentDirsReader = (*mockAVWithDirs)(nil)

func findNodeByTmux(nodes []*TreeNode, tmuxID string) *TreeNode {
	for _, n := range nodes {
		if n.TmuxSessionID == tmuxID {
			return n
		}
		if f := findNodeByTmux(n.Children, tmuxID); f != nil {
			return f
		}
	}
	return nil
}

// A failed relation's node says why, and names the directory AgentsView lacks.
func TestProjectionExplainsFailedContinuation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{101: "late-cid"})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "late", CreatedAt: 1000}},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101},
		},
	}
	av := &mockAVWithDirs{
		mockAV: &mockAV{sessions: map[string]agentsview.Session{
			"antigravity-cli:parent": {ID: "antigravity-cli:parent", Agent: "antigravity-cli", DisplayName: "Parent"},
		}},
		dirs: map[string][]string{"antigravity-cli": {"/somewhere/else"}},
	}
	id, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "late", TmuxCreatedAt: 1000, AgentType: "agy",
		ChildCID: "late-cid", ChildAVSessionID: "antigravity-cli:late-cid",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, id, errIngestTimeout); err != nil {
		t.Fatal(err)
	}

	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	node := findNodeByTmux(res.Tree.Roots, "$1")
	if node == nil || node.PendingStatus != "failed" {
		t.Fatalf("want the failed node, got %+v", node)
	}
	if !strings.HasSuffix(node.PendingDir, filepath.Join(".gemini", "antigravity-cli")) ||
		!strings.Contains(node.PendingReason, node.PendingDir) {
		t.Fatalf("want the AGY data dir as missing: reason %q dir %q", node.PendingReason, node.PendingDir)
	}

	// Once AgentsView watches it, only the generic reason remains.
	av.dirs = map[string][]string{"antigravity-cli": {node.PendingDir}}
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	node = findNodeByTmux(res.Tree.Roots, "$1")
	if node == nil || node.PendingDir != "" || !strings.Contains(node.PendingReason, "一直没有收录") {
		t.Fatalf("watched dir: %+v", node)
	}
}
