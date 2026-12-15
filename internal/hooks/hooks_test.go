package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/deploy"
)

// The snippets shipped in deploy/hooks are what `agentmux hooks print` would
// generate for $HOME-relative paths. AGENTMUX_UPDATE_SNIPPETS=1 rewrites them.
func TestR3M21_ShippedSnippetsMatchGenerator(t *testing.T) {
	for _, tc := range []struct{ agent, script, file string }{
		{AgentClaude, "$HOME/.local/share/agentmux/hooks/agentmux_hook.py", "claude-settings.json"},
		{AgentAGY, "$HOME/.gemini/antigravity-cli/hooks/agy_hook_agentmux.py", "agy-hooks.json"},
		{AgentCodex, "$HOME/.local/share/agentmux/hooks/agentmux_hook.py", "codex-hooks.json"},
	} {
		want, err := Snippet(tc.agent, tc.script)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("..", "..", "deploy", "hooks", tc.file)
		if os.Getenv("AGENTMUX_UPDATE_SNIPPETS") == "1" {
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s is stale; regenerate with AGENTMUX_UPDATE_SNIPPETS=1 go test ./internal/hooks/\n--- want\n%s", path, want)
		}
		var parsed map[string]any
		if err := json.Unmarshal(got, &parsed); err != nil {
			t.Fatalf("%s is not valid JSON: %v", path, err)
		}
	}
}

// R3-M-21: the Claude snippet covers every event the Claude provider parses
// and the AGY block all six AGY events, each calling the forwarder.
func TestR3M21_SnippetsCoverEveryEvent(t *testing.T) {
	claude, _ := Snippet(AgentClaude, "/opt/hook.py")
	var c struct {
		Hooks map[string][]struct {
			Matcher *string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(claude, &c); err != nil {
		t.Fatal(err)
	}
	for _, ev := range ClaudeEvents {
		groups := c.Hooks[ev.Name]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("claude %s = %+v", ev.Name, groups)
		}
		h := groups[0].Hooks[0]
		if h.Type != "command" || h.Command != "python3 -I /opt/hook.py --agent claude" || h.Timeout <= 0 {
			t.Fatalf("claude %s hook = %+v", ev.Name, h)
		}
		if (groups[0].Matcher != nil) != ev.ToolEvent {
			t.Fatalf("claude %s matcher = %v, tool event %v", ev.Name, groups[0].Matcher, ev.ToolEvent)
		}
	}
	agy, _ := Snippet(AgentAGY, "/opt/my hooks/agy_hook_agentmux.py")
	st, err := Inspect(AgentAGY, agy)
	if err != nil || len(st.Registered) != 6 || len(st.Missing) != 0 || st.Disabled {
		t.Fatalf("agy snippet status = %+v, %v", st, err)
	}
	if !strings.Contains(string(agy), `"python3 -I '/opt/my hooks/agy_hook_agentmux.py' --agent agy"`) {
		t.Fatalf("agy command not shell-quoted:\n%s", agy)
	}

	codex, err := Snippet(AgentCodex, "/opt/agentmux_hook.py")
	if err != nil {
		t.Fatal(err)
	}
	var cx struct {
		Hooks map[string][]struct {
			Matcher *string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(codex, &cx); err != nil {
		t.Fatal(err)
	}
	for _, ev := range CodexEvents {
		groups := cx.Hooks[ev.Name]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("codex %s = %+v", ev.Name, groups)
		}
		h := groups[0].Hooks[0]
		if h.Type != "command" || h.Command != "python3 -I /opt/agentmux_hook.py --agent codex" || h.Timeout <= 0 {
			t.Fatalf("codex %s hook = %+v", ev.Name, h)
		}
		if groups[0].Matcher != nil {
			t.Fatalf("codex %s should omit matcher (Rust regex rejects '*'), got %q", ev.Name, *groups[0].Matcher)
		}
	}
	codexSt, err := Inspect(AgentCodex, codex)
	if err != nil || len(codexSt.Registered) != len(CodexEvents) || len(codexSt.Missing) != 0 || codexSt.Disabled {
		t.Fatalf("codex snippet status = %+v, %v", codexSt, err)
	}
}

// R3-M-21: merging keeps everything the user has (other hooks, other keys, key
// order), adds only missing events, and is idempotent.
func TestR3M21_MergeIsConservativeAndIdempotent(t *testing.T) {
	existing := []byte(`{
  "theme": "dark",
  "hooks": {
    "Stop": [{"hooks": [{"type": "command", "command": "notify-send done"}]}],
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "python3 /x/agentmux_hook.py --agent claude"}]}]
  },
  "model": "opus",
  "statusLine": {"type": "command", "command": "~/.claude/statusline.sh", "padding": 0}
}`)
	out, changed, added, err := Merge(AgentClaude, existing, "/h/agentmux_hook.py")
	if err != nil || !changed {
		t.Fatalf("merge: changed=%v err=%v", changed, err)
	}
	if strings.Contains(strings.Join(added, ","), "PreToolUse") || len(added) != len(ClaudeEvents)-1 {
		t.Fatalf("added = %v, want every event but PreToolUse (already forwarded)", added)
	}
	s := string(out)
	if !(strings.Index(s, `"theme"`) < strings.Index(s, `"hooks"`) && strings.Index(s, `"hooks"`) < strings.Index(s, `"model"`) && strings.Index(s, `"model"`) < strings.Index(s, `"statusLine"`)) {
		t.Fatalf("key order changed:\n%s", s)
	}
	for _, keep := range []string{"notify-send done", `"padding": 0`, `"matcher": "Bash"`} {
		if !strings.Contains(s, keep) {
			t.Fatalf("merge dropped %q:\n%s", keep, s)
		}
	}
	var parsed struct {
		Hooks map[string][]any `json:"hooks"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Hooks["Stop"]) != 2 || len(parsed.Hooks["PreToolUse"]) != 1 {
		t.Fatalf("Stop groups = %d (want user's + ours), PreToolUse = %d (want untouched)", len(parsed.Hooks["Stop"]), len(parsed.Hooks["PreToolUse"]))
	}
	again, changed, added, err := Merge(AgentClaude, out, "/h/agentmux_hook.py")
	if err != nil || changed || len(added) != 0 || !bytes.Equal(again, out) {
		t.Fatalf("second merge changed=%v added=%v err=%v", changed, added, err)
	}

	// AGY: other blocks are untouched; an existing agentmux block keeps its entries.
	agyExisting := []byte(`{"sensitive-guard": {"enabled": true, "PreToolUse": [{"matcher": "read_file", "hooks": [{"type": "command", "command": "python3 guard.py"}]}]},
"agentmux": {"enabled": true, "Stop": [{"type": "command", "command": "python3 -I /old/agy_hook_agentmux.py", "timeout": 2}]}}`)
	out, changed, added, err = Merge(AgentAGY, agyExisting, "/new/agy_hook_agentmux.py")
	if err != nil || !changed || len(added) != 5 {
		t.Fatalf("agy merge: changed=%v added=%v err=%v", changed, added, err)
	}
	if !strings.Contains(string(out), "/old/agy_hook_agentmux.py") || !strings.Contains(string(out), "python3 guard.py") {
		t.Fatalf("agy merge lost entries:\n%s", out)
	}

	// Malformed input is refused, never overwritten.
	for _, bad := range []string{`{"hooks": []}`, `[1,2]`, `{"hooks": {"Stop": {}}}`, `{"a": 1} trailing`} {
		if _, _, _, err := Merge(AgentClaude, []byte(bad), "/h.py"); err == nil {
			t.Fatalf("merge accepted %q", bad)
		}
	}
}

// R3-M-21: install writes the forwarder and the settings, backs up what it
// replaces, reports a disabled AGY block without enabling it, and a dry run
// writes nothing. Everything happens under a temporary HOME.
func TestR3M21_InstallUnderTemporaryHome(t *testing.T) {
	home := t.TempDir()
	now := func() time.Time { return time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC) }
	settings := DefaultSettingsPath(home, AgentClaude, "")
	script := DefaultScriptPath(home, AgentClaude)

	res, err := Install(InstallOptions{Agent: AgentClaude, ScriptPath: script, SettingsPath: settings, DryRun: true, Now: now})
	if err != nil || len(res.AddedEvents) != len(ClaudeEvents) {
		t.Fatalf("dry run: %+v %v", res, err)
	}
	if _, err := os.Stat(settings); !os.IsNotExist(err) {
		t.Fatal("dry run wrote the settings file")
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatal("dry run wrote the script")
	}

	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte(`{"model": "opus"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = Install(InstallOptions{Agent: AgentClaude, ScriptPath: script, SettingsPath: settings, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(script); !bytes.Equal(b, deploy.HookForwarder) {
		t.Fatal("forwarder not installed")
	}
	if info, _ := os.Stat(script); info.Mode().Perm() != 0o755 {
		t.Fatalf("forwarder mode = %v", info.Mode())
	}
	if b, _ := os.ReadFile(res.SettingsBackup); string(b) != `{"model": "opus"}` {
		t.Fatalf("backup = %q", b)
	}
	if info, _ := os.Stat(settings); info.Mode().Perm() != 0o600 {
		t.Fatalf("settings mode = %v, want the original 0600", info.Mode())
	}
	st, _ := Inspect(AgentClaude, mustRead(t, settings))
	if len(st.Missing) != 0 {
		t.Fatalf("after install missing = %v", st.Missing)
	}
	// Idempotent: nothing to do, no new backup.
	res, err = Install(InstallOptions{Agent: AgentClaude, ScriptPath: script, SettingsPath: settings, Now: func() time.Time { return now().Add(time.Hour) }})
	if err != nil || res.ScriptChanged || len(res.AddedEvents) != 0 || res.SettingsBackup != "" {
		t.Fatalf("second install: %+v %v", res, err)
	}

	// AGY with a disabled block: events added, block left disabled and reported.
	agySettings := DefaultSettingsPath(home, AgentAGY, "")
	if err := os.MkdirAll(filepath.Dir(agySettings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agySettings, []byte(`{"agentmux": {"enabled": false}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err = Install(InstallOptions{Agent: AgentAGY, ScriptPath: DefaultScriptPath(home, AgentAGY), SettingsPath: agySettings, Now: now})
	if err != nil || !res.Disabled || len(res.AddedEvents) != 6 {
		t.Fatalf("agy install: %+v %v", res, err)
	}
	if !strings.Contains(string(mustRead(t, agySettings)), `"enabled": false`) {
		t.Fatal("install enabled a block the user disabled")
	}

	// Codex: installs shared forwarder and merges into $CODEX_HOME/hooks.json conservatively.
	codexHome := filepath.Join(home, "custom-codex")
	codexSettings := DefaultSettingsPath(home, AgentCodex, codexHome)
	if codexSettings != filepath.Join(codexHome, "hooks.json") {
		t.Fatalf("codex settings path = %q", codexSettings)
	}
	if err := os.MkdirAll(filepath.Dir(codexSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(codexSettings, []byte(`{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": "echo user-hook"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = Install(InstallOptions{Agent: AgentCodex, ScriptPath: DefaultScriptPath(home, AgentCodex), SettingsPath: codexSettings, Now: now})
	if err != nil || len(res.AddedEvents) != len(CodexEvents) {
		t.Fatalf("codex install: %+v %v", res, err)
	}
	codexContent := mustRead(t, codexSettings)
	if !strings.Contains(string(codexContent), "echo user-hook") {
		t.Fatalf("codex install dropped existing user hook:\n%s", codexContent)
	}
	st, err = Inspect(AgentCodex, codexContent)
	if err != nil || len(st.Missing) != 0 {
		t.Fatalf("codex inspect after install = %+v, %v", st, err)
	}
	res, err = Install(InstallOptions{Agent: AgentCodex, ScriptPath: DefaultScriptPath(home, AgentCodex), SettingsPath: codexSettings, Now: now})
	if err != nil || res.ScriptChanged || len(res.AddedEvents) != 0 {
		t.Fatalf("second codex install not idempotent: %+v %v", res, err)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
