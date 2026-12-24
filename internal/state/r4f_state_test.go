package state

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
)

// R4F-03 screens: Codex 0.172.0 as captured against a mock API.
const (
	codexFooter  = "  gpt-5.4 default · ~/proj · Run the tests\n  ← for agents · ? for shortcuts"
	codexRunning = "› run the tests\n\n✔ You approved codex to run make test this time\n\n• Running make test\n\n• Working (3s • esc to interrupt)\n\n› Ask Codex to do anything\n\n" + codexFooter
	codexDialog  = "› run the tests\n\n• Running make test\n\n  Would you like to run the following command?\n\n  Environment: local\n\n  Reason: probe\n\n  $ make test\n\n" +
		"› 1. Yes, proceed (y)\n  2. Yes, and don't ask again for commands that start with `make test` (p)\n  3. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel"
)

func newHookedCodexFixture(t *testing.T) *hookedClaudeFixture {
	f := &hookedClaudeFixture{layer3Fixture: newLayer3Fixture(t, "codex", "› ")}
	f.live[0].NodeKey, f.live[0].AVSessionID = "av:codex:c", "codex:c"
	f.live[0].ActivityAt, f.live[0].InputAt = f.now.Unix()-100, f.now.Unix()-100
	f.m.SyncLiveSessions(f.live)
	_, events, cancel := f.m.Subscribe()
	t.Cleanup(cancel)
	f.events = events
	return f
}

// codexHook delivers a hook as the shared daemon's: it names no pane.
func (f *hookedClaudeFixture) codexHook(event, tool string) {
	f.t.Helper()
	sig, err := provider.NewCodexProvider("").ParseHook([]byte(`{"hook_event_name":"` + event + `","session_id":"c","tool_name":"` + tool + `","tool_input":{"command":"make test"}}`))
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.m.HandleHook(f.ctx, sig); err != nil {
		f.t.Fatal(err)
	}
}

func (f *hookedClaudeFixture) wantCodex(state, when string) {
	f.t.Helper()
	if got := f.m.GetNodeState("av:codex:c", "$1", "codex:c", "codex"); got.State != state {
		f.t.Fatalf("%s: %+v, want %s", when, got, state)
	}
}

// R4F-03: between a PermissionRequest and the PostToolUse of the approved command Codex
// runs no hook, however long the command takes.
func TestR4F03_CodexApprovedCommandLeavesWaitingInput(t *testing.T) {
	f := newHookedCodexFixture(t)
	f.codexHook("UserPromptSubmit", "")
	f.codexHook("PermissionRequest", "Bash")
	// The hook runs before the dialog is drawn.
	f.show(codexRunning, 2*time.Second, false)
	f.wantCodex(StateWaitingInput, "dialog about to open")
	f.show(codexDialog, time.Minute, false)
	f.wantCodex(StateWaitingInput, "dialog on screen")
	f.show(strings.NewReplacer("› 1.", "  1.", "  2. Yes", "› 2. Yes").Replace(codexDialog), 4*time.Second, true)
	f.wantCodex(StateWaitingInput, "moving through the options")
	f.drain()
	f.show(codexRunning, 2*time.Second, true)
	f.wantCodex(StateWorking, "approved")
	f.show(strings.Replace(codexRunning, "Working (3s", "Exploring the build (12m 3s", 1), 10*time.Minute, false)
	f.wantCodex(StateWorking, "command running")
	f.wantSilent("approved")
	f.codexHook("PostToolUse", "Bash")
	f.codexHook("Stop", "")
	f.wantCodex(StateDone, "turn over")
}

// R4F-03: only a running turn ends the wait. Anything else on screen may be a dialog or
// hide one.
func TestR4F03_CodexKeepsWaitingWithoutARunningTurn(t *testing.T) {
	for name, screen := range map[string]string{
		"another view":         "/ T R A N S C R I P T / / / / / / / / /\n\n› run the tests\n\n• I will run them (3s)\n\n ↑/↓ to scroll   q to quit",
		"dialog of new layout": "  Allow this?\n\n  [ Allow ]  [ Deny ]",
		"idle input box":       "› run the tests\n\n› Ask Codex to do anything\n\n" + codexFooter,
		"text about it":        "• It says Working (3s • esc to interrupt) while it runs\n\n› Ask Codex to do anything\n\n" + codexFooter,
	} {
		t.Run(name, func(t *testing.T) {
			f := newHookedCodexFixture(t)
			f.codexHook("PermissionRequest", "Bash")
			f.show(codexDialog, 4*time.Second, false)
			f.show(screen, time.Minute, true)
			f.wantCodex(StateWaitingInput, "after the dialog")
		})
	}
}

// restart returns a fixture on a new Machine over the same store and sessions.
func (f *hookedClaudeFixture) restart(open func() *Machine) *hookedClaudeFixture {
	f.t.Helper()
	next := &hookedClaudeFixture{layer3Fixture: &layer3Fixture{t: f.t, m: open(), ft: f.ft, live: f.live, now: time.Now().UTC(), ctx: f.ctx, agent: f.agent}}
	next.m.SetNowFunc(func() time.Time { return next.now })
	next.live[0].ActivityAt, next.live[0].InputAt = next.now.Unix()-100, next.now.Unix()-1000
	_, events, cancel := next.m.Subscribe()
	f.t.Cleanup(cancel)
	next.events = events
	return next
}

// r4fRestarted runs hooks on a hooked session, then restarts AgentMux.
func r4fRestarted(t *testing.T, agent string, hooks ...provider.HookSignal) *hookedClaudeFixture {
	t.Helper()
	st, _ := openTestStore(t)
	m := NewMachine(st)
	stop := startMachine(m)
	av := "cid"
	f := &hookedClaudeFixture{layer3Fixture: &layer3Fixture{t: t, m: m, ft: &fakeTmux{captures: map[string]string{"%1": ""}}, ctx: context.Background(), agent: agent,
		live: []LiveSessionInfo{{NodeKey: "av:" + av, TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentPaneID: "%1", AgentType: agent, AVSessionID: av}}}}
	m.SyncLiveSessions(f.live)
	for _, sig := range hooks {
		sig.AgentType, sig.AVSessionID = agent, av
		_ = m.HandleHook(f.ctx, &sig)
	}
	stop()
	return f.restart(func() *Machine {
		m := NewMachine(st)
		t.Cleanup(startMachine(m))
		return m
	})
}

// R4F-05: a Claude session restored as working is judged by its screen like any other: a
// quiet one of a running turn is no finished turn.
func TestR4F05_RestoredClaudeTurnIsJudgedByItsScreen(t *testing.T) {
	quiet := map[string]string{
		"API stalls":              r4Screen("", "10:00:00", r4Hint, r4PromptLine, "● line 1", "  line 2"),
		"scrolled up with draft":  r4Screen("and then", "10:00:00", "", "  line 62", "  line 63"+strings.Repeat(" ", 30)+"Jump to bottom (ctrl+end) ↓"),
		"no input box":            "● Bash(make test)\n  ⎿  Running…\n",
		"background shell (text)": r4Screen("", "10:00:00", " · 1 shell", "● All done.", "✻ Sautéed for 1s · done 10:56 AM · 1 shell still running"),
	}
	for name, screen := range quiet {
		t.Run(name, func(t *testing.T) {
			f := r4fRestarted(t, "claude", r4Working)
			f.show(screen, 10*time.Minute, false)
			f.want(StateWorking, false, "running turn after a restart")
		})
	}
	// Its Stop was lost while AgentMux was down: passive done, as before (R2-L-10). There
	// was no time to see the interrupt hint, so without a closing line its absence counts.
	for name, tc := range map[string]struct {
		screen string
		after  time.Duration
	}{
		"closing line":    {r4Screen("", "10:00:00", "", r4PromptLine, "● All done.", r4TurnEnd), 20 * time.Second},
		"no closing line": {r4Screen("", "10:00:00", "", r4PromptLine, "● All done."), 36 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			f := r4fRestarted(t, "claude", r4Working)
			f.show(tc.screen, tc.after, false)
			f.want(StateDone, true, "turn that ended during the restart")
			f.wantSilent(name)
		})
	}
}

// R4F-05: a session kept working by its background tasks or crons (#16) stays so across a
// restart, even if the Stop that said so changed nothing else, until a turn leaves none.
func TestR4F05_BackgroundTasksSurviveARestart(t *testing.T) {
	inBackground := provider.HookSignal{EventName: "stop", NotFullyIdle: true}
	for _, agent := range []string{"claude", "agy"} {
		t.Run(agent, func(t *testing.T) {
			want := func(f *hookedClaudeFixture, state, when string) {
				t.Helper()
				if got := f.m.GetNodeState("av:cid", "$1", "cid", agent); got.State != state {
					t.Fatalf("%s: %+v, want %s", when, got, state)
				}
			}
			over := r4Screen("", "10:00:00", "", "● All done.", r4TurnEnd)
			f := r4fRestarted(t, agent, r4Working, inBackground)
			f.show(over, 10*time.Minute, false)
			want(f, StateWorking, "background tasks pending")

			f = r4fRestarted(t, agent, r4Working, inBackground, provider.HookSignal{EventName: "stop"}, r4Working)
			f.show(over, 20*time.Second, false)
			want(f, StateDone, "nothing in the background any more")
		})
	}
}

// claudeSignal parses a Claude hook as the server does.
func claudeSignal(t *testing.T, event, extra string) provider.HookSignal {
	t.Helper()
	sig, err := provider.NewClaudeProvider("").ParseHook([]byte(`{"hook_event_name":"` + event + `","session_id":"cid"` + extra + `}`))
	if err != nil {
		t.Fatal(err)
	}
	return *sig
}

func (f *hookedClaudeFixture) notifications() int {
	n := 0
	for len(f.events) > 0 {
		if p, ok := (<-f.events).Data.(StateChangedPayload); ok && p.ShouldNotify {
			n++
		}
	}
	return n
}

// R4F-06: Claude Code sends permission_prompt some seconds after the dialog opened. Where
// the dialog was reported by its PermissionRequest, it must not alert a second time, nor
// take the session back to waiting_input once it was answered.
func TestR4F06_LatePermissionNotification(t *testing.T) {
	request := claudeSignal(t, "PermissionRequest", `,"tool_name":"Bash","tool_input":{"command":"make test"}`)
	reminder := claudeSignal(t, "Notification", `,"notification_type":"permission_prompt","message":"Claude needs your permission"`)
	running := r4Screen("", "10:00:00", r4Hint, r4PromptLine, "● Probing", r4Spinner)
	setup := func(t *testing.T) *hookedClaudeFixture {
		f := newHookedClaudeFixture(t)
		f.hook(r4Working)
		f.show(running, 4*time.Second, false)
		f.hook(request)
		if n := f.notifications(); n != 1 {
			t.Fatalf("PermissionRequest notified %d times, want 1", n)
		}
		f.show(claudeBashPermission(1), 6*time.Second, false)
		return f
	}

	t.Run("still open", func(t *testing.T) {
		f := setup(t)
		f.hook(reminder)
		f.show(claudeBashPermission(1), 10*time.Second, false)
		if got := f.m.GetNodeState("av:cid", "$1", "cid", "claude"); got.State != StateWaitingInput || got.Detail != "make test" {
			t.Fatalf("state = %+v, want waiting_input on make test", got)
		}
		f.wantSilent("reminder of a reported dialog")
	})
	t.Run("answered, command running", func(t *testing.T) {
		f := setup(t)
		f.show(running, 4*time.Second, true)
		f.want(StateWorking, false, "answered")
		f.hook(reminder)
		f.want(StateWorking, false, "late reminder")
		f.show(running, time.Minute, false)
		f.want(StateWorking, false, "after the check")
		f.wantSilent("late reminder")
	})
	t.Run("turn already over", func(t *testing.T) {
		f := setup(t)
		f.hook(provider.HookSignal{EventName: "stop"})
		f.drain()
		f.hook(reminder)
		f.show(r4Screen("", "10:00:00", "", r4PromptLine, "● All done.", r4TurnEnd), 20*time.Second, false)
		f.want(StateDone, true, "late reminder after Stop")
		f.wantSilent("late reminder after Stop")
	})
	t.Run("second request", func(t *testing.T) {
		f := setup(t)
		f.show(running, 4*time.Second, true)
		f.hook(reminder)
		f.hook(request)
		f.want(StateWaitingInput, false, "second request")
		if n := f.notifications(); n != 1 {
			t.Fatalf("second request notified %d times, want 1", n)
		}
	})
	t.Run("a dialog without a PermissionRequest", func(t *testing.T) {
		f := setup(t)
		f.show(running, 4*time.Second, true)
		f.drain()
		// Its hook was lost, or it is one that has none: the reminder is all there is.
		f.hook(reminder)
		f.show(claudeBashPermission(1), 2*time.Second, false)
		f.want(StateWaitingInput, false, "dialog found on screen")
		if n := f.notifications(); n != 1 {
			t.Fatalf("notified %d times, want 1", n)
		}
		f.show(running, 4*time.Second, true)
		f.want(StateWorking, false, "answered")
	})
	t.Run("screen cannot be captured", func(t *testing.T) {
		f := setup(t)
		f.show(running, 4*time.Second, true)
		f.drain()
		f.hook(reminder)
		f.show("", 8*time.Second, false)
		f.want(StateWorking, false, "within the timeout")
		f.show("", 6*time.Second, false)
		f.want(StateWaitingInput, false, "unchecked reminder")
		if n := f.notifications(); n != 1 {
			t.Fatalf("notified %d times, want 1", n)
		}
	})
	t.Run("Claude Code without PermissionRequest hooks", func(t *testing.T) {
		for _, old := range []provider.HookSignal{reminder, claudeSignal(t, "Notification", `,"message":"Claude needs your permission to use Bash"`)} {
			f := newHookedClaudeFixture(t)
			f.hook(r4Working)
			f.hook(old)
			f.want(StateWaitingInput, false, "reminder")
			if n := f.notifications(); n != 1 {
				t.Fatalf("notified %d times, want 1", n)
			}
		}
	})
	t.Run("MCP form", func(t *testing.T) {
		f := setup(t)
		f.show(running, 4*time.Second, true)
		f.drain()
		f.hook(claudeSignal(t, "Notification", `,"notification_type":"elicitation_dialog","message":"Fill in the form"`))
		f.want(StateWaitingInput, false, "elicitation has no PermissionRequest")
	})
}
