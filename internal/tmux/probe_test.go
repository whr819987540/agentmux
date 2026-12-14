package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsNoServerRunning(t *testing.T) {
	yes := []error{
		errors.New("tmux list-sessions: exit status 1 (no server running on /tmp/tmux-1000/default)"),
		errors.New("tmux list-sessions: exit status 1 (error connecting to /tmp/tmux-1000/default (No such file or directory))"),
	}
	no := []error{
		nil,
		errors.New("tmux list-sessions: exit status 1 (no sessions)"),
		errors.New("tmux kill-session: exit status 1 (can't find session: $3)"),
		errors.New("tmux list-sessions: exit status 1 (error connecting to /tmp/tmux-1000/default (Permission denied))"),
		errors.New("tmux list-sessions: exit status 1 (server exited unexpectedly)"),
		errors.New("tmux list-sessions: exit status 1 (lost server)"),
		fmt.Errorf("tmux list-sessions: %w after 5s", ErrCommandTimeout),
		fmt.Errorf("tmux list-sessions: %w", context.DeadlineExceeded),
		// A timeout must never count, even if the text happened to match.
		fmt.Errorf("no server running?: %w", ErrCommandTimeout),
	}
	for _, err := range yes {
		if !IsNoServerRunning(err) {
			t.Errorf("IsNoServerRunning(%v) = false, want true", err)
		}
	}
	for _, err := range no {
		if IsNoServerRunning(err) {
			t.Errorf("IsNoServerRunning(%v) = true, want false", err)
		}
	}
}

func TestProbeServerWithFakeRunner(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		out     string
		err     error
		want    ServerProbe
		wantErr bool
	}{
		{name: "sessions", out: "$1\t1700000001\t1700000000\n$7\t1700000007\t1700000000\n", want: ServerProbe{Running: true, Sessions: []SessionIdentity{{"$1", 1700000001}, {"$7", 1700000007}}, ServerStarted: 1700000000}},
		{name: "no start time", out: "$1\t1700000001\n", want: ServerProbe{Running: true, Sessions: []SessionIdentity{{"$1", 1700000001}}}},
		{name: "stale socket", err: errors.New("exit status 1 (no server running on /tmp/tmux-1000/default)"), want: ServerProbe{Running: false}},
		{name: "never started", err: errors.New("exit status 1 (error connecting to /tmp/tmux-1000/x (No such file or directory))"), want: ServerProbe{Running: false}},
		{name: "empty server", err: errors.New("exit status 1 (no sessions)"), want: ServerProbe{Running: true}},
		{name: "timeout", err: fmt.Errorf("tmux list-sessions: %w after 5s", ErrCommandTimeout), wantErr: true},
		{name: "permission", err: errors.New("exit status 1 (error connecting to /tmp/tmux-1000/default (Permission denied))"), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := &fakeRunner{fn: func(args []string) (string, error) {
				if args[0] != "list-sessions" {
					t.Fatalf("unexpected tmux call %v", args)
				}
				return tc.out, tc.err
			}}
			got, err := NewClientWithRunner(r, "tmux", "").ProbeServer(ctx)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ProbeServer() = %+v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ProbeServer() error = %v", err)
			}
			if got.Running != tc.want.Running || got.ServerStarted != tc.want.ServerStarted || len(got.Sessions) != len(tc.want.Sessions) {
				t.Fatalf("ProbeServer() = %+v, want %+v", got, tc.want)
			}
			for i := range got.Sessions {
				if got.Sessions[i] != tc.want.Sessions[i] {
					t.Fatalf("ProbeServer() = %+v, want %+v", got, tc.want)
				}
			}
		})
	}
	p := ServerProbe{Running: true, Sessions: []SessionIdentity{{"$1", 10}}}
	if !p.Has("$1", 10) || p.Has("$1", 11) || p.Has("$2", 10) {
		t.Fatal("ServerProbe.Has mismatch")
	}
}

// TestProbeServerRealTmuxIsolatedSocket checks the classification against a real
// tmux server on a private socket (never the user's default server): never started
// and killed both read as "not running".
func TestProbeServerRealTmuxIsolatedSocket(t *testing.T) {
	bin := ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}
	t.Setenv("TMUX", "")
	sock := fmt.Sprintf("agentmux-probe-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		_ = exec.Command(bin, "-L", sock, "kill-server").Run()
		dir := os.Getenv("TMUX_TMPDIR")
		if dir == "" {
			dir = "/tmp"
		}
		_ = os.Remove(filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), sock))
	})
	c := NewClient(sock)
	ctx := context.Background()

	probe, err := c.ProbeServer(ctx)
	if err != nil || probe.Running {
		t.Fatalf("never-started server: ProbeServer() = %+v, %v; want not running", probe, err)
	}

	out, err := exec.Command(bin, "-L", sock, "-f", "/dev/null", "new-session", "-d", "-P", "-F", "#{session_id}\t#{session_created}", "sleep 600").CombinedOutput()
	if err != nil {
		t.Fatalf("new-session: %v (%s)", err, out)
	}
	id, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	probe, err = c.ProbeServer(ctx)
	if err != nil || !probe.Running || len(probe.Sessions) != 1 || probe.Sessions[0].ID != id || probe.Sessions[0].CreatedAt <= 0 ||
		probe.ServerStarted <= 0 || probe.ServerStarted > probe.Sessions[0].CreatedAt {
		t.Fatalf("running server: ProbeServer() = %+v, %v", probe, err)
	}

	if out, err := exec.Command(bin, "-L", sock, "kill-server").CombinedOutput(); err != nil {
		t.Fatalf("kill-server: %v (%s)", err, out)
	}
	// kill-server returns before the server has finished exiting: a probe in that
	// window can still connect and then get "server exited unexpectedly" / "lost
	// server". Those are transient errors (never "not running", so they can't mark
	// sessions lost); wait for the definite "no server running" answer.
	deadline := time.Now().Add(5 * time.Second)
	for {
		probe, err = c.ProbeServer(ctx)
		if (err == nil && !probe.Running) || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil || probe.Running {
		t.Fatalf("killed server: ProbeServer() = %+v, %v; want not running", probe, err)
	}
	// ListSessions keeps treating a missing server as "no sessions".
	if sessions, err := c.ListSessions(ctx); err != nil || len(sessions) != 0 {
		t.Fatalf("ListSessions() after kill-server = %v, %v", sessions, err)
	}
}
