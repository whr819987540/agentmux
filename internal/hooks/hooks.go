// Package hooks generates and installs the agent hook configuration that feeds
// AgentMux's Layer 1 state detection (R3-M-21): Claude Code's settings.json
// "hooks" section, Codex CLI's hooks.json "hooks" section, and the Antigravity
// CLI's hooks.json "agentmux" block, all calling deploy/agentmux_hook.py.
//
// Merging is idempotent and conservative: an event that already runs an
// AgentMux forwarder is left alone, nothing else in the file is touched, key
// order is kept, and the previous file is backed up before it is replaced.
package hooks

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/whr-pc/agentmux/deploy"
	"github.com/whr-pc/agentmux/internal/config"
)

const (
	AgentClaude = "claude"
	AgentAGY    = "agy"
	AgentCodex  = "codex"

	// AGYBlock is the name of AgentMux's block in the Antigravity hooks.json.
	AGYBlock = "agentmux"

	claudeTimeoutSeconds = 5
	codexTimeoutSeconds  = 5
	agyTimeoutSeconds    = 2
)

// forwarderNames identify an AgentMux forwarder in an existing hook command.
var forwarderNames = []string{"agentmux_hook.py", "agy_hook_agentmux.py"}

// ClaudeEvents are the Claude Code hook events AgentMux's Claude provider
// understands (internal/provider/claude.go). toolEvent marks the ones that take
// a tool matcher.
var ClaudeEvents = []struct {
	Name      string
	ToolEvent bool
}{
	{"SessionStart", false},
	{"UserPromptSubmit", false},
	{"PreToolUse", true},
	{"PermissionRequest", true},
	{"PostToolUse", true},
	{"PostToolUseFailure", true},
	{"Notification", false},
	{"Stop", false},
	{"StopFailure", false},
	{"SessionEnd", false},
}

// AGYEvents are the six Antigravity CLI hook events (internal/provider/agy.go).
var AGYEvents = []struct {
	Name      string
	ToolEvent bool
}{
	{"SessionStart", false},
	{"PreInvocation", false},
	{"PreToolUse", true},
	{"PostToolUse", true},
	{"PostInvocation", false},
	{"Stop", false},
}

// CodexEvents are the Codex CLI hook events AgentMux's Codex provider
// understands (internal/provider/codex.go). Codex matches all tools/sources
// when "matcher" is omitted (it uses Rust regex, where "*" is invalid).
var CodexEvents = []struct {
	Name      string
	ToolEvent bool
}{
	{"SessionStart", false},
	{"UserPromptSubmit", false},
	{"PreToolUse", true},
	{"PermissionRequest", true},
	{"PostToolUse", true},
	{"Stop", false},
	{"Interrupt", false},
	{"SessionEnd", false},
}

// DefaultScriptPath is where `hooks install` puts the forwarder for agent:
// the Antigravity hooks directory (the path existing installs already use), or
// AgentMux's data directory for Claude Code and Codex.
func DefaultScriptPath(home, agent string) string {
	if agent == AgentAGY {
		return filepath.Join(home, ".gemini", "antigravity-cli", "hooks", "agy_hook_agentmux.py")
	}
	return filepath.Join(home, ".local", "share", "agentmux", "hooks", "agentmux_hook.py")
}

// DefaultSettingsPath is the file `hooks install` merges into: Claude Code's
// user settings ($CLAUDE_CONFIG_DIR/settings.json or ~/.claude/settings.json),
// Codex CLI's hooks ($CODEX_HOME/hooks.json or ~/.codex/hooks.json), or the
// Antigravity CLI's hooks.json.
func DefaultSettingsPath(home, agent, configDir string) string {
	switch agent {
	case AgentAGY:
		return filepath.Join(home, ".gemini", "antigravity-cli", "hooks", "hooks.json")
	case AgentCodex:
		if configDir != "" {
			return filepath.Join(configDir, "hooks.json")
		}
		return filepath.Join(home, ".codex", "hooks.json")
	default:
		if configDir != "" {
			return filepath.Join(configDir, "settings.json")
		}
		return filepath.Join(home, ".claude", "settings.json")
	}
}

// Command is the hook command line for agent running the forwarder at script.
func Command(agent, script string) string {
	return "python3 -I " + shellQuote(script) + " --agent " + agent
}

func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r == '/' || r == '.' || r == '_' || r == '-' || r == '$' || r == '~' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
	}) < 0 {
		return s
	}
	if strings.Contains(s, "$HOME") {
		// Keep $HOME expandable: double quotes, escaping what double quotes treat specially.
		r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`")
		return `"` + r.Replace(s) + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func commandHook(cmd string, timeout int) *object {
	h := newObject()
	h.set("type", "command")
	h.set("command", cmd)
	h.set("timeout", timeout)
	return h
}

func claudeGroup(cmd string, toolEvent bool) *object {
	g := newObject()
	if toolEvent {
		g.set("matcher", "*")
	}
	g.set("hooks", []any{commandHook(cmd, claudeTimeoutSeconds)})
	return g
}

func codexGroup(cmd string) *object {
	g := newObject()
	g.set("hooks", []any{commandHook(cmd, codexTimeoutSeconds)})
	return g
}

func agyEntry(cmd string, toolEvent bool) *object {
	if !toolEvent {
		return commandHook(cmd, agyTimeoutSeconds)
	}
	g := newObject()
	g.set("matcher", ".*")
	g.set("hooks", []any{commandHook(cmd, agyTimeoutSeconds)})
	return g
}

// Snippet returns the configuration to merge for agent, calling the forwarder
// at script: {"hooks": {...}} for Claude Code's settings.json, or
// {"agentmux": {...}} for the Antigravity hooks.json.
func Snippet(agent, script string) ([]byte, error) {
	out, _, _, err := Merge(agent, nil, script)
	return out, err
}

// Merge adds AgentMux's hooks for agent to the settings file content existing
// (empty for a new file). It returns the new content, whether it changed, and
// the events it added.
func Merge(agent string, existing []byte, script string) ([]byte, bool, []string, error) {
	root, err := parseJSON(existing)
	if err != nil {
		return nil, false, nil, fmt.Errorf("parse existing settings: %w", err)
	}
	cmd := Command(agent, script)
	var added []string
	switch agent {
	case AgentClaude:
		added, err = mergeClaude(root, cmd)
	case AgentAGY:
		added, err = mergeAGY(root, cmd)
	case AgentCodex:
		added, err = mergeCodex(root, cmd)
	default:
		return nil, false, nil, fmt.Errorf("unknown agent %q (want claude, agy, or codex)", agent)
	}
	if err != nil {
		return nil, false, nil, err
	}
	if len(added) == 0 && len(bytes.TrimSpace(existing)) > 0 {
		return existing, false, nil, nil
	}
	return encodeJSON(root), len(added) > 0, added, nil
}

func mergeClaude(root *object, cmd string) ([]string, error) {
	hooksVal, ok := root.get("hooks")
	if !ok {
		hooksVal = newObject()
		root.set("hooks", hooksVal)
	}
	hooksObj, ok := hooksVal.(*object)
	if !ok {
		return nil, errors.New(`"hooks" is not an object`)
	}
	var added []string
	for _, ev := range ClaudeEvents {
		groups, _ := hooksObj.get(ev.Name)
		list, ok := groups.([]any)
		if groups != nil && !ok {
			return nil, fmt.Errorf(`"hooks.%s" is not a list`, ev.Name)
		}
		if runsForwarder(list) {
			continue
		}
		hooksObj.set(ev.Name, append(list, claudeGroup(cmd, ev.ToolEvent)))
		added = append(added, ev.Name)
	}
	return added, nil
}

func mergeCodex(root *object, cmd string) ([]string, error) {
	hooksVal, ok := root.get("hooks")
	if !ok {
		hooksVal = newObject()
		root.set("hooks", hooksVal)
	}
	hooksObj, ok := hooksVal.(*object)
	if !ok {
		return nil, errors.New(`"hooks" is not an object`)
	}
	var added []string
	for _, ev := range CodexEvents {
		groups, _ := hooksObj.get(ev.Name)
		list, ok := groups.([]any)
		if groups != nil && !ok {
			return nil, fmt.Errorf(`"hooks.%s" is not a list`, ev.Name)
		}
		if runsForwarder(list) {
			continue
		}
		hooksObj.set(ev.Name, append(list, codexGroup(cmd)))
		added = append(added, ev.Name)
	}
	return added, nil
}

func mergeAGY(root *object, cmd string) ([]string, error) {
	blockVal, ok := root.get(AGYBlock)
	if !ok {
		blockVal = newObject()
		blockVal.(*object).set("enabled", true)
		root.set(AGYBlock, blockVal)
	}
	block, ok := blockVal.(*object)
	if !ok {
		return nil, fmt.Errorf("%q is not an object", AGYBlock)
	}
	var added []string
	for _, ev := range AGYEvents {
		entries, _ := block.get(ev.Name)
		list, ok := entries.([]any)
		if entries != nil && !ok {
			return nil, fmt.Errorf(`"%s.%s" is not a list`, AGYBlock, ev.Name)
		}
		if runsForwarder(list) {
			continue
		}
		block.set(ev.Name, append(list, agyEntry(cmd, ev.ToolEvent)))
		added = append(added, ev.Name)
	}
	return added, nil
}

// runsForwarder reports whether a list of hook entries (plain command hooks,
// or matcher groups with a "hooks" list) already calls an AgentMux forwarder.
func runsForwarder(list []any) bool { return len(forwarderCommands(list)) > 0 }

// forwarderCommands returns the commands in list that call an AgentMux forwarder.
func forwarderCommands(list []any) []string {
	var out []string
	for _, e := range list {
		obj, ok := e.(*object)
		if !ok {
			continue
		}
		if c, ok := obj.vals["command"].(string); ok && mentionsForwarder(c) {
			out = append(out, c)
		}
		if inner, ok := obj.vals["hooks"].([]any); ok {
			out = append(out, forwarderCommands(inner)...)
		}
	}
	return out
}

func mentionsForwarder(cmd string) bool {
	for _, n := range forwarderNames {
		if strings.Contains(cmd, n) {
			return true
		}
	}
	return false
}

// Status summarizes how a settings file feeds AgentMux (for doctor).
type Status struct {
	// Registered lists the events that run an AgentMux forwarder.
	Registered []string
	// Missing lists the events that do not.
	Missing []string
	// Disabled is true when the Antigravity block exists with "enabled": false.
	Disabled bool
	// Commands lists the distinct forwarder commands of the registered events.
	Commands []string
}

// ForwarderPath returns the forwarder script a hook command runs, with a leading ~,
// $HOME or ${HOME} expanded to home. ok is false when the path cannot be told without
// running the command (another variable, a wrapper that may change directory).
func ForwarderPath(command, home string) (path string, ok bool) {
	for _, w := range shellWords(command) {
		if !mentionsForwarder(w.text) {
			continue
		}
		p := w.text
		if !w.literal {
			for _, prefix := range []string{"~/", "$HOME/", "${HOME}/"} {
				if rest, found := strings.CutPrefix(p, prefix); found {
					p = filepath.Join(home, rest)
					break
				}
			}
			if strings.ContainsAny(p, "$`") {
				return "", false
			}
		}
		if !slices.Contains(forwarderNames, filepath.Base(p)) {
			return "", false
		}
		// A relative path is only certain to be one in the form Command generates.
		return p, filepath.IsAbs(p) || strings.HasPrefix(command, "python3 -I ")
	}
	return "", false
}

type shellWord struct {
	text string
	// literal is true when the word is single-quoted: the shell expands nothing in it.
	literal bool
}

// shellWords splits a hook command into words, removing quotes and backslashes. It
// covers what hook commands use, not the whole shell grammar.
func shellWords(command string) []shellWord {
	var (
		words []shellWord
		cur   strings.Builder
		in    bool // inside a word
		lit   bool
		quote rune
		esc   bool
	)
	for _, r := range command {
		switch {
		case esc:
			cur.WriteRune(r)
			esc = false
		case r == '\\' && quote != '\'':
			esc, in = true, true
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, in = r, true
			lit = lit || r == '\''
		case strings.ContainsRune(" \t\n;&|", r):
			if in {
				words = append(words, shellWord{cur.String(), lit})
			}
			cur.Reset()
			in, lit = false, false
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if in {
		words = append(words, shellWord{cur.String(), lit})
	}
	return words
}

// Inspect reports which of agent's events a settings file routes to AgentMux.
func Inspect(agent string, content []byte) (Status, error) {
	root, err := parseJSON(content)
	if err != nil {
		return Status{}, err
	}
	var st Status
	var container *object
	events := ClaudeEvents
	switch agent {
	case AgentClaude:
		if v, ok := root.get("hooks"); ok {
			container, _ = v.(*object)
		}
	case AgentCodex:
		events = CodexEvents
		if v, ok := root.get("hooks"); ok {
			container, _ = v.(*object)
		}
	case AgentAGY:
		events = AGYEvents
		if v, ok := root.get(AGYBlock); ok {
			container, _ = v.(*object)
			if container != nil {
				if en, ok := container.get("enabled"); ok && en == false {
					st.Disabled = true
				}
			}
		}
	default:
		return st, fmt.Errorf("unknown agent %q", agent)
	}
	for _, ev := range events {
		var list []any
		if container != nil {
			list, _ = container.vals[ev.Name].([]any)
		}
		if cmds := forwarderCommands(list); len(cmds) > 0 {
			st.Registered = append(st.Registered, ev.Name)
			for _, c := range cmds {
				if !slices.Contains(st.Commands, c) {
					st.Commands = append(st.Commands, c)
				}
			}
		} else {
			st.Missing = append(st.Missing, ev.Name)
		}
	}
	return st, nil
}

// InstallOptions configures Install.
type InstallOptions struct {
	Agent        string
	ScriptPath   string
	SettingsPath string
	DryRun       bool
	Now          func() time.Time
}

// InstallResult says what Install did (or would do, for a dry run).
type InstallResult struct {
	ScriptPath     string
	ScriptChanged  bool
	ScriptBackup   string
	SettingsPath   string
	AddedEvents    []string
	SettingsBackup string
	// NewSettings is the merged settings content (also for a dry run).
	NewSettings []byte
	// Disabled is set when the Antigravity block exists but is disabled; Install
	// does not enable it.
	Disabled bool
}

// Install writes the forwarder to ScriptPath and merges the hooks into
// SettingsPath. Files that change are backed up first (<file>.bak-agentmux-<time>).
func Install(opts InstallOptions) (InstallResult, error) {
	res := InstallResult{ScriptPath: opts.ScriptPath, SettingsPath: opts.SettingsPath}
	if opts.Agent != AgentClaude && opts.Agent != AgentAGY && opts.Agent != AgentCodex {
		return res, fmt.Errorf("unknown agent %q (want claude, agy, or codex)", opts.Agent)
	}
	if opts.ScriptPath == "" || opts.SettingsPath == "" {
		return res, errors.New("script and settings paths are required")
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	stamp := now().Format("20060102-150405")

	oldScript, err := os.ReadFile(opts.ScriptPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	res.ScriptChanged = !bytes.Equal(oldScript, deploy.HookForwarder)

	existing, err := os.ReadFile(opts.SettingsPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	merged, changed, added, err := Merge(opts.Agent, existing, opts.ScriptPath)
	if err != nil {
		return res, fmt.Errorf("%s: %w", opts.SettingsPath, err)
	}
	res.AddedEvents = added
	res.NewSettings = merged
	if st, err := Inspect(opts.Agent, merged); err == nil {
		res.Disabled = st.Disabled
	}
	if opts.DryRun {
		return res, nil
	}

	if res.ScriptChanged {
		if oldScript != nil {
			res.ScriptBackup = opts.ScriptPath + ".bak-agentmux-" + stamp
			if err := writeFileAtomic(res.ScriptBackup, oldScript, 0o755); err != nil {
				return res, err
			}
		}
		if err := writeFileAtomic(opts.ScriptPath, deploy.HookForwarder, 0o755); err != nil {
			return res, err
		}
	}
	if changed {
		mode := os.FileMode(0o600)
		if existing != nil {
			if info, err := os.Stat(opts.SettingsPath); err == nil {
				mode = info.Mode().Perm()
			}
			res.SettingsBackup = opts.SettingsPath + ".bak-agentmux-" + stamp
			if err := writeFileAtomic(res.SettingsBackup, existing, mode); err != nil {
				return res, err
			}
		}
		if err := writeFileAtomic(opts.SettingsPath, merged, mode); err != nil {
			return res, err
		}
	}
	return res, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	path, err := config.ResolveWritePath(path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}
