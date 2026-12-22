package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
)

func TestReorderSessionEndpoints(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	mt := newMockTmux()
	for i, name := range []string{"a", "b", "c"} {
		id := string(rune('1' + i))
		mt.sessions = append(mt.sessions, tmux.Session{ID: "$" + id, Name: name, CreatedAt: 100})
		mt.panes = append(mt.panes, tmux.Pane{SessionID: "$" + id, WindowID: "@" + id, WindowActive: true, PaneID: "%" + id, PaneActive: true, Command: "zsh"})
	}
	sm := state.NewMachine(st)
	reg := provider.NewRegistry()
	srv := New(Deps{
		AuthToken: "tok", Store: st, Tmux: mt, Registry: reg, StateMachine: sm,
		Builder: tree.NewBuilder(mt, nil, st, reg, &config.ProjectRegistry{}, sm),
	})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	order := func() string {
		var out tree.TreeResponse
		if err := json.Unmarshal(call(http.MethodGet, "/api/tree", "").Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, n := range out.Roots {
			names = append(names, n.TmuxSessionName)
		}
		return strings.Join(names, " ")
	}

	if got := order(); got != "a b c" {
		t.Fatalf("default order = %q", got)
	}
	for _, tc := range []struct {
		path, body string
		status     int
		order      string
	}{
		// Each GET right after a move must not get the tree built before it.
		{"/api/tree/reorder", `{"node_key":"tmux:$3:100","target_key":"tmux:$1:100","placement":"before"}`, 204, "c a b"},
		{"/api/tree/reorder", `{"node_key":"tmux:$3:100","target_key":"tmux:$1:100","placement":"after"}`, 204, "a c b"},
		{"/api/tree/reorder", `{"node_key":"tmux:$3:100","target_key":"tmux:$1:100","placement":"inside"}`, 400, "a c b"},
		{"/api/tree/reorder", `{"node_key":"tmux:$3:100"}`, 400, "a c b"},
		{"/api/tree/reorder", `{`, 400, "a c b"},
		{"/api/tree/reorder", `{"node_key":"tmux:$3:999","target_key":"tmux:$1:100","placement":"after"}`, 404, "a c b"},
		{"/api/tree/reorder/reset", `{}`, 400, "a c b"},
		{"/api/tree/reorder/reset", `{"node_key":"tmux:$2:100"}`, 204, "a b c"},
	} {
		if rec := call(http.MethodPost, tc.path, tc.body); rec.Code != tc.status {
			t.Fatalf("POST %s %s = %d %s, want %d", tc.path, tc.body, rec.Code, rec.Body.String(), tc.status)
		}
		if got := order(); got != tc.order {
			t.Fatalf("after %s: order = %q, want %q", tc.body, got, tc.order)
		}
	}
}
