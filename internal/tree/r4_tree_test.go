package tree

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/archive"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// Conversations of the R4 tests and the process each one runs in.
var r4PID = map[string]int{"x": 1, "y": 3, "p": 4, "z": 5, "c": 6}

const r4NoConversation = 9 // an agent that has not started a conversation

type r4Env struct {
	t    *testing.T
	st   *store.Store
	sqlc *countingSQLDriver
	av   *mockAV
	tm   *mockTmux
	b    *Builder
	ws   string
}

func r4AV(cid string) string { return "antigravity-cli:" + cid }

// newR4Env knows the conversations sess in AgentsView; "c<p" is a native child c of p.
func newR4Env(t *testing.T, sess ...string) *r4Env {
	t.Helper()
	st, sqlc := openCountingStore(t)
	av := &mockAV{sessions: map[string]agentsview.Session{}}
	for _, s := range sess {
		cid, parent, _ := strings.Cut(s, "<")
		row := agentsview.Session{ID: r4AV(cid), Agent: "antigravity-cli", Project: "proj", DisplayName: cid}
		if parent != "" {
			row.ParentSessionID = r4AV(parent)
		}
		av.sessions[row.ID] = row
	}
	pids := map[int]string{r4NoConversation: ""}
	for cid, pid := range r4PID {
		pids[pid] = cid
	}
	// The same conversation in a second terminal needs a process of its own.
	pids[r4PID["x"]+100] = "x"
	tm := &mockTmux{}
	b := NewBuilder(tm, av, st, makeTestAGYRegistry(t, pids), &config.ProjectRegistry{}, state.NewMachine(nil))
	return &r4Env{t: t, st: st, sqlc: sqlc, av: av, tm: tm, b: b}
}

// live sets the live sessions, written "$1:x" (terminal $1 runs x) or "$1:" (its shell).
func (e *r4Env) live(terms ...string) {
	e.tm.sessions, e.tm.panes = nil, nil
	for _, term := range terms {
		id, cid, _ := strings.Cut(term, ":")
		pid, command := r4PID[cid], "agy"
		switch {
		case cid == "":
			pid, command = 777, "zsh"
		case cid == "x2":
			pid = r4PID["x"] + 100
		}
		s, p := agyLive(id, r4Created(id), pid)
		p.Command = command
		e.tm.sessions, e.tm.panes = append(e.tm.sessions, s), append(e.tm.panes, p)
	}
}

func r4Created(tmuxID string) int64 {
	var n int64
	_, _ = fmt.Sscanf(tmuxID, "$%d", &n)
	return 100 + n
}

// member is a membership written "x@$1", keyed by the conversation, or "$1=x" / "$1=",
// keyed by the terminal.
func (e *r4Env) workspace(members ...string) {
	e.t.Helper()
	var ms []store.WorkspaceMember
	for _, m := range members {
		if id, cid, ok := strings.Cut(m, "="); ok {
			row := store.WorkspaceMember{MemberKey: fmt.Sprintf("tmux:%s:%d", id, r4Created(id)), TmuxSessionID: id, TmuxCreatedAt: r4Created(id)}
			if cid != "" {
				row.AVSessionID = r4AV(cid)
			}
			ms = append(ms, row)
			continue
		}
		cid, id, _ := strings.Cut(m, "@")
		row := store.WorkspaceMember{MemberKey: "av:" + r4AV(cid), AVSessionID: r4AV(cid)}
		if id != "" {
			row.TmuxSessionID, row.TmuxCreatedAt = id, r4Created(id)
		}
		ms = append(ms, row)
	}
	w, err := e.st.CreateWorkspace(context.Background(), store.Workspace{Name: "W", Members: ms})
	if err != nil {
		e.t.Fatal(err)
	}
	e.ws = w.ID
}

func (e *r4Env) build() *TreeResponse {
	e.t.Helper()
	res, err := e.b.Build(context.Background(), true)
	if err != nil {
		e.t.Fatal(err)
	}
	return res.Tree
}

// poll is what the background poller does, followed by a client's tree request.
func (e *r4Env) poll() *TreeResponse {
	e.t.Helper()
	if _, err := e.b.PollLiveSessions(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	return e.build()
}

func (e *r4Env) members() []store.WorkspaceMember {
	e.t.Helper()
	w, err := e.st.GetWorkspace(context.Background(), e.ws)
	if err != nil {
		e.t.Fatal(err)
	}
	return w.Members
}

// wantInWorkspace checks which of the live trees tr shows belong to the workspace.
func (e *r4Env) wantInWorkspace(when string, tr *TreeResponse, want ...string) {
	e.t.Helper()
	members := e.members()
	var got []string
	for _, r := range tr.Roots {
		if slices.ContainsFunc(collectFlatTreeNodes(r), func(n *TreeNode) bool {
			return slices.ContainsFunc(members, func(m store.WorkspaceMember) bool { return memberMatchesTreeNode(m, n) })
		}) {
			got = append(got, r.TmuxSessionID+":"+strings.TrimPrefix(r.AVSessionID, r4AV("")))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		e.t.Fatalf("%s: live trees in the workspace = %v, want %v (members %+v)", when, got, want, members)
	}
}

// wantInactive checks the exited trees, written "x[pending]".
func (e *r4Env) wantInactive(when string, tr *TreeResponse, want ...string) {
	e.t.Helper()
	var got []string
	for _, i := range tr.InactiveWorkspaceTrees {
		got = append(got, strings.TrimPrefix(i.Root.AVSessionID, r4AV(""))+"["+i.Status+"]")
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		e.t.Fatalf("%s: exited trees = %v, want %v (members %+v)", when, got, want, e.members())
	}
}

func (e *r4Env) unsynced(tmuxID, child, parent, status, errMsg string) int64 {
	e.t.Helper()
	id, err := e.st.UpsertPendingContinuation(context.Background(), store.PendingContinuation{
		TmuxSessionID: tmuxID, TmuxCreatedAt: r4Created(tmuxID), AgentType: "agy",
		ChildCID: child, ChildAVSessionID: r4AV(child), ParentAVSessionID: r4AV(parent), Status: status, ErrorMessage: errMsg,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// R4-tree-01: a membership is bound to the terminal its conversation runs in now, so the
// workspace follows that terminal through a later /clear.
func TestR4Tree01_RevivedMemberFollowsNewTerminal(t *testing.T) {
	for _, tc := range []struct{ name, member, revived string }{
		{"revived outside the workspace", "x@$1", ""},
		{"revived in the workspace", "x@$1", "$2=x"},
		{"derived and revived in the workspace", "$1=x", "$2=x"},
		{"exited before it joined", "x@", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newR4Env(t, "x", "y")
			e.workspace(tc.member)
			e.live("$1:x")
			e.wantInWorkspace("x live", e.poll(), "$1:x")
			e.live()
			e.wantInactive("$1 destroyed", e.poll(), "x[pending]")

			e.live("$2:x")
			if tc.revived != "" { // what handleReviveSession records
				if _, err := e.st.AddWorkspaceMembers(context.Background(), e.ws, []store.WorkspaceMember{
					{MemberKey: "tmux:$2:102", AVSessionID: r4AV("x"), TmuxSessionID: "$2", TmuxCreatedAt: 102},
				}); err != nil {
					t.Fatal(err)
				}
			}
			tr := e.poll()
			e.wantInWorkspace("x revived in $2", tr, "$2:x")
			e.wantInactive("x revived in $2", tr)

			e.live("$2:y")
			tr = e.poll()
			e.wantInWorkspace("/clear in $2", tr, "$2:y")
			e.wantInactive("/clear in $2", tr)
		})
	}
}

func TestR4Tree01_ResumedElsewhereKeepsBothTerminals(t *testing.T) {
	e := newR4Env(t, "x", "z", "y")
	e.workspace("x@$1")
	e.live("$1:x")
	e.poll()
	e.live("$1:", "$2:x")
	e.wantInWorkspace("x resumed in $2, its shell left in $1", e.poll(), "$1:", "$2:x")
	e.live("$1:z", "$2:x")
	e.wantInWorkspace("z started in $1", e.poll(), "$1:z", "$2:x")
	e.live("$1:z", "$2:y")
	e.wantInWorkspace("/clear in $2", e.poll(), "$1:z", "$2:y")
}

// The same conversation open in two terminals: the membership stays with the one it has.
func TestR4Tree01_DoesNotTakeMembershipFromRunningTerminal(t *testing.T) {
	e := newR4Env(t, "x", "z")
	e.workspace("x@$2")
	// $1 is older, so its node stands for x and $2 is the duplicate.
	e.live("$1:x2", "$2:x")
	e.poll()
	if m := e.members(); len(m) != 1 || m[0].TmuxSessionID != "$2" {
		t.Fatalf("members = %+v, want x still bound to $2", m)
	}
	e.live("$1:x2", "$2:z")
	e.wantInWorkspace("$2 moved on to z", e.poll(), "$1:x", "$2:z")
}

// A terminal that visits a conversation the workspace holds in its own right leaves it there.
func TestR4Tree01_VisitedMemberStays(t *testing.T) {
	for _, visited := range []string{"z@", "z@$7", "$7=z"} {
		t.Run(visited, func(t *testing.T) {
			ctx := context.Background()
			e := newR4Env(t, "x", "y", "z")
			e.workspace("x@$1", visited)
			if _, err := e.st.SetWorkspaceMembersLifecycle(ctx, e.ws, nil, []string{r4AV("z")}, store.WorkspaceMemberLifecycleRetained); err != nil {
				t.Fatal(err)
			}
			e.live("$1:x")
			e.wantInactive("before", e.poll(), "z[retained]")

			e.live("$1:z")
			tr := e.poll()
			e.wantInWorkspace("/resume z in $1", tr, "$1:z")
			e.wantInactive("/resume z in $1", tr)

			// It settles: polls read the members once and write nothing (R3-L-23).
			e.sqlc.start()
			for i := 0; i < 5; i++ {
				if _, err := e.b.PollLiveSessions(ctx); err != nil {
					t.Fatal(err)
				}
			}
			reads := 0
			for _, s := range e.sqlc.take() {
				if !strings.HasPrefix(s, "SELECT") {
					t.Fatalf("a steady poll wrote: %s", s)
				}
				if strings.Contains(s, "FROM workspace_members") {
					reads++
				}
			}
			if reads != 5 {
				t.Fatalf("5 steady polls read workspace_members %d times", reads)
			}

			e.live("$1:y")
			tr = e.poll()
			e.wantInWorkspace("/clear in $1", tr, "$1:y")
			e.wantInactive("/clear in $1", tr, "z[pending]")
		})
	}
}

// R4-tree-02: a conversation in an inactive pane of its terminal is still running.
func TestR4Tree02_InactivePaneIsAlive(t *testing.T) {
	e := newR4Env(t, "x", "z", "c<x")
	now := time.Now()
	e.b.nowFn = func() time.Time { return now }
	e.workspace("x@$1", "c@")
	e.live("$1:x")
	second := e.tm.panes[0]
	second.PaneID, second.PID, second.PaneActive = "%2", r4PID["z"], false
	e.tm.panes = append(e.tm.panes, second)
	activate := func(i int) {
		e.tm.panes = slices.Clone(e.tm.panes)
		for j := range e.tm.panes {
			e.tm.panes[j].PaneActive = i == j
		}
	}
	e.wantInactive("x's pane active", e.poll())

	activate(1)
	tr := e.poll()
	e.wantInWorkspace("z's pane active", tr, "$1:z")
	e.wantInactive("z's pane active", tr)
	for _, m := range e.members() {
		if m.LifecycleState != store.WorkspaceMemberLifecycleActive || m.TmuxSessionID == "$1" && m.AVSessionID != r4AV("x") {
			t.Fatalf("members with z's pane active = %+v", e.members())
		}
	}

	// x is momentarily not detected in its pane.
	e.tm.panes[0].PID = r4NoConversation
	now = now.Add(time.Second)
	e.wantInactive("detection of x missed", e.poll())

	// x ends in the background.
	e.tm.panes[0].PID, e.tm.panes[0].Command = 777, "zsh"
	now = now.Add(time.Second)
	e.wantInactive("x exited", e.poll(), "x[pending]")
}

// R4-tree-04: the unsynced parent of an exited child counts for the tree as it does for a
// removal from the workspace, so the child does not pass for a tree of its own.
func TestR4Tree04_ExitedChildStaysUnderUnsyncedParent(t *testing.T) {
	ctx := context.Background()
	for _, status := range []string{"pending", "failed"} {
		t.Run(status, func(t *testing.T) {
			e := newR4Env(t, "p", "c")
			e.workspace("p@$4", "c@$6")
			e.unsynced("$6", "c", "p", status, "")
			e.live("$4:p", "$6:c")
			e.poll()
			e.live("$4:p")
			e.wantInactive("c exited", e.poll())
			for _, m := range e.members() {
				if m.LifecycleState != store.WorkspaceMemberLifecycleActive {
					t.Fatalf("member %s is %s", m.MemberKey, m.LifecycleState)
				}
			}

			// Shown among the exited children of p, without a sync marker.
			res, err := e.b.BuildWithOptions(ctx, BuildOptions{Refresh: true, IncludeExitedChildren: true})
			if err != nil {
				t.Fatal(err)
			}
			if r := res.Tree.Roots; len(r) != 1 || len(r[0].Children) != 1 || r[0].Children[0].AVSessionID != r4AV("c") || r[0].Children[0].PendingSync {
				t.Fatalf("tree with exited children = %+v", r)
			}

			e.live()
			tr := e.poll()
			e.wantInactive("p exited too", tr, "p[pending]")
			if ch := tr.InactiveWorkspaceTrees[0].Root.Children; len(ch) != 1 || ch[0].AVSessionID != r4AV("c") {
				t.Fatalf("children of the exited p = %+v", ch)
			}
		})
	}
}

// R4-tree-05: a relation that failed to sync belongs to the child it failed for, not to
// whatever its terminal runs later.
func TestR4Tree05_FailedRelationStaysWithItsChild(t *testing.T) {
	ctx := context.Background()
	e := newR4Env(t, "p", "y")
	id := e.unsynced("$1", "x", "p", "failed", errIngestTimeout)
	node := func(tr *TreeResponse) *TreeNode {
		t.Helper()
		for _, r := range tr.Roots {
			for _, n := range collectFlatTreeNodes(r) {
				if n.TmuxSessionID == "$1" {
					return n
				}
			}
		}
		t.Fatal("$1 is not in the tree")
		return nil
	}
	e.live("$1:x", "$4:p")
	if n := node(e.poll()); n.ParentNodeKey != "av:"+r4AV("p") || n.PendingStatus != "failed" || n.PendingReason == "" {
		t.Fatalf("x = %+v, want it under p, marked failed", n)
	}
	e.live("$1:y", "$4:p")
	if n := node(e.poll()); n.ParentNodeKey != "" || n.PendingSync || n.PendingReason != "" {
		t.Fatalf("after /clear y = %+v, want a root without a marker", n)
	}

	var pushed [][2]string
	answer := error(&agentsview.APIError{StatusCode: 404})
	e.av.putFn = func(child, parent string) error {
		pushed = append(pushed, [2]string{child, parent})
		return answer
	}
	sy := NewContinuationSyncer(e.st, e.av, e.tm, e.b.registry, nil)
	row, found, err := sy.SyncSessionNow(ctx, "$1", 101)
	if err != nil || !found || row.ID != id || row.Status != "failed" || row.ChildAVSessionID != r4AV("x") {
		t.Fatalf("sync now while x is unknown = %+v, %v, %v, want the failed row of x", row, found, err)
	}
	answer = nil
	row, found, err = sy.SyncSessionNow(ctx, "$1", 101)
	if err != nil || !found || row.Status != "synced" || row.ChildAVSessionID != r4AV("x") {
		t.Fatalf("sync now = %+v, %v, %v, want x synced", row, found, err)
	}
	if want := [2]string{r4AV("x"), r4AV("p")}; len(pushed) != 2 || pushed[0] != want || pushed[1] != want {
		t.Fatalf("pushed %v, want only %v", pushed, want)
	}
}

// A pending row still follows its terminal: the first conversation ID may stay empty.
func TestR4Tree05_PendingRelationFollowsTerminal(t *testing.T) {
	e := newR4Env(t, "p", "y")
	e.unsynced("$1", "x", "p", "pending", "")
	e.live("$1:y", "$4:p")
	e.poll()
	rows, err := e.st.ListPendingContinuations(context.Background())
	if err != nil || len(rows) != 1 || rows[0].ChildAVSessionID != r4AV("y") {
		t.Fatalf("rows = %+v, %v, want the child to be y", rows, err)
	}
}

// R4-tree-06: only the continuations request fails.
func TestR4Tree06_ContinuationsFailureEndsNoTree(t *testing.T) {
	for _, cached := range []bool{true, false} {
		t.Run(fmt.Sprintf("cached=%v", cached), func(t *testing.T) {
			e := newR4Env(t, "p", "c", "z")
			e.av.continuations = []agentsview.Continuation{{SessionID: r4AV("c"), PreviousSessionID: r4AV("p")}}
			e.workspace("p@", "c@$6", "z@")
			if _, err := e.st.SetWorkspaceMembersLifecycle(context.Background(), e.ws, nil, []string{r4AV("z")}, store.WorkspaceMemberLifecycleRetained); err != nil {
				t.Fatal(err)
			}
			e.live("$6:c")
			if cached {
				e.wantInactive("before", e.poll(), "z[retained]")
			}

			e.av.getContsErr = errors.New("timeout")
			tr := e.poll()
			if cached {
				e.wantInactive("while it fails", tr, "z[retained]")
			} else { // nothing links p to c, but nobody is asked about p
				e.wantInactive("while it fails", tr, "p[retained]", "z[retained]")
			}
			if tr.AgentsViewOK == nil || *tr.AgentsViewOK {
				t.Fatal("the failure must still be reported")
			}
			if cached && (len(tr.Roots) != 1 || tr.Roots[0].AVSessionID != r4AV("p")) {
				t.Fatalf("roots = %+v, want c still under p", tr.Roots)
			}
			for _, m := range e.members() {
				if m.LifecycleState == store.WorkspaceMemberLifecyclePending {
					t.Fatalf("%s turned pending", m.MemberKey)
				}
			}

			e.av.getContsErr = nil
			e.live()
			e.wantInactive("all exited, it works again", e.poll(), "p[pending]", "z[retained]")
		})
	}
}

type r4Prober struct{ probe tmux.ServerProbe }

func (p *r4Prober) ProbeServer(context.Context) (tmux.ServerProbe, error) { return p.probe, nil }

// R4-tree-07: the PTY bridges make clients rebuild the tree before the archiver has
// classified the sessions that vanished: the trees show as exited, nobody is asked.
func TestR4Tree07_NoPromptBeforeArchiverClassifies(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T, withArchiver bool) (*r4Env, *r4Prober) {
		e := newR4Env(t, "x", "y")
		e.workspace("x@$1", "y@$3")
		prober := &r4Prober{probe: tmux.ServerProbe{Running: true}}
		if withArchiver {
			e.b.SetArchiver(archive.New(archive.Options{Store: e.st, Prober: prober}))
		}
		e.live("$1:x", "$3:y")
		e.wantInactive("both live", e.poll())
		return e, prober
	}
	t.Run("server crash", func(t *testing.T) {
		e, prober := setup(t, true)
		prober.probe.Running = false
		e.live()
		e.wantInactive("right after the crash", e.build(), "x[retained]", "y[retained]")
		e.wantInactive("classified as lost", e.poll())
		for _, m := range e.members() {
			if m.LifecycleState != store.WorkspaceMemberLifecycleActive {
				t.Fatalf("member %s is %s", m.MemberKey, m.LifecycleState)
			}
		}
	})
	t.Run("session exits", func(t *testing.T) {
		e, _ := setup(t, true)
		e.live("$3:y")
		// Still listed, or a client showing x would lose its selection.
		e.wantInactive("right after the exit", e.build(), "x[retained]")
		e.wantInactive("classified as exited", e.poll(), "x[pending]")
	})
	t.Run("session destroyed", func(t *testing.T) {
		e, _ := setup(t, true)
		e.live("$3:y")
		if ok, err := e.st.MarkSessionArchiveKilled(ctx, "$1", 101, time.Now()); err != nil || !ok {
			t.Fatalf("mark killed: %v %v", ok, err)
		}
		e.wantInactive("right after the kill", e.build(), "x[pending]")
	})
	t.Run("no archiver", func(t *testing.T) {
		e, _ := setup(t, false)
		e.live("$3:y")
		e.wantInactive("right after the exit", e.build(), "x[pending]")
	})
}
