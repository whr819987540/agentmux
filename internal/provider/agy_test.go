package provider

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func setupFakeProcPID(t *testing.T, procRoot string, pid int, comm string, cmdline []string, children []int, fds map[string]string) {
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
	if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte(comm+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(cmdline) > 0 {
		raw := strings.Join(cmdline, "\x00") + "\x00"
		if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var childStrs []string
	for _, c := range children {
		childStrs = append(childStrs, fmt.Sprintf("%d", c))
	}
	if err := os.WriteFile(filepath.Join(taskDir, "children"), []byte(strings.Join(childStrs, " ")), 0o644); err != nil {
		t.Fatal(err)
	}
	for fdName, target := range fds {
		if err := os.Symlink(target, filepath.Join(fdDir, fdName)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAGYProfileDiscoveryAndProcInspection(t *testing.T) {
	tmp := t.TempDir()
	homeLike := tmp
	mainDir := filepath.Join(homeLike, ".gemini", "antigravity-cli")
	profilesDir := filepath.Join(homeLike, ".local", "share", "agy-profiles")
	binDir := filepath.Join(homeLike, ".local", "bin")
	procRoot := filepath.Join(tmp, "proc")

	for _, d := range []string{
		mainDir,
		filepath.Join(profilesDir, "acc2"),
		filepath.Join(profilesDir, "acc3", "annotations"),
		filepath.Join(profilesDir, "acc4"),
		filepath.Join(profilesDir, "acc99"), // no wrapper in binDir -> ignored
		binDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, bin := range []string{"agy", "agy2", "agy3", "agy4"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cid := "11111111-2222-3333-4444-555555555555"
	pbtxt := filepath.Join(profilesDir, "acc3", "annotations", cid+".pbtxt")
	if err := os.WriteFile(pbtxt, []byte(`title:"Fix \\\"Auth\\\" Flow"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Simulate zsh (100) -> px-run (101) -> agy (102) with relative --app_data_dir and presence lock fd
	setupFakeProcPID(t, procRoot, 100, "zsh", []string{"-zsh"}, []int{101}, nil)
	setupFakeProcPID(t, procRoot, 101, "px-run", []string{"px-run", "antigravity3", "agy"}, []int{102}, nil)
	setupFakeProcPID(t, procRoot, 102, "agy",
		[]string{filepath.Join(binDir, "agy"), "--app_data_dir=../.local/share/agy-profiles/acc3"},
		nil,
		map[string]string{
			"17": filepath.Join(profilesDir, "acc3", "presence", cid+".lock"),
		},
	)

	p := NewAGYProvider(AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: profilesDir,
		BinDir:      binDir,
		ProcRoot:    procRoot,
	})

	profiles := p.Profiles()
	if len(profiles) != 4 {
		t.Fatalf("len(Profiles) = %d, want 4: %+v", len(profiles), profiles)
	}
	if profiles[0].ID != "agy" || profiles[0].Color != "#1565C0" ||
		profiles[1].ID != "agy2" || profiles[1].Color != "#E65100" ||
		profiles[2].ID != "agy3" || profiles[2].Color != "#8E24AA" ||
		profiles[3].ID != "agy4" || profiles[3].Color != "#00838F" {
		t.Fatalf("unexpected profile colors/ids: %+v", profiles)
	}

	if !p.MatchCommand("zsh", 100) {
		t.Fatalf("expected MatchCommand(zsh, 100) to match descendant agy process")
	}

	det, err := p.InspectPane("zsh", 100, "")
	if err != nil {
		t.Fatalf("InspectPane error = %v", err)
	}
	if det.AgentType != "agy" || det.Profile == nil || det.Profile.ID != "agy3" {
		t.Fatalf("unexpected profile detection: %+v", det)
	}
	if det.RawCID != cid || det.AVSessionID != "antigravity-cli:"+cid {
		t.Fatalf("unexpected cid detection: %+v", det)
	}
	if det.Title != `Fix \"Auth\" Flow` {
		t.Errorf("det.Title = %q, want %q", det.Title, `Fix \"Auth\" Flow`)
	}
}

func TestResolveAGYTitleFromSummariesDB(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
PRAGMA journal_mode=WAL;
CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', preview TEXT NOT NULL DEFAULT '');
INSERT INTO conversation_summaries (conversation_id, title, preview) VALUES ('cid-1', 'Summary Title', 'Preview text');
INSERT INTO conversation_summaries (conversation_id, title, preview) VALUES ('cid-2', '', 'Fallback Preview');
`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	if got := ResolveAGYTitle(dir, "cid-1"); got != "Summary Title" {
		t.Errorf("ResolveAGYTitle(cid-1) = %q, want Summary Title", got)
	}
	if got := ResolveAGYTitle(dir, "cid-2"); got != "Fallback Preview" {
		t.Errorf("ResolveAGYTitle(cid-2) = %q, want Fallback Preview", got)
	}
}

func TestAGYBuildLaunchPlan(t *testing.T) {
	p := NewAGYProvider(AGYOptions{
		MainDir:     "/tmp/main",
		ProfilesDir: "/tmp/profiles",
		BinDir:      "/tmp/bin",
		ProcRoot:    "/tmp/proc",
	})

	// Direct mode with InitialPrompt (-i)
	plan, err := p.BuildLaunchPlan(LaunchRequest{
		ProfileID:     "agy",
		Mode:          "direct",
		InitialPrompt: "implement feature X",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan.ShellCommand, "-i") ||
		!strings.Contains(plan.ShellCommand, "implement feature X") ||
		!strings.Contains(plan.ShellCommand, "[agentmux] exited with status") {
		t.Errorf("unexpected direct -i ShellCommand: %q", plan.ShellCommand)
	}
	if plan.PrefillText != "" {
		t.Errorf("expected empty PrefillText when InitialPrompt set, got %q", plan.PrefillText)
	}

	// Direct mode with PrefillText
	planPrefill, err := p.BuildLaunchPlan(LaunchRequest{
		ProfileID:   "agy",
		Mode:        "direct",
		PrefillText: "prev context: ",
	})
	if err != nil {
		t.Fatal(err)
	}
	if planPrefill.PrefillText != "prev context: " || strings.Contains(planPrefill.ShellCommand, " -i ") {
		t.Errorf("unexpected direct prefill plan: %+v", planPrefill)
	}

	// Shell mode with PrefillText
	planShell, err := p.BuildLaunchPlan(LaunchRequest{
		ProfileID:   "agy",
		Mode:        "shell",
		PrefillText: "continue from abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if planShell.ShellCommand != "" || !strings.Contains(planShell.PrefillText, "-i 'continue from abc'") {
		t.Errorf("unexpected shell plan: %+v", planShell)
	}

	// Revive mode
	planRevive, err := p.BuildLaunchPlan(LaunchRequest{
		ProfileID: "agy",
		ResumeCID: "uuid-123",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(planRevive.ShellCommand, "--resume") || !strings.Contains(planRevive.ShellCommand, "uuid-123") {
		t.Errorf("unexpected revive ShellCommand: %q", planRevive.ShellCommand)
	}
}

func TestAGYParseHook(t *testing.T) {
	p := NewAGYProvider(AGYOptions{ProcRoot: t.TempDir()})

	// PreToolUse ask_question on acc2
	sig, err := p.ParseHook([]byte(`{
		"hookEventName": "PreToolUse",
		"conversationId": "abc-123",
		"artifactDirectoryPath": "/home/u/.local/share/agy-profiles/acc2/brain/abc-123",
		"toolCall": {"name": "ask_question", "args": {"question": "Proceed with deploy?"}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if sig.EventName != "pre_tool" || !sig.WaitingHint || sig.ProfileID != "agy2" ||
		sig.AVSessionID != "antigravity-cli:abc-123" || sig.Detail != "Proceed with deploy?" {
		t.Fatalf("unexpected PreToolUse signal: %+v", sig)
	}

	// Stop USER_CANCELED
	sigCancel, err := p.ParseHook([]byte(`{
		"hookEventName": "Stop",
		"conversationId": "abc-123",
		"terminationReason": "USER_CANCELED"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if sigCancel.EventName != "stop" || !sigCancel.Canceled || sigCancel.WaitingHint {
		t.Fatalf("unexpected cancel Stop signal: %+v", sigCancel)
	}

	// Stop ERROR
	sigErr, err := p.ParseHook([]byte(`{
		"hookEventName": "Stop",
		"conversationId": "abc-123",
		"terminationReason": "ERROR",
		"error": "rate limit exceeded"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !sigErr.WaitingHint || sigErr.ErrorText != "rate limit exceeded" {
		t.Fatalf("unexpected error Stop signal: %+v", sigErr)
	}

	// Stop with fullyIdle: false (background tasks/subagents still running)
	sigBg, err := p.ParseHook([]byte(`{
		"hookEventName": "Stop",
		"conversationId": "abc-123",
		"fullyIdle": false
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if sigBg.EventName != "stop" || !sigBg.NotFullyIdle || sigBg.WaitingHint || sigBg.Canceled {
		t.Fatalf("unexpected non-fully-idle Stop signal: %+v", sigBg)
	}

	// Stop with fullyIdle: true
	sigIdle, err := p.ParseHook([]byte(`{
		"hookEventName": "Stop",
		"conversationId": "abc-123",
		"fullyIdle": true
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if sigIdle.EventName != "stop" || sigIdle.NotFullyIdle {
		t.Fatalf("unexpected fully-idle Stop signal: %+v", sigIdle)
	}

	// Claude ParseHook: background_tasks on Stop, StopFailure, and Notification filtering
	cp := NewClaudeProvider(t.TempDir())
	cStopBg, err := cp.ParseHook([]byte(`{
		"hook_event_name": "Stop",
		"session_id": "cc-1",
		"background_tasks": [{"id": "task-1"}]
	}`))
	if err != nil || cStopBg.EventName != "stop" || !cStopBg.NotFullyIdle {
		t.Fatalf("unexpected claude background Stop signal: %+v err=%v", cStopBg, err)
	}
	cStopFail, err := cp.ParseHook([]byte(`{
		"hook_event_name": "StopFailure",
		"session_id": "cc-1",
		"error_details": "API 500"
	}`))
	if err != nil || cStopFail.EventName != "stop" || !cStopFail.WaitingHint || cStopFail.ErrorText != "API 500" {
		t.Fatalf("unexpected claude StopFailure signal: %+v err=%v", cStopFail, err)
	}
	cNotifIgnored, err := cp.ParseHook([]byte(`{
		"hook_event_name": "Notification",
		"session_id": "cc-1",
		"notification_type": "auth_success",
		"message": "Logged in"
	}`))
	if err != nil || cNotifIgnored.EventName != "" || cNotifIgnored.WaitingHint {
		t.Fatalf("expected informational Notification to be ignored, got %+v err=%v", cNotifIgnored, err)
	}
	cNotifPerm, err := cp.ParseHook([]byte(`{
		"hook_event_name": "Notification",
		"session_id": "cc-1",
		"notification_type": "permission_prompt",
		"message": "Allow bash?"
	}`))
	if err != nil || cNotifPerm.EventName != "pre_tool" || !cNotifPerm.WaitingHint || cNotifPerm.Detail != "Allow bash?" {
		t.Fatalf("unexpected claude permission Notification: %+v err=%v", cNotifPerm, err)
	}
}

func TestRegistryFallbackAndClaude(t *testing.T) {
	procRoot := t.TempDir()
	reg := NewRegistry(
		NewAGYProvider(AGYOptions{ProcRoot: procRoot}),
		NewClaudeProvider(procRoot),
	)

	detShell, err := reg.InspectPane("zsh", 0, "zsh")
	if err != nil || detShell.AgentType != "shell" {
		t.Fatalf("expected shell, got (%+v, %v)", detShell, err)
	}

	detOther, err := reg.InspectPane("htop", 0, "htop")
	if err != nil || detOther.AgentType != "other" {
		t.Fatalf("expected other, got (%+v, %v)", detOther, err)
	}

	detClaude, err := reg.InspectPane("claude", 0, "Claude Code")
	if err != nil || detClaude.AgentType != "claude" {
		t.Fatalf("expected claude, got (%+v, %v)", detClaude, err)
	}
}
