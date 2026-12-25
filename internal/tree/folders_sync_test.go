package tree

import (
	"context"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/store"
)

// R3-L-23: steady polls must run zero SQL statements for session_folders / session_folder_items
// once folder scopes and memberships are synced with live sessions.
func TestFoldersSync_SteadyPollZeroSQLStatements(t *testing.T) {
	b, _, st, sqlc := newSQLPollEnv(t)
	ctx := context.Background()

	// Seed a root folder + an in-tree folder (initially tmux-only) + a tmux-only item.
	fRoot, err := st.CreateFolder(ctx, store.SessionFolder{Name: "根分组"})
	if err != nil {
		t.Fatal(err)
	}
	fInTree, err := st.CreateFolder(ctx, store.SessionFolder{
		Name:  "树内分组",
		Scope: store.FolderScope{TmuxSessionID: "$3", TmuxCreatedAt: 1003},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AssignSessionFolder(ctx, fRoot.ID, store.FolderSessionRef{TmuxSessionID: "$4", TmuxCreatedAt: 1004}); err != nil {
		t.Fatal(err)
	}
	if err := st.AssignSessionFolder(ctx, fInTree.ID, store.FolderSessionRef{TmuxSessionID: "$5", TmuxCreatedAt: 1005}); err != nil {
		t.Fatal(err)
	}

	// Warmup polls sync AV IDs and archive rows.
	for i := 0; i < 2; i++ {
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Verify AV backfill succeeded.
	snap := st.ListFolders()
	for _, f := range snap.Folders {
		if f.ID == fInTree.ID && f.Scope.AVSessionID != "claude:cid-5003" {
			t.Fatalf("in-tree folder scope av = %q, want claude:cid-5003", f.Scope.AVSessionID)
		}
	}
	for _, it := range snap.Items {
		if it.TmuxSessionID == "$4" && it.AVSessionID != "claude:cid-5004" {
			t.Fatalf("item $4 av = %q, want claude:cid-5004", it.AVSessionID)
		}
	}

	// Now measure steady-state polls: zero SQL statements should touch session_folders tables.
	sqlc.start()
	for i := 0; i < 5; i++ {
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stmts := sqlc.take()
	for _, stmt := range stmts {
		if strings.Contains(stmt, "session_folders") || strings.Contains(stmt, "session_folder_items") {
			t.Fatalf("steady poll unexpectedly queried folder tables: %s", stmt)
		}
	}
}
