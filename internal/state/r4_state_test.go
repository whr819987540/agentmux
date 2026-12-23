package state

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
)

// R4-state-03 screens: Claude Code 2.1.357 in fullscreen mode with a status line, as
// captured against a mock API. Only the frame matters; the text is a placeholder.
const (
	r4PromptLine  = "❯ run the tests"
	r4Interrupted = "  ⎿ \u00a0Interrupted · What should Claude do instead?"
	r4TurnEnd     = "✻ Sautéed for 39s · done 10:53 AM"
	r4Spinner     = "· Shimmying… (2s · ↓ 5 tokens)"
	r4Hint        = " · esc to interrupt"
)

// r4Screen is the transcript, the input box holding input, a status line showing clock
// and the mode line followed by hint.
func r4Screen(input, clock, hint string, transcript ...string) string {
	lines := append([]string{" ▝▝   ▝▝   ~/proj"}, transcript...)
	lines = append(lines, "", "", "", strings.Repeat(" ", 60)+"◐ medium · /effort", claudeRule, "❯\u00a0"+input, claudeRule,
		"  Model ~/proj "+clock, "  ⏵⏵ auto mode on (shift+tab to cycle)"+hint)
	return strings.Join(lines, "\n") + "\n"
}

// hookedClaudeFixture drives one hooked Claude session through hooks and PollTick.
type hookedClaudeFixture struct {
	*layer3Fixture
	events <-chan SSEEvent
}

func newHookedClaudeFixture(t *testing.T) *hookedClaudeFixture {
	f := &hookedClaudeFixture{layer3Fixture: newLayer3Fixture(t, "claude", r4Screen("", "10:00:00", ""))}
	f.live[0].NodeKey, f.live[0].AVSessionID = "av:cid", "cid"
	f.live[0].ActivityAt, f.live[0].InputAt = f.now.Unix()-100, f.now.Unix()-100
	f.m.SyncLiveSessions(f.live)
	_, events, cancel := f.m.Subscribe()
	t.Cleanup(cancel)
	f.events = events
	return f
}

func (f *hookedClaudeFixture) hook(sig provider.HookSignal) {
	f.t.Helper()
	sig.AgentType, sig.AVSessionID = "claude", "cid"
	if err := f.m.HandleHook(f.ctx, &sig); err != nil {
		f.t.Fatal(err)
	}
}

// show polls every 2 s for d with screen on the pane; the window's activity follows the
// screen's changes, and input means the user typed right before the first of them.
func (f *hookedClaudeFixture) show(screen string, d time.Duration, input bool) {
	f.t.Helper()
	if f.ft.captures["%1"] != screen {
		f.live[0].ActivityAt = f.now.Unix() + 1
	}
	if input {
		f.live[0].InputAt = f.now.Unix() + 1
	}
	for elapsed := time.Duration(0); elapsed < d; elapsed += 2 * time.Second {
		f.tick(screen, false)
	}
}

func (f *hookedClaudeFixture) want(state string, unread bool, when string) {
	f.t.Helper()
	if got := f.m.GetNodeState("av:cid", "$1", "cid", "claude"); got.State != state || got.UnreadDone != unread {
		f.t.Fatalf("%s: state = %s (unread %v), want %s (unread %v)", when, got.State, got.UnreadDone, state, unread)
	}
}

// wantSilent fails if any event since the last call asked for a notification.
func (f *hookedClaudeFixture) wantSilent(when string) {
	f.t.Helper()
	for len(f.events) > 0 {
		if p, ok := (<-f.events).Data.(StateChangedPayload); ok && p.ShouldNotify {
			f.t.Fatalf("%s: notified %+v", when, p)
		}
	}
}

func (f *hookedClaudeFixture) drain() {
	for len(f.events) > 0 {
		<-f.events
	}
}

var (
	r4Working    = provider.HookSignal{EventName: "pre_invocation"}
	r4Permission = provider.HookSignal{EventName: "pre_tool", WaitingHint: true, Detail: "make test"}
)

// R4-state-03: Esc during a turn runs no hook. The session leaves working once the
// screen has said so for a while, without a notification or an unread mark.
func TestR4State03_InterruptedTurnBecomesIdle(t *testing.T) {
	f := newHookedClaudeFixture(t)
	f.hook(r4Working)
	f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, r4Spinner), 4*time.Second, false)
	over := r4Screen("", "10:00:00", "", r4PromptLine, r4Interrupted)
	f.show(over, 12*time.Second, true)
	f.want(StateWorking, false, "right after Esc")
	// The status line's clock keeps changing; the transcript does not.
	f.show(r4Screen("", "10:00:05", "", r4PromptLine, r4Interrupted), 8*time.Second, false)
	f.want(StateIdle, false, "after the interrupt")
	f.wantSilent("interrupt")

	// The next turn is a normal one again.
	f.hook(r4Working)
	f.hook(provider.HookSignal{EventName: "stop"})
	f.want(StateDone, true, "next turn")
}

// R4-state-03: Esc before the first output takes the prompt back into the input box and
// leaves the previous turn's end on screen.
func TestR4State03_EscBeforeAnyOutputBecomesIdle(t *testing.T) {
	f := newHookedClaudeFixture(t)
	f.hook(r4Working)
	f.show(r4Screen("", "10:00:00", r4Hint, "● All done.", r4TurnEnd, r4PromptLine, "* Tinkering…"), 4*time.Second, false)
	f.show(r4Screen("run the tests", "10:00:00", "", "● All done.", r4TurnEnd), 20*time.Second, true)
	f.want(StateIdle, false, "after Esc")
}

// R4-state-03: a running turn whose screen stands still must not be taken for a finished
// one, however long it lasts.
func TestR4State03_QuietScreenOfARunningTurnStaysWorking(t *testing.T) {
	jump := "  line 63" + strings.Repeat(" ", 30) + "Jump to bottom (ctrl+end) ↓"
	for name, screen := range map[string]string{
		"API stalls in the middle of an answer":      r4Screen("", "10:00:00", r4Hint, r4PromptLine, "● line 1", "  line 2"),
		"transcript scrolled up":                     r4Screen("", "10:00:00", r4Hint, r4TurnEnd, "  line 62", jump),
		"scrolled up with a draft":                   r4Screen("and then", "10:00:00", "", r4TurnEnd, "  line 62", jump),
		"scrolled up to the end of the last turn":    r4Screen("and then", "10:00:00", "", r4TurnEnd+strings.Repeat(" ", 12)+"Jump to bottom (ctrl+end) ↓"),
		"the same in a narrow pane":                  r4Screen("and then", "10:00:00", "", "✻ Sautéed for 39s · done Jump to bottom (ctrl+end) ↓"),
		"stalled with a draft":                       r4Screen("and then", "10:00:00", "", r4PromptLine, "● line 1", "  line 2"),
		"frozen spinner with a draft":                r4Screen("and then", "10:00:00", "", r4PromptLine, r4Spinner, "  ⎿  Tip: Use /memory"),
		"background tasks still running":             r4Screen("", "10:00:00", " · 1 shell", "● All done.", "✻ Sautéed for 1s · done 10:56 AM · 1 shell still running"),
		"no input box (an unknown full-screen view)": "● Bash(make test)\n  ⎿  Running…\n",
		"a pane too narrow for the hint":             strings.ReplaceAll(r4Screen("", "10:00:00", "", "● line 1"), claudeRule, claudeRule[:30*len("─")]),
	} {
		t.Run(name, func(t *testing.T) {
			f := newHookedClaudeFixture(t)
			f.hook(r4Working)
			f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, r4Spinner), 4*time.Second, false)
			f.show(screen, 10*time.Minute, true)
			f.want(StateWorking, false, "quiet running turn")
		})
	}
}

// #16: a turn that ended with background tasks or crons keeps the session working on
// purpose, although its screen says the turn is over, also across an interrupted turn.
func TestR4State03_BackgroundTasksKeepTheSessionWorking(t *testing.T) {
	f := newHookedClaudeFixture(t)
	f.hook(r4Working)
	f.hook(provider.HookSignal{EventName: "stop", NotFullyIdle: true})
	over := r4Screen("", "10:00:00", "", "● All done.", r4TurnEnd)
	f.show(over, 10*time.Minute, false)
	f.want(StateWorking, false, "background tasks pending")

	f.hook(r4Working)
	f.show(r4Screen("", "10:00:00", "", r4PromptLine, r4Interrupted), 10*time.Minute, true)
	f.want(StateWorking, false, "interrupted with background tasks pending")

	// The task finishes: Claude Code runs a turn for it, whose Stop has none left.
	f.hook(r4Working)
	f.hook(provider.HookSignal{EventName: "stop"})
	f.want(StateDone, true, "background task finished")
	f.hook(r4Working)
	f.show(r4Screen("", "10:00:00", "", r4PromptLine, r4Interrupted), 20*time.Second, true)
	f.want(StateIdle, false, "interrupted with nothing in the background")
}

// R4-state-03: a Stop hook lost to the forwarder's timeout leaves the turn's end on
// screen. Nobody was there, so it shows as unread, like Layer 3's turns: no notification,
// and a hook proving otherwise takes the inferred mark back.
func TestR4State03_LostStopBecomesPassiveDone(t *testing.T) {
	f := newHookedClaudeFixture(t)
	f.hook(r4Working)
	f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, r4Spinner), 4*time.Second, false)
	f.show(r4Screen("", "10:00:00", "", r4PromptLine, "● All done.", r4TurnEnd), 14*time.Second, false)
	f.want(StateWorking, false, "within the quiet window")
	f.tick(f.ft.captures["%1"], false)
	f.tick(f.ft.captures["%1"], false)
	f.want(StateDone, true, "lost Stop")
	f.wantSilent("lost Stop")
	f.hook(provider.HookSignal{EventName: "post_tool"})
	f.want(StateWorking, false, "a late hook of a running turn")
}

// R4-state-03: failed captures are no evidence, and a hook restarts the wait.
func TestR4State03_QuietTimeNeedsCapturesAndNoHooks(t *testing.T) {
	f := newHookedClaudeFixture(t)
	over := r4Screen("", "10:00:00", "", r4PromptLine, r4Interrupted)
	f.hook(r4Working)
	f.show(over, 10*time.Second, true)
	f.ft.captures = map[string]string{"%1": ""}
	for i := 0; i < 30; i++ {
		f.live[0].ActivityAt++
		f.tick("", false)
	}
	f.want(StateWorking, false, "captures failing")
	f.live[0].ActivityAt++
	f.tick(over, false)
	f.want(StateWorking, false, "first capture after a gap")
	for i := 0; i < 5; i++ {
		f.tick(over, false)
	}
	f.hook(provider.HookSignal{EventName: "post_tool"}) // a parallel tool still reports
	for i := 0; i < 6; i++ {
		f.tick(over, false)
	}
	f.want(StateWorking, false, "12 s after a hook")
	for i := 0; i < 4; i++ {
		f.tick(over, false)
	}
	f.want(StateIdle, false, "20 s after the last hook")
}

// R4-state-03: turning a permission dialog down (Esc, "No") runs no hook, and neither
// does approving it before the command has finished.
func TestR4State03_AnsweredDialogLeavesWaitingInput(t *testing.T) {
	t.Run("rejected", func(t *testing.T) {
		f := newHookedClaudeFixture(t)
		f.hook(r4Working)
		f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, r4Spinner), 4*time.Second, false)
		f.hook(r4Permission)
		f.show(claudeBashPermission(1), time.Minute, false)
		f.want(StateWaitingInput, false, "dialog on screen")
		f.show(claudeBashPermission(3), 4*time.Second, true)
		f.want(StateWaitingInput, false, "moving through the options")
		f.drain()
		f.show(r4Screen("", "10:00:00", "", r4PromptLine, "  Did not run 1 call", r4Interrupted), 20*time.Second, true)
		f.want(StateIdle, false, "rejected")
		f.wantSilent("rejected")
		if n := f.m.UnreadCount(); n != 0 {
			t.Fatalf("UnreadCount = %d, want 0", n)
		}
	})
	t.Run("approved, long command", func(t *testing.T) {
		f := newHookedClaudeFixture(t)
		f.hook(r4Working)
		f.hook(r4Permission)
		f.show(claudeBashPermission(1), 10*time.Second, false)
		f.drain()
		f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, "● Probing", r4Spinner), 2*time.Second, true)
		f.want(StateWorking, false, "approved")
		f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, "● Probing · 9m", "✢ Shimmying… (9m 2s · ↓ 5 tokens)"), 10*time.Minute, false)
		f.want(StateWorking, false, "command running")
		f.wantSilent("approved")
	})
	t.Run("question declined", func(t *testing.T) {
		f := newHookedClaudeFixture(t)
		f.hook(r4Working)
		f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, r4Spinner), 4*time.Second, false)
		f.hook(r4Permission)
		// Without a question mark this is no prompt matchApprovalPrompt knows.
		f.show(claudeScreen(r4PromptLine, claudeRule, "  Which approach should I take", "  ❯ 1. Small patch", "    2. Refactor",
			"", "  ↑/↓ to navigate · enter to select · esc to cancel"), 6*time.Second, false)
		// No line marks the turn's end here: only the missing interrupt hint does.
		f.show(r4Screen("", "10:00:00", "", r4PromptLine, "● Declined to answer Claude's questions:", "  ⎿  · Which approach should I take"), 26*time.Second, false)
		f.want(StateWorking, false, "weak sign, 26 s")
		f.show(f.ft.captures["%1"], 10*time.Second, false)
		f.want(StateIdle, false, "declined")
	})
	t.Run("notification arrives after the answer", func(t *testing.T) {
		f := newHookedClaudeFixture(t)
		f.hook(r4Working)
		f.hook(r4Permission) // the dialog was answered before this was handled
		running := r4Screen("", "10:00:00", r4Hint, r4PromptLine, "● Probing", r4Spinner)
		f.show(running, 4*time.Second, false)
		f.want(StateWaitingInput, false, "the dialog may still be about to open")
		f.show(strings.Replace(running, "(2s", "(8s", 1), 4*time.Second, false)
		f.want(StateWorking, false, "running without a dialog")
	})
}

// R4-state-03: an error a session waits on has no dialog that could go away: it keeps
// waiting for a hook or the user. A dialog of unknown layout is one while it is there.
func TestR4State03_WaitingInputOnAnErrorOrUnknownDialogStays(t *testing.T) {
	f := newHookedClaudeFixture(t)
	f.hook(r4Working)
	f.hook(provider.HookSignal{EventName: "stop", WaitingHint: true, ErrorText: "API Error: 529 overloaded"})
	f.show(r4Screen("", "10:00:00", "", r4PromptLine, "● API Error: 529 overloaded"), time.Minute, false)
	f.show(r4Screen("", "10:01:00", "", r4PromptLine, "● API Error: 529 overloaded", r4TurnEnd), time.Minute, true)
	f.want(StateWaitingInput, false, "stopped with an error")

	f = newHookedClaudeFixture(t)
	f.hook(r4Working)
	f.hook(r4Permission)
	f.show(claudeScreen(claudeRule, " Some future dialog", "  [ Allow ]   [ Deny ]"), time.Minute, false)
	f.want(StateWaitingInput, false, "unknown dialog")
	f.show(r4Screen("", "10:00:00", r4Hint, r4PromptLine, r4Spinner), 4*time.Second, false)
	f.want(StateWorking, false, "unknown dialog closed")
}

// R4-state-03: a waiting session is captured when its pane printed something, not on
// every tick.
func TestR4State03_WaitingSessionIsNotCapturedEveryTick(t *testing.T) {
	f := newHookedClaudeFixture(t)
	f.hook(r4Working)
	f.hook(r4Permission)
	f.show(claudeBashPermission(1), 4*time.Second, false)
	before := f.ft.calls
	f.show(claudeBashPermission(1), 2*time.Minute, false)
	if got := f.ft.calls - before; got > 1 {
		t.Fatalf("%d captures of an unchanged dialog over 2 minutes, want at most 1", got)
	}
}

func codexLive(tmuxID, pane, agentType, avID string) LiveSessionInfo {
	key := "tmux:" + tmuxID + ":1"
	if avID != "" {
		key = "av:" + avID
	}
	return LiveSessionInfo{NodeKey: key, TmuxSessionID: tmuxID, TmuxCreatedAt: 1, AgentPaneID: pane, AgentType: agentType, AVSessionID: avID}
}

// R4-state-01: the shared Codex daemon runs every session's hooks with the TMUX_PANE it
// was started with, and forwarders installed before the fix pass that on. The event must
// reach the session whose conversation it is, once known, and no other one meanwhile.
func TestR4State01_CodexHookWithTheDaemonsPane(t *testing.T) {
	ctx := context.Background()
	stop := &provider.HookSignal{AgentType: "codex", AVSessionID: "codex:c", EventName: "stop", TmuxPaneID: "%1"}
	for name, daemonPane := range map[string]LiveSessionInfo{
		"back at a shell":        codexLive("$1", "%1", "shell", ""),
		"another Codex, unnamed": codexLive("$1", "%1", "codex", ""),
		"another Codex":          codexLive("$1", "%1", "codex", "codex:b"),
	} {
		t.Run(name, func(t *testing.T) {
			m := NewMachine(nil)
			m.SyncLiveSessions([]LiveSessionInfo{daemonPane, codexLive("$2", "%2", "codex", "")})
			_ = m.HandleHook(ctx, stop)
			if got := m.GetNodeState("", "$1", "", ""); got.State == StateDone || got.AVSessionID == "codex:c" {
				t.Fatalf("the daemon's pane got the event: %+v", got)
			}
			// The poller finds the conversation in $2: the event is there.
			m.SyncLiveSessions([]LiveSessionInfo{daemonPane, codexLive("$2", "%2", "codex", "codex:c")})
			if got := m.GetNodeState("", "$2", "", ""); got.State != StateDone || !got.UnreadDone {
				t.Fatalf("the event did not reach its session: %+v", got)
			}
		})
	}
}

// The pane hint stays good for a lone Codex pane, and for agents without a daemon.
func TestR4State01_PaneHintStillBindsWhenUnambiguous(t *testing.T) {
	ctx := context.Background()
	m := NewMachine(nil)
	m.SyncLiveSessions([]LiveSessionInfo{codexLive("$1", "%1", "codex", ""), codexLive("$2", "%2", "codex", "codex:b"), codexLive("$3", "%3", "shell", "")})
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "codex", AVSessionID: "codex:a", EventName: "stop", TmuxPaneID: "%1"})
	_ = m.HandleHook(ctx, &provider.HookSignal{AgentType: "claude", AVSessionID: "c", EventName: "stop", TmuxPaneID: "%3"})
	for id, av := range map[string]string{"$1": "codex:a", "$3": "c"} {
		if got := m.GetNodeState("", id, "", ""); got.State != StateDone || got.AVSessionID != av {
			t.Fatalf("%s: %+v, want done and bound to %s", id, got, av)
		}
	}
}

// R4-state-06: a compaction in the middle of a turn runs SessionStart again.
func TestR4State06_CompactionKeepsTheState(t *testing.T) {
	ctx := context.Background()
	for agent, prov := range map[string]provider.AgentProvider{"claude": provider.NewClaudeProvider(""), "codex": provider.NewCodexProvider("")} {
		m := NewMachine(nil)
		const cid = "019d0000-0000-7000-8000-000000000001"
		av := cid
		if agent == "codex" {
			av = "codex:" + cid
		}
		m.SyncLiveSessions([]LiveSessionInfo{codexLive("$1", "%1", agent, av)})
		send := func(event, source string) {
			sig, err := prov.ParseHook([]byte(`{"hook_event_name":"` + event + `","session_id":"` + cid + `","source":"` + source + `"}`))
			if err != nil {
				t.Fatal(err)
			}
			_ = m.HandleHook(ctx, sig)
		}
		send("UserPromptSubmit", "")
		send("SessionStart", "compact")
		if got := m.GetNodeState("", "$1", "", ""); got.State != StateWorking {
			t.Fatalf("%s: auto compaction left %+v, want working", agent, got)
		}
		send("Stop", "")
		send("SessionStart", "compact") // a manual /compact after the turn
		if got := m.GetNodeState("", "$1", "", ""); got.State != StateDone || !got.UnreadDone {
			t.Fatalf("%s: manual compaction left %+v, want done + unread", agent, got)
		}
		send("SessionStart", "clear")
		if got := m.GetNodeState("", "$1", "", ""); got.State != StateIdle {
			t.Fatalf("%s: a new session left %+v, want idle", agent, got)
		}
	}
}
