package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// startPrivateTmux starts a tmux server on a private socket and returns its name.
func startPrivateTmux(t *testing.T, sessions ...string) (bin, sock string) {
	t.Helper()
	bin = ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}
	sock = fmt.Sprintf("agentmux-r4-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() { _ = exec.Command(bin, "-L", sock, "kill-server").Run() })
	for _, name := range sessions {
		// -f /dev/null keeps the developer's tmux.conf out of the test server.
		out, err := exec.Command(bin, "-u", "-L", sock, "-f", "/dev/null", "new-session", "-d", "-s", name, "sleep 600").CombinedOutput()
		if err != nil {
			t.Fatalf("new-session %s: %v (%s)", name, err, out)
		}
	}
	return bin, sock
}

// useCLocale makes this process look like a service started without a UTF-8 locale.
// tmux also assumes UTF-8 when TMUX is set at all, so that has to go too.
func useCLocale(t *testing.T) {
	t.Helper()
	for _, k := range []string{"LC_ALL", "LC_CTYPE", "TMUX"} {
		t.Setenv(k, "") // restores the original value afterwards
		os.Unsetenv(k)
	}
	t.Setenv("LANG", "C")
}

// R4-state-04: without a UTF-8 locale tmux replaced the tabs between columns by "_",
// so every session vanished from the tree without an error.
func TestR4_RealTmuxWithoutUTF8Locale(t *testing.T) {
	_, sock := startPrivateTmux(t, "plain", "会话")
	useCLocale(t)
	c := NewClient(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	checkNames := func(what string, sessions []Session, err error) {
		t.Helper()
		var names []string
		for _, s := range sessions {
			names = append(names, s.Name)
		}
		if err != nil || strings.Join(names, ",") != "plain,会话" {
			t.Fatalf("%s = %q, %v; want plain,会话", what, names, err)
		}
	}
	sessions, err := c.ListSessions(ctx)
	checkNames("ListSessions", sessions, err)
	sessions, panes, err := c.ListSessionsAndPanes(ctx)
	checkNames("ListSessionsAndPanes", sessions, err)
	if len(panes) != 2 {
		t.Fatalf("ListSessionsAndPanes panes = %+v", panes)
	}
	if panes, err = c.ListPanes(ctx); err != nil || len(panes) != 2 {
		t.Fatalf("ListPanes = %+v, %v", panes, err)
	}
	probe, err := c.ProbeServer(ctx)
	if err != nil || !probe.Running || !probe.Has(sessions[1].ID, sessions[1].CreatedAt) {
		t.Fatalf("ProbeServer = %+v, %v", probe, err)
	}

	created, err := c.NewSession(ctx, NewSessionOpts{Name: "新建", Command: "printf '输出'; sleep 600"})
	if err != nil || created.Name != "新建" {
		t.Fatalf("NewSession = %+v, %v", created, err)
	}
	if panes, err = c.ListPanes(ctx); err != nil {
		t.Fatal(err)
	}
	paneID := panes[len(panes)-1].PaneID
	for text := ""; !strings.Contains(text, "输出"); time.Sleep(20 * time.Millisecond) {
		if text, err = c.CapturePane(ctx, paneID, 5); err != nil {
			t.Fatalf("CapturePane = %q, %v; want the UTF-8 text", text, err)
		}
	}
}

// R4-server-02: tmux_socket was documented as a socket path but always passed to -L,
// which only takes a name: tmux then found no server and every session looked lost.
func TestR4_SocketPathReachesTheSameServer(t *testing.T) {
	bin, sock := startPrivateTmux(t, "one", "two")
	out, err := exec.Command(bin, "-L", sock, "display-message", "-p", "#{socket_path}").Output()
	path := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(path, "/") {
		t.Fatalf("socket_path = %q, %v", path, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, socket := range []string{sock, path} {
		c := NewClient(socket)
		if sessions, err := c.ListSessions(ctx); err != nil || len(sessions) != 2 {
			t.Fatalf("ListSessions on %q = %+v, %v", socket, sessions, err)
		}
		if probe, err := c.ProbeServer(ctx); err != nil || !probe.Running || len(probe.Sessions) != 2 {
			t.Fatalf("ProbeServer on %q = %+v, %v", socket, probe, err)
		}
	}
}

// R4-state-04: output without a single line AgentMux understands is an error. Read as
// "no sessions" it cleared the state of every live session.
func TestR4_UnparsableListingIsAnError(t *testing.T) {
	mangled := "$0_plain_1700000000_1700000000_0__\n$1_other_1700000001_1700000001_0__\n"
	c := NewClientWithRunner(&fakeRunner{fn: func([]string) (string, error) { return mangled, nil }}, "tmux", "")
	ctx := context.Background()
	if s, err := c.ListSessions(ctx); err == nil {
		t.Errorf("ListSessions = %+v, want an error", s)
	}
	if p, err := c.ListPanes(ctx); err == nil {
		t.Errorf("ListPanes = %+v, want an error", p)
	}
	if s, p, err := c.ListSessionsAndPanes(ctx); err == nil {
		t.Errorf("ListSessionsAndPanes = %+v, %+v, want an error", s, p)
	}
	if p, err := c.ProbeServer(ctx); err == nil {
		t.Errorf("ProbeServer = %+v, want an error", p)
	}

	// No output at all still means an empty server.
	empty := NewClientWithRunner(&fakeRunner{fn: func([]string) (string, error) { return "\n", nil }}, "tmux", "")
	if s, err := empty.ListSessions(ctx); err != nil || len(s) != 0 {
		t.Errorf("ListSessions without output = %+v, %v", s, err)
	}
}
