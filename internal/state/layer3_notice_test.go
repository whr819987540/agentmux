package state

import (
	"strings"
	"testing"
)

var claudeInputRule = strings.Repeat("─", 120)

// claudeNoticeScreenWithRule builds a Claude Code fullscreen screen with a custom top rule
// (e.g. a named or forked session whose title is embedded in the top input-box divider).
func claudeNoticeScreenWithRule(answer, notice, topRule string) string {
	return strings.Join([]string{
		answer,
		"",
		"✻ Brewed for 5m 48s · done 3:57 AM",
		notice,
		topRule,
		"❯ ",
		claudeInputRule,
		"  Opus 5.5(xhigh) ~/projects/autodl-tmp (master*) ctx:234.6k 14:50:24 12-14",
		"  ⏵⏵ auto mode on (shift+tab to cycle)",
	}, "\n")
}

// claudeNoticeScreen builds a Claude Code fullscreen screen as tmux captures it: answer, the
// notice row, the input box, status line and mode line.
func claudeNoticeScreen(answer, notice string) string {
	return claudeNoticeScreenWithRule(answer, notice, claudeInputRule)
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
	// Named and forked sessions embed the session title in the top divider:
	// "────...──── <title> ─" (or left-aligned / narrow panes with >=10 leading ─).
	titledRules := []string{
		strings.Repeat("─", 90) + " RoCE互联A100 NVLink主机租用 (2) ─",
		strings.Repeat("─", 95) + " 长上下文MTP权重问题 ⑂ ─",
		"─ Left-aligned title " + strings.Repeat("─", 80),
		strings.Repeat("─", 12) + " A title ─ with dash ─",
	}
	for _, rule := range titledRules {
		screen := claudeNoticeScreenWithRule("● answer", updateNotice, rule)
		want := claudeNoticeScreenWithRule("● answer", "", rule)
		if got := blankClaudeNoticeRow(screen); got != want {
			t.Fatalf("notice row above titled rule %q not emptied:\n%s", rule, got)
		}
	}
	// Only the row above the input box's top rule: a rule inside an answer, a short rule,
	// a decorative section heading with short dashes, or a screen without the input box is
	// left alone.
	for _, txt := range []string{
		"● table\n" + claudeInputRule + "\n● more",
		"  note\n" + strings.Repeat("─", 10) + "\n❯ ",
		"● answer\n❯ ",
		"Do you want to proceed?\n" + claudeInputRule + "\n 1. Yes",
		"  note\n" + "───── section heading ─────" + "\n❯ ",
		"  note\n" + strings.Repeat("─", 20) + "no-spaces─" + "\n❯ ",
		"  note\n" + strings.Repeat("─", 20) + "   ─" + "\n❯ ",
		"  note\n  ├" + strings.Repeat("─", 20) + "┤\n❯ ",
	} {
		if got := blankClaudeNoticeRow(txt); got != txt {
			t.Fatalf("changed %q to %q", txt, got)
		}
	}
}

// Named / forked Claude sessions put their title in the input box's top divider; an update
// notice appearing above it must still leave the idle session read, while a real turn ends
// done + unread.
func TestLayer3UpdateInstalledNoticeWithTitledRuleLeavesSessionRead(t *testing.T) {
	titledRule := strings.Repeat("─", 90) + " RoCE互联A100 NVLink主机租用 (2) ─"
	idle := claudeNoticeScreenWithRule("● Instant Clusters are cheaper.", "", titledRule)
	f := newLayer3Fixture(t, "claude", idle)
	f.tick(idle, true) // baseline

	withNotice := claudeNoticeScreenWithRule("● Instant Clusters are cheaper.", updateNotice, titledRule)
	f.tick(withNotice, true)
	for i := 0; i < 4; i++ {
		f.tick(withNotice, false)
	}
	if got := f.state(); got.State != StateIdle || got.UnreadDone || f.m.UnreadCount() != 0 {
		t.Fatalf("update notice above titled rule left claude %+v (unread count %d), want idle and read", got, f.m.UnreadCount())
	}

	// A real turn above the titled rule still ends as done + unread.
	f.tick(claudeNoticeScreenWithRule("● Checking prices…", updateNotice, titledRule), true)
	done := claudeNoticeScreenWithRule("● Checking prices…\n● A100 is sold out.", updateNotice, titledRule)
	f.tick(done, true)
	for i := 0; i < 4; i++ {
		f.tick(done, false)
	}
	if got := f.state(); got.State != StateDone || !got.UnreadDone {
		t.Fatalf("real turn above titled rule left %+v, want done + unread", got)
	}
}
