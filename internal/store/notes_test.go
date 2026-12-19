package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func openNotesTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestNotesCRUDAndRevisions(t *testing.T) {
	st := openNotesTestStore(t)
	ctx := context.Background()

	if _, err := st.CreateNote(ctx, NoteAnchor{}, "x", ""); !errors.Is(err, ErrNoteAnchorRequired) {
		t.Fatalf("create without anchor err = %v, want ErrNoteAnchorRequired", err)
	}
	n, err := st.CreateNote(ctx, NoteAnchor{AVSessionID: "claude:a", Title: "  parent  "}, "  任务笔记\n第二行 ", "# 标题\n\n- [ ] todo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(n.ID, "nt_") || n.Revision != 1 || n.Title != "任务笔记 第二行" || n.Anchor.Title != "parent" {
		t.Fatalf("created note = %+v", n)
	}
	if n.Size != len("# 标题\n\n- [ ] todo") {
		t.Fatalf("size = %d", n.Size)
	}

	list, err := st.ListNotes(ctx)
	if err != nil || len(list) != 1 || list[0].ID != n.ID {
		t.Fatalf("list = %+v, %v", list, err)
	}

	content := "updated"
	up, err := st.UpdateNote(ctx, n.ID, 1, NotePatch{Content: &content})
	if err != nil || up.Revision != 2 || up.Content != "updated" {
		t.Fatalf("update = %+v, %v", up, err)
	}

	stale := "stale"
	cur, err := st.UpdateNote(ctx, n.ID, 1, NotePatch{Content: &stale})
	if !errors.Is(err, ErrNoteConflict) || cur == nil || cur.Content != "updated" || cur.Revision != 2 {
		t.Fatalf("stale update = %+v, %v", cur, err)
	}

	if _, err := st.UpdateNote(ctx, "nt_missing", 1, NotePatch{Content: &content}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update missing err = %v", err)
	}

	big := strings.Repeat("a", MaxNoteBytes+1)
	if _, err := st.UpdateNote(ctx, n.ID, 2, NotePatch{Content: &big}); !errors.Is(err, ErrNoteTooLarge) {
		t.Fatalf("big update err = %v", err)
	}
	if _, err := st.CreateNote(ctx, NoteAnchor{AVSessionID: "a"}, "", big); !errors.Is(err, ErrNoteTooLarge) {
		t.Fatalf("big create err = %v", err)
	}

	longTitle := strings.Repeat("长", MaxNoteTitleRunes+50)
	up, err = st.UpdateNote(ctx, n.ID, 2, NotePatch{Title: &longTitle})
	if err != nil || len([]rune(up.Title)) != MaxNoteTitleRunes {
		t.Fatalf("long title = %d runes, %v", len([]rune(up.Title)), err)
	}

	if err := st.DeleteNote(ctx, n.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteNote(ctx, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete err = %v", err)
	}
	if _, err := st.GetNote(ctx, n.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted err = %v", err)
	}
}

func TestNotesAwaitingAVFlagAndBackfill(t *testing.T) {
	st := openNotesTestStore(t)
	ctx := context.Background()

	if st.notesAwaitingAV.Load() {
		t.Fatal("empty store should not await AV IDs")
	}
	if _, err := st.CreateNote(ctx, NoteAnchor{AVSessionID: "claude:a"}, "a", ""); err != nil {
		t.Fatal(err)
	}
	if st.notesAwaitingAV.Load() {
		t.Fatal("a note with an AV ID should not set the flag")
	}
	tmuxOnly, err := st.CreateNote(ctx, NoteAnchor{TmuxSessionID: "$5", TmuxCreatedAt: 100}, "b", "")
	if err != nil {
		t.Fatal(err)
	}
	if !st.notesAwaitingAV.Load() {
		t.Fatal("a tmux-only note should set the flag")
	}
	ids, err := st.NotesAwaitingAVID(ctx)
	if err != nil || len(ids) != 1 || ids[0] != (TmuxIdentity{TmuxSessionID: "$5", TmuxCreatedAt: 100}) {
		t.Fatalf("awaiting = %+v, %v", ids, err)
	}
	// Another generation of $5 does not match.
	if n, err := st.BackfillNoteAVID(ctx, "$5", 200, "claude:b"); err != nil || n != 0 {
		t.Fatalf("other generation backfill = %d, %v", n, err)
	}
	if n, err := st.BackfillNoteAVID(ctx, "$5", 100, "claude:b"); err != nil || n != 1 {
		t.Fatalf("backfill = %d, %v", n, err)
	}
	got, _ := st.GetNote(ctx, tmuxOnly.ID)
	if got.Anchor.AVSessionID != "claude:b" || got.Revision != 1 {
		t.Fatalf("backfilled note = %+v", got)
	}
	ids, err = st.NotesAwaitingAVID(ctx)
	if err != nil || len(ids) != 0 {
		t.Fatalf("awaiting after backfill = %+v, %v", ids, err)
	}
	if st.notesAwaitingAV.Load() {
		t.Fatal("flag should clear once nothing awaits")
	}

	// Re-anchoring to a tmux-only session sets the flag again; Settle clears it.
	anchor := NoteAnchor{TmuxSessionID: "$6", TmuxCreatedAt: 1}
	if _, err := st.UpdateNote(ctx, tmuxOnly.ID, 1, NotePatch{Anchor: &anchor}); err != nil {
		t.Fatal(err)
	}
	if !st.notesAwaitingAV.Load() {
		t.Fatal("re-anchoring by tmux identity should set the flag")
	}
	st.SettleNotesAVBackfill()
	if ids, _ := st.NotesAwaitingAVID(ctx); ids != nil {
		t.Fatalf("settled store should skip the lookup, got %+v", ids)
	}
}

func TestNotesAwaitingFlagRestoredOnOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateNote(context.Background(), NoteAnchor{TmuxSessionID: "$1", TmuxCreatedAt: 1}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	st2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if !st2.notesAwaitingAV.Load() {
		t.Fatal("reopened store should know a note awaits an AV ID")
	}
}
