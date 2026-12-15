package state

import (
	"strings"
	"testing"
)

// R3-M-30 fixtures: the bottom of a Claude Code pane in `"tui": "fullscreen"` mode with
// a custom status line, as captured by `tmux capture-pane -p`. Only the frame is kept
// (rules, menu, footer hints, status line); the transcript is placeholder text.
const (
	claudeRule        = "────────────────────────────────────────────────────────────────────────────────"
	claudeStatusLine1 = "  Model(xhigh) ~/proj (main*) ctx:120.0k+1.0k/1000k decode:100 hit:99%/97% cost:$1.00 5h:30%→12:40"
	claudeStatusLine2 = "  7d:80%→Tue 11:00 10:00:58 12-14"
	claudeModeLine    = "  ⏵⏵ auto mode on (shift+tab to cycle)"
)

func claudeScreen(parts ...string) string {
	return strings.Join(parts, "\n") + "\n"
}

// claudeBashPermission is Claude Code's Bash permission dialog with three options and
// the footer hint, above the status line and the mode line.
func claudeBashPermission(cursor int) string {
	opts := []string{
		"1. Yes",
		"2. Yes, and don't ask again for make commands in /home/user/proj",
		"3. No, and tell Claude what to do differently (esc)",
	}
	lines := []string{
		"● Placeholder transcript line.",
		"",
		"● Bash(make test)",
		"  ⎿  Running…",
		"",
		claudeRule,
		" Bash command",
		"",
		"   make test",
		"   Run the test suite",
		"",
		" Do you want to proceed?",
	}
	for i, o := range opts {
		marker := "  "
		if i+1 == cursor {
			marker = "❯ "
		}
		lines = append(lines, " "+marker+o)
	}
	lines = append(lines, "", " Esc to cancel · Tab to amend · ctrl+e to explain")
	return claudeScreen(append(lines, claudeStatusLine1, claudeStatusLine2, claudeModeLine)...)
}

func TestR3M30_MatchApprovalPromptFullscreenLayouts(t *testing.T) {
	cases := []struct {
		name, screen, want string
	}{
		{
			name:   "bash permission, status line wraps, mode line",
			screen: claudeBashPermission(1),
			want:   "Do you want to proceed?",
		},
		{
			name:   "cursor moved to the last option",
			screen: claudeBashPermission(3),
			want:   "Do you want to proceed?",
		},
		{
			name: "edit permission without a status line",
			screen: claudeScreen(
				claudeRule,
				" Edit file",
				" internal/foo.go",
				" ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
				"  12 -old",
				"  12 +new",
				" ╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌",
				" Do you want to make this edit to foo.go?",
				" ❯ 1. Yes",
				"   2. Yes, allow all edits during this session (shift+tab)",
				"   3. No, and tell Claude what to do differently (esc)",
				"",
				" Esc to cancel · Tab to amend",
			),
			want: "Do you want to make this edit to foo.go?",
		},
		{
			name: "boxed dialog of older versions",
			screen: claudeScreen(
				"╭──────────────────────────────────────────────────────╮",
				"│ Bash command                                         │",
				"│                                                      │",
				"│   make test                                          │",
				"│                                                      │",
				"│ Do you want to proceed?                              │",
				"│ ❯ 1. Yes                                             │",
				"│   2. Yes, and don't ask again for make commands      │",
				"│   3. No, and tell Claude what to do differently (esc)│",
				"╰──────────────────────────────────────────────────────╯",
				claudeStatusLine1,
				claudeModeLine,
			),
			want: "Do you want to proceed?",
		},
		{
			name: "question menu with option descriptions, cursor on option 2",
			screen: claudeScreen(
				claudeRule,
				" ☐ Approach",
				"",
				" Which approach should I take?",
				"",
				"   1. Small patch",
				"      Touch only the failing function.",
				" ❯ 2. Refactor",
				"      Split the module first.",
				"   3. Type something.",
				claudeRule,
				"   4. Chat about this",
				"",
				" Enter to select · ↑/↓ to navigate · Esc to cancel",
				claudeStatusLine1,
				claudeStatusLine2,
				claudeModeLine,
			),
			want: "Which approach should I take?",
		},
		{
			name:   "shell [y/N] prompt (legacy window)",
			screen: "$ sudo apt upgrade\nDo you want to continue? [Y/n]\n",
			want:   "Do you want to continue? [Y/n]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchApprovalPrompt(tc.screen); got != tc.want {
				t.Fatalf("matchApprovalPrompt() = %q, want %q\nscreen:\n%s", got, tc.want, tc.screen)
			}
		})
	}
}

// R3-M-30: widening the window must not read ordinary output as an approval prompt.
func TestR3M30_MatchApprovalPromptIgnoresOrdinaryOutput(t *testing.T) {
	idle := []string{"", claudeRule, "❯ ", claudeRule, claudeStatusLine1, claudeStatusLine2, claudeModeLine}
	cases := []struct{ name, screen string }{
		{
			name:   "agent prose asks whether to proceed, input box below",
			screen: claudeScreen(append([]string{"● The migration is ready.", "", "  Do you want to proceed?"}, idle...)...),
		},
		{
			name: "agent prose lists numbered options",
			screen: claudeScreen(append([]string{
				"● Two ways to fix it. Which do you prefer?",
				"",
				"  1. Yes, patch it in place",
				"  2. No, rewrite the module",
			}, idle...)...),
		},
		{
			name: "user types a numbered answer into the input box",
			screen: claudeScreen(
				"● Should I proceed with the rename?",
				"",
				claudeRule,
				"❯ 1. yes, but keep the old name as an alias",
				claudeRule,
				claudeStatusLine1,
				claudeModeLine,
			),
		},
		{
			name:   "working spinner",
			screen: claudeScreen(append([]string{"● Bash(make test)", "  ⎿  Running…", "", "✢ Stewing… (12s · ↓ 1.2k tokens)"}, idle...)...),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := matchApprovalPrompt(tc.screen); got != "" {
				t.Fatalf("matchApprovalPrompt() = %q, want no match\nscreen:\n%s", got, tc.screen)
			}
		})
	}
}

// R3-M-30 end to end: a hook-less Claude session that stops on the fullscreen permission
// dialog becomes waiting_input with a notification (Layer 3 runs the matcher before it
// would call the quiet pane done, R3-M-03), and stays waiting while the status line's
// clock ticks.
func TestR3M30_Layer3FullscreenPermissionDialogBecomesWaitingInput(t *testing.T) {
	f := newLayer3Fixture(t, "claude", "❯ ")
	_, events, cancel := f.m.Subscribe()
	defer cancel()
	f.startWorking()
	dialog := claudeBashPermission(1)
	f.tick(dialog, true)
	for i := 0; i < 4; i++ {
		f.tick(dialog, false)
	}
	got := f.state()
	if got.State != StateWaitingInput || got.UnreadDone || got.Detail != "Do you want to proceed?" {
		t.Fatalf("fullscreen permission dialog left %+v, want waiting_input with the question as detail", got)
	}
	notified := false
	for len(events) > 0 {
		if p, ok := (<-events).Data.(StateChangedPayload); ok && p.State == StateWaitingInput && p.ShouldNotify {
			notified = true
		}
	}
	if !notified {
		t.Fatal("waiting_input from the permission dialog was not notified")
	}

	// The status line's clock moves: the pane changes, the dialog is still there.
	f.tick(strings.Replace(dialog, "10:00:58", "10:01:58", 1), true)
	f.tick(strings.Replace(dialog, "10:00:58", "10:02:58", 1), true)
	if got := f.state(); got.State != StateWaitingInput {
		t.Fatalf("status line refresh under the dialog left %+v, want waiting_input", got)
	}
}

func TestCodexApprovalPromptsAndLayer3(t *testing.T) {
	codexExecDialog := strings.Join([]string{
		"Would you like to run the following command?",
		"",
		"  Reason: Run database migration",
		"",
		"  $ make migrate",
		"",
		"› 1. Yes, proceed (y)",
		"  2. Yes, and don't ask again for commands that start with `make migrate` (p)",
		"  3. No, and tell Codex what to do differently (esc)",
		"",
		"  Press enter to confirm or esc to cancel",
		"  gpt-5.4 · 92% left · ~/proj",
	}, "\n") + "\n"

	codexPatchDialog := strings.Join([]string{
		"Would you like to make the following edits?",
		"",
		"• Edited internal/server/handlers_tree.go (+5 -1)",
		"",
		"› 1. Yes, proceed (y)",
		"  2. Yes, and don't ask again for these files (a)",
		"  3. No, and tell Codex what to do differently (esc)",
		"",
		"  Press enter to confirm or esc to cancel",
		"  gpt-5.4 · 88% left · ~/proj",
	}, "\n") + "\n"

	if got := matchApprovalPrompt(codexExecDialog); got != "Would you like to run the following command?" {
		t.Fatalf("codex exec dialog = %q", got)
	}
	if got := matchApprovalPrompt(codexPatchDialog); got != "Would you like to make the following edits?" {
		t.Fatalf("codex patch dialog = %q", got)
	}

	// Hookless Codex session is Layer 3 eligible and transitions to waiting_input on approval dialog.
	f := newLayer3Fixture(t, "codex", "› ")
	f.startWorking()
	f.tick(codexExecDialog, true)
	for i := 0; i < 4; i++ {
		f.tick(codexExecDialog, false)
	}
	got := f.state()
	if got.State != StateWaitingInput || got.Detail != "Would you like to run the following command?" {
		t.Fatalf("codex Layer 3 dialog left %+v, want waiting_input", got)
	}
}
