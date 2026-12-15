package tree

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// putRecorder counts pushes per child and answers with the next scripted error.
type putRecorder struct {
	mu      sync.Mutex
	calls   map[string]int
	answers map[string][]error // per child; nil error = 200; the last one repeats
}

func (p *putRecorder) put(child, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls == nil {
		p.calls = map[string]int{}
	}
	n := p.calls[child]
	p.calls[child] = n + 1
	answers := p.answers[child]
	if len(answers) == 0 {
		return nil
	}
	if n >= len(answers) {
		n = len(answers) - 1
	}
	return answers[n]
}

func (p *putRecorder) count(child string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[child]
}

func openRetryStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// insertFailedRow stores a row for tmux $<n> that has failed with errMsg.
func insertFailedRow(t *testing.T, st *store.Store, tmuxID, child, parent, errMsg string) int64 {
	t.Helper()
	ctx := context.Background()
	id, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     tmuxID,
		TmuxSessionName:   "s" + tmuxID,
		TmuxCreatedAt:     1000,
		AgentType:         "claude",
		ChildCID:          child,
		ChildAVSessionID:  child,
		ParentAVSessionID: parent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, id, errMsg); err != nil {
		t.Fatal(err)
	}
	return id
}

func rowByID(t *testing.T, st *store.Store, id int64) store.PendingContinuation {
	t.Helper()
	rows, err := st.ListPendingContinuations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("row %d not found", id)
	return store.PendingContinuation{}
}

// A child AgentsView ingests only after the ingestion timeout (e.g. its directory was
// added to AgentsView's config later) still gets its parent: failed rows with a child
// are pushed again every failedRetryInterval; a 400 makes the failure final.
func TestContinuationSyncerRetriesFailedRowsInBackground(t *testing.T) {
	ctx := context.Background()
	st := openRetryStore(t)
	const ingest404 = "timed out waiting for agentsview ingestion (404)"
	idLate := insertFailedRow(t, st, "$1", "child-late", "parent", ingest404)
	idRejected := insertFailedRow(t, st, "$2", "child-rejected", "parent", "agentsview HTTP 400: cycle detected")
	idTurns400 := insertFailedRow(t, st, "$3", "child-turns-400", "parent", "agentsview HTTP 502: bad gateway")
	idNoChild, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$4", TmuxSessionName: "s4", TmuxCreatedAt: 1000, AgentType: "agy",
		ParentAVSessionID: "parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, idNoChild, "timed out waiting for child session ID"); err != nil {
		t.Fatal(err)
	}

	rec := &putRecorder{answers: map[string][]error{
		"child-late":      {&agentsview.APIError{StatusCode: 404}, nil},
		"child-turns-400": {&agentsview.APIError{StatusCode: 400, Message: "unknown parent"}},
	}}
	av := &mockAV{putFn: rec.put}
	var reasons []string
	syncer := NewContinuationSyncer(st, av, &mockTmux{}, nil, func(r string) { reasons = append(reasons, r) })
	now := time.Now()
	syncer.SetNowFunc(func() time.Time { return now })

	lateBefore := rowByID(t, st, idLate)

	// First retry: still 404 for child-late (row untouched), 400 for child-turns-400.
	syncer.maybeRetryFailed(ctx)
	if got := rec.count("child-late"); got != 1 {
		t.Fatalf("child-late pushes = %d, want 1", got)
	}
	if got := rec.count("child-rejected"); got != 0 {
		t.Fatalf("a row AgentsView rejected with 400 must not be retried, pushes = %d", got)
	}
	if got := rowByID(t, st, idLate); got.Status != "failed" || got.UpdatedAt != lateBefore.UpdatedAt || got.ErrorMessage != ingest404 {
		t.Fatalf("a retry still answered 404 must leave the row as it was: before %+v, after %+v", lateBefore, got)
	}
	if got := rowByID(t, st, idTurns400); got.Status != "failed" || !strings.HasPrefix(got.ErrorMessage, badRequestErrorPrefix) {
		t.Fatalf("a retry answered 400 must make the failure final: %+v", got)
	}

	// Within the interval nothing is pushed.
	now = now.Add(time.Minute)
	syncer.maybeRetryFailed(ctx)
	if got := rec.count("child-late"); got != 1 {
		t.Fatalf("pushed again within failedRetryInterval: %d", got)
	}

	// After the interval child-late is ingested: synced. child-turns-400 is final now.
	now = now.Add(failedRetryInterval)
	syncer.maybeRetryFailed(ctx)
	if got := rowByID(t, st, idLate); got.Status != "synced" || got.ErrorMessage != "" {
		t.Fatalf("child-late should be synced after its late ingestion: %+v", got)
	}
	if got := rec.count("child-turns-400"); got != 1 {
		t.Fatalf("a row turned final by a 400 must not be retried, pushes = %d", got)
	}
	if got := rowByID(t, st, idRejected); got.Status != "failed" {
		t.Fatalf("rejected row changed: %+v", got)
	}
	if got := rowByID(t, st, idNoChild); got.Status != "failed" {
		t.Fatalf("row without a child changed: %+v", got)
	}
	if len(reasons) == 0 || reasons[len(reasons)-1] != "continuation_synced" {
		t.Fatalf("expected a continuation_synced update, got %v", reasons)
	}
}

// The manual "立即同步父子关系": a failed row is pending again with a fresh timeout and
// pushed at once; the result says what became of it.
func TestContinuationSyncerSyncSessionNow(t *testing.T) {
	ctx := context.Background()
	st := openRetryStore(t)
	id := insertFailedRow(t, st, "$1", "child", "parent", "timed out waiting for agentsview ingestion (404)")

	rec := &putRecorder{answers: map[string][]error{
		"child": {&agentsview.APIError{StatusCode: 404}, nil},
	}}
	tm := &mockTmux{sessions: []tmux.Session{{ID: "$1", Name: "s$1", CreatedAt: 1000}}}
	var reasons []string
	syncer := NewContinuationSyncer(st, &mockAV{putFn: rec.put}, tm, nil, func(r string) { reasons = append(reasons, r) })
	now := time.Now().UTC()
	syncer.SetNowFunc(func() time.Time { return now })

	// Another incarnation of $1 has no row.
	if _, found, err := syncer.SyncSessionNow(ctx, "$1", 2000); err != nil || found {
		t.Fatalf("other incarnation: found=%v err=%v", found, err)
	}
	if _, found, err := syncer.SyncSessionNow(ctx, "$9", 0); err != nil || found {
		t.Fatalf("unknown session: found=%v err=%v", found, err)
	}

	// Still not ingested: pending again, timeout counted from now.
	row, found, err := syncer.SyncSessionNow(ctx, "$1", 1000)
	if err != nil || !found {
		t.Fatalf("SyncSessionNow: found=%v err=%v", found, err)
	}
	if row.ID != id || row.Status != "pending" || row.ErrorMessage != "" {
		t.Fatalf("want the row pending again, got %+v", row)
	}
	if ts, err := time.Parse(time.RFC3339Nano, row.ChildDetectedAt); err != nil || !ts.Equal(now) {
		t.Fatalf("child_detected_at = %q, want %v (the timeout restarts)", row.ChildDetectedAt, now)
	}
	if !containsString(reasons, "continuation_requeued") {
		t.Fatalf("requeue must broadcast a tree update, got %v", reasons)
	}

	// Ingested now: synced.
	row, found, err = syncer.SyncSessionNow(ctx, "$1", 0)
	if err != nil || !found || row.Status != "synced" {
		t.Fatalf("want synced, got %+v found=%v err=%v", row, found, err)
	}
	if got := rec.count("child"); got != 2 {
		t.Fatalf("pushes = %d, want 2", got)
	}
	// Nothing unsynced is left.
	if _, found, err := syncer.SyncSessionNow(ctx, "$1", 0); err != nil || found {
		t.Fatalf("after sync: found=%v err=%v", found, err)
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestBadRequestErrorPrefixMatchesAPIError(t *testing.T) {
	err := &agentsview.APIError{StatusCode: 400, Message: "x"}
	if !strings.HasPrefix(err.Error(), badRequestErrorPrefix) {
		t.Fatalf("%q does not start with %q", err.Error(), badRequestErrorPrefix)
	}
	if strings.HasPrefix((&agentsview.APIError{StatusCode: 404}).Error(), badRequestErrorPrefix) {
		t.Fatal("a 404 error must not look like a 400")
	}
}
