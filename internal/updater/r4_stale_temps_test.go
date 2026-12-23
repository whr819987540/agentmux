package updater

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// R4-server-07: an update interrupted by a restart left its archive (and the unpacked
// binary) next to the executable forever. The next update removes them.
func TestR4_UpdateRemovesLeftoversOfInterruptedUpdates(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	write := func(name string, mod time.Time) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	gone := []string{".agentmux-update-123.tar.gz", ".agentmux-staged-456"}
	kept := []string{
		"agentmux", "agentmux.prev", // the binary keeps the time it was built
		".agentmux-update-789.tar.gz.part", ".agentmux-other-1", "agentmux-update-1.tar.gz",
	}
	recent := []string{".agentmux-update-999.tar.gz", ".agentmux-staged-999"} // maybe another server's update
	for _, n := range append(append([]string{}, gone...), kept...) {
		write(n, old)
	}
	for _, n := range recent {
		write(n, time.Now().Add(-30*time.Minute))
	}
	if err := os.Mkdir(filepath.Join(dir, ".agentmux-staged-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, ".agentmux-staged-dir"), old, old); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(Options{CurrentVersion: "v0.1.2", Repo: "owner/repo", GOOS: "linux", GOARCH: "amd64"})
	// The download itself is refused (untrusted URL): the cleanup comes first.
	mgr.runApply(filepath.Join(dir, "agentmux"), "a.tar.gz", "http://127.0.0.1:1/a", "http://127.0.0.1:1/s")

	for _, n := range gone {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("leftover %s is still there (%v)", n, err)
		}
	}
	for _, n := range append(append(kept, recent...), ".agentmux-staged-dir") {
		if _, err := os.Stat(filepath.Join(dir, n)); err != nil {
			t.Errorf("%s was removed: %v", n, err)
		}
	}
}
