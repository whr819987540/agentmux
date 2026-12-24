package state

import (
	"context"
	"encoding/json"
	"testing"
)

// drainTitles returns the number of queued tree_updated events and the titles of the
// queued titles_changed events.
func drainTitles(ch <-chan SSEEvent) (treeUpdated int, titles []SessionTitle) {
	for {
		select {
		case evt := <-ch:
			switch p := evt.Data.(type) {
			case TreeUpdatedPayload:
				treeUpdated++
			case TitlesChangedPayload:
				titles = append(titles, p.Titles...)
			}
		default:
			return treeUpdated, titles
		}
	}
}

// R4F-25: a title is not topology. Every poll that found a new title used to broadcast
// tree_updated, and every open page then fetched the whole tree again.
func TestR4F25_TitleChangeIsAnnouncedWithoutTreeUpdated(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()
	ft := &fakeTmux{captures: map[string]string{}}
	_, ch, cancel := m.Subscribe()
	defer cancel()

	agy := LiveSessionInfo{NodeKey: "av:antigravity-cli:c1", TmuxSessionID: "$1", TmuxCreatedAt: 100, TmuxSessionName: "p-1",
		AgentType: "agy", AVSessionID: "antigravity-cli:c1", Title: "p-1", Project: "p"}
	claude := LiveSessionInfo{NodeKey: "tmux:$2:200", TmuxSessionID: "$2", TmuxCreatedAt: 200, TmuxSessionName: "p-2",
		AgentType: "claude", Title: "p-2", Project: "p"}
	tick := func() (int, []SessionTitle) {
		t.Helper()
		m.PollTick(ctx, ft, []LiveSessionInfo{agy, claude})
		return drainTitles(ch)
	}

	if tree, titles := tick(); tree != 0 || len(titles) != 0 {
		t.Fatalf("first poll: %d tree_updated, titles %+v, want none", tree, titles)
	}

	// Both titles change: one event with the final titles, and trees built before it are stale.
	agy.Title, claude.Title = "Fix sync", "Review <draft>"
	seq := m.BroadcastSeq()
	tree, titles := tick()
	want := []SessionTitle{
		{NodeKey: "av:antigravity-cli:c1", TmuxSessionID: "$1", TmuxCreatedAt: 100, Title: "Fix sync"},
		{NodeKey: "tmux:$2:200", TmuxSessionID: "$2", TmuxCreatedAt: 200, Title: "Review <draft>"},
	}
	if tree != 0 || len(titles) != 2 || titles[0] != want[0] || titles[1] != want[1] {
		t.Fatalf("title change: %d tree_updated, titles %+v, want only %+v", tree, titles, want)
	}
	if m.BroadcastSeq() == seq {
		t.Fatal("BroadcastSeq did not move: a shared build with the old titles stays valid")
	}
	if tree, titles := tick(); tree != 0 || len(titles) != 0 {
		t.Fatalf("same titles again: %d tree_updated, titles %+v, want none", tree, titles)
	}

	// Anything structural, a new parent included, needs a new tree: it brings the title too.
	agy.Title, agy.AVParentChain = "Fix sync v2", "antigravity-cli:parent"
	if tree, titles := tick(); tree != 1 || len(titles) != 0 {
		t.Fatalf("new parent and title: %d tree_updated, titles %+v, want 1 tree_updated alone", tree, titles)
	}
	if tree, titles := tick(); tree != 0 || len(titles) != 0 {
		t.Fatalf("after tree_updated: %d tree_updated, titles %+v, want none", tree, titles)
	}

	// The same `$N` of another tmux server is another session, not a retitled one.
	claude.TmuxCreatedAt, claude.NodeKey, claude.Title = 999, "tmux:$2:999", "p-2"
	if tree, titles := tick(); tree != 1 || len(titles) != 0 {
		t.Fatalf("reused tmux id: %d tree_updated, titles %+v, want 1 tree_updated alone", tree, titles)
	}
}

// R4F-25: a Build that sees the title first must not swallow it, and a poll older than an
// applied snapshot must not announce the title it read.
func TestR4F25_BuildNeitherAbsorbsNorIsOvertakenByAnOldPoll(t *testing.T) {
	m := NewMachine(nil)
	ctx := context.Background()
	ft := &fakeTmux{captures: map[string]string{}}
	_, ch, cancel := m.Subscribe()
	defer cancel()

	at := func(title string) []LiveSessionInfo {
		return []LiveSessionInfo{{NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, TmuxSessionName: "p-1", AgentType: "agy", Title: title}}
	}
	m.PollTick(ctx, ft, at("one"))

	oldPoll := m.BeginLiveSnapshot()
	m.SyncLiveSessionsAt(m.BeginLiveSnapshot(), at("three")) // a Build that started later
	m.pollTick(ctx, ft, oldPoll, at("two"))
	if tree, titles := drainTitles(ch); tree != 0 || len(titles) != 0 {
		t.Fatalf("stale poll: %d tree_updated, titles %+v, want none", tree, titles)
	}
	m.PollTick(ctx, ft, at("three"))
	if tree, titles := drainTitles(ch); tree != 0 || len(titles) != 1 || titles[0].Title != "three" {
		t.Fatalf("poll after the build: %d tree_updated, titles %+v, want the new title", tree, titles)
	}
}

// The web client reads these field names (web/src/lib/types.ts SseTitlesChangedEvent).
func TestR4F25_TitlesChangedPayloadJSON(t *testing.T) {
	b, err := json.Marshal(TitlesChangedPayload{
		Titles:    []SessionTitle{{NodeKey: "tmux:$1:1", TmuxSessionID: "$1", TmuxCreatedAt: 1, Title: "t"}},
		Timestamp: "now",
	})
	const want = `{"titles":[{"node_key":"tmux:$1:1","tmux_session_id":"$1","tmux_created_at":1,"title":"t"}],"timestamp":"now"}`
	if err != nil || string(b) != want {
		t.Fatalf("payload = %s, %v, want %s", b, err, want)
	}
}
