package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// countingProvider detects "agent" panes by command and counts full inspections.
type countingProvider struct {
	inspects int
	avID     string
	wrapped  bool // the agent runs under a wrapper command
}

func (p *countingProvider) Type() string { return "claude" }
func (p *countingProvider) MatchCommand(cmd string, _ int) bool {
	return cmd == "agent" || p.wrapped
}
func (p *countingProvider) Profiles() []Profile { return []Profile{{ID: "claude"}} }
func (p *countingProvider) ParseHook([]byte) (*HookSignal, error) {
	return nil, nil
}
func (p *countingProvider) BuildLaunchPlan(LaunchRequest) (LaunchPlan, error) {
	return LaunchPlan{}, nil
}
func (p *countingProvider) InspectPane(_ string, _ int, _ string) (*DetectedSession, error) {
	p.inspects++
	det := &DetectedSession{AgentType: "claude", AVSessionID: p.avID, RawCID: p.avID}
	if p.avID != "" {
		det.fp = &detectionFingerprint{}
	}
	return det, nil
}

// R3-M-23: a pane's detection is reused while tmux reports the same pid, command and
// title (a spinner glyph in front of the title does not count), until the TTL runs out.
func TestR3M23_InspectPaneCachedReusesDetectionUntilThePaneChanges(t *testing.T) {
	now := time.Unix(1700000000, 0)
	prov := &countingProvider{avID: "cid-1"}
	r := NewRegistry(prov)
	r.nowFn = func() time.Time { return now }
	inspect := func(cmd string, pid int, title string) *DetectedSession {
		t.Helper()
		det, err := r.InspectPaneCached("%1", cmd, pid, title)
		if err != nil || det == nil {
			t.Fatalf("InspectPaneCached: %v %v", det, err)
		}
		return det
	}

	for i, title := range []string{"✳ Fix login", "⠂ Fix login", "⠐ Fix login", "✳ Fix login"} {
		now = now.Add(2 * time.Second)
		if det := inspect("agent", 100, title); det.AVSessionID != "cid-1" {
			t.Fatalf("call %d: %+v", i, det)
		}
	}
	if prov.inspects != 1 {
		t.Fatalf("full inspections = %d over 4 polls of an unchanged pane, want 1", prov.inspects)
	}

	inspect("agent", 100, "✳ Renamed")
	if prov.inspects != 2 {
		t.Fatalf("title change: inspections = %d, want 2", prov.inspects)
	}
	inspect("agent", 101, "✳ Renamed")
	if prov.inspects != 3 {
		t.Fatalf("pid change: inspections = %d, want 3", prov.inspects)
	}
	if det := inspect("zsh", 101, "✳ Renamed"); det.AgentType != "shell" || prov.inspects != 3 {
		t.Fatalf("command change: %+v (inspections %d)", det, prov.inspects)
	}
	inspect("zsh", 101, "✳ Renamed")
	inspect("agent", 101, "✳ Renamed")
	if prov.inspects != 4 {
		t.Fatalf("back to the agent: inspections = %d, want 4", prov.inspects)
	}

	// The TTL (10 s + up to 5 s jitter) bounds how long a detection is trusted.
	now = now.Add(paneDetectionTTL + paneDetectionTTLJitter)
	inspect("agent", 101, "✳ Renamed")
	if prov.inspects != 5 {
		t.Fatalf("after the TTL: inspections = %d, want 5", prov.inspects)
	}

	// An agent detected without its conversation ID is never reused.
	prov.avID = ""
	now = now.Add(paneDetectionTTL + paneDetectionTTLJitter)
	inspect("agent", 101, "✳ Renamed")
	inspect("agent", 101, "✳ Renamed")
	if prov.inspects != 7 {
		t.Fatalf("agent without AV ID: inspections = %d, want 7 (no caching)", prov.inspects)
	}

	// Callers get their own copy.
	prov.avID = "cid-2"
	now = now.Add(paneDetectionTTL + paneDetectionTTLJitter)
	a := inspect("agent", 101, "x")
	a.AVSessionID = "mutated"
	if b := inspect("agent", 101, "x"); b.AVSessionID != "cid-2" {
		t.Fatalf("cached detection was mutated through a caller's copy: %+v", b)
	}
}

// R3-M-23: panes without an agent are not cached, so an agent that a wrapper starts a
// moment later (tmux keeps reporting the wrapper's name) is found on the next poll.
func TestR3M23_PaneWithoutAgentIsNotCached(t *testing.T) {
	prov := &countingProvider{avID: "cid-1"}
	r := NewRegistry(prov)
	if det, _ := r.InspectPaneCached("%2", "rec", 102, "x"); det == nil || det.AgentType != "other" {
		t.Fatalf("wrapper before its agent started: %+v", det)
	}
	prov.wrapped = true
	if det, _ := r.InspectPaneCached("%2", "rec", 102, "x"); det == nil || det.AgentType != "claude" {
		t.Fatalf("agent under the wrapper on the next poll: %+v", det)
	}
}

func writeClaudeSessionFile(t *testing.T, cfgDir string, pid int, cid, cwd string) {
	t.Helper()
	body := fmt.Sprintf(`{"pid":%d,"sessionId":%q,"cwd":%q,"procStart":"12345"}`, pid, cid, cwd)
	if err := os.WriteFile(filepath.Join(cfgDir, "sessions", fmt.Sprintf("%d.json", pid)), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// R3-M-23: a cached Claude detection is checked against the process start time and
// sessions/<pid>.json on every call, so /clear or /resume (a new conversation in the
// same process) shows up at once; the title follows the transcript without a new
// inspection of the process tree.
func TestR3M23_ClaudeCacheFollowsConversationAndTitle(t *testing.T) {
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cfgDir := filepath.Join(tmp, ".claude")
	cwd := "/home/u/proj"
	projDir := filepath.Join(cfgDir, "projects", encodeClaudeCWD(cwd))
	for _, d := range []string{projDir, filepath.Join(cfgDir, "sessions")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const cidA = "aaaaaaaa-1111-4111-8111-111111111111"
	const cidB = "bbbbbbbb-2222-4222-8222-222222222222"
	setupFakeClaudeProc(t, procRoot, 700, fakeClaudeProcOpts{comm: "zsh", cmdline: []string{"zsh"}, children: []int{701}})
	setupFakeClaudeProc(t, procRoot, 701, fakeClaudeProcOpts{
		comm: "claude", cwd: cwd, cmdline: []string{"claude"}, stat: buildFakeProcStat(701, "claude", "12345"),
	})
	writeClaudeSessionFile(t, cfgDir, 701, cidA, cwd)
	jsonlA := filepath.Join(projDir, cidA+".jsonl")
	if err := os.WriteFile(jsonlA, []byte(`{"type":"ai-title","aiTitle":"First title"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000000, 0)
	r := NewRegistry(NewClaudeProviderWithOptions(ClaudeOptions{ProcRoot: procRoot, ConfigDir: cfgDir}))
	r.nowFn = func() time.Time { return now }
	inspect := func() *DetectedSession {
		t.Helper()
		now = now.Add(2 * time.Second)
		det, err := r.InspectPaneCached("%5", "zsh", 700, "✳ pane")
		if err != nil || det == nil {
			t.Fatalf("InspectPaneCached: %v %v", det, err)
		}
		return det
	}
	if det := inspect(); det.AgentType != "claude" || det.RawCID != cidA || det.Title != "First title" {
		t.Fatalf("first inspection = %+v", det)
	}

	// Take the process tree away: a cached hit must not need it.
	if err := os.Remove(filepath.Join(procRoot, "701", "comm")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(procRoot, "701", "cmdline")); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(jsonlA, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"custom-title","customTitle":"Renamed by user"}` + "\n")
	_ = f.Close()
	if det := inspect(); det.AgentType != "claude" || det.RawCID != cidA || det.Title != "Renamed by user" {
		t.Fatalf("cached hit = %+v, want claude %s titled from the transcript", det, cidA)
	}

	// The conversation changes in the same process: sessions/<pid>.json is rewritten.
	if err := os.WriteFile(filepath.Join(procRoot, "701", "comm"), []byte("claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "701", "cmdline"), []byte("claude\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeClaudeSessionFile(t, cfgDir, 701, cidB, cwd+"/") // other content, other size
	if det := inspect(); det.RawCID != cidB {
		t.Fatalf("after /clear: %+v, want %s at once", det, cidB)
	}

	// The process restarts with the same pid: its start time no longer matches.
	det := inspect()
	if det.fp == nil || det.fp.startTime != "12345" || !det.fp.valid() {
		t.Fatalf("fingerprint = %+v", det.fp)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "701", "stat"), []byte(buildFakeProcStat(701, "claude", "99999")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if det.fp.valid() {
		t.Fatal("fingerprint still valid after the process restarted")
	}
}

// R3-M-23: a cached AGY detection is checked with one readlink of the presence-lock
// descriptor, so switching conversation (a new lock) shows up at once.
func TestR3M23_AGYCacheFollowsThePresenceLock(t *testing.T) {
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	mainDir := filepath.Join(tmp, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(filepath.Join(mainDir, "presence"), 0o755); err != nil {
		t.Fatal(err)
	}
	lock := func(cid string) string { return filepath.Join(mainDir, "presence", cid+".lock") }
	fds := map[string]string{"3": "/dev/null", "4": "/dev/null", "9": lock("conv-a")}
	setupFakeProcPID(t, procRoot, 800, "agy", []string{"agy"}, nil, fds)
	agy := NewAGYProvider(AGYOptions{MainDir: mainDir, ProfilesDir: filepath.Join(tmp, "profiles"), BinDir: filepath.Join(tmp, "bin"), ProcRoot: procRoot})
	agy.titleResolver = func(string, string) string { return "" }
	r := NewRegistry(agy, NewClaudeProvider(procRoot))
	now := time.Unix(1700000000, 0)
	r.nowFn = func() time.Time { return now }
	inspect := func() *DetectedSession {
		t.Helper()
		now = now.Add(2 * time.Second)
		det, _ := r.InspectPaneCached("%9", "agy", 800, "agy")
		return det
	}
	if det := inspect(); det.RawCID != "conv-a" || !det.fp.followsConversation {
		t.Fatalf("first inspection = %+v (%+v)", det, det.fp)
	}
	// Unrelated descriptors come and go: not looked at on a hit.
	if err := os.Remove(filepath.Join(procRoot, "800", "fd", "3")); err != nil {
		t.Fatal(err)
	}
	if det := inspect(); det.RawCID != "conv-a" {
		t.Fatalf("cached hit = %+v", det)
	}
	if err := os.Remove(filepath.Join(procRoot, "800", "fd", "9")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(lock("conv-b"), filepath.Join(procRoot, "800", "fd", "9")); err != nil {
		t.Fatal(err)
	}
	if det := inspect(); det.RawCID != "conv-b" {
		t.Fatalf("after a conversation switch: %+v, want conv-b at once", det)
	}
}

// R3-L-25: a growing transcript is scanned from where the last scan stopped; titles
// found earlier stay, later records win, a half-written last line is read again once
// complete, and a rewritten (shorter) file is scanned afresh.
func TestR3L25_JSONLTitlesScanOnlyAppendedBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.jsonl")
	p := NewClaudeProvider(t.TempDir())
	write := func(s string, appendMode bool) {
		t.Helper()
		flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		if appendMode {
			flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
		}
		f, err := os.OpenFile(path, flag, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	pad := `{"type":"assistant","content":"` + strings.Repeat("x", 1000) + `"}` + "\n"
	write(`{"type":"custom-title","customTitle":"Kept"}`+"\n"+strings.Repeat(pad, 20), false)
	if got := p.readJSONLTitles(path); got.customTitle != "Kept" {
		t.Fatalf("first scan = %+v", got)
	}
	first := p.titleCache[path]
	if first.offset != first.size {
		t.Fatalf("offset %d after a full scan of %d bytes ending in a newline", first.offset, first.size)
	}

	// 80 KiB more output: only the new bytes are scanned (the old title is outside the
	// last 64 KiB now, a fresh tail scan would have lost it).
	write(strings.Repeat(pad, 80)+`{"type":"ai-title","aiTitle":"Later"}`+"\n", true)
	got := p.readJSONLTitles(path)
	if got.customTitle != "Kept" || got.aiTitle != "Later" {
		t.Fatalf("after append = %+v, want the earlier custom title kept and the new ai title", got)
	}

	// A record still being written is not consumed: it is read once complete.
	half := `{"type":"custom-title","customTitle":"Newer"}`
	write(half[:20], true)
	if got := p.readJSONLTitles(path); got.customTitle != "Kept" {
		t.Fatalf("half-written record = %+v", got)
	}
	write(half[20:]+"\n", true)
	if got := p.readJSONLTitles(path); got.customTitle != "Newer" {
		t.Fatalf("completed record = %+v, want Newer", got)
	}

	// Rewritten shorter: scanned afresh.
	write(`{"type":"summary","summary":"Only summary"}`+"\n", false)
	if got := p.readJSONLTitles(path); got.customTitle != "" || got.summary != "Only summary" {
		t.Fatalf("rewritten file = %+v", got)
	}

	// Only the appended region is read.
	titles, next := scanClaudeJSONLTitlesFrom(path, p.titleCache[path].offset)
	if titles != (claudeJSONLTitles{}) || next != p.titleCache[path].offset {
		t.Fatalf("scan of nothing new = %+v / %d", titles, next)
	}
}
