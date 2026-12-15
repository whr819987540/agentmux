package state

import (
	"strings"
	"testing"
)

var claudeInputRule = strings.Repeat("─", 120)

// claudeNoticeScreen builds a Claude Code fullscreen screen as tmux captures it: answer, the
// notice row, the input box, status line and mode line.
func claudeNoticeScreen(answer, notice string) string {
	return strings.Join([]string{
		answer,
		"",
		"✻ Brewed for 5m 48s · done 3:57 AM",
		notice,
		claudeInputRule,
		"❯ ",
		claudeInputRule,
		"  Opus 5.5(xhigh) ~/projects/autodl-tmp (master*) ctx:234.6k 14:50:24 12-14",
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	}, "\n")
}

const updateNotice = "                                        new task? /clear to save 518.8k tokens · ✔ Update installed · /restart to apply"

// Claude Code's auto-updater shows "✔ Update installed" in the notice row of every idle
// Claude process on its own, and the notice stays. Layer 3 took it for a turn and left the
// session done + unread.
func TestLayer3UpdateInstalledNoticeLeavesSessionRead(t *testing.T) {
	idle := claudeNoticeScreen("● Instant Clusters are cheaper.", "")
	f := newLayer3Fixture(t, "claude", idle)
	f.tick(idle, true) // baseline

	f.tick(claudeNoticeScreen("● Instant Clusters are cheaper.", "                Checking for updates…"), true)
	withNotice := claudeNoticeScreen("● Instant Clusters are cheaper.", updateNotice)
	f.tick(withNotice, true)
	for i := 0; i < 4; i++ {
		f.tick(withNotice, false)
	}
	if got := f.state(); got.State != StateIdle || got.UnreadDone || f.m.UnreadCount() != 0 {
		t.Fatalf("update notice left claude %+v (unread count %d), want idle and read", got, f.m.UnreadCount())
	}

	// A real turn with the notice still on screen ends as done + unread.
	f.tick(claudeNoticeScreen("● Checking prices…", updateNotice), true)
	if got := f.state(); got.State != StateWorking {
		t.Fatalf("new answer above the notice left %+v, want working", got)
	}
	done := claudeNoticeScreen("● Checking prices…\n● A100 is sold out in this region.", updateNotice)
	f.tick(done, true)
	for i := 0; i < 4; i++ {
		f.tick(done, false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("real turn with the notice on screen left %+v, want done + unread", got)
	}
}

func TestBlankClaudeNoticeRow(t *testing.T) {
	withNotice := claudeNoticeScreen("● answer", updateNotice)
	if got, want := blankClaudeNoticeRow(withNotice), claudeNoticeScreen("● answer", ""); got != want {
		t.Fatalf("notice row not emptied:\n%s", got)
	}
	// Only the row above the input box's top rule: a rule inside an answer, a short rule or
	// a screen without the input box is left alone.
	for _, txt := range []string{
		"● table\n" + claudeInputRule + "\n● more",
		"  note\n" + strings.Repeat("─", 10) + "\n❯ ",
		"● answer\n❯ ",
		"Do you want to proceed?\n" + claudeInputRule + "\n 1. Yes",
	} {
		if got := blankClaudeNoticeRow(txt); got != txt {
			t.Fatalf("changed %q to %q", txt, got)
		}
	}
}
