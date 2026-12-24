package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
)

func r4fAGYPane(session, pane, cid string, active bool) tmux.Pane {
	p := tmux.Pane{SessionID: session, WindowID: "@" + pane, WindowActive: active, PaneID: pane, PaneActive: active, Command: "agy", CWD: "/tmp/proj"}
	if cid != "" {
		p.Title = "--conversation=" + cid
	}
	return p
}

// relations lists the unsynced relations as "child>parent[status]", sorted.
func (e *testEnv) relations(t *testing.T) []string {
	t.Helper()
	rows, err := e.st.ListPendingContinuations(context.Background(), "pending", "failed")
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range rows {
		out = append(out, r.ChildAVSessionID+">"+r.ParentAVSessionID+"["+r.Status+"]")
	}
	slices.Sort(out)
	return out
}

func (e *testEnv) setPutErr(err error) {
	e.av.mu.Lock()
	e.av.putErr, e.av.putCalls = err, nil
	e.av.mu.Unlock()
}

const (
	r4fY = "aaaaaaaa-0000-0000-0000-00000000000a"
	r4fZ = "bbbbbbbb-0000-0000-0000-00000000000b"
	r4fC = "cccccccc-0000-0000-0000-00000000000c"
)

// R4F-08: giving the conversation a terminal runs now a parent deleted or overwrote the
// relation that had failed to sync for the conversation it ran before /clear.
func TestR4F08_ReparentKeepsFailedRelationOfEarlierConversation(t *testing.T) {
	ctx := context.Background()
	const y = "antigravity-cli:" + r4fY
	setup := func(t *testing.T) *testEnv {
		env := setupTestEnv(t)
		env.tmux.mu.Lock()
		env.tmux.sessions = append(env.tmux.sessions, tmux.Session{ID: "$41", Name: "child", CreatedAt: 4100})
		env.tmux.panes = append(env.tmux.panes, r4fAGYPane("$41", "%41", r4fY, true))
		env.tmux.mu.Unlock()
		if _, err := env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID: "$41", TmuxCreatedAt: 4100, AgentType: "agy",
			ChildAVSessionID: "antigravity-cli:x", ParentAVSessionID: "p", Status: "failed",
		}); err != nil {
			t.Fatal(err)
		}
		return env
	}
	put := func(t *testing.T, env *testEnv, parent string, want int) {
		t.Helper()
		if rec := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/"+y, env.token, map[string]string{"previous_session_id": parent}); rec.Code != want {
			t.Fatalf("PUT %s = %d %s, want %d", parent, rec.Code, rec.Body, want)
		}
	}
	check := func(t *testing.T, env *testEnv, want ...string) {
		t.Helper()
		if got := env.relations(t); !slices.Equal(got, want) {
			t.Fatalf("unsynced relations = %v, want %v", got, want)
		}
	}

	t.Run("synced at once", func(t *testing.T) {
		env := setup(t)
		put(t, env, "q", http.StatusOK)
		check(t, env, "antigravity-cli:x>p[failed]")
	})
	t.Run("not ingested yet", func(t *testing.T) {
		env := setup(t)
		env.setPutErr(&agentsview.APIError{StatusCode: http.StatusNotFound})
		put(t, env, "q", http.StatusAccepted)
		check(t, env, y+">q[pending]", "antigravity-cli:x>p[failed]")
		put(t, env, "r", http.StatusAccepted) // the user picks another parent
		check(t, env, y+">r[pending]", "antigravity-cli:x>p[failed]")

		env.setPutErr(nil)
		if err := env.srv.deps.Syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		env.av.mu.Lock()
		pushed := slices.Clone(env.av.putCalls)
		env.av.mu.Unlock()
		if !slices.Equal(pushed, [][2]string{{y, "r"}}) {
			t.Fatalf("pushed %v, want only %s under r", pushed, y)
		}
		check(t, env, "antigravity-cli:x>p[failed]") // left to the background retry
	})
	t.Run("detaching either leaves the other", func(t *testing.T) {
		env := setup(t)
		env.setPutErr(&agentsview.APIError{StatusCode: http.StatusNotFound})
		put(t, env, "q", http.StatusAccepted)
		if rec := doAuthReq(t, env.handler, http.MethodDelete, "/api/continuations/"+y, env.token, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("detach y = %d %s", rec.Code, rec.Body)
		}
		check(t, env, "antigravity-cli:x>p[failed]")
		if rec := doAuthReq(t, env.handler, http.MethodDelete, "/api/continuations/antigravity-cli:x", env.token, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("detach x = %d %s", rec.Code, rec.Body)
		}
		check(t, env)
	})
	t.Run("an older relation of the same child is superseded", func(t *testing.T) {
		env := setup(t)
		if _, err := env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{ // y failed in a terminal destroyed since
			TmuxSessionID: "$7", TmuxCreatedAt: 700, AgentType: "agy", ChildAVSessionID: y, ParentAVSessionID: "old", Status: "failed",
		}); err != nil {
			t.Fatal(err)
		}
		env.setPutErr(&agentsview.APIError{StatusCode: http.StatusNotFound})
		put(t, env, "q", http.StatusAccepted)
		check(t, env, y+">q[pending]", "antigravity-cli:x>p[failed]")
	})
}

// R4F-09: a derived AGY session has no conversation until its first prompt. Another agent
// the user starts in a second pane meanwhile must not become the child.
func TestR4F09_SecondPaneDoesNotTakeDerivedRelation(t *testing.T) {
	ctx := context.Background()
	const z, c = "antigravity-cli:" + r4fZ, "antigravity-cli:" + r4fC
	env := setupTestEnv(t)
	rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"parent_av_session_id": "antigravity-cli:p", "agent_type": "agy", "cwd": "/tmp/proj", "project": "agentmux",
	})
	var derived deriveResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &derived); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("derive = %d %s", rec.Code, rec.Body)
	}
	id := derived.TmuxSessionID
	paneID := env.srv.findSessionPaneID(ctx, id)
	panes := func(childCID string) {
		env.tmux.mu.Lock()
		env.tmux.panes = []tmux.Pane{r4fAGYPane(id, paneID, childCID, false), r4fAGYPane(id, "%900", r4fZ, true)}
		env.tmux.mu.Unlock()
	}
	step := func(when string, want ...string) *tree.TreeNode {
		t.Helper()
		if err := env.srv.deps.Syncer.SyncOnce(ctx); err != nil {
			t.Fatal(err)
		}
		res, err := env.srv.deps.Builder.Build(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := env.relations(t); !slices.Equal(got, want) {
			t.Fatalf("%s: unsynced relations = %v, want %v", when, got, want)
		}
		for _, n := range res.Tree.Roots {
			if n.TmuxSessionID == id {
				return n
			}
		}
		t.Fatalf("%s: %s is not a root", when, id)
		return nil
	}

	env.setPutErr(&agentsview.APIError{StatusCode: http.StatusNotFound})
	panes("")
	if n := step("z runs in the second pane", ">antigravity-cli:p[pending]"); n.AVSessionID != z || n.PendingSync {
		t.Fatalf("node = %+v, want z without a sync marker", n)
	}

	// The user gives z a parent of its own: the derived session still waits for its child.
	if rec := doAuthReq(t, env.handler, http.MethodPut, "/api/continuations/"+z, env.token, map[string]string{"previous_session_id": "q"}); rec.Code != http.StatusAccepted {
		t.Fatalf("PUT z = %d %s", rec.Code, rec.Body)
	}
	step("z has a parent", ">antigravity-cli:p[pending]", z+">q[pending]")
	if rec := doAuthReq(t, env.handler, http.MethodDelete, "/api/continuations/"+z, env.token, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("detach z = %d %s", rec.Code, rec.Body)
	}

	panes(r4fC)
	step("the derived session starts its conversation", c+">antigravity-cli:p[pending]")
}
