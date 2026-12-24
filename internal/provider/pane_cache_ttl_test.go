package provider

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// longFPProvider is countingProvider with a fingerprint that follows the conversation.
type longFPProvider struct{ countingProvider }

func (p *longFPProvider) InspectPane(cmd string, pid int, title string) (*DetectedSession, error) {
	det, err := p.countingProvider.InspectPane(cmd, pid, title)
	det.fp.followsConversation = true
	return det, err
}

// A detection whose fingerprint follows the conversation is reused for a minute
// instead of 10-15 s: polling 85 panes re-inspected about 11 of them on every tick.
func TestPaneCacheKeepsConversationFingerprintsLonger(t *testing.T) {
	polls := func(p AgentProvider, d time.Duration) {
		now := time.Unix(1700000000, 0)
		r := NewRegistry(p)
		r.nowFn = func() time.Time { return now }
		for end := now.Add(d); now.Before(end); now = now.Add(2 * time.Second) {
			if _, err := r.InspectPaneCached("%1", "agent", 100, "x"); err != nil {
				t.Fatal(err)
			}
		}
	}
	long := &longFPProvider{countingProvider{avID: "cid-1"}}
	polls(long, paneDetectionLongTTL)
	if long.inspects != 1 {
		t.Errorf("inspections within the long TTL = %d, want 1", long.inspects)
	}
	long.inspects = 0
	polls(long, paneDetectionLongTTL+paneDetectionLongTTLJitter+2*time.Second)
	if long.inspects != 2 {
		t.Errorf("inspections just past the long TTL = %d, want 2", long.inspects)
	}
	short := &countingProvider{avID: "cid-1"}
	polls(short, paneDetectionLongTTL)
	if short.inspects < 4 {
		t.Errorf("inspections with an inferred conversation = %d, want one per 10-15 s", short.inspects)
	}
}

// Only a conversation ID read from sessions/<pid>.json itself may be kept long: with
// an ID from the command line nothing in the fingerprint changes on /clear.
func TestClaudeFingerprintFollowsConversationOnlyWithSessionFile(t *testing.T) {
	const cid = "aaaaaaaa-1111-4111-8111-111111111111"
	inspect := func(sessionFile bool, stat string) *DetectedSession {
		t.Helper()
		tmp := t.TempDir()
		procRoot, cfgDir := filepath.Join(tmp, "proc"), filepath.Join(tmp, ".claude")
		if err := os.MkdirAll(filepath.Join(cfgDir, "sessions"), 0o755); err != nil {
			t.Fatal(err)
		}
		setupFakeClaudeProc(t, procRoot, 700, fakeClaudeProcOpts{comm: "zsh", cmdline: []string{"zsh"}, children: []int{701}})
		setupFakeClaudeProc(t, procRoot, 701, fakeClaudeProcOpts{
			comm: "claude", cwd: "/home/u/proj", cmdline: []string{"claude", "--session-id", cid}, stat: stat,
		})
		if sessionFile {
			writeClaudeSessionFile(t, cfgDir, 701, cid, "/home/u/proj")
		}
		det, err := NewClaudeProviderWithOptions(ClaudeOptions{ProcRoot: procRoot, ConfigDir: cfgDir}).InspectPane("zsh", 700, "x")
		if err != nil || det == nil || det.RawCID != cid || det.fp == nil {
			t.Fatalf("detection = %+v, %v", det, err)
		}
		return det
	}
	stat := buildFakeProcStat(701, "claude", "12345")
	if det := inspect(true, stat); !det.fp.followsConversation || len(det.fp.files) != 1 || !det.fp.files[0].exists || !det.fp.valid() {
		t.Errorf("with a session file: fingerprint = %+v", det.fp)
	}
	if det := inspect(false, stat); det.fp.followsConversation || len(det.fp.files) != 1 {
		t.Errorf("from the command line: fingerprint = %+v", det.fp)
	}
}
