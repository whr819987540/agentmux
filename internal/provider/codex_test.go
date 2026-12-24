package provider

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createFakeCodexStateDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE threads (
	id TEXT PRIMARY KEY,
	rollout_path TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL DEFAULT 0,
	cwd TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	archived INTEGER NOT NULL DEFAULT 0,
	first_user_message TEXT NOT NULL DEFAULT '',
	name TEXT NOT NULL DEFAULT ''
);`)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	return db
}

func setupFakeCodexProc(t *testing.T, procRoot string, pid int, comm string, args []string, cwd string, env map[string]string, fdTargets map[string]string) {
	t.Helper()
	pidDir := filepath.Join(procRoot, fmt.Sprintf("%d", pid))
	if err := os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(pidDir, "task", fmt.Sprintf("%d", pid)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(args) > 0 {
		if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte(strings.Join(args, "\x00")+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if cwd != "" {
		if err := os.Symlink(cwd, filepath.Join(pidDir, "cwd")); err != nil {
			t.Fatal(err)
		}
	}
	if len(env) > 0 {
		var parts []string
		for k, v := range env {
			parts = append(parts, k+"="+v)
		}
		if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte(strings.Join(parts, "\x00")+"\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Write /proc/<pid>/stat with field 22 (starttime) = 100 ticks so readProcStartTime succeeds.
	statLine := fmt.Sprintf("%d (%s) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 100 0 0\n", pid, comm)
	if err := os.WriteFile(filepath.Join(pidDir, "stat"), []byte(statLine), 0o644); err != nil {
		t.Fatal(err)
	}
	// Write /proc/stat btime so readProcStartTime returns deterministic boot+1s.
	btime := time.Now().Add(-30 * time.Second).Unix()
	_ = os.WriteFile(filepath.Join(procRoot, "stat"), []byte(fmt.Sprintf("btime %d\n", btime)), 0o644)

	for fdName, target := range fdTargets {
		if err := os.Symlink(target, filepath.Join(pidDir, "fd", fdName)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCodexProviderMatchAndHelperFiltering(t *testing.T) {
	procRoot := t.TempDir()
	// Native binary process under zsh wrapper.
	setupFakeCodexProc(t, procRoot, 100, "zsh", []string{"-zsh"}, "/repo", nil, nil)
	setupFakeCodexProc(t, procRoot, 101, "codex", []string{"/opt/vendor/codex", "resume", "019d0000-0000-7000-8000-000000000001"}, "/repo", nil, nil)
	if err := os.WriteFile(filepath.Join(procRoot, "100", "task", "100", "children"), []byte("101"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Node wrapper process running @openai/codex/bin/codex.js.
	setupFakeCodexProc(t, procRoot, 200, "node", []string{"node", "/usr/lib/node_modules/@openai/codex/bin/codex.js"}, "/repo", nil, nil)

	// Unrelated node process.
	setupFakeCodexProc(t, procRoot, 300, "node", []string{"node", "/app/server.js"}, "/repo", nil, nil)

	p := NewCodexProviderWithOptions(CodexOptions{ProcRoot: procRoot, CodexHome: t.TempDir()})
	if !p.MatchCommand("codex", 0) {
		t.Fatal("expected MatchCommand to match paneCmd=codex")
	}
	if !p.MatchCommand("zsh", 100) {
		t.Fatal("expected MatchCommand to detect child codex binary")
	}
	if !p.MatchCommand("node", 200) {
		t.Fatal("expected MatchCommand to detect node running codex.js")
	}
	if p.MatchCommand("node", 300) {
		t.Fatal("unrelated node process should not match codex")
	}

	// Helper subcommand check.
	setupFakeCodexProc(t, procRoot, 400, "codex", []string{"codex", "mcp", "list"}, "/repo", nil, nil)
	setupFakeCodexProc(t, procRoot, 401, "codex", []string{"codex", "-m", "o3", "resume", "019d0000-0000-7000-8000-000000000002"}, "/repo", nil, nil)
	v := newProcView(procRoot)
	if !isCodexHelperProcess(v, 400) {
		t.Fatal("expected codex mcp to be treated as helper process")
	}
	if isCodexHelperProcess(v, 401) {
		t.Fatal("expected codex -m o3 resume to be interactive, not helper")
	}
}

func TestCodexProviderInspectPaneTiersAndTitles(t *testing.T) {
	procRoot := t.TempDir()
	codexHome := t.TempDir()
	repoDir := filepath.Join(t.TempDir(), "myrepo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// P1a: Open rollout FD + session_index.jsonl title precedence.
	cid1 := "019d0000-0000-7000-8000-000000000011"
	rollout1 := filepath.Join(codexHome, "sessions", "2026", "12", "14", "rollout-2026-12-14T10-00-00-"+cid1+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout1), 0o755); err != nil {
		t.Fatal(err)
	}
	rolloutContent := strings.Join([]string{
		fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}`, cid1, repoDir),
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions\n<INSTRUCTIONS>\nfollow rules\n</INSTRUCTIONS>"}]}}`,
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"<environment_context>\n<cwd>/tmp</cwd>\n</environment_context>\nImplement Codex provider"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rollout1, []byte(rolloutContent), 0o644); err != nil {
		t.Fatal(err)
	}
	setupFakeCodexProc(t, procRoot, 501, "codex", []string{"codex"}, repoDir, map[string]string{"CODEX_HOME": codexHome}, map[string]string{"12": rollout1})

	p := NewCodexProviderWithOptions(CodexOptions{ProcRoot: procRoot, CodexHome: codexHome})
	det, err := p.InspectPane("codex", 501, "⠋ codex")
	if err != nil {
		t.Fatal(err)
	}
	if det.RawCID != cid1 || det.AVSessionID != "codex:"+cid1 {
		t.Fatalf("P1a got raw=%q av=%q, want %q", det.RawCID, det.AVSessionID, cid1)
	}
	if det.SourceDir != filepath.Join(codexHome, "sessions") {
		t.Fatalf("SourceDir = %q", det.SourceDir)
	}
	if det.Title != "Implement Codex provider" {
		t.Fatalf("rollout title = %q, want boilerplate-stripped user prompt", det.Title)
	}
	if det.fp == nil || len(det.fp.links) != 1 {
		t.Fatalf("expected FD fingerprint on P1a detection, got %+v", det.fp)
	}
	// Codex may open another rollout while the old one stays open: keep the short TTL.
	if det.fp.followsConversation {
		t.Fatal("a Codex detection must be re-inspected after the short TTL")
	}

	// Writing session_index.jsonl should override the rollout title on retitle.
	idxPath := filepath.Join(codexHome, "session_index.jsonl")
	if err := os.WriteFile(idxPath, []byte(fmt.Sprintf(`{"id":%q,"thread_name":"Renamed Codex Session"}`+"\n", cid1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := det.retitle(); got != "Renamed Codex Session" {
		t.Fatalf("retitle after session_index update = %q", got)
	}

	// P2: Cmdline `codex resume` vs `codex fork` (fork must be ignored).
	cid2 := "019d0000-0000-7000-8000-000000000022"
	setupFakeCodexProc(t, procRoot, 502, "codex", []string{"codex", "-m", "o3", "resume", "--cd", repoDir, cid2}, repoDir, map[string]string{"CODEX_HOME": codexHome}, nil)
	det2, err := p.InspectPane("codex", 502, "✳ Fix auth flow")
	if err != nil {
		t.Fatal(err)
	}
	if det2.RawCID != cid2 || det2.AVSessionID != "codex:"+cid2 {
		t.Fatalf("P2 got raw=%q av=%q, want %q", det2.RawCID, det2.AVSessionID, cid2)
	}
	if det2.Title != "Fix auth flow" {
		t.Fatalf("P2 fallback pane title = %q", det2.Title)
	}

	// `codex fork <uuid>` must NOT claim the parent UUID from cmdline.
	setupFakeCodexProc(t, procRoot, 503, "codex", []string{"codex", "fork", cid2}, filepath.Join(t.TempDir(), "other"), map[string]string{"CODEX_HOME": codexHome}, nil)
	det3, err := p.InspectPane("codex", 503, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if det3.RawCID != "" {
		t.Fatalf("codex fork should not reuse parent cid, got %q", det3.RawCID)
	}

	// P3: state_5.sqlite threads lookup (excludes CID already claimed by PID 501).
	cid3 := "019d0000-0000-7000-8000-000000000033"
	db := createFakeCodexStateDB(t, filepath.Join(codexHome, "state_5.sqlite"))
	nowUnix := time.Now().Unix()
	if _, err := db.Exec(`INSERT INTO threads (id, rollout_path, updated_at, cwd, title, archived, name) VALUES (?, ?, ?, ?, ?, 0, ?)`,
		cid1, rollout1, nowUnix, repoDir, "Claimed Thread", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO threads (id, rollout_path, updated_at, cwd, title, archived, name) VALUES (?, ?, ?, ?, ?, 0, ?)`,
		cid3, "", nowUnix, repoDir, "DB Title", "User Named Thread"); err != nil {
		t.Fatal(err)
	}
	db.Close()

	setupFakeCodexProc(t, procRoot, 504, "codex", []string{"codex"}, repoDir, map[string]string{"CODEX_HOME": codexHome}, nil)
	det4, err := p.InspectPane("codex", 504, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if det4.RawCID != cid3 || det4.AVSessionID != "codex:"+cid3 {
		t.Fatalf("P3 got raw=%q av=%q, want %q (excluding claimed cid1)", det4.RawCID, det4.AVSessionID, cid3)
	}
	if det4.Title != "User Named Thread" {
		t.Fatalf("P3 title = %q, want User Named Thread", det4.Title)
	}

	// P4: Fallback to sessions/YYYY/MM/DD/rollout-*.jsonl when state DB is absent.
	codexHomeP4 := t.TempDir()
	cid4 := "019d0000-0000-7000-8000-000000000044"
	rollout4 := filepath.Join(codexHomeP4, "sessions", "2026", "12", "14", "rollout-2026-12-14T11-00-00-"+cid4+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout4), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout4, []byte(fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}`+"\n", cid4, repoDir)), 0o644); err != nil {
		t.Fatal(err)
	}
	setupFakeCodexProc(t, procRoot, 505, "codex", []string{"codex"}, repoDir, map[string]string{"CODEX_HOME": codexHomeP4}, nil)
	det5, err := p.InspectPane("codex", 505, "codex")
	if err != nil {
		t.Fatal(err)
	}
	if det5.RawCID != cid4 || det5.AVSessionID != "codex:"+cid4 {
		t.Fatalf("P4 got raw=%q av=%q, want %q", det5.RawCID, det5.AVSessionID, cid4)
	}
}

func TestCodexProviderBuildLaunchPlan(t *testing.T) {
	p := NewCodexProviderWithOptions(CodexOptions{Binary: "codex"})

	// Direct resume strips codex: prefix AND revert-page suffix (<thread>_<rollout> -> <thread>).
	threadID := "019d0000-0000-7000-8000-000000000001"
	rolloutID := "019d0000-0000-7000-8000-000000000099"
	plan, err := p.BuildLaunchPlan(LaunchRequest{
		Mode:      "direct",
		ResumeCID: "codex:" + threadID + "_" + rolloutID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.ShellCommand, "codex resume ") || !strings.Contains(plan.ShellCommand, threadID) {
		t.Fatalf("direct resume cmd = %q, want positional `codex resume <threadID>`", plan.ShellCommand)
	}
	if strings.Contains(plan.ShellCommand, "--resume") || strings.Contains(plan.ShellCommand, rolloutID) {
		t.Fatalf("direct resume cmd must not use --resume or rollout suffix: %q", plan.ShellCommand)
	}

	// Shell mode resume prefills `codex resume <threadID>`.
	shellPlan, err := p.BuildLaunchPlan(LaunchRequest{
		Mode:      "shell",
		ResumeCID: "codex:" + threadID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if shellPlan.ShellCommand != "" || shellPlan.PrefillText != "codex resume '"+threadID+"'" {
		t.Fatalf("shell resume = %+v", shellPlan)
	}

	// Leading-dash initial prompt uses `--` separator so clap doesn't treat it as a flag.
	dashPlan, err := p.BuildLaunchPlan(LaunchRequest{
		Mode:          "direct",
		InitialPrompt: "- fix lint warnings",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dashPlan.ShellCommand, "codex -- ") {
		t.Fatalf("expected `--` guard for dash-prefixed prompt: %q", dashPlan.ShellCommand)
	}
}

func TestCodexProviderParseHook(t *testing.T) {
	p := NewCodexProvider("")
	cid := "019d0000-0000-7000-8000-000000000077"

	// Interrupt -> stop + Canceled=true.
	sig, err := p.ParseHook([]byte(fmt.Sprintf(`{"hook_event_name":"Interrupt","session_id":%q,"cwd":"/repo"}`, cid)))
	if err != nil {
		t.Fatal(err)
	}
	if sig.EventName != "stop" || !sig.Canceled || sig.AVSessionID != "codex:"+cid || sig.AgentType != "codex" {
		t.Fatalf("Interrupt signal = %+v", sig)
	}

	// PreToolUse request_user_input -> WaitingHint=true + question detail.
	sig, err = p.ParseHook([]byte(fmt.Sprintf(
		`{"hook_event_name":"PreToolUse","session_id":%q,"tool_name":"request_user_input","tool_input":{"questions":[{"header":"Mode","question":"Run migrations now?"}]}}`,
		cid,
	)))
	if err != nil {
		t.Fatal(err)
	}
	if sig.EventName != "pre_tool" || !sig.WaitingHint || sig.Detail != "Run migrations now?" {
		t.Fatalf("request_user_input signal = %+v", sig)
	}

	// PermissionRequest with Codex exec_command `cmd` and apply_patch `patch`.
	sig, err = p.ParseHook([]byte(fmt.Sprintf(
		`{"hook_event_name":"PermissionRequest","session_id":%q,"tool_name":"exec_command","tool_input":{"cmd":"rm -rf /tmp/foo"}}`,
		cid,
	)))
	if err != nil {
		t.Fatal(err)
	}
	if sig.EventName != "pre_tool" || !sig.WaitingHint || sig.Detail != "rm -rf /tmp/foo" {
		t.Fatalf("PermissionRequest cmd signal = %+v", sig)
	}

	sig, err = p.ParseHook([]byte(fmt.Sprintf(
		`{"hook_event_name":"PermissionRequest","transcript_path":"/home/u/.codex/sessions/2026/12/14/rollout-2026-12-14T10-00-00-%s.jsonl","tool_name":"apply_patch","tool_input":{"patch":"*** Begin Patch\n*** Update File: internal/app.go\n@@"}}`,
		cid,
	)))
	if err != nil {
		t.Fatal(err)
	}
	if sig.RawCID != cid || sig.AVSessionID != "codex:"+cid || sig.Detail != "internal/app.go" {
		t.Fatalf("PermissionRequest patch/transcript fallback = %+v", sig)
	}

	// Subagent Stop must stay post_tool so it never finishes the parent thread early.
	sig, err = p.ParseHook([]byte(fmt.Sprintf(
		`{"hook_event_name":"Stop","session_id":%q,"agent_id":"sub-123"}`,
		cid,
	)))
	if err != nil {
		t.Fatal(err)
	}
	if sig.EventName != "post_tool" {
		t.Fatalf("subagent Stop should map to post_tool, got %+v", sig)
	}

	// SubagentStop / PreCompact -> post_tool.
	for _, ev := range []string{"SubagentStart", "SubagentStop", "PreCompact", "PostCompact"} {
		sig, err := p.ParseHook([]byte(fmt.Sprintf(`{"hook_event_name":%q,"session_id":%q}`, ev, cid)))
		if err != nil || sig.EventName != "post_tool" {
			t.Fatalf("%s = %+v, err=%v", ev, sig, err)
		}
	}
}

func TestCleanCodexUserText(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "agents md only",
			in:   "# AGENTS.md instructions for /repo\n\n<INSTRUCTIONS>\nUse worktrees.\n</INSTRUCTIONS>",
			want: "",
		},
		{
			name: "environment context followed by prompt",
			in:   "<environment_context>\n<cwd>/repo</cwd>\n</environment_context>\nFix the login bug",
			want: "Fix the login bug",
		},
		{
			name: "recommended plugins followed by prompt",
			in:   "<recommended_plugins>\nfoo\n</recommended_plugins>\nRefactor store",
			want: "Refactor store",
		},
		{
			name: "goal context envelope",
			in:   `<codex_internal_context source="goal">Keep working</codex_internal_context>`,
			want: "",
		},
		{
			name: "turn aborted",
			in:   "<turn_aborted>\nuser interrupted\n</turn_aborted>",
			want: "",
		},
		{
			name: "subagent notification",
			in:   `<subagent_notification>{"agent_id":"a1","status":{"completed":"done"}}</subagent_notification>`,
			want: "",
		},
		{
			name: "plain user prompt",
			in:   "Explain how hooks work",
			want: "Explain how hooks work",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanCodexUserText(tc.in); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
