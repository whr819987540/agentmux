package pty

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// R4-state-04 / R4-server-02: the attach client of the Web terminal is a UTF-8 client
// without a UTF-8 locale too, and reaches a server configured by socket path.
func TestR4_AttachWithoutUTF8LocaleBySocketPath(t *testing.T) {
	it := newIsolatedTmux(t)
	it.run("-u", "-f", "/dev/null", "new-session", "-d", "-s", "utf8", "printf '终端'; sleep 600")
	id := it.run("display-message", "-p", "-t", "utf8", "#{session_id}")
	socketPath := it.run("display-message", "-p", "#{socket_path}")

	for _, k := range []string{"LC_ALL", "LC_CTYPE", "TMUX"} {
		t.Setenv(k, "") // restores the original value afterwards
		os.Unsetenv(k)
	}
	t.Setenv("LANG", "C")

	mgr := NewManager(it.bin, socketPath)
	if !mgr.isSessionAlive(id) {
		t.Fatalf("session %s not found through socket path %s", id, socketPath)
	}
	sess, err := mgr.defaultStarter(context.Background(), id, 80, 24, AttachOptions{})
	if err != nil {
		t.Fatalf("defaultStarter: %v", err)
	}
	defer func() { _ = sess.Terminate() }()

	found := make(chan string, 1)
	go func() {
		var screen strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := sess.Read(buf)
			screen.Write(buf[:n])
			if strings.Contains(screen.String(), "终端") {
				found <- ""
				return
			}
			if err != nil {
				found <- screen.String()
				return
			}
		}
	}()
	select {
	case rest := <-found:
		if rest != "" {
			t.Fatalf("attach client ended without the UTF-8 text: %q", rest)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the attach client never showed the UTF-8 text")
	}
}
