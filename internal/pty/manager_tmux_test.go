package pty

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/tmux"
)

func TestBuildDetachOnDestroyArgs(t *testing.T) {
	got := BuildDetachOnDestroyArgs("", "$12")
	want := []string{"-u", "set-option", "-t", "$12", "detach-on-destroy", "on"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("detach-on-destroy args = %v, want %v", got, want)
	}
	gotSock := BuildDetachOnDestroyArgs("custom", "$12")
	wantSock := []string{"-u", "-L", "custom", "set-option", "-t", "$12", "detach-on-destroy", "on"}
	if !reflect.DeepEqual(gotSock, wantSock) {
		t.Fatalf("detach-on-destroy socket args = %v, want %v", gotSock, wantSock)
	}
}

func TestAttachEnviron_ScrubsSecretsAndPinsTerminal(t *testing.T) {
	got := attachEnviron([]string{
		"PATH=/usr/bin",
		"TERM=screen",
		"COLORTERM=24bit",
		"INVOCATION_ID=abc",
		"JOURNAL_STREAM=8:1",
		"AGENTMUX_AUTH_TOKEN=secret",
		"AGENTMUX_AV_TOKEN=secret",
		"LANG=C.UTF-8",
	})
	want := []string{"PATH=/usr/bin", "LANG=C.UTF-8", "TERM=xterm-256color", "COLORTERM=truecolor"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("attachEnviron() = %v, want %v", got, want)
	}
}

type isolatedTmux struct {
	t    *testing.T
	bin  string
	sock string
}

func newIsolatedTmux(t *testing.T) *isolatedTmux {
	t.Helper()
	bin := tmux.ResolveTmuxBinary()
	if _, err := exec.LookPath(bin); err != nil {
		t.Skipf("tmux binary %q unavailable: %v", bin, err)
	}
	// Allow attaching even when the test itself runs inside tmux.
	t.Setenv("TMUX", "")
	it := &isolatedTmux{
		t:    t,
		bin:  bin,
		sock: fmt.Sprintf("agentmux-pty-%d-%d", os.Getpid(), time.Now().UnixNano()),
	}
	t.Cleanup(func() {
		_ = exec.Command(bin, "-L", it.sock, "kill-server").Run()
	})
	return it
}

func (it *isolatedTmux) run(args ...string) string {
	it.t.Helper()
	full := append([]string{"-L", it.sock}, args...)
	out, err := exec.Command(it.bin, full...).CombinedOutput()
	if err != nil {
		it.t.Fatalf("tmux %s: %v (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out))
}

// R2-L-04: with a non-default `detach-on-destroy`, tmux used to switch the
// Web terminal's attach client to another session when the bridged session
// ended. The bridged session must now end the attach client instead, without
// changing the global option or other sessions.
func TestDefaultStarter_SessionEndDetachesInsteadOfSwitching(t *testing.T) {
	it := newIsolatedTmux(t)

	// -f /dev/null keeps the developer's tmux.conf out of the test server.
	it.run("-f", "/dev/null", "new-session", "-d", "-s", "bridged", "/bin/sh")
	it.run("set-option", "-g", "detach-on-destroy", "off")
	it.run("new-session", "-d", "-s", "other", "/bin/sh")
	bridgedID := it.run("display-message", "-p", "-t", "bridged", "#{session_id}")
	otherID := it.run("display-message", "-p", "-t", "other", "#{session_id}")

	mgr := NewManager(it.bin, it.sock)
	sess, err := mgr.defaultStarter(context.Background(), bridgedID, 80, 24, AttachOptions{})
	if err != nil {
		t.Fatalf("defaultStarter: %v", err)
	}
	defer func() { _ = sess.Terminate() }()
	go func() { _, _ = io.Copy(io.Discard, sess) }()

	waitFor := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", desc)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFor("attach client on bridged session", func() bool {
		return it.run("list-clients", "-F", "#{client_session}") == "bridged"
	})

	if got := it.run("show-options", "-v", "-t", bridgedID, "detach-on-destroy"); got != "on" {
		t.Fatalf("bridged session detach-on-destroy = %q, want on", got)
	}
	if got := it.run("show-options", "-g", "-v", "detach-on-destroy"); got != "off" {
		t.Fatalf("global detach-on-destroy changed to %q, want off (user setting preserved)", got)
	}
	if got := it.run("show-options", "-v", "-t", otherID, "detach-on-destroy"); got != "" {
		t.Fatalf("unrelated session got a local detach-on-destroy override %q", got)
	}

	it.run("kill-session", "-t", bridgedID)

	waited := make(chan struct{})
	go func() {
		_ = sess.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		clients, _ := exec.Command(it.bin, "-L", it.sock, "list-clients", "-F", "#{client_session}").CombinedOutput()
		t.Fatalf("attach client kept running after its session ended (clients now on: %q)", strings.TrimSpace(string(clients)))
	}
	if !mgr.isSessionAlive(otherID) {
		t.Fatalf("unrelated session %s must stay alive", otherID)
	}
}
