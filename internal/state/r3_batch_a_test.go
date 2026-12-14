package state

import (
	"context"
	"strings"
	"testing"
	"time"
)

// layer3Fixture drives one hook-less session through PollTick with a fake clock.
type layer3Fixture struct {
	t     *testing.T
	m     *Machine
	ft    *fakeTmux
	live  []LiveSessionInfo
	now   time.Time
	ctx   context.Context
	agent string
}

func newLayer3Fixture(t *testing.T, agent, screen string) *layer3Fixture {
	t.Helper()
	f := &layer3Fixture{
		t: t, m: NewMachine(nil), ft: &fakeTmux{captures: map[string]string{"%1": screen}},
		now: time.Unix(1700080000, 0).UTC(), ctx: context.Background(), agent: agent,
	}
	f.m.SetNowFunc(func() time.Time { return f.now })
	f.live = []LiveSessionInfo{{
		NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentPaneID: "%1",
		AgentPaneWidth: 120, AgentPaneHeight: 40, ActivityAt: 100, AgentType: agent,
	}}
	f.m.SyncLiveSessions(f.live)
	return f
}

// tick advances 2 s and polls; bump moves the agent window's activity (output).
func (f *layer3Fixture) tick(screen string, bump bool) {
	f.now = f.now.Add(2 * time.Second)
	if bump {
		f.live[0].ActivityAt++
	}
	f.ft.captures["%1"] = screen
	f.m.PollTick(f.ctx, f.ft, f.live)
}

func (f *layer3Fixture) state() SessionState {
	return f.m.GetNodeState("tmux:$1:1", "$1", "", f.agent)
}

func (f *layer3Fixture) startWorking() {
	f.t.Helper()
	f.tick("❯ ", true)
	f.tick("● thinking", true)
	if st := f.state().State; st != StateWorking {
		f.t.Fatalf("setup: want working, got %s", st)
	}
}

// R3-M-02: a hook-less session in waiting_input (bell / OSC / approval prompt) used to
// stay there forever unless the answer was an Enter typed through the web terminal.
// Answering with a single key ("1", Esc) or from a native tmux / SSH client and the
// agent then working on must take it back to working, and the end of the turn must
// surface as done + unread.
func TestR3M02_Layer3LeavesWaitingInputWhenTheAgentResumes(t *testing.T) {
	f := newLayer3Fixture(t, "claude", "❯ ")
	f.startWorking()
	f.m.HandleBellOrOSC("$1", "") // the agent asks and rings the bell
	if st := f.state().State; st != StateWaitingInput {
		t.Fatalf("want waiting_input after the bell, got %s", st)
	}
	// The question was printed right before the bell: the first capture after it
	// differs from the last one taken while working, but it is the screen the
	// session waits on, not an answer.
	f.tick("● Which file should I edit?\n  1. a.go\n  2. b.go", true)
	f.tick("● Which file should I edit?\n  1. a.go\n  2. b.go", false)
	if st := f.state().State; st != StateWaitingInput {
		t.Fatalf("the question on screen cleared waiting_input: %s", st)
	}
	f.m.HandlePTYInput("$1", []byte("1")) // answered with a single key, no Enter
	if st := f.state().State; st != StateWaitingInput {
		t.Fatalf("a non-Enter key alone must not clear waiting_input, got %s", st)
	}

	f.tick("● editing a", true)
	if got := f.state(); got.State != StateWorking {
		t.Fatalf("agent output after the answer left %+v, want working", got)
	}
	for i := 0; i < 4; i++ {
		f.tick("● editing "+string(rune('b'+i)), true)
	}
	for i := 0; i < 10; i++ { // turn over, pane static
		f.tick("● done\n❯ ", false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("finished turn left %+v, want done + unread", got)
	}
}

// R3-M-02: while the approval prompt is still on screen, its own redraws (moving the
// ❯ marker through the menu) keep the session waiting_input.
func TestR3M02_ApprovalMenuRedrawKeepsWaitingInput(t *testing.T) {
	f := newLayer3Fixture(t, "claude", "❯ ")
	f.startWorking()
	f.m.HandleBellOrOSC("$1", "")
	menu := " Do you want to proceed?\n%s 1. Yes\n%s 2. No"
	f.tick(strings.ReplaceAll(strings.Replace(menu, "%s", "❯", 1), "%s", " "), true)
	f.tick(strings.ReplaceAll(strings.Replace(menu, "%s", " ", 1), "%s", "❯"), true)
	if got := f.state(); got.State != StateWaitingInput {
		t.Fatalf("menu navigation left %+v, want waiting_input", got)
	}
}

// R3-M-02: the same holds for a hook-less "other" terminal (e.g. a shell command that
// rang the bell and was answered from a native tmux client).
func TestR3M02_OtherTerminalLeavesWaitingInputOnOutput(t *testing.T) {
	f := newLayer3Fixture(t, "other", "$ ")
	f.startWorking()
	f.m.HandleBellOrOSC("$1", "")
	f.tick("$ ./deploy.sh\nPassword:", false) // screen it waits on
	f.tick("$ make\nbuilding...", true)
	if got := f.state(); got.State != StateWorking {
		t.Fatalf("resumed output left %+v, want working", got)
	}
}

// R3-M-03: Layer 3 turned a silent working session into passive done after 5 s, so
// the Layer 2 rule "working + silence + approval prompt -> waiting_input" (8 s) never
// fired for hook-less sessions. An approval prompt on a silent pane must become
// waiting_input, with a notification.
func TestR3M03_Layer3SilentApprovalPromptBecomesWaitingInput(t *testing.T) {
	for _, tc := range []struct {
		agent, prompt string
	}{
		{"claude", "● Bash(rm -rf build)\n Do you want to proceed?\n ❯ 1. Yes\n   2. No"},
		{"other", "$ sudo apt upgrade\nDo you want to continue? [Y/n]"},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			f := newLayer3Fixture(t, tc.agent, "$ ")
			_, events, cancel := f.m.Subscribe()
			defer cancel()
			f.startWorking()
			f.tick(tc.prompt, true)
			for i := 0; i < 6; i++ {
				f.tick(tc.prompt, false)
			}
			got := f.state()
			if got.State != StateWaitingInput || got.UnreadDone || !strings.Contains(strings.ToLower(got.Detail), "do you want to") {
				t.Fatalf("static approval prompt left %+v, want waiting_input with the prompt as detail", got)
			}
			notified := false
			for len(events) > 0 {
				evt := <-events
				if p, ok := evt.Data.(StateChangedPayload); ok && p.State == StateWaitingInput && p.ShouldNotify {
					notified = true
				}
			}
			if !notified {
				t.Fatal("waiting_input from the approval prompt was not notified")
			}
		})
	}
}

// R3-M-03: a quiet pane without an approval prompt still ends as passive done.
func TestR3M03_Layer3QuietPaneWithoutPromptStillDone(t *testing.T) {
	f := newLayer3Fixture(t, "claude", "❯ ")
	f.startWorking()
	for i := 0; i < 4; i++ {
		f.tick("● done\n❯ ", false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("quiet pane left %+v, want done + unread", got)
	}
}

// R3-L-08: the machine's clock must keep the monotonic reading (a wall-clock step
// must not stretch or shrink the silence / lease timers), while every timestamp it
// sends stays UTC.
func TestR3L08_MachineClockIsMonotonicAndTimestampsStayUTC(t *testing.T) {
	m := NewMachine(nil)
	if s := m.now().String(); !strings.Contains(s, " m=") {
		t.Fatalf("Machine.now() = %s, lost the monotonic clock reading", s)
	}

	prevLocal := time.Local
	time.Local = time.FixedZone("UTC+8", 8*3600)
	defer func() { time.Local = prevLocal }()

	_, events, cancel := m.Subscribe()
	defer cancel()
	m.SyncLiveSessions([]LiveSessionInfo{{NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, AgentType: "other"}})
	m.HandlePTYInput("$1", []byte("\r"))
	m.HandleBellOrOSC("$1", "")
	m.BroadcastTreeUpdated("test")
	seen := 0
	for len(events) > 0 {
		evt := <-events
		var ts string
		switch p := evt.Data.(type) {
		case StateChangedPayload:
			ts = p.Timestamp
		case TreeUpdatedPayload:
			ts = p.Timestamp
		default:
			continue
		}
		seen++
		if !strings.HasSuffix(ts, "Z") {
			t.Fatalf("%s timestamp %q is not UTC", evt.Event, ts)
		}
	}
	if seen == 0 {
		t.Fatal("no events with timestamps were broadcast")
	}
	if got := m.GetNodeState("tmux:$1:1", "$1", "", "other").UpdatedAt; !strings.HasSuffix(got, "Z") {
		t.Fatalf("SessionState.UpdatedAt %q is not UTC", got)
	}
}
