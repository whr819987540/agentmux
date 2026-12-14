package store

import (
	"context"
	"testing"
	"time"
)

// A row that failed before any child was detected is revived with the child the
// pane now shows; a row that failed with a child, or is not failed, is left alone.
func TestRevivePendingContinuationChild(t *testing.T) {
	st, _ := openArchiveTestStore(t)
	ctx := context.Background()
	add := func(tmuxID string, child string) int64 {
		t.Helper()
		id, err := st.UpsertPendingContinuation(ctx, PendingContinuation{
			TmuxSessionID: tmuxID, TmuxSessionName: tmuxID, TmuxCreatedAt: 1, AgentType: "agy",
			ChildCID: child, ChildAVSessionID: testAGYAVID(child), ParentAVSessionID: "antigravity-cli:parent",
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	noChild := add("$1", "")
	withChild := add("$2", "cid-404")
	stillPending := add("$3", "")
	for _, id := range []int64{noChild, withChild} {
		if err := st.MarkPendingContinuationFailed(ctx, id, "timed out"); err != nil {
			t.Fatal(err)
		}
	}

	if ok, err := st.RevivePendingContinuationChild(ctx, noChild, "cid", "", time.Now()); err != nil || ok {
		t.Fatalf("revive without a child = %v, %v; want false, nil", ok, err)
	}
	detectedAt := time.Date(2026, 12, 14, 14, 49, 17, 0, time.UTC)
	if ok, err := st.RevivePendingContinuationChild(ctx, noChild, "late", "antigravity-cli:late", detectedAt); err != nil || !ok {
		t.Fatalf("revive no-child failed row = %v, %v; want true, nil", ok, err)
	}
	if ok, err := st.RevivePendingContinuationChild(ctx, noChild, "other", "antigravity-cli:other", time.Now()); err != nil || ok {
		t.Fatalf("second revive of the now pending row = %v, %v; want false, nil", ok, err)
	}
	for _, id := range []int64{withChild, stillPending} {
		if ok, err := st.RevivePendingContinuationChild(ctx, id, "late", "antigravity-cli:late", time.Now()); err != nil || ok {
			t.Fatalf("revive row %d = %v, %v; want false, nil", id, ok, err)
		}
	}

	rows, err := st.ListPendingContinuations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]PendingContinuation{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	if r := byID[noChild]; r.Status != "pending" || r.ErrorMessage != "" || r.ChildCID != "late" ||
		r.ChildAVSessionID != "antigravity-cli:late" || r.ChildDetectedAt != detectedAt.Format(time.RFC3339Nano) {
		t.Fatalf("revived row = %+v", r)
	}
	if r := byID[withChild]; r.Status != "failed" || r.ChildAVSessionID != "antigravity-cli:cid-404" {
		t.Fatalf("row that failed with a child changed: %+v", r)
	}
	if r := byID[stillPending]; r.Status != "pending" || r.ChildAVSessionID != "" {
		t.Fatalf("pending row changed: %+v", r)
	}
}

func testAGYAVID(cid string) string {
	if cid == "" {
		return ""
	}
	return "antigravity-cli:" + cid
}
