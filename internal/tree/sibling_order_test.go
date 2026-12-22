package tree

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// orderEnv is a parent "p" with the children a..d, all live AGY conversations. PIDs are
// 1000 + the index in orderCIDs, tmux sessions "$<index>".
type orderEnv struct {
	t  *testing.T
	b  *Builder
	st *store.Store
	tm *mockTmux
	av *mockAVWithChildren
}

var orderCIDs = []string{"p", "a", "b", "c", "d", "e", "other"}

func orderAV(cid string) string { return "antigravity-cli:" + cid }

func newOrderEnv(t *testing.T) *orderEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	pids := map[int]string{}
	av := &mockAVWithChildren{mockAV: &mockAV{sessions: map[string]agentsview.Session{}}}
	for i, cid := range orderCIDs {
		pids[1000+i] = cid
	}
	env := &orderEnv{t: t, st: st, tm: &mockTmux{}, av: av}
	env.b = NewBuilder(env.tm, av, st, makeTestAGYRegistry(t, pids), &config.ProjectRegistry{}, state.NewMachine(nil))
	for i := range orderCIDs[:5] {
		env.start(i, "")
	}
	return env
}

func (e *orderEnv) start(i int, name string) {
	id, cid := string(rune('0'+i)), orderCIDs[i]
	if _, known := e.av.sessions[orderAV(cid)]; !known {
		e.av.sessions[orderAV(cid)] = agentsview.Session{ID: orderAV(cid), Agent: "antigravity-cli", DisplayName: "t-" + cid, Project: "proj"}
		if cid != "p" && cid != "other" {
			e.av.continuations = append(e.av.continuations, agentsview.Continuation{SessionID: orderAV(cid), PreviousSessionID: orderAV("p")})
		}
	}
	if name == "" {
		name = "proj-" + id
	}
	e.tm.sessions = append(e.tm.sessions, tmux.Session{ID: "$" + id, Name: name, CreatedAt: int64(100 + i), CCProject: "proj"})
	e.tm.panes = append(e.tm.panes, tmux.Pane{SessionID: "$" + id, PaneID: "%" + id, WindowActive: true, PaneActive: true, Command: "agy", PID: 1000 + i, CWD: "/work/proj"})
}

func (e *orderEnv) kill(i int) {
	id := "$" + string(rune('0'+i))
	sessions, panes := []tmux.Session{}, []tmux.Pane{}
	for j, s := range e.tm.sessions {
		if s.ID != id {
			sessions, panes = append(sessions, s), append(panes, e.tm.panes[j])
		}
	}
	e.tm.sessions, e.tm.panes = sessions, panes
}

func (e *orderEnv) build() *TreeResponse {
	e.t.Helper()
	res, err := e.b.BuildWithOptions(context.Background(), BuildOptions{Refresh: true, IncludeExitedChildren: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Tree
}

func titles(nodes []*TreeNode) string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.Title
		if n.Kind == "ghost" {
			out[i] += "†"
		}
	}
	return strings.Join(out, " ")
}

func (e *orderEnv) wantChildren(when, want string) []*TreeNode {
	e.t.Helper()
	roots := e.build().Roots
	if len(roots) == 0 || roots[0].Title != "t-p" {
		e.t.Fatalf("%s: roots = %s", when, titles(roots))
	}
	if got := titles(roots[0].Children); got != want {
		e.t.Fatalf("%s: children = %q, want %q", when, got, want)
	}
	return roots[0].Children
}

func (e *orderEnv) move(key, target string, before bool) {
	e.t.Helper()
	if err := e.b.MoveSibling(context.Background(), key, target, before); err != nil {
		e.t.Fatalf("move %s: %v", key, err)
	}
}

func key(cid string) string { return "av:" + orderAV(cid) }

func TestDestroyedSessionKeepsItsPlaceAndTitle(t *testing.T) {
	e := newOrderEnv(t)
	e.wantChildren("all live", "t-a t-b t-c t-d")
	e.kill(2)
	e.wantChildren("b destroyed", "t-a t-b† t-c t-d")
	e.start(2, "")
	e.wantChildren("b revived", "t-a t-b t-c t-d")

	// A terminal named by hand shows that name, not the AgentsView one; so does its node
	// afterwards, or it would jump to where the other title sorts.
	e.kill(2)
	e.start(2, "t-cc")
	e.wantChildren("b named by hand", "t-a t-c t-cc t-d")
	e.kill(2)
	e.wantChildren("named b destroyed", "t-a t-c t-cc† t-d")

	// Renamed in AgentsView afterwards: the new name counts.
	s := e.av.sessions[orderAV("b")]
	s.DisplayName = "t-0"
	e.av.sessions[s.ID] = s
	e.wantChildren("b renamed after its exit", "t-0† t-a t-c t-d")
}

func TestManualSiblingOrder(t *testing.T) {
	ctx := context.Background()
	e := newOrderEnv(t)
	for _, n := range e.wantChildren("default", "t-a t-b t-c t-d") {
		if n.ManualOrder {
			t.Fatalf("%s marked as arranged", n.Title)
		}
	}
	e.move(key("b"), key("a"), false) // already there
	if got := e.st.SessionOrder(); len(got) != 0 {
		t.Fatalf("a move that changes nothing froze the group: %v", got)
	}

	e.move(key("d"), key("b"), true)
	for _, n := range e.wantChildren("d before b", "t-a t-d t-b t-c") {
		if !n.ManualOrder {
			t.Fatalf("%s not marked as arranged", n.Title)
		}
	}
	e.move("tmux:$1:101", key("c"), false) // a key from before the conversation was known
	e.wantChildren("a after c", "t-d t-b t-c t-a")

	e.kill(4)
	e.kill(3)
	e.wantChildren("d and c destroyed", "t-d† t-b t-c† t-a")
	// A client that hides exited sessions moves b behind a: c stays between.
	e.move(key("a"), key("b"), true)
	e.wantChildren("a before b", "t-d† t-a t-b t-c†")

	e.start(5, "")
	e.wantChildren("a session joins", "t-d† t-a t-b t-c† t-e")
	e.start(4, "")
	e.wantChildren("d revived", "t-d t-a t-b t-c† t-e")

	if err := e.b.ResetSiblingOrder(ctx, key("a")); err != nil {
		t.Fatal(err)
	}
	e.wantChildren("reset", "t-a t-b t-c† t-d t-e")

	e.start(6, "")
	if err := e.b.MoveSibling(ctx, key("a"), key("other"), true); !errors.Is(err, ErrNotSiblings) {
		t.Fatalf("move beside a root: %v", err)
	}
	for _, keys := range [][2]string{{"av:gone", key("a")}, {key("a"), "av:gone"}, {"", key("a")}} {
		if err := e.b.MoveSibling(ctx, keys[0], keys[1], true); !errors.Is(err, ErrOrderNodeNotFound) {
			t.Fatalf("move %v: %v", keys, err)
		}
	}
}

// A child that is not in the tree right now (here: collapsed) does not lose its place
// when its siblings are arranged meanwhile.
func TestReorderKeepsPlaceOfAbsentSiblings(t *testing.T) {
	ctx := context.Background()
	e := newOrderEnv(t)
	e.move(key("d"), key("a"), true)
	e.wantChildren("d first", "t-d t-a t-b t-c")
	if err := e.st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$1", TmuxCreatedAt: 101}); err != nil {
		t.Fatal(err)
	}
	e.wantChildren("a collapsed", "t-d t-b t-c")
	e.move(key("c"), key("b"), true)
	e.wantChildren("c before b", "t-d t-c t-b")
	if err := e.st.UnhideSession(ctx, "$1"); err != nil {
		t.Fatal(err)
	}
	e.wantChildren("a restored", "t-d t-a t-c t-b")
}

// Destroying a whole tree moves it from Roots to the exited trees of its workspace;
// OrderIndex keeps its place among the live ones.
func TestRootOrderSpansExitedWorkspaceTrees(t *testing.T) {
	ctx := context.Background()
	e := newOrderEnv(t)
	e.start(6, "")
	if _, err := e.st.CreateWorkspace(ctx, store.Workspace{Name: "ws", Members: []store.WorkspaceMember{
		{MemberKey: key("other"), AVSessionID: orderAV("other"), TmuxSessionID: "$6", TmuxCreatedAt: 106},
		{MemberKey: key("p"), AVSessionID: orderAV("p"), TmuxSessionID: "$0", TmuxCreatedAt: 100},
	}}); err != nil {
		t.Fatal(err)
	}
	check := func(when, wantRoots string, wantIndex map[string]int) {
		t.Helper()
		tr := e.build()
		if got := titles(tr.Roots); got != wantRoots {
			t.Fatalf("%s: roots = %q, want %q", when, got, wantRoots)
		}
		got := map[string]int{}
		for _, n := range tr.Roots {
			got[n.Title] = n.OrderIndex
		}
		for _, it := range tr.InactiveWorkspaceTrees {
			got[it.Root.Title] = it.Root.OrderIndex
		}
		for title, i := range wantIndex {
			if got[title] != i {
				t.Fatalf("%s: order_index = %v, want %v", when, got, wantIndex)
			}
		}
	}
	check("live", "t-other t-p", map[string]int{"t-other": 1, "t-p": 2})
	e.kill(6)
	check("other destroyed", "t-p", map[string]int{"t-other": 1, "t-p": 2})
	e.move(key("p"), key("other"), true)
	check("p moved up", "t-p", map[string]int{"t-p": 1, "t-other": 2})
	e.start(6, "")
	check("other revived", "t-p t-other", map[string]int{"t-p": 1, "t-other": 2})
}

func TestManualOrderAndTitlesCostNoSteadyStatements(t *testing.T) {
	b, _, st, sqlc := newSQLPollEnv(t)
	ctx := context.Background()
	if err := st.SetSessionOrder(ctx, "", []store.SessionOrderEntry{{TmuxSessionID: "$7", TmuxCreatedAt: 1007}, {AVSessionID: "gone"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := st.SessionOrder()[""][0].AVSessionID; got != "claude:cid-5007" {
		t.Fatalf("arranged session has conversation %q", got)
	}
	sqlc.start()
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	for _, s := range sqlc.take() {
		if strings.Contains(s, "session_order") || strings.Contains(s, "session_titles") {
			t.Fatalf("a steady poll ran: %s", s)
		}
	}
}
