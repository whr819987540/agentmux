package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestStoreMigrationsAndPragmas(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer st.Close()

	var jm string
	if err := st.DB().QueryRow(`PRAGMA journal_mode`).Scan(&jm); err != nil {
		t.Fatalf("PRAGMA journal_mode error = %v", err)
	}
	if jm != "wal" {
		t.Errorf("journal_mode = %q, want wal", jm)
	}

	var bt int
	if err := st.DB().QueryRow(`PRAGMA busy_timeout`).Scan(&bt); err != nil {
		t.Fatalf("PRAGMA busy_timeout error = %v", err)
	}
	if bt != 5000 {
		t.Errorf("busy_timeout = %d, want 5000", bt)
	}

	// R3-M-22: commits must not fsync (synchronous NORMAL = 1 under WAL) and the
	// WAL is truncated after checkpoints.
	var syncMode int
	if err := st.DB().QueryRow(`PRAGMA synchronous`).Scan(&syncMode); err != nil {
		t.Fatalf("PRAGMA synchronous error = %v", err)
	}
	if syncMode != 1 {
		t.Errorf("synchronous = %d, want 1 (NORMAL)", syncMode)
	}
	var jsl int64
	if err := st.DB().QueryRow(`PRAGMA journal_size_limit`).Scan(&jsl); err != nil {
		t.Fatalf("PRAGMA journal_size_limit error = %v", err)
	}
	if jsl != 1<<20 {
		t.Errorf("journal_size_limit = %d, want %d", jsl, 1<<20)
	}
}

func TestPendingContinuationsCRUD(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	id, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
		TmuxSessionID:     "$117",
		TmuxSessionName:   "autodl-tmp-11",
		TmuxCreatedAt:     1796960006,
		AgentType:         "agy",
		ProfileID:         "agy2",
		ParentAVSessionID: "antigravity-cli:parent-uuid",
	})
	if err != nil {
		t.Fatalf("UpsertPendingContinuation error = %v", err)
	}
	if id <= 0 {
		t.Fatalf("expected positive id, got %d", id)
	}

	rows, err := st.ListPendingContinuations(ctx, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ProfileID != "agy2" || rows[0].Status != "pending" {
		t.Fatalf("unexpected rows: %+v", rows)
	}

	if err := st.UpdatePendingContinuationChild(ctx, id, "child-uuid", "antigravity-cli:child-uuid"); err != nil {
		t.Fatal(err)
	}
	// Compare-and-set: a stale child/parent pair must not mark the row synced (R2-L-13).
	if ok, err := st.MarkPendingContinuationSynced(ctx, id, "antigravity-cli:stale-child", "antigravity-cli:parent-uuid"); err != nil || ok {
		t.Fatalf("MarkPendingContinuationSynced(stale child) = %v, %v; want false, nil", ok, err)
	}
	if ok, err := st.MarkPendingContinuationSynced(ctx, id, "antigravity-cli:child-uuid", "antigravity-cli:other-parent"); err != nil || ok {
		t.Fatalf("MarkPendingContinuationSynced(stale parent) = %v, %v; want false, nil", ok, err)
	}
	if ok, err := st.MarkPendingContinuationSynced(ctx, id, "antigravity-cli:child-uuid", "antigravity-cli:parent-uuid"); err != nil || !ok {
		t.Fatalf("MarkPendingContinuationSynced(current pair) = %v, %v; want true, nil", ok, err)
	}
	// Already synced: a repeated mark is a no-op.
	if ok, err := st.MarkPendingContinuationSynced(ctx, id, "antigravity-cli:child-uuid", "antigravity-cli:parent-uuid"); err != nil || ok {
		t.Fatalf("MarkPendingContinuationSynced(already synced) = %v, %v; want false, nil", ok, err)
	}

	pendingOnly, err := st.ListPendingContinuations(ctx, "pending")
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingOnly) != 0 {
		t.Fatalf("expected 0 pending after sync, got %d", len(pendingOnly))
	}

	synced, err := st.ListPendingContinuations(ctx, "synced")
	if err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0].ChildAVSessionID != "antigravity-cli:child-uuid" || synced[0].SyncedAt == "" {
		t.Fatalf("unexpected synced row: %+v", synced)
	}

	// Mark failed test
	id2, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
		TmuxSessionID:     "$118",
		TmuxSessionName:   "autodl-tmp-12",
		TmuxCreatedAt:     1796960100,
		AgentType:         "agy",
		ProfileID:         "agy",
		ParentAVSessionID: "antigravity-cli:p2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, id2, "400 cycle detected"); err != nil {
		t.Fatal(err)
	}
	failed, err := st.ListPendingContinuations(ctx, "failed")
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].ErrorMessage != "400 cycle detected" {
		t.Fatalf("unexpected failed rows: %+v", failed)
	}
}

func TestHiddenSessionsKeyedAndGC(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if err := st.HideSession(ctx, HiddenSession{
		TmuxSessionID:   "$10",
		TmuxCreatedAt:   1000,
		TmuxSessionName: "proj-1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.HideSession(ctx, HiddenSession{
		TmuxSessionID:   "$11",
		TmuxCreatedAt:   2000,
		TmuxSessionName: "proj-2",
	}); err != nil {
		t.Fatal(err)
	}

	// Only $11 at created_at=2000 is still alive; $10 was recycled or closed
	deleted, err := st.GCStaleHiddenSessions(ctx, []TmuxIdentity{
		{TmuxSessionID: "$10", TmuxCreatedAt: 9999}, // different created_at -> stale!
		{TmuxSessionID: "$11", TmuxCreatedAt: 2000},
	})
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Errorf("deleted = %d, want 1", deleted)
	}

	hidden, err := st.ListHiddenSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hidden) != 1 || hidden[0].TmuxSessionID != "$11" {
		t.Fatalf("unexpected hidden sessions after GC: %+v", hidden)
	}

	if err := st.UnhideSession(ctx, "$11"); err != nil {
		t.Fatal(err)
	}
	hidden, _ = st.ListHiddenSessions(ctx)
	if len(hidden) != 0 {
		t.Fatalf("expected empty hidden sessions after unhide, got %+v", hidden)
	}
}

func TestRuntimeStatesAndPreferences(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	err = st.UpsertRuntimeState(ctx, RuntimeState{
		SessionKey:    "av:antigravity-cli:abc",
		AVSessionID:   "antigravity-cli:abc",
		TmuxSessionID: "$5",
		AgentType:     "agy",
		ProfileID:     "agy3",
		State:         "waiting_input",
		Detail:        "Allow bash?",
		UnreadDone:    false,
	})
	if err != nil {
		t.Fatal(err)
	}

	states, err := st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[0].State != "waiting_input" || states[0].Detail != "Allow bash?" {
		t.Fatalf("unexpected states: %+v", states)
	}

	// Upserting a new session_key for the same tmux_session_id replaces the old row cleanly.
	err = st.UpsertRuntimeState(ctx, RuntimeState{
		SessionKey:    "av:antigravity-cli:def",
		AVSessionID:   "antigravity-cli:def",
		TmuxSessionID: "$5",
		AgentType:     "agy",
		ProfileID:     "agy3",
		State:         "idle",
		Detail:        "",
		UnreadDone:    false,
	})
	if err != nil {
		t.Fatal(err)
	}
	states, err = st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || states[0].SessionKey != "av:antigravity-cli:def" || states[0].State != "idle" {
		t.Fatalf("expected single deduped state for $5, got %+v", states)
	}

	if err := st.DeleteRuntimeStateByTmux(ctx, "$5"); err != nil {
		t.Fatal(err)
	}
	states, err = st.ListRuntimeStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 0 {
		t.Fatalf("expected empty states after DeleteRuntimeStateByTmux, got %+v", states)
	}

	// Preferences defaults & partial update clamping
	prefs, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if prefs.LaunchMode != "direct" || prefs.FontSize != 14 || !prefs.InjectParentContext || prefs.TerminalTheme != "almond" || prefs.SelectedRowStyle != "solid" || !prefs.TypeFilterWholeTree {
		t.Fatalf("unexpected default prefs: %+v", prefs)
	}

	updated, err := st.UpdatePreferences(ctx, map[string]any{
		"launch_mode":            "shell",
		"font_size":              99,
		"theme":                  "light",
		"terminal_theme":         "follow",
		"selected_row_style":     "card",
		"type_filter_whole_tree": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.LaunchMode != "shell" || updated.FontSize != 24 || updated.Theme != "light" || updated.TerminalTheme != "follow" || updated.SelectedRowStyle != "card" || updated.TypeFilterWholeTree {
		t.Fatalf("unexpected updated prefs: %+v", updated)
	}
	reloaded, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.TypeFilterWholeTree {
		t.Fatalf("expected persisted type_filter_whole_tree=false, got true")
	}
	if reloaded.SelectedRowStyle != "card" {
		t.Fatalf("expected persisted selected_row_style=card, got %q", reloaded.SelectedRowStyle)
	}
	if updatedSolid, err := st.UpdatePreferences(ctx, map[string]any{"selected_row_style": "solid"}); err != nil || updatedSolid.SelectedRowStyle != "solid" {
		t.Fatalf("expected selected_row_style=solid, got %+v (err=%v)", updatedSolid, err)
	}
	if _, err := st.UpdatePreferences(ctx, map[string]any{"selected_row_style": "outline"}); err == nil {
		t.Errorf("expected error for invalid selected_row_style")
	}
	if updatedTrue, err := st.UpdatePreferences(ctx, map[string]any{"type_filter_whole_tree": true}); err != nil || !updatedTrue.TypeFilterWholeTree {
		t.Fatalf("expected type_filter_whole_tree=true, got %+v (err=%v)", updatedTrue, err)
	}
	if _, err := st.UpdatePreferences(ctx, map[string]any{"type_filter_whole_tree": "yes"}); err == nil {
		t.Errorf("expected error for invalid type_filter_whole_tree")
	}

	// upload_max_mb: default 100 MiB, clamped to [1, 4096], persisted, rejects non-integers.
	if prefs.UploadMaxMB != DefaultUploadMaxMB || DefaultUploadMaxMB != 100 {
		t.Fatalf("default upload_max_mb = %d, want 100", prefs.UploadMaxMB)
	}
	for _, tc := range []struct {
		in   any
		want int
	}{
		{250, 250},
		{0, MinUploadMaxMB},
		{-5, MinUploadMaxMB},
		{1_000_000, MaxUploadMaxMB},
	} {
		got, err := st.UpdatePreferences(ctx, map[string]any{"upload_max_mb": tc.in})
		if err != nil || got.UploadMaxMB != tc.want {
			t.Fatalf("upload_max_mb %v -> %d (err=%v), want %d", tc.in, got.UploadMaxMB, err, tc.want)
		}
	}
	if _, err := st.UpdatePreferences(ctx, map[string]any{"upload_max_mb": 64}); err != nil {
		t.Fatal(err)
	}
	if reloaded, err := st.GetPreferences(ctx); err != nil || reloaded.UploadMaxMB != 64 {
		t.Fatalf("expected persisted upload_max_mb=64, got %d (err=%v)", reloaded.UploadMaxMB, err)
	}
	for _, bad := range []any{"100", 1.5, nil, true} {
		if _, err := st.UpdatePreferences(ctx, map[string]any{"upload_max_mb": bad}); err == nil {
			t.Errorf("expected error for invalid upload_max_mb %#v", bad)
		}
	}

	if _, err := st.UpdatePreferences(ctx, map[string]any{"launch_mode": "invalid"}); err == nil {
		t.Errorf("expected error for invalid launch_mode")
	}
	if _, err := st.UpdatePreferences(ctx, map[string]any{"terminal_theme": "neon"}); err == nil {
		t.Errorf("expected error for invalid terminal_theme")
	}
	// show_project_tags moved to the Web UI (remembered per workspace): no longer a server preference.
	if _, err := st.UpdatePreferences(ctx, map[string]any{"show_project_tags": false}); err == nil {
		t.Errorf("expected error for retired show_project_tags")
	}
}

func TestPreferencesShortcutsPersistenceAndValidation(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	prefs, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantDefaults := DefaultShortcuts()
	for action, want := range wantDefaults {
		if got := prefs.Shortcuts[action]; got != want {
			t.Errorf("default shortcut[%q] = %q, want %q", action, got, want)
		}
	}

	// Update with normalization (ctrl+shift+b -> Ctrl+Shift+B, ctrl+shift+= -> Ctrl++, "" -> unbound)
	updated, err := st.UpdatePreferences(ctx, map[string]any{
		"shortcuts": map[string]string{
			"toggle_sidebar":       "ctrl+shift+b",
			"toggle_project_tags":  "ctrl+shift+p",
			"font_zoom_in":         "ctrl+shift+=",
			"new_project_terminal": "",
		},
	})
	if err != nil {
		t.Fatalf("UpdatePreferences shortcuts error = %v", err)
	}
	if updated.Shortcuts["toggle_sidebar"] != "Ctrl+Shift+B" {
		t.Errorf("toggle_sidebar = %q, want Ctrl+Shift+B", updated.Shortcuts["toggle_sidebar"])
	}
	if updated.Shortcuts["toggle_project_tags"] != "Ctrl+Shift+P" {
		t.Errorf("toggle_project_tags = %q, want Ctrl+Shift+P", updated.Shortcuts["toggle_project_tags"])
	}
	if updated.Shortcuts["font_zoom_in"] != "Ctrl++" {
		t.Errorf("font_zoom_in = %q, want Ctrl++", updated.Shortcuts["font_zoom_in"])
	}
	if updated.Shortcuts["new_project_terminal"] != "" {
		t.Errorf("new_project_terminal = %q, want empty", updated.Shortcuts["new_project_terminal"])
	}
	// Unmodified actions retain defaults
	if updated.Shortcuts["nav_back"] != "Ctrl+Shift+ArrowLeft" {
		t.Errorf("nav_back = %q, want Ctrl+Shift+ArrowLeft", updated.Shortcuts["nav_back"])
	}

	// Re-read from DB to confirm persistence
	reloaded, err := st.GetPreferences(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Shortcuts["toggle_sidebar"] != "Ctrl+Shift+B" || reloaded.Shortcuts["new_project_terminal"] != "" {
		t.Fatalf("reloaded shortcuts mismatch: %+v", reloaded.Shortcuts)
	}

	// Duplicate shortcut rejection
	if _, err := st.UpdatePreferences(ctx, map[string]any{
		"shortcuts": map[string]string{
			"nav_back":    "Alt+J",
			"nav_forward": "alt+j",
		},
	}); err == nil {
		t.Errorf("expected error for duplicate shortcut bindings")
	}

	// Duplicate against existing stored shortcut
	if _, err := st.UpdatePreferences(ctx, map[string]any{
		"shortcuts": map[string]string{
			"jump_urgent": "Ctrl+Shift+B",
		},
	}); err == nil {
		t.Errorf("expected error for shortcut conflicting with existing toggle_sidebar")
	}

	// Invalid key without modifier
	if _, err := st.UpdatePreferences(ctx, map[string]any{
		"shortcuts": map[string]string{
			"toggle_sidebar": "b",
		},
	}); err == nil {
		t.Errorf("expected error for unmodified letter shortcut")
	}

	// Function key without modifier is allowed
	fnUpdated, err := st.UpdatePreferences(ctx, map[string]any{
		"shortcuts": map[string]string{
			"toggle_sidebar": "f2",
		},
	})
	if err != nil {
		t.Fatalf("expected F2 without modifier to be accepted, got %v", err)
	}
	if fnUpdated.Shortcuts["toggle_sidebar"] != "F2" {
		t.Errorf("toggle_sidebar = %q, want F2", fnUpdated.Shortcuts["toggle_sidebar"])
	}

	// Unknown action ID rejected
	if _, err := st.UpdatePreferences(ctx, map[string]any{
		"shortcuts": map[string]string{
			"unknown_action": "Ctrl+K",
		},
	}); err == nil {
		t.Errorf("expected error for unknown shortcut action")
	}
}

func TestPendingContinuationsChildDetectedAtAndMigration(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Without initial child CID, child_detected_at starts empty.
	id, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
		TmuxSessionID:     "$200",
		TmuxSessionName:   "proj-1",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListPendingContinuations(ctx, "pending")
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListPendingContinuations = %+v, err = %v", rows, err)
	}
	if rows[0].ChildDetectedAt != "" {
		t.Fatalf("expected empty ChildDetectedAt before CID detection, got %q", rows[0].ChildDetectedAt)
	}

	// First detection sets child_detected_at.
	t1 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if err := st.UpdatePendingContinuationChildAt(ctx, id, "cid-1", "antigravity-cli:cid-1", t1); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ListPendingContinuations(ctx, "pending")
	if rows[0].ChildDetectedAt != t1.Format(time.RFC3339Nano) {
		t.Fatalf("ChildDetectedAt = %q, want %q", rows[0].ChildDetectedAt, t1.Format(time.RFC3339Nano))
	}

	// Re-calling with the same CID preserves the original detection timestamp.
	tSame := t1.Add(3 * time.Minute)
	if err := st.UpdatePendingContinuationChildAt(ctx, id, "cid-1", "antigravity-cli:cid-1", tSame); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ListPendingContinuations(ctx, "pending")
	if rows[0].ChildDetectedAt != t1.Format(time.RFC3339Nano) {
		t.Fatalf("expected ChildDetectedAt unchanged on same CID, got %q", rows[0].ChildDetectedAt)
	}

	// Switching to a different CID resets child_detected_at.
	t2 := t1.Add(8 * time.Minute)
	if err := st.UpdatePendingContinuationChildAt(ctx, id, "cid-2", "antigravity-cli:cid-2", t2); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ListPendingContinuations(ctx, "pending")
	if rows[0].ChildAVSessionID != "antigravity-cli:cid-2" || rows[0].ChildDetectedAt != t2.Format(time.RFC3339Nano) {
		t.Fatalf("unexpected row after CID switch: %+v", rows[0])
	}

	// Upserting with a pre-populated ChildAVSessionID auto-populates child_detected_at.
	if _, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
		TmuxSessionID:     "$201",
		TmuxSessionName:   "proj-2",
		TmuxCreatedAt:     1001,
		AgentType:         "agy",
		ChildCID:          "cid-preset",
		ChildAVSessionID:  "antigravity-cli:cid-preset",
		ParentAVSessionID: "antigravity-cli:parent",
	}); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.ListPendingContinuations(ctx, "pending")
	if len(rows) != 2 || rows[1].ChildDetectedAt == "" {
		t.Fatalf("expected non-empty ChildDetectedAt for pre-populated child, got %+v", rows)
	}

	// Legacy DB migration: table without child_detected_at column gets altered and backfilled.
	legacyPath := filepath.Join(t.TempDir(), "legacy.db")
	rawDB, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.ExecContext(ctx, `
CREATE TABLE pending_continuations (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    tmux_session_id       TEXT NOT NULL UNIQUE,
    tmux_session_name     TEXT NOT NULL,
    tmux_created_at       INTEGER NOT NULL,
    agent_type            TEXT NOT NULL,
    profile_id            TEXT NOT NULL DEFAULT '',
    child_cid             TEXT NOT NULL DEFAULT '',
    child_av_session_id   TEXT NOT NULL DEFAULT '',
    parent_av_session_id  TEXT NOT NULL,
    status                TEXT NOT NULL DEFAULT 'pending',
    error_message         TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL,
    updated_at            TEXT NOT NULL,
    synced_at             TEXT
);
INSERT INTO pending_continuations
    (tmux_session_id, tmux_session_name, tmux_created_at, agent_type, child_cid, child_av_session_id, parent_av_session_id, status, created_at, updated_at)
VALUES
    ('$1', 'with-cid', 100, 'agy', 'c1', 'antigravity-cli:c1', 'antigravity-cli:p', 'pending', '2026-12-12T01:00:00.000Z', '2026-12-12T01:05:00.000Z'),
    ('$2', 'no-cid',   101, 'agy', '',   '',                   'antigravity-cli:p', 'pending', '2026-12-12T01:00:00.000Z', '2026-12-12T01:00:00.000Z');
`)
	if err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	_ = rawDB.Close()

	migrated, err := Open(legacyPath)
	if err != nil {
		t.Fatalf("Open(legacy) error = %v", err)
	}
	defer migrated.Close()

	migratedRows, err := migrated.ListPendingContinuations(ctx, "pending")
	if err != nil || len(migratedRows) != 2 {
		t.Fatalf("migrated rows = %+v, err = %v", migratedRows, err)
	}
	if migratedRows[0].ChildDetectedAt != "2026-12-12T01:05:00.000Z" {
		t.Errorf("backfilled ChildDetectedAt = %q, want 2026-12-12T01:05:00.000Z", migratedRows[0].ChildDetectedAt)
	}
	if migratedRows[1].ChildDetectedAt != "" {
		t.Errorf("expected empty ChildDetectedAt for row without child CID, got %q", migratedRows[1].ChildDetectedAt)
	}
}

// R4F-05: a database from v1.1.1 gains turn_in_background, and v1.1.1 can go on using it
// afterwards (a rollback): the statements below are the ones it runs.
func TestRuntimeStatesTurnInBackgroundColumnUpgradeAndRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v1.1.1.db")
	oldVersion := func(run func(db *sql.DB)) {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		run(db)
	}
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const oldTable = `
CREATE TABLE IF NOT EXISTS runtime_states (
    session_key     TEXT PRIMARY KEY,
    av_session_id   TEXT NOT NULL DEFAULT '',
    tmux_session_id TEXT NOT NULL DEFAULT '',
    tmux_created_at INTEGER NOT NULL DEFAULT 0,
    agent_type      TEXT NOT NULL,
    profile_id      TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL CHECK (state IN ('working','waiting_input','done','idle','shell','other')),
    detail          TEXT NOT NULL DEFAULT '',
    unread_done     INTEGER NOT NULL DEFAULT 0,
    has_hooks       INTEGER NOT NULL DEFAULT 0,
    highlighted     INTEGER NOT NULL DEFAULT 0,
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
)`
	const oldUpsert = `
INSERT INTO runtime_states (
    session_key, av_session_id, tmux_session_id, tmux_created_at, agent_type, profile_id,
    state, detail, unread_done, has_hooks, highlighted, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
ON CONFLICT(session_key) DO UPDATE SET state = excluded.state, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ','now')`
	oldVersion(func(db *sql.DB) {
		exec(db, oldTable)
		exec(db, oldUpsert, "av:a", "a", "$1", 1, "claude", "claude", "working", "", 0, 1, 0)
	})
	list := func(st *Store) map[string]RuntimeState {
		t.Helper()
		rows, err := st.ListRuntimeStates(ctx)
		if err != nil {
			t.Fatal(err)
		}
		out := make(map[string]RuntimeState, len(rows))
		for _, r := range rows {
			out[r.SessionKey] = r
		}
		return out
	}

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	row := list(st)["av:a"]
	if row.TurnInBackground || row.State != "working" || !row.HasHooks {
		t.Fatalf("upgraded row = %+v", row)
	}
	row.TurnInBackground = true
	if err := st.UpsertRuntimeState(ctx, row); err != nil {
		t.Fatal(err)
	}
	if got := list(st)["av:a"]; !got.TurnInBackground {
		t.Fatalf("turn_in_background not round-tripped: %+v", got)
	}
	_ = st.Close()

	oldVersion(func(db *sql.DB) {
		exec(db, oldTable)
		exec(db, oldUpsert, "av:a", "a", "$1", 1, "claude", "claude", "done", "", 1, 1, 0)
		exec(db, oldUpsert, "av:b", "b", "$2", 1, "claude", "claude", "working", "", 0, 1, 0)
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT session_key, av_session_id, tmux_session_id, tmux_created_at, agent_type, profile_id, state, detail, unread_done, has_hooks, highlighted, updated_at FROM runtime_states)`).Scan(&n); err != nil || n != 2 {
			t.Fatalf("rows read by the old version = %d (%v), want 2", n, err)
		}
	})

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := list(st); got["av:a"].State != "done" || got["av:b"].TurnInBackground {
		t.Fatalf("after the rollback: %+v", got)
	}
}

// R2-M-04 / R2-L-10: runtime_states tables created before tmux_created_at and
// has_hooks existed are upgraded in place, idempotently, keeping their rows.
func TestRuntimeStatesLegacyMigrationAddsCreatedAtAndHasHooks(t *testing.T) {
	ctx := context.Background()
	legacyPath := filepath.Join(t.TempDir(), "legacy-runtime.db")
	rawDB, err := sql.Open("sqlite", legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.ExecContext(ctx, `
CREATE TABLE runtime_states (
    session_key     TEXT PRIMARY KEY,
    av_session_id   TEXT NOT NULL DEFAULT '',
    tmux_session_id TEXT NOT NULL DEFAULT '',
    agent_type      TEXT NOT NULL,
    profile_id      TEXT NOT NULL DEFAULT '',
    state           TEXT NOT NULL CHECK (state IN ('working','waiting_input','done','idle','shell','other')),
    detail          TEXT NOT NULL DEFAULT '',
    unread_done     INTEGER NOT NULL DEFAULT 0,
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
INSERT INTO runtime_states (session_key, av_session_id, tmux_session_id, agent_type, state, unread_done)
VALUES ('tmux:$5:1000', '', '$5', 'other', 'done', 1);
`)
	if err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	_ = rawDB.Close()

	for i := 0; i < 2; i++ { // second Open must be a no-op migration
		st, err := Open(legacyPath)
		if err != nil {
			t.Fatalf("Open(legacy) #%d error = %v", i+1, err)
		}
		rows, err := st.ListRuntimeStates(ctx)
		if err != nil || len(rows) != 1 {
			_ = st.Close()
			t.Fatalf("Open #%d: rows = %+v, err = %v", i+1, rows, err)
		}
		if i == 0 {
			if r := rows[0]; r.SessionKey != "tmux:$5:1000" || r.State != "done" || !r.UnreadDone || r.TmuxCreatedAt != 0 || r.HasHooks || r.Highlighted {
				_ = st.Close()
				t.Fatalf("legacy row not preserved with zero defaults: %+v", r)
			}
			if err := st.UpsertRuntimeState(ctx, RuntimeState{
				SessionKey: "tmux:$5:1000", TmuxSessionID: "$5", TmuxCreatedAt: 1000,
				AgentType: "other", State: "done", UnreadDone: true, HasHooks: true, Highlighted: true,
			}); err != nil {
				_ = st.Close()
				t.Fatal(err)
			}
		} else if r := rows[0]; r.TmuxCreatedAt != 1000 || !r.HasHooks || !r.Highlighted {
			_ = st.Close()
			t.Fatalf("new columns not round-tripped: %+v", r)
		}
		_ = st.Close()
	}
}
