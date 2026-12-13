package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSanitizedEnviron_DropsServiceManagerVarsAndSecrets(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"INVOCATION_ID=0123456789abcdef",
		"JOURNAL_STREAM=8:12345",
		"NOTIFY_SOCKET=/run/user/1000/systemd/notify",
		"SYSTEMD_EXEC_PID=42",
		"AGENTMUX_AUTH_TOKEN=secret-1",
		"AGENTMUX_AV_TOKEN=secret-2",
		"AGENTMUX_HOOK_URL=http://127.0.0.1:22180/api/hooks/agy",
		"INVOCATION_ID_SUFFIX=keep",
		"HOME=/home/dev",
		"MALFORMED",
	}
	got := SanitizedEnviron(in)
	want := []string{
		"PATH=/usr/bin",
		"AGENTMUX_HOOK_URL=http://127.0.0.1:22180/api/hooks/agy",
		"INVOCATION_ID_SUFFIX=keep",
		"HOME=/home/dev",
		"MALFORMED",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SanitizedEnviron() = %v, want %v", got, want)
	}
	// The input slice must not be modified in place.
	if in[1] != "INVOCATION_ID=0123456789abcdef" {
		t.Fatalf("SanitizedEnviron mutated its input: %v", in)
	}
}

// A tmux server forked by AgentMux (first command on a socket with no server)
// must not copy systemd context or AgentMux secrets into its global environment,
// from which every pane inherits.
func TestExecRunner_ForkedServerDoesNotInheritServiceEnvOrSecrets(t *testing.T) {
	bin := ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}

	t.Setenv("INVOCATION_ID", "agentmux-test-invocation")
	t.Setenv("JOURNAL_STREAM", "8:4242")
	t.Setenv("AGENTMUX_AUTH_TOKEN", "agentmux-test-secret")
	t.Setenv("AGENTMUX_AV_TOKEN", "agentmux-test-av-secret")
	t.Setenv("AGENTMUX_ENV_PROBE", "kept")

	sock := fmt.Sprintf("agentmux-env-%d-%d", os.Getpid(), time.Now().UnixNano())
	c := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	defer func() {
		_, _ = c.runner.Run(context.Background(), "kill-server")
	}()

	// -f /dev/null keeps the developer's tmux.conf out of the forked test server.
	if _, err := c.runner.Run(ctx, "-f", "/dev/null", "new-session", "-d", "-s", "env-probe", "/bin/sh"); err != nil {
		t.Fatalf("start isolated tmux server: %v", err)
	}
	out, err := c.runner.Run(ctx, "show-environment", "-g")
	if err != nil {
		t.Fatalf("show-environment -g: %v", err)
	}
	if !strings.Contains(out, "AGENTMUX_ENV_PROBE=kept") {
		t.Fatalf("expected ordinary variables to be inherited, global env:\n%s", out)
	}
	for _, key := range []string{"INVOCATION_ID", "JOURNAL_STREAM", "AGENTMUX_AUTH_TOKEN", "AGENTMUX_AV_TOKEN"} {
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, key+"=") {
				t.Fatalf("tmux global environment leaked %s: %q", key, line)
			}
		}
	}
}
