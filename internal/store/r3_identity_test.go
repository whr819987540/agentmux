package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func pendingByIdentity(t *testing.T, st *Store) map[TmuxIdentity]PendingContinuation {
	t.Helper()
	rows, err := st.ListPendingContinuations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[TmuxIdentity]PendingContinuation, len(rows))
	for _, r := range rows {
		out[TmuxIdentity{TmuxSessionID: r.TmuxSessionID, TmuxCreatedAt: r.TmuxCreatedAt}] = r
	}
	return out
}

// R3-M-04: a new tmux server numbers its sessions from $0 again. Restoring lost $1
// into a new session that got ID $2 used to delete the still-needed continuation of
// lost $2 (another generation), so restoring $2 afterwards had nothing to move.
func TestMovePendingContinuationKeepsOtherGenerationsRow(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	for _, p := range []PendingContinuation{
		{TmuxSessionID: "$1", TmuxSessionName: "a", TmuxCreatedAt: 100, AgentType: "claude", ChildCID: "c-a", ChildAVSessionID: "c-a", ParentAVSessionID: "p-a", Status: "failed"},
		{TmuxSessionID: "$2", TmuxSessionName: "b", TmuxCreatedAt: 200, AgentType: "claude", ChildCID: "c-b", ChildAVSessionID: "c-b", ParentAVSessionID: "p-b", Status: "failed"},
	} {
		if _, err := st.UpsertPendingContinuation(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if moved, err := st.MovePendingContinuation(ctx, TmuxIdentity{"$1", 100}, TmuxIdentity{"$2", 300}, "a", "c-a"); err != nil || !moved {
		t.Fatalf("move a: %v %v", moved, err)
	}
	if moved, err := st.MovePendingContinuation(ctx, TmuxIdentity{"$2", 200}, TmuxIdentity{"$3", 400}, "b", "c-b"); err != nil || !moved {
		t.Fatalf("move b: moved=%v err=%v (continuation of lost $2 was dropped)", moved, err)
	}
	rows := pendingByIdentity(t, st)
	if a, b := rows[TmuxIdentity{"$2", 300}], rows[TmuxIdentity{"$3", 400}]; a.ParentAVSessionID != "p-a" || b.ParentAVSessionID != "p-b" || len(rows) != 2 {
		t.Fatalf("pending continuations after both restores = %+v", rows)
	}
}

// R3-M-04: a derive in the new server that reuses a lost session's tmux ID must not
// overwrite the lost session's continuation; deleting one generation leaves the other.
func TestPendingContinuationsAreKeyedByGeneration(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	old := PendingContinuation{TmuxSessionID: "$2", TmuxSessionName: "old", TmuxCreatedAt: 200, AgentType: "claude", ChildAVSessionID: "c-old", ParentAVSessionID: "p-old", Status: "failed"}
	fresh := PendingContinuation{TmuxSessionID: "$2", TmuxSessionName: "new", TmuxCreatedAt: 900, AgentType: "agy", ParentAVSessionID: "p-new"}
	idOld, err := st.UpsertPendingContinuation(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	idNew, err := st.UpsertPendingContinuation(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if idOld == idNew {
		t.Fatal("derive into a reused tmux ID overwrote the other generation's continuation")
	}
	// Re-deriving the same generation still updates its row in place.
	fresh.ParentAVSessionID = "p-new-2"
	if id, err := st.UpsertPendingContinuation(ctx, fresh); err != nil || id != idNew {
		t.Fatalf("re-upsert same generation = %d, %v; want %d", id, err, idNew)
	}
	if err := st.DeletePendingContinuationByTmuxIdentity(ctx, "$2", 900); err != nil {
		t.Fatal(err)
	}
	rows := pendingByIdentity(t, st)
	if len(rows) != 1 || rows[TmuxIdentity{"$2", 200}].ParentAVSessionID != "p-old" {
		t.Fatalf("rows after deleting the new generation = %+v", rows)
	}
	// Without a creation time every generation of the ID goes (legacy callers).
	if err := st.DeletePendingContinuationByTmuxIdentity(ctx, "$2", 0); err != nil {
		t.Fatal(err)
	}
	if rows := pendingByIdentity(t, st); len(rows) != 0 {
		t.Fatalf("rows after deleting by ID = %+v", rows)
	}
}

// R3-M-04: databases created with UNIQUE(tmux_session_id) are migrated to the
// (tmux_session_id, tmux_created_at) key without losing rows.
func TestPendingContinuationsMigratesToGenerationKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `DROP TABLE pending_continuations`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().ExecContext(ctx, `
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
    status                TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','synced','failed')),
    error_message         TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    synced_at             TEXT
);
INSERT INTO pending_continuations (id, tmux_session_id, tmux_session_name, tmux_created_at, agent_type, child_av_session_id, parent_av_session_id, status)
VALUES (7, '$2', 'old', 200, 'claude', 'c-old', 'p-old', 'failed');`); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	for i := 0; i < 2; i++ { // the migration is idempotent
		st, err = Open(path)
		if err != nil {
			t.Fatalf("re-Open #%d: %v", i, err)
		}
		var ddl string
		if err := st.DB().QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'pending_continuations'`).Scan(&ddl); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(ddl, "tmux_session_id       TEXT NOT NULL UNIQUE") || !strings.Contains(ddl, "UNIQUE (tmux_session_id, tmux_created_at)") {
			t.Fatalf("pending_continuations not migrated:\n%s", ddl)
		}
		rows := pendingByIdentity(t, st)
		if r := rows[TmuxIdentity{"$2", 200}]; r.ID != 7 || r.ChildAVSessionID != "c-old" || r.ChildDetectedAt == "" {
			t.Fatalf("migrated row = %+v", r)
		}
		if i == 0 {
			if _, err := st.UpsertPendingContinuation(ctx, PendingContinuation{TmuxSessionID: "$2", TmuxSessionName: "new", TmuxCreatedAt: 900, AgentType: "agy", ParentAVSessionID: "p-new"}); err != nil {
				t.Fatal(err)
			}
		}
		if rows := pendingByIdentity(t, st); len(rows) != 2 {
			t.Fatalf("rows = %+v, want both generations", rows)
		}
		_ = st.Close()
	}
}
