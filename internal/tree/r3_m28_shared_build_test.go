package tree

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// gatedRunner holds every tmux call until gate is closed (or the call's context ends).
type gatedRunner struct {
	sim  *simTmux
	mu   sync.Mutex
	gate chan struct{}
}

func (g *gatedRunner) setGate(c chan struct{}) {
	g.mu.Lock()
	g.gate = c
	g.mu.Unlock()
}

func (g *gatedRunner) Run(ctx context.Context, args ...string) (string, error) {
	g.mu.Lock()
	gate := g.gate
	g.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return g.sim.Run(ctx, args...)
}

func (g *gatedRunner) lists() int {
	g.sim.mu.Lock()
	defer g.sim.mu.Unlock()
	return g.sim.bySubcmd["list-panes"] + g.sim.bySubcmd["list-sessions"]
}

func newSharedBuildEnv(t *testing.T) (*Builder, *gatedRunner, *state.Machine, *time.Time) {
	t.Helper()
	sim := &simTmux{content: map[string]string{}, bySubcmd: map[string]int{}}
	for i := 0; i < 3; i++ {
		sim.panes = append(sim.panes, map[string]string{
			"session_id": fmt.Sprintf("$%d", i), "session_name": fmt.Sprintf("s-%d", i), "session_created": fmt.Sprint(1000 + i),
			"session_activity": "1700000000", "session_attached": "0",
			"window_id": fmt.Sprintf("@%d", i), "window_active": "1", "window_bell_flag": "0",
			"pane_id": fmt.Sprintf("%%%d", i), "pane_active": "1", "pane_current_command": "zsh", "pane_pid": fmt.Sprint(5000 + i),
			"pane_current_path": "/tmp", "pane_width": "120", "pane_height": "40", "window_activity": "1700000000", "pane_title": "t",
		})
	}
	g := &gatedRunner{sim: sim}
	sm := state.NewMachine(nil)
	now := time.Unix(1700000000, 0)
	b := NewBuilder(tmux.NewClientWithRunner(g, "tmux", ""), nil, nil, provider.NewRegistry(cmdProvider{typ: "claude"}), &config.ProjectRegistry{}, sm)
	b.nowFn = func() time.Time { return now }
	return b, g, sm, &now
}

// R3-M-28: a tree_updated makes every open client refetch the tree at about the same
// time, and every SSE (re)connect builds a snapshot. Builds that overlap, or follow
// within a second with nothing broadcast in between, now share one run.
func TestR3M28_ConcurrentBuildsShareOneRun(t *testing.T) {
	b, g, sm, now := newSharedBuildEnv(t)
	ctx := context.Background()

	gate := make(chan struct{})
	g.setGate(gate)
	const clients = 5
	results := make(chan *BuildResult, clients)
	var wg sync.WaitGroup
	for i := 0; i < clients; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := b.Build(ctx, false)
			if err != nil {
				t.Error(err)
			}
			results <- res
		}()
	}
	time.Sleep(50 * time.Millisecond) // let the callers queue up behind the first
	close(gate)
	wg.Wait()
	close(results)
	var first *BuildResult
	for res := range results {
		if res == nil || len(res.Tree.Roots) != 3 {
			t.Fatalf("result = %+v", res)
		}
		if first == nil {
			first = res
		}
	}
	if n := g.lists(); n != 1 {
		t.Fatalf("%d concurrent builds listed tmux %d times, want once", clients, n)
	}

	// Within the TTL and nothing broadcast: the same result.
	*now = now.Add(500 * time.Millisecond)
	if res, _ := b.Build(ctx, false); res != first || g.lists() != 1 {
		t.Fatalf("follow-up build within the TTL was not shared (lists %d)", g.lists())
	}
	// Anything broadcast (a state change, tree_updated) means a client may expect
	// news: build again.
	sm.BroadcastTreeUpdated("workspaces_updated")
	if res, _ := b.Build(ctx, false); res == first || g.lists() != 2 {
		t.Fatalf("build after a broadcast was shared (lists %d)", g.lists())
	}
	// refresh=1 always builds.
	if _, err := b.Build(ctx, true); err != nil || g.lists() != 3 {
		t.Fatalf("refresh build: %v (lists %d)", err, g.lists())
	}
	// A finished result is not handed out past the TTL.
	*now = now.Add(sharedBuildTTL)
	_, _ = b.Build(ctx, false)
	if g.lists() != 4 {
		t.Fatalf("build after the TTL was shared (lists %d)", g.lists())
	}
	if roots := first.Tree.Roots; roots == nil {
		t.Fatal("roots must be [] or the nodes, never nil")
	}
}

// R3-M-28: when the run a caller joined fails because its own caller went away, the
// joiner builds for itself instead of returning someone else's cancellation.
func TestR3M28_JoinerRebuildsWhenTheSharedRunWasCancelled(t *testing.T) {
	b, g, _, _ := newSharedBuildEnv(t)
	gate := make(chan struct{})
	g.setGate(gate)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)
	go func() {
		_, err := b.Build(leaderCtx, false)
		leaderErr <- err
	}()
	time.Sleep(20 * time.Millisecond)
	joined := make(chan error, 1)
	go func() {
		res, err := b.Build(context.Background(), false)
		if err == nil && (res == nil || len(res.Tree.Roots) != 3) {
			err = fmt.Errorf("result %+v", res)
		}
		joined <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancelLeader()
	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v", err)
	}
	close(gate)
	if err := <-joined; err != nil {
		t.Fatalf("joiner: %v", err)
	}
}
