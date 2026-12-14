package tree

import (
	"context"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// captureTmux serves list-sessions / list-panes from mockTmux and capture-pane from captures.
type captureTmux struct {
	*mockTmux
	captures map[string]string
}

func (c *captureTmux) CapturePane(_ context.Context, paneID string, _ int) (string, error) {
	return c.captures[paneID], nil
}

// R2-M-11: the live session's activity time is #{window_activity} of the window holding the
// agent pane, not #{session_activity} (client key input / attach only) nor another window's.
func TestR2M11_LiveActivityIsAgentWindowActivity(t *testing.T) {
	ctx := context.Background()
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "work", CreatedAt: 100, ActivityAt: 1000},
			{ID: "$2", Name: "old-tmux", CreatedAt: 200, ActivityAt: 2000},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "node", PID: 11, CWD: "/tmp", WindowActivity: 1050},
			{SessionID: "$1", WindowID: "@2", WindowActive: false, PaneID: "%2", PaneActive: true, Command: "node", PID: 12, CWD: "/tmp", WindowActivity: 1090},
			// A tmux that does not report window_activity: fall back to session_activity.
			{SessionID: "$2", WindowID: "@3", WindowActive: true, PaneID: "%3", PaneActive: true, Command: "zsh", PID: 13, CWD: "/tmp"},
		},
	}
	b := NewBuilder(tm, nil, nil, nil, &config.ProjectRegistry{}, nil)
	live, err := b.ScanLiveSessions(ctx)
	if err != nil || len(live) != 2 {
		t.Fatalf("ScanLiveSessions = %+v, %v", live, err)
	}
	for _, info := range live {
		switch info.TmuxSessionID {
		case "$1":
			if info.AgentPaneID != "%1" || info.ActivityAt != 1050 {
				t.Fatalf("$1 = pane %s activity %d, want pane %%1 with its window's activity 1050", info.AgentPaneID, info.ActivityAt)
			}
			if info.InputAt != 1000 {
				t.Fatalf("$1 input = %d, want session_activity 1000", info.InputAt)
			}
		case "$2":
			if info.ActivityAt != 2000 {
				t.Fatalf("$2 activity = %d, want session_activity fallback 2000", info.ActivityAt)
			}
			if info.InputAt != 0 {
				t.Fatalf("$2 input = %d, want 0 when activity already is session_activity", info.InputAt)
			}
		}
	}
}

// R2-M-11 end to end (tmux listing -> live snapshot -> poller): a hook-less agent whose pane
// prints while nobody types through a tmux client (session_activity frozen) goes working, then
// done + unread; a redraw right after a resize (attach of a differently sized client) still
// does not count (R2-M-07).
func TestR2M11_PaneOutputWithoutKeypressDetectedEndToEnd(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700090000, 0).UTC()
	sm := state.NewMachine(nil)
	sm.SetNowFunc(func() time.Time { return now })

	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$4", Name: "agent", CreatedAt: 400, ActivityAt: 4000}},
		panes: []tmux.Pane{{
			SessionID: "$4", WindowID: "@4", WindowActive: true, PaneID: "%4", PaneActive: true,
			Command: "node", PID: 44, CWD: "/tmp", Width: 120, Height: 40, WindowActivity: 4000,
		}},
	}
	ct := &captureTmux{mockTmux: tm, captures: map[string]string{"%4": "> "}}
	b := NewBuilder(tm, nil, nil, nil, &config.ProjectRegistry{}, sm)

	tick := func(d time.Duration) state.SessionState {
		t.Helper()
		now = now.Add(d)
		live, err := b.ScanLiveSessions(ctx)
		if err != nil || len(live) != 1 {
			t.Fatalf("ScanLiveSessions = %+v, %v", live, err)
		}
		sm.PollTick(ctx, ct, live)
		return sm.GetNodeState(live[0].NodeKey, "$4", "", live[0].AgentType)
	}
	pane := &tm.panes[0]

	if got := tick(0); got.State != state.StateOther {
		t.Fatalf("initial state = %+v, want other", got)
	}
	pane.WindowActivity = 4002 // baseline capture
	tick(2 * time.Second)

	// A client attaches at another size: session_activity moves, the pane is resized and the
	// TUI redraws (window_activity moves, content changes). Not activity.
	tm.sessions[0].ActivityAt = 4004
	pane.Width, pane.Height = 160, 48
	pane.WindowActivity = 4004
	ct.captures["%4"] = ">  (redrawn at 160 columns)"
	if got := tick(2 * time.Second); got.State != state.StateOther || got.UnreadDone {
		t.Fatalf("attach + resize redraw read as activity: %+v", got)
	}
	if got := tick(6 * time.Second); got.State != state.StateOther || got.UnreadDone {
		t.Fatalf("attach + resize redraw left %+v, want other and read", got)
	}

	// The agent starts working on its own: only its window's activity and pane content move.
	pane.WindowActivity = 4014
	ct.captures["%4"] = "working: step 1"
	if got := tick(2 * time.Second); got.State != state.StateWorking {
		t.Fatalf("pane output without a keypress left %+v, want working", got)
	}
	pane.WindowActivity = 4016
	ct.captures["%4"] = "working: step 2"
	if got := tick(2 * time.Second); got.State != state.StateWorking {
		t.Fatalf("ongoing pane output left %+v, want working", got)
	}
	if tm.sessions[0].ActivityAt != 4004 {
		t.Fatal("test must not move session_activity while the agent works")
	}

	// Output stops and nobody looks: done + unread.
	if got := tick(6 * time.Second); got.State != state.StateDone || !got.UnreadDone {
		t.Fatalf("quiet agent left %+v, want done + unread", got)
	}
}
