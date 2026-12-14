package state

import "testing"

// echoTick advances the fixture 2 s and polls with explicit tmux times: inputAgo / outputAgo
// are how many seconds before the poll the session's last client input (#{session_activity})
// and the agent window's last output (#{window_activity}) happened; -1 leaves a time unchanged.
func (f *layer3Fixture) echoTick(screen string, inputAgo, outputAgo int64) {
	f.t.Helper()
	next := f.now.Add(2e9)
	if inputAgo >= 0 {
		f.live[0].InputAt = next.Unix() - inputAgo
	}
	if outputAgo >= 0 {
		f.live[0].ActivityAt = next.Unix() - outputAgo
	}
	f.now = next
	f.ft.captures["%1"] = screen
	f.m.PollTick(f.ctx, f.ft, f.live)
}

const transcript = "● Two A100 hosts with RoCE\n  1. RunPod Instant Clusters\n❯ "

// A hook-less Claude Code session in fullscreen mode redraws its transcript when the user
// scrolls it, types or clicks. That redraw used to read as the agent working, so a session
// the user had just read turned into done + unread as soon as they switched to another one
// within the 5 s quiet window, although nothing new had been printed.
func TestLayer3IgnoresRedrawCausedByClientInput(t *testing.T) {
	f := newLayer3Fixture(t, "claude", transcript)
	f.echoTick(transcript, 30, 30) // baseline capture

	// The user opens the session and scrolls up: tmux delivers the wheel events and the TUI
	// redraws in the same second, then once more a second later (scroll indicator).
	f.m.SetFocus(f.ctx, "web-1", "tmux:$1:1", "$1")
	f.echoTick("  1. RunPod Instant Clusters\n❯ \n Jump to bottom ↓", 1, 1)
	f.echoTick("  1. RunPod Instant Clusters\n❯ \n Jump to bottom (ctrl+end) ↓", 2, 1)
	if got := f.state(); got.State != StateIdle {
		t.Fatalf("scroll redraw turned idle claude into %+v", got)
	}

	// The user switches to another session right away; the session must stay read.
	f.m.SetFocus(f.ctx, "web-1", "tmux:$2:2", "$2")
	for i := 0; i < 4; i++ {
		f.echoTick("  1. RunPod Instant Clusters\n❯ \n Jump to bottom (ctrl+end) ↓", -1, -1)
	}
	if got := f.state(); got.State != StateIdle || got.UnreadDone || f.m.UnreadCount() != 0 {
		t.Fatalf("scroll redraw left claude %+v (unread count %d), want idle and read", got, f.m.UnreadCount())
	}

	// Output of the agent's own, well after any input, is still a turn.
	f.echoTick("● Checking prices…", -1, 0)
	if got := f.state(); got.State != StateWorking {
		t.Fatalf("agent output long after the last input left %+v, want working", got)
	}
	for i := 0; i < 4; i++ {
		f.echoTick("● Checking prices…\n❯ ", -1, -1)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("finished turn left %+v, want done + unread", got)
	}
}

// Typing a prompt redraws the input box; submitting it starts a turn whose spinner keeps
// the pane printing every second. The keystroke echo is not a turn, the spinner is: it is
// detected as soon as its output lands past the echo window, and the end of a turn the user
// walked away from is still done + unread.
func TestLayer3DetectsTurnAfterSubmittedPrompt(t *testing.T) {
	f := newLayer3Fixture(t, "claude", "❯ ")
	f.echoTick("❯ ", 30, 30) // baseline capture

	f.echoTick("❯ which one is cheaper", 0, 0) // typing
	f.echoTick("❯ which one is cheaper?", 1, 1)
	if got := f.state(); got.State != StateIdle {
		t.Fatalf("typing turned idle claude into %+v", got)
	}

	// Enter (no focus: answered from a native tmux client), then the spinner.
	f.echoTick("❯ which one is cheaper?\n✻ Thinking… (1s)", 2, 1)
	if got := f.state(); got.State != StateIdle {
		t.Fatalf("output right after Enter is still the echo window, got %+v", got)
	}
	f.echoTick("❯ which one is cheaper?\n✻ Thinking… (3s)", 4, 0)
	if got := f.state(); got.State != StateWorking {
		t.Fatalf("spinner output past the echo window left %+v, want working", got)
	}
	for i := 0; i < 4; i++ {
		f.echoTick("● Instant Clusters.\n❯ ", -1, -1)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("finished turn left %+v, want done + unread", got)
	}
}

// R3-M-02 relies on the user's own keypress: a single-key answer to a question moves the
// pane on from the screen it was waiting on. That redraw follows client input by
// definition, so the echo rule must not keep the session in waiting_input.
func TestLayer3InputEchoStillLeavesWaitingInputOnAnswer(t *testing.T) {
	f := newLayer3Fixture(t, "claude", "❯ ")
	f.echoTick("❯ ", 30, 30)
	f.echoTick("● thinking", 30, 0)
	if st := f.state().State; st != StateWorking {
		t.Fatalf("setup: want working, got %s", st)
	}
	f.m.HandleBellOrOSC("$1", "")
	f.echoTick("● Which file should I edit?\n  1. a.go\n  2. b.go", -1, 0) // screen it waits on
	if st := f.state().State; st != StateWaitingInput {
		t.Fatalf("setup: want waiting_input, got %s", st)
	}

	f.echoTick("● editing a.go", 0, 0) // "1" pressed, the agent moves on the same second
	if got := f.state(); got.State != StateWorking {
		t.Fatalf("answering the question left %+v, want working", got)
	}
}

// Without a usable input time (InputAt 0) Layer 3 behaves as before.
func TestLayer3UnknownInputTimeKeepsDetection(t *testing.T) {
	f := newLayer3Fixture(t, "claude", "❯ ")
	f.echoTick("❯ ", -1, 30)
	f.echoTick("● Reading machine.go", -1, 0)
	if got := f.state(); got.State != StateWorking {
		t.Fatalf("output with unknown input time left %+v, want working", got)
	}
}
