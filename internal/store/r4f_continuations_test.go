package store

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// unsyncedAt lists the unsynced relations as "terminal child>parent[status]", sorted.
func unsyncedAt(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.ListPendingContinuations(context.Background(), "pending", "failed")
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range rows {
		out = append(out, r.TmuxSessionID+" "+r.ChildAVSessionID+">"+r.ParentAVSessionID+"["+r.Status+"]")
	}
	slices.Sort(out)
	return out
}

func relation(tmuxID, child, parent, status string) PendingContinuation {
	return PendingContinuation{TmuxSessionID: tmuxID, TmuxCreatedAt: 100, AgentType: "agy", ChildAVSessionID: child, ParentAVSessionID: parent, Status: status}
}

// R4F-08: a session's slot is taken over without losing the relation of another child.
func TestEnqueueContinuation(t *testing.T) {
	ctx := context.Background()
	never := func(PendingContinuation) bool { return false }
	always := func(PendingContinuation) bool { return true }
	for _, tc := range []struct {
		name     string
		stored   []PendingContinuation
		p        PendingContinuation
		replaces func(PendingContinuation) bool
		want     []string
	}{
		{"empty slot", nil, relation("$1", "y", "q", "pending"), never, []string{"$1 y>q[pending]"}},
		{"the same child", []PendingContinuation{relation("$1", "y", "p", "failed")},
			relation("$1", "y", "q", "pending"), never, []string{"$1 y>q[pending]"}},
		{"what the session shows", []PendingContinuation{relation("$1", "x", "p", "pending")},
			relation("$1", "y", "q", "pending"), always, []string{"$1 y>q[pending]"}},
		{"another child is detached", []PendingContinuation{relation("$1", "x", "p", "failed")},
			relation("$1", "y", "q", "pending"), never, []string{"$1 y>q[pending]", "child:x x>p[failed]"}},
		{"detached once per child", []PendingContinuation{relation("child:x", "x", "older", "failed"), relation("$1", "x", "p", "failed")},
			relation("$1", "y", "q", "pending"), never, []string{"$1 y>q[pending]", "child:x x>p[failed]"}},
		{"one waiting for its child stays", []PendingContinuation{relation("$1", "", "p", "pending")},
			relation("$1", "y", "q", "pending"), never, []string{"$1 >p[pending]", "child:y y>q[pending]"}},
		{"superseded elsewhere", []PendingContinuation{relation("$2", "y", "p", "failed"), relation("$3", "z", "p", "failed")},
			relation("$1", "y", "q", "pending"), never, []string{"$1 y>q[pending]", "$3 z>p[failed]"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openArchiveTestStore(t)
			for _, p := range tc.stored {
				if strings.HasPrefix(p.TmuxSessionID, "child:") {
					p.TmuxCreatedAt = 0
				}
				if _, err := st.UpsertPendingContinuation(ctx, p); err != nil {
					t.Fatal(err)
				}
			}
			id, err := st.EnqueueContinuation(ctx, tc.p, tc.replaces)
			if err != nil {
				t.Fatal(err)
			}
			if got := unsyncedAt(t, st); !slices.Equal(got, tc.want) {
				t.Fatalf("relations = %v, want %v", got, tc.want)
			}
			rows, _ := st.ListPendingContinuations(ctx)
			if !slices.ContainsFunc(rows, func(r PendingContinuation) bool {
				return r.ID == id && r.ChildAVSessionID == tc.p.ChildAVSessionID && r.ParentAVSessionID == tc.p.ParentAVSessionID
			}) {
				t.Fatalf("returned id %d is not the new relation: %+v", id, rows)
			}
		})
	}
}

// A detached relation belongs to its child for good, also if a poll that began earlier
// still wants to move it on.
func TestDetachedContinuationKeepsItsChild(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	id, err := st.UpsertPendingContinuation(ctx, relation("$1", "x", "p", "pending"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnqueueContinuation(ctx, relation("$1", "y", "q", "pending"), func(PendingContinuation) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdatePendingContinuationChild(ctx, id, "y", "y"); err != nil {
		t.Fatal(err)
	}
	if got, want := unsyncedAt(t, st), []string{"$1 y>q[pending]", "child:x x>p[pending]"}; !slices.Equal(got, want) {
		t.Fatalf("relations = %v, want %v", got, want)
	}
}

// R4F-08: a restored session takes its relation along only if that is about the
// conversation it resumes.
func TestMovePendingContinuationLeavesOtherChild(t *testing.T) {
	ctx := context.Background()
	from, to := TmuxIdentity{"$1", 100}, TmuxIdentity{"$9", 900}
	for _, tc := range []struct {
		name, child, status, last string
		moved                     bool
	}{
		{"the conversation it resumes", "x", "failed", "x", true},
		{"no child yet", "", "failed", "y", true},
		{"another conversation, failed", "x", "failed", "y", false},
		{"another conversation, pending", "x", "pending", "y", false},
		{"ended without a conversation, failed", "x", "failed", "", false},
		{"ended without a conversation, pending", "x", "pending", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := openArchiveTestStore(t)
			if _, err := st.UpsertPendingContinuation(ctx, relation("$1", tc.child, "p", tc.status)); err != nil {
				t.Fatal(err)
			}
			moved, err := st.MovePendingContinuation(ctx, from, to, "s", tc.last)
			if err != nil || moved != tc.moved {
				t.Fatalf("moved = %v, %v, want %v", moved, err, tc.moved)
			}
			want := "$1 " + tc.child + ">p[" + tc.status + "]"
			if tc.moved {
				want = "$9 " + tc.child + ">p[pending]"
			}
			if got := unsyncedAt(t, st); !slices.Equal(got, []string{want}) {
				t.Fatalf("relations = %v, want %s", got, want)
			}
		})
	}
}

// A database of v1.1.1 gains child_pane_id in place: every row stays, and so does the key
// that older versions look for when they open the database after a rollback.
func TestPendingContinuationsChildPaneMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.DB().ExecContext(ctx, `
DROP TABLE pending_continuations;
CREATE TABLE pending_continuations (
    id                    INTEGER PRIMARY KEY AUTOINCREMENT,
    tmux_session_id       TEXT NOT NULL,
    tmux_session_name     TEXT NOT NULL,
    tmux_created_at       INTEGER NOT NULL,
    agent_type            TEXT NOT NULL,
    profile_id            TEXT NOT NULL DEFAULT '',
    child_cid             TEXT NOT NULL DEFAULT '',
    child_av_session_id   TEXT NOT NULL DEFAULT '',
    child_detected_at     TEXT NOT NULL DEFAULT '',
    parent_av_session_id  TEXT NOT NULL,
    status                TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','synced','failed')),
    error_message         TEXT NOT NULL DEFAULT '',
    created_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    updated_at            TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
    synced_at             TEXT,
    UNIQUE (tmux_session_id, tmux_created_at)
);
INSERT INTO pending_continuations (id, tmux_session_id, tmux_session_name, tmux_created_at, agent_type, child_av_session_id, parent_av_session_id, status, updated_at)
VALUES (3, '$2', 'a', 200, 'claude', 'c-a', 'p-a', 'failed', '2026-12-01T00:00:00.000Z'),
       (5, '$2', 'b', 900, 'agy', '', 'p-b', 'pending', '2026-12-02T00:00:00.000Z'),
       (8, '$4', 'c', 400, 'codex', 'c-c', 'p-c', 'synced', '2026-12-03T00:00:00.000Z');`); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	for i := 0; i < 2; i++ {
		if st, err = Open(path); err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		rows, err := st.ListPendingContinuations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 3 || rows[0].ID != 3 || rows[0].ChildAVSessionID != "c-a" || rows[0].UpdatedAt != "2026-12-01T00:00:00.000Z" ||
			rows[1].ID != 5 || rows[1].Status != "pending" || rows[2].ID != 8 || rows[2].Status != "synced" || rows[1].ChildPaneID != "" {
			t.Fatalf("open #%d: rows = %+v", i, rows)
		}
		var ddl string
		if err := st.DB().QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'pending_continuations'`).Scan(&ddl); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(ddl, "UNIQUE (tmux_session_id, tmux_created_at)") || !strings.Contains(ddl, "child_pane_id") {
			t.Fatalf("open #%d: schema\n%s", i, ddl)
		}
		if i == 0 {
			if err := st.SetPendingContinuationPane(ctx, 5, "%7"); err != nil {
				t.Fatal(err)
			}
			if rows, _ = st.ListPendingContinuations(ctx, "pending"); rows[0].ChildPaneID != "%7" || rows[0].UpdatedAt != "2026-12-02T00:00:00.000Z" {
				t.Fatalf("after setting the pane: %+v", rows[0])
			}
			if err := st.SetPendingContinuationPane(ctx, 5, ""); err != nil {
				t.Fatal(err)
			}
		}
		_ = st.Close()
	}
}
