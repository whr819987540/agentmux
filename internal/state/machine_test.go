package state

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

type fakeTmux struct {
	captures map[string]string
	calls    int
}

func (f *fakeTmux) ListSessions(context.Context) ([]tmux.Session, error) { return nil, nil }
func (f *fakeTmux) ListPanes(context.Context) ([]tmux.Pane, error)       { return nil, nil }
func (f *fakeTmux) NewSession(context.Context, tmux.NewSessionOpts) (tmux.Session, error) {
	return tmux.Session{}, nil
}
func (f *fakeTmux) RenameSession(context.Context, string, string) error     { return nil }
func (f *fakeTmux) KillSession(context.Context, string) error               { return nil }
func (f *fakeTmux) SendKeysLiteral(context.Context, string, string) error   { return nil }
func (f *fakeTmux) SendKeys(context.Context, string, ...string) error       { return nil }
func (f *fakeTmux) SetOption(context.Context, string, string, string) error { return nil }
func (f *fakeTmux) Bin() string                                             { return "tmux" }
func (f *fakeTmux) Socket() string                                          { return "" }
func (f *fakeTmux) CapturePane(_ context.Context, paneID string, _ int) (string, error) {
	f.calls++
	return f.captures[paneID], nil
}

func TestAliasUpgradePreservesStateAndFocus(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	m := NewMachine(st)
	ctx := context.Background()

	// 1. Live session starts with only tmux ID
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "tmux:$117:1000",
		TmuxSessionID: "$117",
		TmuxCreatedAt: 1000,
		AgentType:     "agy",
		ProfileID:     "agy",
		Title:         "session-1",
	}})

	// User focuses via tmux key before cid is known
	m.SetFocus(ctx, "client-1", "tmux:$117:1000", "$117")

	// 2. Hook arrives with av_session_id (before tree refresh attaches avID to tmux)
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		RawCID:      "cid-1",
		AVSessionID: "antigravity-cli:cid-1",
		ProfileID:   "agy",
		EventName:   "pre_invocation",
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Tree refresh discovers av_session_id on $117 -> node_key upgrades to av:...
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:cid-1",
		TmuxSessionID: "$117",
		TmuxCreatedAt: 1000,
		AVSessionID:   "antigravity-cli:cid-1",
		AgentType:     "agy",
		ProfileID:     "agy",
		Title:         "session-1",
	}})

	got := m.GetNodeState("av:antigravity-cli:cid-1", "$117", "antigravity-cli:cid-1", "agy")
	if got.State != StateWorking {
		t.Fatalf("expected StateWorking after alias merge, got %+v", got)
	}

	// 4. Stop hook arrives while client-1 is focused -> should go directly to idle (not done)
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:cid-1",
		EventName:   "stop",
	}); err != nil {
		t.Fatal(err)
	}
	gotAfterStop := m.GetNodeState("av:antigravity-cli:cid-1", "$117", "antigravity-cli:cid-1", "agy")
	if gotAfterStop.State != StateIdle || gotAfterStop.UnreadDone {
		t.Fatalf("expected focused stop -> idle (unread_done=false), got %+v", gotAfterStop)
	}
}

func TestHookFlowFocusClearsDoneNotWaitingAndJumpPriority(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()

	_, subCh, cancel := m.Subscribe()
	defer cancel()

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:a",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:a",
			AgentType:     "agy",
		},
		{
			NodeKey:       "av:antigravity-cli:b",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:b",
			AgentType:     "agy",
		},
	})

	// Session A -> waiting_input via PreToolUse ask_question
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:a",
		EventName:   "pre_tool",
		ToolName:    "ask_question",
		WaitingHint: true,
		Detail:      "Confirm migration?",
	})

	// Session B -> done via unfocused Stop
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:b",
		EventName:   "stop",
	})

	if m.UnreadCount() != 2 {
		t.Fatalf("UnreadCount = %d, want 2", m.UnreadCount())
	}

	// JumpNext prioritizes waiting_input over done
	jump := m.JumpNext()
	if jump == nil || jump.NodeKey != "av:antigravity-cli:a" || jump.State != StateWaitingInput {
		t.Fatalf("JumpNext = %+v, want session A (waiting_input)", jump)
	}

	// Focusing A does NOT clear waiting_input!
	unread, st := m.SetFocus(ctx, "web-1", "av:antigravity-cli:a", "$1")
	if st != StateWaitingInput || unread != 2 {
		t.Fatalf("focus on waiting_input got (unread=%d, state=%q), want (2, waiting_input)", unread, st)
	}

	// Focusing B DOES clear done -> idle
	unread, st = m.SetFocus(ctx, "web-1", "av:antigravity-cli:b", "$2")
	if st != StateIdle || unread != 1 {
		t.Fatalf("focus on done got (unread=%d, state=%q), want (1, idle)", unread, st)
	}

	// Sending Enter on A's PTY transitions waiting_input -> working
	m.HandlePTYInput("$1", []byte("y\r"))
	stA := m.GetNodeState("av:antigravity-cli:a", "$1", "antigravity-cli:a", "agy")
	if stA.State != StateWorking {
		t.Fatalf("expected waiting_input -> working after Enter, got %+v", stA)
	}

	// Verify SSE events emitted
	var sawWaiting, sawDone bool
	for i := 0; i < 6; i++ {
		select {
		case evt := <-subCh:
			if p, ok := evt.Data.(StateChangedPayload); ok {
				if p.State == StateWaitingInput && p.ShouldNotify {
					sawWaiting = true
				}
				if p.State == StateDone && p.ShouldNotify {
					sawDone = true
				}
			}
		default:
		}
	}
	if !sawWaiting || !sawDone {
		t.Errorf("missing SSE events: sawWaiting=%v sawDone=%v", sawWaiting, sawDone)
	}
}

// bumpPaneActivity simulates the agent pane's own content changing before the next poll tick,
// the only signal Layer 3 treats as activity. The first change after start only sets the
// capture baseline.
func bumpPaneActivity(ctx context.Context, m *Machine, ft *fakeTmux, live []LiveSessionInfo, idx int, content string) []LiveSessionInfo {
	next := append([]LiveSessionInfo(nil), live...)
	next[idx].ActivityAt++
	ft.captures[next[idx].AgentPaneID] = content
	m.PollTick(ctx, ft, next)
	return next
}

// Opening a terminal resizes the agent pane to the new client's size, and a full-screen TUI such
// as Claude Code re-renders at the new width. That redraw must not read as the agent working (it
// used to end as done + unread once the user switched to another terminal).
func TestLayer3IgnoresRedrawAfterPaneResize(t *testing.T) {
	now := time.Unix(1700040000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	ft := &fakeTmux{captures: map[string]string{"%4": "──────\n❯ Try \"write a test\"\n──────"}}
	live := []LiveSessionInfo{{
		NodeKey:         "tmux:$40:100",
		TmuxSessionID:   "$40",
		TmuxCreatedAt:   100,
		AgentPaneID:     "%4",
		AgentPaneWidth:  162,
		AgentPaneHeight: 47,
		ActivityAt:      1000,
		AgentType:       "claude",
	}}
	m.SyncLiveSessions(live)
	state := func() SessionState { return m.GetNodeState("tmux:$40:100", "$40", "", "claude") }

	// Baseline capture.
	live = bumpPaneActivity(ctx, m, ft, live, 0, "──────\n❯ Try \"write a test\"\n──────")

	// The pane is resized and the TUI re-renders at the new width: still idle.
	now = now.Add(2 * time.Second)
	live[0].AgentPaneWidth, live[0].AgentPaneHeight = 120, 40
	live = bumpPaneActivity(ctx, m, ft, live, 0, "────\n❯ Try \"write a test\"\n────")
	if got := state(); got.State != StateIdle {
		t.Fatalf("resize redraw turned idle claude into %+v", got)
	}
	// A late re-render on the next tick is still part of the resize.
	now = now.Add(2 * time.Second)
	live = bumpPaneActivity(ctx, m, ft, live, 0, "────\n❯ Try \"write a test\"\n────\n")
	if got := state(); got.State != StateIdle {
		t.Fatalf("late resize redraw turned idle claude into %+v", got)
	}

	// The user switches away: nothing may end up unread.
	now = now.Add(6 * time.Second)
	m.PollTick(ctx, ft, live)
	if got := state(); got.State != StateIdle || got.UnreadDone || m.UnreadCount() != 0 {
		t.Fatalf("resize redraw left claude %+v (unread count %d), want idle and read", got, m.UnreadCount())
	}

	// Real pane activity after the grace window is still detected.
	live = bumpPaneActivity(ctx, m, ft, live, 0, "● Reading projection.go")
	if got := state(); got.State != StateWorking {
		t.Fatalf("expected working on real pane activity after resize grace, got %+v", got)
	}
}

func TestLayer2AndLayer3PollerDetection(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })

	ft := &fakeTmux{
		captures: map[string]string{
			"%1": "Running command...\nAllow once? [y/n]",
			"%2": "Streaming output line 1",
		},
	}

	ctx := context.Background()
	live := []LiveSessionInfo{
		{
			NodeKey:       "tmux:$10:100",
			TmuxSessionID: "$10",
			TmuxCreatedAt: 100,
			AgentPaneID:   "%1",
			ActivityAt:    1000,
			AgentType:     "agy",
		},
		{
			NodeKey:       "tmux:$20:100",
			TmuxSessionID: "$20",
			TmuxCreatedAt: 100,
			AgentPaneID:   "%2",
			ActivityAt:    1000,
			AgentType:     "claude",
		},
	}
	m.SyncLiveSessions(live)

	// Layer 2: window_bell_flag on idle AGY -> waiting_input
	liveBell := append([]LiveSessionInfo(nil), live...)
	liveBell[0].BellFlag = true
	m.PollTick(ctx, ft, liveBell)
	if got := m.GetNodeState("tmux:$10:100", "$10", "", "agy"); got.State != StateWaitingInput {
		t.Fatalf("expected waiting_input on bell flag, got %+v", got)
	}

	// Reset $10 to working, advance clock 9s -> 8s silence + approval prompt -> waiting_input
	m.HandlePTYInput("$10", []byte("\r"))
	now = now.Add(9 * time.Second)
	m.PollTick(ctx, ft, live)
	if got := m.GetNodeState("tmux:$10:100", "$10", "", "agy"); got.State != StateWaitingInput || !strings.Contains(got.Detail, "[y/n]") {
		t.Fatalf("expected waiting_input from approval prompt silence, got %+v", got)
	}

	// Layer 3: non-hooked claude pane content changes -> working -> 5s quiet -> done
	live = bumpPaneActivity(ctx, m, ft, live, 1, "Streaming output line 2")
	live = bumpPaneActivity(ctx, m, ft, live, 1, "Streaming output line 3")
	if got := m.GetNodeState("tmux:$20:100", "$20", "", "claude"); got.State != StateWorking {
		t.Fatalf("expected claude -> working on pane content change, got %+v", got)
	}

	now = now.Add(6 * time.Second)
	m.PollTick(ctx, ft, live)
	if got := m.GetNodeState("tmux:$20:100", "$20", "", "claude"); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("expected claude -> done after 5s quiet, got %+v", got)
	}
}

func TestDuplicateAVSessionPreservesIndependentStates(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()

	// Primary live session $1 owns av:antigravity-cli:dup; $2 is a duplicate tmux session resuming the same av_session_id.
	live := []LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:dup",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:dup",
			AgentType:     "agy",
		},
		{
			NodeKey:       "tmux:$2:200",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:dup",
			AgentType:     "agy",
		},
	}

	// First sync with only $1, transition $1 to working via hook.
	m.SyncLiveSessions(live[:1])
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:dup",
		EventName:   "pre_invocation",
	}); err != nil {
		t.Fatal(err)
	}
	if got := m.GetNodeState("av:antigravity-cli:dup", "$1", "antigravity-cli:dup", "agy"); got.State != StateWorking {
		t.Fatalf("expected $1 working before duplicate appears, got %+v", got)
	}

	// Second sync introduces duplicate $2 sharing the same AVSessionID.
	// $1 must NOT have its state wiped to idle or its tmuxSessionID overwritten by $2.
	m.SyncLiveSessions(live)
	got1 := m.GetNodeState("av:antigravity-cli:dup", "$1", "antigravity-cli:dup", "agy")
	if got1.State != StateWorking || got1.TmuxSessionID != "$1" {
		t.Fatalf("duplicate session corrupted primary $1 state: %+v", got1)
	}
	got2 := m.GetNodeState("tmux:$2:200", "$2", "antigravity-cli:dup", "agy")
	if got2.TmuxSessionID != "$2" || got2.NodeKey != "tmux:$2:200" {
		t.Fatalf("duplicate $2 record mismatch: %+v", got2)
	}

	// Subsequent sync tick must keep $1 working (must not oscillate/reset on TmuxCreatedAt mismatch).
	m.SyncLiveSessions(live)
	got1After := m.GetNodeState("av:antigravity-cli:dup", "$1", "antigravity-cli:dup", "agy")
	if got1After.State != StateWorking {
		t.Fatalf("primary $1 state reset on subsequent sync: %+v", got1After)
	}
}

func TestNonTmuxHookDoesNotPolluteUnreadOrJumpNext(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "tmux:$1:100",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AgentType:     "agy",
		},
	})

	// External agy invocation outside tmux (e.g. `agy -p "ping"`) fires Stop hook.
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:external-non-tmux",
		EventName:   "stop",
	}); err != nil {
		t.Fatal(err)
	}

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "tmux:$1:100",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AgentType:     "agy",
		},
	})

	if got := m.UnreadCount(); got != 0 {
		t.Fatalf("non-tmux hook inflated UnreadCount() = %d, want 0", got)
	}
	if jump := m.JumpNext(); jump != nil {
		t.Fatalf("non-tmux hook polluted JumpNext() = %+v, want nil", jump)
	}
}

func TestPollTickBroadcastsTreeUpdatedOnTopologyChange(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()
	ft := &fakeTmux{captures: map[string]string{}}

	_, subCh, cancel := m.Subscribe()
	defer cancel()

	drainTreeUpdated := func() []TreeUpdatedPayload {
		var out []TreeUpdatedPayload
		for {
			select {
			case evt := <-subCh:
				if evt.Event == "tree_updated" {
					if p, ok := evt.Data.(TreeUpdatedPayload); ok {
						out = append(out, p)
					}
				}
			default:
				return out
			}
		}
	}

	s1 := LiveSessionInfo{
		NodeKey:         "tmux:$1:100",
		TmuxSessionID:   "$1",
		TmuxCreatedAt:   100,
		TmuxSessionName: "agentmux-1",
		AgentType:       "shell",
		Project:         "agentmux",
		Title:           "agentmux-1",
		ActivityAt:      1000,
	}
	s2 := LiveSessionInfo{
		NodeKey:         "tmux:$2:200",
		TmuxSessionID:   "$2",
		TmuxCreatedAt:   200,
		TmuxSessionName: "agentmux-2",
		AgentType:       "claude",
		ProfileID:       "claude",
		Project:         "agentmux",
		Title:           "⠋ Working...",
		ActivityAt:      1000,
	}

	// 1. First PollTick establishes baseline without emitting tree_updated.
	m.PollTick(ctx, ft, []LiveSessionInfo{s1, s2})
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("first PollTick unexpectedly emitted tree_updated: %+v", evts)
	}

	// 2. ActivityAt and Claude pane spinner title changes must NOT trigger tree_updated.
	s1Busy := s1
	s1Busy.ActivityAt = 1005
	s2Spin := s2
	s2Spin.ActivityAt = 1005
	s2Spin.Title = "⠙ Working..."
	m.PollTick(ctx, ft, []LiveSessionInfo{s1Busy, s2Spin})
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("activity/claude-spinner change unexpectedly emitted tree_updated: %+v", evts)
	}

	// 3. Session $1 exits -> PollTick must emit tree_updated.
	m.PollTick(ctx, ft, []LiveSessionInfo{s2Spin})
	evts := drainTreeUpdated()
	if len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected 1 sessions_changed event on session exit, got %+v", evts)
	}

	// 4. Subsequent identical PollTick emits nothing.
	m.PollTick(ctx, ft, []LiveSessionInfo{s2Spin})
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("repeated PollTick unexpectedly emitted tree_updated: %+v", evts)
	}

	// 5. External session creation emits tree_updated.
	s3 := LiveSessionInfo{
		NodeKey:         "tmux:$3:300",
		TmuxSessionID:   "$3",
		TmuxCreatedAt:   300,
		TmuxSessionName: "agentmux-3",
		AgentType:       "shell",
		Project:         "agentmux",
		Title:           "agentmux-3",
	}
	m.PollTick(ctx, ft, []LiveSessionInfo{s2Spin, s3})
	if evts := drainTreeUpdated(); len(evts) != 1 {
		t.Fatalf("expected 1 tree_updated on external session creation, got %+v", evts)
	}

	// 6. Session upgrades from shell -> agy with AVSessionID -> emits tree_updated.
	s3Upgraded := s3
	s3Upgraded.NodeKey = "av:antigravity-cli:cid-3"
	s3Upgraded.AgentType = "agy"
	s3Upgraded.ProfileID = "agy"
	s3Upgraded.AVSessionID = "antigravity-cli:cid-3"
	s3Upgraded.Title = "Fix sync"
	m.PollTick(ctx, ft, []LiveSessionInfo{s2Spin, s3Upgraded})
	if evts := drainTreeUpdated(); len(evts) != 1 {
		t.Fatalf("expected 1 tree_updated on shell->agy upgrade, got %+v", evts)
	}

	// 7. Direct SyncLiveSessions (e.g. from Builder.Build with duplicate NodeKey normalization)
	// never broadcasts and leaves the poller's baseline alone; NodeKey is not part of the
	// topology, so the following PollTick does NOT emit a spurious tree_updated.
	s3DupNodeKey := s3Upgraded
	s3DupNodeKey.NodeKey = "tmux:$3:300"
	m.SyncLiveSessions([]LiveSessionInfo{s2Spin, s3DupNodeKey})
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("SyncLiveSessions unexpectedly emitted tree_updated: %+v", evts)
	}
	m.PollTick(ctx, ft, []LiveSessionInfo{s2Spin, s3Upgraded})
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("NodeKey-only difference unexpectedly emitted tree_updated: %+v", evts)
	}

	// 8. AgentsView DisplayName change on Claude emits tree_updated, while subsequent
	// spinner Title updates with the same AVDisplayName still do not.
	s2AVRenamed := s2Spin
	s2AVRenamed.AVDisplayName = "Custom AV Title"
	s2AVRenamed.Title = "Custom AV Title"
	m.PollTick(ctx, ft, []LiveSessionInfo{s2AVRenamed, s3Upgraded})
	if evts := drainTreeUpdated(); len(evts) != 1 || evts[0].Reason != "sessions_changed" {
		t.Fatalf("expected 1 sessions_changed on Claude AVDisplayName change, got %+v", evts)
	}
	s2AVStable := s2AVRenamed
	s2AVStable.Title = "⠹ Working..."
	m.PollTick(ctx, ft, []LiveSessionInfo{s2AVStable, s3Upgraded})
	if evts := drainTreeUpdated(); len(evts) != 0 {
		t.Fatalf("Claude Title-only change with unchanged AVDisplayName unexpectedly emitted tree_updated: %+v", evts)
	}
}

func TestClearFocusAndLeaseExpiryAllowDoneNotification(t *testing.T) {
	now := time.Unix(1700001000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	_, subCh, cancel := m.Subscribe()
	defer cancel()

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:c1",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:c1",
			AgentType:     "agy",
		},
	})

	// 1. Focus c1, then clear focus (window blurred/minimized/hidden to tray) -> Stop must emit done + should_notify.
	m.SetFocus(ctx, "desktop-1", "av:antigravity-cli:c1", "$1")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "pre_invocation",
	})
	m.ClearFocus("desktop-1")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "stop",
	})

	got := m.GetNodeState("av:antigravity-cli:c1", "$1", "antigravity-cli:c1", "agy")
	if got.State != StateDone || !got.UnreadDone {
		t.Fatalf("after ClearFocus, stop state = %+v, want done (unread_done=true)", got)
	}

	var sawDoneNotify bool
	for {
		select {
		case evt := <-subCh:
			if p, ok := evt.Data.(StateChangedPayload); ok && p.State == StateDone && p.ShouldNotify {
				sawDoneNotify = true
			}
		default:
			goto checked1
		}
	}
checked1:
	if !sawDoneNotify {
		t.Fatal("expected SSE state_changed with state=done and should_notify=true after ClearFocus")
	}

	// 2. Focusing clears done -> idle; refreshing focus before TTL keeps it active.
	m.SetFocus(ctx, "desktop-1", "av:antigravity-cli:c1", "$1")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "pre_invocation",
	})
	now = now.Add(60 * time.Second)
	m.SetFocus(ctx, "desktop-1", "av:antigravity-cli:c1", "$1")
	now = now.Add(60 * time.Second)
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "stop",
	})
	if st := m.GetNodeState("av:antigravity-cli:c1", "$1", "antigravity-cli:c1", "agy"); st.State != StateIdle {
		t.Fatalf("refreshed foreground focus should still suppress done, got %+v", st)
	}

	// 3. Abandoned client focus expires after focusLeaseTTL -> Stop emits done + should_notify.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "pre_invocation",
	})
	now = now.Add(focusLeaseTTL + time.Second)
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:c1",
		EventName:   "stop",
	})
	if st := m.GetNodeState("av:antigravity-cli:c1", "$1", "antigravity-cli:c1", "agy"); st.State != StateDone || !st.UnreadDone {
		t.Fatalf("expired focus lease should emit done, got %+v", st)
	}
}

func TestDeduplicatesLegacyRuntimeStatesAndConversationSwitch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Seed legacy duplicate rows directly via raw SQLite (simulating pre-fix state.db where
	// the same live tmux session $151 accumulated multiple unread rows across conversations).
	rawRows := []struct {
		key, av, tmux, state string
		unread               int
		updated              string
	}{
		{"av:antigravity-cli:old-done", "antigravity-cli:old-done", "$151", "done", 1, "2026-12-12T06:31:30.262Z"},
		{"av:antigravity-cli:old-wait", "antigravity-cli:old-wait", "$151", "waiting_input", 0, "2026-12-12T14:40:51.367Z"},
		{"av:antigravity-cli:cur-wait", "antigravity-cli:cur-wait", "$151", "waiting_input", 0, "2026-12-12T15:02:41.198Z"},
		{"av:antigravity-cli:dead-tmux", "antigravity-cli:dead-tmux", "$999", "waiting_input", 0, "2026-12-12T15:00:00.000Z"},
	}
	for _, r := range rawRows {
		if _, err := st.DB().ExecContext(ctx,
			`INSERT INTO runtime_states (session_key, av_session_id, tmux_session_id, agent_type, profile_id, state, detail, unread_done, updated_at)
			 VALUES (?, ?, ?, 'agy', 'agy4', ?, '', ?, ?)`,
			r.key, r.av, r.tmux, r.state, r.unread, r.updated,
		); err != nil {
			t.Fatal(err)
		}
	}

	m := NewMachine(st)
	mCtx, cancel := context.WithCancel(ctx)
	m.Start(mCtx)

	// Sync only $151 running cur-wait ($999 is dead)
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:cur-wait",
		TmuxSessionID: "$151",
		TmuxCreatedAt: 1000,
		AVSessionID:   "antigravity-cli:cur-wait",
		AgentType:     "agy",
		ProfileID:     "agy4",
	}})

	if got := m.UnreadCount(); got != 1 {
		t.Fatalf("UnreadCount() after deduping legacy rows = %d, want 1", got)
	}
	jump := m.JumpNext()
	if jump == nil || jump.NodeKey != "av:antigravity-cli:cur-wait" || jump.TmuxSessionID != "$151" {
		t.Fatalf("JumpNext() = %+v, want cur-wait on $151", jump)
	}

	// Switching $151 to a brand-new conversation must reset stale waiting_input and clean old AV alias.
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:brand-new",
		TmuxSessionID: "$151",
		TmuxCreatedAt: 1000,
		AVSessionID:   "antigravity-cli:brand-new",
		AgentType:     "agy",
		ProfileID:     "agy4",
	}})
	if got := m.UnreadCount(); got != 0 {
		t.Fatalf("UnreadCount() after conversation switch = %d, want 0", got)
	}
	gotNew := m.GetNodeState("av:antigravity-cli:brand-new", "$151", "antigravity-cli:brand-new", "agy")
	if gotNew.State != StateIdle || gotNew.UnreadDone {
		t.Fatalf("new conversation inherited stale state: %+v", gotNew)
	}

	// A delayed hook from the old conversation must NOT mutate $151's new conversation.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:cur-wait",
		EventName:   "stop",
		ErrorText:   "stale error",
	})
	if got := m.UnreadCount(); got != 0 {
		t.Fatalf("stale old-conversation hook inflated UnreadCount = %d, want 0", got)
	}

	cancel()
	m.Wait()

	// Verify SQLite runtime_states was cleaned up to only the canonical live row for $151.
	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].SessionKey != "av:antigravity-cli:brand-new" || rows[0].State != StateIdle {
		t.Fatalf("expected cleaned SQLite runtime_states with only brand-new idle, got %+v", rows)
	}
}

func TestStopBellDoesNotFalselyTriggerWaitingInputAndClearPendingWorks(t *testing.T) {
	now := time.Unix(1700002000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	_, subCh, cancel := m.Subscribe()
	defer cancel()

	ft := &fakeTmux{captures: map[string]string{"%1": "Done.\n>"}}
	live := []LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:s1",
		TmuxSessionID: "$151",
		TmuxCreatedAt: 1000,
		AgentPaneID:   "%1",
		AVSessionID:   "antigravity-cli:s1",
		AgentType:     "agy",
		ProfileID:     "agy4",
	}}
	m.SyncLiveSessions(live)

	// 1. User focuses $151, agent runs and stops normally -> idle.
	m.SetFocus(ctx, "web-1", "av:antigravity-cli:s1", "$151")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:s1",
		EventName:   "pre_invocation",
	})
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:s1",
		EventName:   "stop",
	})
	if got := m.GetNodeState("av:antigravity-cli:s1", "$151", "antigravity-cli:s1", "agy"); got.State != StateIdle {
		t.Fatalf("expected idle after focused stop, got %+v", got)
	}

	// 2. 5ms later (like agy_notify.py ring_bell()), a bare BEL arrives via PTY and tmux bellFlag -> must NOT become waiting_input!
	now = now.Add(5 * time.Millisecond)
	m.HandleBellOrOSC("$151", "")
	liveBell := append([]LiveSessionInfo(nil), live...)
	liveBell[0].BellFlag = true
	m.PollTick(ctx, ft, liveBell)
	if got := m.GetNodeState("av:antigravity-cli:s1", "$151", "antigravity-cli:s1", "agy"); got.State != StateIdle {
		t.Fatalf("post-stop BEL falsely triggered waiting_input: %+v", got)
	}

	// 3. Even 10 seconds later, bare BEL on a hooked session must still NOT trigger waiting_input.
	now = now.Add(10 * time.Second)
	m.HandleBellOrOSC("$151", "")
	m.PollTick(ctx, ft, liveBell)
	if got := m.GetNodeState("av:antigravity-cli:s1", "$151", "antigravity-cli:s1", "agy"); got.State != StateIdle {
		t.Fatalf("bare BEL on hooked idle session falsely triggered waiting_input: %+v", got)
	}

	// 4. Unhooked focused idle session: bare BEL (e.g. Backspace on empty prompt) must also NOT trigger waiting_input.
	liveUnhooked := []LiveSessionInfo{
		live[0],
		{
			NodeKey:       "tmux:$152:1000",
			TmuxSessionID: "$152",
			TmuxCreatedAt: 1000,
			AgentType:     "agy",
		},
	}
	m.SyncLiveSessions(liveUnhooked)
	m.SetFocus(ctx, "web-2", "tmux:$152:1000", "$152")
	m.HandleBellOrOSC("$152", "")
	if got := m.GetNodeState("tmux:$152:1000", "$152", "", "agy"); got.State != StateIdle {
		t.Fatalf("focused unhooked idle session falsely flipped to waiting_input on bare BEL: %+v", got)
	}

	// 5. Real waiting_input from ask_question hook CAN be manually dismissed via ClearPending.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:s1",
		EventName:   "pre_tool",
		ToolName:    "ask_question",
		WaitingHint: true,
		Detail:      "Proceed?",
	})
	if m.UnreadCount() != 1 {
		t.Fatalf("expected UnreadCount = 1 before ClearPending, got %d", m.UnreadCount())
	}

	// Drain prior SSE events before checking ClearPending broadcast
	for {
		select {
		case <-subCh:
		default:
			goto drained
		}
	}
drained:
	unread, curState, cleared := m.ClearPending(ctx, "av:antigravity-cli:s1", "$151")
	if !cleared || curState != StateIdle || unread != 0 {
		t.Fatalf("ClearPending = (unread=%d, state=%q, cleared=%v), want (0, idle, true)", unread, curState, cleared)
	}
	select {
	case evt := <-subCh:
		p, ok := evt.Data.(StateChangedPayload)
		if !ok || evt.Event != "state_changed" || p.State != StateIdle || p.UnreadCount != 0 || p.ShouldNotify {
			t.Fatalf("unexpected ClearPending SSE event: %+v", evt)
		}
	default:
		t.Fatal("expected SSE state_changed broadcast from ClearPending")
	}
}

func TestNotificationParity_NotFullyIdle_Hidden_NonTmux_And_Layer3(t *testing.T) {
	now := time.Unix(1700003000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	_, subCh, cancel := m.Subscribe()
	defer cancel()

	drainPayloads := func() []StateChangedPayload {
		var out []StateChangedPayload
		for {
			select {
			case evt := <-subCh:
				if p, ok := evt.Data.(StateChangedPayload); ok {
					out = append(out, p)
				}
			default:
				return out
			}
		}
	}

	ft := &fakeTmux{captures: map[string]string{"%2": "Thinking..."}}
	live := []LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:main-1",
			TmuxSessionID: "$10",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:main-1",
			AgentType:     "agy",
		},
		{
			NodeKey:       "av:antigravity-cli:hidden-1",
			TmuxSessionID: "$11",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:hidden-1",
			AgentType:     "agy",
			Hidden:        true,
		},
		{
			NodeKey:       "tmux:$20:100",
			TmuxSessionID: "$20",
			TmuxCreatedAt: 100,
			AgentPaneID:   "%2",
			AgentType:     "claude",
		},
	}
	m.SyncLiveSessions(live)

	// 1. Stop with NotFullyIdle=true (fullyIdle=false) keeps session working with zero notification.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:main-1",
		EventName:   "pre_invocation",
	})
	_ = drainPayloads()

	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:    "agy",
		AVSessionID:  "antigravity-cli:main-1",
		EventName:    "stop",
		NotFullyIdle: true,
	})
	if st := m.GetNodeState("av:antigravity-cli:main-1", "$10", "antigravity-cli:main-1", "agy"); st.State != StateWorking || st.UnreadDone {
		t.Fatalf("Stop(NotFullyIdle) should stay working without unread_done, got %+v", st)
	}
	if m.UnreadCount() != 0 {
		t.Fatalf("Stop(NotFullyIdle) inflated UnreadCount = %d, want 0", m.UnreadCount())
	}
	if evts := drainPayloads(); len(evts) != 0 {
		t.Fatalf("Stop(NotFullyIdle) emitted unexpected SSE notification: %+v", evts)
	}

	// Subsequent final Stop (fullyIdle=true) DOES transition to done with ShouldNotify=true.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:main-1",
		EventName:   "stop",
	})
	if st := m.GetNodeState("av:antigravity-cli:main-1", "$10", "antigravity-cli:main-1", "agy"); st.State != StateDone || !st.UnreadDone {
		t.Fatalf("final Stop should transition to done, got %+v", st)
	}
	finalEvts := drainPayloads()
	if len(finalEvts) != 1 || !finalEvts[0].ShouldNotify || finalEvts[0].State != StateDone {
		t.Fatalf("expected 1 should_notify=true done SSE event, got %+v", finalEvts)
	}

	// 2. Hidden/collapsed session Stop must NOT emit ShouldNotify=true.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:hidden-1",
		EventName:   "stop",
	})
	for _, p := range drainPayloads() {
		if p.ShouldNotify {
			t.Fatalf("hidden session emitted ShouldNotify=true: %+v", p)
		}
	}

	// 3. Non-tmux subagent / external hook Stop must NOT emit ShouldNotify=true.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:subagent-no-tmux",
		EventName:   "stop",
	})
	for _, p := range drainPayloads() {
		if p.ShouldNotify {
			t.Fatalf("non-tmux subagent hook emitted ShouldNotify=true: %+v", p)
		}
	}

	// 4. Layer 3 5-second output silence on unhooked claude must NOT emit ShouldNotify=true.
	live = bumpPaneActivity(ctx, m, ft, live, 2, "Thinking... 1")
	live = bumpPaneActivity(ctx, m, ft, live, 2, "Thinking... 2")
	if st := m.GetNodeState("tmux:$20:100", "$20", "", "claude"); st.State != StateWorking {
		t.Fatalf("expected Layer 3 working state, got %+v", st)
	}
	_ = drainPayloads()
	now = now.Add(6 * time.Second)
	m.PollTick(ctx, ft, live)
	if st := m.GetNodeState("tmux:$20:100", "$20", "", "claude"); st.State != StateDone {
		t.Fatalf("expected passive Layer 3 done state, got %+v", st)
	}
	for _, p := range drainPayloads() {
		if p.ShouldNotify {
			t.Fatalf("Layer 3 5s silence heuristic falsely emitted ShouldNotify=true: %+v", p)
		}
	}
}

func TestH06_ActiveSessionWinsHookOwnershipAndPreservesPrimarySQLite(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	m := NewMachine(st)
	mCtx, cancel := context.WithCancel(ctx)
	m.Start(mCtx)

	_, subCh, unsub := m.Subscribe()
	defer unsub()

	// Hidden session $1 appears FIRST in the slice, active $2 appears SECOND.
	// Active $2 must win byAV/avToTmux ownership so hooks never get hijacked by hidden $1.
	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "tmux:$1:100",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
			Hidden:        true,
		},
		{
			NodeKey:       "av:antigravity-cli:shared-1",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
			Hidden:        false,
		},
	})

	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:shared-1",
		EventName:   "pre_tool",
		ToolName:    "ask_question",
		WaitingHint: true,
		Detail:      "Approve?",
	}); err != nil {
		t.Fatal(err)
	}

	gotActive := m.GetNodeState("av:antigravity-cli:shared-1", "$2", "antigravity-cli:shared-1", "agy")
	if gotActive.State != StateWaitingInput || gotActive.TmuxSessionID != "$2" {
		t.Fatalf("expected active $2 to receive hook, got %+v", gotActive)
	}
	gotHidden := m.GetNodeState("tmux:$1:100", "$1", "antigravity-cli:shared-1", "agy")
	if gotHidden.State != StateIdle || gotHidden.TmuxSessionID != "$1" {
		t.Fatalf("hidden $1 should remain idle, got %+v", gotHidden)
	}
	select {
	case evt := <-subCh:
		p, ok := evt.Data.(StateChangedPayload)
		if !ok || p.TmuxSessionID != "$2" || !p.ShouldNotify {
			t.Fatalf("expected ShouldNotify=true for active $2, got %+v", evt)
		}
	default:
		t.Fatal("expected SSE event for active $2")
	}

	// Simulate duplicate $3 briefly holding av:antigravity-cli:shared-1, then being normalized
	// back to tmux:$3:300 while $2 still owns av:antigravity-cli:shared-1.
	// $3's nodeKey change MUST NOT delete $2's SQLite row for av:antigravity-cli:shared-1!
	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:shared-1",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
		{
			NodeKey:       "av:antigravity-cli:shared-1",
			TmuxSessionID: "$3",
			TmuxCreatedAt: 300,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
	})
	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:shared-1",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
		{
			NodeKey:       "tmux:$3:300",
			TmuxSessionID: "$3",
			TmuxCreatedAt: 300,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
	})

	// Also verify takeover when $1 previously owned byAV as hidden and active $4 arrives.
	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:takeover",
			TmuxSessionID: "$10",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:takeover",
			AgentType:     "agy",
			Hidden:        true,
		},
		{
			NodeKey:       "av:antigravity-cli:shared-1",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
		{
			NodeKey:       "tmux:$3:300",
			TmuxSessionID: "$3",
			TmuxCreatedAt: 300,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
	})
	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "tmux:$10:100",
			TmuxSessionID: "$10",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:takeover",
			AgentType:     "agy",
			Hidden:        true,
		},
		{
			NodeKey:       "av:antigravity-cli:takeover",
			TmuxSessionID: "$11",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:takeover",
			AgentType:     "agy",
			Hidden:        false,
		},
		{
			NodeKey:       "av:antigravity-cli:shared-1",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
		{
			NodeKey:       "tmux:$3:300",
			TmuxSessionID: "$3",
			TmuxCreatedAt: 300,
			AVSessionID:   "antigravity-cli:shared-1",
			AgentType:     "agy",
		},
	})
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:takeover",
		EventName:   "pre_invocation",
	}); err != nil {
		t.Fatal(err)
	}
	if st11 := m.GetNodeState("av:antigravity-cli:takeover", "$11", "antigravity-cli:takeover", "agy"); st11.State != StateWorking {
		t.Fatalf("active $11 should take over byAV from previously hidden $10, got %+v", st11)
	}

	cancel()
	m.Wait()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foundPrimary := false
	for _, r := range rows {
		if r.SessionKey == "av:antigravity-cli:shared-1" && r.TmuxSessionID == "$2" && r.State == StateWaitingInput {
			foundPrimary = true
		}
	}
	if !foundPrimary {
		t.Fatalf("primary $2 SQLite row av:antigravity-cli:shared-1 was lost/deleted! rows=%+v", rows)
	}
}

func TestH06_IsFocusedDoesNotMatchDifferentTmuxSharingAVSession(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:shared-focus",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:shared-focus",
			AgentType:     "agy",
		},
		{
			NodeKey:       "tmux:$2:200",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-focus",
			AgentType:     "agy",
		},
	})

	// User focuses duplicate $2 (which carries the same AVSessionID as $1).
	m.SetFocus(ctx, "web-1", "tmux:$2:200", "$2")

	// Primary $1 finishes via Stop hook: focusing $2 must NOT suppress $1's done state!
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:shared-focus",
		EventName:   "stop",
	})
	st1 := m.GetNodeState("av:antigravity-cli:shared-focus", "$1", "antigravity-cli:shared-focus", "agy")
	if st1.State != StateDone || !st1.UnreadDone {
		t.Fatalf("focus on duplicate $2 falsely suppressed primary $1 done state: %+v", st1)
	}

	// Focusing primary $1 itself clears done and suppresses subsequent Stop to idle.
	m.SetFocus(ctx, "web-1", "av:antigravity-cli:shared-focus", "$1")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:shared-focus",
		EventName:   "pre_invocation",
	})
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:shared-focus",
		EventName:   "stop",
	})
	st1After := m.GetNodeState("av:antigravity-cli:shared-focus", "$1", "antigravity-cli:shared-focus", "agy")
	if st1After.State != StateIdle || st1After.UnreadDone {
		t.Fatalf("focus on primary $1 should suppress stop to idle, got %+v", st1After)
	}
}

func TestM01_OrphanHookSuppressesSSEAndSQLitePersistence(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1700010000, 0).UTC()

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	m := NewMachine(st)
	m.SetNowFunc(func() time.Time { return now })
	mCtx, cancel := context.WithCancel(ctx)
	m.Start(mCtx)

	_, subCh, unsub := m.Subscribe()
	defer unsub()

	for _, sig := range []*provider.HookSignal{
		{AgentType: "agy", AVSessionID: "antigravity-cli:orphan-1", EventName: "pre_invocation"},
		{AgentType: "agy", AVSessionID: "antigravity-cli:orphan-1", EventName: "pre_tool", WaitingHint: true, Detail: "Confirm?"},
		{AgentType: "agy", AVSessionID: "antigravity-cli:orphan-1", EventName: "stop"},
	} {
		if err := m.HandleHook(ctx, sig); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case evt := <-subCh:
		t.Fatalf("orphan non-tmux hook must not broadcast SSE event, got %+v", evt)
	default:
	}

	if m.UnreadCount() != 0 || m.JumpNext() != nil {
		t.Fatalf("orphan hook polluted unread=%d jump=%+v", m.UnreadCount(), m.JumpNext())
	}

	// Still kept in memory within 30s window, pruned after >30s.
	m.SyncLiveSessions(nil)
	if got := m.GetNodeState("av:antigravity-cli:orphan-1", "", "antigravity-cli:orphan-1", "agy"); got.State != StateDone {
		t.Fatalf("orphan hook should remain in memory within 30s, got %+v", got)
	}
	now = now.Add(31 * time.Second)
	m.SyncLiveSessions(nil)
	if got := m.GetNodeState("av:antigravity-cli:orphan-1", "", "antigravity-cli:orphan-1", "agy"); got.State != StateIdle {
		t.Fatalf("orphan hook should be pruned after 30s, got %+v", got)
	}

	cancel()
	m.Wait()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("orphan hook must not persist to SQLite, got %+v", rows)
	}
}

func TestM04_NodeKeyUpgradeFromTmuxToAVPersistsNewRow(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	m := NewMachine(st)
	mCtx, cancel := context.WithCancel(ctx)
	m.Start(mCtx)

	// Start as tmux-only session and enter waiting_input via Layer 2 bell (persisted under tmux:$1:100).
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "tmux:$1:100",
		TmuxSessionID: "$1",
		TmuxCreatedAt: 100,
		AgentType:     "agy",
		ProfileID:     "agy2",
	}})
	m.HandleBellOrOSC("$1", "Approve deploy?")

	// Poller discovers AVSessionID with no new hook arriving -> nodeKey upgrades from tmux: to av:.
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:m04-cid",
		TmuxSessionID: "$1",
		TmuxCreatedAt: 100,
		AVSessionID:   "antigravity-cli:m04-cid",
		AgentType:     "agy",
		ProfileID:     "agy2",
	}})

	cancel()
	m.Wait()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].SessionKey != "av:antigravity-cli:m04-cid" ||
		rows[0].State != StateWaitingInput || rows[0].Detail != "Approve deploy?" {
		t.Fatalf("expected upgraded av: row persisted in SQLite, got %+v", rows)
	}

	// Simulate restart: new Machine loads state from SQLite.
	m2 := NewMachine(st)
	restored := m2.GetNodeState("av:antigravity-cli:m04-cid", "$1", "antigravity-cli:m04-cid", "agy")
	if restored.State != StateWaitingInput || restored.Detail != "Approve deploy?" {
		t.Fatalf("expected waiting_input restored after restart, got %+v", restored)
	}
}

func TestM05_MergeCleanup_SwitchToOccupiedAV_And_PrePollerOrphanNotify(t *testing.T) {
	ctx := context.Background()

	t.Run("merge_cleans_stale_recAV_aliases_and_sqlite_key", func(t *testing.T) {
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		m := NewMachine(st)
		mCtx, cancel := context.WithCancel(ctx)
		m.Start(mCtx)

		// $dead owns conv-merge under tmux:$dead:100; $live starts without AVSessionID.
		m.SyncLiveSessions([]LiveSessionInfo{
			{
				NodeKey:       "tmux:$dead:100",
				TmuxSessionID: "$dead",
				TmuxCreatedAt: 100,
				AVSessionID:   "antigravity-cli:conv-merge",
				AgentType:     "agy",
			},
			{
				NodeKey:       "tmux:$live:200",
				TmuxSessionID: "$live",
				TmuxCreatedAt: 200,
				AgentType:     "agy",
			},
		})
		_ = m.HandleHook(ctx, &provider.HookSignal{
			AgentType:   "agy",
			AVSessionID: "antigravity-cli:conv-merge",
			EventName:   "pre_tool",
			WaitingHint: true,
			Detail:      "Continue?",
		})

		// $dead exits and $live takes over conv-merge -> recAV ($dead) merges into recTmux ($live).
		m.SyncLiveSessions([]LiveSessionInfo{
			{
				NodeKey:       "av:antigravity-cli:conv-merge",
				TmuxSessionID: "$live",
				TmuxCreatedAt: 200,
				AVSessionID:   "antigravity-cli:conv-merge",
				AgentType:     "agy",
			},
		})

		m.mu.RLock()
		_, hasDeadTmux := m.byTmux["$dead"]
		_, hasDeadTmuxToAV := m.tmuxToAV["$dead"]
		ownerAV := m.byAV["antigravity-cli:conv-merge"]
		m.mu.RUnlock()

		if hasDeadTmux || hasDeadTmuxToAV {
			t.Fatalf("stale aliases leaked for $dead: byTmux=%v tmuxToAV=%v", hasDeadTmux, hasDeadTmuxToAV)
		}
		if ownerAV == nil || ownerAV.tmuxSessionID != "$live" || ownerAV.state != StateWaitingInput {
			t.Fatalf("expected $live to own merged waiting_input record, got %+v", ownerAV)
		}

		cancel()
		m.Wait()

		rows, err := st.ListRuntimeStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].SessionKey != "av:antigravity-cli:conv-merge" || rows[0].TmuxSessionID != "$live" {
			t.Fatalf("expected old tmux:$dead:100 deleted and av:conv-merge persisted for $live, got %+v", rows)
		}
	})

	t.Run("switch_to_occupied_AV_resets_stale_state", func(t *testing.T) {
		m := NewMachine(nil)
		m.SyncLiveSessions([]LiveSessionInfo{
			{
				NodeKey:       "av:antigravity-cli:conv-A",
				TmuxSessionID: "$1",
				TmuxCreatedAt: 100,
				AVSessionID:   "antigravity-cli:conv-A",
				AgentType:     "agy",
			},
			{
				NodeKey:       "av:antigravity-cli:conv-B",
				TmuxSessionID: "$2",
				TmuxCreatedAt: 200,
				AVSessionID:   "antigravity-cli:conv-B",
				AgentType:     "agy",
			},
		})

		// Put $2 (conv-B) into waiting_input with hasHooks=true.
		_ = m.HandleHook(ctx, &provider.HookSignal{
			AgentType:   "agy",
			AVSessionID: "antigravity-cli:conv-B",
			EventName:   "pre_tool",
			WaitingHint: true,
			Detail:      "Old question on B",
		})
		if m.UnreadCount() != 1 {
			t.Fatalf("expected UnreadCount=1 before switch, got %d", m.UnreadCount())
		}

		// Now $2 resumes conv-A (which is already owned by live $1!).
		m.SyncLiveSessions([]LiveSessionInfo{
			{
				NodeKey:       "av:antigravity-cli:conv-A",
				TmuxSessionID: "$1",
				TmuxCreatedAt: 100,
				AVSessionID:   "antigravity-cli:conv-A",
				AgentType:     "agy",
			},
			{
				NodeKey:       "tmux:$2:200",
				TmuxSessionID: "$2",
				TmuxCreatedAt: 200,
				AVSessionID:   "antigravity-cli:conv-A",
				AgentType:     "agy",
			},
		})

		got2 := m.GetNodeState("tmux:$2:200", "$2", "antigravity-cli:conv-A", "agy")
		if got2.State != StateIdle || got2.Detail != "" || got2.UnreadDone {
			t.Fatalf("switching to occupied AV failed to reset stale state on $2: %+v", got2)
		}
		if m.UnreadCount() != 0 {
			t.Fatalf("expected UnreadCount=0 after $2 switched to occupied AV, got %d", m.UnreadCount())
		}
		m.mu.RLock()
		rec2 := m.byTmux["$2"]
		hasHooks := rec2 != nil && rec2.hasHooks
		m.mu.RUnlock()
		if hasHooks {
			t.Fatal("expected hasHooks reset on $2 after switching to occupied AV")
		}
	})

	t.Run("pre_poller_orphan_hook_emits_delayed_notification_once", func(t *testing.T) {
		m := NewMachine(nil)
		_, subCh, unsub := m.Subscribe()
		defer unsub()

		drainStateEvents := func() []StateChangedPayload {
			var out []StateChangedPayload
			for {
				select {
				case evt := <-subCh:
					if evt.Event == "state_changed" {
						if p, ok := evt.Data.(StateChangedPayload); ok {
							out = append(out, p)
						}
					}
				default:
					return out
				}
			}
		}

		// 1. Direct promotion (recTmux == nil && recAV.tmuxSessionID == ""):
		_ = m.HandleHook(ctx, &provider.HookSignal{
			AgentType:   "agy",
			AVSessionID: "antigravity-cli:early-1",
			EventName:   "stop",
		})
		if evts := drainStateEvents(); len(evts) != 0 {
			t.Fatalf("orphan hook before bind must emit 0 SSE events, got %+v", evts)
		}
		live1 := []LiveSessionInfo{{
			NodeKey:       "av:antigravity-cli:early-1",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:early-1",
			AgentType:     "agy",
		}}
		m.SyncLiveSessions(live1)
		evts := drainStateEvents()
		if len(evts) != 1 || evts[0].State != StateDone || !evts[0].ShouldNotify || evts[0].TmuxSessionID != "$1" {
			t.Fatalf("expected 1 should_notify=true done event on first bind, got %+v", evts)
		}
		// Subsequent sync must NOT double-notify.
		m.SyncLiveSessions(live1)
		if evts := drainStateEvents(); len(evts) != 0 {
			t.Fatalf("subsequent sync must not double-notify, got %+v", evts)
		}

		// 2. Merge into existing tmux record (recTmux != nil && recAV.tmuxSessionID == ""):
		live2 := append(live1, LiveSessionInfo{
			NodeKey:       "tmux:$2:200",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AgentType:     "agy",
		})
		m.SyncLiveSessions(live2)
		_ = m.HandleHook(ctx, &provider.HookSignal{
			AgentType:   "agy",
			AVSessionID: "antigravity-cli:early-2",
			EventName:   "pre_tool",
			WaitingHint: true,
			Detail:      "Allow tool?",
		})
		if evts := drainStateEvents(); len(evts) != 0 {
			t.Fatalf("orphan pre_tool before bind must emit 0 events, got %+v", evts)
		}
		live2Bound := append(live1, LiveSessionInfo{
			NodeKey:       "av:antigravity-cli:early-2",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:early-2",
			AgentType:     "agy",
		})
		m.SyncLiveSessions(live2Bound)
		evts = drainStateEvents()
		if len(evts) != 1 || evts[0].State != StateWaitingInput || !evts[0].ShouldNotify || evts[0].Detail != "Allow tool?" {
			t.Fatalf("expected 1 waiting_input notify event on merge bind, got %+v", evts)
		}
		m.SyncLiveSessions(live2Bound)
		if evts := drainStateEvents(); len(evts) != 0 {
			t.Fatalf("subsequent sync after merge must not double-notify, got %+v", evts)
		}

		// 3. Orphan Stop bound to FOCUSED tmux session -> downgraded to idle, ShouldNotify=false:
		live3 := append(live2Bound, LiveSessionInfo{
			NodeKey:       "tmux:$3:300",
			TmuxSessionID: "$3",
			TmuxCreatedAt: 300,
			AgentType:     "agy",
		})
		m.SyncLiveSessions(live3)
		m.SetFocus(ctx, "web-focus", "tmux:$3:300", "$3")
		_ = m.HandleHook(ctx, &provider.HookSignal{
			AgentType:   "agy",
			AVSessionID: "antigravity-cli:early-3",
			EventName:   "stop",
		})
		live3Bound := append(live2Bound, LiveSessionInfo{
			NodeKey:       "av:antigravity-cli:early-3",
			TmuxSessionID: "$3",
			TmuxCreatedAt: 300,
			AVSessionID:   "antigravity-cli:early-3",
			AgentType:     "agy",
		})
		m.SyncLiveSessions(live3Bound)
		if got3 := m.GetNodeState("av:antigravity-cli:early-3", "$3", "antigravity-cli:early-3", "agy"); got3.State != StateIdle || got3.UnreadDone {
			t.Fatalf("focused session binding orphan Stop should become idle, got %+v", got3)
		}
		for _, p := range drainStateEvents() {
			if p.ShouldNotify {
				t.Fatalf("focused session binding orphan Stop emitted ShouldNotify=true: %+v", p)
			}
		}

		// 4. Orphan waiting_input bound to HIDDEN tmux session -> ShouldNotify=false:
		_ = m.HandleHook(ctx, &provider.HookSignal{
			AgentType:   "agy",
			AVSessionID: "antigravity-cli:early-4",
			EventName:   "pre_tool",
			WaitingHint: true,
			Detail:      "Hidden prompt",
		})
		live4Bound := append(live3Bound, LiveSessionInfo{
			NodeKey:       "av:antigravity-cli:early-4",
			TmuxSessionID: "$4",
			TmuxCreatedAt: 400,
			AVSessionID:   "antigravity-cli:early-4",
			AgentType:     "agy",
			Hidden:        true,
		})
		m.SyncLiveSessions(live4Bound)
		for _, p := range drainStateEvents() {
			if p.ShouldNotify {
				t.Fatalf("hidden session binding orphan hook emitted ShouldNotify=true: %+v", p)
			}
		}
	})
}

func TestM06_HandleHookEmptyProfilePreservesNonPrimaryProfile(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:p3",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:p3",
			AgentType:     "agy",
			ProfileID:     "agy3",
		},
		{
			NodeKey:       "av:antigravity-cli:p-empty",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:p-empty",
			AgentType:     "agy",
			ProfileID:     "",
		},
	})

	// Hook without path hint leaves sig.ProfileID == ""; must NOT overwrite rec.profileID ("agy3").
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:p3",
		ProfileID:   "",
		EventName:   "pre_invocation",
	}); err != nil {
		t.Fatal(err)
	}
	if got := m.GetNodeState("av:antigravity-cli:p3", "$1", "antigravity-cli:p3", "agy"); got.ProfileID != "agy3" {
		t.Fatalf("empty hook ProfileID overwrote agy3 -> %q", got.ProfileID)
	}

	// When rec.profileID is empty on an AGY session, empty sig.ProfileID falls back to "agy".
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:p-empty",
		ProfileID:   "",
		EventName:   "pre_invocation",
	}); err != nil {
		t.Fatal(err)
	}
	if got := m.GetNodeState("av:antigravity-cli:p-empty", "$2", "antigravity-cli:p-empty", "agy"); got.ProfileID != "agy" {
		t.Fatalf("expected fallback profileID=agy when empty, got %q", got.ProfileID)
	}
}

func TestL03_StickyBellFlagTriggersOnlyOnRisingEdge(t *testing.T) {
	now := time.Unix(1700020000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()

	ft := &fakeTmux{
		captures: map[string]string{
			"%1": "Running task...\nAllow once? [y/n]",
		},
	}
	base := []LiveSessionInfo{{
		NodeKey:       "tmux:$10:100",
		TmuxSessionID: "$10",
		TmuxCreatedAt: 100,
		AgentPaneID:   "%1",
		ActivityAt:    1000,
		AgentType:     "agy",
	}}
	m.SyncLiveSessions(base)

	// 1. Rising edge false -> true triggers waiting_input.
	bellOn := append([]LiveSessionInfo(nil), base...)
	bellOn[0].BellFlag = true
	m.PollTick(ctx, ft, bellOn)
	if got := m.GetNodeState("tmux:$10:100", "$10", "", "agy"); got.State != StateWaitingInput {
		t.Fatalf("expected waiting_input on bell rising edge, got %+v", got)
	}

	// 2. User responds with Enter -> transitions to working.
	m.HandlePTYInput("$10", []byte("y\r"))
	if got := m.GetNodeState("tmux:$10:100", "$10", "", "agy"); got.State != StateWorking {
		t.Fatalf("expected working after Enter, got %+v", got)
	}

	// 3. Subsequent poll 3s later with BellFlag STILL latched true must NOT yank back to waiting_input!
	now = now.Add(3 * time.Second)
	m.PollTick(ctx, ft, bellOn)
	if got := m.GetNodeState("tmux:$10:100", "$10", "", "agy"); got.State != StateWorking {
		t.Fatalf("continuously latched BellFlag falsely yanked working -> %+v", got)
	}

	// 4. BellFlag clears to false (even while idle with unchanged activity), then rises to true again -> triggers!
	m.ClearPending(ctx, "tmux:$10:100", "$10")
	m.mu.Lock()
	m.byTmux["$10"].state = StateIdle
	m.mu.Unlock()
	now = now.Add(3 * time.Second)
	m.PollTick(ctx, ft, base) // BellFlag == false, idle, unchanged activity

	now = now.Add(3 * time.Second)
	m.PollTick(ctx, ft, bellOn) // new rising edge false -> true
	if got := m.GetNodeState("tmux:$10:100", "$10", "", "agy"); got.State != StateWaitingInput {
		t.Fatalf("expected waiting_input on fresh bell rising edge after clearing, got %+v", got)
	}
}

func TestL13_RemoveTmuxSessionAndSetSessionHidden(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	m := NewMachine(st)
	mCtx, cancel := context.WithCancel(ctx)
	m.Start(mCtx)

	_, subCh, unsub := m.Subscribe()
	defer unsub()

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:shared-l13",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:shared-l13",
			AgentType:     "agy",
		},
		{
			NodeKey:       "tmux:$2:200",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-l13",
			AgentType:     "agy",
		},
	})

	m.SetFocus(ctx, "web-1", "av:antigravity-cli:shared-l13", "$1")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:shared-l13",
		EventName:   "pre_tool",
		WaitingHint: true,
		Detail:      "Confirm?",
	})
	if m.UnreadCount() != 1 {
		t.Fatalf("expected UnreadCount=1 before SetSessionHidden, got %d", m.UnreadCount())
	}

	// Drain initial event
	for {
		select {
		case <-subCh:
		default:
			goto drained
		}
	}
drained:

	// Collapse $1: immediately hides $1, prunes its focus, and transfers byAV/avToTmux to active $2.
	m.SetSessionHidden("$1", true)
	if m.UnreadCount() != 0 {
		t.Fatalf("expected UnreadCount=0 immediately after SetSessionHidden($1, true), got %d", m.UnreadCount())
	}
	if jump := m.JumpNext(); jump != nil {
		t.Fatalf("expected JumpNext=nil for hidden $1, got %+v", jump)
	}
	if snap := m.SnapshotStates(); len(snap) != 1 || snap["tmux:$2:200"].TmuxSessionID != "$2" {
		t.Fatalf("expected SnapshotStates to exclude hidden $1, got %+v", snap)
	}
	m.mu.RLock()
	_, hasFocus := m.focusClients["web-1"]
	m.mu.RUnlock()
	if hasFocus {
		t.Fatal("expected focus targeting collapsed $1 to be pruned immediately")
	}

	// Hook arriving right after collapsing $1 must route to active $2 (not collapsed $1)!
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:shared-l13",
		EventName:   "stop",
	})
	got2 := m.GetNodeState("tmux:$2:200", "$2", "antigravity-cli:shared-l13", "agy")
	if got2.State != StateDone || !got2.UnreadDone {
		t.Fatalf("expected active $2 to receive hook after $1 collapsed, got %+v", got2)
	}
	select {
	case evt := <-subCh:
		p, ok := evt.Data.(StateChangedPayload)
		if !ok || p.TmuxSessionID != "$2" || !p.ShouldNotify {
			t.Fatalf("expected ShouldNotify=true SSE event for $2, got %+v", evt)
		}
	default:
		t.Fatal("expected SSE event for $2 after hook takeover")
	}

	// Restore $1, trigger an upsert, then immediately RemoveTmuxSession("$1") -> ordered delete wins in SQLite.
	m.SetSessionHidden("$1", false)
	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:only-1",
			TmuxSessionID: "$1",
			TmuxCreatedAt: 100,
			AVSessionID:   "antigravity-cli:only-1",
			AgentType:     "agy",
		},
		{
			NodeKey:       "av:antigravity-cli:shared-l13",
			TmuxSessionID: "$2",
			TmuxCreatedAt: 200,
			AVSessionID:   "antigravity-cli:shared-l13",
			AgentType:     "agy",
		},
	})
	m.SetFocus(ctx, "web-kill", "av:antigravity-cli:only-1", "$1")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:only-1",
		EventName:   "pre_invocation",
	})
	m.RemoveTmuxSession("$1")

	if snap := m.SnapshotStates(); snap["av:antigravity-cli:only-1"].TmuxSessionID != "" {
		t.Fatalf("removed $1 still present in SnapshotStates: %+v", snap)
	}
	m.mu.RLock()
	_, stillFocused := m.focusClients["web-kill"]
	_, inTopo := m.liveTopology["$1"]
	m.mu.RUnlock()
	if stillFocused || inTopo {
		t.Fatalf("RemoveTmuxSession left focus=%v or topology=%v for $1", stillFocused, inTopo)
	}

	cancel()
	m.Wait()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TmuxSessionID == "$1" || r.SessionKey == "av:antigravity-cli:only-1" {
			t.Fatalf("removed $1 row survived in SQLite (persistLoop race): %+v", rows)
		}
	}
}

func TestL17_SetNowFuncConcurrentRaceFree(t *testing.T) {
	m := NewMachine(nil)
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)

	base := time.Unix(1700030000, 0).UTC()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(offset int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				ts := base.Add(time.Duration(offset*1000+j) * time.Millisecond)
				m.SetNowFunc(func() time.Time { return ts })
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = m.GetNodeState("tmux:$1:1", "$1", "", "agy")
				m.BroadcastTreeUpdated("tick")
				m.HandlePTYInput("$1", []byte("hello"))
			}
		}()
	}
	wg.Wait()
	cancel()
	m.Wait()
}

func TestClaudeHooks_Lifecycle_PaneFallback_TransientPoll_SubagentIsolation_And_IgnoredNotification(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	m := NewMachine(st)
	mCtx, cancel := context.WithCancel(ctx)
	m.Start(mCtx)

	_, subCh, unsub := m.Subscribe()
	defer unsub()

	drainStateEvents := func() []StateChangedPayload {
		var out []StateChangedPayload
		for {
			select {
			case evt := <-subCh:
				if evt.Event == "state_changed" {
					if p, ok := evt.Data.(StateChangedPayload); ok {
						out = append(out, p)
					}
				}
			default:
				return out
			}
		}
	}

	const (
		cid1   = "11111111-2222-4333-8444-555555555555"
		cid2   = "22222222-3333-4444-8555-666666666666"
		subCID = "33333333-4444-4555-8666-777777777777"
	)

	// 1. Ignored notification (EventName == "") must NOT allocate an orphan record or emit SSE.
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "claude",
		RawCID:      "99999999-9999-4999-8999-999999999999",
		AVSessionID: "99999999-9999-4999-8999-999999999999",
		ProfileID:   "claude",
		EventName:   "",
	}); err != nil {
		t.Fatal(err)
	}
	m.mu.RLock()
	recCount := len(m.records)
	m.mu.RUnlock()
	if recCount != 0 {
		t.Fatalf("ignored notification allocated %d record(s), want 0", recCount)
	}
	if evts := drainStateEvents(); len(evts) != 0 {
		t.Fatalf("ignored notification emitted unexpected SSE events: %+v", evts)
	}

	// 2. Live Claude pane exists before InspectPane has discovered AVSessionID yet.
	prePollLive := []LiveSessionInfo{{
		NodeKey:       "tmux:$50:1000",
		TmuxSessionID: "$50",
		TmuxCreatedAt: 1000,
		AgentPaneID:   "%50",
		AgentType:     "claude",
		ProfileID:     "claude",
		Title:         "claude-1",
	}}
	m.SyncLiveSessions(prePollLive)

	// 3. Pre-poll UserPromptSubmit (pre_invocation) arrives with TmuxPaneID="%50" -> binds cid1 immediately -> working!
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "claude",
		RawCID:      cid1,
		AVSessionID: cid1,
		ProfileID:   "claude",
		EventName:   "pre_invocation",
		TmuxPaneID:  "%50",
	}); err != nil {
		t.Fatal(err)
	}
	gotWork := m.GetNodeState("tmux:$50:1000", "$50", cid1, "claude")
	if gotWork.State != StateWorking || gotWork.AVSessionID != cid1 {
		t.Fatalf("expected working + hook-bound cid1, got %+v", gotWork)
	}
	evts := drainStateEvents()
	if len(evts) != 1 || evts[0].State != StateWorking || evts[0].AVSessionID != cid1 || evts[0].ShouldNotify {
		t.Fatalf("unexpected pre_invocation SSE event: %+v", evts)
	}

	// 4. Subsequent transient poll that still reports AVSessionID == "" must NOT clobber hook-bound cid1 or state!
	m.SyncLiveSessions(prePollLive)
	gotStillWork := m.GetNodeState("tmux:$50:1000", "$50", cid1, "claude")
	if gotStillWork.State != StateWorking || gotStillWork.AVSessionID != cid1 {
		t.Fatalf("transient empty poll clobbered hook-bound state: %+v", gotStillWork)
	}

	// 5. Subagent running inside the same pane (%50) with a DIFFERENT session_id must NOT hijack $50!
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "claude",
		RawCID:      subCID,
		AVSessionID: subCID,
		ProfileID:   "claude",
		EventName:   "stop",
		TmuxPaneID:  "%50",
	}); err != nil {
		t.Fatal(err)
	}
	if gotAfterSub := m.GetNodeState("tmux:$50:1000", "$50", cid1, "claude"); gotAfterSub.State != StateWorking {
		t.Fatalf("subagent hook hijacked parent $50 state: %+v", gotAfterSub)
	}
	if evts := drainStateEvents(); len(evts) != 0 {
		t.Fatalf("subagent hook emitted unexpected SSE events: %+v", evts)
	}

	// 6. Poll now confirms cid1 and upgrades nodeKey -> "av:<cid1>" while preserving StateWorking.
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:" + cid1,
		TmuxSessionID: "$50",
		TmuxCreatedAt: 1000,
		AgentPaneID:   "%50",
		AgentType:     "claude",
		ProfileID:     "claude",
		AVSessionID:   cid1,
		RawCID:        cid1,
		Title:         "Fix Claude",
	}})
	if gotUpgraded := m.GetNodeState("av:"+cid1, "$50", cid1, "claude"); gotUpgraded.State != StateWorking || gotUpgraded.NodeKey != "av:"+cid1 {
		t.Fatalf("expected upgraded av:<cid1> working state, got %+v", gotUpgraded)
	}

	// 7. PreToolUse AskUserQuestion -> waiting_input with ShouldNotify=true.
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "claude",
		RawCID:      cid1,
		AVSessionID: cid1,
		ProfileID:   "claude",
		EventName:   "pre_tool",
		ToolName:    "AskUserQuestion",
		WaitingHint: true,
		Detail:      "Which database?",
	}); err != nil {
		t.Fatal(err)
	}
	evts = drainStateEvents()
	if len(evts) != 1 || evts[0].State != StateWaitingInput || !evts[0].ShouldNotify || evts[0].Detail != "Which database?" {
		t.Fatalf("expected waiting_input notify event, got %+v", evts)
	}

	// 8. Stop -> done with ShouldNotify=true & UnreadDone=true.
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "claude",
		RawCID:      cid1,
		AVSessionID: cid1,
		ProfileID:   "claude",
		EventName:   "stop",
	}); err != nil {
		t.Fatal(err)
	}
	evts = drainStateEvents()
	if len(evts) != 1 || evts[0].State != StateDone || !evts[0].ShouldNotify || !evts[0].UnreadDone {
		t.Fatalf("expected done notify event, got %+v", evts)
	}

	// 9. SessionEnd -> idle with UnreadDone=false & ShouldNotify=false.
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "claude",
		RawCID:      cid1,
		AVSessionID: cid1,
		ProfileID:   "claude",
		EventName:   "session_end",
	}); err != nil {
		t.Fatal(err)
	}
	evts = drainStateEvents()
	if len(evts) != 1 || evts[0].State != StateIdle || evts[0].ShouldNotify || evts[0].UnreadDone {
		t.Fatalf("expected SessionEnd -> idle (no notify), got %+v", evts)
	}

	// 10. Legitimate conversation switch to a new non-empty cid2 resets cleanly.
	if err := m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "claude",
		RawCID:      cid1,
		AVSessionID: cid1,
		ProfileID:   "claude",
		EventName:   "stop",
	}); err != nil {
		t.Fatal(err)
	}
	m.SyncLiveSessions([]LiveSessionInfo{{
		NodeKey:       "av:" + cid2,
		TmuxSessionID: "$50",
		TmuxCreatedAt: 1000,
		AgentPaneID:   "%50",
		AgentType:     "claude",
		ProfileID:     "claude",
		AVSessionID:   cid2,
		RawCID:        cid2,
	}})
	if gotSwitched := m.GetNodeState("av:"+cid2, "$50", cid2, "claude"); gotSwitched.State != StateIdle || gotSwitched.UnreadDone {
		t.Fatalf("expected clean reset on switch to cid2, got %+v", gotSwitched)
	}

	cancel()
	m.Wait()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].SessionKey != "av:"+cid2 || rows[0].AVSessionID != cid2 {
		t.Fatalf("expected single persisted SQLite row for av:%s, got %+v", cid2, rows)
	}
}

func TestMarkUnread_IdleShellWorking_JumpFocusAndPersistence(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	now := time.Unix(1700010000, 0).UTC()
	m := NewMachine(st)
	m.SetNowFunc(func() time.Time { return now })
	runCtx, cancel := context.WithCancel(ctx)
	m.Start(runCtx)

	_, subCh, unsub := m.Subscribe()
	defer unsub()

	drainStateEvents := func() []StateChangedPayload {
		var out []StateChangedPayload
		for {
			select {
			case evt := <-subCh:
				if evt.Event == "state_changed" {
					if p, ok := evt.Data.(StateChangedPayload); ok {
						out = append(out, p)
					}
				}
			default:
				return out
			}
		}
	}

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "av:antigravity-cli:idle-1",
			TmuxSessionID: "$201",
			TmuxCreatedAt: 1000,
			AgentType:     "agy",
			ProfileID:     "agy",
			AVSessionID:   "antigravity-cli:idle-1",
			Title:         "Idle Agent",
			Project:       "agentmux",
		},
		{
			NodeKey:       "tmux:$202:1000",
			TmuxSessionID: "$202",
			TmuxCreatedAt: 1000,
			AgentType:     "shell",
			Title:         "Shell Terminal",
			Project:       "agentmux",
		},
		{
			NodeKey:       "av:antigravity-cli:work-3",
			TmuxSessionID: "$203",
			TmuxCreatedAt: 1000,
			AgentType:     "agy",
			ProfileID:     "agy",
			AVSessionID:   "antigravity-cli:work-3",
			Title:         "Working Agent",
			Project:       "agentmux",
		},
		{
			NodeKey:       "tmux:$204:1000",
			TmuxSessionID: "$204",
			TmuxCreatedAt: 1000,
			AgentType:     "shell",
			Title:         "Hidden Shell",
			Hidden:        true,
		},
	})

	// 1. Focus $201 first, then manually mark $201 as unread.
	m.SetFocus(ctx, "web-1", "av:antigravity-cli:idle-1", "$201")
	drainStateEvents()

	now = now.Add(time.Second)
	unread, st1, unreadDone, marked, found := m.MarkUnread(ctx, "av:antigravity-cli:idle-1", "$201")
	if !found || !marked || st1 != StateDone || !unreadDone || unread != 1 {
		t.Fatalf("MarkUnread($201) = (unread=%d, state=%q, unreadDone=%v, marked=%v, found=%v), want (1, done, true, true, true)", unread, st1, unreadDone, marked, found)
	}
	evts := drainStateEvents()
	if len(evts) != 1 || evts[0].TmuxSessionID != "$201" || evts[0].State != StateDone || !evts[0].UnreadDone || evts[0].UnreadCount != 1 || evts[0].ShouldNotify {
		t.Fatalf("unexpected MarkUnread SSE event for $201: %+v", evts)
	}
	if jt := m.JumpNext(); jt == nil || jt.TmuxSessionID != "$201" || jt.State != StateDone {
		t.Fatalf("JumpNext after MarkUnread($201) = %+v, want $201/done", jt)
	}

	// Idempotent second call does not double-count or emit duplicate SSE event.
	unread, st1, unreadDone, marked, found = m.MarkUnread(ctx, "av:antigravity-cli:idle-1", "$201")
	if !found || marked || st1 != StateDone || !unreadDone || unread != 1 {
		t.Fatalf("repeat MarkUnread($201) = (unread=%d, state=%q, unreadDone=%v, marked=%v, found=%v)", unread, st1, unreadDone, marked, found)
	}
	if evts := drainStateEvents(); len(evts) != 0 {
		t.Fatalf("expected no SSE event on idempotent MarkUnread, got %+v", evts)
	}

	// 2. Mark shell terminal $202 as unread -> unread_count becomes 2; JumpNext picks newer $202.
	now = now.Add(time.Second)
	unread, st2, unreadDone, marked, found := m.MarkUnread(ctx, "tmux:$202:1000", "$202")
	if !found || !marked || st2 != StateDone || !unreadDone || unread != 2 {
		t.Fatalf("MarkUnread($202) = (unread=%d, state=%q, unreadDone=%v, marked=%v, found=%v), want (2, done, true, true, true)", unread, st2, unreadDone, marked, found)
	}
	drainStateEvents()
	if jt := m.JumpNext(); jt == nil || jt.TmuxSessionID != "$202" {
		t.Fatalf("JumpNext after MarkUnread($202) = %+v, want $202", jt)
	}

	// Focusing $202 restores shell state (not idle) and decrements unread_count back to 1.
	unread, focusedState := m.SetFocus(ctx, "web-1", "tmux:$202:1000", "$202")
	if unread != 1 || focusedState != StateShell {
		t.Fatalf("SetFocus($202) = (unread=%d, state=%q), want (1, shell)", unread, focusedState)
	}

	// Mark $202 unread again and verify PTY Enter input also restores shell state.
	now = now.Add(time.Second)
	m.MarkUnread(ctx, "tmux:$202:1000", "$202")
	if m.UnreadCount() != 2 {
		t.Fatalf("expected UnreadCount = 2, got %d", m.UnreadCount())
	}
	m.HandlePTYInput("$202", []byte("\r"))
	if got := m.GetNodeState("tmux:$202:1000", "$202", "", "shell"); got.State != StateShell || got.UnreadDone {
		t.Fatalf("expected shell state after PTY Enter, got %+v", got)
	}
	if m.UnreadCount() != 1 {
		t.Fatalf("expected UnreadCount = 1 after PTY Enter on $202, got %d", m.UnreadCount())
	}

	// 3. Working session $203 marked unread keeps state=working with unread_done=true,
	// survives tool hooks, stays unread on stop (since focus lease was cleared),
	// and ClearPending preserves working while clearing unread_done.
	m.SetFocus(ctx, "web-2", "av:antigravity-cli:work-3", "$203")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:work-3",
		EventName:   "pre_invocation",
	})
	drainStateEvents()

	now = now.Add(time.Second)
	unread, st3, unreadDone, marked, found := m.MarkUnread(ctx, "av:antigravity-cli:work-3", "$203")
	if !found || !marked || st3 != StateWorking || !unreadDone || unread != 2 {
		t.Fatalf("MarkUnread($203 working) = (unread=%d, state=%q, unreadDone=%v, marked=%v, found=%v), want (2, working, true, true, true)", unread, st3, unreadDone, marked, found)
	}
	if jt := m.JumpNext(); jt == nil || jt.TmuxSessionID != "$203" {
		t.Fatalf("JumpNext should include working+unread $203, got %+v", jt)
	}

	// Tool hook while working preserves unread_done=true.
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:work-3",
		EventName:   "post_tool",
	})
	if got := m.GetNodeState("av:antigravity-cli:work-3", "$203", "antigravity-cli:work-3", "agy"); got.State != StateWorking || !got.UnreadDone {
		t.Fatalf("expected post_tool to preserve working+unread_done, got %+v", got)
	}

	// ClearPending on working+unread_done clears unread_done while keeping state=working.
	unread, clearedState, cleared := m.ClearPending(ctx, "av:antigravity-cli:work-3", "$203")
	if !cleared || clearedState != StateWorking || unread != 1 {
		t.Fatalf("ClearPending($203 working+unread) = (unread=%d, state=%q, cleared=%v), want (1, working, true)", unread, clearedState, cleared)
	}

	// Re-mark $203 working as unread (also clears focus lease) -> stop hook transitions to done/unread (not idle).
	m.SetFocus(ctx, "web-2", "av:antigravity-cli:work-3", "$203")
	now = now.Add(time.Second)
	m.MarkUnread(ctx, "av:antigravity-cli:work-3", "$203")
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:work-3",
		EventName:   "stop",
	})
	if got := m.GetNodeState("av:antigravity-cli:work-3", "$203", "antigravity-cli:work-3", "agy"); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("expected stop after MarkUnread to remain done+unread, got %+v", got)
	}

	// 4. Hidden session or mismatched tmuxID cannot be marked unread.
	if _, _, _, _, found := m.MarkUnread(ctx, "tmux:$204:1000", "$204"); found {
		t.Fatal("expected hidden session $204 MarkUnread to return found=false")
	}
	if _, _, _, _, found := m.MarkUnread(ctx, "av:antigravity-cli:idle-1", "$999"); found {
		t.Fatal("expected mismatched tmuxID $999 MarkUnread to return found=false")
	}

	// 5. Verify SQLite persistence survives machine reload.
	cancel()
	m.Wait()

	reloaded := NewMachine(st)
	if got := reloaded.GetNodeState("av:antigravity-cli:idle-1", "$201", "antigravity-cli:idle-1", "agy"); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("expected persisted unread state for $201 after reload, got %+v", got)
	}
}

func TestSetHighlighted_TogglePersistenceAndOrthogonality(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	m := NewMachine(st)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	m.SetNowFunc(func() time.Time { return now })
	m.Start(ctx)

	_, ch, unsub := m.Subscribe()
	defer unsub()
	drainStateEvents := func() []StateChangedPayload {
		var out []StateChangedPayload
		for {
			select {
			case ev := <-ch:
				if ev.Event == "state_changed" {
					if p, ok := ev.Data.(StateChangedPayload); ok {
						out = append(out, p)
					}
				}
			default:
				return out
			}
		}
	}

	m.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "tmux:$301:1000",
			TmuxSessionID: "$301",
			TmuxCreatedAt: 1000,
			AgentType:     "shell",
			Title:         "bg-watcher",
			Project:       "agentmux",
		},
		{
			NodeKey:       "av:antigravity-cli:hl-2",
			TmuxSessionID: "$302",
			TmuxCreatedAt: 1000,
			AVSessionID:   "antigravity-cli:hl-2",
			AgentType:     "agy",
			ProfileID:     "agy",
			Title:         "agent-with-bg",
			Project:       "agentmux",
		},
		{
			NodeKey:       "tmux:$303:1000",
			TmuxSessionID: "$303",
			TmuxCreatedAt: 1000,
			AgentType:     "shell",
			Title:         "hidden-shell",
			Hidden:        true,
		},
	})
	drainStateEvents()

	// 1. Highlight a quiet shell session: broadcasts state_changed with highlighted=true,
	// should_notify=false, keeps state="shell", unread_count=0, JumpNext=nil.
	unread, curState, hl, changed, found := m.SetHighlighted(ctx, "tmux:$301:1000", "$301", true)
	if !found || !changed || !hl || curState != StateShell || unread != 0 {
		t.Fatalf("SetHighlighted($301, true) = (unread=%d, state=%q, hl=%v, changed=%v, found=%v)", unread, curState, hl, changed, found)
	}
	evts := drainStateEvents()
	if len(evts) != 1 || evts[0].TmuxSessionID != "$301" || !evts[0].Highlighted || evts[0].State != StateShell || evts[0].ShouldNotify {
		t.Fatalf("unexpected SetHighlighted SSE event: %+v", evts)
	}
	if jt := m.JumpNext(); jt != nil {
		t.Fatalf("JumpNext should stay nil for highlighted shell, got %+v", jt)
	}

	// Repeat with same value is idempotent and emits no duplicate SSE event.
	unread, curState, hl, changed, found = m.SetHighlighted(ctx, "tmux:$301:1000", "$301", true)
	if !found || changed || !hl || curState != StateShell || unread != 0 {
		t.Fatalf("repeat SetHighlighted($301, true) = (unread=%d, state=%q, hl=%v, changed=%v, found=%v)", unread, curState, hl, changed, found)
	}
	if evts := drainStateEvents(); len(evts) != 0 {
		t.Fatalf("expected no SSE event on idempotent SetHighlighted, got %+v", evts)
	}

	// 2. Highlight an agent session and ensure focus, PTY input, hooks, MarkUnread, and ClearPending
	// never wipe the manual highlight flag.
	if _, _, hl, changed, found := m.SetHighlighted(ctx, "av:antigravity-cli:hl-2", "$302", true); !found || !changed || !hl {
		t.Fatalf("SetHighlighted($302, true) failed: hl=%v changed=%v found=%v", hl, changed, found)
	}
	drainStateEvents()

	m.SetFocus(ctx, "web-1", "av:antigravity-cli:hl-2", "$302")
	m.HandlePTYInput("$302", []byte("status\r"))
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:hl-2",
		EventName:   "pre_invocation",
	})
	_ = m.HandleHook(ctx, &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:hl-2",
		EventName:   "stop",
	})
	m.MarkUnread(ctx, "av:antigravity-cli:hl-2", "$302")
	m.ClearPending(ctx, "av:antigravity-cli:hl-2", "$302")
	if got := m.GetNodeState("av:antigravity-cli:hl-2", "$302", "antigravity-cli:hl-2", "agy"); !got.Highlighted || got.State != StateIdle || got.UnreadDone {
		t.Fatalf("expected manual highlight to survive focus/input/hooks/mark-unread/clear-pending, got %+v", got)
	}
	// Every broadcast during those transitions carried Highlighted=true.
	for _, ev := range drainStateEvents() {
		if ev.TmuxSessionID == "$302" && !ev.Highlighted {
			t.Fatalf("expected transition SSE event for $302 to carry Highlighted=true, got %+v", ev)
		}
	}

	// 3. SnapshotStates includes Highlighted=true.
	snap := m.SnapshotStates()
	if !snap["tmux:$301:1000"].Highlighted || !snap["av:antigravity-cli:hl-2"].Highlighted {
		t.Fatalf("expected SnapshotStates to carry highlighted=true, got %+v", snap)
	}

	// 4. Hidden session and mismatched tmuxID return found=false.
	if _, _, _, _, found := m.SetHighlighted(ctx, "tmux:$303:1000", "$303", true); found {
		t.Fatal("expected hidden session $303 SetHighlighted to return found=false")
	}
	if _, _, _, _, found := m.SetHighlighted(ctx, "tmux:$301:1000", "$999", true); found {
		t.Fatal("expected mismatched tmuxID $999 SetHighlighted to return found=false")
	}

	// 5. Turning highlight off clears it and emits highlighted=false.
	unread, curState, hl, changed, found = m.SetHighlighted(ctx, "av:antigravity-cli:hl-2", "$302", false)
	if !found || !changed || hl || curState != StateIdle || unread != 0 {
		t.Fatalf("SetHighlighted($302, false) = (unread=%d, state=%q, hl=%v, changed=%v, found=%v)", unread, curState, hl, changed, found)
	}
	evts = drainStateEvents()
	if len(evts) != 1 || evts[0].TmuxSessionID != "$302" || evts[0].Highlighted {
		t.Fatalf("expected highlighted=false SSE event, got %+v", evts)
	}

	// 6. Verify SQLite persistence survives machine reload, and resets when tmux session is recycled.
	cancel()
	m.Wait()

	reloaded := NewMachine(st)
	if got := reloaded.GetNodeState("tmux:$301:1000", "$301", "", "shell"); !got.Highlighted {
		t.Fatalf("expected persisted highlight for $301 after reload, got %+v", got)
	}
	if got := reloaded.GetNodeState("av:antigravity-cli:hl-2", "$302", "antigravity-cli:hl-2", "agy"); got.Highlighted {
		t.Fatalf("expected cleared highlight for $302 after reload, got %+v", got)
	}

	// Same $301 ID with a new TmuxCreatedAt (recycled tmux server) must reset highlighted to false.
	reloaded.SyncLiveSessions([]LiveSessionInfo{
		{
			NodeKey:       "tmux:$301:2000",
			TmuxSessionID: "$301",
			TmuxCreatedAt: 2000,
			AgentType:     "shell",
			Title:         "new-shell",
		},
	})
	if got := reloaded.GetNodeState("tmux:$301:2000", "$301", "", "shell"); got.Highlighted {
		t.Fatalf("expected recycled tmux session $301 to clear highlighted, got %+v", got)
	}
}
