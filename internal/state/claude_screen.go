package state

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/whr-pc/agentmux/internal/provider"
)

// R4-state-03: Claude Code runs no hook when the user interrupts a turn (Esc) or turns a
// permission dialog down, so a hooked session stayed working / waiting_input until the
// next turn; a Stop hook lost to the forwarder's timeout had the same effect. The poller
// therefore checks hooked Claude sessions against their screen.
//
// A quiet screen alone proves nothing: with the transcript scrolled up, or while the API
// stalls in the middle of an answer, a running turn prints nothing either. The screen has
// to say that the turn is over, see claudeTurnScreen.turnOverAfter.

const (
	// claudeTurnOverQuiet: how long the end of a turn must have been on screen, with no
	// hook in between, before it counts.
	claudeTurnOverQuiet = 15 * time.Second
	// claudeNoHintQuiet is the same for the weaker sign, a missing interrupt hint.
	claudeNoHintQuiet = 30 * time.Second
	// dialogDrawGrace: a PermissionRequest hook runs before its dialog is drawn.
	dialogDrawGrace = 5 * time.Second
	// dialogReminderTimeout: a reminder that could not be checked on screen counts.
	dialogReminderTimeout = 10 * time.Second

	claudeFooterScanLines  = 12 // non-empty lines from the bottom to the input box
	claudeInputMaxRows     = 60
	claudeHintMinWidth     = 50
	claudeContentScanLines = 8 // non-empty lines above the input box checked for a spinner
)

var (
	// "✻ Baking…", "· Shimmying… (2s · ↓ 5 tokens)"
	claudeSpinnerRe = regexp.MustCompile(`^[·✢✳✶✻✽*∗] \S.*…`)
	// "✻ Baked for 1m 6s", "✻ Cooked for 3s · done 10:52 AM". Not with "· 1 shell still
	// running", nor under the "Jump to bottom" overlay of a scrolled transcript.
	claudeTurnEndRe = regexp.MustCompile(`^[·✢✳✶✻✽*∗] \p{L}+ for (?:\d+[dhms] ?)+(?:· done [^\s·(]+(?: [^\s·(]+){0,3})?$`)
	// "⎿  Interrupted · What should Claude do instead?", "⎿  Interrupted by user"
	claudeInterruptedRe = regexp.MustCompile(`^(?:\S\s+)?Interrupted(?: by user| · What should Claude do instead\?)$`)
)

// claudeTurnScreen is what a capture of a Claude Code pane says about the current turn.
type claudeTurnScreen struct {
	inputBox    bool   // the input box is there: dialogs take its place
	draft       bool   // it holds text, which also hides the interrupt hint
	narrow      bool   // the interrupt hint may not fit below it
	hint        bool   // "esc to interrupt" is shown
	spinner     bool   // the spinner line is shown
	ended       bool   // the transcript ends with the line closing a turn
	interrupted bool   // that line says the user interrupted it
	background  bool   // it says background tasks are still running
	body        string // the screen down to the input box (without the status line)
}

func readClaudeTurnScreen(text string) claudeTurnScreen {
	var scr claudeTurnScreen
	// Claude Code pads with no-break spaces ("⎿ \u00a0Interrupted", "❯\u00a0").
	lines := strings.Split(strings.ReplaceAll(blankClaudeNoticeRow(text), "\u00a0", " "), "\n")
	top, bottom := findClaudeInputBox(lines)
	if top < 0 {
		return scr
	}
	scr.inputBox = true
	scr.draft = bottom != top+2 || strings.TrimSpace(strings.TrimPrefix(lines[top+1], "❯")) != ""
	scr.narrow = utf8.RuneCountInString(lines[bottom]) < claudeHintMinWidth
	scr.body = strings.Join(lines[:bottom+1], "\n")
	for _, line := range lines[bottom+1:] {
		scr.hint = scr.hint || strings.Contains(line, "to interrupt")
	}
	seen := 0
	for i := top - 1; i >= 0 && seen < claudeContentScanLines; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if seen == 0 {
			scr.interrupted = claudeInterruptedRe.MatchString(line)
			scr.ended = scr.interrupted || claudeTurnEndRe.MatchString(line)
			scr.background = strings.HasSuffix(line, "still running")
		}
		seen++
		if claudeSpinnerRe.MatchString(line) {
			scr.spinner = true
			// Older versions put the hint here: "✻ Baking… (12s · esc to interrupt)".
			scr.hint = scr.hint || strings.Contains(line, "to interrupt")
		}
	}
	return scr
}

// findClaudeInputBox returns the lines holding the top and bottom rule of the input box
// near the end of a capture, or -1.
func findClaudeInputBox(lines []string) (top, bottom int) {
	nonEmpty := 0
	for i := len(lines) - 1; i > 0 && nonEmpty <= claudeFooterScanLines; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		nonEmpty++
		if !isClaudeRule(lines[i]) {
			continue
		}
		for j := i - 1; j >= 0 && i-j <= claudeInputMaxRows; j-- {
			if isClaudeRule(lines[j]) {
				if j+1 < i && strings.HasPrefix(lines[j+1], "❯") {
					return j, i
				}
				break
			}
		}
	}
	return -1, -1
}

// turnOverAfter returns how long this screen has to stay unchanged to mean that the turn
// is over, 0 when it does not say so. hintSeen: this session has shown the interrupt hint
// before. Claude Code shows it during a turn unless a draft is in the input box (or, in
// other versions, not at all), so only then does its absence count.
func (s claudeTurnScreen) turnOverAfter(hintSeen bool) time.Duration {
	switch {
	case !s.inputBox || s.hint || s.spinner || s.background:
		return 0
	case s.ended:
		return claudeTurnOverQuiet
	case hintSeen && !s.draft && !s.narrow:
		return claudeNoHintQuiet
	}
	return 0
}

// hookedClaude reports whether rec is a Claude session driven by hooks.
func (r *sessionRecord) hookedClaude() bool {
	return r.hasHooks && r.agentType == "claude"
}

// pollHookedClaudeLocked applies the screen checks to a hooked Claude session. fresh: text
// was captured in this tick, which began at tickStart. None of its transitions notifies.
func (m *Machine) pollHookedClaudeLocked(rec *sessionRecord, text string, fresh bool, tickStart time.Time, activityAt, inputAt int64) *SSEEvent {
	if !rec.dialogReminderAt.IsZero() && fresh {
		if evt := m.checkDialogReminderLocked(rec, text, tickStart); evt != nil {
			return evt
		}
	}
	if text == "" || (rec.state != StateWorking && rec.state != StateWaitingInput) {
		rec.turnOverBody = ""
		return nil
	}
	now := m.now()
	scr := readClaudeTurnScreen(text)
	rec.claudeHintSeen = rec.claudeHintSeen || scr.hint

	if rec.state == StateWaitingInput {
		if !fresh {
			return nil
		}
		// Claude Code's dialogs take the place of the input box, recognised or not.
		dialog := matchApprovalPrompt(text) != "" || (rec.waitingOnDialog && !scr.inputBox)
		return m.leaveDialogLocked(rec, tickStart, dialog, scr.inputBox, scr.hint || scr.spinner || scr.ended)
	}

	// A session restored as working has not had the time to show its hint (R4F-05).
	wait := scr.turnOverAfter(rec.claudeHintSeen || rec.restoredWorking)
	if wait == 0 || rec.turnInBackground || matchApprovalPrompt(text) != "" {
		rec.turnOverBody = ""
		return nil
	}
	if rec.turnOverBody != scr.body {
		rec.turnOverBody, rec.turnOverSince, rec.turnOverOutputAt = scr.body, now, activityAt
		return nil
	}
	if now.Sub(rec.turnOverSince) < wait {
		return nil
	}
	// The user has seen the end of the turn if they caused it (Esc, or the answer to the
	// last dialog) or did anything in the terminal since; otherwise it finished unnoticed,
	// like Layer 3's quiet turns.
	seen := scr.interrupted || rec.dialogAnswered || m.isFocusedLocked(rec) ||
		(inputAt != 0 && rec.turnOverOutputAt <= inputAt+inputEchoWindowSecs)
	if seen {
		return m.applyTransitionLocked(rec, defaultStateForAgent(rec.agentType), "", false, false)
	}
	evt := m.applyTransitionLocked(rec, StateDone, "", true, false)
	rec.restoreInferredDone = true
	return evt
}

// leaveDialogLocked takes a hooked session waiting on a dialog back to working, without a
// notification, once the dialog has gone from its screen; which hook comes next depends on
// the answer, and may be minutes away. The screen was captured in the tick that began at
// tickStart. dialog: one is on it; back: the agent's normal screen is; moving: it shows the
// turn running (or over).
func (m *Machine) leaveDialogLocked(rec *sessionRecord, tickStart time.Time, dialog, back, moving bool) *SSEEvent {
	if tickStart.Before(rec.waitingSince) {
		return nil
	}
	if dialog {
		rec.waitingPromptSeen = true
		return nil
	}
	// The dialog is gone; or it never came up because the hook was late, and the turn
	// visibly went on without it. An error (StopFailure) is waited on without a dialog.
	gone := rec.waitingPromptSeen ||
		(rec.waitingOnDialog && moving && m.now().Sub(rec.waitingSince) >= dialogDrawGrace)
	if !back || !gone {
		return nil
	}
	evt := m.applyTransitionLocked(rec, StateWorking, "", rec.unreadDone, false)
	rec.dialogAnswered = true
	return evt
}

// deferDialogReminderLocked handles Claude Code's permission_prompt notification, sent for
// a dialog left unanswered for some seconds, and reports whether that is all there is to do.
//
// R4F-06: it can arrive after the answer, and then took a running session back to
// waiting_input with a second notification. Where PermissionRequest hooks report every
// dialog as it opens, the reminder tells nothing new while the session waits on one, and
// otherwise is checked against the screen by the next poll. Claude Code versions without
// that hook, and sessions that are not captured, depend on it as it comes.
func (m *Machine) deferDialogReminderLocked(rec *sessionRecord, sig *provider.HookSignal) bool {
	if !rec.permissionHook || !rec.hookedClaude() || rec.tmuxSessionID == "" || rec.agentPaneID == "" || rec.hidden {
		return false
	}
	if rec.state != StateWaitingInput || !rec.waitingOnDialog {
		rec.dialogReminderAt, rec.dialogReminderDetail = m.now(), sig.Detail
	}
	return true
}

// checkDialogReminderLocked settles a deferred reminder: the session waits if a dialog is
// on the screen captured in the tick that began at tickStart, or none could be captured.
func (m *Machine) checkDialogReminderLocked(rec *sessionRecord, text string, tickStart time.Time) *SSEEvent {
	if tickStart.Before(rec.dialogReminderAt) {
		return nil
	}
	if text == "" && m.now().Sub(rec.dialogReminderAt) < dialogReminderTimeout {
		return nil
	}
	rec.dialogReminderAt = time.Time{}
	if text != "" && matchApprovalPrompt(text) == "" && readClaudeTurnScreen(text).inputBox {
		return nil
	}
	if rec.state == StateWaitingInput && rec.waitingPromptSeen {
		return nil // the poller has found the dialog itself
	}
	evt := m.applyTransitionLocked(rec, StateWaitingInput, rec.dialogReminderDetail, false, true)
	rec.waitingOnDialog, rec.waitingPromptSeen = true, text != ""
	return evt
}
