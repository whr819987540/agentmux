package tree

import (
	"context"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/store"
)

func countNotesStatements(stmts []string) int {
	n := 0
	for _, s := range stmts {
		if strings.Contains(s, "notes") {
			n++
		}
	}
	return n
}

// A note anchored before its session's AV ID was known gets the ID on the next poll;
// a note of a session that no longer exists keeps its tmux-only anchor. Afterwards
// polls skip the notes lookup entirely (statement budget, R3-L-23).
func TestNotesBackfillThenSettles(t *testing.T) {
	b, _, st, sqlc := newSQLPollEnv(t)
	ctx := context.Background()
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	live, err := st.CreateNote(ctx, store.NoteAnchor{TmuxSessionID: "$7", TmuxCreatedAt: 1007}, "live", "")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := st.CreateNote(ctx, store.NoteAnchor{TmuxSessionID: "$9", TmuxCreatedAt: 999}, "gone", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	gotLive, _ := st.GetNote(ctx, live.ID)
	if gotLive.Anchor.AVSessionID != "claude:cid-5007" {
		t.Fatalf("live note anchor = %+v, want av id claude:cid-5007", gotLive.Anchor)
	}
	gotGone, _ := st.GetNote(ctx, gone.ID)
	if gotGone.Anchor.AVSessionID != "" {
		t.Fatalf("stale note anchor = %+v, want no av id", gotGone.Anchor)
	}

	sqlc.start()
	for i := 0; i < 5; i++ {
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := countNotesStatements(sqlc.take()); n != 0 {
		t.Fatalf("settled polls ran %d notes statements, want 0", n)
	}
}

// While the anchored live session has no AV ID yet (a shell here), the lookup keeps
// running so the ID is picked up as soon as it appears.
func TestNotesBackfillKeepsWaitingForLiveSessionWithoutAVID(t *testing.T) {
	b, _, st, sqlc := newSQLPollEnv(t)
	ctx := context.Background()
	if _, err := st.CreateNote(ctx, store.NoteAnchor{TmuxSessionID: "$25", TmuxCreatedAt: 1025}, "shell", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	sqlc.start()
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countNotesStatements(sqlc.take()); n != 1 {
		t.Fatalf("poll ran %d notes statements, want 1 (still waiting)", n)
	}
}

// Notes that already carry an AV ID never cost a statement per poll.
func TestNotesWithAVIDCostNothingPerPoll(t *testing.T) {
	b, _, st, sqlc := newSQLPollEnv(t)
	ctx := context.Background()
	if _, err := st.CreateNote(ctx, store.NoteAnchor{AVSessionID: "claude:cid-5003", TmuxSessionID: "$3", TmuxCreatedAt: 1003}, "n", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	sqlc.start()
	for i := 0; i < 3; i++ {
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := countNotesStatements(sqlc.take()); n != 0 {
		t.Fatalf("polls ran %d notes statements, want 0", n)
	}
}
