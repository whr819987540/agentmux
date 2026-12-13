package tree

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

func TestContinuationSyncer404RetryThen200And400Fail(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{
		101: "child-ok",
		102: "child-bad",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "ok-1", CreatedAt: 1000},
			{ID: "$2", Name: "bad-1", CreatedAt: 1000},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", PaneID: "%1", Command: "agy", PID: 101},
			{SessionID: "$2", PaneID: "%2", Command: "agy", PID: 102},
		},
	}

	var okAttempts atomic.Int32
	av := &mockAV{
		putFn: func(sessionID, prevID string) error {
			switch sessionID {
			case "antigravity-cli:child-ok":
				if okAttempts.Add(1) == 1 {
					return &agentsview.APIError{StatusCode: 404, Message: "not ingested yet"}
				}
				return nil
			case "antigravity-cli:child-bad":
				return &agentsview.APIError{StatusCode: 400, Message: "cycle detected"}
			default:
				return nil
			}
		},
	}

	idOK, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$1",
		TmuxSessionName:   "ok-1",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	idBad, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$2",
		TmuxSessionName:   "bad-1",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}

	var updates int
	syncer := NewContinuationSyncer(st, av, tm, reg, func(string) { updates++ })

	// First tick: child-ok detects cid, gets 404 -> stays pending; child-bad gets 400 -> failed
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pendingRows, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pendingRows) != 1 || pendingRows[0].ID != idOK || pendingRows[0].ChildAVSessionID != "antigravity-cli:child-ok" {
		t.Fatalf("unexpected pending rows after tick 1: %+v", pendingRows)
	}
	failedRows, _ := st.ListPendingContinuations(ctx, "failed")
	if len(failedRows) != 1 || failedRows[0].ID != idBad {
		t.Fatalf("unexpected failed rows after tick 1: %+v", failedRows)
	}

	// Second tick: child-ok gets 200 -> synced
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	syncedRows, _ := st.ListPendingContinuations(ctx, "synced")
	if len(syncedRows) != 1 || syncedRows[0].ID != idOK {
		t.Fatalf("unexpected synced rows after tick 2: %+v", syncedRows)
	}
	if updates < 2 {
		t.Errorf("expected at least 2 update callbacks, got %d", updates)
	}
}

func TestContinuationSyncerTimeoutAndClosedTmux(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{101: "c-timeout"})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "t-1", CreatedAt: 1000}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", Command: "agy", PID: 101}},
	}
	av := &mockAV{
		putFn: func(sessionID, prevID string) error {
			return &agentsview.APIError{StatusCode: 404, Message: "still missing"}
		},
	}

	idTimeout, _ := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$1",
		TmuxSessionName:   "t-1",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:p",
	})
	// $99 is already closed in tmux and had a child cid -> failed
	idClosed, _ := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$99",
		TmuxSessionName:   "closed-1",
		TmuxCreatedAt:     999,
		AgentType:         "agy",
		ChildCID:          "cid-99",
		ChildAVSessionID:  "antigravity-cli:cid-99",
		ParentAVSessionID: "antigravity-cli:p",
	})

	tDetect := time.Now().UTC().Add(15 * time.Minute)
	syncer := NewContinuationSyncer(st, av, tm, reg, nil)
	syncer.SetNowFunc(func() time.Time { return tDetect })

	// Tick 1 (15m after tmux creation): detects c-timeout and gets 404.
	// Must NOT immediately time out because timeout starts at child_detected_at, not created_at.
	// Closed $99 already had a child CID and is marked failed.
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 1 || pending[0].ID != idTimeout || pending[0].ChildDetectedAt == "" {
		t.Fatalf("expected idTimeout (%d) to remain pending on first detection, got %+v", idTimeout, pending)
	}
	failed, _ := st.ListPendingContinuations(ctx, "failed")
	if len(failed) != 1 || failed[0].ID != idClosed {
		t.Fatalf("expected only closed tmux (%d) failed after tick 1, got %+v", idClosed, failed)
	}

	// Tick 2 (11m after child_detected_at): still 404 -> now times out.
	syncer.SetNowFunc(func() time.Time { return tDetect.Add(11 * time.Minute) })
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	failed, _ = st.ListPendingContinuations(ctx, "failed")
	if len(failed) != 2 {
		t.Fatalf("expected 2 failed rows (timeout + closed tmux), got %+v (ids %d, %d)", failed, idTimeout, idClosed)
	}
}

func TestContinuationSyncerSwitchesPendingCIDAndResetsTimeout(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Three distinct PIDs simulate switching conversations inside the same tmux session.
	reg := makeTestAGYRegistry(t, map[int]string{
		101: "cid-1",
		102: "cid-2",
		103: "cid-3",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "fr-1", CreatedAt: 1000}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 101}},
	}

	var putCalls []string
	c2Ready := false
	av := &mockAV{
		putFn: func(sessionID, prevID string) error {
			putCalls = append(putCalls, sessionID+"->"+prevID)
			if sessionID == "antigravity-cli:cid-2" && c2Ready {
				return nil
			}
			return &agentsview.APIError{StatusCode: 404, Message: "not ingested yet"}
		},
	}

	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$1",
		TmuxSessionName:   "fr-1",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Add(20 * time.Minute)
	syncer := NewContinuationSyncer(st, av, tm, reg, nil)
	syncer.SetNowFunc(func() time.Time { return now })

	// Tick 1 at t+20m: detects cid-1 (404), stays pending (timeout starts at t+20m).
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 1 || pending[0].ChildAVSessionID != "antigravity-cli:cid-1" {
		t.Fatalf("unexpected pending after tick 1: %+v", pending)
	}

	// Tick 2 at t+28m (8m after cid-1): user restarts conversation -> pane now runs cid-2 (still 404).
	// Pending row must adopt cid-2 and reset child_detected_at to t+28m.
	now = now.Add(8 * time.Minute)
	tm.panes[0].PID = 102
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ = st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 1 || pending[0].ChildAVSessionID != "antigravity-cli:cid-2" {
		t.Fatalf("expected pending row to switch to cid-2, got %+v", pending)
	}
	if pending[0].ChildDetectedAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("expected ChildDetectedAt reset to %s, got %q", now.Format(time.RFC3339Nano), pending[0].ChildDetectedAt)
	}

	// Tick 3 at t+35m (15m after cid-1, only 7m after cid-2): cid-2 is still inside its fresh 10m window
	// and syncs cleanly once AgentsView ingests it.
	now = now.Add(7 * time.Minute)
	c2Ready = true
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	synced, _ := st.ListPendingContinuations(ctx, "synced")
	if len(synced) != 1 || synced[0].ChildAVSessionID != "antigravity-cli:cid-2" {
		t.Fatalf("expected cid-2 synced, got %+v", synced)
	}

	// Tick 4: after synced, switching to cid-3 in the same terminal must NOT re-link cid-3.
	callsBeforeC3 := len(putCalls)
	now = now.Add(1 * time.Minute)
	tm.panes[0].PID = 103
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(putCalls) != callsBeforeC3 {
		t.Fatalf("expected no PutContinuation after already synced, got calls: %v", putCalls)
	}
}

func TestContinuationSyncerSkipsSelfLoopOnPendingSwitch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{
		101: "parent",
		102: "child-real",
	})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "fr-1", CreatedAt: 1000}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 101}},
	}
	var syncedID string
	av := &mockAV{
		putFn: func(sessionID, prevID string) error {
			syncedID = sessionID
			return nil
		},
	}

	if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$1",
		TmuxSessionName:   "fr-1",
		TmuxCreatedAt:     1000,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	}); err != nil {
		t.Fatal(err)
	}

	syncer := NewContinuationSyncer(st, av, tm, reg, nil)

	// Tick 1: pane momentarily holds parent's own CID -> skip adopting self-loop.
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if syncedID != "" {
		t.Fatalf("expected no sync for self-loop parent CID, got %q", syncedID)
	}
	pending, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 1 || pending[0].ChildAVSessionID != "" {
		t.Fatalf("expected pending row untouched after self-loop, got %+v", pending)
	}

	// Tick 2: pane opens actual child CID -> adopts and syncs cleanly.
	tm.panes[0].PID = 102
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if syncedID != "antigravity-cli:child-real" {
		t.Fatalf("syncedID = %q, want antigravity-cli:child-real", syncedID)
	}
}
