package store

import (
	"context"
	"slices"
	"testing"
)

func TestRebindNotes(t *testing.T) {
	st := openNotesTestStore(t)
	ctx := context.Background()
	from := TmuxIdentity{TmuxSessionID: "$5", TmuxCreatedAt: 100}
	to := TmuxIdentity{TmuxSessionID: "$9", TmuxCreatedAt: 200}

	withAV, err := st.CreateNote(ctx, NoteAnchor{AVSessionID: "claude:a", TmuxSessionID: "$5", TmuxCreatedAt: 100}, "a", "")
	if err != nil {
		t.Fatal(err)
	}
	tmuxOnly, err := st.CreateNote(ctx, NoteAnchor{TmuxSessionID: "$5", TmuxCreatedAt: 100, Title: "s"}, "b", "")
	if err != nil {
		t.Fatal(err)
	}
	st.SettleNotesAVBackfill(st.NoteAnchorGen())

	if n, err := st.RebindNotes(ctx, TmuxIdentity{TmuxSessionID: "$5", TmuxCreatedAt: 101}, to); err != nil || n != 0 || st.notesAwaitAVID() {
		t.Fatalf("rebind of another generation = %d, %v (awaiting %v)", n, err, st.notesAwaitAVID())
	}
	if n, err := st.RebindNotes(ctx, from, to); err != nil || n != 2 {
		t.Fatalf("RebindNotes = %d, %v; want 2", n, err)
	}
	for _, want := range []struct {
		id     string
		anchor NoteAnchor
	}{
		{withAV.ID, NoteAnchor{AVSessionID: "claude:a", TmuxSessionID: "$9", TmuxCreatedAt: 200}},
		{tmuxOnly.ID, NoteAnchor{TmuxSessionID: "$9", TmuxCreatedAt: 200, Title: "s"}},
	} {
		n, err := st.GetNote(ctx, want.id)
		if err != nil || n.Anchor != want.anchor || n.Revision != 1 {
			t.Fatalf("note after rebind = %+v, %v; want anchor %+v at revision 1", n, err, want.anchor)
		}
	}
	ids, err := st.NotesAwaitingAVID(ctx)
	if err != nil || len(ids) != 1 || ids[0] != to {
		t.Fatalf("awaiting after rebind = %+v, %v", ids, err)
	}
}

// Notes are written while the poller works (the user, the startup auto-restore): a scan
// that started before the write must not end the backfill for the note (R4F-10).
func TestNotesAnchoredDuringAScanStayAwaiting(t *testing.T) {
	ctx := context.Background()
	from := TmuxIdentity{TmuxSessionID: "$5", TmuxCreatedAt: 100}
	to := TmuxIdentity{TmuxSessionID: "$9", TmuxCreatedAt: 200}
	anchor := NoteAnchor{TmuxSessionID: to.TmuxSessionID, TmuxCreatedAt: to.TmuxCreatedAt}

	for name, write := range map[string]func(st *Store, note *Note) error{
		"create": func(st *Store, _ *Note) error { _, err := st.CreateNote(ctx, anchor, "b", ""); return err },
		"re-anchor": func(st *Store, n *Note) error {
			_, err := st.UpdateNote(ctx, n.ID, n.Revision, NotePatch{Anchor: &anchor})
			return err
		},
		"restore": func(st *Store, _ *Note) error { _, err := st.RebindNotes(ctx, from, to); return err },
	} {
		t.Run(name, func(t *testing.T) {
			st := openNotesTestStore(t)
			note, err := st.CreateNote(ctx, NoteAnchor{TmuxSessionID: from.TmuxSessionID, TmuxCreatedAt: from.TmuxCreatedAt}, "a", "")
			if err != nil {
				t.Fatal(err)
			}

			scan := st.NoteAnchorGen()
			if ids, err := st.NotesAwaitingAVID(ctx); err != nil || len(ids) != 1 || ids[0] != from {
				t.Fatalf("awaiting = %+v, %v", ids, err)
			}
			if err := write(st, note); err != nil {
				t.Fatal(err)
			}
			st.SettleNotesAVBackfill(scan) // the scan found $5 gone

			next := st.NoteAnchorGen()
			if ids, err := st.NotesAwaitingAVID(ctx); err != nil || !slices.Contains(ids, to) {
				t.Fatalf("awaiting after the scan = %+v, %v; want the new session", ids, err)
			}
			st.SettleNotesAVBackfill(next)
			st.SettleNotesAVBackfill(scan) // a slower scan that started earlier
			if st.notesAwaitAVID() {
				t.Fatal("the next scan should settle the backfill")
			}
		})
	}
}
