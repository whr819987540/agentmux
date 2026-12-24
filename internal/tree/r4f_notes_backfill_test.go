package tree

import (
	"context"
	"testing"

	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// lateTmux runs after once, right after answering the next listing: what it does is
// newer than the snapshot the caller works with.
type lateTmux struct {
	*simTmux
	after func()
}

func (l *lateTmux) Run(ctx context.Context, args ...string) (string, error) {
	out, err := l.simTmux.Run(ctx, args...)
	if f := l.after; f != nil && args[0] == "list-panes" {
		l.after = nil
		f()
	}
	return out, err
}

// R4F-10: a session that appears while a poll is at work, and gets a note at once, is
// missing from the poll's tmux snapshot. The poll took it for a session that is gone
// and ended the backfill, so the note never got its conversation ID.
func TestR4F_NoteAnchoredDuringAPollIsBackfilledByTheNext(t *testing.T) {
	ctx := context.Background()
	fresh := store.TmuxIdentity{TmuxSessionID: "$40", TmuxCreatedAt: 1040}
	anchor := store.NoteAnchor{TmuxSessionID: fresh.TmuxSessionID, TmuxCreatedAt: fresh.TmuxCreatedAt}
	lost := store.NoteAnchor{TmuxSessionID: "$39", TmuxCreatedAt: 39}

	writes := map[string]func(st *store.Store, note *store.Note) error{
		"create": func(st *store.Store, note *store.Note) error {
			n, err := st.CreateNote(ctx, anchor, "new", "")
			if err == nil {
				*note = *n
			}
			return err
		},
		"re-anchor": func(st *store.Store, note *store.Note) error {
			_, err := st.UpdateNote(ctx, note.ID, note.Revision, store.NotePatch{Anchor: &anchor})
			return err
		},
		"restore": func(st *store.Store, _ *store.Note) error {
			_, err := st.RebindNotes(ctx, store.TmuxIdentity{TmuxSessionID: lost.TmuxSessionID, TmuxCreatedAt: lost.TmuxCreatedAt}, fresh)
			return err
		},
	}
	scans := map[string]func(b *Builder) error{
		"poll":  func(b *Builder) error { _, err := b.PollLiveSessions(ctx); return err },
		"build": func(b *Builder) error { _, err := b.Build(ctx, true); return err },
	}
	for scanName, scan := range scans {
		for writeName, write := range writes {
			t.Run(scanName+"/"+writeName, func(t *testing.T) {
				b, sim, st, sqlc := newSQLPollEnv(t)
				late := &lateTmux{simTmux: sim}
				b.tmux = tmux.NewClientWithRunner(late, "tmux", "")
				note, err := st.CreateNote(ctx, lost, "old", "")
				if err != nil {
					t.Fatal(err)
				}
				if err := scan(b); err != nil {
					t.Fatal(err)
				}

				late.after = func() {
					pane := map[string]string{}
					for k, v := range sim.panes[0] {
						pane[k] = v
					}
					pane["session_id"], pane["session_name"], pane["session_created"] = "$40", "s-40", "1040"
					pane["window_id"], pane["pane_id"], pane["pane_pid"] = "@40", "%40", "5040"
					sim.panes = append(sim.panes, pane)
					if err := write(st, note); err != nil {
						t.Error(err)
					}
				}
				for i := 0; i < 2; i++ {
					if err := scan(b); err != nil {
						t.Fatal(err)
					}
				}
				got, err := st.GetNote(ctx, note.ID)
				if err != nil || got.Anchor.TmuxSessionID != "$40" || got.Anchor.AVSessionID != "claude:cid-5040" {
					t.Fatalf("note after two scans = %+v, %v; want $40 with claude:cid-5040", got, err)
				}

				// Settled again: no statement per scan (R3-L-23).
				sqlc.start()
				for i := 0; i < 3; i++ {
					if err := scan(b); err != nil {
						t.Fatal(err)
					}
				}
				if n := countNotesStatements(sqlc.take()); n != 0 {
					t.Fatalf("settled scans ran %d notes statements, want 0", n)
				}
			})
		}
	}
}
