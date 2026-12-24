package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/hooks"
)

// R3-L-16: the command line had four flags and Go's default usage text: no word
// on where the config lives, which environment variables exist or how to do the
// usual operations.

func printUsage(w io.Writer, fs *flag.FlagSet) {
	fmt.Fprint(w, `AgentMux: terminal cockpit for agent sessions running in tmux.

Usage:
  agentmux [flags]                          run the server
  agentmux doctor [flags]                   check config, tmux, AgentsView, the running
                                            server, the systemd unit and agent hooks
  agentmux hooks print claude|agy|codex     print the hook configuration to merge
  agentmux hooks install claude|agy|codex   install the forwarder and merge the hooks
                                            (idempotent, backs up what it changes)

Flags:
`)
	fs.SetOutput(w)
	fs.PrintDefaults()
	fmt.Fprintf(w, `
Configuration:
  File: $AGENTMUX_CONFIG, or ~/.config/agentmux/config.toml (TOML). Keys:
    %s
  Unknown keys are reported as warnings at startup and by "agentmux doctor".
  The server reads the file once at start; restart it after a change:
    systemctl --user restart agentmux.service

Environment (overrides the file):
`, strings.Join(config.KnownKeys(), ", "))
	fmt.Fprintf(w, "  %-33s %s\n", "AGENTMUX_CONFIG", "config file path")
	for _, ev := range config.EnvVars {
		key := ""
		if ev.Key != "" {
			key = " (" + ev.Key + ")"
		}
		fmt.Fprintf(w, "  %-33s %s%s\n", ev.Name, ev.Desc, key)
	}
	fmt.Fprint(w, `
Common tasks:
  Print the access token for a new client     agentmux --init-token
  Rotate the access token                     agentmux --rotate-token
      then restart the service, enter the new token in every browser and in the
      desktop client's settings. This is the only way to lock out a client that
      holds the token: "sign out everywhere" (DELETE /api/auth/sessions) revokes
      browser session cookies only, and the desktop client signs in again by itself.
  Check the installation                      agentmux doctor
  Send agent hooks to AgentMux                agentmux hooks install claude   (or agy, codex)
  Undo the last self-update                   agentmux --rollback, then restart the service
  Diagnostics of the running server           curl -H "Authorization: Bearer $TOKEN" \
                                                http://127.0.0.1:22180/api/diagnostics
`)
}

// runRotateToken implements --rotate-token (R3-L-16).
func runRotateToken(stdout, stderr io.Writer, cfg *config.Config) int {
	tok, err := cfg.RotateAuthToken()
	if err != nil {
		fmt.Fprintf(stderr, "agentmux --rotate-token: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, tok)
	fmt.Fprintf(stderr, `New auth_token written to %s. The running server still uses the old one.
Next:
  1. systemctl --user restart agentmux.service
     (every browser session and every client using the old token is locked out)
  2. Sign in again in each browser with the new token.
  3. Put the new token into the desktop client's settings window: "sign out
     everywhere" alone never locks out a client that holds the old token.
Hook forwarders need no token.
`, cfg.ConfigPath)
	return 0
}

// runHooks implements `agentmux hooks print|install claude|agy|codex` (R3-M-21).
func runHooks(args []string, stdout, stderr io.Writer, home, claudeConfigDir, codexHome string) int {
	usage := func() int {
		fmt.Fprint(stderr, `Usage:
  agentmux hooks print claude|agy|codex [--script PATH]
  agentmux hooks install claude|agy|codex [--script PATH] [--settings PATH] [--dry-run]

print    writes the configuration to merge to stdout.
install  copies the hook forwarder (agentmux_hook.py) to --script and merges the
         hooks into --settings: events that already run an AgentMux forwarder are
         left alone, nothing else in the file changes, and changed files are
         backed up as <file>.bak-agentmux-<time> first.

Defaults:
  claude  --script ~/.local/share/agentmux/hooks/agentmux_hook.py
          --settings $CLAUDE_CONFIG_DIR/settings.json or ~/.claude/settings.json
          (a Claude Code started through a wrapper with its own config directory
          needs --settings <that directory>/settings.json)
  agy     --script ~/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py
          --settings ~/.gemini/antigravity-cli/hooks/hooks.json
  codex   --script ~/.local/share/agentmux/hooks/agentmux_hook.py
          --settings $CODEX_HOME/hooks.json or ~/.codex/hooks.json
Restart running agent sessions to pick the hooks up.
`)
		return 2
	}
	if len(args) < 2 || (args[0] != "print" && args[0] != "install") {
		return usage()
	}
	action, agent := args[0], args[1]
	if agent != hooks.AgentClaude && agent != hooks.AgentAGY && agent != hooks.AgentCodex {
		fmt.Fprintf(stderr, "unknown agent %q\n", agent)
		return usage()
	}
	configDir := ""
	switch agent {
	case hooks.AgentClaude:
		configDir = claudeConfigDir
	case hooks.AgentCodex:
		configDir = codexHome
	}
	fs := flag.NewFlagSet("hooks "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	script := fs.String("script", hooks.DefaultScriptPath(home, agent), "where the forwarder is (installed)")
	settings := fs.String("settings", hooks.DefaultSettingsPath(home, agent, configDir), "settings file to merge into (install)")
	dryRun := fs.Bool("dry-run", false, "show what install would write, change nothing")
	if err := fs.Parse(args[2:]); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		hint := ""
		if a := fs.Arg(0); a == hooks.AgentClaude || a == hooks.AgentAGY || a == hooks.AgentCodex {
			hint = "one agent per command; "
		}
		rejectSubcommandArg(stderr, "hooks "+action+" "+agent, fs.Arg(0), hint)
		return usage()
	}
	// Agents run the hook command from their own working directory, where a relative
	// script does not exist: python3 then exits with 2, which blocks Claude Code's
	// prompts and tools (R4-server-01).
	var err error
	if action != "print" || !strings.HasPrefix(*script, "$HOME/") { // print keeps the portable form
		if *script, err = absUserPath(*script, home); err != nil {
			fmt.Fprintf(stderr, "agentmux hooks %s: --script: %v\n", action, err)
			return 1
		}
	}
	if *settings, err = absUserPath(*settings, home); err != nil {
		fmt.Fprintf(stderr, "agentmux hooks %s: --settings: %v\n", action, err)
		return 1
	}
	if action == "print" {
		out, err := hooks.Snippet(agent, *script)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		_, _ = stdout.Write(out)
		return 0
	}
	res, err := hooks.Install(hooks.InstallOptions{Agent: agent, ScriptPath: *script, SettingsPath: *settings, DryRun: *dryRun})
	if err != nil {
		fmt.Fprintf(stderr, "agentmux hooks install %s: %v\n", agent, err)
		return 1
	}
	verb := ""
	if *dryRun {
		verb = "would be "
	}
	if res.ScriptChanged {
		fmt.Fprintf(stdout, "forwarder %s%s\n", verb+"written: ", res.ScriptPath)
		if res.ScriptBackup != "" {
			fmt.Fprintf(stdout, "  previous forwarder saved as %s\n", res.ScriptBackup)
		}
	} else {
		fmt.Fprintf(stdout, "forwarder up to date: %s\n", res.ScriptPath)
	}
	if len(res.AddedEvents) > 0 {
		fmt.Fprintf(stdout, "hooks %sadded to %s: %s\n", verb, res.SettingsPath, strings.Join(res.AddedEvents, ", "))
		if res.SettingsBackup != "" {
			fmt.Fprintf(stdout, "  previous settings saved as %s\n", res.SettingsBackup)
		}
		if *dryRun {
			fmt.Fprintf(stdout, "--- %s after install:\n%s", res.SettingsPath, res.NewSettings)
		}
	} else {
		fmt.Fprintf(stdout, "hooks already registered in %s\n", res.SettingsPath)
	}
	if res.Disabled {
		fmt.Fprintf(stdout, "note: the %q block in %s is disabled (\"enabled\": false); enable it to send hooks\n", hooks.AGYBlock, res.SettingsPath)
	}
	if agent == hooks.AgentAGY {
		fmt.Fprintln(stdout, "If your Antigravity setup keeps a second hooks.json (e.g. ~/.gemini/config/hooks.json), run install again with --settings for it.")
	}
	if agent == hooks.AgentCodex {
		fmt.Fprintln(stdout, "In Codex CLI, run /hooks inside a session to approve user hooks if prompted.")
	}
	if !*dryRun {
		fmt.Fprintln(stdout, "Restart running agent sessions to pick the hooks up; `agentmux doctor` shows whether hooks arrive.")
	}
	return 0
}

// absUserPath makes a path from the command line absolute. It expands a leading ~ or
// $HOME itself: the shell leaves both alone in --script=~/x and in quotes.
func absUserPath(p, home string) (string, error) {
	if p == "" {
		return "", nil
	}
	for _, prefix := range []string{"~/", "$HOME/", "${HOME}/"} {
		if rest, ok := strings.CutPrefix(p, prefix); ok {
			return filepath.Join(home, rest), nil
		}
	}
	return filepath.Abs(p)
}

// rejectExtraArg reports an argument left over after the server's flags (R4-server-04).
// Such arguments used to be ignored, so a misspelt subcommand, or one written after a
// flag, started a second server.
func rejectExtraArg(stderr io.Writer, arg string, fs *flag.FlagSet) int {
	switch {
	case arg == "doctor" || arg == "hooks" || arg == "help":
		fmt.Fprintf(stderr, "agentmux: the %s subcommand must come first: agentmux %s [flags]\n", arg, arg)
	case fs.Lookup(arg) != nil:
		fmt.Fprintf(stderr, "agentmux: unknown command %q (did you mean agentmux --%s?)\n", arg, arg)
	default:
		fmt.Fprintf(stderr, "agentmux: unknown command or argument %q\n", arg)
	}
	fmt.Fprintln(stderr, "Run agentmux --help for usage.")
	return 2
}

// rejectSubcommandArg reports an argument that is not a flag of the subcommand
// (R4F-11). Flag parsing stops there, so the flags after it would be ignored too: a
// mistyped `hooks install` wrote to the default settings file instead of --settings.
func rejectSubcommandArg(stderr io.Writer, command, arg, hint string) {
	fmt.Fprintf(stderr, "agentmux %s: unexpected argument %q (%snothing was done)\n", command, arg, hint)
}

// homeDir is os.UserHomeDir with a readable error.
func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("cannot determine the home directory")
	}
	return home, nil
}
