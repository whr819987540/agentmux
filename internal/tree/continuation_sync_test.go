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

	syncer := NewContinuationSyncer(st, av, tm, reg, nil)
	syncer.SetNowFunc(func() time.Time { return time.Now().UTC().Add(15 * time.Minute) })

	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	failed, _ := st.ListPendingContinuations(ctx, "failed")
	if len(failed) != 2 {
		t.Fatalf("expected 2 failed rows (timeout + closed tmux), got %+v (ids %d, %d)", failed, idTimeout, idClosed)
	}
}
