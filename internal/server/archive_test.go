package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/archive"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

type stubProber struct{ probe tmux.ServerProbe }

func (p *stubProber) ProbeServer(context.Context) (tmux.ServerProbe, error) { return p.probe, nil }

// addLostArchive archives a session as AgentMux would have and then marks it lost.
func addLostArchive(t *testing.T, st *store.Store, row store.SessionArchive) store.SessionArchive {
	t.Helper()
	ctx := context.Background()
	if err := st.RecordSessionLaunch(ctx, row, time.Now()); err != nil {
		t.Fatalf("RecordSessionLaunch: %v", err)
	}
	got, err := st.GetSessionArchiveByIdentity(ctx, row.TmuxSessionID, row.TmuxCreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.MarkSessionArchiveEnded(ctx, got.ID, store.ArchiveLost, "tmux server not running", time.Now()); err != nil || !ok {
		t.Fatalf("mark lost: %v %v", ok, err)
	}
	got.Status = store.ArchiveLost
	return got
}

func archiveRow(t *testing.T, st *store.Store, id string, created int64) store.SessionArchive {
	t.Helper()
	row, err := st.GetSessionArchiveByIdentity(context.Background(), id, created)
	if err != nil {
		t.Fatalf("GetSessionArchiveByIdentity(%s,%d): %v", id, created, err)
	}
	return row
}

func newCallByName(t *testing.T, env *testEnv, name string) tmux.NewSessionOpts {
	t.Helper()
	env.tmux.mu.Lock()
	defer env.tmux.mu.Unlock()
	for _, c := range env.tmux.newCalls {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no new-session call named %q (calls: %+v)", name, env.tmux.newCalls)
	return tmux.NewSessionOpts{}
}

func liveSessionByName(t *testing.T, env *testEnv, name string) tmux.Session {
	t.Helper()
	env.tmux.mu.Lock()
	defer env.tmux.mu.Unlock()
	for _, s := range env.tmux.sessions {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no live session named %q", name)
	return tmux.Session{}
}

func TestSessionArchiveRestoreAllRestoresLostSessions(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	st := env.st

	agy := addLostArchive(t, st, store.SessionArchive{
		TmuxSessionID: "$1", TmuxCreatedAt: 1600000001, SessionName: "fix-login", NameOrigin: "manual:fix-login",
		CCProject: "agentmux", Project: "agentmux", CWD: env.dataDir, AgentType: "agy", ProfileID: "agy",
		AVSessionID: "antigravity-cli:cid-agy", RawCID: "cid-agy",
		LaunchCommand: `sh -lc 'agy -i "ship it to prod"'`, LaunchMode: "direct", LaunchSource: store.LaunchSourceDerive,
		ParentAVSessionID: "antigravity-cli:parent",
	})
	shell := addLostArchive(t, st, store.SessionArchive{
		TmuxSessionID: "$3", TmuxCreatedAt: 1600000003, SessionName: "agentmux-1", NameOrigin: "auto:agentmux-1",
		CCProject: "agentmux", Project: "agentmux", CWD: "/nonexistent/agentmux-archive-test", AgentType: "shell",
		LaunchCommand: "make deploy", LaunchSource: store.LaunchSourceExternal, Hidden: true,
	})
	claude := addLostArchive(t, st, store.SessionArchive{
		TmuxSessionID: "$4", TmuxCreatedAt: 1600000004, SessionName: "claude-x", Project: "agentmux", CWD: env.dataDir,
		AgentType: "claude", ProfileID: "claude", AVSessionID: "11111111-2222-4333-8444-555555555555",
		RawCID: "11111111-2222-4333-8444-555555555555", LaunchCommand: `claude "do it again"`,
	})
	// Sessions that ended otherwise are never restored.
	if err := st.RecordSessionLaunch(ctx, store.SessionArchive{TmuxSessionID: "$5", TmuxCreatedAt: 1600000005, SessionName: "gone", AgentType: "shell"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.MarkSessionArchiveKilled(ctx, "$5", 1600000005, time.Now()); !ok {
		t.Fatal("kill $5")
	}
	if err := st.RecordSessionLaunch(ctx, store.SessionArchive{TmuxSessionID: "$6", TmuxCreatedAt: 1600000006, SessionName: "done", AgentType: "shell"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.MarkSessionArchiveEnded(ctx, archiveRow(t, st, "$6", 1600000006).ID, store.ArchiveExited, "", time.Now()); !ok {
		t.Fatal("exit $6")
	}

	ws, err := st.CreateWorkspace(ctx, store.Workspace{Name: "W", Members: []store.WorkspaceMember{
		{MemberKey: "tmux:$3:1600000003", TmuxSessionID: "$3", TmuxCreatedAt: 1600000003},
		{MemberKey: "av:11111111-2222-4333-8444-555555555555", AVSessionID: "11111111-2222-4333-8444-555555555555", TmuxSessionID: "$4", TmuxCreatedAt: 1600000004},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "fix-login", TmuxCreatedAt: 1600000001, AgentType: "agy",
		ChildCID: "cid-agy", ChildAVSessionID: "antigravity-cli:cid-agy", ParentAVSessionID: "antigravity-cli:parent",
	}); err != nil {
		t.Fatal(err)
	}

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/session-archive/recoverable", env.token, nil)
	var list recoverableSessionsResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Sessions) != 3 {
		t.Fatalf("recoverable = %d %s", rec.Code, rec.Body.String())
	}
	if list.Sessions[0].RestoreKind != archive.RestoreResume || strings.Contains(list.Sessions[0].RestoreCommand, "ship it") ||
		list.Sessions[1].RestoreKind != archive.RestoreShell || list.Sessions[1].LaunchCommand != "make deploy" {
		t.Fatalf("recoverable preview = %+v", list.Sessions)
	}

	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{"all": true})
	var resp restoreArchiveResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
		t.Fatalf("restore = %d %s", rec.Code, rec.Body.String())
	}
	if resp.Restored != 3 || resp.Failed != 0 || len(resp.Results) != 3 {
		t.Fatalf("restore response = %+v", resp)
	}

	// AGY: resume with the recorded profile, never the original prompt.
	agyCall := newCallByName(t, env, "fix-login")
	if agyCall.NameOrigin != "manual:fix-login" || agyCall.CCProject != "agentmux" || agyCall.CWD != env.dataDir {
		t.Fatalf("agy new-session = %+v", agyCall)
	}
	if !strings.Contains(agyCall.Command, "--resume") || !strings.Contains(agyCall.Command, "cid-agy") || strings.Contains(agyCall.Command, "ship it") {
		t.Fatalf("agy restore command = %q", agyCall.Command)
	}
	// Shell: fresh shell, name clash with the live "agentmux-1" -> next auto name,
	// missing cwd -> project directory, original command not run.
	shellCall := newCallByName(t, env, "agentmux-2")
	if shellCall.Command != "" || shellCall.NameOrigin != "auto:agentmux-2" || shellCall.CWD != "/tmp/proj" {
		t.Fatalf("shell new-session = %+v", shellCall)
	}
	// Claude: resume, no prompt replay; empty name origin stays unset.
	claudeCall := newCallByName(t, env, "claude-x")
	if claudeCall.NameOrigin != "" || !strings.Contains(claudeCall.Command, "--resume") ||
		!strings.Contains(claudeCall.Command, "11111111-2222-4333-8444-555555555555") || strings.Contains(claudeCall.Command, "do it again") {
		t.Fatalf("claude new-session = %+v", claudeCall)
	}
	for _, res := range resp.Results {
		if res.ID == agy.ID && res.NodeKey != "av:antigravity-cli:cid-agy" {
			t.Fatalf("agy node key = %q, want av key", res.NodeKey)
		}
	}

	newAgy := liveSessionByName(t, env, "fix-login")
	newShell := liveSessionByName(t, env, "agentmux-2")
	newClaude := liveSessionByName(t, env, "claude-x")

	// Old rows are restored and point at the new sessions; new rows are active.
	for _, c := range []struct {
		old  store.SessionArchive
		live tmux.Session
	}{{agy, newAgy}, {shell, newShell}, {claude, newClaude}} {
		old := archiveRow(t, st, c.old.TmuxSessionID, c.old.TmuxCreatedAt)
		if old.Status != store.ArchiveRestored || old.RestoredTmuxSessionID != c.live.ID || old.RestoredTmuxCreatedAt != c.live.CreatedAt {
			t.Fatalf("old row after restore = %+v", old)
		}
		nr := archiveRow(t, st, c.live.ID, c.live.CreatedAt)
		if nr.Status != store.ArchiveActive || nr.LaunchSource != store.LaunchSourceRestore || nr.Hidden != c.old.Hidden {
			t.Fatalf("new row = %+v", nr)
		}
	}
	if nr := archiveRow(t, st, newAgy.ID, newAgy.CreatedAt); nr.AVSessionID != "antigravity-cli:cid-agy" || nr.RawCID != "cid-agy" || nr.ProfileID != "agy" || nr.ParentAVSessionID != "antigravity-cli:parent" {
		t.Fatalf("restored agy row = %+v", nr)
	}
	if archiveRow(t, st, "$5", 1600000005).Status != store.ArchiveKilled || archiveRow(t, st, "$6", 1600000006).Status != store.ArchiveExited {
		t.Fatal("killed / exited rows were touched")
	}

	// Collapsed state follows the shell to its new identity.
	hidden, _ := st.ListHiddenSessions(ctx)
	if len(hidden) != 1 || hidden[0].TmuxSessionID != newShell.ID || hidden[0].TmuxCreatedAt != newShell.CreatedAt {
		t.Fatalf("hidden sessions = %+v", hidden)
	}

	// Workspace membership re-bound to the new tmux identities.
	got, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	members := map[string]store.WorkspaceMember{}
	for _, m := range got.Members {
		members[m.MemberKey] = m
	}
	if _, ok := members[fmt.Sprintf("tmux:%s:%d", newShell.ID, newShell.CreatedAt)]; !ok || len(members) != 2 {
		t.Fatalf("workspace members = %+v", got.Members)
	}
	if m := members["av:11111111-2222-4333-8444-555555555555"]; m.TmuxSessionID != newClaude.ID || m.TmuxCreatedAt != newClaude.CreatedAt {
		t.Fatalf("av member = %+v", m)
	}

	// The unsynced continuation of the agy child follows it.
	pend, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pend) != 1 || pend[0].TmuxSessionID != newAgy.ID || pend[0].TmuxCreatedAt != newAgy.CreatedAt {
		t.Fatalf("pending continuations = %+v", pend)
	}

	// Nothing left to restore; a repeated request restores nothing twice.
	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/session-archive/recoverable", env.token, nil)
	if json.Unmarshal(rec.Body.Bytes(), &list) != nil || len(list.Sessions) != 0 {
		t.Fatalf("recoverable after restore = %s", rec.Body.String())
	}
	calls := len(env.tmux.newCalls)
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{"ids": []int64{agy.ID}})
	if json.Unmarshal(rec.Body.Bytes(), &resp) != nil || resp.Restored != 0 || resp.Failed != 1 || len(env.tmux.newCalls) != calls {
		t.Fatalf("repeated restore = %s (new calls %d -> %d)", rec.Body.String(), calls, len(env.tmux.newCalls))
	}
}

func TestSessionArchiveRestoreSelectedAndDismiss(t *testing.T) {
	env := setupTestEnv(t)
	a := addLostArchive(t, env.st, store.SessionArchive{TmuxSessionID: "$1", TmuxCreatedAt: 1, SessionName: "keep-me", AgentType: "shell", CWD: env.dataDir})
	b := addLostArchive(t, env.st, store.SessionArchive{TmuxSessionID: "$2", TmuxCreatedAt: 2, SessionName: "drop-me", AgentType: "shell"})

	if rec := doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{}); rec.Code != http.StatusBadRequest {
		t.Fatalf("restore without ids = %d", rec.Code)
	}
	if rec := doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{"ids": []int64{a.ID}, "profiles": map[string]string{"x": "agy"}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("restore with bad profiles key = %d", rec.Code)
	}
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{"ids": []int64{a.ID}})
	var resp restoreArchiveResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &resp) != nil || resp.Restored != 1 || resp.Results[0].ID != a.ID {
		t.Fatalf("restore selected = %d %s", rec.Code, rec.Body.String())
	}
	if len(env.tmux.newCalls) != 1 || env.tmux.newCalls[0].Name != "keep-me" {
		t.Fatalf("new-session calls = %+v", env.tmux.newCalls)
	}

	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/dismiss", env.token, map[string]any{"ids": []int64{b.ID}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"dismissed":1`) {
		t.Fatalf("dismiss = %d %s", rec.Code, rec.Body.String())
	}
	if row := archiveRow(t, env.st, "$2", 2); row.Status != store.ArchiveDismissed {
		t.Fatalf("dismissed row = %+v", row)
	}
	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/session-archive?status=restored,dismissed", env.token, nil)
	var all sessionArchiveListResponse
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &all) != nil || len(all.Sessions) != 2 {
		t.Fatalf("archive list = %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeriveReviveAndKillMaintainArchive(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()

	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"parent_av_session_id": "antigravity-cli:parent-1",
		"project":              "agentmux",
		"agent_type":           "agy",
		"profile_id":           "agy",
		"launch_mode":          "direct",
		"name":                 "child-task",
		"initial_task":         "deploy prod now",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("derive = %d %s", rec.Code, rec.Body.String())
	}
	var dr deriveResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &dr)
	child := liveSessionByName(t, env, "child-task")
	row := archiveRow(t, env.st, child.ID, child.CreatedAt)
	if row.Status != store.ArchiveActive || row.LaunchSource != store.LaunchSourceDerive || row.LaunchMode != "direct" ||
		!strings.Contains(row.LaunchCommand, "deploy prod now") || row.ParentAVSessionID != "antigravity-cli:parent-1" ||
		row.ProfileID != "agy" || row.NameOrigin != "manual:child-task" || row.Project != "agentmux" {
		t.Fatalf("derived archive row = %+v", row)
	}

	// The tmux server dies before the child reported a conversation ID: the restore
	// starts the bare agent (no prompt) and keeps the pending relation to the parent.
	if ok, _ := env.st.MarkSessionArchiveEnded(ctx, row.ID, store.ArchiveLost, "tmux server not running", time.Now()); !ok {
		t.Fatal("mark lost")
	}
	env.tmux.mu.Lock()
	env.tmux.sessions = nil
	env.tmux.panes = nil
	env.tmux.mu.Unlock()
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/session-archive/restore", env.token, map[string]any{"ids": []int64{row.ID}})
	var resp restoreArchiveResponse
	if json.Unmarshal(rec.Body.Bytes(), &resp) != nil || resp.Restored != 1 || resp.Results[0].RestoreKind != archive.RestoreFreshAgent {
		t.Fatalf("restore derived = %s", rec.Body.String())
	}
	restored := liveSessionByName(t, env, "child-task")
	call := env.tmux.newCalls[len(env.tmux.newCalls)-1]
	if call.Command == "" || strings.Contains(call.Command, "deploy prod now") || strings.Contains(call.Command, "--resume") {
		t.Fatalf("fresh agent command = %q", call.Command)
	}
	pend, _ := env.st.ListPendingContinuations(ctx, "pending")
	if len(pend) != 1 || pend[0].TmuxSessionID != restored.ID || pend[0].ParentAVSessionID != "antigravity-cli:parent-1" {
		t.Fatalf("pending continuations after restore = %+v", pend)
	}

	// Revive records the conversation it resumes.
	rec = doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/revive", env.token, map[string]any{
		"av_session_id": "antigravity-cli:cid-rev",
		"agent_type":    "agy",
		"profile_id":    "agy",
		"project":       "agentmux",
		"name":          "revived",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("revive = %d %s", rec.Code, rec.Body.String())
	}
	rev := liveSessionByName(t, env, "revived")
	if row := archiveRow(t, env.st, rev.ID, rev.CreatedAt); row.LaunchSource != store.LaunchSourceRevive || row.RawCID != "cid-rev" || row.AVSessionID != "antigravity-cli:cid-rev" {
		t.Fatalf("revived archive row = %+v", row)
	}

	// Collapse / un-collapse are mirrored right away.
	if rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/"+rev.ID+"/collapse", env.token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("collapse = %d", rec.Code)
	}
	if !archiveRow(t, env.st, rev.ID, rev.CreatedAt).Hidden {
		t.Fatal("collapse not mirrored into the archive")
	}
	if rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/"+rev.ID+"/restore", env.token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("un-collapse = %d", rec.Code)
	}
	if archiveRow(t, env.st, rev.ID, rev.CreatedAt).Hidden {
		t.Fatal("un-collapse not mirrored into the archive")
	}

	// Destroyed from the UI: killed, and never offered for restore.
	if rec := doAuthReq(t, env.handler, http.MethodDelete, "/api/sessions/"+rev.ID, env.token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("kill = %d", rec.Code)
	}
	if row := archiveRow(t, env.st, rev.ID, rev.CreatedAt); row.Status != store.ArchiveKilled {
		t.Fatalf("killed row = %+v", row)
	}
	lost, _ := env.st.ListSessionArchive(ctx, store.ArchiveLost)
	if len(lost) != 0 {
		t.Fatalf("lost rows = %+v", lost)
	}
}

func TestPollerArchiveFeedsTreeRecoverableList(t *testing.T) {
	env := setupTestEnv(t)
	prober := &stubProber{probe: tmux.ServerProbe{Running: true, Sessions: []tmux.SessionIdentity{{ID: "$10", CreatedAt: 1700000010}}}}
	// Wired as in cmd/agentmux: a loss is broadcast as tree_updated, which is also what
	// tells Build that its shared result is out of date (R3-M-28).
	a := archive.New(archive.Options{Store: env.st, Prober: prober, Registry: env.srv.deps.Registry,
		OnChange: func(reason string) { env.srv.deps.StateMachine.BroadcastTreeUpdated(reason) }})
	a.SetCmdlineReader(func(int) string { return "" })
	env.srv.deps.Builder.SetArchiver(a)
	ctx := context.Background()

	if _, err := env.srv.deps.Builder.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	row := archiveRow(t, env.st, "$10", 1700000010)
	if row.Status != store.ArchiveActive || row.SessionName != "agentmux-1" || row.CCProject != "agentmux" || row.CWD != "/tmp/proj" || row.AgentType != "shell" {
		t.Fatalf("polled archive row = %+v", row)
	}

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"recoverable_sessions":[]`) {
		t.Fatalf("tree before loss = %d %s", rec.Code, rec.Body.String())
	}

	// tmux server gone: the scan sees no sessions and the probe says "not running".
	env.tmux.mu.Lock()
	env.tmux.sessions, env.tmux.panes = nil, nil
	env.tmux.mu.Unlock()
	prober.probe = tmux.ServerProbe{Running: false}
	if _, err := env.srv.deps.Builder.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if row := archiveRow(t, env.st, "$10", 1700000010); row.Status != store.ArchiveLost {
		t.Fatalf("status after server loss = %q", row.Status)
	}
	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil)
	var tr struct {
		RecoverableSessions []archive.RecoverableSession `json:"recoverable_sessions"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &tr) != nil || len(tr.RecoverableSessions) != 1 || tr.RecoverableSessions[0].TmuxSessionID != "$10" {
		t.Fatalf("tree after loss = %d %s", rec.Code, rec.Body.String())
	}
}

func TestAutoRestoreOnStartupHonoursPreference(t *testing.T) {
	env := setupTestEnv(t)
	addLostArchive(t, env.st, store.SessionArchive{TmuxSessionID: "$1", TmuxCreatedAt: 1, SessionName: "auto-one", AgentType: "shell", CWD: env.dataDir})

	env.srv.AutoRestoreOnStartup(context.Background())
	if len(env.tmux.newCalls) != 0 {
		t.Fatalf("auto-restore ran with the preference off: %+v", env.tmux.newCalls)
	}
	if _, err := env.st.UpdatePreferences(context.Background(), map[string]any{"auto_restore_sessions": true}); err != nil {
		t.Fatal(err)
	}
	env.srv.AutoRestoreOnStartup(context.Background())
	if len(env.tmux.newCalls) != 1 || env.tmux.newCalls[0].Name != "auto-one" {
		t.Fatalf("auto-restore calls = %+v", env.tmux.newCalls)
	}
	if row := archiveRow(t, env.st, "$1", 1); row.Status != store.ArchiveRestored {
		t.Fatalf("row after auto-restore = %+v", row)
	}
}
