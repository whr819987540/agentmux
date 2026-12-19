package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
)

func TestHandleGetTreeIncludeExitedChildrenParam(t *testing.T) {
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "state.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	mainDir := filepath.Join(tmpDir, "agy-main")
	procRoot := filepath.Join(tmpDir, "proc")
	if err := os.MkdirAll(filepath.Join(mainDir, "presence"), 0o755); err != nil {
		t.Fatal(err)
	}
	pidDir := filepath.Join(procRoot, "4242")
	_ = os.MkdirAll(filepath.Join(pidDir, "task", "4242"), 0o755)
	_ = os.MkdirAll(filepath.Join(pidDir, "fd"), 0o755)
	_ = os.WriteFile(filepath.Join(pidDir, "comm"), []byte("agy\n"), 0o644)
	_ = os.WriteFile(filepath.Join(pidDir, "cmdline"), []byte("agy\x00"), 0o644)
	_ = os.Symlink(filepath.Join(mainDir, "presence", "parent-cid.lock"), filepath.Join(pidDir, "fd", "10"))

	mt := newMockTmux()
	mt.sessions = []tmux.Session{
		{ID: "$1", Name: "proj-1", CreatedAt: 1700000001, CCProject: "proj"},
	}
	mt.panes = []tmux.Pane{
		{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 4242, CWD: "/tmp/proj"},
	}

	parentAV := "antigravity-cli:parent-cid"
	childAV := "antigravity-cli:exited-child-cid"
	av := newMockAV()
	av.sessions[parentAV] = agentsview.Session{ID: parentAV, Agent: "antigravity-cli", DisplayName: "Parent Live", Project: "proj"}
	av.sessions[childAV] = agentsview.Session{ID: childAV, Agent: "antigravity-cli", DisplayName: "Exited Child", Project: "proj"}
	av.continuations = []agentsview.Continuation{
		{SessionID: childAV, PreviousSessionID: parentAV},
	}

	reg := provider.NewRegistry(
		provider.NewAGYProvider(provider.AGYOptions{
			MainDir:     mainDir,
			ProfilesDir: filepath.Join(tmpDir, "profiles"),
			BinDir:      filepath.Join(tmpDir, "bin"),
			ProcRoot:    procRoot,
		}),
	)
	sm := state.NewMachine(st)
	builder := tree.NewBuilder(mt, av, st, reg, &config.ProjectRegistry{}, sm)
	srv := New(Deps{
		AuthToken:    "tok",
		Store:        st,
		Tmux:         mt,
		AV:           av,
		Registry:     reg,
		Builder:      builder,
		StateMachine: sm,
	})

	getTree := func(path string) tree.TreeResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d body = %s", path, rec.Code, rec.Body.String())
		}
		var out tree.TreeResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return out
	}

	plain := getTree("/api/tree")
	if plain.IncludeExitedChildren {
		t.Fatal("default /api/tree should have include_exited_children=false")
	}
	if len(plain.Roots) != 1 || len(plain.Roots[0].Children) != 0 {
		t.Fatalf("default /api/tree should prune exited child, got %+v", plain.Roots)
	}

	expanded := getTree("/api/tree?include_exited_children=1")
	if !expanded.IncludeExitedChildren {
		t.Fatal("/api/tree?include_exited_children=1 should have include_exited_children=true")
	}
	if len(expanded.Roots) != 1 || len(expanded.Roots[0].Children) != 1 {
		t.Fatalf("expected 1 exited ghost child under parent, got %+v", expanded.Roots)
	}
	child := expanded.Roots[0].Children[0]
	if child.Kind != "ghost" || child.AVSessionID != childAV || child.Title != "Exited Child" {
		t.Fatalf("unexpected ghost child: %+v", child)
	}

	expandedTrue := getTree("/api/tree?include_exited_children=true")
	if !expandedTrue.IncludeExitedChildren || len(expandedTrue.Roots[0].Children) != 1 {
		t.Fatalf("expected include_exited_children=true to expand exited child, got %+v", expandedTrue.Roots)
	}
}
