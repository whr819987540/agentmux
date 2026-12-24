package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R4F-11: a stray argument after a subcommand ended flag parsing silently, so
// `hooks install claude x --settings P` merged into the default settings file.
func TestR4F_HooksRejectStrayArguments(t *testing.T) {
	home := t.TempDir()
	other := filepath.Join(home, "other.json")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"install", "claude", "x", "--settings", other}, `agentmux hooks install claude: unexpected argument "x"`},
		{[]string{"install", "claude", "codex"}, `one agent per command`},
		{[]string{"install", "claude", "--settings", other, "agy"}, `unexpected argument "agy"`},
		{[]string{"install", "claude", "--dry-run", "true"}, `unexpected argument "true"`},
		{[]string{"print", "claude", "codex"}, `agentmux hooks print claude: unexpected argument "codex"`},
	} {
		var out, errOut bytes.Buffer
		code := runHooks(tc.args, &out, &errOut, home, "", "")
		if code != 2 || out.Len() != 0 || !strings.Contains(errOut.String(), tc.want) || !strings.Contains(errOut.String(), "Usage:") {
			t.Errorf("hooks %v: exit %d, want 2 and %q in:\n%s%s", tc.args, code, tc.want, out.String(), errOut.String())
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("rejected commands wrote to HOME: %v %v", entries, err)
	}

	// The documented forms still work, with flags in any order after the agent.
	for _, args := range [][]string{
		{"print", "claude"},
		{"install", "claude", "--dry-run"},
		{"install", "claude", "--settings", other, "--dry-run"},
		{"install", "claude", "--dry-run=true", "--settings=" + other},
		{"install", "claude", "--settings", other},
	} {
		var out, errOut bytes.Buffer
		if code := runHooks(args, &out, &errOut, home, "", ""); code != 0 {
			t.Errorf("hooks %v: exit %d: %s", args, code, errOut.String())
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("--settings was not used: %v", err)
	}
}

func TestR4F_DoctorRejectsStrayArguments(t *testing.T) {
	home := t.TempDir()
	cfgPath := writeTestConfig(t, home, "127.0.0.1:1", "")
	deps := fakeDoctorDeps(home)
	checked := false
	deps.tmuxList = func(context.Context, string) (int, error) { checked = true; return 3, nil }
	for _, args := range [][]string{{"foo"}, {"foo", "--config", cfgPath}, {"--config", cfgPath, "claude"}} {
		var out, errOut bytes.Buffer
		if code := runDoctor(args, &out, &errOut, deps); code != 2 || out.Len() != 0 ||
			!strings.Contains(errOut.String(), "agentmux doctor: unexpected argument") || !strings.Contains(errOut.String(), "-claude-settings") {
			t.Errorf("doctor %v: exit %d, want 2 and the flags in:\n%s%s", args, code, out.String(), errOut.String())
		}
	}
	if checked {
		t.Fatal("a rejected doctor command ran its checks")
	}
	var out, errOut bytes.Buffer
	if code := runDoctor([]string{"--config", cfgPath, "--system"}, &out, &errOut, deps); code == 2 || !checked {
		t.Fatalf("doctor with flags only: exit %d\n%s%s", code, out.String(), errOut.String())
	}
}
