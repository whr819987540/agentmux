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
const minClaudeRuleWidth = 20

func isClaudeRule(line string) bool {
	line = strings.TrimRight(line, " ")
	if utf8.RuneCountInString(line) < minClaudeRuleWidth {
		return false
	}
	for _, r := range line {
		if r != '─' {
			return false
		}
	}
	return true
}
