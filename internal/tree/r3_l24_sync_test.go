package tree

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// backdatePending moves every pending_continuations row's timestamps d into the past.
func backdatePending(t *testing.T, st *store.Store, d time.Duration) {
	t.Helper()
	ts := time.Now().UTC().Add(-d).Format("2006-01-02T15:04:05.000Z")
	if _, err := st.DB().Exec(`UPDATE pending_continuations SET created_at = ?, updated_at = ?`, ts, ts); err != nil {
		t.Fatal(err)
	}
}

// lockedAV is mockAV with a mutex around putFn, for a syncer running in Start.
type lockedAV struct {
	mockAV
	mu   sync.Mutex
	puts []string
}

func (a *lockedAV) PutContinuation(_ context.Context, sid, prev string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.puts = append(a.puts, sid+"<-"+prev)
	return nil
}

func (a *lockedAV) putCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.puts)
}

// R3-L-24: with rows pending the syncer used to list tmux sessions and panes itself
// every 3 s (2 tmux processes) on top of the poller's listing. It now works from the
// listing each poll hands over.
func TestR3L24_SyncerUsesThePollersListing(t *testing.T) {
	b, sim, st, _ := newSQLPollEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$5", TmuxSessionName: "s-5", TmuxCreatedAt: 1005, AgentType: "claude", ParentAVSessionID: "claude:parent",
	}); err != nil {
		t.Fatal(err)
	}
	backdatePending(t, st, time.Minute) // written well before the polls below

	av := &lockedAV{}
	syncer := NewContinuationSyncer(st, av, tmux.NewClientWithRunner(sim, "tmux", ""), b.registry, nil)
	syncer.interval = time.Hour // only poll snapshots drive it in this test
	b.SetContinuationSyncer(syncer)
	done := make(chan struct{})
	go func() {
		syncer.Start(ctx)
		close(done)
	}()

	sim.mu.Lock()
	sim.forks, sim.bySubcmd = 0, map[string]int{}
	sim.mu.Unlock()
	const polls = 5
	for i := 0; i < polls; i++ {
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	deadline := time.Now().Add(5 * time.Second)
	for av.putCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	rows, _ := st.ListPendingContinuations(context.Background(), "synced")
	if len(rows) != 1 || rows[0].ChildAVSessionID != "claude:cid-5005" {
		t.Fatalf("synced rows = %+v, want $5 synced with the child detected from the poll's panes", rows)
	}
	sim.mu.Lock()
	forks, by := sim.forks, sim.bySubcmd
	sim.mu.Unlock()
	t.Logf("%d polls with a pending row: %d tmux processes %v", polls, forks, by)
	if forks != polls {
		t.Fatalf("%d tmux processes in %d polls, want %d (the poller's list-panes only)", forks, polls, polls)
	}
}

// R3-L-24: a row written after the poll listed tmux (derive creates the session, then
// the row) is not judged against that listing, where its session is missing.
func TestR3L24_RowNewerThanTheListingIsLeftForTheNextCycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	syncer := NewContinuationSyncer(st, &mockAV{}, &mockTmux{}, nil, nil)

	listedAt := time.Now()
	stale := syncSnapshot{takenAt: listedAt} // the new session is not in it
	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$7", TmuxSessionName: "derived", TmuxCreatedAt: 7000, AgentType: "agy", ParentAVSessionID: "antigravity-cli:p",
	}); err != nil {
		t.Fatal(err)
	}
	if err := syncer.syncCycle(ctx, &stale, true); err != nil {
		t.Fatal(err)
	}
	if rows, _ := st.ListPendingContinuations(ctx, "pending"); len(rows) != 1 {
		t.Fatalf("a row newer than the listing was pruned: %+v", rows)
	}

	// Once older than the listing, a row whose session is gone is pruned as before.
	backdatePending(t, st, time.Minute)
	if err := syncer.syncCycle(ctx, &syncSnapshot{takenAt: time.Now()}, true); err != nil {
		t.Fatal(err)
	}
	if rows, _ := st.ListPendingContinuations(ctx, "pending", "failed", "synced"); len(rows) != 0 {
		t.Fatalf("row of a closed session without child kept: %+v", rows)
	}
}

// R3-L-24: while AgentsView answers 404 (child not ingested yet) the push used to be
// repeated every 3 s for up to 10 min. Retries now back off from 3 s to 1 min; a
// changed pair and an explicit SyncOnce (Trigger) push at once.
func TestR3L24_PushRetriesBackOff(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	row := store.PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "child", TmuxCreatedAt: 1000, AgentType: "agy",
		ChildCID: "c", ChildAVSessionID: "antigravity-cli:c", ParentAVSessionID: "antigravity-cli:p",
	}
	id, err := st.UpsertPendingContinuation(ctx, row)
	if err != nil {
		t.Fatal(err)
	}
	backdatePending(t, st, time.Minute)

	var puts []string
	ingested := false
	av := &mockAV{putFn: func(sid, prev string) error {
		puts = append(puts, prev)
		if ingested {
			return nil
		}
		return &agentsview.APIError{StatusCode: 404, Message: "not ingested yet"}
	}}
	now := time.Now().UTC()
	syncer := NewContinuationSyncer(st, av, &mockTmux{}, nil, nil)
	syncer.SetNowFunc(func() time.Time { return now })
	snap := syncSnapshot{takenAt: time.Now(), sessions: []tmux.Session{{ID: "$1", Name: "child", CreatedAt: 1000}}}

	// Nine minutes of polls every 2 s, inside the 10 min timeout.
	const cycles = 270
	for i := 0; i < cycles; i++ {
		if err := syncer.syncCycle(ctx, &snap, true); err != nil {
			t.Fatal(err)
		}
		now = now.Add(2 * time.Second)
	}
	t.Logf("%d cycles (%v) of 404: %d pushes", cycles, time.Duration(cycles)*2*time.Second, len(puts))
	if len(puts) > 16 {
		t.Fatalf("%d pushes in 9 minutes of 404s, want <= 16", len(puts))
	}
	if rows, _ := st.ListPendingContinuations(ctx, "pending"); len(rows) != 1 {
		t.Fatalf("row left pending state within the timeout: %+v", rows)
	}

	// A Trigger (SyncOnce) pushes at once even while backing off.
	n := len(puts)
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(puts) != n+1 {
		t.Fatalf("SyncOnce did not push (%d -> %d)", n, len(puts))
	}
	// A re-parented row is pushed on the next cycle, not after the old pair's delay.
	row.ParentAVSessionID = "antigravity-cli:p2"
	if _, err := st.UpsertPendingContinuation(ctx, row); err != nil {
		t.Fatal(err)
	}
	backdatePending(t, st, time.Minute)
	ingested = true
	if err := syncer.syncCycle(ctx, &snap, true); err != nil {
		t.Fatal(err)
	}
	if puts[len(puts)-1] != "antigravity-cli:p2" {
		t.Fatalf("re-parented pair not pushed at once: %v", puts[n:])
	}
	if rows, _ := st.ListPendingContinuations(ctx, "synced"); len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("synced = %+v", rows)
	}
}

// R3-L-24: with nothing pending, a poll costs the syncer no query: OfferSnapshot does
// not even wake it up, until a writer of a pending row calls Trigger.
func TestR3L24_IdlePollsCostNothing(t *testing.T) {
	st, sqlc := openCountingStore(t)
	ctx := context.Background()
	syncer := NewContinuationSyncer(st, &mockAV{}, &mockTmux{}, nil, nil)
	if err := syncer.syncCycle(ctx, &syncSnapshot{takenAt: time.Now()}, true); err != nil { // finds nothing
		t.Fatal(err)
	}
	sqlc.start()
	for i := 0; i < 10; i++ {
		syncer.OfferSnapshot(time.Now(), nil, nil)
	}
	if n := len(syncer.snapshotCh); n != 0 {
		t.Fatalf("%d snapshots queued with nothing pending", n)
	}
	if !syncer.pollerFeeding() {
		t.Fatal("offers not recorded: the interval timer would list tmux itself")
	}
	if stmts := sqlc.take(); len(stmts) != 0 {
		t.Fatalf("idle offers ran SQL: %v", stmts)
	}
	syncer.Trigger()
	syncer.OfferSnapshot(time.Now(), nil, nil)
	if n := len(syncer.snapshotCh); n != 1 {
		t.Fatalf("%d snapshots queued after Trigger, want 1", n)
	}
	// The newest offer replaces an unread one.
	later := time.Now().Add(time.Second)
	syncer.OfferSnapshot(later, nil, nil)
	if snap := <-syncer.snapshotCh; !snap.takenAt.Equal(later) {
		t.Fatalf("queued snapshot taken at %v, want the newest %v", snap.takenAt, later)
	}
}
