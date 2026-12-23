package hooks

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/deploy"
)

// R4-server-05 / R4-state-08: install replaced a symlinked settings.json (dotfiles) by a
// regular file, and the file it pointed to never got the hooks.
func TestR4_InstallWritesThroughSymlinks(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "dotfiles")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsTarget := filepath.Join(repo, "claude.json")
	scriptTarget := filepath.Join(repo, "hook.py")
	for path, content := range map[string]string{settingsTarget: `{"model": "opus"}`, scriptTarget: "old forwarder"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	settings := DefaultSettingsPath(home, AgentClaude, "")
	script := DefaultScriptPath(home, AgentClaude)
	for link, target := range map[string]string{settings: settingsTarget, script: scriptTarget} {
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	res, err := Install(InstallOptions{Agent: AgentClaude, ScriptPath: script, SettingsPath: settings,
		Now: func() time.Time { return time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{settings, script} {
		if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("%s is no longer a symlink: %v %v", link, info, err)
		}
	}
	if st, err := Inspect(AgentClaude, mustRead(t, settingsTarget)); err != nil || len(st.Missing) != 0 {
		t.Fatalf("link target lacks hooks: %+v %v", st, err)
	}
	if info, _ := os.Stat(settingsTarget); info.Mode().Perm() != 0o644 {
		t.Fatalf("settings mode = %v, want the original 0644", info.Mode())
	}
	if !bytes.Equal(mustRead(t, scriptTarget), deploy.HookForwarder) {
		t.Fatal("link target is not the new forwarder")
	}
	// Backups stay next to the path given, as before.
	if res.SettingsBackup != settings+".bak-agentmux-20261224-100000" || string(mustRead(t, res.SettingsBackup)) != `{"model": "opus"}` {
		t.Fatalf("settings backup = %q", res.SettingsBackup)
	}
	if string(mustRead(t, res.ScriptBackup)) != "old forwarder" {
		t.Fatalf("script backup = %q", res.ScriptBackup)
	}
	if left, _ := filepath.Glob(filepath.Join(repo, ".*.tmp")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestForwarderPath(t *testing.T) {
	for _, tc := range []struct{ command, want string }{
		{Command(AgentClaude, "/x/agentmux_hook.py"), "/x/agentmux_hook.py"},
		{Command(AgentClaude, "/my dir/it's/agentmux_hook.py"), "/my dir/it's/agentmux_hook.py"},
		{Command(AgentAGY, "$HOME/h/agy_hook_agentmux.py"), "/home/u/h/agy_hook_agentmux.py"},
		{Command(AgentClaude, "$HOME/my dir/agentmux_hook.py"), "/home/u/my dir/agentmux_hook.py"},
		{"python3 ~/h/agentmux_hook.py --agent claude", "/home/u/h/agentmux_hook.py"},
		{`/usr/bin/python3 "${HOME}/h/agentmux_hook.py"`, "/home/u/h/agentmux_hook.py"},
		{Command(AgentClaude, "deploy/agentmux_hook.py"), "deploy/agentmux_hook.py"},
		// Not decidable without running it.
		{"cd /x && python3 agentmux_hook.py", ""},
		{"bash -c 'python3 $HOME/h/agentmux_hook.py'", ""},
		{`python3 "$CLAUDE_PROJECT_DIR/agentmux_hook.py"`, ""},
		{"/x/agentmux_hook.py.sh", ""},
		{"echo done", ""},
	} {
		got, ok := ForwarderPath(tc.command, "/home/u")
		if ok != (tc.want != "") || (ok && got != tc.want) {
			t.Errorf("ForwarderPath(%s) = %q, %v; want %q", tc.command, got, ok, tc.want)
		}
	}
	st, err := Inspect(AgentClaude, []byte(`{"hooks": {"Stop": [{"hooks": [{"command": "python3 /a/agentmux_hook.py"}]}], "SessionEnd": [{"hooks": [{"command": "python3 /a/agentmux_hook.py"}]}]}}`))
	if err != nil || strings.Join(st.Commands, "|") != "python3 /a/agentmux_hook.py" {
		t.Fatalf("Inspect commands = %q, %v", st.Commands, err)
	}
}
