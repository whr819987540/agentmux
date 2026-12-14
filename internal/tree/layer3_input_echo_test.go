package tree

import (
	"context"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// End to end (tmux listing -> live snapshot -> poller): a hook-less agent's TUI redrawing in
// answer to client input (the user scrolling its transcript: session_activity and
// window_activity move together) is not a turn, and the session stays read after the user
// leaves. Output well after the last input still is.
func TestLayer3ClientInputEchoEndToEnd(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700095000, 0).UTC()
	sm := state.NewMachine(nil)
	sm.SetNowFunc(func() time.Time { return now })

	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$5", Name: "agent", CreatedAt: 500, ActivityAt: 5000}},
		panes: []tmux.Pane{{
			SessionID: "$5", WindowID: "@5", WindowActive: true, PaneID: "%5", PaneActive: true,
			Command: "node", PID: 55, CWD: "/tmp", Width: 120, Height: 40, WindowActivity: 5000,
		}},
	}
	ct := &captureTmux{mockTmux: tm, captures: map[string]string{"%5": "> answer\n> "}}
	b := NewBuilder(tm, nil, nil, nil, &config.ProjectRegistry{}, sm)

	tick := func(d time.Duration) state.SessionState {
		t.Helper()
		now = now.Add(d)
		live, err := b.ScanLiveSessions(ctx)
		if err != nil || len(live) != 1 {
			t.Fatalf("ScanLiveSessions = %+v, %v", live, err)
		}
		sm.PollTick(ctx, ct, live)
		return sm.GetNodeState(live[0].NodeKey, "$5", "", live[0].AgentType)
	}
	pane := &tm.panes[0]

	tick(0)
	pane.WindowActivity = 5002 // baseline capture
	tick(2 * time.Second)

	// The user scrolls up: wheel input and the redraw land in the same second.
	tm.sessions[0].ActivityAt = 5010
	pane.WindowActivity = 5010
	ct.captures["%5"] = "> question\n> answer (scrolled)"
	if got := tick(8 * time.Second); got.State != state.StateOther || got.UnreadDone {
		t.Fatalf("scroll redraw read as activity: %+v", got)
	}
	if got := tick(6 * time.Second); got.State != state.StateOther || got.UnreadDone || sm.UnreadCount() != 0 {
		t.Fatalf("scroll redraw left %+v (unread count %d), want other and read", got, sm.UnreadCount())
	}

	// The agent prints on its own, long after the last input.
	pane.WindowActivity = 5020
	ct.captures["%5"] = "working: step 1"
	if got := tick(2 * time.Second); got.State != state.StateWorking {
		t.Fatalf("pane output long after the last input left %+v, want working", got)
	}
	if got := tick(6 * time.Second); got.State != state.StateDone || !got.UnreadDone {
		t.Fatalf("quiet agent left %+v, want done + unread", got)
	}
}
