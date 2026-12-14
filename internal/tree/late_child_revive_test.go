package tree

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// AGY creates its conversation (and presence lock) only on the first prompt. A
// derived session whose first prompt came hours after the derive failed with "timed
// out waiting for child session ID" after 30 minutes and was never pushed when the
// conversation finally started, so AgentsView showed it as a root while AgentMux
// kept it under its parent with a red "!". The syncer now revives such a row once
// the pane shows the child, and pushes it.
func TestContinuationSyncerRevivesRowWhoseChildStartsAfterTheNoChildTimeout(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{
		101: "",         // agy running, waiting for its first prompt
		102: "late-cid", // the conversation the first prompt created
	})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "autodl-tmp-27", CreatedAt: 1000}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 101}},
	}
	ingested := false
	var puts []string
	av := &mockAV{putFn: func(sid, prev string) error {
		puts = append(puts, sid+"<-"+prev)
		if !ingested {
			return &agentsview.APIError{StatusCode: 404, Message: "not ingested yet"}
		}
		return nil
	}}
	id, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "autodl-tmp-27", TmuxCreatedAt: 1000, AgentType: "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}

	var reasons []string
	now := time.Now().UTC().Add(31 * time.Minute)
	syncer := NewContinuationSyncer(st, av, tm, reg, func(r string) { reasons = append(reasons, r) })
	syncer.SetNowFunc(func() time.Time { return now })

	// +31m without a first prompt: the no-child timeout fails the row.
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if failed, _ := st.ListPendingContinuations(ctx, "failed"); len(failed) != 1 || failed[0].ID != id {
		t.Fatalf("want the row failed on the no-child timeout, got %+v", failed)
	}
	// Still no prompt: nothing to push, but the live session keeps being watched.
	now = now.Add(time.Hour)
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(puts) != 0 {
		t.Fatalf("pushed before the child existed: %v", puts)
	}
	if !syncer.mayHavePending.Load() {
		t.Fatal("a live session whose row awaits its child must keep the syncer cycling")
	}

	// 2h40m after the derive the first prompt creates the conversation; AgentsView
	// has not ingested it yet.
	now = now.Add(70 * time.Minute)
	tm.panes[0].PID = 102
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 1 || pending[0].ID != id || pending[0].ChildAVSessionID != "antigravity-cli:late-cid" ||
		pending[0].ErrorMessage != "" || pending[0].ChildDetectedAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("want the row revived as pending with the late child, got %+v", pending)
	}
	if len(reasons) == 0 || reasons[len(reasons)-1] != "continuation_revived" {
		t.Fatalf("onUpdate reasons = %v, want continuation_revived last", reasons)
	}

	// The 404 window counts from the detection, not from the hours-old derive.
	now = now.Add(5 * time.Minute)
	ingested = true
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	synced, _ := st.ListPendingContinuations(ctx, "synced")
	if len(synced) != 1 || synced[0].ChildAVSessionID != "antigravity-cli:late-cid" {
		t.Fatalf("want the revived row synced, got %+v", synced)
	}
	want := "antigravity-cli:late-cid<-antigravity-cli:parent"
	if len(puts) != 2 || puts[0] != want || puts[1] != want {
		t.Fatalf("puts = %v, want two pushes of %s", puts, want)
	}
}

// Only a failure before any child was detected is revived, and only while the
// session lives: a row that failed with a child stays failed, a dead session's row
// waits untouched for a restore or the prune, and neither keeps idle polls busy.
func TestContinuationSyncerLeavesFinalFailuresAlone(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{101: "other-cid"})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "rejected", CreatedAt: 1000}},
		panes:    []tmux.Pane{{SessionID: "$1", PaneID: "%1", WindowActive: true, PaneActive: true, Command: "agy", PID: 101}},
	}
	var puts []string
	av := &mockAV{putFn: func(sid, prev string) error { puts = append(puts, sid); return nil }}

	withChild, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "rejected", TmuxCreatedAt: 1000, AgentType: "agy",
		ChildCID: "cid-404", ChildAVSessionID: "antigravity-cli:cid-404", ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	dead, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$9", TmuxSessionName: "lost", TmuxCreatedAt: 9000, AgentType: "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, withChild, "timed out waiting for agentsview ingestion (404)"); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, dead, "timed out waiting for child session ID"); err != nil {
		t.Fatal(err)
	}

	syncer := NewContinuationSyncer(st, av, tm, reg, nil)
	if err := syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(puts) != 0 {
		t.Fatalf("final failures pushed: %v", puts)
	}
	failed, _ := st.ListPendingContinuations(ctx, "failed")
	if len(failed) != 2 {
		t.Fatalf("want both rows still failed, got %+v", failed)
	}
	for _, r := range failed {
		if r.ID == withChild && r.ChildAVSessionID != "antigravity-cli:cid-404" {
			t.Fatalf("row that failed with a child was re-detected: %+v", r)
		}
	}
	if syncer.mayHavePending.Load() {
		t.Fatal("final failures must not keep the syncer cycling on every poll")
	}
}

// Build revives the row too, so the tree drops the red "!" as soon as it is
// fetched, and triggers the syncer to push.
func TestBuildRevivesRowThatFailedWaitingForItsChild(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := makeTestAGYRegistry(t, map[int]string{101: "late-cid"})
	tm := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "late", CreatedAt: 1000}},
		panes: []tmux.Pane{
			{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101},
		},
	}
	av := &mockAV{sessions: map[string]agentsview.Session{
		"antigravity-cli:parent": {ID: "antigravity-cli:parent", Agent: "antigravity-cli", DisplayName: "Parent"},
	}}
	id, err := st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$1", TmuxSessionName: "late", TmuxCreatedAt: 1000, AgentType: "agy",
		ParentAVSessionID: "antigravity-cli:parent",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPendingContinuationFailed(ctx, id, "timed out waiting for child session ID"); err != nil {
		t.Fatal(err)
	}

	var triggered int
	b := NewBuilder(tm, av, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
	b.SetOnPendingCIDCallback(func() { triggered++ })
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if triggered != 1 {
		t.Fatalf("onPendingCID triggered %d times, want 1", triggered)
	}
	pending, _ := st.ListPendingContinuations(ctx, "pending")
	if len(pending) != 1 || pending[0].ChildAVSessionID != "antigravity-cli:late-cid" {
		t.Fatalf("want the row revived with late-cid, got %+v", pending)
	}
	if len(res.Tree.Roots) != 1 || res.Tree.Roots[0].AVSessionID != "antigravity-cli:parent" {
		t.Fatalf("want Parent as the only root, got %+v", res.Tree.Roots)
	}
	var child *TreeNode
	for _, ch := range res.Tree.Roots[0].Children {
		if ch.AVSessionID == "antigravity-cli:late-cid" {
			child = ch
		}
	}
	if child == nil || !child.PendingSync || child.PendingStatus != "pending" {
		t.Fatalf("want late-cid under Parent marked pending, children = %+v", res.Tree.Roots[0].Children)
	}
}
