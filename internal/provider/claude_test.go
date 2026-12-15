package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeClaudeProcOpts struct {
	comm     string
	exe      string
	cwd      string
	cmdline  []string
	environ  []string
	stat     string
	children []int
	fds      map[string]string
}

func setupFakeClaudeProc(t *testing.T, procRoot string, pid int, opts fakeClaudeProcOpts) string {
	t.Helper()
	pidDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
	taskDir := filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid))
	fdDir := filepath.Join(pidDir, "fd")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(fdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if opts.comm != "" {
		if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte(opts.comm+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if opts.exe != "" {
		if err := os.Symlink(opts.exe, filepath.Join(pidDir, "exe")); err != nil {
			t.Fatal(err)
		}
	}
	if opts.cwd != "" {
		if err := os.Symlink(opts.cwd, filepath.Join(pidDir, "cwd")); err != nil {
			t.Fatal(err)
		}
	}
	if len(opts.cmdline) > 0 {
		raw := strings.Join(opts.cmdline, "\x00") + "\x00"
		if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(opts.environ) > 0 {
		raw := strings.Join(opts.environ, "\x00") + "\x00"
		if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if opts.stat != "" {
		if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(opts.stat+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var childStrs []string
	for _, c := range opts.children {
		childStrs = append(childStrs, fmt.Sprintf("%d", c))
	}
	if err := os.WriteFile(filepath.Join(taskDir, "children"), []byte(strings.Join(childStrs, " ")), 0o644); err != nil {
		t.Fatal(err)
	}
	for fdName, target := range opts.fds {
		if err := os.Symlink(target, filepath.Join(fdDir, fdName)); err != nil {
			t.Fatal(err)
		}
	}
	return pidDir
}

// buildFakeProcStat constructs a valid Linux /proc/<pid>/stat line with field 22 set to startTicks.
func buildFakeProcStat(pid int, comm string, startTicks string) string {
	// Fields 3..21 are 19 fields (state, ppid, pgrp, session, tty_nr, tpgid, flags, minflt, cminflt,
	// majflt, cmajflt, utime, stime, cutime, cstime, priority, nice, num_threads, itrealvalue),
	// followed by field 22 (starttime) and a couple trailing fields.
	return fmt.Sprintf("%d (%s) S 1 1 1 0 -1 4194304 10 0 0 0 1 1 0 0 20 0 1 0 %s 100000 100", pid, comm, startTicks)
}

func TestClaudeMatchCommand(t *testing.T) {
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	p := NewClaudeProviderWithOptions(ClaudeOptions{
		ProcRoot:  procRoot,
		ConfigDir: filepath.Join(tmp, ".claude"),
	})

	// Direct fast path: claude and reclaude
	if !p.MatchCommand("claude", 0) {
		t.Fatal("expected direct paneCmd 'claude' to match")
	}
	if !p.MatchCommand("reclaude", 0) {
		t.Fatal("expected direct paneCmd 'reclaude' to match")
	}
	if p.MatchCommand("zsh", 0) {
		t.Fatal("expected 'zsh' without pid not to match")
	}

	// SemVer comm ("2.1.336") with exe under /claude/versions/
	setupFakeClaudeProc(t, procRoot, 100, fakeClaudeProcOpts{
		comm:     "zsh",
		cmdline:  []string{"-zsh"},
		children: []int{101},
	})
	setupFakeClaudeProc(t, procRoot, 101, fakeClaudeProcOpts{
		comm:    "2.1.336",
		exe:     "/home/u/.local/share/claude/versions/2.1.336",
		cmdline: []string{"/home/u/.local/share/claude/versions/2.1.336"},
	})
	if !p.MatchCommand("zsh", 100) {
		t.Fatal("expected SemVer comm with /claude/versions/ exe to match")
	}
	if !p.MatchCommand("2.1.336", 101) {
		t.Fatal("expected direct SemVer panePID to match via /claude/versions/")
	}

	// Deleted binary symlink suffix (" (deleted)")
	setupFakeClaudeProc(t, procRoot, 102, fakeClaudeProcOpts{
		comm:    "2.1.335",
		exe:     "/home/u/.local/share/claude/versions/2.1.335 (deleted)",
		cmdline: []string{"2.1.335"},
	})
	if !p.MatchCommand("2.1.335", 102) {
		t.Fatal("expected deleted /claude/versions/ exe symlink to match")
	}

	// Node / Bun / Deno running claude-code cli.js or claude.ts
	setupFakeClaudeProc(t, procRoot, 200, fakeClaudeProcOpts{
		comm:     "zsh",
		cmdline:  []string{"-zsh"},
		children: []int{201},
	})
	setupFakeClaudeProc(t, procRoot, 201, fakeClaudeProcOpts{
		comm:    "node",
		exe:     "/usr/bin/node",
		cmdline: []string{"node", "--enable-source-maps", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js", "--resume"},
	})
	if !p.MatchCommand("zsh", 200) {
		t.Fatal("expected node + @anthropic-ai/claude-code/cli.js to match")
	}

	setupFakeClaudeProc(t, procRoot, 202, fakeClaudeProcOpts{
		comm:    "bun",
		exe:     "/usr/local/bin/bun",
		cmdline: []string{"bun", "run", "/opt/tools/reclaude.ts"},
	})
	if !p.MatchCommand("bun", 202) {
		t.Fatal("expected bun run reclaude.ts to match")
	}

	// Negative tests: must NEVER match arbitrary prompt/flag arguments
	setupFakeClaudeProc(t, procRoot, 300, fakeClaudeProcOpts{
		comm:    "agy",
		exe:     "/usr/local/bin/agy",
		cmdline: []string{"agy", "-i", "fix claude /claude/versions/2.1.336 and /@anthropic-ai/claude-code/cli.js"},
	})
	if p.MatchCommand("agy", 300) {
		t.Fatal("false positive: agy -i '...claude...' must NOT match ClaudeProvider")
	}

	setupFakeClaudeProc(t, procRoot, 301, fakeClaudeProcOpts{
		comm:    "node",
		exe:     "/usr/bin/node",
		cmdline: []string{"node", "/app/server.js", "--agent", "claude"},
	})
	if p.MatchCommand("node", 301) {
		t.Fatal("false positive: node /app/server.js --agent claude must NOT match ClaudeProvider")
	}

	setupFakeClaudeProc(t, procRoot, 302, fakeClaudeProcOpts{
		comm:    "node",
		exe:     "/usr/bin/node",
		cmdline: []string{"node", "-e", "console.log('claude')"},
	})
	if p.MatchCommand("node", 302) {
		t.Fatal("false positive: node -e must NOT match ClaudeProvider")
	}

	setupFakeClaudeProc(t, procRoot, 303, fakeClaudeProcOpts{
		comm:    "node",
		exe:     "/usr/bin/node",
		cmdline: []string{"node", "--eval=1", "claude"},
	})
	if p.MatchCommand("node", 303) {
		t.Fatal("false positive: node --eval=1 claude must NOT match ClaudeProvider")
	}

	setupFakeClaudeProc(t, procRoot, 304, fakeClaudeProcOpts{
		comm:    "node",
		exe:     "/usr/bin/node",
		cmdline: []string{"node", "--print=42", "claude.js"},
	})
	if p.MatchCommand("node", 304) {
		t.Fatal("false positive: node --print=42 claude.js must NOT match ClaudeProvider")
	}
}

func TestClaudeInspectPane_P1_ConfigDir_ProcStart_HelperPreference(t *testing.T) {
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	defaultCfg := filepath.Join(tmp, "default-claude")
	customCfg := filepath.Join(tmp, "custom-account-config")
	cwd := filepath.Join(tmp, "projects", "my_repo")
	if err := os.MkdirAll(filepath.Join(customCfg, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}

	const (
		cidMain   = "11111111-2222-3333-4444-555555555555"
		cidHelper = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	)

	// Shell 100 spawns BOTH a helper (101: `claude mcp`) and an interactive claude (102)
	// with comm containing spaces & parens in /proc/102/stat and CLAUDE_CONFIG_DIR set.
	setupFakeClaudeProc(t, procRoot, 100, fakeClaudeProcOpts{
		comm:     "zsh",
		cmdline:  []string{"-zsh"},
		children: []int{101, 102},
	})
	setupFakeClaudeProc(t, procRoot, 101, fakeClaudeProcOpts{
		comm:    "claude",
		exe:     "/home/u/.local/share/claude/versions/2.1.336",
		cmdline: []string{"claude", "mcp", "serve"},
		environ: []string{"CLAUDE_CONFIG_DIR=" + customCfg},
		stat:    buildFakeProcStat(101, "claude", "5001"),
	})
	setupFakeClaudeProc(t, procRoot, 102, fakeClaudeProcOpts{
		comm:    "2.1.336",
		exe:     "/home/u/.local/share/claude/versions/2.1.336",
		cwd:     cwd,
		cmdline: []string{"/home/u/.local/share/claude/versions/2.1.336"},
		environ: []string{"SECRET_TOKEN=never-touch", "CLAUDE_CONFIG_DIR=" + customCfg, "OTHER=1"},
		stat:    buildFakeProcStat(102, "claude (v2) main", "987654"),
	})

	if err := os.WriteFile(
		filepath.Join(customCfg, "sessions", "101.json"),
		[]byte(fmt.Sprintf(`{"pid":101,"sessionId":%q,"procStart":"5001"}`, cidHelper)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(customCfg, "sessions", "102.json"),
		[]byte(fmt.Sprintf(`{"pid":102,"sessionId":%q,"cwd":%q,"procStart":987654,"name":"my-repo-ab","nameSource":"derived"}`, cidMain, cwd)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	p := NewClaudeProviderWithOptions(ClaudeOptions{
		ProcRoot:  procRoot,
		ConfigDir: defaultCfg,
	})

	det, err := p.InspectPane("zsh", 100, "✳ Fix Login Flow")
	if err != nil {
		t.Fatalf("InspectPane error = %v", err)
	}
	if det.RawCID != cidMain || det.AVSessionID != cidMain {
		t.Fatalf("expected interactive P1 bare UUID %q, got RawCID=%q AVSessionID=%q", cidMain, det.RawCID, det.AVSessionID)
	}
	if det.Title != "Fix Login Flow" {
		t.Fatalf("det.Title = %q, want %q", det.Title, "Fix Login Flow")
	}
	if want := filepath.Join(customCfg, "projects"); det.SourceDir != want {
		t.Fatalf("det.SourceDir = %q, want the process's CLAUDE_CONFIG_DIR projects %q", det.SourceDir, want)
	}

	// PID-reuse guard: mismatched procStart must reject sessions/<pid>.json.
	setupFakeClaudeProc(t, procRoot, 103, fakeClaudeProcOpts{
		comm:    "claude",
		exe:     "/home/u/.local/share/claude/versions/2.1.336",
		cmdline: []string{"claude"},
		environ: []string{"CLAUDE_CONFIG_DIR=" + customCfg},
		stat:    buildFakeProcStat(103, "claude", "999999"),
	})
	if err := os.WriteFile(
		filepath.Join(customCfg, "sessions", "103.json"),
		[]byte(fmt.Sprintf(`{"pid":103,"sessionId":%q,"procStart":"111111"}`, cidMain)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	detReuse, err := p.InspectPane("claude", 103, "Claude Code")
	if err != nil {
		t.Fatalf("InspectPane reuse error = %v", err)
	}
	if detReuse.RawCID != "" || detReuse.AVSessionID != "" {
		t.Fatalf("expected PID-reuse procStart mismatch to reject session file, got %+v", detReuse)
	}
	if detReuse.Title != "" {
		t.Fatalf("expected generic 'Claude Code' title rejected, got %q", detReuse.Title)
	}

	// Tier-outer priority: non-exec wrapper parent (reclaude --resume <old>) stays alive above
	// child binary (2.1.336) with P1 sessions/<child>.json -> child's P1 MUST win over parent's P3!
	const (
		cidWrapperOld = "22222222-aaaa-4aaa-8aaa-222222222222"
		cidChildP1    = "33333333-bbbb-4bbb-8bbb-333333333333"
	)
	setupFakeClaudeProc(t, procRoot, 110, fakeClaudeProcOpts{
		comm:     "reclaude",
		cmdline:  []string{"reclaude", "--resume", cidWrapperOld},
		environ:  []string{"CLAUDE_CONFIG_DIR=" + customCfg},
		children: []int{111},
	})
	setupFakeClaudeProc(t, procRoot, 111, fakeClaudeProcOpts{
		comm:    "2.1.336",
		exe:     "/home/u/.local/share/claude/versions/2.1.336",
		cwd:     cwd,
		cmdline: []string{"/home/u/.local/share/claude/versions/2.1.336"},
		environ: []string{"CLAUDE_CONFIG_DIR=" + customCfg},
		stat:    buildFakeProcStat(111, "2.1.336", "777777"),
	})
	if err := os.WriteFile(
		filepath.Join(customCfg, "sessions", "111.json"),
		[]byte(fmt.Sprintf(`{"pid":111,"sessionId":%q,"cwd":%q,"procStart":"777777"}`, cidChildP1, cwd)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	detWrap, err := p.InspectPane("reclaude", 110, "")
	if err != nil {
		t.Fatalf("InspectPane wrapper error = %v", err)
	}
	if detWrap.RawCID != cidChildP1 || detWrap.AVSessionID != cidChildP1 {
		t.Fatalf("expected child P1 %q to beat wrapper parent P3 %q, got %+v", cidChildP1, cidWrapperOld, detWrap)
	}
}

func TestClaudeInspectPane_P2_FD_And_P3_Cmdline(t *testing.T) {
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cfgDir := filepath.Join(tmp, ".claude")
	p := NewClaudeProviderWithOptions(ClaudeOptions{
		ProcRoot:  procRoot,
		ConfigDir: cfgDir,
	})

	const (
		cidTaskFD   = "11111111-1111-4111-8111-111111111111"
		cidJSONLFD  = "22222222-2222-4222-8222-222222222222"
		cidSessFlag = "33333333-3333-4333-8333-333333333333"
		cidResume   = "44444444-4444-4444-8444-444444444444"
		cidJSONLArg = "55555555-5555-4555-8555-555555555555"
	)

	// P2a: /tmp/claude-1000/<cwd>/<uuid>/tasks fd symlink
	setupFakeClaudeProc(t, procRoot, 201, fakeClaudeProcOpts{
		comm:    "claude",
		cmdline: []string{"claude"},
		fds: map[string]string{
			"15": "/tmp/claude-1000/-home-u-proj/" + cidTaskFD + "/tasks",
		},
	})
	det1, err := p.InspectPane("claude", 201, "")
	if err != nil || det1.RawCID != cidTaskFD || det1.AVSessionID != cidTaskFD {
		t.Fatalf("P2 tasks fd detection = %+v err=%v, want %q", det1, err, cidTaskFD)
	}

	// P2b: /projects/<cwd>/<uuid>.jsonl fd symlink
	setupFakeClaudeProc(t, procRoot, 202, fakeClaudeProcOpts{
		comm:    "claude",
		cmdline: []string{"claude"},
		fds: map[string]string{
			"16": "/home/u/.claude/projects/-home-u-proj/" + cidJSONLFD + ".jsonl",
		},
	})
	det2, err := p.InspectPane("claude", 202, "")
	if err != nil || det2.RawCID != cidJSONLFD || det2.AVSessionID != cidJSONLFD {
		t.Fatalf("P2 jsonl fd detection = %+v err=%v, want %q", det2, err, cidJSONLFD)
	}

	// P3a: --session-id is ALWAYS valid, even with --fork-session
	setupFakeClaudeProc(t, procRoot, 203, fakeClaudeProcOpts{
		comm:    "claude",
		cmdline: []string{"claude", "--resume", cidResume, "--fork-session", "--session-id", cidSessFlag},
	})
	det3, err := p.InspectPane("claude", 203, "")
	if err != nil || det3.RawCID != cidSessFlag || det3.AVSessionID != cidSessFlag {
		t.Fatalf("P3 --session-id detection = %+v err=%v, want %q", det3, err, cidSessFlag)
	}

	// P3b: --resume without --fork-session
	setupFakeClaudeProc(t, procRoot, 204, fakeClaudeProcOpts{
		comm:    "claude",
		cmdline: []string{"claude", "-r", cidResume},
	})
	det4, err := p.InspectPane("claude", 204, "")
	if err != nil || det4.RawCID != cidResume || det4.AVSessionID != cidResume {
		t.Fatalf("P3 -r detection = %+v err=%v, want %q", det4, err, cidResume)
	}

	// P3c: --resume=<path>/<uuid>.jsonl
	setupFakeClaudeProc(t, procRoot, 205, fakeClaudeProcOpts{
		comm:    "claude",
		cmdline: []string{"claude", "--resume=/home/u/.claude/projects/-tmp/" + cidJSONLArg + ".jsonl"},
	})
	det5, err := p.InspectPane("claude", 205, "")
	if err != nil || det5.RawCID != cidJSONLArg {
		t.Fatalf("P3 --resume=.jsonl detection = %+v err=%v, want %q", det5, err, cidJSONLArg)
	}

	// P3d: --resume WITH --fork-session (no --session-id) MUST be excluded
	setupFakeClaudeProc(t, procRoot, 206, fakeClaudeProcOpts{
		comm:    "claude",
		cmdline: []string{"claude", "--resume", cidResume, "--fork-session"},
	})
	det6, err := p.InspectPane("claude", 206, "")
	if err != nil || det6.RawCID != "" {
		t.Fatalf("P3 --resume + --fork-session should yield empty CID, got %+v err=%v", det6, err)
	}

	// P3e: bare --resume or --resume followed by another flag must be ignored
	setupFakeClaudeProc(t, procRoot, 207, fakeClaudeProcOpts{
		comm:    "claude",
		cmdline: []string{"claude", "--resume", "--model", "opus"},
	})
	det7, err := p.InspectPane("claude", 207, "")
	if err != nil || det7.RawCID != "" {
		t.Fatalf("P3 bare --resume before flag should yield empty CID, got %+v err=%v", det7, err)
	}
}

func TestClaudeInspectPane_P4_MultiSessionCWD_Disambiguation(t *testing.T) {
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cfgDir := filepath.Join(tmp, ".claude")
	cwd := "/home/u/projects/countdown_timer"
	encoded := encodeClaudeCWD(cwd)
	if encoded != "-home-u-projects-countdown-timer" {
		t.Fatalf("encodeClaudeCWD(%q) = %q, want %q", cwd, encoded, "-home-u-projects-countdown-timer")
	}

	projDir := filepath.Join(cfgDir, "projects", encoded)
	sessDir := filepath.Join(cfgDir, "sessions")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(procRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	// /proc/stat boot time: btime = 1700000000
	if err := os.WriteFile(filepath.Join(procRoot, "stat"), []byte("cpu 0 0 0 0\nbtime 1700000000\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	const (
		cidClaimed = "aaaaaaaa-1111-4111-8111-111111111111"
		cidByTitle = "bbbbbbbb-2222-4222-8222-222222222222"
		cidByMtime = "cccccccc-3333-4333-8333-333333333333"
		cidOld     = "dddddddd-4444-4444-8444-444444444444"
	)

	// Other live PID 401 claims cidClaimed via valid sessions/401.json
	setupFakeClaudeProc(t, procRoot, 401, fakeClaudeProcOpts{
		comm:    "claude",
		cwd:     cwd,
		cmdline: []string{"claude"},
		stat:    buildFakeProcStat(401, "claude", "10000"), // btime + 100s = 1700000100
	})
	if err := os.WriteFile(
		filepath.Join(sessDir, "401.json"),
		[]byte(fmt.Sprintf(`{"pid":401,"sessionId":%q,"procStart":"10000"}`, cidClaimed)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	// Target PID 402 started at 1700000500 (ticks = 50000), has NO sessions/402.json, no fd, no cmdline flags.
	setupFakeClaudeProc(t, procRoot, 402, fakeClaudeProcOpts{
		comm:    "claude",
		cwd:     cwd,
		cmdline: []string{"claude"},
		stat:    buildFakeProcStat(402, "claude", "50000"),
	})

	writeJSONL := func(id, content string, mtime time.Time) {
		fp := filepath.Join(projDir, id+".jsonl")
		if err := os.WriteFile(fp, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(fp, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	tOld := time.Unix(1700000100, 0).UTC()
	tRecent := time.Unix(1700000505, 0).UTC()
	writeJSONL(cidClaimed, `{"type":"ai-title","aiTitle":"Claimed Session"}`+"\n", tRecent)
	writeJSONL(cidByTitle, `{"type":"ai-title","aiTitle":"Unique Title Match"}`+"\n", tOld)
	writeJSONL(cidByMtime, `{"type":"ai-title","aiTitle":"Fresh Session"}`+"\n", tRecent)
	writeJSONL(cidOld, `{"type":"ai-title","aiTitle":"Old Archived"}`+"\n", tOld)

	p := NewClaudeProviderWithOptions(ClaudeOptions{
		ProcRoot:  procRoot,
		ConfigDir: cfgDir,
	})

	// P4(a): paneTitle uniquely exact-matches cidByTitle (ignoring claimed session & old/other files)
	detTitle, err := p.InspectPane("claude", 402, "⠋ Unique Title Match")
	if err != nil || detTitle.RawCID != cidByTitle || detTitle.AVSessionID != cidByTitle {
		t.Fatalf("P4(a) title disambiguation = %+v err=%v, want %q", detTitle, err, cidByTitle)
	}

	// P4(b): without matching title, cidClaimed is excluded by live PID 401, leaving ONLY cidByMtime >= procStart-5s
	detMtime, err := p.InspectPane("claude", 402, "Claude Code")
	if err != nil || detMtime.RawCID != cidByMtime || detMtime.AVSessionID != cidByMtime {
		t.Fatalf("P4(b) recent mtime disambiguation = %+v err=%v, want %q", detMtime, err, cidByMtime)
	}

	// Ambiguous case: 2 unclaimed recent files and no matching title -> MUST leave RawCID empty
	writeJSONL(cidOld, `{"type":"ai-title","aiTitle":"Now Also Recent"}`+"\n", tRecent)
	detAmb, err := p.InspectPane("claude", 402, "Claude Code")
	if err != nil || detAmb.RawCID != "" || detAmb.AVSessionID != "" {
		t.Fatalf("P4 ambiguous CWD should leave RawCID empty, got %+v err=%v", detAmb, err)
	}
}

func TestClaudeTitleResolution_Tail64KiB_Priority_Clean_And_CacheInvalidation(t *testing.T) {
	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cfgDir := filepath.Join(tmp, ".claude")
	cwd := "/home/u/projects/demo"
	projDir := filepath.Join(cfgDir, "projects", encodeClaudeCWD(cwd))
	sessDir := filepath.Join(cfgDir, "sessions")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}

	const cid = "99999999-8888-4777-8666-555555555555"
	setupFakeClaudeProc(t, procRoot, 501, fakeClaudeProcOpts{
		comm:    "claude",
		cwd:     cwd,
		cmdline: []string{"claude"},
		stat:    buildFakeProcStat(501, "claude", "12345"),
	})
	if err := os.WriteFile(
		filepath.Join(sessDir, "501.json"),
		[]byte(fmt.Sprintf(`{"pid":501,"sessionId":%q,"cwd":%q,"procStart":"12345","name":"explicit-session-name","nameSource":"user"}`, cid, cwd)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	jsonlPath := filepath.Join(projDir, cid+".jsonl")
	// Build >90 KiB file: an old custom-title BEFORE the last 64 KiB (must be ignored by tail read)
	// and a newer ai-title INSIDE the last 64 KiB.
	var sb strings.Builder
	sb.WriteString(`{"type":"custom-title","customTitle":"Ancient Title Outside 64K"}` + "\n")
	padLine := `{"type":"assistant","content":"` + strings.Repeat("x", 1024) + `"}` + "\n"
	for i := 0; i < 90; i++ {
		sb.WriteString(padLine)
	}
	sb.WriteString(`{"type":"summary","summary":"Summary Fallback"}` + "\n")
	sb.WriteString(`{"type":"ai-title","aiTitle":"Fresh AI Title"}` + "\n")
	if err := os.WriteFile(jsonlPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	p := NewClaudeProviderWithOptions(ClaudeOptions{
		ProcRoot:  procRoot,
		ConfigDir: cfgDir,
	})

	// 1. aiTitle beats cleaned paneTitle, summary, and session name
	det1, err := p.InspectPane("claude", 501, "✳ Pane Title Lower Priority")
	if err != nil || det1.Title != "Fresh AI Title" {
		t.Fatalf("expected Fresh AI Title from tail 64KiB, got %q (err=%v)", det1.Title, err)
	}

	// 2. Append custom-title -> cache invalidates automatically and customTitle wins over aiTitle
	f, err := os.OpenFile(jsonlPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"custom-title","customTitle":"Renamed By User"}` + "\n")
	_ = f.Close()

	det2, err := p.InspectPane("claude", 501, "✳ Pane Title")
	if err != nil || det2.Title != "Renamed By User" {
		t.Fatalf("expected cache invalidation to pick customTitle 'Renamed By User', got %q (err=%v)", det2.Title, err)
	}

	// 3. When only summary is in JSONL: cleaned paneTitle > summary > non-derived session name
	if err := os.WriteFile(jsonlPath, []byte(`{"type":"summary","summary":"Summary Fallback"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	detPane, _ := p.InspectPane("claude", 501, "✽ Cleaned Pane Title")
	if detPane.Title != "Cleaned Pane Title" {
		t.Fatalf("expected cleaned paneTitle > summary, got %q", detPane.Title)
	}
	detSummary, _ := p.InspectPane("claude", 501, "user@host:~/projects/demo")
	if detSummary.Title != "Summary Fallback" {
		t.Fatalf("expected summary when paneTitle is user@host, got %q", detSummary.Title)
	}

	// 4. Without JSONL titles: non-derived session name is used, derived name is rejected
	_ = os.Remove(jsonlPath)
	detUserSessName, _ := p.InspectPane("claude", 501, "Claude Code")
	if detUserSessName.Title != "explicit-session-name" {
		t.Fatalf("expected non-derived session name, got %q", detUserSessName.Title)
	}
	if err := os.WriteFile(
		filepath.Join(sessDir, "501.json"),
		[]byte(fmt.Sprintf(`{"pid":501,"sessionId":%q,"cwd":%q,"procStart":"12345","name":"demo-bb","nameSource":"derived"}`, cid, cwd)),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	detDerived, _ := p.InspectPane("claude", 501, "✳ Claude Code")
	if detDerived.Title != "" {
		t.Fatalf("expected derived session name rejected (empty title), got %q", detDerived.Title)
	}

	// 5. Direct unit assertions on cleanClaudePaneTitle
	cleanCases := map[string]string{
		"✳ Fix auth":             "Fix auth",
		"✱  Multi glyph ❯ test":  "Multi glyph ❯ test",
		"⠋ Working on tests":     "Working on tests",
		"⣿ Spinning":             "Spinning",
		"❯  Prompt Title":        "Prompt Title",
		"Claude Code":            "",
		"✳ Claude Code":          "",
		"claude":                 "",
		"reclaude":               "",
		"zsh":                    "",
		"whr-pc@devbox:~/proj":   "",
		"root@host":              "",
		"   ":                    "",
		"Fix user@email parsing": "Fix user@email parsing",
	}
	for in, want := range cleanCases {
		if got := cleanClaudePaneTitle(in); got != want {
			t.Errorf("cleanClaudePaneTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaudeParseHook_L07_And_Completeness(t *testing.T) {
	p := NewClaudeProvider(t.TempDir())
	const uuid = "12345678-1234-4123-8123-123456789abc"

	// L-07: UserPromptSubmit -> pre_invocation, bare UUID AVSessionID
	sigPrompt, err := p.ParseHook([]byte(fmt.Sprintf(`{
		"hook_event_name": "UserPromptSubmit",
		"session_id": %q,
		"cwd": "/tmp/proj",
		"tmux_pane": "%%42",
		"tmux_session_id": "$12"
	}`, uuid)))
	if err != nil {
		t.Fatalf("UserPromptSubmit error = %v", err)
	}
	if sigPrompt.EventName != "pre_invocation" || sigPrompt.RawCID != uuid || sigPrompt.AVSessionID != uuid ||
		sigPrompt.TmuxPaneID != "%42" || sigPrompt.TmuxSessionID != "$12" {
		t.Fatalf("unexpected UserPromptSubmit signal: %+v", sigPrompt)
	}

	// Legacy claude-code: prefix is normalized to bare UUID
	sigLegacy, err := p.ParseHook([]byte(`{
		"hook_event_name": "user_prompt_submit",
		"session_id": "claude-code:` + uuid + `"
	}`))
	if err != nil || sigLegacy.EventName != "pre_invocation" || sigLegacy.RawCID != uuid || sigLegacy.AVSessionID != uuid {
		t.Fatalf("legacy prefix normalization failed: %+v err=%v", sigLegacy, err)
	}

	// transcript_path fallback when session_id is omitted
	sigTranscript, err := p.ParseHook([]byte(`{
		"hook_event_name": "Stop",
		"transcript_path": "/home/u/.claude/projects/-tmp-proj/` + uuid + `.jsonl"
	}`))
	if err != nil || sigTranscript.EventName != "stop" || sigTranscript.RawCID != uuid || sigTranscript.AVSessionID != uuid {
		t.Fatalf("transcript_path fallback failed: %+v err=%v", sigTranscript, err)
	}

	// PermissionRequest -> pre_tool + WaitingHint + detail from message / tool_input / tool_name
	sigPermMsg, err := p.ParseHook([]byte(`{
		"hook_event_name": "PermissionRequest",
		"session_id": "` + uuid + `",
		"tool_name": "Bash",
		"message": "Allow running git push?"
	}`))
	if err != nil || sigPermMsg.EventName != "pre_tool" || !sigPermMsg.WaitingHint || sigPermMsg.Detail != "Allow running git push?" {
		t.Fatalf("unexpected PermissionRequest(message): %+v err=%v", sigPermMsg, err)
	}
	sigPermInput, err := p.ParseHook([]byte(`{
		"hook_event_name": "PermissionRequest",
		"session_id": "` + uuid + `",
		"tool_name": "Bash",
		"tool_input": {"command": "rm -rf build"}
	}`))
	if err != nil || sigPermInput.EventName != "pre_tool" || !sigPermInput.WaitingHint || sigPermInput.Detail != "rm -rf build" {
		t.Fatalf("unexpected PermissionRequest(tool_input): %+v err=%v", sigPermInput, err)
	}

	// PostToolUseFailure -> post_tool
	sigPostFail, err := p.ParseHook([]byte(`{
		"hook_event_name": "PostToolUseFailure",
		"session_id": "` + uuid + `",
		"tool_name": "Bash"
	}`))
	if err != nil || sigPostFail.EventName != "post_tool" || sigPostFail.WaitingHint {
		t.Fatalf("unexpected PostToolUseFailure: %+v err=%v", sigPostFail, err)
	}

	// SessionEnd -> session_end
	sigEnd, err := p.ParseHook([]byte(`{
		"hook_event_name": "SessionEnd",
		"session_id": "` + uuid + `"
	}`))
	if err != nil || sigEnd.EventName != "session_end" || sigEnd.WaitingHint {
		t.Fatalf("unexpected SessionEnd: %+v err=%v", sigEnd, err)
	}

	// Notification (ignored auth_success -> EventName == "")
	sigNotif, err := p.ParseHook([]byte(`{
		"hook_event_name": "Notification",
		"session_id": "` + uuid + `",
		"notification_type": "auth_success",
		"message": "Authenticated"
	}`))
	if err != nil || sigNotif.EventName != "" || sigNotif.WaitingHint {
		t.Fatalf("unexpected ignored Notification: %+v err=%v", sigNotif, err)
	}

	// R2-M-06: Notification payloads as sent by Claude Code (message + notification_type).
	notifCases := []struct {
		name, ntype, message string
		waiting              bool
	}{
		{"permission_prompt", "permission_prompt", "Claude needs your permission to use Bash", true},
		{"elicitation_dialog", "elicitation_dialog", "MCP server github requests your input", true},
		{"idle_prompt", "idle_prompt", "Claude is waiting for your input", false},
		{"untyped permission", "", "Claude needs your permission to use Bash", true},
		{"untyped approval", "", "Approve edit to main.go?", true},
		{"untyped idle reminder", "", "Claude is waiting for your input", false},
		{"untyped empty", "", "", false},
		{"auth_success", "auth_success", "Authenticated", false},
	}
	for _, c := range notifCases {
		payload := map[string]any{
			"hook_event_name": "Notification",
			"session_id":      uuid,
			"message":         c.message,
		}
		if c.ntype != "" {
			payload["notification_type"] = c.ntype
		}
		raw, _ := json.Marshal(payload)
		sig, err := p.ParseHook(raw)
		if err != nil {
			t.Fatalf("%s: ParseHook error = %v", c.name, err)
		}
		if c.waiting {
			if sig.EventName != "pre_tool" || !sig.WaitingHint || sig.Detail != c.message {
				t.Errorf("%s: want waiting pre_tool with detail %q, got %+v", c.name, c.message, sig)
			}
		} else if sig.EventName != "" || sig.WaitingHint {
			t.Errorf("%s: want ignored notification, got %+v", c.name, sig)
		}
	}

	// Invalid tmux hints are ignored safely
	sigBadHint, err := p.ParseHook([]byte(`{
		"hook_event_name": "SessionStart",
		"session_id": "` + uuid + `",
		"tmux_pane": "not-a-pane",
		"tmux_session_id": "bad;id"
	}`))
	if err != nil || sigBadHint.TmuxPaneID != "" || sigBadHint.TmuxSessionID != "" {
		t.Fatalf("invalid tmux hints should be stripped, got %+v err=%v", sigBadHint, err)
	}
}
