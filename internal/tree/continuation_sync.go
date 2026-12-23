package tree

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/archive"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	defaultSyncInterval   = 3 * time.Second
	defaultSyncTimeout    = 10 * time.Minute
	defaultNoChildTimeout = 30 * time.Minute

	// R3-L-24: a push AgentsView rejects with 404 (the child is not ingested yet) or
	// an error is retried after pushRetryBase, doubling up to pushRetryMax, instead of
	// on every cycle. SyncOnce (a Trigger: something changed) retries at once.
	pushRetryBase = 3 * time.Second
	pushRetryMax  = time.Minute

	// snapshotRowMargin: a row written less than this before a poll listed tmux is
	// left to the next cycle, so a session created just before its row cannot be
	// missing from the listing (SQLite stores milliseconds; clocks are the same).
	snapshotRowMargin = time.Second

	// R3-L-26: settled rows nothing reads any more are dropped once an hour. Synced
	// rows after a day; failed rows when the archive drops their session, since a
	// restore moves a lost session's failed row onto the restored one.
	pendingPruneInterval = time.Hour
	syncedRowRetention   = 24 * time.Hour
	failedRowRetention   = archive.DefaultRetention

	// failedRetryInterval: rows that failed after their child was detected (AgentsView
	// had not ingested it within the timeout, or did not answer) are pushed again this
	// often, so a child AgentsView picks up late (a newly watched directory, a resync)
	// still gets its parent. A 400 (AgentsView rejected the pair) is final.
	failedRetryInterval = 5 * time.Minute
)

// badRequestErrorPrefix starts the error message stored for a push AgentsView
// rejected with 400; such rows are not retried in the background.
var badRequestErrorPrefix = (&agentsview.APIError{StatusCode: http.StatusBadRequest}).Error()

// syncTmuxCallTimeout bounds each tmux call made by SyncOnce, so a hung tmux server
// cannot stop continuation syncing for good (R2-L-12). A var for tests.
var syncTmuxCallTimeout = 5 * time.Second

type ContinuationSyncer struct {
	store          *store.Store
	av             agentsview.Client
	tmux           tmux.Client
	registry       *provider.Registry
	onUpdate       func(reason string)
	interval       time.Duration
	timeout        time.Duration
	noChildTimeout time.Duration
	nowFn          func() time.Time
	triggerCh      chan struct{}

	// R3-L-24: the poller hands every poll's tmux listing over (OfferSnapshot), so a
	// cycle needs no tmux calls of its own; the newest one replaces an unread one.
	snapshotCh chan syncSnapshot
	// lastOffer is when the poller last offered a snapshot (UnixNano); while it
	// does, the interval timer only prunes.
	lastOffer atomic.Int64
	// mayHavePending is cleared by a cycle that found no pending row (nor a live
	// session whose row failed waiting for its child) and set by Trigger, which
	// every writer of a pending row calls: an idle poll then costs no query at all.
	mayHavePending atomic.Bool

	mu              sync.Mutex // one cycle at a time; guards backoff, lastPrune, lastFailedRetry
	backoff         map[int64]pushBackoff
	lastPrune       time.Time
	lastFailedRetry time.Time
}

// syncSnapshot is one poll's tmux listing.
type syncSnapshot struct {
	takenAt  time.Time // wall clock just before tmux was listed
	sessions []tmux.Session
	panes    []tmux.Pane
}

// pushBackoff delays the next push of one row's child/parent pair after failures.
type pushBackoff struct {
	child, parent string
	failures      int
	next          time.Time
}

func NewContinuationSyncer(
	st *store.Store,
	avClient agentsview.Client,
	tmuxClient tmux.Client,
	reg *provider.Registry,
	onUpdate func(reason string),
) *ContinuationSyncer {
	s := &ContinuationSyncer{
		store:          st,
		av:             avClient,
		tmux:           tmuxClient,
		registry:       reg,
		onUpdate:       onUpdate,
		interval:       defaultSyncInterval,
		timeout:        defaultSyncTimeout,
		noChildTimeout: defaultNoChildTimeout,
		nowFn:          time.Now,
		triggerCh:      make(chan struct{}, 1),
		snapshotCh:     make(chan syncSnapshot, 1),
		backoff:        make(map[int64]pushBackoff),
	}
	s.mayHavePending.Store(true) // rows may be left from before a restart
	return s
}

func (s *ContinuationSyncer) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		s.nowFn = fn
	}
}

// Trigger runs a cycle now (SyncOnce). Every writer of a pending row calls it.
func (s *ContinuationSyncer) Trigger() {
	s.mayHavePending.Store(true)
	select {
	case s.triggerCh <- struct{}{}:
	default:
	}
}

// OfferSnapshot hands the syncer the tmux listing of a poll that started at
// takenAt (R3-L-24). It does not block; the slices must not be modified afterwards.
// Without pending rows it only notes that the poller is running.
func (s *ContinuationSyncer) OfferSnapshot(takenAt time.Time, sessions []tmux.Session, panes []tmux.Pane) {
	if s == nil {
		return
	}
	s.lastOffer.Store(time.Now().UnixNano())
	if !s.mayHavePending.Load() {
		return
	}
	snap := syncSnapshot{takenAt: takenAt, sessions: sessions, panes: panes}
	for i := 0; i < 2; i++ {
		select {
		case s.snapshotCh <- snap:
			return
		default:
		}
		select { // drop the unread older one
		case <-s.snapshotCh:
		default:
		}
	}
}

// pollerFeeding reports whether the poller offered a snapshot recently.
func (s *ContinuationSyncer) pollerFeeding() bool {
	last := s.lastOffer.Load()
	return last != 0 && time.Since(time.Unix(0, last)) < 3*s.interval
}

// Start runs cycles until ctx ends: on every poll snapshot while rows are pending,
// at once on Trigger, and on its own interval (listing tmux itself) only when no
// poller feeds it.
func (s *ContinuationSyncer) Start(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case snap := <-s.snapshotCh:
			_ = s.syncCycle(ctx, &snap, true)
		case <-ticker.C:
			s.maybePrune(ctx)
			s.maybeRetryFailed(ctx)
			if !s.pollerFeeding() && s.mayHavePending.Load() {
				_ = s.syncCycle(ctx, nil, true)
			}
		case <-s.triggerCh:
			_ = s.SyncOnce(ctx)
		}
	}
}

// SyncOnce runs one cycle now: it lists tmux itself and pushes every pending row,
// ignoring the retry backoff.
func (s *ContinuationSyncer) SyncOnce(ctx context.Context) error {
	return s.syncCycle(ctx, nil, false)
}

// syncCycle processes the pending rows against snap (a poll's tmux listing) or, when
// snap is nil, a listing of its own. honorBackoff skips pushes still backing off.
func (s *ContinuationSyncer) syncCycle(ctx context.Context, snap *syncSnapshot, honorBackoff bool) error {
	if s.store == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mayHavePending.Store(false) // before listing: a Trigger from now on sets it again
	rows, err := s.store.ListPendingContinuations(ctx, "pending", "failed")
	if err != nil {
		s.mayHavePending.Store(true)
		return err
	}
	// Rows that failed before any child was detected (the no-child timeout) are still
	// watched: AGY creates its conversation only on the first prompt, which may come
	// hours after the session was derived. They keep the syncer cycling only while
	// their tmux session lives (see the loop below); any other failure is final.
	pending := rows[:0]
	hasPending := false
	for _, row := range rows {
		switch {
		case row.Status == "pending":
			hasPending = true
			pending = append(pending, row)
		case row.ChildAVSessionID == "":
			pending = append(pending, row)
		}
	}
	s.dropStaleBackoffLocked(pending)
	if len(pending) == 0 {
		return nil
	}
	if hasPending {
		s.mayHavePending.Store(true)
	}

	var (
		sessions []tmux.Session
		panes    []tmux.Pane
		panesOK  bool
	)
	if snap != nil {
		sessions, panes, panesOK = snap.sessions, snap.panes, true
	} else {
		listCtx, listCancel := context.WithTimeout(ctx, syncTmuxCallTimeout)
		sessions, err = s.tmux.ListSessions(listCtx)
		listCancel()
		if err != nil {
			tmux.LogIfTimeout("continuation sync", err)
			s.mayHavePending.Store(true)
			return err
		}
		if s.registry != nil {
			panesCtx, panesCancel := context.WithTimeout(ctx, syncTmuxCallTimeout)
			panes, err = s.tmux.ListPanes(panesCtx)
			panesCancel()
			tmux.LogIfTimeout("continuation sync", err)
			panesOK = err == nil
		}
	}
	liveByID := make(map[string]tmux.Session, len(sessions))
	for _, ts := range sessions {
		liveByID[ts.ID] = ts
	}

	var panesBySess map[string][]tmux.Pane
	if s.registry != nil && panesOK {
		panesBySess = make(map[string][]tmux.Pane)
		for _, p := range panes {
			panesBySess[p.SessionID] = append(panesBySess[p.SessionID], p)
		}
	}

	now := s.nowFn().UTC()
	changed := false
	reason := ""

	for _, row := range pending {
		if snap != nil && rowWrittenSince(row, snap.takenAt.Add(-snapshotRowMargin)) {
			// Written after (or just before) the poll listed tmux: a derive or restore
			// may have created its session after the listing, which would then read as
			// closed. The Trigger that came with the write, or the next poll, handles it.
			s.mayHavePending.Store(true)
			continue
		}
		ts, alive := liveByID[row.TmuxSessionID]
		tmuxAlive := alive && (row.TmuxCreatedAt == 0 || ts.CreatedAt == row.TmuxCreatedAt)
		if row.Status == "failed" {
			// Failed before any child was detected. A dead session's row is left for a
			// restore (which makes it pending again) or the prune.
			if !tmuxAlive {
				continue
			}
			s.mayHavePending.Store(true)
			if s.registry == nil || panesBySess == nil {
				continue
			}
			det := detectLiveChildSession(s.registry, panesBySess[row.TmuxSessionID])
			if det == nil || det.AVSessionID == "" || det.AVSessionID == row.ParentAVSessionID {
				continue
			}
			ok, err := s.store.RevivePendingContinuationChild(ctx, row.ID, det.RawCID, det.AVSessionID, now)
			if err != nil || !ok {
				continue
			}
			row.Status = "pending"
			row.ErrorMessage = ""
			row.ChildCID = det.RawCID
			row.ChildAVSessionID = det.AVSessionID
			row.ChildDetectedAt = now.Format(time.RFC3339Nano)
			changed = true
			reason = "continuation_revived"
			// Push it in this cycle, like a freshly detected child.
		} else if !tmuxAlive {
			if row.ChildAVSessionID == "" {
				if err := s.store.DeletePendingContinuationByID(ctx, row.ID); err == nil {
					changed = true
					reason = "pending_pruned"
				}
				continue
			}
			if s.av == nil {
				if err := s.store.MarkPendingContinuationFailed(ctx, row.ID, "tmux session closed before sync"); err == nil {
					changed = true
					reason = "pending_failed"
				}
				continue
			}
			// Tmux exited/recycled after ChildAVSessionID was already detected:
			// still attempt PutContinuation and retry until synced or timeout.
		} else if s.registry != nil && panesBySess != nil {
			if det := detectLiveChildSession(s.registry, panesBySess[row.TmuxSessionID]); det != nil &&
				det.AVSessionID != "" &&
				det.AVSessionID != row.ChildAVSessionID &&
				det.AVSessionID != row.ParentAVSessionID {
				detectedAtStr := now.Format(time.RFC3339Nano)
				if err := s.store.UpdatePendingContinuationChildAt(ctx, row.ID, det.RawCID, det.AVSessionID, now); err == nil {
					row.ChildCID = det.RawCID
					row.ChildAVSessionID = det.AVSessionID
					row.ChildDetectedAt = detectedAtStr
					changed = true
					reason = "pending_cid_detected"
				}
			}
		}

		if row.ChildAVSessionID == "" {
			if s.noChildTimeout > 0 {
				if createdAt, ok := pendingCreatedAt(row); ok && now.Sub(createdAt) > s.noChildTimeout {
					if markErr := s.store.MarkPendingContinuationFailed(ctx, row.ID, errNoChildTimeout); markErr == nil {
						changed = true
						reason = "continuation_timeout"
					}
				}
			}
			continue
		}
		if s.av == nil {
			continue
		}

		// The row may change while the push is in flight (user re-parents or deletes the
		// relation, or Build re-detects the child). Every status update below therefore
		// compares against the exact pair that was pushed; on a mismatch the row stays
		// pending and the next cycle pushes its current values (R2-L-13).
		pushedChild, pushedParent := row.ChildAVSessionID, row.ParentAVSessionID
		markFailed := func(msg, why string) {
			if ok, markErr := s.store.MarkPendingContinuationFailedIf(ctx, row.ID, pushedChild, pushedParent, msg); markErr == nil && ok {
				changed = true
				reason = why
			}
		}
		if honorBackoff && !s.pushDueLocked(row.ID, pushedChild, pushedParent, now) {
			continue
		}
		err := s.av.PutContinuation(ctx, pushedChild, pushedParent)
		if err == nil || agentsview.IsBadRequest(err) {
			delete(s.backoff, row.ID)
		} else {
			s.pushFailedLocked(row.ID, pushedChild, pushedParent, now)
		}
		switch {
		case err == nil:
			if ok, markErr := s.store.MarkPendingContinuationSynced(ctx, row.ID, pushedChild, pushedParent); markErr == nil && ok {
				changed = true
				reason = "continuation_synced"
			}
		case agentsview.IsBadRequest(err):
			markFailed(err.Error(), "continuation_failed")
		case agentsview.IsNotFound(err):
			if since, ok := pendingTimeoutSince(row); (!ok && !tmuxAlive) || (ok && now.Sub(since) > s.timeout) {
				markFailed(errIngestTimeout, "continuation_timeout")
			}
		default:
			if since, ok := pendingTimeoutSince(row); (!ok && !tmuxAlive) || (ok && now.Sub(since) > s.timeout) {
				markFailed(err.Error(), "continuation_failed")
			}
		}
	}

	if changed && s.onUpdate != nil {
		s.onUpdate(reason)
	}
	return nil
}

// pushDueLocked reports whether row id's pair may be pushed at now: no failure is
// recorded for exactly this pair, or its retry time has come.
func (s *ContinuationSyncer) pushDueLocked(id int64, child, parent string, now time.Time) bool {
	b, ok := s.backoff[id]
	if !ok || b.child != child || b.parent != parent {
		return true
	}
	return !now.Before(b.next)
}

// pushFailedLocked records a failed push of row id's pair and schedules the retry.
func (s *ContinuationSyncer) pushFailedLocked(id int64, child, parent string, now time.Time) {
	b := s.backoff[id]
	if b.child != child || b.parent != parent {
		b = pushBackoff{child: child, parent: parent}
	}
	b.failures++
	delay := pushRetryMax
	if b.failures <= 6 {
		delay = min(pushRetryBase<<(b.failures-1), pushRetryMax)
	}
	b.next = now.Add(delay)
	s.backoff[id] = b
}

// dropStaleBackoffLocked forgets the backoff of rows that are no longer pending.
func (s *ContinuationSyncer) dropStaleBackoffLocked(pending []store.PendingContinuation) {
	if len(s.backoff) == 0 {
		return
	}
	keep := make(map[int64]bool, len(pending))
	for _, row := range pending {
		keep[row.ID] = true
	}
	for id := range s.backoff {
		if !keep[id] {
			delete(s.backoff, id)
		}
	}
}

// maybePrune drops settled rows at most once per pendingPruneInterval (R3-L-26).
func (s *ContinuationSyncer) maybePrune(ctx context.Context) {
	if s.store == nil {
		return
	}
	s.mu.Lock()
	now := s.nowFn()
	if !s.lastPrune.IsZero() && now.Sub(s.lastPrune) < pendingPruneInterval {
		s.mu.Unlock()
		return
	}
	s.lastPrune = now
	s.mu.Unlock()
	n, err := s.store.PruneSettledPendingContinuations(ctx, now.Add(-syncedRowRetention), now.Add(-failedRowRetention))
	if err == nil && n > 0 && s.onUpdate != nil {
		s.onUpdate("pending_pruned")
	}
}

// failedRowRetryable reports whether a failed row is pushed again in the background:
// its child was detected and AgentsView did not reject the pair with 400.
func failedRowRetryable(row store.PendingContinuation) bool {
	return row.Status == "failed" && row.ChildAVSessionID != "" && row.ParentAVSessionID != "" &&
		!strings.HasPrefix(row.ErrorMessage, badRequestErrorPrefix)
}

// maybeRetryFailed pushes the retryable failed rows again, at most once per
// failedRetryInterval. A success marks the row synced; a 400 makes the failure final;
// anything else leaves the row as it is (its updated_at too, so the prune still drops
// it once the archive no longer keeps its session).
func (s *ContinuationSyncer) maybeRetryFailed(ctx context.Context) {
	if s.store == nil || s.av == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.nowFn()
	if !s.lastFailedRetry.IsZero() && now.Sub(s.lastFailedRetry) < failedRetryInterval {
		return
	}
	s.lastFailedRetry = now
	s.retryFailedLocked(ctx)
}

func (s *ContinuationSyncer) retryFailedLocked(ctx context.Context) {
	rows, err := s.store.ListPendingContinuations(ctx, "failed")
	if err != nil {
		return
	}
	changed := false
	reason := ""
	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		if !failedRowRetryable(row) {
			continue
		}
		if why := s.pushFailedRowLocked(ctx, row); why != "" {
			changed = true
			reason = why
		}
	}
	if changed && s.onUpdate != nil {
		s.onUpdate(reason)
	}
}

// pushFailedRowLocked pushes a failed row's own pair once and records a success or a 400.
// It returns why the row changed ("" if it did not).
func (s *ContinuationSyncer) pushFailedRowLocked(ctx context.Context, row store.PendingContinuation) string {
	err := s.av.PutContinuation(ctx, row.ChildAVSessionID, row.ParentAVSessionID)
	switch {
	case err == nil:
		if ok, markErr := s.store.MarkFailedContinuationSyncedIf(ctx, row.ID, row.ChildAVSessionID, row.ParentAVSessionID); markErr == nil && ok {
			return "continuation_synced"
		}
	case agentsview.IsBadRequest(err):
		if ok, markErr := s.store.SetFailedContinuationErrorIf(ctx, row.ID, row.ChildAVSessionID, row.ParentAVSessionID, err.Error()); markErr == nil && ok {
			return "continuation_failed"
		}
	}
	return ""
}

// terminalMovedOn reports whether row's terminal runs a conversation other than the pair's
// by now (/clear, /new).
func (s *ContinuationSyncer) terminalMovedOn(ctx context.Context, row store.PendingContinuation) bool {
	if s.registry == nil {
		return false
	}
	listCtx, cancel := context.WithTimeout(ctx, syncTmuxCallTimeout)
	defer cancel()
	panes, err := s.tmux.ListPanes(listCtx)
	if err != nil {
		tmux.LogIfTimeout("continuation sync", err)
		return false
	}
	var sessPanes []tmux.Pane
	for _, p := range panes {
		if p.SessionID == row.TmuxSessionID {
			sessPanes = append(sessPanes, p)
		}
	}
	det := detectLiveChildSession(s.registry, sessPanes)
	return det != nil && det.AVSessionID != row.ChildAVSessionID && det.AVSessionID != row.ParentAVSessionID
}

// SyncSessionNow is the manual "sync the relation now" for the live tmux session
// tmuxID (tmuxCreatedAt 0 matches any incarnation). A failed row that has its child
// is made pending again with a fresh ingestion timeout, then a cycle pushes every
// pending row at once (a failed row still waiting for its child gets the child the
// pane shows now). When the terminal has left that child for another conversation, the
// failed row is only pushed as it is: a pending row would follow the terminal and make
// the other conversation the child (R4-tree-05). It returns the row as it is afterwards;
// found is false when the session has no unsynced row (or the cycle dropped it).
func (s *ContinuationSyncer) SyncSessionNow(ctx context.Context, tmuxID string, tmuxCreatedAt int64) (row store.PendingContinuation, found bool, err error) {
	if s.store == nil {
		return store.PendingContinuation{}, false, nil
	}
	find := func() (store.PendingContinuation, bool, error) {
		rows, err := s.store.ListPendingContinuations(ctx, "pending", "failed")
		if err != nil {
			return store.PendingContinuation{}, false, err
		}
		for _, r := range rows {
			if r.TmuxSessionID == tmuxID && (tmuxCreatedAt == 0 || r.TmuxCreatedAt == tmuxCreatedAt) {
				return r, true, nil
			}
		}
		return store.PendingContinuation{}, false, nil
	}
	row, found, err = find()
	if err != nil || !found {
		return row, found, err
	}
	if row.Status == "failed" && row.ChildAVSessionID != "" && s.av != nil && s.terminalMovedOn(ctx, row) {
		s.mu.Lock()
		why := s.pushFailedRowLocked(ctx, row)
		s.mu.Unlock()
		if why != "" && s.onUpdate != nil {
			s.onUpdate(why)
		}
		return s.reread(ctx, row)
	}
	if row.Status == "failed" && row.ChildAVSessionID != "" {
		requeued, err := s.store.RequeueFailedContinuation(ctx, row.ID, s.nowFn().UTC())
		if err != nil {
			return row, true, err
		}
		if requeued && s.onUpdate != nil {
			defer s.onUpdate("continuation_requeued")
		}
	}
	s.mu.Lock()
	delete(s.backoff, row.ID)
	s.mu.Unlock()
	s.mayHavePending.Store(true)
	if err := s.SyncOnce(ctx); err != nil {
		return row, true, err
	}
	return s.reread(ctx, row)
}

// reread returns row as it is now; found is false when it was deleted.
func (s *ContinuationSyncer) reread(ctx context.Context, row store.PendingContinuation) (_ store.PendingContinuation, found bool, err error) {
	rows, err := s.store.ListPendingContinuations(ctx)
	if err != nil {
		return row, true, err
	}
	for _, r := range rows {
		if r.ID == row.ID {
			return r, true, nil
		}
	}
	return store.PendingContinuation{}, false, nil
}

// rowWrittenSince reports whether row was created or last updated at or after t.
func rowWrittenSince(row store.PendingContinuation, t time.Time) bool {
	for _, raw := range []string{row.UpdatedAt, row.CreatedAt} {
		if raw == "" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil && !ts.Before(t) {
			return true
		}
	}
	return false
}

func detectLiveChildSession(reg *provider.Registry, sessPanes []tmux.Pane) *provider.DetectedSession {
	for _, cand := range rankSessionPanes(reg, sessPanes) {
		if cand.detected != nil && cand.detected.AVSessionID != "" {
			return cand.detected
		}
	}
	return nil
}

func pendingTimeoutSince(row store.PendingContinuation) (time.Time, bool) {
	for _, raw := range []string{row.ChildDetectedAt, row.UpdatedAt, row.CreatedAt} {
		if raw == "" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func pendingCreatedAt(row store.PendingContinuation) (time.Time, bool) {
	for _, raw := range []string{row.CreatedAt, row.UpdatedAt} {
		if raw == "" {
			continue
		}
		if ts, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}
