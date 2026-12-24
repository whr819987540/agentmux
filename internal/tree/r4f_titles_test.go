package tree

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// drainTreeEvents returns the number of queued tree_updated events and the titles of the
// queued titles_changed events.
func drainTreeEvents(ch <-chan state.SSEEvent) (treeUpdated int, titles []state.SessionTitle) {
	for {
		select {
		case evt := <-ch:
			switch p := evt.Data.(type) {
			case state.TreeUpdatedPayload:
				treeUpdated++
			case state.TitlesChangedPayload:
				titles = append(titles, p.Titles...)
			}
		default:
			return treeUpdated, titles
		}
	}
}

// paneTitleProvider takes the conversation from the pane's PID and its explicit and
// preview titles from the pane title, "<title>|<preview>".
type paneTitleProvider struct{ avIDProvider }

func (p paneTitleProvider) InspectPane(cmd string, pid int, paneTitle string) (*provider.DetectedSession, error) {
	det, err := p.avIDProvider.InspectPane(cmd, pid, paneTitle)
	det.Title, det.FallbackTitle, _ = strings.Cut(paneTitle, "|")
	return det, err
}

// titleEnv has the live Claude conversations claude:cid-<100+i> in tmux session $<i>.
type titleEnv struct {
	t  *testing.T
	b  *Builder
	st *store.Store
	sm *state.Machine
	tm *mockTmux
	av *mockAV
	ch <-chan state.SSEEvent
}

func newTitleEnv(t *testing.T, sessions ...tmux.Session) *titleEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := &titleEnv{t: t, st: st, sm: state.NewMachine(st), tm: &mockTmux{sessions: sessions},
		av: &mockAV{sessions: map[string]agentsview.Session{}}}
	for i, s := range sessions {
		e.tm.panes = append(e.tm.panes, tmux.Pane{SessionID: s.ID, WindowID: "@" + s.ID[1:], WindowActive: true,
			PaneID: "%" + s.ID[1:], PaneActive: true, Command: "claude", PID: 101 + i, CWD: "/work/proj"})
	}
	reg := provider.NewRegistry(paneTitleProvider{avIDProvider{cmdProvider{typ: "claude"}}})
	e.b = NewBuilder(e.tm, e.av, st, reg, &config.ProjectRegistry{}, e.sm)
	now := time.Unix(1700000000, 0) // stands still: a finished build stays shareable
	e.b.nowFn = func() time.Time { return now }
	_, ch, cancel := e.sm.Subscribe()
	t.Cleanup(cancel)
	e.ch = ch
	return e
}

func (e *titleEnv) poll() {
	e.t.Helper()
	live, err := e.b.PollLiveSessions(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	e.sm.PollTick(context.Background(), e.tm, live)
}

// titles builds the tree as GET /api/tree does and returns the title of every node: of
// the live ones by tmux session, of the others by node key.
func (e *titleEnv) titles() map[string]string {
	e.t.Helper()
	res, err := e.b.Build(context.Background(), false)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	var walk func(nodes []*TreeNode)
	walk = func(nodes []*TreeNode) {
		for _, n := range nodes {
			key := n.TmuxSessionID
			if n.Kind != "live" {
				key = n.NodeKey
			}
			out[key] = n.Title
			walk(n.Children)
		}
	}
	walk(res.Tree.Roots)
	walk(res.Tree.Collapsed)
	return out
}

// R4F-25: a title change used to be broadcast as tree_updated, so that every open page
// fetched the whole tree again. The titles_changed event that replaces it must turn the old
// titles into exactly those of the next tree, whatever step of the title fallback chain
// changed, and that next tree must not come from the build shared before the change.
func TestR4F25_TitleEventsMatchTheNextTree(t *testing.T) {
	auto := func(id string, created int64) tmux.Session {
		name := "proj-" + id[1:]
		return tmux.Session{ID: id, Name: name, CreatedAt: created, CCProject: "proj", NameOrigin: tmux.AutoNameOrigin(name)}
	}
	manual := auto("$1", 1)
	manual.Name, manual.NameOrigin = "by hand", tmux.ManualNameOrigin("by hand")
	// Collapsed, with a live child: also shown as a ghost ancestor. AgentsView files it under
	// another project, whose auto-name pattern the tmux name follows.
	hidden := tmux.Session{ID: "$5", Name: "other-1", CreatedAt: 5, CCProject: "proj"}
	e := newTitleEnv(t, manual, auto("$2", 2), auto("$3", 3), auto("$4", 4), hidden, auto("$6", 6), auto("$7", 7))
	av := func(pid, dn, first, parent, project string) {
		id := "claude:cid-" + pid
		e.av.sessions[id] = agentsview.Session{ID: id, Agent: "claude", DisplayName: dn, FirstMessage: first, ParentSessionID: parent, Project: project}
	}
	paneTitle := func(i int, title string) { e.tm.panes[i-1].Title = title }
	hide := func(id string, created int64) {
		if err := e.st.HideSession(context.Background(), store.HiddenSession{TmuxSessionID: id, TmuxCreatedAt: created}); err != nil {
			t.Fatal(err)
		}
	}
	hide("$5", 5)
	hide("$7", 7)
	av("101", "", "", "", "proj")
	av("102", "", "", "", "proj")
	av("103", "", "", "claude:cid-105", "proj")
	av("105", "first name", "", "", "other")
	av("106", "", "", "claude:cid-107", "proj")
	av("107", "", "", "", "proj")

	e.poll()
	drainTreeEvents(e.ch)
	before := e.titles()
	if before["$5"] == "" || before["av:claude:cid-105"] != before["$5"] {
		t.Fatalf("collapsed session: ancestor %q, list %q, want the same title", before["av:claude:cid-105"], before["$5"])
	}

	steps := []struct {
		name   string
		change func()
		want   map[string]string
	}{
		{"previews", func() { paneTitle(2, "|preview 2"); paneTitle(4, "|/clear") }, map[string]string{"$2": "preview 2"}},
		{"first message", func() { av("102", "", "First message", "", "proj") }, map[string]string{"$2": "First message"}},
		{"agent title", func() { paneTitle(2, "Agent title|preview 2"); paneTitle(3, "Topic") }, map[string]string{"$2": "Agent title", "$3": "Topic"}},
		{"hidden parent", func() { paneTitle(7, "Parent topic") }, map[string]string{"$7": "Parent topic", "av:claude:cid-107": "Parent topic"}},
		{"AgentsView names", func() {
			av("101", "ignored", "ignored", "", "proj")
			av("102", "  Named  ", "First message", "", "proj")
			av("105", "second name", "", "", "other")
			av("107", "Named parent", "", "", "proj")
		}, map[string]string{"$2": "Named", "$7": "Named parent", "av:claude:cid-107": "Named parent"}},
		{"name cleared", func() { av("102", "", "First message", "", "proj") }, map[string]string{"$2": "Agent title"}},
	}
	for _, step := range steps {
		before := e.titles()
		step.change()
		e.poll()
		tree, events := drainTreeEvents(e.ch)
		after := e.titles()
		if tree != 0 || len(events) == 0 {
			t.Fatalf("%s: %d tree_updated, titles %+v, want titles_changed alone", step.name, tree, events)
		}
		patched := map[string]string{}
		for k, v := range before {
			patched[k] = v
		}
		for _, ev := range events {
			patched[ev.TmuxSessionID] = ev.Title
			if _, ghost := patched[ev.NodeKey]; ghost {
				patched[ev.NodeKey] = ev.Title
			}
		}
		if !reflect.DeepEqual(patched, after) {
			t.Fatalf("%s: titles after the event %v\nnext tree %v", step.name, patched, after)
		}
		for k, v := range before {
			if want, ok := step.want[k]; ok {
				v = want
			}
			if after[k] != v {
				t.Fatalf("%s: %s = %q, want %q", step.name, k, after[k], v)
			}
		}
	}

	// No build has to follow a title change any more: the poll itself must record the title
	// an exited session keeps.
	paneTitle(3, "Last topic")
	e.poll()
	e.tm.sessions, e.tm.panes = e.tm.sessions[:2:2], e.tm.panes[:2:2]
	if _, err := e.st.CreateWorkspace(context.Background(), store.Workspace{Name: "ws", Members: []store.WorkspaceMember{{MemberKey: "av:claude:cid-103", AVSessionID: "claude:cid-103"}}}); err != nil {
		t.Fatal(err)
	}
	res, err := e.b.Build(context.Background(), true)
	if err != nil || len(res.Tree.InactiveWorkspaceTrees) != 1 {
		t.Fatalf("exited tree = %+v, %v", res, err)
	}
	if kids := res.Tree.InactiveWorkspaceTrees[0].Root.Children; len(kids) != 1 || kids[0].Title != "Last topic" {
		t.Fatalf("exited session = %+v, want the title it last had", kids)
	}
}

// R4F-25: a tree built while AgentsView does not answer used to fall back to stand-in
// titles. The poller keeps the known ones, so it had nothing to announce when AgentsView
// came back and the stand-ins stayed until something else refreshed the tree.
func TestR4F25_AgentsViewOutageKeepsKnownTitles(t *testing.T) {
	e := newTitleEnv(t, tmux.Session{ID: "$1", Name: "proj-1", CreatedAt: 1, CCProject: "proj", NameOrigin: tmux.AutoNameOrigin("proj-1")},
		tmux.Session{ID: "$2", Name: "proj-2", CreatedAt: 2, CCProject: "proj", NameOrigin: tmux.AutoNameOrigin("proj-2")})
	e.av.sessions["claude:cid-101"] = agentsview.Session{ID: "claude:cid-101", Agent: "claude", DisplayName: "Named"}
	want := map[string]string{"$1": "Named", "$2": "proj-2"}
	e.poll()
	drainTreeEvents(e.ch)

	e.av.getByIDsErr = errors.New("agentsview timeout")
	if got := e.titles(); !reflect.DeepEqual(got, want) {
		t.Fatalf("titles during the outage = %v, want %v", got, want)
	}
	e.poll()
	e.av.getByIDsErr = nil
	e.poll()
	if tree, titles := drainTreeEvents(e.ch); tree != 0 || len(titles) != 0 {
		t.Fatalf("outage and recovery: %d tree_updated, titles %+v, want none", tree, titles)
	}

	// Nothing known yet: the stand-in, not a failed build.
	e.b.replaceLiveAVCache(nil, nil)
	e.av.getByIDsErr = errors.New("agentsview timeout")
	e.sm.BroadcastTreeUpdated("test")
	if got := e.titles()["$1"]; got != "proj-1" {
		t.Fatalf("title without any metadata = %q, want proj-1", got)
	}
}

// The fixture is also what the web client's order of retitled nodes is tested against.
func TestR4F25_TitleOrderFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "title_order.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		NaturalOrder []string             `json:"natural_order"`
		Titles       []state.SessionTitle `json:"titles"`
		Before       struct {
			Roots    []*TreeNode `json:"roots"`
			Inactive []*TreeNode `json:"inactive"`
		} `json:"before"`
		After struct {
			Roots           []string            `json:"roots"`
			RootIndexes     []int               `json:"root_indexes"`
			InactiveIndexes []int               `json:"inactive_indexes"`
			Children        map[string][]string `json:"children"`
		} `json:"after"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	for i, a := range fx.NaturalOrder {
		for j, b := range fx.NaturalOrder {
			if got := NaturalLess(a, b); got != (i < j) {
				t.Errorf("NaturalLess(%q, %q) = %v, want %v", a, b, got, i < j)
			}
		}
	}

	var inactive []*InactiveWorkspaceTree
	for _, n := range fx.Before.Inactive {
		inactive = append(inactive, &InactiveWorkspaceTree{Root: n})
	}
	byKey := map[string]*TreeNode{}
	// Manual positions are not sent to clients: they are the order the nodes come in.
	var index func(nodes []*TreeNode)
	index = func(nodes []*TreeNode) {
		for i, n := range nodes {
			byKey[n.NodeKey] = n
			if n.ManualOrder {
				n.manualPos = i + 1
			}
			index(n.Children)
		}
	}
	index(fx.Before.Roots)
	index(allRootsByIndex(fx.Before.Roots, fx.Before.Inactive))
	check := func(when string, indexes func(n *TreeNode, i int) bool) {
		t.Helper()
		sortTreeRecursive(fx.Before.Roots)
		assignRootOrder(fx.Before.Roots, inactive)
		for i, n := range append(append([]*TreeNode{}, fx.Before.Roots...), fx.Before.Inactive...) {
			if !indexes(n, i) {
				t.Errorf("%s: root %s has order_index %d", when, n.NodeKey, n.OrderIndex)
			}
		}
	}
	was := map[string]int{}
	for _, n := range byKey {
		was[n.NodeKey] = n.OrderIndex
	}
	check("before", func(n *TreeNode, _ int) bool { return n.OrderIndex == was[n.NodeKey] })

	for _, tt := range fx.Titles {
		byKey[tt.NodeKey].Title = tt.Title
	}
	wantIndexes := append(append([]int{}, fx.After.RootIndexes...), fx.After.InactiveIndexes...)
	check("after", func(n *TreeNode, i int) bool { return n.OrderIndex == wantIndexes[i] })
	keys := func(nodes []*TreeNode) (out []string) {
		for _, n := range nodes {
			out = append(out, n.NodeKey)
		}
		return out
	}
	if got := keys(fx.Before.Roots); !reflect.DeepEqual(got, fx.After.Roots) {
		t.Errorf("roots = %v, want %v", got, fx.After.Roots)
	}
	for key, want := range fx.After.Children {
		if got := keys(byKey[key].Children); !reflect.DeepEqual(got, want) {
			t.Errorf("children of %s = %v, want %v", key, got, want)
		}
	}
}

func allRootsByIndex(roots, inactive []*TreeNode) []*TreeNode {
	all := make([]*TreeNode, len(roots)+len(inactive))
	for _, n := range append(append([]*TreeNode{}, roots...), inactive...) {
		all[n.OrderIndex-1] = n
	}
	return all
}
