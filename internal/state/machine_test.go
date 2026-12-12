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
	m.HandlePTYOutput("$20", []byte(strings.Repeat("x", 40)))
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
