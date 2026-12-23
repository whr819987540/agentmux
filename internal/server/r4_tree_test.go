package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// R4-tree-03: destroying a session keeps its unsynced relation once the child is known, as
// a session that ends by itself does; only one that never got a child ends with it.
func TestR4Tree03_KillKeepsUnsyncedRelationOfKnownChild(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	env.av.mu.Lock()
	env.av.putErr = &agentsview.APIError{StatusCode: http.StatusNotFound} // not ingested yet
	env.av.mu.Unlock()
	add := func(id string, created int64, child, status string) {
		t.Helper()
		if _, err := env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID: id, TmuxCreatedAt: created, AgentType: "claude",
			ChildCID: child, ChildAVSessionID: child, ParentAVSessionID: "parent", Status: status,
		}); err != nil {
			t.Fatal(err)
		}
	}
	add("$41", 4100, "child-41", "pending")
	add("$42", 4200, "child-42", "failed")
	add("$43", 4300, "", "pending")
	add("$44", 4400, "", "failed")
	add("$43", 1, "", "pending") // an earlier generation of $43
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions,
		tmux.Session{ID: "$41", Name: "a", CreatedAt: 4100}, tmux.Session{ID: "$42", Name: "b", CreatedAt: 4200},
		tmux.Session{ID: "$43", Name: "c", CreatedAt: 4300}, tmux.Session{ID: "$44", Name: "d", CreatedAt: 4400})
	env.tmux.mu.Unlock()
	for _, id := range []string{"$41", "$42", "$43", "$44"} {
		if rec := doAuthReq(t, env.handler, http.MethodDelete, "/api/sessions/"+id, env.token, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("destroy %s: %d %s", id, rec.Code, rec.Body)
		}
	}
	rows, err := env.st.ListPendingContinuations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].ChildAVSessionID != "child-41" || rows[1].ChildAVSessionID != "child-42" || rows[2].TmuxCreatedAt != 1 {
		t.Fatalf("rows left = %+v, want those of child-41, child-42 and the earlier $43", rows)
	}

	// AgentsView has ingested the child by now.
	env.av.mu.Lock()
	env.av.putErr, env.av.putCalls = nil, nil
	env.av.mu.Unlock()
	if err := env.srv.deps.Syncer.SyncOnce(ctx); err != nil {
		t.Fatal(err)
	}
	env.av.mu.Lock()
	defer env.av.mu.Unlock()
	if len(env.av.putCalls) != 1 || env.av.putCalls[0] != [2]string{"child-41", "parent"} {
		t.Fatalf("pushed %v, want child-41 under parent", env.av.putCalls)
	}
}

// R4-tree-08: AgentsView cannot detach a session from the parent the agent recorded, so the
// request must not report success.
func TestR4Tree08_NativeRelationCannotBeRemoved(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	env.av.mu.Lock()
	env.av.sessions["fork"] = agentsview.Session{ID: "fork", Agent: "claude", ParentSessionID: "dad", RelationshipType: "fork"}
	env.av.sessions["dad"] = agentsview.Session{ID: "dad", Agent: "claude"}
	env.av.sessions["next"] = agentsview.Session{ID: "next", Agent: "claude"}
	env.av.continuations = []agentsview.Continuation{{SessionID: "next", PreviousSessionID: "dad"}}
	env.av.mu.Unlock()
	unparent := func(id string) (int, string) {
		rec := doAuthReq(t, env.handler, http.MethodDelete, "/api/continuations/"+id, env.token, nil)
		return rec.Code, rec.Body.String()
	}
	deleted := func() []string {
		env.av.mu.Lock()
		defer env.av.mu.Unlock()
		return append([]string(nil), env.av.delCalls...)
	}

	if code, body := unparent("fork"); code != http.StatusConflict || !strings.Contains(body, "native relation") || !strings.Contains(body, "dad") {
		t.Fatalf("detach a fork = %d %s, want a 409 naming the parent", code, body)
	}
	if d := deleted(); len(d) != 0 {
		t.Fatalf("a refused request still deleted %v", d)
	}
	if code, body := unparent("next"); code != http.StatusNoContent {
		t.Fatalf("detach a continuation = %d %s", code, body)
	}

	// An unsynced relation hides the native one and can be removed.
	if _, err := env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{
		TmuxSessionID: "$41", TmuxCreatedAt: 4100, AgentType: "claude",
		ChildAVSessionID: "fork", ParentAVSessionID: "next", Status: "failed",
	}); err != nil {
		t.Fatal(err)
	}
	if code, body := unparent("fork"); code != http.StatusNoContent {
		t.Fatalf("detach an unsynced relation = %d %s", code, body)
	}
	if rows, err := env.st.ListPendingContinuations(ctx); err != nil || len(rows) != 0 {
		t.Fatalf("rows = %+v, %v, want none", rows, err)
	}
	if code, _ := unparent("fork"); code != http.StatusConflict {
		t.Fatalf("detach the fork again = %d, want 409", code)
	}

	// A fork AgentsView has not ingested: the parent is known from the agent's own files.
	if p := env.srv.nativeParentAVID(ctx, childTargetInfo{avID: "new-fork", localParentAVID: "dad"}); p != "dad" {
		t.Fatalf("native parent of a new fork = %q, want dad", p)
	}
	if p := env.srv.nativeParentAVID(ctx, childTargetInfo{avID: "next", localParentAVID: "fork"}); p != "" {
		t.Fatalf("a continuation shadows the locally detected parent, got %q", p)
	}
}

// R4-tree-05: detaching what a terminal runs now leaves the failed relation of the
// conversation it ran before alone.
func TestR4Tree05_UnsyncedRelationsOfTarget(t *testing.T) {
	env := setupTestEnv(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name, child, status string
		target              childTargetInfo
		want                int
	}{
		{"failed for the target", "x", "failed", childTargetInfo{avID: "x"}, 1},
		{"failed for an earlier conversation", "x", "failed", childTargetInfo{avID: "y", tmuxID: "$41", tmuxCreatedAt: 4100}, 0},
		{"failed before any conversation", "", "failed", childTargetInfo{avID: "y", tmuxID: "$41", tmuxCreatedAt: 4100}, 1},
		{"pending follows the terminal", "x", "pending", childTargetInfo{avID: "y", tmuxID: "$41", tmuxCreatedAt: 4100}, 1},
		{"another generation", "", "pending", childTargetInfo{avID: "y", tmuxID: "$41", tmuxCreatedAt: 1}, 0},
		{"terminal without a conversation", "x", "failed", childTargetInfo{tmuxID: "$41", tmuxCreatedAt: 4100}, 1},
	} {
		if _, err := env.st.UpsertPendingContinuation(ctx, store.PendingContinuation{
			TmuxSessionID: "$41", TmuxCreatedAt: 4100, AgentType: "claude",
			ChildAVSessionID: tc.child, ParentAVSessionID: "p", Status: tc.status,
		}); err != nil {
			t.Fatal(err)
		}
		if rows, err := env.srv.unsyncedRelationsOf(ctx, tc.target); err != nil || len(rows) != tc.want {
			t.Errorf("%s: %d rows, %v, want %d", tc.name, len(rows), err, tc.want)
		}
	}
}
