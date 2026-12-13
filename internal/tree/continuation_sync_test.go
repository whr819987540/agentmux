package tree

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/provider"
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

func TestContinuationSyncerClosedTmuxWithChildAVSessionID(t *testing.T) {
	t.Run("syncs_immediately_on_200", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var putPair string
		av := &mockAV{
			putFn: func(sessionID, prevID string) error {
				putPair = sessionID + "->" + prevID
				return nil
			},
		}
		id, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$90",
			TmuxSessionName:   "fast-exit",
			TmuxCreatedAt:     1000,
			AgentType:         "agy",
			ChildCID:          "fast-child",
			ChildAVSessionID:  "antigravity-cli:fast-child",
			ParentAVSessionID: "antigravity-cli:parent",
		})
		if err != nil {
			t.Fatal(err)
		}

		var gotReason string
		syncer := NewContinuationSyncer(st, av, &mockTmux{}, nil, func(reason string) { gotReason = reason })
		if err := syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if putPair != "antigravity-cli:fast-child->antigravity-cli:parent" {
			t.Fatalf("putPair = %q, want fast-child->parent", putPair)
		}
		if gotReason != "continuation_synced" {
			t.Fatalf("reason = %q, want continuation_synced", gotReason)
		}
		synced, _ := st.ListPendingContinuations(ctx, "synced")
		if len(synced) != 1 || synced[0].ID != id {
			t.Fatalf("expected closed tmux row synced, got %+v", synced)
		}
	})

	t.Run("retries_404_until_200_then_syncs", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		var attempts atomic.Int32
		av := &mockAV{
			putFn: func(sessionID, prevID string) error {
				if attempts.Add(1) == 1 {
					return &agentsview.APIError{StatusCode: 404, Message: "ingesting"}
				}
				return nil
			},
		}
		id, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$91",
			TmuxSessionName:   "closed-retry",
			TmuxCreatedAt:     1000,
			AgentType:         "agy",
			ChildCID:          "child-retry",
			ChildAVSessionID:  "antigravity-cli:child-retry",
			ParentAVSessionID: "antigravity-cli:parent",
		})
		if err != nil {
			t.Fatal(err)
		}

		now := time.Now().UTC().Add(2 * time.Minute)
		syncer := NewContinuationSyncer(st, av, &mockTmux{}, nil, nil)
		syncer.SetNowFunc(func() time.Time { return now })

		// Tick 1 (within 10m timeout): 404 keeps row pending.
		if err := syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		pending, _ := st.ListPendingContinuations(ctx, "pending")
		if len(pending) != 1 || pending[0].ID != id {
			t.Fatalf("expected closed row to stay pending after 404 within timeout, got %+v", pending)
		}

		// Tick 2 (still within timeout): 200 marks synced.
		now = now.Add(3 * time.Minute)
		if err := syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		synced, _ := st.ListPendingContinuations(ctx, "synced")
		if len(synced) != 1 || synced[0].ID != id {
			t.Fatalf("expected closed row synced on retry 200, got %+v", synced)
		}
	})

	t.Run("retries_404_then_times_out_and_handles_400_nil_av_and_pruning", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		av := &mockAV{
			putFn: func(sessionID, prevID string) error {
				if sessionID == "antigravity-cli:c-bad" {
					return &agentsview.APIError{StatusCode: 400, Message: "invalid parent"}
				}
				return &agentsview.APIError{StatusCode: 404, Message: "missing"}
			},
		}

		id404, _ := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$92",
			TmuxSessionName:   "closed-404",
			TmuxCreatedAt:     1000,
			AgentType:         "agy",
			ChildCID:          "c-404",
			ChildAVSessionID:  "antigravity-cli:c-404",
			ParentAVSessionID: "antigravity-cli:parent",
		})
		idBad, _ := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$93",
			TmuxSessionName:   "closed-400",
			TmuxCreatedAt:     1000,
			AgentType:         "agy",
			ChildCID:          "c-bad",
			ChildAVSessionID:  "antigravity-cli:c-bad",
			ParentAVSessionID: "antigravity-cli:parent",
		})
		idEmpty, _ := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$94",
			TmuxSessionName:   "closed-empty",
			TmuxCreatedAt:     1000,
			AgentType:         "agy",
			ParentAVSessionID: "antigravity-cli:parent",
		})

		now := time.Now().UTC().Add(2 * time.Minute)
		syncer := NewContinuationSyncer(st, av, &mockTmux{}, nil, nil)
		syncer.SetNowFunc(func() time.Time { return now })

		if err := syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		// Empty child pruned; 400 immediately failed; 404 still pending within timeout.
		pending, _ := st.ListPendingContinuations(ctx, "pending")
		if len(pending) != 1 || pending[0].ID != id404 {
			t.Fatalf("expected only id404 pending after tick 1, got %+v", pending)
		}
		failed, _ := st.ListPendingContinuations(ctx, "failed")
		if len(failed) != 1 || failed[0].ID != idBad {
			t.Fatalf("expected only idBad failed after tick 1, got %+v", failed)
		}
		all, _ := st.ListPendingContinuations(ctx, "pending", "failed", "synced")
		for _, r := range all {
			if r.ID == idEmpty {
				t.Fatalf("expected closed tmux without ChildAVSessionID (%d) pruned", idEmpty)
			}
		}

		// Advance past 10m timeout -> id404 now fails.
		now = now.Add(9 * time.Minute)
		if err := syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		failed, _ = st.ListPendingContinuations(ctx, "failed")
		if len(failed) != 2 {
			t.Fatalf("expected both idBad and timed-out id404 failed, got %+v", failed)
		}

		// Closed tmux with ChildAVSessionID when av == nil -> immediately marked failed.
		idNilAV, _ := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$95",
			TmuxSessionName:   "closed-nil-av",
			TmuxCreatedAt:     1000,
			AgentType:         "agy",
			ChildCID:          "c-nil",
			ChildAVSessionID:  "antigravity-cli:c-nil",
			ParentAVSessionID: "antigravity-cli:parent",
		})
		syncerNilAV := NewContinuationSyncer(st, nil, &mockTmux{}, nil, nil)
		if err := syncerNilAV.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		failed, _ = st.ListPendingContinuations(ctx, "failed")
		foundNilAV := false
		for _, r := range failed {
			if r.ID == idNilAV {
				foundNilAV = true
			}
		}
		if !foundNilAV {
			t.Fatalf("expected idNilAV (%d) marked failed when av == nil, failed=%+v", idNilAV, failed)
		}
	})

	t.Run("recycled_tmux_syncs_original_child_without_inspecting_new_panes", func(t *testing.T) {
		ctx := context.Background()
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()

		reg := makeTestAGYRegistry(t, map[int]string{101: "cid-new-session"})
		tm := &mockTmux{
			sessions: []tmux.Session{{ID: "$1", Name: "recycled", CreatedAt: 2000}},
			panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 101}},
		}
		var syncedChild string
		av := &mockAV{
			putFn: func(sessionID, prevID string) error {
				syncedChild = sessionID
				return nil
			},
		}
		if _, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID:     "$1",
			TmuxSessionName:   "orig",
			TmuxCreatedAt:     1000, // differs from live CreatedAt 2000
			AgentType:         "agy",
			ChildCID:          "cid-orig",
			ChildAVSessionID:  "antigravity-cli:cid-orig",
			ParentAVSessionID: "antigravity-cli:parent",
		}); err != nil {
			t.Fatal(err)
		}

		syncer := NewContinuationSyncer(st, av, tm, reg, nil)
		if err := syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if syncedChild != "antigravity-cli:cid-orig" {
			t.Fatalf("syncedChild = %q, want antigravity-cli:cid-orig (must not inspect recycled tmux panes)", syncedChild)
		}
	})
}

func TestContinuationSyncerNoChildTimeout(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{
		101: "",             // $1 never produces a child CID
		102: "late-arrival", // $2 produces a child CID even after 31m
	})
	tm := &mockTmux{
		sessions: []tmux.Session{
			{ID: "$1", Name: "stuck-shell", CreatedAt: 1000},
			{ID: "$2", Name: "late-agent", CreatedAt: 1001},
		},
		panes: []tmux.Pane{
			{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "zsh", PID: 101},
			{SessionID: "$2", PaneID: "%2", WindowActive: true, PaneActive: true, Command: "zsh", PID: 101},
		},
	}
	av := &mockAV{
		putFn: func(sessionID, prevID string) error { return nil },
	}

	idStuck, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$1",
		TmuxSessionName:   "stuck-shell",
		TmuxCreatedAt:     1000,
		AgentType:         "shell",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	idLate, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$2",
		TmuxSessionName:   "late-agent",
		TmuxCreatedAt:     1001,
		AgentType:         "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}

	var reasons []string
	now := time.Now().UTC().Add(20 * time.Minute)
	syncer := NewContinuationSyncer(st, av, tm, reg, func(reason string) {
		reasons = append(reasons, reason)
	})
	syncer.SetNowFunc(func() time.Time { return now })

	// Tick 1 at +20m (<= 30m defaultNoChildTimeout): both remain pending.
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 2 {
		t.Fatalf("expected both rows pending at +20m, got %+v", pending)
	}

	// Before tick 2 at +31m, $2 starts an agent with CID "late-arrival", while $1 still has no CID.
	tm.panes[1].Command = "agy"
	tm.panes[1].PID = 102
	now = now.Add(11 * time.Minute) // +31m > 30m

	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	failed, _ := st.ListPendingContinuations(ctx, "failed")
	if len(failed) != 1 || failed[0].ID != idStuck {
		t.Fatalf("expected idStuck (%d) failed on no-child timeout, got %+v", idStuck, failed)
	}
	if failed[0].ErrorMessage != "timed out waiting for child session ID" {
		t.Errorf("failed ErrorMessage = %q, want %q", failed[0].ErrorMessage, "timed out waiting for child session ID")
	}
	synced, _ := st.ListPendingContinuations(ctx, "synced")
	if len(synced) != 1 || synced[0].ID != idLate || synced[0].ChildAVSessionID != "antigravity-cli:late-arrival" {
		t.Fatalf("expected idLate (%d) detected & synced despite +31m elapsed, got %+v", idLate, synced)
	}
	if len(reasons) == 0 {
		t.Errorf("expected onUpdate callback to fire")
	}
}

func TestContinuationSyncerClaudeDerivedChildBareUUID(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const (
		parentAVID = "11111111-1111-4111-8111-111111111111"
		childUUID  = "22222222-2222-4222-8222-222222222222"
	)

	tmp := t.TempDir()
	procRoot := filepath.Join(tmp, "proc")
	cfgDir := filepath.Join(tmp, ".claude")
	pidDir := filepath.Join(procRoot, "701")
	if err := os.MkdirAll(filepath.Join(pidDir, "task", "701"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfgDir, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "comm"), []byte("2.1.336\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/home/u/.local/share/claude/versions/2.1.336", filepath.Join(pidDir, "exe")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("/home/u/.local/share/claude/versions/2.1.336\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pidDir, "environ"), []byte("CLAUDE_CONFIG_DIR="+cfgDir+"\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(cfgDir, "sessions", "701.json"),
		[]byte(`{"pid":701,"sessionId":"`+childUUID+`","cwd":"/tmp/proj"}`),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	reg := provider.NewRegistry(
		provider.NewAGYProvider(provider.AGYOptions{ProcRoot: procRoot}),
		provider.NewClaudeProviderWithOptions(provider.ClaudeOptions{ProcRoot: procRoot, ConfigDir: cfgDir}),
	)
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$70", Name: "claude-child-1", CreatedAt: 1000}},
		panes: []tmux.Pane{{
			SessionID: "$70", WindowID: "@70", WindowActive: true,
			PaneID: "%70", PaneActive: true, Command: "2.1.336", PID: 701, CWD: "/tmp/proj",
		}},
	}

	var gotSessionID, gotPrevID string
	av := &mockAV{
		putFn: func(sessionID, prevID string) error {
			gotSessionID = sessionID
			gotPrevID = prevID
			return nil
		},
	}

	rowID, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID:     "$70",
		TmuxSessionName:   "claude-child-1",
		TmuxCreatedAt:     1000,
		AgentType:         "claude",
		ProfileID:         "claude",
		ParentAVSessionID: parentAVID,
		Status:            "pending",
	})
	if err != nil {
		t.Fatal(err)
	}

	syncer := NewContinuationSyncer(st, av, tm, reg, nil)
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatalf("SyncOnce error = %v", err)
	}

	if gotSessionID != childUUID || gotPrevID != parentAVID {
		t.Fatalf("PutContinuation(%q, %q), want (%q, %q)", gotSessionID, gotPrevID, childUUID, parentAVID)
	}
	synced, err := st.ListPendingContinuations(ctx, "synced")
	if err != nil || len(synced) != 1 || synced[0].ID != rowID || synced[0].ChildAVSessionID != childUUID {
		t.Fatalf("expected claude pending row %d marked synced with bare child UUID, got %+v (err=%v)", rowID, synced, err)
	}
}
