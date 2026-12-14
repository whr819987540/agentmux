package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// R3-M-19: `agentmux --rollback` restores the binary the last self-update kept
// and says how to run it; without a kept copy it fails with a clear message.
func TestR3M19_RunRollback(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "agentmux")
	var out, errOut bytes.Buffer
	if code := runRollback(&out, &errOut, exe); code == 0 || !strings.Contains(errOut.String(), "no previous version") {
		t.Fatalf("rollback without .prev: code %d, stderr %q", code, errOut.String())
	}

	if err := os.WriteFile(exe, []byte("\x7fELF new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe+".prev", []byte("\x7fELF old"), 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := runRollback(&out, &errOut, exe); code != 0 {
		t.Fatalf("rollback: code %d, stderr %q", code, errOut.String())
	}
	if b, _ := os.ReadFile(exe); string(b) != "\x7fELF old" {
		t.Fatalf("binary after rollback = %q", b)
	}
	if !strings.Contains(out.String(), "systemctl --user restart agentmux.service") || !strings.Contains(out.String(), "--rollback again") {
		t.Fatalf("rollback output = %q", out.String())
	}
}
