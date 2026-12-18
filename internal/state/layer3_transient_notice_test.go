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

// A transient overlay or daemon upgrade / bg-session reattach that stays on screen longer
// than Layer 3's 5 s quiet window (e.g. 10 s) temporarily marks the session done + unread,
// then reverts to its previous read state once the pane settles back on the original screen.
func TestLayer3LongTransientOverlayRevertsToRead(t *testing.T) {
	f := newLayer3Fixture(t, "claude", idleScreen)
	f.tick(idleScreen, true) // baseline

	// Step 1: overlay stays on screen >5 s -> Layer 3 infers done + unread.
	overlay1 := "  Attaching…\nWaiting for session to redraw…"
	f.tick(overlay1, true)
	for i := 0; i < 4; i++ {
		f.tick(overlay1, false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("during >5s overlay: got %+v, want temporary done + unread", got)
	}

	// Step 2: a second transient frame also stays >5 s before the original screen returns.
	overlay2 := idleScreen + "\n  Reconnecting…"
	f.tick(overlay2, true)
	for i := 0; i < 4; i++ {
		f.tick(overlay2, false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("during second >5s overlay: got %+v, want done + unread", got)
	}

	// Step 3: pane settles back on the exact original read screen -> unread is undone.
	f.tick(idleScreen, true)
	for i := 0; i < 4; i++ {
		f.tick(idleScreen, false)
	}
	if got := f.state(); got.State != StateIdle || got.UnreadDone || f.m.UnreadCount() != 0 {
		t.Fatalf("long transient overlay reverting to idle left %+v (unread count %d), want idle and read", got, f.m.UnreadCount())
	}

	// A real turn afterwards still ends as done + unread.
	f.tick("● Checking prices…", true)
	f.tick("● Instant Clusters are cheaper.\n❯ ", true)
	for i := 0; i < 4; i++ {
		f.tick("● Instant Clusters are cheaper.\n❯ ", false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("real turn after long transient overlay left %+v, want done + unread", got)
	}

	// Same revert behavior for an "other" terminal returns to StateOther.
	o := newLayer3Fixture(t, "other", "$ ")
	o.tick("$ ", true)
	o.tick("$ \n[reconnecting]", true)
	for i := 0; i < 4; i++ {
		o.tick("$ \n[reconnecting]", false)
	}
	if got := o.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("other during >5s overlay: got %+v, want done + unread", got)
	}
	o.tick("$ ", true)
	for i := 0; i < 4; i++ {
		o.tick("$ ", false)
	}
	if got := o.state(); got.State != StateOther || got.UnreadDone {
		t.Fatalf("other after long overlay reverted left %+v, want other and read", got)
	}
}

// Reverting briefly back to the overlay before finally settling on the original idle screen
// must still keep the revert baseline intact.
func TestLayer3LongTransientPreservesRevertAcrossBlinkBack(t *testing.T) {
	f := newLayer3Fixture(t, "claude", idleScreen)
	f.tick(idleScreen, true)

	overlay := "  Attaching…"
	f.tick(overlay, true)
	for i := 0; i < 4; i++ {
		f.tick(overlay, false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("setup: want done + unread, got %+v", got)
	}

	// Flashes idleScreen briefly, returns to overlay for >5 s (l3TurnFromSum matches overlay),
	// then finally settles on idleScreen.
	f.tick(idleScreen, true)
	f.tick(overlay, true)
	for i := 0; i < 4; i++ {
		f.tick(overlay, false)
	}
	f.tick(idleScreen, true)
	for i := 0; i < 4; i++ {
		f.tick(idleScreen, false)
	}
	if got := f.state(); got.State != StateIdle || got.UnreadDone || f.m.UnreadCount() != 0 {
		t.Fatalf("blink back before final revert left %+v (unread count %d), want idle and read", got, f.m.UnreadCount())
	}
}

// Long-overlay revert must never undo an explicit manual MarkUnread or a genuine unread turn.
func TestLayer3LongTransientDoesNotUndoManualOrRealUnread(t *testing.T) {
	// 1. Manual MarkUnread before a >5 s overlay.
	f := newLayer3Fixture(t, "claude", idleScreen)
	f.tick(idleScreen, true)
	f.m.MarkUnread(f.ctx, "tmux:$1:1", "$1")
	f.tick("  Attaching…", true)
	for i := 0; i < 4; i++ {
		f.tick("  Attaching…", false)
	}
	f.tick(idleScreen, true)
	for i := 0; i < 4; i++ {
		f.tick(idleScreen, false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("manual unread before >5s overlay was cleared: %+v", got)
	}

	// 2. Manual MarkUnread clicked while a >5 s overlay is already marked done + unread.
	f2 := newLayer3Fixture(t, "claude", idleScreen)
	f2.tick(idleScreen, true)
	f2.tick("  Attaching…", true)
	for i := 0; i < 4; i++ {
		f2.tick("  Attaching…", false)
	}
	f2.m.MarkUnread(f2.ctx, "tmux:$1:1", "$1")
	f2.tick(idleScreen, true)
	for i := 0; i < 4; i++ {
		f2.tick(idleScreen, false)
	}
	if got := f2.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("explicit MarkUnread during >5s overlay was cleared: %+v", got)
	}

	// 3. Real turn followed by a >5 s overlay returning to the real answer (not the old idle).
	f3 := newLayer3Fixture(t, "claude", idleScreen)
	f3.tick(idleScreen, true)
	realAnswer := "● Instant Clusters are cheaper.\n❯ "
	f3.tick(realAnswer, true)
	for i := 0; i < 4; i++ {
		f3.tick(realAnswer, false)
	}
	f3.tick("  Attaching…", true)
	for i := 0; i < 4; i++ {
		f3.tick("  Attaching…", false)
	}
	f3.tick(realAnswer, true)
	for i := 0; i < 4; i++ {
		f3.tick(realAnswer, false)
	}
	if got := f3.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("real unread answer followed by >5s overlay was cleared: %+v", got)
	}
}
