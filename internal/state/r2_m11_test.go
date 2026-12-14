package state

import (
	"context"
	"testing"
	"time"
)

// R2-M-11: LiveSessionInfo.ActivityAt is the agent window's #{window_activity}, which tmux
// moves on pane output even when nobody typed through a tmux client (agent spawned with an
// initial prompt, input sent with send-keys, agent resuming on its own). Such output alone
// must take an idle hook-less agent to working, and its end to done + unread.
func TestR2M11_Layer3DetectsAgentOutputWithoutKeypress(t *testing.T) {
	now := time.Unix(1700050000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	ft := &fakeTmux{captures: map[string]string{"%7": "❯ "}}
	live := []LiveSessionInfo{{
		NodeKey: "tmux:$70:100", TmuxSessionID: "$70", TmuxCreatedAt: 100,
		AgentPaneID: "%7", AgentPaneWidth: 120, AgentPaneHeight: 40,
		ActivityAt: 1000, AgentType: "claude",
	}}
	m.SyncLiveSessions(live)
	state := func() SessionState { return m.GetNodeState("tmux:$70:100", "$70", "", "claude") }

	// Unchanged window activity: nothing to capture for an idle agent.
	m.PollTick(ctx, ft, live)
	if ft.calls != 0 {
		t.Fatalf("idle agent with unchanged window activity was captured %d times", ft.calls)
	}

	// Baseline capture, then the agent starts printing on its own: no HandlePTYInput, no
	// client key input, only the agent window's activity time and pane content move.
	now = now.Add(2 * time.Second)
	live = bumpPaneActivity(ctx, m, ft, live, 0, "❯ ")
	now = now.Add(2 * time.Second)
	live = bumpPaneActivity(ctx, m, ft, live, 0, "● Reading machine.go")
	if got := state(); got.State != StateWorking || got.UnreadDone {
		t.Fatalf("agent output without a keypress left claude %+v, want working", got)
	}

	// Output keeps flowing: still working.
	now = now.Add(2 * time.Second)
	live = bumpPaneActivity(ctx, m, ft, live, 0, "● Editing machine.go")
	if got := state(); got.State != StateWorking {
		t.Fatalf("ongoing agent output left claude %+v, want working", got)
	}

	// Output stops, nobody looks at the session: done + unread.
	now = now.Add(6 * time.Second)
	m.PollTick(ctx, ft, live)
	if got := state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("quiet agent after output left claude %+v, want done + unread", got)
	}
}

// R2-M-11: a different pane becoming the agent pane (often in another window, with its own
// window activity time) is a new capture baseline, not activity of the old pane.
func TestR2M11_AgentPaneSwitchResetsCaptureBaseline(t *testing.T) {
	now := time.Unix(1700060000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	ft := &fakeTmux{captures: map[string]string{"%1": "$ make test", "%2": "$ tail -f server.log"}}
	live := []LiveSessionInfo{{
		NodeKey: "tmux:$5:5", TmuxSessionID: "$5", TmuxCreatedAt: 5,
		AgentPaneID: "%1", AgentPaneWidth: 80, AgentPaneHeight: 24,
		ActivityAt: 100, AgentType: "other",
	}}
	m.SyncLiveSessions(live)
	state := func() SessionState { return m.GetNodeState("tmux:$5:5", "$5", "", "other") }

	live = bumpPaneActivity(ctx, m, ft, live, 0, "$ make test") // baseline of %1

	// The user switches to window 2: its pane (same size, as windows of one session usually
	// are, so the resize guard does not apply) is selected, with its own activity time and
	// content.
	now = now.Add(2 * time.Second)
	live[0].AgentPaneID = "%2"
	live[0].ActivityAt = 140
	m.PollTick(ctx, ft, live)
	if got := state(); got.State != StateOther {
		t.Fatalf("agent pane switch read as activity: %+v", got)
	}

	// Real output of the new pane is detected right away.
	now = now.Add(2 * time.Second)
	bumpPaneActivity(ctx, m, ft, live, 0, "$ tail -f server.log\nGET /healthz 200")
	if got := state(); got.State != StateWorking {
		t.Fatalf("output of the new agent pane left %+v, want working", got)
	}
}

// R2-M-11: a collapsed session is not captured; output printed while collapsed moves its
// window activity, and restoring it must not read that backlog as fresh activity.
func TestR2M11_RestoredCollapsedSessionRebaselines(t *testing.T) {
	now := time.Unix(1700070000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	ft := &fakeTmux{captures: map[string]string{"%3": "❯ "}}
	live := []LiveSessionInfo{{
		NodeKey: "tmux:$9:9", TmuxSessionID: "$9", TmuxCreatedAt: 9,
		AgentPaneID: "%3", AgentPaneWidth: 120, AgentPaneHeight: 40,
		ActivityAt: 500, AgentType: "claude",
	}}
	m.SyncLiveSessions(live)
	state := func() SessionState { return m.GetNodeState("tmux:$9:9", "$9", "", "claude") }

	live = bumpPaneActivity(ctx, m, ft, live, 0, "❯ ") // baseline

	// Collapsed: the pane prints, nothing is captured.
	live[0].Hidden = true
	for i := 0; i < 3; i++ {
		now = now.Add(2 * time.Second)
		live = bumpPaneActivity(ctx, m, ft, live, 0, "old output "+string(rune('a'+i)))
	}

	// Restored: the first capture is a new baseline.
	now = now.Add(2 * time.Second)
	live[0].Hidden = false
	m.PollTick(ctx, ft, live)
	if got := state(); got.State != StateIdle || got.UnreadDone {
		t.Fatalf("restoring a collapsed session read its backlog as activity: %+v", got)
	}

	now = now.Add(2 * time.Second)
	bumpPaneActivity(ctx, m, ft, live, 0, "● new turn")
	if got := state(); got.State != StateWorking {
		t.Fatalf("output after restore left claude %+v, want working", got)
	}
}

// switchingCaptureTmux applies a concurrent snapshot (switching the agent pane) while the
// poller's capture-pane runs.
type switchingCaptureTmux struct {
	fakeTmux
	onCapture func()
}

func (s *switchingCaptureTmux) CapturePane(ctx context.Context, paneID string, lines int) (string, error) {
	if fn := s.onCapture; fn != nil {
		s.onCapture = nil
		fn()
	}
	return s.fakeTmux.CapturePane(ctx, paneID, lines)
}

// R2-M-11: a capture of the old agent pane that lands after a concurrent sync switched the
// agent pane must not become the new pane's baseline.
func TestR2M11_StaleCaptureOfOldAgentPaneIgnored(t *testing.T) {
	now := time.Unix(1700080000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	st := &switchingCaptureTmux{fakeTmux: fakeTmux{captures: map[string]string{"%1": "pane one", "%2": "pane two"}}}
	live := []LiveSessionInfo{{
		NodeKey: "tmux:$6:6", TmuxSessionID: "$6", TmuxCreatedAt: 6,
		AgentPaneID: "%1", AgentPaneWidth: 80, AgentPaneHeight: 24,
		ActivityAt: 10, AgentType: "other",
	}}
	m.SyncLiveSessions(live)
	state := func() SessionState { return m.GetNodeState("tmux:$6:6", "$6", "", "other") }

	switched := append([]LiveSessionInfo(nil), live...)
	switched[0].AgentPaneID = "%2"
	switched[0].ActivityAt = 30
	st.onCapture = func() { m.SyncLiveSessions(switched) }

	// The tick captures %1 while a Build applies the switch to %2.
	live[0].ActivityAt = 11
	m.PollTick(ctx, st, live)

	// Next tick: %2 shows its (unchanged) content for the first time.
	now = now.Add(2 * time.Second)
	m.PollTick(ctx, st, switched)
	if got := state(); got.State != StateOther {
		t.Fatalf("stale capture of the old agent pane read as activity of the new one: %+v", got)
	}
}
