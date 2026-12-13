package tree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// Regression tests for the round-2 Batch 2 findings (dev-docs/code-review-bugs.md).

// agyTestProc is a fake /proc + AGY profile tree whose presence lock can be removed
// and restored to simulate transient detection misses.
type agyTestProc struct {
	reg      *provider.Registry
	procRoot string
	mainDir  string
}

func newAGYTestProc(t *testing.T, pid int, cid string) *agyTestProc {
	t.Helper()
	tmp := t.TempDir()
	p := &agyTestProc{
		procRoot: filepath.Join(tmp, "proc"),
		mainDir:  filepath.Join(tmp, ".gemini", "antigravity-cli"),
	}
	if err := os.MkdirAll(filepath.Join(p.mainDir, "presence"), 0o755); err != nil {
		t.Fatal(err)
	}
	pidDir := filepath.Join(p.procRoot, fmt.Sprintf("%d", pid))
	for _, d := range []string{filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), filepath.Join(pidDir, "fd")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("agy\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("agy\x00"), 0o644)
	p.setLock(t, pid, cid)
	agy := provider.NewAGYProvider(provider.AGYOptions{
		MainDir:     p.mainDir,
		ProfilesDir: filepath.Join(tmp, "profiles"),
		BinDir:      filepath.Join(tmp, "bin"),
		ProcRoot:    p.procRoot,
	})
	p.reg = provider.NewRegistry(agy, provider.NewClaudeProvider(p.procRoot))
	return p
}

// setLock points the process' presence-lock fd at cid ("" removes it).
func (p *agyTestProc) setLock(t *testing.T, pid int, cid string) {
	t.Helper()
	link := filepath.Join(p.procRoot, fmt.Sprintf("%d", pid), "fd", "10")
	_ = os.Remove(link)
	if cid == "" {
		return
	}
	if err := os.Symlink(filepath.Join(p.mainDir, "presence", cid+".lock"), link); err != nil {
		t.Fatal(err)
	}
}

// R2-M-05: a transient detection miss must not flip the node key av: -> tmux: ->
// av: (which changes the selected node and resets state); a sustained miss, another
// pane or another agent type still apply.
func TestR2M05_BuilderBridgesTransientAVMiss(t *testing.T) {
	ctx := context.Background()
	proc := newAGYTestProc(t, 101, "cid-live")
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "agy-1", CreatedAt: 100}},
		panes:    []tmux.Pane{{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101, CWD: "/tmp"}},
	}
	b := NewBuilder(tm, nil, nil, proc.reg, &config.ProjectRegistry{}, nil)
	now := time.Unix(1700000000, 0)
	b.nowFn = func() time.Time { return now }

	scanKey := func() (string, string) {
		t.Helper()
		live, err := b.ScanLiveSessions(ctx)
		if err != nil || len(live) != 1 {
			t.Fatalf("ScanLiveSessions = %+v, %v", live, err)
		}
		return live[0].NodeKey, live[0].AVSessionID
	}

	const avID = "antigravity-cli:cid-live"
	if key, av := scanKey(); key != "av:"+avID || av != avID {
		t.Fatalf("initial scan = %q/%q", key, av)
	}

	// Presence lock flickers for one poll.
	proc.setLock(t, 101, "")
	now = now.Add(2 * time.Second)
	if key, av := scanKey(); key != "av:"+avID || av != avID {
		t.Fatalf("transient miss flipped node key: %q/%q", key, av)
	}
	res, err := b.Build(ctx, false)
	if err != nil || len(res.Tree.Roots) != 1 || res.Tree.Roots[0].NodeKey != "av:"+avID {
		t.Fatalf("Build during transient miss must keep av: key, got %+v err=%v", res, err)
	}

	// Detected again: memo refreshed.
	proc.setLock(t, 101, "cid-live")
	now = now.Add(2 * time.Second)
	scanKey()

	// Sustained miss beyond the grace window: falls back to the tmux key.
	proc.setLock(t, 101, "")
	now = now.Add(transientAVMissGrace)
	if key, av := scanKey(); key != "tmux:$1:100" || av != "" {
		t.Fatalf("sustained miss must fall back to tmux key, got %q/%q", key, av)
	}

	// Another agent pane (e.g. agy restarted in a new pane) is not bridged.
	proc.setLock(t, 101, "cid-live")
	now = now.Add(time.Second)
	scanKey()
	proc.setLock(t, 101, "")
	tm.panes[0].PaneID = "%2"
	now = now.Add(time.Second)
	if key, av := scanKey(); key != "tmux:$1:100" || av != "" {
		t.Fatalf("different agent pane must not inherit the AV ID, got %q/%q", key, av)
	}

	// A non-agent detection drops the memo: a later miss is not bridged.
	tm.panes[0].PaneID = "%1"
	proc.setLock(t, 101, "cid-live")
	now = now.Add(time.Second)
	scanKey()
	tm.panes[0].Command = "zsh"
	tm.panes[0].PID = 999
	now = now.Add(time.Second)
	if key, _ := scanKey(); key != "tmux:$1:100" {
		t.Fatalf("shell pane must use the tmux key, got %q", key)
	}
	tm.panes[0].Command = "agy"
	tm.panes[0].PID = 101
	proc.setLock(t, 101, "")
	now = now.Add(time.Second)
	if key, av := scanKey(); key != "tmux:$1:100" || av != "" {
		t.Fatalf("memo must not survive a shell interlude, got %q/%q", key, av)
	}
}

// hookedTmux runs onListPanes (once) after Build reserved its snapshot ticket and
// before it syncs the state machine, i.e. while Build is in flight.
type hookedTmux struct {
	mockTmux
	onListPanes func()
}

func (h *hookedTmux) ListPanes(ctx context.Context) ([]tmux.Pane, error) {
	if fn := h.onListPanes; fn != nil {
		h.onListPanes = nil
		fn()
	}
	return h.mockTmux.ListPanes(ctx)
}

// R2-M-03: a Build whose tmux snapshot was overtaken by a newer poller snapshot must
// not prune the new session or roll back its hook-written state.
func TestR2M03_BuildDoesNotApplyStaleSnapshot(t *testing.T) {
	ctx := context.Background()
	sm := state.NewMachine(nil)
	tm := &hookedTmux{mockTmux: mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "a", CreatedAt: 100}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", Command: "zsh", PID: 1, CWD: "/tmp"}},
	}}
	a := state.LiveSessionInfo{NodeKey: "tmux:$1:100", TmuxSessionID: "$1", TmuxCreatedAt: 100, AgentType: "other"}
	b2 := state.LiveSessionInfo{NodeKey: "tmux:$2:200", TmuxSessionID: "$2", TmuxCreatedAt: 200, AgentType: "agy"}
	sm.PollTick(ctx, nil, []state.LiveSessionInfo{a})

	// While Build is in flight (its ticket is older), $2 appears, the poller applies
	// it and a Stop hook marks it done.
	tm.onListPanes = func() {
		sm.PollTick(ctx, nil, []state.LiveSessionInfo{a, b2})
		_ = sm.HandleHook(ctx, &provider.HookSignal{AgentType: "agy", EventName: "stop", TmuxSessionID: "$2"})
	}
	builder := NewBuilder(tm, nil, nil, nil, &config.ProjectRegistry{}, sm)
	if _, err := builder.Build(ctx, false); err != nil {
		t.Fatal(err)
	}
	if s := sm.GetNodeState("", "$2", "", ""); s.State != state.StateDone || !s.UnreadDone {
		t.Fatalf("stale Build snapshot rolled back $2: %+v", s)
	}
	if got := sm.UnreadCount(); got != 1 {
		t.Fatalf("UnreadCount = %d, want 1", got)
	}
}

// R2-L-13: if the row changes while PutContinuation is in flight, the stale push
// must not mark the new values synced; the next cycle pushes them.
func TestR2L13_SyncOnceComparesPushedValues(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const child = "antigravity-cli:child"
	row := store.PendingContinuation{
		TmuxSessionID:     "$1",
		TmuxSessionName:   "child-1",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ChildCID:          "child",
		ChildAVSessionID:  child,
		ParentAVSessionID: "antigravity-cli:parent-old",
	}
	id, err := st.UpsertPendingContinuation(ctx, row)
	if err != nil {
		t.Fatal(err)
	}

	type push struct{ child, parent string }
	var pushes []push
	av := &mockAV{putFn: func(sid, prev string) error {
		pushes = append(pushes, push{sid, prev})
		if len(pushes) == 1 {
			// The user re-parents the session while the first push is in flight.
			changed := row
			changed.ParentAVSessionID = "antigravity-cli:parent-new"
			if _, err := st.UpsertPendingContinuation(ctx, changed); err != nil {
				t.Errorf("re-parent: %v", err)
			}
		}
		return nil
	}}
	tm := &mockTmux{sessions: []tmux.Session{{ID: "$1", Name: "child-1", CreatedAt: 1000}}}
	syncer := NewContinuationSyncer(st, av, tm, nil, nil)

	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _ := st.ListPendingContinuations(ctx)
	if len(rows) != 1 || rows[0].ID != id || rows[0].Status != "pending" || rows[0].ParentAVSessionID != "antigravity-cli:parent-new" {
		t.Fatalf("stale push marked the re-parented row: %+v", rows)
	}

	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ListPendingContinuations(ctx)
	if len(rows) != 1 || rows[0].Status != "synced" || rows[0].ParentAVSessionID != "antigravity-cli:parent-new" {
		t.Fatalf("expected the new parent synced on the next cycle, got %+v", rows)
	}
	if len(pushes) != 2 || pushes[1] != (push{child, "antigravity-cli:parent-new"}) {
		t.Fatalf("expected the new parent to be pushed, got %+v", pushes)
	}

	// A 400 for stale values must not fail a row corrected meanwhile either.
	row2 := row
	row2.TmuxSessionID, row2.TmuxSessionName = "$2", "child-2"
	row2.ChildAVSessionID, row2.ChildCID = "antigravity-cli:child-2", "child-2"
	if _, err := st.UpsertPendingContinuation(ctx, row2); err != nil {
		t.Fatal(err)
	}
	tm.sessions = append(tm.sessions, tmux.Session{ID: "$2", Name: "child-2", CreatedAt: 1000})
	av.putFn = func(sid, prev string) error {
		fixed := row2
		fixed.ParentAVSessionID = "antigravity-cli:parent-fixed"
		_, _ = st.UpsertPendingContinuation(ctx, fixed)
		return &agentsview.APIError{StatusCode: 400, Message: "cycle detected"}
	}
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 1 || pending[0].TmuxSessionID != "$2" || pending[0].ParentAVSessionID != "antigravity-cli:parent-fixed" {
		t.Fatalf("400 for stale values failed the corrected row: %+v", pending)
	}
}

// R2-L-12: a hung tmux call is abandoned after syncTmuxCallTimeout.
func TestR2L12_SyncOnceBoundsTmuxCalls(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "x", TmuxCreatedAt: 1, AgentType: "agy", ParentAVSessionID: "antigravity-cli:p",
	}); err != nil {
		t.Fatal(err)
	}

	old := syncTmuxCallTimeout
	syncTmuxCallTimeout = 50 * time.Millisecond
	defer func() { syncTmuxCallTimeout = old }()

	syncer := NewContinuationSyncer(st, &mockAV{}, &hangingTmux{}, nil, nil)
	done := make(chan error, 1)
	go func() { done <- syncer.SyncOnce(ctx) }()
	select {
	case err := <-done:
		if err == nil || !tmux.IsTimeout(err) {
			t.Fatalf("SyncOnce error = %v, want a timeout", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SyncOnce blocked on a hung tmux call")
	}
}

type hangingTmux struct{ mockTmux }

func (h *hangingTmux) ListSessions(ctx context.Context) ([]tmux.Session, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
