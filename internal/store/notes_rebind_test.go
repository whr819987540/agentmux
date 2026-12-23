package store

import (
	"context"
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
	st.SettleNotesAVBackfill()

	if n, err := st.RebindNotes(ctx, TmuxIdentity{TmuxSessionID: "$5", TmuxCreatedAt: 101}, to); err != nil || n != 0 || st.notesAwaitingAV.Load() {
		t.Fatalf("rebind of another generation = %d, %v (awaiting %v)", n, err, st.notesAwaitingAV.Load())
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

// The startup auto-restore runs while the poller works: a poll that listed the lost
// session's notes before they moved must not end the backfill for the new session.
func TestRebindNotesDuringAPollKeepsTheBackfill(t *testing.T) {
	st := openNotesTestStore(t)
	ctx := context.Background()
	from := TmuxIdentity{TmuxSessionID: "$5", TmuxCreatedAt: 100}
	to := TmuxIdentity{TmuxSessionID: "$9", TmuxCreatedAt: 200}
	if _, err := st.CreateNote(ctx, NoteAnchor{TmuxSessionID: "$5", TmuxCreatedAt: 100}, "a", ""); err != nil {
		t.Fatal(err)
	}

	if ids, err := st.NotesAwaitingAVID(ctx); err != nil || len(ids) != 1 || ids[0] != from {
		t.Fatalf("awaiting = %+v, %v", ids, err)
	}
	if _, err := st.RebindNotes(ctx, from, to); err != nil {
		t.Fatal(err)
	}
	st.SettleNotesAVBackfill() // the poll found $5 gone

	if ids, err := st.NotesAwaitingAVID(ctx); err != nil || len(ids) != 1 || ids[0] != to {
		t.Fatalf("awaiting after the poll = %+v, %v; want the new session", ids, err)
	}
	st.SettleNotesAVBackfill()
	if st.notesAwaitingAV.Load() {
		t.Fatal("the next poll should settle the backfill")
	}
}
