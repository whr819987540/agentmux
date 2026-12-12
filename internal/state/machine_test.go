package state

import (
	"context"
	"path/filepath"
	"strings"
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
func (f *fakeTmux) RenameSession(context.Context, string, string) error        { return nil }
func (f *fakeTmux) KillSession(context.Context, string) error                  { return nil }
func (f *fakeTmux) SendKeysLiteral(context.Context, string, string) error      { return nil }
func (f *fakeTmux) SendKeys(context.Context, string, ...string) error          { return nil }
func (f *fakeTmux) SetOption(context.Context, string, string, string) error    { return nil }
func (f *fakeTmux) Bin() string                                                { return "tmux" }
func (f *fakeTmux) Socket() string                                             { return "" }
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

	// Layer 3: PTY stdout burst on non-hooked claude -> working -> 5s quiet -> done
	m.HandlePTYOutput("$20", []byte(strings.Repeat("a", 40)))
	if got := m.GetNodeState("tmux:$20:100", "$20", "", "claude"); got.State != StateWorking {
		t.Fatalf("expected claude -> working on stdout burst, got %+v", got)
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
	// updates baseline silently so the following PollTick does NOT emit a spurious tree_updated.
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
