package state

import (
	"regexp"
	"strings"
	"time"
)

// codexStatusScanLines bounds how far up from the bottom (non-empty lines) the status line
// is looked for: below it come queued follow-ups, the input box and the footer.
const codexStatusScanLines = 16

// codexStatusRe is Codex's status line while a turn runs, "• Working (1m 3s • esc to
// interrupt)". The words in front can be the model's current heading instead, and further
// items may follow after a dot.
var codexStatusRe = regexp.MustCompile(`^[•◦] \S.* \((?:\d+[dhms] ?)+ ?• \S+ to interrupt\)(?:$| [·•] )`)

// codexTurnRunning reports whether a capture of a Codex pane shows a running turn. Its
// dialogs replace the status line together with the input box.
func codexTurnRunning(text string) bool {
	lines := strings.Split(text, "\n")
	seen := 0
	for i := len(lines) - 1; i >= 0 && seen < codexStatusScanLines; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		seen++
		if codexStatusRe.MatchString(line) {
			return true
		}
	}
	return false
}

// hookedCodex reports whether rec is a Codex session driven by hooks.
func (r *sessionRecord) hookedCodex() bool {
	return r.hasHooks && r.agentType == "codex"
}

// pollCodexDialogLocked ends waiting_input once an approved command runs. R4F-03: Codex
// runs no hook between the PermissionRequest and the command's PostToolUse. (Turning the
// dialog down runs Interrupt.) The session is known by its conversation, so it makes no
// difference whether the TUI or the shared daemon runs its hooks.
func (m *Machine) pollCodexDialogLocked(rec *sessionRecord, text string, tickStart time.Time) *SSEEvent {
	if text == "" {
		return nil
	}
	running := codexTurnRunning(text)
	return m.leaveDialogLocked(rec, tickStart, matchApprovalPrompt(text) != "", running, running)
}
