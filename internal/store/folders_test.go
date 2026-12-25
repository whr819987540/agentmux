package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestFolders_CRUDNestingDissolveAndReorder(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Empty name rejected.
	if _, err := st.CreateFolder(ctx, SessionFolder{Name: "   "}); !errors.Is(err, ErrFolderNameRequired) {
		t.Fatalf("empty name err = %v, want ErrFolderNameRequired", err)
	}

	// Create root folders + nested root subfolder.
	fRootA, err := st.CreateFolder(ctx, SessionFolder{
		Name:               "前端",
		Color:              "#6E8EFB",
		CreatedWorkspaceID: "ws_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if fRootA.ID == "" || fRootA.Color != "#6e8efb" || !fRootA.Scope.IsRoot() || fRootA.SortOrder != 1 {
		t.Fatalf("fRootA = %+v", fRootA)
	}
	fRootB, err := st.CreateFolder(ctx, SessionFolder{Name: "后端", Color: "invalid-css"})
	if err != nil {
		t.Fatal(err)
	}
	if fRootB.Color != "" || fRootB.SortOrder != 2 {
		t.Fatalf("fRootB = %+v", fRootB)
	}
	fRootSub, err := st.CreateFolder(ctx, SessionFolder{
		Name:           "组件库",
		ParentFolderID: fRootA.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fRootSub.ParentFolderID != fRootA.ID || !fRootSub.Scope.IsRoot() {
		t.Fatalf("fRootSub = %+v", fRootSub)
	}

	// Create in-tree folders (and nested child folder inheriting parent scope).
	fTreeA, err := st.CreateFolder(ctx, SessionFolder{
		Name:  "排查分支",
		Scope: FolderScope{AVSessionID: "av-parent", TmuxSessionID: "$1", TmuxCreatedAt: 100},
	})
	if err != nil {
		t.Fatal(err)
	}
	fTreeSub, err := st.CreateFolder(ctx, SessionFolder{
		Name:           "复现脚本",
		ParentFolderID: fTreeA.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if fTreeSub.Scope.AVSessionID != "av-parent" || fTreeSub.ParentFolderID != fTreeA.ID {
		t.Fatalf("fTreeSub did not inherit parent scope: %+v", fTreeSub)
	}

	// Cross-scope parent rejected on create and update.
	if _, err := st.CreateFolder(ctx, SessionFolder{
		Name:           "mismatch",
		Scope:          FolderScope{AVSessionID: "av-other"},
		ParentFolderID: fTreeA.ID,
	}); !errors.Is(err, ErrFolderScopeMismatch) {
		t.Fatalf("cross-scope create err = %v, want ErrFolderScopeMismatch", err)
	}
	if _, err := st.UpdateFolder(ctx, fTreeA.ID, FolderPatch{ParentFolderID: &fRootA.ID}); !errors.Is(err, ErrFolderScopeMismatch) {
		t.Fatalf("cross-scope move err = %v, want ErrFolderScopeMismatch", err)
	}

	// Self-cycle and ancestor-cycle rejected.
	if _, err := st.UpdateFolder(ctx, fRootA.ID, FolderPatch{ParentFolderID: &fRootA.ID}); !errors.Is(err, ErrFolderCycle) {
		t.Fatalf("self cycle err = %v, want ErrFolderCycle", err)
	}
	if _, err := st.UpdateFolder(ctx, fRootA.ID, FolderPatch{ParentFolderID: &fRootSub.ID}); !errors.Is(err, ErrFolderCycle) {
		t.Fatalf("descendant cycle err = %v, want ErrFolderCycle", err)
	}

	// Reorder root siblings: put fRootB before fRootA.
	if err := st.ReorderFolder(ctx, fRootB.ID, fRootA.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := st.ReorderFolder(ctx, fRootSub.ID, fRootA.ID, true); !errors.Is(err, ErrFolderNotSiblings) {
		t.Fatalf("non-sibling reorder err = %v, want ErrFolderNotSiblings", err)
	}
	snap := st.ListFolders()
	var rootTopIDs []string
	for _, f := range snap.Folders {
		if f.Scope.IsRoot() && f.ParentFolderID == "" {
			rootTopIDs = append(rootTopIDs, f.ID)
		}
	}
	if len(rootTopIDs) != 2 || rootTopIDs[0] != fRootB.ID || rootTopIDs[1] != fRootA.ID {
		t.Fatalf("root order after reorder = %v, want [%s %s]", rootTopIDs, fRootB.ID, fRootA.ID)
	}

	// Assign sessions to folders (single-folder invariant).
	refS1 := FolderSessionRef{AVSessionID: "av-s1", TmuxSessionID: "$10", TmuxCreatedAt: 1000}
	if err := st.AssignSessionFolder(ctx, fRootSub.ID, refS1); err != nil {
		t.Fatal(err)
	}
	if err := st.AssignSessionFolder(ctx, fRootSub.ID, FolderSessionRef{AVSessionID: "av-s2"}); err != nil {
		t.Fatal(err)
	}
	// Moving av-s2 to fRootB replaces its previous membership.
	if err := st.AssignSessionFolder(ctx, fRootB.ID, FolderSessionRef{AVSessionID: "av-s2"}); err != nil {
		t.Fatal(err)
	}
	snap = st.ListFolders()
	if len(snap.Items) != 2 {
		t.Fatalf("items = %+v, want 2", snap.Items)
	}

	// Delete nested folder fRootSub -> promotes av-s1 up to fRootA!
	if err := st.DeleteFolder(ctx, fRootSub.ID); err != nil {
		t.Fatal(err)
	}
	snap = st.ListFolders()
	var s1Folder string
	for _, it := range snap.Items {
		if it.AVSessionID == "av-s1" {
			s1Folder = it.FolderID
		}
	}
	if s1Folder != fRootA.ID {
		t.Fatalf("av-s1 folder after deleting child folder = %q, want %q", s1Folder, fRootA.ID)
	}

	// Delete top-level folder fRootA -> releases av-s1 to ungrouped!
	if err := st.DeleteFolder(ctx, fRootA.ID); err != nil {
		t.Fatal(err)
	}
	snap = st.ListFolders()
	for _, it := range snap.Items {
		if it.AVSessionID == "av-s1" {
			t.Fatalf("av-s1 should be ungrouped after deleting top folder, got %+v", it)
		}
	}

	// Verify persistence across DB reopen.
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	snap2 := st2.ListFolders()
	if len(snap2.Folders) != 3 || len(snap2.Items) != 1 || snap2.Items[0].AVSessionID != "av-s2" {
		t.Fatalf("after reopen snap = %+v", snap2)
	}
}

func TestFolders_SyncRebindClearAndPrune(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Create an in-tree folder anchored by tmux identity only (before AV discovery).
	fInTree, err := st.CreateFolder(ctx, SessionFolder{
		Name:  "子任务",
		Scope: FolderScope{TmuxSessionID: "$5", TmuxCreatedAt: 500},
	})
	if err != nil {
		t.Fatal(err)
	}
	fRoot, err := st.CreateFolder(ctx, SessionFolder{Name: "工作"})
	if err != nil {
		t.Fatal(err)
	}
	// Assign a brand-new tmux-only session and a ghost AV session.
	if err := st.AssignSessionFolder(ctx, fRoot.ID, FolderSessionRef{TmuxSessionID: "$6", TmuxCreatedAt: 600}); err != nil {
		t.Fatal(err)
	}
	if err := st.AssignSessionFolder(ctx, fRoot.ID, FolderSessionRef{AVSessionID: "av-revived"}); err != nil {
		t.Fatal(err)
	}
	if err := st.AssignSessionFolder(ctx, fInTree.ID, FolderSessionRef{AVSessionID: "av-child", TmuxSessionID: "$8", TmuxCreatedAt: 800}); err != nil {
		t.Fatal(err)
	}

	// SyncFolders discovers AV IDs for $5 (folder scope) and $6 (item), and revives av-revived on $7.
	changed, err := st.SyncFolders(ctx, []SessionOrderEntry{
		{AVSessionID: "av-parent", TmuxSessionID: "$5", TmuxCreatedAt: 500},
		{AVSessionID: "av-new", TmuxSessionID: "$6", TmuxCreatedAt: 600},
		{AVSessionID: "av-revived", TmuxSessionID: "$7", TmuxCreatedAt: 700},
	})
	if err != nil || !changed {
		t.Fatalf("SyncFolders = (%v, %v), want (true, nil)", changed, err)
	}
	// Steady-state sync reports changed=false.
	changed2, err := st.SyncFolders(ctx, []SessionOrderEntry{
		{AVSessionID: "av-parent", TmuxSessionID: "$5", TmuxCreatedAt: 500},
		{AVSessionID: "av-new", TmuxSessionID: "$6", TmuxCreatedAt: 600},
		{AVSessionID: "av-revived", TmuxSessionID: "$7", TmuxCreatedAt: 700},
	})
	if err != nil || changed2 {
		t.Fatalf("second SyncFolders = (%v, %v), want (false, nil)", changed2, err)
	}

	snap := st.ListFolders()
	foundScopeAV := ""
	for _, f := range snap.Folders {
		if f.ID == fInTree.ID {
			foundScopeAV = f.Scope.AVSessionID
		}
	}
	if foundScopeAV != "av-parent" {
		t.Fatalf("backfilled scope av = %q, want av-parent", foundScopeAV)
	}

	// /clear on $6: new conversation av-after-clear joins fRoot, old av-new keeps fRoot without tmux.
	changed3, err := st.SyncFolders(ctx, []SessionOrderEntry{
		{AVSessionID: "av-after-clear", TmuxSessionID: "$6", TmuxCreatedAt: 600},
	})
	if err != nil || !changed3 {
		t.Fatalf("/clear SyncFolders = (%v, %v), want (true, nil)", changed3, err)
	}
	snap = st.ListFolders()
	var oldItem, newItem *SessionFolderItem
	for i := range snap.Items {
		if snap.Items[i].AVSessionID == "av-new" {
			oldItem = &snap.Items[i]
		}
		if snap.Items[i].AVSessionID == "av-after-clear" {
			newItem = &snap.Items[i]
		}
	}
	if oldItem == nil || oldItem.TmuxSessionID != "" || newItem == nil || newItem.FolderID != fRoot.ID || newItem.TmuxSessionID != "$6" {
		t.Fatalf("unexpected /clear items: old=%+v new=%+v", oldItem, newItem)
	}

	// ClearSessionFolderOutsideScope keeps membership when target scope matches, clears when different.
	removed, err := st.ClearSessionFolderOutsideScope(ctx, FolderSessionRef{AVSessionID: "av-child"}, "av-parent")
	if err != nil || removed {
		t.Fatalf("same-scope ClearSessionFolderOutsideScope = (%v, %v), want (false, nil)", removed, err)
	}
	removed, err = st.ClearSessionFolderOutsideScope(ctx, FolderSessionRef{AVSessionID: "av-child"}, "av-other-parent")
	if err != nil || !removed {
		t.Fatalf("cross-scope ClearSessionFolderOutsideScope = (%v, %v), want (true, nil)", removed, err)
	}

	// RebindFolders moves both scope tmux identity and member tmux identity.
	if err := st.AssignSessionFolder(ctx, fRoot.ID, FolderSessionRef{TmuxSessionID: "$5", TmuxCreatedAt: 500}); err != nil {
		t.Fatal(err)
	}
	moved, err := st.RebindFolders(ctx, TmuxIdentity{TmuxSessionID: "$5", TmuxCreatedAt: 500}, TmuxIdentity{TmuxSessionID: "$55", TmuxCreatedAt: 5500})
	if err != nil || moved < 2 {
		t.Fatalf("RebindFolders = (%d, %v), want >=2", moved, err)
	}

	// PruneFolders drops tmux-only items missing from session_archive, keeps AV items and folders.
	if err := st.AssignSessionFolder(ctx, fRoot.ID, FolderSessionRef{TmuxSessionID: "$99", TmuxCreatedAt: 9900}); err != nil {
		t.Fatal(err)
	}
	if err := st.PruneFolders(ctx); err != nil {
		t.Fatal(err)
	}
	snap = st.ListFolders()
	for _, it := range snap.Items {
		if it.TmuxSessionID == "$99" {
			t.Fatalf("stale tmux-only item $99 should have been pruned: %+v", it)
		}
	}
	if len(snap.Folders) != 2 {
		t.Fatalf("folders must never be pruned: got %d", len(snap.Folders))
	}
}
