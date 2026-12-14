package state

import (
	"context"
	"testing"
	"time"
)

// Idle TUIs (agy in particular) redraw a few bytes every couple of seconds, which moves the
// window's #{window_activity} without changing the screen. An activity-only capture feeds
// nothing but Layer 3, so sessions that are not Layer 3 eligible must not be captured on
// every activity bump; working sessions and bell rising edges still are.
func TestPollTickSkipsActivityOnlyCaptureForNonLayer3Sessions(t *testing.T) {
	now := time.Unix(1700060000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	ft := &fakeTmux{captures: map[string]string{"%1": "agy idle", "%2": "$ ", "%3": "❯ "}}
	live := []LiveSessionInfo{
		{NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentPaneID: "%1", ActivityAt: 100, AgentType: "agy"},
		{NodeKey: "tmux:$2:2", TmuxSessionID: "$2", TmuxCreatedAt: 2, AgentPaneID: "%2", ActivityAt: 100, AgentType: "shell"},
		{NodeKey: "tmux:$3:3", TmuxSessionID: "$3", TmuxCreatedAt: 3, AgentPaneID: "%3", ActivityAt: 100, AgentType: "claude"},
	}
	m.SyncLiveSessions(live)
	m.PollTick(ctx, ft, live)
	ft.calls = 0

	// Ten ticks of idle redraws on every pane: only the Layer 3 eligible claude is captured.
	for i := 0; i < 10; i++ {
		now = now.Add(2 * time.Second)
		for j := range live {
			live[j].ActivityAt++
		}
		m.PollTick(ctx, ft, live)
	}
	if ft.calls != 10 {
		t.Fatalf("capture-pane calls = %d, want 10 (claude only; idle agy/shell redraws must not be captured)", ft.calls)
	}
	m.mu.RLock()
	agy := m.byTmux["$1"]
	if agy.tmuxActivityAt != live[0].ActivityAt {
		t.Errorf("agy tmuxActivityAt = %d, want it to follow ActivityAt %d", agy.tmuxActivityAt, live[0].ActivityAt)
	}
	if agy.lastCaptureSum != "" {
		t.Errorf("agy capture baseline must be dropped while not captured, got %q", agy.lastCaptureSum)
	}
	m.mu.RUnlock()
	if got := m.GetNodeState("tmux:$1:1", "$1", "", "agy"); got.State == StateWorking {
		t.Fatalf("idle agy redraws moved state to %+v", got)
	}

	// A working agy is captured every tick, even without activity changes.
	m.mu.Lock()
	m.applyTransitionLocked(m.byTmux["$1"], StateWorking, "", false, false)
	m.mu.Unlock()
	ft.calls = 0
	now = now.Add(2 * time.Second)
	m.PollTick(ctx, ft, live)
	if ft.calls != 1 {
		t.Fatalf("working agy: capture-pane calls = %d, want 1", ft.calls)
	}
	// First capture after the dropped baseline is a fresh baseline, not output.
	m.mu.RLock()
	if m.byTmux["$1"].lastCaptureSum == "" {
		t.Error("working agy capture must establish a new baseline")
	}
	m.mu.RUnlock()

	// A bell rising edge on an idle shell is still captured.
	m.mu.Lock()
	m.applyTransitionLocked(m.byTmux["$1"], StateIdle, "", false, false)
	m.mu.Unlock()
	ft.calls = 0
	live[1].BellFlag = true
	now = now.Add(2 * time.Second)
	m.PollTick(ctx, ft, live)
	if ft.calls != 1 {
		t.Fatalf("bell rising edge: capture-pane calls = %d, want 1", ft.calls)
	}
}

// A session whose Layer 3 eligibility starts later (e.g. the pane's agent changes) must not
// read the content printed while it was skipped as fresh activity.
func TestPollTickSkippedSessionRebaselinesWhenBecomingLayer3(t *testing.T) {
	now := time.Unix(1700070000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	ft := &fakeTmux{captures: map[string]string{"%9": "agy screen"}}
	live := []LiveSessionInfo{{NodeKey: "tmux:$9:9", TmuxSessionID: "$9", TmuxCreatedAt: 9, AgentPaneID: "%9", ActivityAt: 10, AgentType: "agy"}}
	m.SyncLiveSessions(live)
	now = now.Add(2 * time.Second)
	live[0].ActivityAt++
	m.PollTick(ctx, ft, live)

	// The pane now runs a hook-less claude printing different content.
	live[0].AgentType = "claude"
	m.SyncLiveSessions(live)
	ft.captures["%9"] = "● claude output"
	now = now.Add(2 * time.Second)
	live[0].ActivityAt++
	m.PollTick(ctx, ft, live)
	if got := m.GetNodeState("tmux:$9:9", "$9", "", "claude"); got.State == StateWorking {
		t.Fatalf("first Layer 3 capture after skipped ticks must be a baseline, got %+v", got)
	}

	// Real output after the baseline is detected.
	ft.captures["%9"] = "● claude editing"
	now = now.Add(2 * time.Second)
	live[0].ActivityAt++
	m.PollTick(ctx, ft, live)
	if got := m.GetNodeState("tmux:$9:9", "$9", "", "claude"); got.State != StateWorking {
		t.Fatalf("Layer 3 output after baseline: state %+v, want working", got)
	}
}
