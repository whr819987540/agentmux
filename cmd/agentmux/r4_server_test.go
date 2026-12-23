package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/hooks"
)

// R4-server-01: a relative (or literal ~) --script went into the settings as given, so
// the hook command failed with exit status 2, which blocks Claude Code, in every
// session started in another directory.
func TestR4_HooksInstallWritesAbsolutePaths(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(home, "release")
	if err := os.MkdirAll(release, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(release)

	for i, tc := range []struct{ script, settings, wantScript, wantSettings string }{
		{"deploy/agentmux_hook.py", "conf/settings.json", filepath.Join(release, "deploy", "agentmux_hook.py"), filepath.Join(release, "conf", "settings.json")},
		{"~/hooks/agentmux_hook.py", "~/c1/settings.json", filepath.Join(home, "hooks", "agentmux_hook.py"), filepath.Join(home, "c1", "settings.json")},
		{"$HOME/hooks2/agentmux_hook.py", "$HOME/c2/settings.json", filepath.Join(home, "hooks2", "agentmux_hook.py"), filepath.Join(home, "c2", "settings.json")},
	} {
		var out, errOut bytes.Buffer
		if code := runHooks([]string{"install", "claude", "--script=" + tc.script, "--settings=" + tc.settings}, &out, &errOut, home, "", ""); code != 0 {
			t.Fatalf("case %d: install exit %d: %s", i, code, errOut.String())
		}
		settings, err := os.ReadFile(tc.wantSettings)
		if err != nil {
			t.Fatalf("case %d: settings not where they belong: %v", i, err)
		}
		if want := `"python3 -I ` + tc.wantScript + ` --agent claude"`; !strings.Contains(string(settings), want) {
			t.Fatalf("case %d: settings lack %s:\n%s", i, want, settings)
		}
		if _, err := os.Stat(tc.wantScript); err != nil {
			t.Fatalf("case %d: forwarder not installed: %v", i, err)
		}
	}

	// An empty path is still refused instead of becoming the current directory.
	var out, errOut bytes.Buffer
	if code := runHooks([]string{"install", "claude", "--script", ""}, &out, &errOut, home, "", ""); code != 1 {
		t.Fatalf("empty --script: exit %d, %s", code, errOut.String())
	}
}

func TestR4_HooksPrintKeepsThePortableForm(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(home)
	for script, want := range map[string]string{
		"$HOME/.local/share/agentmux/hooks/agentmux_hook.py": "python3 -I $HOME/.local/share/agentmux/hooks/agentmux_hook.py --agent claude",
		"deploy/agentmux_hook.py":                            "python3 -I " + home + "/deploy/agentmux_hook.py --agent claude",
	} {
		var out, errOut bytes.Buffer
		if code := runHooks([]string{"print", "claude", "--script", script}, &out, &errOut, home, "", ""); code != 0 || !strings.Contains(out.String(), `"`+want+`"`) {
			t.Fatalf("print --script %s: exit %d, want %s in:\n%s%s", script, code, want, out.String(), errOut.String())
		}
	}
}

// R4-server-01: doctor called hooks fine whose forwarder does not exist.
func TestR4_DoctorChecksTheForwarder(t *testing.T) {
	home := t.TempDir()
	cfgPath := writeTestConfig(t, home, "127.0.0.1:1", "")
	settings := filepath.Join(home, "settings.json")
	script := filepath.Join(home, "agentmux_hook.py")
	doctor := func(hookScript string) string {
		t.Helper()
		snippet, err := hooks.Snippet(hooks.AgentClaude, hookScript)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(settings, snippet, 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errOut bytes.Buffer
		runDoctor([]string{"--config", cfgPath, "--claude-settings", settings}, &out, &errOut, fakeDoctorDeps(home))
		return out.String()
	}
	if out := doctor(script); !strings.Contains(out, "[WARN] hooks/claude hooks run "+script+", which does not exist") {
		t.Fatalf("missing forwarder not reported:\n%s", out)
	}
	if out := doctor("deploy/agentmux_hook.py"); !strings.Contains(out, "[WARN] hooks/claude hooks run the relative path deploy/agentmux_hook.py") {
		t.Fatalf("relative forwarder not reported:\n%s", out)
	}
	if err := os.WriteFile(script, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, ok := range []string{script, "$HOME/agentmux_hook.py"} {
		if out := doctor(ok); strings.Contains(out, "[WARN] hooks/claude") {
			t.Fatalf("doctor complains about the existing forwarder %s:\n%s", ok, out)
		}
	}
}

// TestR4_MainProcess is not a test: it is agentmux's main() for the test below.
func TestR4_MainProcess(t *testing.T) {
	args, ok := os.LookupEnv("AGENTMUX_TEST_MAIN_ARGS")
	if !ok {
		t.Skip("helper process of TestR4_StrayArgumentsDoNotStartAServer")
	}
	os.Args = append([]string{"agentmux"}, strings.Fields(args)...)
	flag.CommandLine = flag.NewFlagSet("agentmux", flag.ExitOnError)
	main()
	os.Exit(0)
}

// R4-server-04: a misspelt subcommand, or one after a flag, was ignored and started a
// server that opened state.db and took the port.
func TestR4_StrayArgumentsDoNotStartAServer(t *testing.T) {
	home := t.TempDir()
	run := func(args string) (int, string, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestR4_MainProcess$")
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home,
			"AGENTMUX_TEST_MAIN_ARGS=" + args,
			// Should it start after all: nothing of the developer's machine is touched.
			"AGENTMUX_LISTEN_ADDR=127.0.0.1:0", "AGENTMUX_TMUX_SOCKET=agentmux-r4-no-server", "AGENTMUX_AGENTSVIEW_URL=http://127.0.0.1:1",
		}
		var out, errOut bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err := cmd.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("agentmux %s: %v", args, err)
		}
		return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
	}

	for args, want := range map[string]string{
		"doctro":                      `unknown command or argument "doctro"`,
		"version":                     "did you mean agentmux --version?",
		"rollback":                    "did you mean agentmux --rollback?",
		"--listen 127.0.0.1:0 doctor": "the doctor subcommand must come first",
		"--version extra":             `unknown command or argument "extra"`,
	} {
		code, _, errOut := run(args)
		if code != 2 || !strings.Contains(errOut, want) || !strings.Contains(errOut, "agentmux --help") {
			t.Fatalf("agentmux %s: exit %d, want 2 and %q in:\n%s", args, code, want, errOut)
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("rejected commands wrote to HOME: %v %v", entries, err)
	}
	if code, out, errOut := run("--version"); code != 0 || !strings.HasPrefix(out, "agentmux v") {
		t.Fatalf("agentmux --version: exit %d, %q %q", code, out, errOut)
	}
}
