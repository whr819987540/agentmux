package store

import (
	"context"
	"sort"
	"testing"
	"time"
)

// R3-L-26: synced and failed pending_continuations rows were never deleted, and every
// Build read the failed ones. Settled rows are pruned by age; pending rows never.
func TestR3L26_PruneSettledPendingContinuations(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	ts := func(ago time.Duration) string { return now.Add(-ago).Format("2006-01-02T15:04:05.000Z") }
	rows := []struct {
		id      string
		status  string
		updated string
	}{
		{"$1", "synced", ts(2 * 24 * time.Hour)},  // old synced: pruned
		{"$2", "synced", ts(time.Hour)},           // recent synced: kept
		{"$3", "failed", ts(31 * 24 * time.Hour)}, // failed past the archive retention: pruned
		{"$4", "failed", ts(2 * 24 * time.Hour)},  // failed, its lost session may still be restored: kept
		{"$5", "pending", ts(60 * 24 * time.Hour)},
	}
	for _, r := range rows {
		if _, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
			TmuxSessionID: r.id, TmuxSessionName: r.id, TmuxCreatedAt: 1, AgentType: "claude", ParentAVSessionID: "p", Status: r.status,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.DB().Exec(`UPDATE pending_continuations SET updated_at = ? WHERE tmux_session_id = ?`, r.updated, r.id); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.PruneSettledPendingContinuations(ctx, now.Add(-24*time.Hour), now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	left, _ := st.ListPendingContinuations(ctx)
	var ids []string
	for _, r := range left {
		ids = append(ids, r.TmuxSessionID)
	}
	sort.Strings(ids)
	if n != 2 || len(ids) != 3 || ids[0] != "$2" || ids[1] != "$4" || ids[2] != "$5" {
		t.Fatalf("pruned %d, left %v; want 2 pruned, [$2 $4 $5] left", n, ids)
	}
}
