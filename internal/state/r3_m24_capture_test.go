package state

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
)

// batchTmux is fakeTmux plus tmux.BatchCapturer.
type batchTmux struct {
	fakeTmux
	batchCalls int
	batchErr   error
	// batchOmit lists panes the batch call leaves out (as if tmux aborted there).
	batchOmit map[string]bool
	batched   [][]string
}

func (b *batchTmux) CapturePanes(_ context.Context, paneIDs []string, _ int) (map[string]string, error) {
	b.batchCalls++
	b.batched = append(b.batched, append([]string(nil), paneIDs...))
	out := make(map[string]string, len(paneIDs))
	for _, id := range paneIDs {
		if b.batchOmit[id] {
			continue
		}
		out[id] = b.captures[id]
	}
	return out, b.batchErr
}

// hookedWorking makes a hooked Claude session (not Layer 3 eligible) working.
func hookedWorking(t *testing.T, m *Machine, live []LiveSessionInfo, i int) {
	t.Helper()
	_ = m.HandleHook(context.Background(), &provider.HookSignal{
		AgentType: "claude", AVSessionID: live[i].AVSessionID, TmuxSessionID: live[i].TmuxSessionID, EventName: "pre_invocation",
	})
	if st := m.GetNodeState(live[i].NodeKey, live[i].TmuxSessionID, live[i].AVSessionID, "claude").State; st != StateWorking {
		t.Fatalf("setup: %s is %s, want working", live[i].TmuxSessionID, st)
	}
}

// R3-M-24: a working session used to be captured on every 2 s tick even when its pane
// had not printed anything (a hooked agent waiting on a long tool call). The pane
// cannot have changed while #{window_activity} stands still, so the last capture is
// reused: Layer 2's silence + approval prompt rule still fires on it.
func TestR3M24_QuietWorkingSessionReusesTheLastCapture(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ft := &fakeTmux{captures: map[string]string{"%1": "● Bash(make test)\n  ⎿  Running…"}}
	live := []LiveSessionInfo{{
		NodeKey: "av:c1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentPaneID: "%1",
		ActivityAt: 1000, AgentType: "claude", AVSessionID: "c1",
	}}
	m.SyncLiveSessions(live)
	hookedWorking(t, m, live, 0)
	ctx := context.Background()

	tick := func() {
		now = now.Add(2 * time.Second)
		m.PollTick(ctx, ft, live)
	}
	tick() // first capture: baseline
	if ft.calls != 1 {
		t.Fatalf("baseline capture calls = %d, want 1", ft.calls)
	}
	for i := 0; i < 10; i++ {
		tick()
	}
	if ft.calls != 1 {
		t.Fatalf("quiet working pane captured %d times over 11 ticks, want 1 (activity never moved)", ft.calls)
	}
	if st := m.GetNodeState("av:c1", "$1", "c1", "claude").State; st != StateWorking {
		t.Fatalf("hooked quiet session left working: %s", st)
	}

	// Output moves the activity time: captured again.
	ft.captures["%1"] = "● Bash(rm -rf build)\n Do you want to proceed?\n ❯ 1. Yes\n   2. No"
	live[0].ActivityAt++
	tick()
	if ft.calls != 2 {
		t.Fatalf("capture calls after output = %d, want 2", ft.calls)
	}
	// Layer 2 (8 s of silence + approval prompt) works off the reused capture.
	for i := 0; i < 5; i++ {
		tick()
	}
	if got := m.GetNodeState("av:c1", "$1", "c1", "claude"); got.State != StateWaitingInput || got.Detail != "Do you want to proceed?" {
		t.Fatalf("silent approval prompt left %+v, want waiting_input", got)
	}
	if ft.calls != 2 {
		t.Fatalf("capture calls = %d, want 2 (silence must not trigger new captures)", ft.calls)
	}
}

// R3-M-24: tmux activity times are whole seconds, so output printed later in the same
// second as a capture leaves #{window_activity} unchanged. Such a pane is captured once
// more on the next tick; only then is the capture known to be current.
func TestR3M24_OutputInTheCaptureSecondIsRecaptured(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ft := &fakeTmux{captures: map[string]string{"%1": "a"}}
	live := []LiveSessionInfo{{
		NodeKey: "av:c1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentPaneID: "%1",
		ActivityAt: now.Unix(), AgentType: "claude", AVSessionID: "c1",
	}}
	m.SyncLiveSessions(live)
	hookedWorking(t, m, live, 0)
	ctx := context.Background()

	m.PollTick(ctx, ft, live) // capture taken in the activity's second
	now = now.Add(2 * time.Second)
	ft.captures["%1"] = "b" // printed after that capture, same second
	m.PollTick(ctx, ft, live)
	if ft.calls != 2 {
		t.Fatalf("capture calls = %d, want 2", ft.calls)
	}
	now = now.Add(2 * time.Second)
	m.PollTick(ctx, ft, live)
	if ft.calls != 2 {
		t.Fatalf("capture calls = %d, want still 2 once a capture postdates the activity", ft.calls)
	}
}

// R3-M-24: the captures of one tick go to tmux in a single invocation when the client
// supports it; panes the batch did not return are captured one by one.
func TestR3M24_CapturesOfOneTickAreBatched(t *testing.T) {
	now := time.Unix(1700000000, 0)
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	bt := &batchTmux{fakeTmux: fakeTmux{captures: map[string]string{"%1": "one", "%2": "two", "%3": "three"}}}
	var live []LiveSessionInfo
	for i, id := range []string{"1", "2", "3"} {
		live = append(live, LiveSessionInfo{
			NodeKey: "av:c" + id, TmuxSessionID: "$" + id, TmuxCreatedAt: 1, AgentPaneID: "%" + id,
			ActivityAt: 1000, AgentType: "claude", AVSessionID: "c" + id,
		})
		_ = i
	}
	m.SyncLiveSessions(live)
	for i := range live {
		hookedWorking(t, m, live, i)
	}
	ctx := context.Background()

	m.PollTick(ctx, bt, live)
	if bt.batchCalls != 1 || bt.calls != 0 {
		t.Fatalf("batch calls = %d, single calls = %d; want 1 and 0", bt.batchCalls, bt.calls)
	}
	got := append([]string(nil), bt.batched[0]...)
	sort.Strings(got)
	if len(got) != 3 || got[0] != "%1" || got[2] != "%3" {
		t.Fatalf("batched panes = %v", got)
	}

	// tmux aborts a command list at the first pane that vanished: the rest are
	// captured individually.
	bt.batchErr = errors.New("tmux: exit status 1 (can't find pane: %2)")
	bt.batchOmit = map[string]bool{"%2": true, "%3": true}
	bt.captures["%3"] = "three, more"
	for i := range live {
		live[i].ActivityAt++
	}
	now = now.Add(2 * time.Second)
	m.PollTick(ctx, bt, live)
	if bt.batchCalls != 2 || bt.calls != 2 {
		t.Fatalf("after a partial batch: batch calls = %d, single calls = %d; want 2 and 2", bt.batchCalls, bt.calls)
	}
}
