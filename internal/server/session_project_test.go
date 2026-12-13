package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
)

func treeProjectOf(t *testing.T, env *testEnv, tmuxID string) string {
	t.Helper()
	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/tree?refresh=1", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/tree = %d body=%s", rec.Code, rec.Body.String())
	}
	var tr tree.TreeResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	var walk func(nodes []*tree.TreeNode) (string, bool)
	walk = func(nodes []*tree.TreeNode) (string, bool) {
		for _, n := range nodes {
			if n.TmuxSessionID == tmuxID {
				return n.Project, true
			}
			if p, ok := walk(n.Children); ok {
				return p, true
			}
		}
		return "", false
	}
	p, ok := walk(tr.Roots)
	if !ok {
		t.Fatalf("tmux session %s not found in tree", tmuxID)
	}
	return p
}

func sessionByID(env *testEnv, tmuxID string) tmux.Session {
	env.tmux.mu.Lock()
	defer env.tmux.mu.Unlock()
	for _, s := range env.tmux.sessions {
		if s.ID == tmuxID {
			return s
		}
	}
	return tmux.Session{}
}

func setProject(t *testing.T, env *testEnv, tmuxID string, body map[string]any) (int, setSessionProjectResponse) {
	t.Helper()
	rec := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/"+url.PathEscape(tmuxID)+"/project", env.token, body)
	var resp setSessionProjectResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response: %v body=%s", err, rec.Body.String())
		}
	}
	return rec.Code, resp
}

func TestSetSessionProject_OverridesCWDInferenceAndRenamesAutoName(t *testing.T) {
	env := setupTestEnv(t)
	// $10 "agentmux-1" (legacy: no name origin) lives in /tmp/proj -> project agentmux.
	if got := treeProjectOf(t, env, "$10"); got != "agentmux" {
		t.Fatalf("initial project = %q, want agentmux", got)
	}

	code, resp := setProject(t, env, "$10", map[string]any{"project": "  agentsview ", "rename_auto_name": true})
	if code != http.StatusOK {
		t.Fatalf("set project status = %d", code)
	}
	if resp.Project != "agentsview" || !resp.Renamed || resp.TmuxSessionName != "agentsview-1" {
		t.Fatalf("unexpected response %+v", resp)
	}
	sess := sessionByID(env, "$10")
	if sess.CCProject != "agentsview" {
		t.Fatalf("@cc_project = %q, want agentsview", sess.CCProject)
	}
	if sess.Name != "agentsview-1" || sess.NameOrigin != tmux.AutoNameOrigin("agentsview-1") {
		t.Fatalf("session name/origin = %q/%q", sess.Name, sess.NameOrigin)
	}
	// Explicit project wins over the cwd (/tmp/proj is registered as agentmux).
	if got := treeProjectOf(t, env, "$10"); got != "agentsview" {
		t.Fatalf("tree project = %q, want agentsview", got)
	}

	// Clearing the override falls back to cwd inference; the name is left alone.
	code, resp = setProject(t, env, "$10", map[string]any{"project": "", "rename_auto_name": true})
	if code != http.StatusOK {
		t.Fatalf("clear project status = %d", code)
	}
	if resp.Project != "" || resp.Renamed || resp.TmuxSessionName != "agentsview-1" {
		t.Fatalf("unexpected clear response %+v", resp)
	}
	if got := sessionByID(env, "$10").CCProject; got != "" {
		t.Fatalf("@cc_project after clear = %q, want empty", got)
	}
	if got := treeProjectOf(t, env, "$10"); got != "agentmux" {
		t.Fatalf("tree project after clear = %q, want agentmux (from cwd)", got)
	}
}

func TestSetSessionProject_KeepsManualAndOptOutNames(t *testing.T) {
	env := setupTestEnv(t)
	env.tmux.mu.Lock()
	env.tmux.sessions = append(env.tmux.sessions,
		tmux.Session{ID: "$30", Name: "my-task", CreatedAt: 1700000030, CCProject: "agentmux", NameOrigin: tmux.ManualNameOrigin("my-task")},
		tmux.Session{ID: "$31", Name: "agentmux-7", CreatedAt: 1700000031, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-7")},
		// Auto-named originally, later renamed directly via tmux CLI -> treated as manual.
		tmux.Session{ID: "$32", Name: "renamed-in-cli", CreatedAt: 1700000032, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("agentmux-8")},
		// Already carries the target project's prefix -> nothing to rename.
		tmux.Session{ID: "$33", Name: "todo-3", CreatedAt: 1700000033, CCProject: "agentmux", NameOrigin: tmux.AutoNameOrigin("todo-3")},
	)
	env.tmux.mu.Unlock()

	for _, tc := range []struct {
		id, wantName string
		rename       bool
	}{
		{"$30", "my-task", true},
		{"$31", "agentmux-7", false},
		{"$32", "renamed-in-cli", true},
		{"$33", "todo-3", true},
	} {
		code, resp := setProject(t, env, tc.id, map[string]any{"project": "todo", "rename_auto_name": tc.rename})
		if code != http.StatusOK {
			t.Fatalf("%s: status = %d", tc.id, code)
		}
		if resp.Renamed || resp.TmuxSessionName != tc.wantName {
			t.Fatalf("%s: unexpected response %+v", tc.id, resp)
		}
		if s := sessionByID(env, tc.id); s.CCProject != "todo" || s.Name != tc.wantName {
			t.Fatalf("%s: session = %+v", tc.id, s)
		}
	}
	env.tmux.mu.Lock()
	renames := len(env.tmux.renameCalls)
	env.tmux.mu.Unlock()
	if renames != 0 {
		t.Fatalf("expected no tmux renames, got %d", renames)
	}
}

func TestSetSessionProject_Validation(t *testing.T) {
	env := setupTestEnv(t)
	cases := []struct {
		name   string
		id     string
		body   any
		status int
	}{
		{"invalid id", "$1;rm", map[string]any{"project": "x"}, http.StatusBadRequest},
		{"unknown session", "$999", map[string]any{"project": "x"}, http.StatusNotFound},
		{"control chars", "$10", map[string]any{"project": "a\nb"}, http.StatusBadRequest},
		{"too long", "$10", map[string]any{"project": strings.Repeat("p", maxProjectNameLen+1)}, http.StatusBadRequest},
		{"bad json", "$10", "not-an-object", http.StatusBadRequest},
	}
	for _, tc := range cases {
		rec := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/"+url.PathEscape(tc.id)+"/project", env.token, tc.body)
		if rec.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.status, rec.Body.String())
		}
	}
	if got := sessionByID(env, "$10").CCProject; got != "agentmux" {
		t.Fatalf("rejected requests must not touch @cc_project, got %q", got)
	}

	recNoAuth := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/$10/project", "", map[string]any{"project": "x"})
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", recNoAuth.Code)
	}
}
