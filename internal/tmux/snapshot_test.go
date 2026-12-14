package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// R3-M-24: one list-panes call yields both lists.
func TestListSessionsAndPanesParsesOneListPanes(t *testing.T) {
	line := func(cols ...string) string { return strings.Join(cols, "\t") }
	out := strings.Join([]string{
		line("$1", "@1", "1", "0", "%1", "1", "claude", "100", "/home/u/a", "120", "40", "1700000100",
			"proj-1", "1700000001", "1700000050", "1", "proj", "manual:proj-1", "✳ title\twith tab"),
		line("$1", "@2", "0", "1", "%2", "1", "zsh", "101", "/home/u/a", "80", "24", "1700000090",
			"proj-1", "1700000001", "1700000050", "1", "proj", "manual:proj-1", "zsh"),
		line("$2", "@3", "1", "0", "%3", "1", "agy", "102", "/home/u/b", "100", "30", "1700000200",
			"b-2", "1700000002", "1700000060", "0", "", "", ""),
	}, "\n") + "\n"
	r := &fakeRunner{fn: func(args []string) (string, error) { return out, nil }}
	sessions, panes, err := NewClientWithRunner(r, "tmux", "").ListSessionsAndPanes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 1 || r.calls[0].args[0] != "list-panes" || r.calls[0].args[1] != "-a" {
		t.Fatalf("tmux calls = %v, want one list-panes -a", r.calls)
	}
	wantSessions := []Session{
		{ID: "$1", Name: "proj-1", CreatedAt: 1700000001, ActivityAt: 1700000050, Attached: true, CCProject: "proj", NameOrigin: "manual:proj-1"},
		{ID: "$2", Name: "b-2", CreatedAt: 1700000002, ActivityAt: 1700000060},
	}
	if !reflect.DeepEqual(sessions, wantSessions) {
		t.Fatalf("sessions = %+v\nwant %+v", sessions, wantSessions)
	}
	if len(panes) != 3 || panes[0].Title != "✳ title\twith tab" || panes[0].CWD != "/home/u/a" || panes[0].PID != 100 ||
		panes[0].WindowActivity != 1700000100 || !panes[0].WindowActive || panes[1].WindowBellFlag != true || panes[2].Command != "agy" {
		t.Fatalf("panes = %+v", panes)
	}

	r.fn = func([]string) (string, error) { return "", errors.New("exit status 1 (no server running on /tmp/x)") }
	if s, p, err := NewClientWithRunner(r, "tmux", "").ListSessionsAndPanes(context.Background()); err != nil || s != nil || p != nil {
		t.Fatalf("no server: %v %v %v, want empty lists", s, p, err)
	}
}

// R3-M-24: one tmux invocation captures several panes; the per-call marker splits the
// output, and a command list tmux aborted returns the panes captured before the error.
func TestCapturePanesSplitsOneInvocation(t *testing.T) {
	var args []string
	r := &fakeRunner{fn: func(a []string) (string, error) {
		args = a
		var b strings.Builder
		for i := 0; i+1 < len(a); i++ {
			switch {
			case a[i] == "capture-pane":
				fmt.Fprintf(&b, "content of %s\n\n", a[i+3])
			case a[i] == "display-message":
				b.WriteString(a[i+2] + "\n")
			}
		}
		return b.String(), nil
	}}
	c := NewClientWithRunner(r, "tmux", "")
	got, err := c.CapturePanes(context.Background(), []string{"%1", "%7"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 1 {
		t.Fatalf("tmux calls = %d, want 1", len(r.calls))
	}
	want := map[string]string{"%1": "content of %1\n\n", "%7": "content of %7\n\n"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CapturePanes = %q, want %q (args %q)", got, want, args)
	}

	// tmux aborted at the second pane: only the first is returned, with the error.
	r.fn = func(a []string) (string, error) {
		return "content of %1\n" + a[9] + "\n", errors.New("exit status 1 (can't find pane: %7)")
	}
	got, err = c.CapturePanes(context.Background(), []string{"%1", "%7"}, 10)
	if err == nil || len(got) != 1 || got["%1"] != "content of %1\n" {
		t.Fatalf("partial batch = %q, %v", got, err)
	}

	// Pane text that merely contains a marker-like line cannot end a pane early.
	r.fn = func(a []string) (string, error) {
		return "agentmux-capture-fake-0\n" + a[9] + "\n", nil
	}
	got, err = c.CapturePanes(context.Background(), []string{"%1"}, 10)
	if err != nil || got["%1"] != "agentmux-capture-fake-0\n" {
		t.Fatalf("marker-like content = %q, %v", got, err)
	}
	if _, err := c.CapturePanes(context.Background(), []string{"%1", "$2"}, 10); err == nil {
		t.Fatal("invalid pane id accepted")
	}
}

// R3-M-24 against a real tmux server on a private socket (never the user's server):
// ListSessionsAndPanes must agree with ListSessions + ListPanes (including session
// user options read in pane context), and CapturePanes with CapturePane per pane.
func TestSnapshotAndBatchCaptureRealTmux(t *testing.T) {
	bin := ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}
	t.Setenv("TMUX", "")
	sock := fmt.Sprintf("agentmux-snap-%d-%d", os.Getpid(), time.Now().UnixNano())
	t.Cleanup(func() {
		_ = exec.Command(bin, "-L", sock, "kill-server").Run()
		dir := os.Getenv("TMUX_TMPDIR")
		if dir == "" {
			dir = "/tmp"
		}
		_ = os.Remove(filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), sock))
	})
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(bin, append([]string{"-L", sock, "-f", "/dev/null"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("new-session", "-d", "-s", "alpha", "-x", "80", "-y", "12", "printf 'alpha line\\n'; sleep 600")
	run("new-session", "-d", "-s", "beta", "-x", "90", "-y", "10", "printf 'beta 1\\nbeta 2\\n'; sleep 600")
	run("split-window", "-t", "beta", "-d", "printf 'beta split\\n'; sleep 600")
	run("set-option", "-t", "alpha", OptionCCProject, "proj-a")
	run("set-option", "-t", "beta", OptionNameOrigin, ManualNameOrigin("beta"))
	time.Sleep(300 * time.Millisecond)

	c := NewClient(sock)
	ctx := context.Background()
	wantSessions, err := c.ListSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantPanes, err := c.ListPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sessions, panes, err := c.ListSessionsAndPanes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sessions, wantSessions) {
		t.Fatalf("ListSessionsAndPanes sessions = %+v\nListSessions = %+v", sessions, wantSessions)
	}
	if !reflect.DeepEqual(panes, wantPanes) {
		t.Fatalf("ListSessionsAndPanes panes = %+v\nListPanes = %+v", panes, wantPanes)
	}
	if len(sessions) != 2 || sessions[0].CCProject != "proj-a" || sessions[1].NameOrigin != "manual:beta" || len(panes) != 3 {
		t.Fatalf("unexpected snapshot: %+v / %d panes", sessions, len(panes))
	}

	ids := make([]string, 0, len(panes))
	for _, p := range panes {
		ids = append(ids, p.PaneID)
	}
	batch, err := c.CapturePanes(ctx, ids, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		single, err := c.CapturePane(ctx, id, 10)
		if err != nil {
			t.Fatal(err)
		}
		if batch[id] != single {
			t.Fatalf("batch capture of %s = %q, single = %q", id, batch[id], single)
		}
	}

	// A pane that has gone away stops tmux's command list; the panes before it come back.
	partial, err := c.CapturePanes(ctx, []string{ids[0], "%9999", ids[1]}, 10)
	if err == nil {
		t.Fatal("capture of a missing pane did not fail")
	}
	if partial[ids[0]] != batch[ids[0]] {
		t.Fatalf("partial batch lost the pane before the failure: %q", partial)
	}
	if _, ok := partial[ids[1]]; ok {
		t.Fatalf("partial batch returned a pane after the failure: %q", partial)
	}

	if out, err := exec.Command(bin, "-L", sock, "kill-server").CombinedOutput(); err != nil {
		t.Fatalf("kill-server: %v (%s)", err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		s, p, err := c.ListSessionsAndPanes(ctx)
		if (err == nil && s == nil && p == nil) || time.Now().After(deadline) {
			if err != nil || s != nil || p != nil {
				t.Fatalf("after kill-server: %v %v %v", s, p, err)
			}
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}
