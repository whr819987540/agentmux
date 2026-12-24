package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openArchiveTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, path
}

func mustArchiveRow(t *testing.T, st *Store, id string, created int64) SessionArchive {
	t.Helper()
	row, err := st.GetSessionArchiveByIdentity(context.Background(), id, created)
	if err != nil {
		t.Fatalf("GetSessionArchiveByIdentity(%s,%d) error = %v", id, created, err)
	}
	return row
}

func TestSessionArchiveMigrationIsIdempotentAndAddsTableToOldDB(t *testing.T) {
	st, path := openArchiveTestStore(t)
	ctx := context.Background()
	// Simulate a database created before session_archive existed.
	if _, err := st.DB().ExecContext(ctx, `DROP TABLE session_archive`); err != nil {
		t.Fatalf("drop session_archive: %v", err)
	}
	_ = st.Close()

	for i := 0; i < 2; i++ {
		st2, err := Open(path)
		if err != nil {
			t.Fatalf("re-Open() #%d error = %v", i, err)
		}
		cols, err := st2.tableColumns(ctx, "session_archive")
		if err != nil {
			t.Fatalf("tableColumns: %v", err)
		}
		for _, c := range []string{"tmux_session_id", "tmux_created_at", "launch_command", "status", "hidden", "parent_av_session_id"} {
			if !cols[c] {
				t.Fatalf("session_archive lacks column %q (cols=%v)", c, cols)
			}
		}
		_ = st2.Close()
	}
}

func TestSessionArchiveObserveInsertsAndUpdatesMutableFields(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

	obs := SessionArchive{
		TmuxSessionID: "$3", TmuxCreatedAt: 1700000003, SessionName: "proj-1", NameOrigin: "auto:proj-1",
		CCProject: "proj", Project: "proj", CWD: "/work/proj", AgentType: "agy", ProfileID: "agy2",
		AVSessionID: "antigravity-cli:cid-1", RawCID: "cid-1", LaunchCommand: "agy2 -i 'first task'",
	}
	if err := st.ObserveArchiveSession(ctx, obs, t0); err != nil {
		t.Fatalf("ObserveArchiveSession() error = %v", err)
	}
	row := mustArchiveRow(t, st, "$3", 1700000003)
	if row.Status != ArchiveActive || row.LaunchSource != LaunchSourceExternal || row.ProfileID != "agy2" || row.RawCID != "cid-1" {
		t.Fatalf("inserted row = %+v", row)
	}
	if row.FirstSeenAt != FormatArchiveTime(t0) || row.LastSeenAt != FormatArchiveTime(t0) {
		t.Fatalf("seen timestamps = %q/%q, want %q", row.FirstSeenAt, row.LastSeenAt, FormatArchiveTime(t0))
	}

	// Rename, cwd change, collapse; transient detection miss (no conversation ID);
	// a different reference command must not replace the recorded one.
	t1 := t0.Add(time.Minute)
	upd := obs
	upd.SessionName, upd.NameOrigin, upd.CWD, upd.Hidden = "renamed", "manual:renamed", "/work/proj/sub", true
	upd.AVSessionID, upd.RawCID, upd.ProfileID = "", "", ""
	upd.LaunchCommand = "zsh"
	if err := st.ObserveArchiveSession(ctx, upd, t1); err != nil {
		t.Fatal(err)
	}
	row = mustArchiveRow(t, st, "$3", 1700000003)
	if row.SessionName != "renamed" || row.NameOrigin != "manual:renamed" || row.CWD != "/work/proj/sub" || !row.Hidden {
		t.Fatalf("mutable fields not refreshed: %+v", row)
	}
	if row.AVSessionID != "antigravity-cli:cid-1" || row.RawCID != "cid-1" || row.ProfileID != "agy2" {
		t.Fatalf("transient miss cleared the conversation: %+v", row)
	}
	if row.LaunchCommand != "agy2 -i 'first task'" {
		t.Fatalf("launch command overwritten: %q", row.LaunchCommand)
	}
	if row.FirstSeenAt != FormatArchiveTime(t0) || row.LastSeenAt != FormatArchiveTime(t1) {
		t.Fatalf("seen timestamps after update = %q/%q", row.FirstSeenAt, row.LastSeenAt)
	}

	// A conversation detected later replaces the recorded one.
	upd.AVSessionID, upd.RawCID = "antigravity-cli:cid-2", "cid-2"
	if err := st.ObserveArchiveSession(ctx, upd, t1); err != nil {
		t.Fatal(err)
	}
	if row = mustArchiveRow(t, st, "$3", 1700000003); row.RawCID != "cid-2" {
		t.Fatalf("later detected conversation not recorded: %+v", row)
	}

	// Switching to the other agent kind drops the old account and conversation.
	upd.AgentType, upd.AVSessionID, upd.RawCID = "claude", "", ""
	if err := st.ObserveArchiveSession(ctx, upd, t1); err != nil {
		t.Fatal(err)
	}
	if row = mustArchiveRow(t, st, "$3", 1700000003); row.AgentType != "claude" || row.RawCID != "" || row.AVSessionID != "" || row.ProfileID != "" {
		t.Fatalf("agent switch kept the stale conversation: %+v", row)
	}
}

func TestSessionArchiveRecordLaunchMergesWithPollerRow(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	now := time.Now()

	// The poller saw the brand-new session (wrapper shell) before the handler recorded it.
	if err := st.ObserveArchiveSession(ctx, SessionArchive{
		TmuxSessionID: "$5", TmuxCreatedAt: 1700000005, SessionName: "proj-2", AgentType: "shell",
		LaunchCommand: "sh -lc wrapper",
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordSessionLaunch(ctx, SessionArchive{
		TmuxSessionID: "$5", TmuxCreatedAt: 1700000005, SessionName: "proj-2", NameOrigin: "auto:proj-2",
		CCProject: "proj", Project: "proj", CWD: "/work/proj", AgentType: "agy", ProfileID: "agy",
		AVSessionID: "antigravity-cli:abc", RawCID: "abc",
		LaunchCommand: "sh -lc 'agy -i task'", LaunchMode: "direct", LaunchSource: LaunchSourceDerive,
		ParentAVSessionID: "antigravity-cli:parent",
	}, now); err != nil {
		t.Fatalf("RecordSessionLaunch() error = %v", err)
	}
	row := mustArchiveRow(t, st, "$5", 1700000005)
	if row.LaunchCommand != "sh -lc 'agy -i task'" || row.LaunchSource != LaunchSourceDerive || row.LaunchMode != "direct" {
		t.Fatalf("launch details not merged: %+v", row)
	}
	if row.AgentType != "agy" || row.RawCID != "abc" || row.ParentAVSessionID != "antigravity-cli:parent" || row.CWD != "/work/proj" {
		t.Fatalf("launch-time fields not merged: %+v", row)
	}

	// Later polls during agent start-up (wrapper shell, agent without its ID yet)
	// keep the conversation recorded at launch.
	for _, agent := range []string{"shell", "agy"} {
		if err := st.ObserveArchiveSession(ctx, SessionArchive{
			TmuxSessionID: "$5", TmuxCreatedAt: 1700000005, SessionName: "proj-2", NameOrigin: "auto:proj-2", AgentType: agent,
		}, now); err != nil {
			t.Fatal(err)
		}
		if row = mustArchiveRow(t, st, "$5", 1700000005); row.RawCID != "abc" || row.LaunchSource != LaunchSourceDerive {
			t.Fatalf("poll (%s) lost launch data: %+v", agent, row)
		}
	}
}

func TestSessionArchiveEndStates(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"$1", "$2", "$3", "$4"} {
		if err := st.ObserveArchiveSession(ctx, SessionArchive{TmuxSessionID: id, TmuxCreatedAt: int64(100 + i), AgentType: "shell"}, now); err != nil {
			t.Fatal(err)
		}
	}
	r1 := mustArchiveRow(t, st, "$1", 100)
	r2 := mustArchiveRow(t, st, "$2", 101)

	if ok, err := st.MarkSessionArchiveEnded(ctx, r1.ID, ArchiveLost, "tmux server not running", now); err != nil || !ok {
		t.Fatalf("mark lost = %v, %v", ok, err)
	}
	if ok, err := st.MarkSessionArchiveEnded(ctx, r2.ID, ArchiveExited, "tmux session ended", now); err != nil || !ok {
		t.Fatalf("mark exited = %v, %v", ok, err)
	}
	// Compare-and-set: an ended row is not re-ended.
	if ok, _ := st.MarkSessionArchiveEnded(ctx, r1.ID, ArchiveExited, "x", now); ok {
		t.Fatal("ended row was re-classified")
	}
	if _, err := st.MarkSessionArchiveEnded(ctx, r1.ID, ArchiveKilled, "x", now); err == nil {
		t.Fatal("MarkSessionArchiveEnded accepted status killed")
	}

	// A stale poll that still lists the exited session must not resurrect it ...
	if err := st.ObserveArchiveSession(ctx, SessionArchive{TmuxSessionID: "$2", TmuxCreatedAt: 101, AgentType: "shell"}, now); err != nil {
		t.Fatal(err)
	}
	if row := mustArchiveRow(t, st, "$2", 101); row.Status != ArchiveExited {
		t.Fatalf("exited row resurrected: %+v", row)
	}
	// ... but a lost session seen alive again (socket re-created) is active again.
	if err := st.ObserveArchiveSession(ctx, SessionArchive{TmuxSessionID: "$1", TmuxCreatedAt: 100, AgentType: "shell"}, now); err != nil {
		t.Fatal(err)
	}
	if row := mustArchiveRow(t, st, "$1", 100); row.Status != ArchiveActive || row.EndedAt != "" {
		t.Fatalf("lost row seen alive not reactivated: %+v", row)
	}

	// Killed overrides lost / exited when the generation is known ...
	if ok, err := st.MarkSessionArchiveKilled(ctx, "$2", 101, now); err != nil || !ok {
		t.Fatalf("kill exited row = %v, %v", ok, err)
	}
	// ... and without a creation time only touches the active row of that tmux ID.
	if _, err := st.MarkSessionArchiveEnded(ctx, mustArchiveRow(t, st, "$3", 102).ID, ArchiveLost, "gone", now); err != nil {
		t.Fatal(err)
	}
	if ok, _ := st.MarkSessionArchiveKilled(ctx, "$3", 0, now); ok {
		t.Fatal("kill without creation time hit a lost row")
	}
	if ok, _ := st.MarkSessionArchiveKilled(ctx, "$4", 0, now); !ok {
		t.Fatal("kill without creation time missed the active row")
	}
	if err := st.ObserveArchiveSession(ctx, SessionArchive{TmuxSessionID: "$4", TmuxCreatedAt: 103, AgentType: "shell"}, now); err != nil {
		t.Fatal(err)
	}
	if row := mustArchiveRow(t, st, "$4", 103); row.Status != ArchiveKilled {
		t.Fatalf("killed row resurrected by a stale poll: %+v", row)
	}

	lost, err := st.ListSessionArchive(ctx, ArchiveLost)
	if err != nil {
		t.Fatal(err)
	}
	if len(lost) != 1 || lost[0].TmuxSessionID != "$3" {
		t.Fatalf("lost rows = %+v, want only $3", lost)
	}

	// Restore / dismiss only apply to lost rows.
	if ok, _ := st.MarkSessionArchiveRestored(ctx, mustArchiveRow(t, st, "$4", 103).ID, "$9", 900, now); ok {
		t.Fatal("killed row marked restored")
	}
	if n, _ := st.DismissSessionArchive(ctx, []int64{lost[0].ID, mustArchiveRow(t, st, "$1", 100).ID}, now); n != 1 {
		t.Fatalf("dismissed %d rows, want 1", n)
	}
	if row := mustArchiveRow(t, st, "$3", 102); row.Status != ArchiveDismissed {
		t.Fatalf("row not dismissed: %+v", row)
	}
}

func TestSessionArchivePruneKeepsActiveAndRecentRows(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	old := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for i, id := range []string{"$1", "$2", "$3"} {
		if err := st.ObserveArchiveSession(ctx, SessionArchive{TmuxSessionID: id, TmuxCreatedAt: int64(i + 1), AgentType: "shell"}, old); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.MarkSessionArchiveEnded(ctx, mustArchiveRow(t, st, "$1", 1).ID, ArchiveExited, "", old); err != nil {
		t.Fatal(err)
	}
	if _, err := st.MarkSessionArchiveEnded(ctx, mustArchiveRow(t, st, "$2", 2).ID, ArchiveLost, "", recent); err != nil {
		t.Fatal(err)
	}
	n, err := st.PruneSessionArchive(ctx, time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC))
	if err != nil || n != 1 {
		t.Fatalf("PruneSessionArchive() = %d, %v; want 1", n, err)
	}
	rows, _ := st.ListSessionArchive(ctx)
	if len(rows) != 2 || rows[0].TmuxSessionID != "$2" || rows[1].TmuxSessionID != "$3" {
		t.Fatalf("rows after prune = %+v", rows)
	}
}

func TestRebindWorkspaceMembersAndMovePendingContinuation(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	ws, err := st.CreateWorkspace(ctx, Workspace{Name: "W", Members: []WorkspaceMember{
		{MemberKey: "tmux:$7:700", TmuxSessionID: "$7", TmuxCreatedAt: 700},
		{MemberKey: "av:antigravity-cli:cid", AVSessionID: "antigravity-cli:cid", TmuxSessionID: "$8", TmuxCreatedAt: 800},
		{MemberKey: "tmux:$7:111", TmuxSessionID: "$7", TmuxCreatedAt: 111}, // other generation of $7
	}})
	if err != nil {
		t.Fatal(err)
	}
	from := TmuxIdentity{TmuxSessionID: "$7", TmuxCreatedAt: 700}
	to := TmuxIdentity{TmuxSessionID: "$1", TmuxCreatedAt: 1000}
	if n, err := st.RebindWorkspaceMembers(ctx, from, to); err != nil || n != 1 {
		t.Fatalf("RebindWorkspaceMembers() = %d, %v; want 1", n, err)
	}
	if n, err := st.RebindWorkspaceMembers(ctx, TmuxIdentity{TmuxSessionID: "$8", TmuxCreatedAt: 800}, TmuxIdentity{TmuxSessionID: "$2", TmuxCreatedAt: 1001}); err != nil || n != 1 {
		t.Fatalf("RebindWorkspaceMembers(av) = %d, %v; want 1", n, err)
	}
	got, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]WorkspaceMember{}
	for _, m := range got.Members {
		keys[m.MemberKey] = m
	}
	if m, ok := keys["tmux:$1:1000"]; !ok || m.TmuxSessionID != "$1" || m.TmuxCreatedAt != 1000 {
		t.Fatalf("tmux-keyed member not rebound: %+v", got.Members)
	}
	if m, ok := keys["av:antigravity-cli:cid"]; !ok || m.TmuxSessionID != "$2" || m.TmuxCreatedAt != 1001 {
		t.Fatalf("av-keyed member lost its key or identity: %+v", got.Members)
	}
	if _, ok := keys["tmux:$7:111"]; !ok || len(got.Members) != 3 {
		t.Fatalf("other generation touched: %+v", got.Members)
	}

	// Pending continuation of the lost child follows it; a row of another server
	// generation that used the new tmux ID is a different session and stays (R3-M-04).
	if _, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
		TmuxSessionID: "$7", TmuxSessionName: "child", TmuxCreatedAt: 700, AgentType: "agy",
		ChildAVSessionID: "antigravity-cli:child", ParentAVSessionID: "antigravity-cli:parent",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "stale", TmuxCreatedAt: 5, AgentType: "agy", ParentAVSessionID: "antigravity-cli:x",
	}); err != nil {
		t.Fatal(err)
	}
	moved, err := st.MovePendingContinuation(ctx, from, to, "child", "antigravity-cli:child")
	if err != nil || !moved {
		t.Fatalf("MovePendingContinuation() = %v, %v", moved, err)
	}
	rows := pendingByIdentity(t, st)
	if m := rows[to]; len(rows) != 2 || m.ParentAVSessionID != "antigravity-cli:parent" || m.Status != "pending" ||
		rows[TmuxIdentity{TmuxSessionID: "$1", TmuxCreatedAt: 5}].ParentAVSessionID != "antigravity-cli:x" {
		t.Fatalf("pending continuations after move = %+v", rows)
	}
	if moved, _ := st.MovePendingContinuation(ctx, from, to, "child", "antigravity-cli:child"); moved {
		t.Fatal("second move found a row")
	}
}

func TestAutoRestoreSessionsPreference(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	prefs, err := st.GetPreferences(ctx)
	if err != nil || prefs.AutoRestoreSessions {
		t.Fatalf("default auto_restore_sessions = %v (err %v), want false", prefs.AutoRestoreSessions, err)
	}
	if _, err := st.UpdatePreferences(ctx, map[string]any{"auto_restore_sessions": true}); err != nil {
		t.Fatal(err)
	}
	if prefs, _ = st.GetPreferences(ctx); !prefs.AutoRestoreSessions {
		t.Fatal("auto_restore_sessions not persisted")
	}
	if _, err := st.UpdatePreferences(ctx, map[string]any{"auto_restore_sessions": "yes"}); err == nil || !strings.Contains(err.Error(), "auto_restore_sessions") {
		t.Fatalf("invalid auto_restore_sessions accepted: %v", err)
	}
}

func archiveSeq(t *testing.T, st *Store) int64 {
	t.Helper()
	var seq int64
	if err := st.DB().QueryRow(`SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'session_archive'), 0)`).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	return seq
}

// R3-H-05: refreshing a known active row is an in-place UPDATE (no AUTOINCREMENT
// value consumed, status untouched); last_seen_at-only refreshes leave updated_at
// alone; a lost row seen alive again is still re-activated.
func TestRecordArchiveObservationsUpdatesKnownRowsInPlace(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	a := SessionArchive{TmuxSessionID: "$1", TmuxCreatedAt: 100, SessionName: "one", AgentType: "claude", CWD: "/w"}
	b := SessionArchive{TmuxSessionID: "$2", TmuxCreatedAt: 200, SessionName: "two", AgentType: "shell"}
	if err := st.RecordArchiveObservations(ctx, []SessionArchive{a, b}, nil, t0); err != nil {
		t.Fatal(err)
	}
	seq := archiveSeq(t, st)

	a.SessionName = "renamed"
	t1 := t0.Add(time.Minute)
	if err := st.RecordArchiveObservations(ctx, []SessionArchive{a}, []TmuxIdentity{b.Identity()}, t1); err != nil {
		t.Fatal(err)
	}
	if got := archiveSeq(t, st); got != seq {
		t.Fatalf("AUTOINCREMENT counter %d -> %d on an update of known rows", seq, got)
	}
	ra, rb := mustArchiveRow(t, st, "$1", 100), mustArchiveRow(t, st, "$2", 200)
	if ra.SessionName != "renamed" || ra.Status != ArchiveActive || ra.LastSeenAt != FormatArchiveTime(t1) || ra.UpdatedAt != FormatArchiveTime(t1) {
		t.Fatalf("updated row = %+v", ra)
	}
	if rb.LastSeenAt != FormatArchiveTime(t1) || rb.UpdatedAt != FormatArchiveTime(t0) {
		t.Fatalf("touched row = %+v, want only last_seen_at moved", rb)
	}

	// Ended rows: last_seen_at takes the last sighting, never moves backwards.
	changed, err := st.MarkSessionArchivesEnded(ctx, []ArchiveEnd{
		{ID: ra.ID, Status: ArchiveLost, Reason: "gone", LastSeen: t1.Add(time.Minute)},
		{ID: rb.ID, Status: ArchiveExited, Reason: "ended", LastSeen: t0},
	}, t1.Add(2*time.Minute))
	if err != nil || len(changed) != 2 {
		t.Fatalf("MarkSessionArchivesEnded = %v, %v", changed, err)
	}
	if got := mustArchiveRow(t, st, "$1", 100).LastSeenAt; got != FormatArchiveTime(t1.Add(time.Minute)) {
		t.Fatalf("lost row last_seen_at = %q", got)
	}
	if got := mustArchiveRow(t, st, "$2", 200).LastSeenAt; got != FormatArchiveTime(t1) {
		t.Fatalf("exited row last_seen_at = %q, must not move backwards", got)
	}
	if _, err := st.MarkSessionArchivesEnded(ctx, []ArchiveEnd{{ID: ra.ID, Status: ArchiveKilled}}, t1); err == nil {
		t.Fatal("MarkSessionArchivesEnded accepted status killed")
	}

	// The lost row is seen alive again: active, and its exited neighbour stays ended.
	if err := st.RecordArchiveObservations(ctx, []SessionArchive{a, b}, nil, t1.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := mustArchiveRow(t, st, "$1", 100); got.Status != ArchiveActive || got.EndedAt != "" {
		t.Fatalf("lost row seen alive = %+v", got)
	}
	if got := mustArchiveRow(t, st, "$2", 200).Status; got != ArchiveExited {
		t.Fatalf("exited row status = %q", got)
	}
}
