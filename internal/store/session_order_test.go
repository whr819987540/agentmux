package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestSessionOrderPersistsAndResets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	roots := []SessionOrderEntry{{AVSessionID: "b"}, {TmuxSessionID: "$1", TmuxCreatedAt: 100}, {AVSessionID: "a", TmuxSessionID: "$2", TmuxCreatedAt: 200}}
	kids := []SessionOrderEntry{{AVSessionID: "k2"}, {AVSessionID: "k1"}}
	if err := st.SetSessionOrder(ctx, "", roots); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionOrder(ctx, "p", kids); err != nil {
		t.Fatal(err)
	}
	before := st.SessionOrder()
	if err := st.RecordSessionTitles(ctx, map[string]SessionTitle{"a": {Title: "A", AVDisplayName: "dn"}, "b": {Title: " "}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got, want := st.SessionOrder(), (SessionOrder{"": roots, "p": kids}); !reflect.DeepEqual(got, want) {
		t.Fatalf("after reopen: %v, want %v", got, want)
	}
	if got, ok := st.SessionTitle("a"); !ok || got != (SessionTitle{Title: "A", AVDisplayName: "dn"}) {
		t.Fatalf("title of a = %+v %v", got, ok)
	}
	if _, ok := st.SessionTitle("b"); ok {
		t.Fatal("a blank title must not be recorded")
	}

	if err := st.SetSessionOrder(ctx, "p", nil); err != nil {
		t.Fatal(err)
	}
	if got, want := st.SessionOrder(), (SessionOrder{"": roots}); !reflect.DeepEqual(got, want) {
		t.Fatalf("after reset: %v, want %v", got, want)
	}
	if len(before) != 2 {
		t.Fatalf("a snapshot handed out earlier changed: %v", before)
	}
}

func TestSyncSessionOrderFollowsIdentities(t *testing.T) {
	e := func(av, tmux string, created int64) SessionOrderEntry {
		return SessionOrderEntry{AVSessionID: av, TmuxSessionID: tmux, TmuxCreatedAt: created}
	}
	for _, tc := range []struct {
		name       string
		group      []SessionOrderEntry
		live, want []SessionOrderEntry
	}{
		{"conversation becomes known", []SessionOrderEntry{e("", "$1", 1), e("x", "", 0)}, []SessionOrderEntry{e("a", "$1", 1)}, []SessionOrderEntry{e("a", "$1", 1), e("x", "", 0)}},
		{"revived in another terminal", []SessionOrderEntry{e("a", "$1", 1), e("x", "", 0)}, []SessionOrderEntry{e("a", "$9", 9)}, []SessionOrderEntry{e("a", "$9", 9), e("x", "", 0)}},
		{"cleared: the new conversation takes the place", []SessionOrderEntry{e("a", "$1", 1), e("x", "", 0)}, []SessionOrderEntry{e("b", "$1", 1)}, []SessionOrderEntry{e("a", "", 0), e("b", "$1", 1), e("x", "", 0)}},
		{"terminal resumes a conversation of the group", []SessionOrderEntry{e("x", "", 0), e("", "$1", 1)}, []SessionOrderEntry{e("x", "$1", 1)}, []SessionOrderEntry{e("x", "$1", 1)}},
		{"terminal switches to a conversation of the group", []SessionOrderEntry{e("x", "", 0), e("a", "$1", 1)}, []SessionOrderEntry{e("x", "$1", 1)}, []SessionOrderEntry{e("x", "$1", 1), e("a", "", 0)}},
		{"recycled tmux ID of another generation", []SessionOrderEntry{e("", "$1", 1)}, []SessionOrderEntry{e("a", "$1", 2)}, nil},
		{"same conversation in two live terminals", []SessionOrderEntry{e("a", "$1", 1)}, []SessionOrderEntry{e("a", "$1", 1), e("a", "$2", 2)}, nil},
		{"agent exited to its shell", []SessionOrderEntry{e("a", "$1", 1)}, []SessionOrderEntry{e("", "$1", 1)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st, err := Open(filepath.Join(t.TempDir(), "state.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.SetSessionOrder(ctx, "p", tc.group); err != nil {
				t.Fatal(err)
			}
			if err := st.SyncSessionOrder(ctx, tc.live); err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if want == nil {
				want = tc.group
			}
			if got := st.SessionOrder()["p"]; !reflect.DeepEqual(got, want) {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
}

func TestSessionOrderRebindAndPrune(t *testing.T) {
	ctx := context.Background()
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SetSessionOrder(ctx, "", []SessionOrderEntry{
		{TmuxSessionID: "$1", TmuxCreatedAt: 1}, {TmuxSessionID: "$2", TmuxCreatedAt: 2}, {AVSessionID: "a"},
	}); err != nil {
		t.Fatal(err)
	}
	to := TmuxIdentity{TmuxSessionID: "$8", TmuxCreatedAt: 8}
	if err := st.RebindSessionOrder(ctx, TmuxIdentity{TmuxSessionID: "$1", TmuxCreatedAt: 1}, to); err != nil {
		t.Fatal(err)
	}
	if err := st.ObserveArchiveSession(ctx, SessionArchive{TmuxSessionID: "$8", TmuxCreatedAt: 8, SessionName: "s"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := st.PruneSessionOrder(ctx); err != nil {
		t.Fatal(err)
	}
	want := []SessionOrderEntry{{TmuxSessionID: "$8", TmuxCreatedAt: 8}, {AVSessionID: "a"}}
	if got := st.SessionOrder()[""]; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
