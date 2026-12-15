package provider

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if det.SourceDir == "" || det.SourceDir != filepath.Clean(det.Profile.DataDir) {
		t.Fatalf("det.SourceDir = %q, want the profile data dir %q", det.SourceDir, det.Profile.DataDir)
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

func TestAGYParseHook_EmptyProfileCustomProfilesDirAndAcc1Boundary(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main-agy")
	customProfilesDir := filepath.Join(tmp, "custom-accounts")
	binDir := filepath.Join(tmp, "bin")

	for _, d := range []string{
		mainDir,
		filepath.Join(customProfilesDir, "acc2"),
		filepath.Join(customProfilesDir, "acc3"),
		binDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, bin := range []string{"agy", "agy2", "agy3"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	p := NewAGYProvider(AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: customProfilesDir,
		BinDir:      binDir,
		ProcRoot:    filepath.Join(tmp, "proc"),
	})

	// M-06: No path hint -> ProfileID MUST be empty so HandleHook does not clobber agy2/agy3/agy4.
	sigNoHint, err := p.ParseHook([]byte(`{
		"hookEventName": "Stop",
		"conversationId": "cid-no-hint"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if sigNoHint.ProfileID != "" {
		t.Fatalf("expected empty ProfileID without path hint, got %q", sigNoHint.ProfileID)
	}

	// Custom ProfilesDir (not named "agy-profiles") matches discovered acc3 and dynamic acc5.
	sigCustom3, err := p.ParseHook([]byte(fmt.Sprintf(`{
		"hookEventName": "PreInvocation",
		"conversationId": "cid-c3",
		"artifactDirectoryPath": %q
	}`, filepath.Join(customProfilesDir, "acc3", "brain", "cid-c3"))))
	if err != nil {
		t.Fatal(err)
	}
	if sigCustom3.ProfileID != "agy3" {
		t.Fatalf("expected ProfileID=agy3 from custom profilesDir, got %q", sigCustom3.ProfileID)
	}

	sigCustom5, err := p.ParseHook([]byte(fmt.Sprintf(`{
		"hookEventName": "PreInvocation",
		"conversationId": "cid-c5",
		"transcriptPath": %q
	}`, filepath.Join(customProfilesDir, "acc5", "brain", "cid-c5", "transcript.jsonl"))))
	if err != nil {
		t.Fatal(err)
	}
	if sigCustom5.ProfileID != "agy5" {
		t.Fatalf("expected ProfileID=agy5 from dynamic custom profilesDir, got %q", sigCustom5.ProfileID)
	}

	// MainDir path hint maps explicitly to "agy".
	sigMain, err := p.ParseHook([]byte(fmt.Sprintf(`{
		"hookEventName": "PreInvocation",
		"conversationId": "cid-main",
		"artifactDirectoryPath": %q
	}`, filepath.Join(mainDir, "brain", "cid-main"))))
	if err != nil {
		t.Fatal(err)
	}
	if sigMain.ProfileID != "agy" {
		t.Fatalf("expected ProfileID=agy from mainDir hint, got %q", sigMain.ProfileID)
	}

	// L-17: acc1 maps to "agy" (never "agy1"), and acc0 is ignored (never "agy0").
	for _, acc1Path := range []string{
		filepath.Join(customProfilesDir, "acc1", "brain", "cid-1"),
		"/home/u/.local/share/agy-profiles/acc1/brain/cid-1",
	} {
		sigAcc1, err := p.ParseHook([]byte(fmt.Sprintf(`{
			"hookEventName": "PreInvocation",
			"conversationId": "cid-1",
			"artifactDirectoryPath": %q
		}`, acc1Path)))
		if err != nil {
			t.Fatal(err)
		}
		if sigAcc1.ProfileID != "agy" {
			t.Fatalf("acc1 path %q mapped to %q, want %q", acc1Path, sigAcc1.ProfileID, "agy")
		}
	}
	for _, acc0Path := range []string{
		filepath.Join(customProfilesDir, "acc0", "brain", "cid-0"),
		"/home/u/.local/share/agy-profiles/acc0/brain/cid-0",
	} {
		sigAcc0, err := p.ParseHook([]byte(fmt.Sprintf(`{
			"hookEventName": "PreInvocation",
			"conversationId": "cid-0",
			"artifactDirectoryPath": %q
		}`, acc0Path)))
		if err != nil {
			t.Fatal(err)
		}
		if sigAcc0.ProfileID != "" {
			t.Fatalf("acc0 path %q should be ignored (empty ProfileID), got %q", acc0Path, sigAcc0.ProfileID)
		}
	}
}

func TestAGYDiscoverProfiles_SymlinksCustomDirAndAcc1Boundary(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main")
	profilesDir := filepath.Join(tmp, "my-profiles")
	realAcc2Dir := filepath.Join(tmp, "external-storage", "account-two")
	realFile := filepath.Join(tmp, "not-a-dir")
	binDir := filepath.Join(tmp, "bin")
	procRoot := filepath.Join(tmp, "proc")

	for _, d := range []string{
		mainDir,
		profilesDir,
		filepath.Join(profilesDir, "acc1", "annotations"),
		filepath.Join(realAcc2Dir, "annotations"),
		binDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(realFile, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlinked directory acc2 -> realAcc2Dir (valid!)
	if err := os.Symlink(realAcc2Dir, filepath.Join(profilesDir, "acc2")); err != nil {
		t.Fatal(err)
	}
	// Broken symlink acc3 -> nonexistent (must skip)
	if err := os.Symlink(filepath.Join(tmp, "does-not-exist"), filepath.Join(profilesDir, "acc3")); err != nil {
		t.Fatal(err)
	}
	// Symlink to regular file acc4 -> realFile (must skip)
	if err := os.Symlink(realFile, filepath.Join(profilesDir, "acc4")); err != nil {
		t.Fatal(err)
	}
	for _, bin := range []string{"agy", "agy1", "agy2", "agy3", "agy4"} {
		if err := os.WriteFile(filepath.Join(binDir, bin), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cid2 := "22222222-3333-4444-5555-666666666666"
	if err := os.WriteFile(filepath.Join(realAcc2Dir, "annotations", cid2+".pbtxt"), []byte(`title:"Symlinked Acc2 Title"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cid1 := "11111111-0000-4444-5555-666666666666"
	if err := os.WriteFile(filepath.Join(profilesDir, "acc1", "annotations", cid1+".pbtxt"), []byte(`title:"Acc1 Primary Title"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Process 200 has presence lock pointing to the symlink-resolved realAcc2Dir path.
	setupFakeProcPID(t, procRoot, 200, "agy", []string{"agy"}, nil, map[string]string{
		"12": filepath.Join(realAcc2Dir, "presence", cid2+".lock"),
	})
	// Process 201 uses --app_data_dir pointing to custom profilesDir/acc1.
	setupFakeProcPID(t, procRoot, 201, "agy",
		[]string{"agy", "--app_data_dir=" + filepath.Join(profilesDir, "acc1")},
		nil,
		map[string]string{
			"12": filepath.Join(profilesDir, "acc1", "presence", cid1+".lock"),
		},
	)

	p := NewAGYProvider(AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: profilesDir,
		BinDir:      binDir,
		ProcRoot:    procRoot,
	})

	profiles := p.Profiles()
	if len(profiles) != 2 || profiles[0].ID != "agy" || profiles[1].ID != "agy2" {
		t.Fatalf("expected [agy, agy2] (symlinked dir discovered, acc1/broken/file skipped), got %+v", profiles)
	}

	// InspectPane matches symlink-resolved real path -> agy2 and resolves title.
	det2, err := p.InspectPane("agy", 200, "")
	if err != nil {
		t.Fatal(err)
	}
	if det2.Profile == nil || det2.Profile.ID != "agy2" || det2.Title != "Symlinked Acc2 Title" {
		t.Fatalf("symlinked acc2 inspection mismatch: %+v", det2)
	}

	// ParseHook also matches symlink-resolved real path -> agy2.
	sig2, err := p.ParseHook([]byte(fmt.Sprintf(`{
		"hookEventName": "PreInvocation",
		"conversationId": %q,
		"artifactDirectoryPath": %q
	}`, cid2, filepath.Join(realAcc2Dir, "brain", cid2))))
	if err != nil {
		t.Fatal(err)
	}
	if sig2.ProfileID != "agy2" {
		t.Fatalf("ParseHook symlink-resolved path got %q, want agy2", sig2.ProfileID)
	}

	// InspectPane maps custom profilesDir/acc1 -> profile ID "agy" (not "agy1") and resolves title from acc1.
	det1, err := p.InspectPane("agy", 201, "")
	if err != nil {
		t.Fatal(err)
	}
	if det1.Profile == nil || det1.Profile.ID != "agy" || det1.Title != "Acc1 Primary Title" {
		t.Fatalf("acc1 inspection mismatch: %+v", det1)
	}
}

func TestAGYResolveProfileByCID_AndShellResumePlan(t *testing.T) {
	tmp := t.TempDir()
	mainDir := filepath.Join(tmp, "main")
	profilesDir := filepath.Join(tmp, "agy-profiles")
	binDir := filepath.Join(tmp, "bin")

	for _, dir := range []string{
		filepath.Join(mainDir, "conversations"),
		filepath.Join(mainDir, "annotations"),
		filepath.Join(profilesDir, "acc2", "conversations"),
		filepath.Join(profilesDir, "acc2", "annotations"),
		filepath.Join(profilesDir, "acc4", "conversations"),
		filepath.Join(profilesDir, "acc4", "brain"),
		filepath.Join(profilesDir, "acc5", "conversations"),
		binDir,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"agy", "agy2", "agy4"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cidMain := "11111111-1111-1111-1111-111111111111"
	cidAcc4 := "da5e2417-9a71-403e-9b0b-95fffd087fd4"
	cidBoth := "22222222-2222-2222-2222-222222222222"
	cidFallback := "33333333-3333-3333-3333-333333333333"
	cidAcc5 := "55555555-5555-5555-5555-555555555555"

	if err := os.WriteFile(filepath.Join(mainDir, "conversations", cidMain+".db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profilesDir, "acc4", "conversations", cidAcc4+".db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Present in both main and acc2; acc2 is newer so acc2 must win.
	oldDB := filepath.Join(mainDir, "conversations", cidBoth+".db")
	newDB := filepath.Join(profilesDir, "acc2", "conversations", cidBoth+".db")
	if err := os.WriteFile(oldDB, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newDB, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	olderTime := time.Now().Add(-2 * time.Hour)
	newerTime := time.Now().Add(-1 * time.Minute)
	if err := os.Chtimes(oldDB, olderTime, olderTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newDB, newerTime, newerTime); err != nil {
		t.Fatal(err)
	}
	// Fallback tier (no .db, only brain/<cid> in acc4)
	if err := os.MkdirAll(filepath.Join(profilesDir, "acc4", "brain", cidFallback), 0o755); err != nil {
		t.Fatal(err)
	}
	// Extra acc5 directory without pre-discovered binary at startup
	if err := os.WriteFile(filepath.Join(profilesDir, "acc5", "conversations", cidAcc5+".db"), []byte("db"), 0o600); err != nil {
		t.Fatal(err)
	}

	p := NewAGYProvider(AGYOptions{
		MainDir:     mainDir,
		ProfilesDir: profilesDir,
		BinDir:      binDir,
		ProcRoot:    filepath.Join(tmp, "proc"),
	})
	reg := NewRegistry(p)

	if prof, ok := reg.ResolveProfileByCID("agy", cidMain); !ok || prof.ID != "agy" || prof.Color != AGYColors[0] {
		t.Fatalf("cidMain got (%+v, %v), want agy", prof, ok)
	}
	if prof, ok := reg.ResolveProfileByCID("agy", cidAcc4); !ok || prof.ID != "agy4" || prof.Color != AGYColors[3] {
		t.Fatalf("cidAcc4 got (%+v, %v), want agy4", prof, ok)
	}
	if prof, ok := reg.ResolveProfileByCID("agy", cidBoth); !ok || prof.ID != "agy2" {
		t.Fatalf("cidBoth got (%+v, %v), want newer agy2", prof, ok)
	}
	if prof, ok := reg.ResolveProfileByCID("agy", cidFallback); !ok || prof.ID != "agy4" {
		t.Fatalf("cidFallback got (%+v, %v), want fallback agy4", prof, ok)
	}
	if prof, ok := reg.ResolveProfileByCID("agy", cidAcc5); !ok || prof.ID != "agy5" {
		t.Fatalf("cidAcc5 got (%+v, %v), want extra acc5->agy5", prof, ok)
	}

	// Missing & unsafe CIDs must return nil
	for _, bad := range []string{"", "nonexistent-cid", "../etc/passwd", "a/b", "a\\b", "abc\x00def"} {
		if prof := p.ResolveProfileByCID(bad); prof != nil {
			t.Fatalf("ResolveProfileByCID(%q) = %+v, want nil", bad, prof)
		}
	}

	// BuildLaunchPlan for agy4 direct resume and shell resume
	directPlan, err := p.BuildLaunchPlan(LaunchRequest{
		ProfileID: "agy4",
		Mode:      "direct",
		ResumeCID: cidAcc4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(directPlan.ShellCommand, filepath.Join(binDir, "agy4")) ||
		!strings.Contains(directPlan.ShellCommand, "--resume") ||
		!strings.Contains(directPlan.ShellCommand, cidAcc4) {
		t.Fatalf("unexpected agy4 direct resume plan: %+v", directPlan)
	}

	shellPlan, err := p.BuildLaunchPlan(LaunchRequest{
		ProfileID: "agy4",
		Mode:      "shell",
		ResumeCID: cidAcc4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if shellPlan.ShellCommand != "" ||
		!strings.Contains(shellPlan.PrefillText, filepath.Join(binDir, "agy4")) ||
		!strings.Contains(shellPlan.PrefillText, "--resume") ||
		!strings.Contains(shellPlan.PrefillText, cidAcc4) {
		t.Fatalf("unexpected agy4 shell resume plan: %+v", shellPlan)
	}
}
