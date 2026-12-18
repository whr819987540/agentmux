package state

import (
	"strings"
	"unicode/utf8"
)

// blankClaudeNoticeRow returns the capture with Claude Code's notice row emptied, for
// comparing captures only; the raw text is still what the approval prompt rules read.
//
// Claude Code keeps one row right above the top rule of its input box for right-aligned
// notices ("Checking for updates…", "✔ Update installed · /restart to apply", "new task?
// /clear to save …"). The row is there even when it is empty, so a notice appearing in it
// does not move the rest of the screen. Its background auto-updater fills the row in every
// idle Claude process by itself, without any input, and the notice then stays: Layer 3 read
// that as a turn and left every idle hook-less Claude session done + unread after each
// release. A turn's own output lands above the row, so emptying it loses nothing Layer 3
// needs.
func blankClaudeNoticeRow(txt string) string {
	if !strings.Contains(txt, "❯") {
		return txt
	}
	lines := strings.Split(txt, "\n")
	changed := false
	for i := 1; i+1 < len(lines); i++ {
		if !isClaudeRule(lines[i]) || !strings.HasPrefix(lines[i+1], "❯") {
			continue
		}
		if lines[i-1] != "" {
			lines[i-1] = ""
			changed = true
		}
	}
	if !changed {
		return txt
	}
	return strings.Join(lines, "\n")
}

// minClaudeRuleWidth keeps short "────" runs inside answers from counting as the input box.
// minTitledRuleRun is the shortest contiguous "─" run accepted on either side of a titled
// input-box divider ("────...──── <session title> ─").
const (
	minClaudeRuleWidth = 20
	minTitledRuleRun   = 10
)

func isClaudeRule(line string) bool {
	line = strings.TrimRight(line, " ")
	if utf8.RuneCountInString(line) < minClaudeRuleWidth {
		return false
	}
	lead := 0
	rest := line
	for strings.HasPrefix(rest, "─") {
		lead++
		rest = rest[len("─"):]
	}
	if rest == "" {
		return true
	}
	if lead == 0 {
		return false
	}
	trail := 0
	for strings.HasSuffix(rest, "─") {
		trail++
		rest = rest[:len(rest)-len("─")]
	}
	if trail == 0 || (lead < minTitledRuleRun && trail < minTitledRuleRun) {
		return false
	}
	// Claude Code embeds custom / forked session names in the top divider as
	// "────...──── <title> ─" (spaces framing a non-empty title).
	return strings.HasPrefix(rest, " ") && strings.HasSuffix(rest, " ") && strings.TrimSpace(rest) != ""
}
