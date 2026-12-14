package state

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
)

// Regression tests for the round-2 Batch 2 findings (dev-docs/code-review-bugs.md).

func drainEvents(ch <-chan SSEEvent) []SSEEvent {
	var out []SSEEvent
	for {
		select {
		case evt, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, evt)
		default:
			return out
		}
	}
}

func countTreeUpdated(evts []SSEEvent) int {
	n := 0
	for _, evt := range evts {
		if evt.Event == "tree_updated" {
			n++
		}
	}
	return n
}

func openTestStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

// startMachine starts m's persistence loop and returns a func that drains it.
func startMachine(m *Machine) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	m.Start(ctx)
	return func() {
		cancel()
		m.Wait()
	}
}

// R2-M-03: a Build/scan-driven sync must not absorb a topology change the poller
// has to broadcast.
func TestR2M03_BuildSyncDoesNotSwallowTopologyChange(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()
	ft := &fakeTmux{captures: map[string]string{}}
	a := LiveSessionInfo{NodeKey: "tmux:$1:100", TmuxSessionID: "$1", TmuxCreatedAt: 100, TmuxSessionName: "a", AgentType: "shell"}
	b := LiveSessionInfo{NodeKey: "tmux:$2:200", TmuxSessionID: "$2", TmuxCreatedAt: 200, TmuxSessionName: "b", AgentType: "shell"}

	_, ch, unsub := m.Subscribe()
	defer unsub()

	m.PollTick(ctx, ft, []LiveSessionInfo{a})
	// External `tmux new -s b`; a client GETs /api/tree first (Build -> sync).
	m.SyncLiveSessions([]LiveSessionInfo{a, b})
	if n := countTreeUpdated(drainEvents(ch)); n != 0 {
		t.Fatalf("Build-driven sync must not broadcast tree_updated itself, got %d", n)
	}
	m.PollTick(ctx, ft, []LiveSessionInfo{a, b})
	if n := countTreeUpdated(drainEvents(ch)); n != 1 {
		t.Fatalf("poller must still broadcast the new session once, got %d tree_updated", n)
	}
	m.PollTick(ctx, ft, []LiveSessionInfo{a, b})
	if n := countTreeUpdated(drainEvents(ch)); n != 0 {
		t.Fatalf("unchanged topology must not broadcast, got %d", n)
	}
}

// R2-M-03: before the poller's first tick, the first applied snapshot (e.g. the
// initial Build) seeds the baseline, so a change seen by the first tick is broadcast.
func TestR2M03_FirstBuildSeedsTopologyBaseline(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()
	a := LiveSessionInfo{NodeKey: "tmux:$1:100", TmuxSessionID: "$1", TmuxCreatedAt: 100, AgentType: "shell"}
	b := LiveSessionInfo{NodeKey: "tmux:$2:200", TmuxSessionID: "$2", TmuxCreatedAt: 200, AgentType: "shell"}
	_, ch, unsub := m.Subscribe()
	defer unsub()

	m.SyncLiveSessions([]LiveSessionInfo{a}) // initial Build
	m.PollTick(ctx, nil, []LiveSessionInfo{a, b})
	if n := countTreeUpdated(drainEvents(ch)); n != 1 {
		t.Fatalf("change after the seeding Build must be broadcast, got %d", n)
	}
}

// R2-M-03: a snapshot taken before a newer one was applied (Build spent seconds in
// AgentsView calls meanwhile) must not prune new sessions or roll back hook state.
func TestR2M03_StaleSnapshotIsRejected(t *testing.T) {
	st, _ := openTestStore(t)
	m := NewMachine(st)
	stop := startMachine(m)
	ctx := context.Background()
	a := LiveSessionInfo{NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentType: "agy"}
	b := LiveSessionInfo{NodeKey: "tmux:$2:2", TmuxSessionID: "$2", TmuxCreatedAt: 2, AgentType: "agy"}

	m.PollTick(ctx, nil, []LiveSessionInfo{a})
	buildSeq := m.BeginLiveSnapshot() // Build reads tmux: only $1 exists
	// ... while Build waits on AgentsView, $2 appears, the poller applies it and a
	// Stop hook marks it done.
	m.PollTick(ctx, nil, []LiveSessionInfo{a, b})
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "agy", EventName: "stop", TmuxSessionID: "$2"})
	if s := m.GetNodeState("", "$2", "", ""); s.State != StateDone || !s.UnreadDone {
		t.Fatalf("expected $2 done/unread, got %+v", s)
	}

	if applied := m.SyncLiveSessionsAt(buildSeq, []LiveSessionInfo{a}); applied {
		t.Fatal("stale Build snapshot must be rejected")
	}
	if s := m.GetNodeState("", "$2", "", ""); s.State != StateDone || !s.UnreadDone {
		t.Fatalf("stale snapshot rolled back $2: %+v", s)
	}
	if got := m.UnreadCount(); got != 1 {
		t.Fatalf("UnreadCount = %d, want 1", got)
	}
	m.PollTick(ctx, nil, []LiveSessionInfo{a, b})
	if s := m.GetNodeState("", "$2", "", ""); s.State != StateDone {
		t.Fatalf("$2 lost done after the next poll: %+v", s)
	}

	// A stale poller tick is dropped too (Build applied a newer snapshot first).
	pollSeq := m.BeginLiveSnapshot()
	m.SyncLiveSessions([]LiveSessionInfo{a, b})
	m.pollTick(ctx, nil, pollSeq, []LiveSessionInfo{a})
	if s := m.GetNodeState("", "$2", "", ""); s.State != StateDone {
		t.Fatalf("stale poller tick rolled back $2: %+v", s)
	}

	stop()
	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.TmuxSessionID == "$2" && r.State == StateDone && r.UnreadDone {
			found = true
		}
	}
	if !found {
		t.Fatalf("persisted done row of $2 was deleted by the stale snapshot: %+v", rows)
	}
}

// R2-M-04: tmux_created_at is persisted and restored, so a recycled tmux ID does not
// inherit the previous session's done/unread after a restart.
func TestR2M04_RestartRecycledTmuxIDResetsState(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()

	m := NewMachine(st)
	stop := startMachine(m)
	m.SyncLiveSessions([]LiveSessionInfo{{NodeKey: "av:cid-old", TmuxSessionID: "$5", TmuxCreatedAt: 1000, AgentType: "claude", AVSessionID: "cid-old"}})
	if _, _, _, marked, found := m.MarkUnread(ctx, "av:cid-old", "$5"); !marked || !found {
		t.Fatal("mark unread failed")
	}
	stop()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil || len(rows) != 1 || rows[0].TmuxCreatedAt != 1000 {
		t.Fatalf("expected persisted tmux_created_at=1000, got %+v err=%v", rows, err)
	}

	// agentmux restarts after the tmux server restarted: $5 now belongs to a fresh
	// session whose AV ID is not detected yet.
	m2 := NewMachine(st)
	stop2 := startMachine(m2)
	defer stop2()
	m2.SyncLiveSessions([]LiveSessionInfo{{NodeKey: "tmux:$5:2000", TmuxSessionID: "$5", TmuxCreatedAt: 2000, AgentType: "claude"}})
	s := m2.GetNodeState("tmux:$5:2000", "$5", "", "claude")
	if s.State != StateIdle || s.UnreadDone {
		t.Fatalf("recycled tmux id inherited stale state: %+v", s)
	}
	if got := m2.UnreadCount(); got != 0 {
		t.Fatalf("UnreadCount = %d, want 0", got)
	}
	if jump := m2.JumpNext(); jump != nil {
		t.Fatalf("JumpNext must not target the fresh session: %+v", jump)
	}
}

// R2-M-04: legacy rows (no tmux_created_at) fall back to the "tmux:$id:<created>" key,
// and legacy av:-keyed rows get the column filled in on first sync.
func TestR2M04_LegacyRowsWithoutCreatedAt(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()
	for _, r := range []struct{ key, av, tmux, state string }{
		{"tmux:$7:1000", "", "$7", "done"},
		{"av:cid-legacy", "cid-legacy", "$8", "waiting_input"},
	} {
		if _, err := st.DB().ExecContext(ctx,
			`INSERT INTO runtime_states (session_key, av_session_id, tmux_session_id, agent_type, profile_id, state, detail, unread_done)
			 VALUES (?, ?, ?, 'other', '', ?, '', 1)`, r.key, r.av, r.tmux, r.state); err != nil {
			t.Fatal(err)
		}
	}

	m := NewMachine(st)
	stop := startMachine(m)
	m.SyncLiveSessions([]LiveSessionInfo{
		{NodeKey: "tmux:$7:3000", TmuxSessionID: "$7", TmuxCreatedAt: 3000, AgentType: "other"},
		{NodeKey: "av:cid-legacy", TmuxSessionID: "$8", TmuxCreatedAt: 1500, AgentType: "agy", AVSessionID: "cid-legacy"},
	})
	if s := m.GetNodeState("", "$7", "", ""); s.State != StateOther || s.UnreadDone {
		t.Fatalf("legacy tmux:-keyed row was not recognised as recycled: %+v", s)
	}
	if s := m.GetNodeState("", "$8", "", ""); s.State != StateWaitingInput {
		t.Fatalf("legacy av:-keyed row for the same session must keep its state: %+v", s)
	}
	stop()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TmuxSessionID == "$8" && r.TmuxCreatedAt != 1500 {
			t.Fatalf("legacy row did not get tmux_created_at filled in: %+v", r)
		}
	}
}

func TestR2M04_TmuxCreatedAtFromKey(t *testing.T) {
	cases := []struct {
		key, tmux string
		want      int64
	}{
		{"tmux:$5:1000", "$5", 1000},
		{"tmux:$5:1000", "", 1000},
		{"tmux:$5:1000", "$6", 0},
		{"tmux:$5", "$5", 0},
		{"tmux:$5:abc", "$5", 0},
		{"av:cid", "$5", 0},
		{"", "$5", 0},
	}
	for _, c := range cases {
		if got := tmuxCreatedAtFromKey(c.key, c.tmux); got != c.want {
			t.Errorf("tmuxCreatedAtFromKey(%q, %q) = %d, want %d", c.key, c.tmux, got, c.want)
		}
	}
}

// R2-M-05: one poll that detects the agent but not its AV ID must not reset
// done/unread/hasHooks nor drop the AV binding; a sustained miss still does.
func TestR2M05_TransientAVMissKeepsState(t *testing.T) {
	now := time.Unix(1700100000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()
	const cid = "11111111-2222-3333-4444-555555555555"
	withAV := LiveSessionInfo{NodeKey: "av:" + cid, TmuxSessionID: "$8", TmuxCreatedAt: 8, AgentType: "claude", AVSessionID: cid}
	noAV := LiveSessionInfo{NodeKey: "tmux:$8:8", TmuxSessionID: "$8", TmuxCreatedAt: 8, AgentType: "claude"}

	m.SyncLiveSessions([]LiveSessionInfo{withAV})
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: cid, EventName: "stop"})

	now = now.Add(2 * time.Second)
	m.SyncLiveSessions([]LiveSessionInfo{noAV})
	s := m.GetNodeState("", "$8", "", "")
	if s.State != StateDone || !s.UnreadDone || s.AVSessionID != cid {
		t.Fatalf("one transient AV-less poll reset the session: %+v", s)
	}
	// Hooks still resolve the session through the preserved AV binding.
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: cid, EventName: "pre_invocation"})
	if s := m.GetNodeState("", "$8", "", ""); s.State != StateWorking {
		t.Fatalf("hook after transient miss did not reach the session: %+v", s)
	}
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: cid, EventName: "stop"})

	now = now.Add(2 * time.Second)
	m.SyncLiveSessions([]LiveSessionInfo{withAV})
	if s := m.GetNodeState("", "$8", "", ""); s.State != StateDone || !s.UnreadDone || s.NodeKey != "av:"+cid {
		t.Fatalf("state lost after the AV came back: %+v", s)
	}
	m.mu.RLock()
	hasHooks := m.byTmux["$8"].hasHooks
	m.mu.RUnlock()
	if !hasHooks {
		t.Fatal("transient miss cleared hasHooks")
	}

	// Sustained miss: reset only after avMissResetPolls syncs spanning avMissResetAfter.
	for i := 0; i < avMissResetPolls; i++ {
		now = now.Add(time.Second)
		m.SyncLiveSessions([]LiveSessionInfo{noAV})
		if s := m.GetNodeState("", "$8", "", ""); s.State != StateDone {
			t.Fatalf("reset too early after %d misses within %v: %+v", i+1, avMissResetAfter, s)
		}
	}
	now = now.Add(avMissResetAfter)
	m.SyncLiveSessions([]LiveSessionInfo{noAV})
	if s := m.GetNodeState("", "$8", "", ""); s.State != StateIdle || s.UnreadDone || s.AVSessionID != "" {
		t.Fatalf("sustained AV loss must reset the session: %+v", s)
	}
}

// R2-M-05: genuine changes still reset at once.
func TestR2M05_GenuineChangesResetImmediately(t *testing.T) {
	now := time.Unix(1700200000, 0).UTC()
	m := NewMachine(nil)
	m.SetNowFunc(func() time.Time { return now })
	ctx := context.Background()
	const cid1, cid2 = "cid-one", "cid-two"
	withAV := func(id string) LiveSessionInfo {
		return LiveSessionInfo{NodeKey: "av:" + id, TmuxSessionID: "$9", TmuxCreatedAt: 9, AgentType: "claude", AVSessionID: id}
	}

	// Conversation switch (new non-empty AV ID).
	m.SyncLiveSessions([]LiveSessionInfo{withAV(cid1)})
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: cid1, EventName: "stop"})
	m.SyncLiveSessions([]LiveSessionInfo{withAV(cid2)})
	if s := m.GetNodeState("", "$9", "", ""); s.State != StateIdle || s.UnreadDone || s.AVSessionID != cid2 {
		t.Fatalf("conversation switch must reset immediately: %+v", s)
	}

	// Back to shell.
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: cid2, EventName: "stop"})
	m.SyncLiveSessions([]LiveSessionInfo{{NodeKey: "tmux:$9:9", TmuxSessionID: "$9", TmuxCreatedAt: 9, AgentType: "shell"}})
	if s := m.GetNodeState("", "$9", "", ""); s.State != StateShell || s.UnreadDone || s.AVSessionID != "" {
		t.Fatalf("return to shell must reset immediately: %+v", s)
	}

	// Different agent type without AV ID (claude -> agy).
	m.SyncLiveSessions([]LiveSessionInfo{withAV(cid1)})
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: cid1, EventName: "stop"})
	m.SyncLiveSessions([]LiveSessionInfo{{NodeKey: "tmux:$9:9", TmuxSessionID: "$9", TmuxCreatedAt: 9, AgentType: "agy"}})
	if s := m.GetNodeState("", "$9", "", ""); s.State != StateIdle || s.UnreadDone || s.AVSessionID != "" {
		t.Fatalf("agent type change must reset immediately: %+v", s)
	}
}

// R2-M-06 (state side): Claude's idle_prompt reminder must not flip a focused,
// already-idle session into waiting_input or notify.
func TestR2M06_ClaudeIdlePromptIgnored(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()
	const cid = "11111111-2222-4333-8444-555555555555"
	m.SyncLiveSessions([]LiveSessionInfo{{NodeKey: "av:" + cid, TmuxSessionID: "$7", TmuxCreatedAt: 1, AgentType: "claude", AVSessionID: cid}})
	m.SetFocus(ctx, "c1", "av:"+cid, "$7")
	cp := provider.NewClaudeProvider("/nonexistent")
	sig, err := cp.ParseHook([]byte(`{"hook_event_name":"Stop","session_id":"` + cid + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = m.HandleHook(ctx, sig)
	if s := m.GetNodeState("", "$7", "", ""); s.State != StateIdle {
		t.Fatalf("expected idle after focused stop, got %s", s.State)
	}
	_, ch, unsub := m.Subscribe()
	defer unsub()
	sig, err = cp.ParseHook([]byte(`{"hook_event_name":"Notification","session_id":"` + cid + `","notification_type":"idle_prompt","message":"Claude is waiting for your input"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = m.HandleHook(ctx, sig)
	if s := m.GetNodeState("", "$7", "", ""); s.State != StateIdle {
		t.Fatalf("idle_prompt changed state to %s", s.State)
	}
	if evts := drainEvents(ch); len(evts) != 0 {
		t.Fatalf("idle_prompt emitted events: %+v", evts)
	}
}

// R2-L-10: a restored "working" hooked session that missed its Stop hook while
// AgentMux was down is re-verified instead of staying working forever.
func TestR2L10_RestoredWorkingIsReverified(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()
	// Rows are loaded by NewMachine with the real clock, so the fake clock starts there.
	now := time.Now().UTC()

	m := NewMachine(st)
	stop := startMachine(m)
	live := []LiveSessionInfo{
		{NodeKey: "av:cid-a", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentPaneID: "%1", AgentType: "agy", AVSessionID: "cid-a"},
		{NodeKey: "av:cid-b", TmuxSessionID: "$2", TmuxCreatedAt: 2, AgentPaneID: "%2", AgentType: "claude", AVSessionID: "cid-b"},
	}
	m.SyncLiveSessions(live)
	for _, id := range []string{"cid-a", "cid-b"} {
		agent := "agy"
		if id == "cid-b" {
			agent = "claude"
		}
		_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: agent, AVSessionID: id, EventName: "pre_invocation"})
	}
	stop()

	rows, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if !r.HasHooks || r.State != StateWorking {
			t.Fatalf("expected persisted working + has_hooks, got %+v", r)
		}
	}

	// Restart. Both Stop hooks were lost while AgentMux was down.
	m2 := NewMachine(st)
	m2.SetNowFunc(func() time.Time { return now })
	stop2 := startMachine(m2)
	defer stop2()
	ft := &fakeTmux{captures: map[string]string{"%1": "agy idle prompt", "%2": "claude idle prompt"}}
	m2.PollTick(ctx, ft, live)
	for _, tmuxID := range []string{"$1", "$2"} {
		if s := m2.GetNodeState("", tmuxID, "", ""); s.State != StateWorking {
			t.Fatalf("%s: restored state should start as working, got %+v", tmuxID, s)
		}
	}
	// $2 is still running: its spinner keeps changing the pane; $1's pane is static.
	for i := 0; i*2 <= int(restoredWorkingQuietAfter/time.Second); i++ {
		now = now.Add(2 * time.Second)
		ft.captures["%2"] = "✻ Thinking… (" + strings.Repeat("s", i+1) + ")"
		m2.PollTick(ctx, ft, live)
		if s := m2.GetNodeState("", "$2", "", ""); s.State != StateWorking {
			t.Fatalf("restored hooked claude with a live spinner must stay working (no Layer 3 misfire): %+v", s)
		}
	}
	if s := m2.GetNodeState("", "$1", "", ""); s.State != StateDone || !s.UnreadDone {
		t.Fatalf("restored working with a static pane must become done+unread, got %+v", s)
	}
	if s := m2.GetNodeState("", "$2", "", ""); s.State != StateWorking {
		t.Fatalf("$2 pane changed within the window and must stay working: %+v", s)
	}

	// A hook proving $1 is in fact still running clears the inferred unread.
	_ = m2.HandleHook(ctx, &provider.HookSignal{AgentType: "agy", AVSessionID: "cid-a", EventName: "post_tool"})
	if s := m2.GetNodeState("", "$1", "", ""); s.State != StateWorking || s.UnreadDone {
		t.Fatalf("hook after inferred done must clear the inferred unread: %+v", s)
	}
	// $2 receives a hook: no more re-verification, even if its pane goes static.
	_ = m2.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: "cid-b", EventName: "post_tool"})
	now = now.Add(2 * restoredWorkingQuietAfter)
	m2.PollTick(ctx, ft, live)
	m2.PollTick(ctx, ft, live)
	if s := m2.GetNodeState("", "$2", "", ""); s.State != StateWorking {
		t.Fatalf("live hooks must own the state again: %+v", s)
	}
}

// R2-L-10: has_hooks is persisted even when the first hook leaves the state unchanged.
func TestR2L10_HasHooksPersistedWithoutStateChange(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()
	m := NewMachine(st)
	stop := startMachine(m)
	m.SyncLiveSessions([]LiveSessionInfo{{NodeKey: "av:cid", TmuxSessionID: "$3", TmuxCreatedAt: 3, AgentType: "claude", AVSessionID: "cid"}})
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: "cid", EventName: "session_start"})
	stop()

	m2 := NewMachine(st)
	m2.mu.RLock()
	rec := m2.byTmux["$3"]
	m2.mu.RUnlock()
	if rec == nil || !rec.hasHooks || rec.tmuxCreatedAt != 3 {
		t.Fatalf("expected restored hasHooks/tmuxCreatedAt, got %+v", rec)
	}
}

// R2-L-11: a subscriber that falls behind is closed (so its SSE client reconnects and
// resyncs) instead of silently losing events; others are unaffected.
func TestR2L11_SlowSubscriberIsClosed(t *testing.T) {
	m := NewMachine(nil)
	_, slow, cancelSlow := m.Subscribe()
	_, fast, cancelFast := m.Subscribe()
	defer cancelFast()

	received := 0
	for i := 0; i < subscriberBuffer+10; i++ {
		m.BroadcastTreeUpdated("tick")
		for {
			select {
			case <-fast:
				received++
				continue
			default:
			}
			break
		}
	}
	if received != subscriberBuffer+10 {
		t.Fatalf("fast subscriber received %d events, want %d", received, subscriberBuffer+10)
	}

	n := 0
	closed := false
	for !closed {
		select {
		case _, ok := <-slow:
			if !ok {
				closed = true
				continue
			}
			n++
		case <-time.After(time.Second):
			t.Fatalf("slow subscriber was not closed after overflow (read %d buffered events)", n)
		}
	}
	if n != subscriberBuffer {
		t.Fatalf("slow subscriber should first drain its %d buffered events, got %d", subscriberBuffer, n)
	}
	cancelSlow() // must not double-close
	m.BroadcastTreeUpdated("after")
	select {
	case <-fast:
	default:
		t.Fatal("fast subscriber stopped receiving after the slow one was dropped")
	}
}

// R2-L-14: Layer 3 activity must keep a manual unread mark.
func TestR2L14_Layer3PreservesManualUnread(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()
	ft := &fakeTmux{captures: map[string]string{"%1": "frame-0"}}
	info := LiveSessionInfo{NodeKey: "tmux:$3:3", TmuxSessionID: "$3", TmuxCreatedAt: 3, AgentType: "other", AgentPaneID: "%1", ActivityAt: 100}
	m.PollTick(ctx, ft, []LiveSessionInfo{info})
	info.ActivityAt++
	m.PollTick(ctx, ft, []LiveSessionInfo{info}) // baseline capture
	if _, _, _, marked, _ := m.MarkUnread(ctx, "tmux:$3:3", "$3"); !marked {
		t.Fatal("mark unread failed")
	}
	for i := 0; i < 3; i++ {
		info.ActivityAt++
		ft.captures["%1"] = "frame-" + string(rune('a'+i))
		m.PollTick(ctx, ft, []LiveSessionInfo{info})
	}
	s := m.GetNodeState("", "$3", "", "")
	if s.State != StateWorking || !s.UnreadDone {
		t.Fatalf("Layer 3 activity wiped the manual unread mark: %+v", s)
	}
	if got := m.UnreadCount(); got != 1 {
		t.Fatalf("UnreadCount = %d, want 1", got)
	}
	if jump := m.JumpNext(); jump == nil || jump.TmuxSessionID != "$3" {
		t.Fatalf("JumpNext must still reach the marked session: %+v", jump)
	}
}

type hangingCaptureTmux struct{ fakeTmux }

func (h *hangingCaptureTmux) CapturePane(ctx context.Context, _ string, _ int) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// R2-L-12: a hung capture-pane must not stall the poll loop.
func TestR2L12_PollTickBoundsCapturePane(t *testing.T) {
	old := pollCaptureTimeout
	pollCaptureTimeout = 50 * time.Millisecond
	defer func() { pollCaptureTimeout = old }()

	m := NewMachine(nil)
	// A hook-less claude is Layer 3 eligible, so an activity change forces a capture.
	live := []LiveSessionInfo{{NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentPaneID: "%1", AgentType: "claude", ActivityAt: 1}}
	m.SyncLiveSessions(live)
	live[0].ActivityAt = 2 // force a capture
	done := make(chan struct{})
	go func() {
		m.PollTick(context.Background(), &hangingCaptureTmux{}, live)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("PollTick blocked on a hung capture-pane")
	}
}

// R2-M-03: snapshots read before an authoritative kill / collapse are stale.
func TestR2M03_KillAndHideInvalidateOlderSnapshots(t *testing.T) {
	m := NewMachine(nil)
	a := LiveSessionInfo{NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentType: "shell"}
	b := LiveSessionInfo{NodeKey: "tmux:$2:2", TmuxSessionID: "$2", TmuxCreatedAt: 2, AgentType: "shell"}
	m.SyncLiveSessions([]LiveSessionInfo{a, b})

	seq := m.BeginLiveSnapshot() // Build reads tmux while $2 still exists
	m.RemoveTmuxSession("$2")    // user kills $2
	if m.SyncLiveSessionsAt(seq, []LiveSessionInfo{a, b}) {
		t.Fatal("snapshot read before the kill must be rejected")
	}
	m.mu.RLock()
	_, resurrected := m.byTmux["$2"]
	m.mu.RUnlock()
	if resurrected {
		t.Fatal("stale snapshot resurrected the killed session")
	}

	seq = m.BeginLiveSnapshot()
	m.SetSessionHidden("$1", true)
	if m.SyncLiveSessionsAt(seq, []LiveSessionInfo{a}) {
		t.Fatal("snapshot read before collapsing must be rejected")
	}
	m.mu.RLock()
	hidden := m.byTmux["$1"].hidden
	m.mu.RUnlock()
	if !hidden {
		t.Fatal("stale snapshot reverted the hidden flag")
	}
}
