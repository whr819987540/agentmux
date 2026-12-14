package state

import "testing"

const (
	idleScreen   = "● A100 pricing was not listed.\n❯ \n  ⏵⏵ auto mode on"
	noticeScreen = "● A100 pricing was not listed.\n❯ \n  ⏵⏵ auto mode on            Checking for updates…"
)

// Claude Code flashes "Checking for updates…" in its footer for about a second on its own,
// with no client attached and no input. Layer 3 read the flash as a turn and ended it as
// done + unread on a session with nothing new on screen.
func TestLayer3TransientNoticeLeavesSessionRead(t *testing.T) {
	f := newLayer3Fixture(t, "claude", idleScreen)
	f.tick(idleScreen, true) // baseline

	f.tick(noticeScreen, true)
	f.tick(idleScreen, true) // the notice is gone again
	for i := 0; i < 4; i++ {
		f.tick(idleScreen, false)
	}
	if got := f.state(); got.State != StateIdle || got.UnreadDone || f.m.UnreadCount() != 0 {
		t.Fatalf("transient notice left claude %+v (unread count %d), want idle and read", got, f.m.UnreadCount())
	}

	// A real turn afterwards still ends as done + unread.
	f.tick("● Checking prices…", true)
	f.tick("● Checking prices…\n● Instant Clusters are cheaper.\n❯ ", true)
	for i := 0; i < 4; i++ {
		f.tick("● Checking prices…\n● Instant Clusters are cheaper.\n❯ ", false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("real turn after a transient notice left %+v, want done + unread", got)
	}
}

// A transient notice on a session that is already done + unread keeps it unread, and on an
// "other" terminal returns it to other.
func TestLayer3TransientNoticeRestoresPreviousState(t *testing.T) {
	f := newLayer3Fixture(t, "claude", idleScreen)
	f.tick(idleScreen, true)
	f.tick("● answer\n❯ ", true)
	for i := 0; i < 4; i++ {
		f.tick("● answer\n❯ ", false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("setup: want done + unread, got %+v", got)
	}
	f.tick("● answer\n❯             Checking for updates…", true)
	f.tick("● answer\n❯ ", true)
	for i := 0; i < 4; i++ {
		f.tick("● answer\n❯ ", false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("transient notice on an unread session left %+v, want done + unread", got)
	}

	o := newLayer3Fixture(t, "other", "$ ")
	o.tick("$ ", true)
	o.tick("$ \n[notice]", true)
	o.tick("$ ", true)
	for i := 0; i < 4; i++ {
		o.tick("$ ", false)
	}
	if got := o.state(); got.State != StateOther || got.UnreadDone {
		t.Fatalf("transient output on an other terminal left %+v, want other and read", got)
	}
}

// Opening a done + unread session while a notice flashes reads it: the blink then ends idle.
func TestLayer3TransientNoticeReadWhileFlashing(t *testing.T) {
	f := newLayer3Fixture(t, "claude", idleScreen)
	f.tick(idleScreen, true)
	f.tick("● answer\n❯ ", true)
	for i := 0; i < 4; i++ {
		f.tick("● answer\n❯ ", false)
	}
	f.tick("● answer\n❯             Checking for updates…", true)
	f.m.SetFocus(f.ctx, "web-1", "tmux:$1:1", "$1")
	f.tick("● answer\n❯ ", true)
	for i := 0; i < 4; i++ {
		f.tick("● answer\n❯ ", false)
	}
	if got := f.state(); got.State != StateIdle || got.UnreadDone {
		t.Fatalf("session read during a transient notice left %+v, want idle and read", got)
	}
}
