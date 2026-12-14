package tree

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/archive"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// avIDProvider is cmdProvider that also reports a conversation (AV session ID) per pid.
type avIDProvider struct{ cmdProvider }

func (p avIDProvider) InspectPane(_ string, pid int, _ string) (*provider.DetectedSession, error) {
	cid := fmt.Sprintf("cid-%d", pid)
	return &provider.DetectedSession{AgentType: p.typ, Profile: &provider.Profile{ID: p.typ}, RawCID: cid, AVSessionID: p.typ + ":" + cid}, nil
}

// newSQLPollEnv: 30 live sessions (24 Claude with a conversation, 6 shells), two of
// them collapsed, one workspace whose members are all resolved, and the session
// archive attached, as in cmd/agentmux.
func newSQLPollEnv(t *testing.T) (*Builder, *simTmux, *store.Store, *countingSQLDriver) {
	t.Helper()
	st, sqlc := openCountingStore(t)
	sim := &simTmux{content: map[string]string{}, bySubcmd: map[string]int{}}
	for i := 0; i < 30; i++ {
		cmd := "claude"
		if i >= 24 {
			cmd = "zsh"
		}
		sim.panes = append(sim.panes, map[string]string{
			"session_id": fmt.Sprintf("$%d", i), "session_name": fmt.Sprintf("s-%d", i), "session_created": fmt.Sprint(1000 + i),
			"session_activity": "1700000000", "session_attached": "0",
			"window_id": fmt.Sprintf("@%d", i), "window_active": "1", "window_bell_flag": "0",
			"pane_id": fmt.Sprintf("%%%d", i), "pane_active": "1", "pane_current_command": cmd, "pane_pid": fmt.Sprint(5000 + i),
			"pane_current_path": "/tmp", "pane_width": "120", "pane_height": "40", "window_activity": "1700000000", "pane_title": "t",
		})
	}
	ctx := context.Background()
	for _, i := range []int{1, 2} {
		if err := st.HideSession(ctx, store.HiddenSession{TmuxSessionID: fmt.Sprintf("$%d", i), TmuxCreatedAt: int64(1000 + i), TmuxSessionName: fmt.Sprintf("s-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.CreateWorkspace(ctx, store.Workspace{Name: "ws", Members: []store.WorkspaceMember{
		{MemberKey: "av:claude:cid-5003", AVSessionID: "claude:cid-5003", TmuxSessionID: "$3", TmuxCreatedAt: 1003},
		{MemberKey: "av:claude:cid-5004", AVSessionID: "claude:cid-5004", TmuxSessionID: "$4", TmuxCreatedAt: 1004},
	}}); err != nil {
		t.Fatal(err)
	}
	reg := provider.NewRegistry(avIDProvider{cmdProvider{typ: "claude"}})
	b := NewBuilder(tmux.NewClientWithRunner(sim, "tmux", ""), nil, st, reg, &config.ProjectRegistry{}, nil)
	a := archive.New(archive.Options{Store: st, Registry: reg})
	a.SetCmdlineReader(func(int) string { return "" })
	b.SetArchiver(a)
	return b, sim, st, sqlc
}

// R3-L-23: a steady poll used to send one no-op UPDATE workspace_members per live
// agent (backfill), list hidden_sessions twice (GC, then read) and read all 25
// columns of every active session_archive row. It now reads hidden_sessions once,
// asks which workspace members still wait for an AV ID (none), and lists only the
// archive rows' identities.
func TestR3L23_SteadyPollStatementBudget(t *testing.T) {
	b, _, _, sqlc := newSQLPollEnv(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ { // the first polls record the archive rows
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}

	const polls = 10
	sqlc.start()
	for i := 0; i < polls; i++ {
		if _, err := b.PollLiveSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	stmts := sqlc.take()
	byVerb := map[string]int{}
	for _, s := range stmts {
		byVerb[strings.Fields(s)[0]]++
	}
	t.Logf("%d steady polls (30 sessions, 24 agents): %d statements (%.1f per poll) %v", polls, len(stmts), float64(len(stmts))/polls, byVerb)
	if len(stmts) > 3*polls {
		t.Fatalf("%d statements in %d steady polls, want <= %d:\n%s", len(stmts), polls, 3*polls, strings.Join(stmts, "\n"))
	}
	for _, s := range stmts {
		if !strings.HasPrefix(s, "SELECT") {
			t.Fatalf("a steady poll wrote: %s", s)
		}
		if strings.Contains(s, "FROM session_archive") && strings.Contains(s, "launch_command") {
			t.Fatalf("a steady poll read full archive rows: %s", s)
		}
	}
}

// R3-L-23: what the skipped statements did still happens when there is something to
// do: a workspace member added before its session's AV ID was known gets it, and the
// hidden row of a session that no longer exists is dropped.
func TestR3L23_BackfillAndHiddenGCStillApply(t *testing.T) {
	b, _, st, _ := newSQLPollEnv(t)
	ctx := context.Background()
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, store.Workspace{Name: "late", Members: []store.WorkspaceMember{
		{MemberKey: "tmux:$7:1007", TmuxSessionID: "$7", TmuxCreatedAt: 1007},
		{MemberKey: "tmux:$8:0", TmuxSessionID: "$8"},                       // generation unknown
		{MemberKey: "tmux:$9:999", TmuxSessionID: "$9", TmuxCreatedAt: 999}, // an older generation
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.HideSession(ctx, store.HiddenSession{TmuxSessionID: "$77", TmuxCreatedAt: 1077, TmuxSessionName: "gone"}); err != nil {
		t.Fatal(err)
	}
	live, err := b.PollLiveSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}

	got, err := st.GetWorkspace(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"$7": "claude:cid-5007", "$8": "claude:cid-5008", "$9": ""}
	for _, m := range got.Members {
		if m.AVSessionID != want[m.TmuxSessionID] {
			t.Fatalf("member %s av_session_id = %q, want %q", m.MemberKey, m.AVSessionID, want[m.TmuxSessionID])
		}
	}
	hidden, err := st.ListHiddenSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(hidden) != 2 {
		t.Fatalf("hidden rows = %+v, want only the two live ones", hidden)
	}
	collapsed := 0
	for _, l := range live {
		if l.Hidden {
			collapsed++
		}
	}
	if collapsed != 2 {
		t.Fatalf("%d live sessions collapsed, want 2", collapsed)
	}
}
