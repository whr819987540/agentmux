package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/whr-pc/agentmux/internal/config"
)

func TestHandleListDirs_And_DeriveDiscoveredProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	projectsRoot := filepath.Join(home, "projects")
	agentmuxDir := filepath.Join(projectsRoot, "agentmux")
	nestedWeb := filepath.Join(agentmuxDir, "web")
	hiddenDir := filepath.Join(projectsRoot, ".secret")
	for _, d := range []string{
		filepath.Join(agentmuxDir, ".git"),
		nestedWeb,
		filepath.Join(projectsRoot, "agentsview"),
		hiddenDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(projectsRoot, "note.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	tomlPath := filepath.Join(home, "projects.toml")
	if err := os.WriteFile(tomlPath, []byte(`
[agentsview]
host = "local"
path = "~/projects/agentsview"
color = "#6A1B9A"
`), 0o600); err != nil {
		t.Fatal(err)
	}

	env := setupTestEnv(t)
	reg, err := config.LoadProjects(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	env.srv.deps.Projects = reg

	// Unauthenticated request rejected
	recUnauth := doAuthReq(t, env.handler, http.MethodGet, "/api/fs/dirs", "", nil)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("unauth /api/fs/dirs = %d, want 401", recUnauth.Code)
	}

	// Default path resolves to ~/projects and lists agentmux (with is_git=true) and agentsview (registered)
	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/fs/dirs", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/fs/dirs = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp fsDirsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode fsDirsResponse: %v", err)
	}
	if !resp.Exists || resp.Path != projectsRoot || resp.DisplayPath != "~/projects" {
		t.Fatalf("unexpected default dirs header: %+v", resp)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("expected 2 non-hidden dir entries, got %+v", resp.Entries)
	}
	if resp.Entries[0].Name != "agentmux" || !resp.Entries[0].IsGit || resp.Entries[0].Registered {
		t.Errorf("unexpected agentmux entry: %+v", resp.Entries[0])
	}
	if resp.Entries[1].Name != "agentsview" || !resp.Entries[1].Registered || resp.Entries[1].ProjectColor != "#6A1B9A" {
		t.Errorf("unexpected agentsview entry: %+v", resp.Entries[1])
	}

	// show_hidden=1 includes .secret
	recHidden := doAuthReq(t, env.handler, http.MethodGet, "/api/fs/dirs?path=~/projects&show_hidden=1", env.token, nil)
	if recHidden.Code != http.StatusOK {
		t.Fatalf("show_hidden status = %d", recHidden.Code)
	}
	var hiddenResp fsDirsResponse
	_ = json.Unmarshal(recHidden.Body.Bytes(), &hiddenResp)
	if len(hiddenResp.Entries) != 3 {
		t.Fatalf("expected 3 entries with show_hidden=1, got %+v", hiddenResp.Entries)
	}

	// Navigating into ~/projects/agentmux finds web subdirectory
	recSub := doAuthReq(t, env.handler, http.MethodGet, "/api/fs/dirs?path=~/projects/agentmux", env.token, nil)
	if recSub.Code != http.StatusOK {
		t.Fatalf("subdir status = %d", recSub.Code)
	}
	var subResp fsDirsResponse
	_ = json.Unmarshal(recSub.Body.Bytes(), &subResp)
	if !subResp.Exists || subResp.Parent != projectsRoot || len(subResp.Entries) != 1 || subResp.Entries[0].Name != "web" {
		t.Fatalf("unexpected subdir response: %+v", subResp)
	}

	// Nonexistent path returns exists=false and falls back to nearest existing parent
	recMissing := doAuthReq(t, env.handler, http.MethodGet, "/api/fs/dirs?path=~/projects/does-not-exist", env.token, nil)
	if recMissing.Code != http.StatusOK {
		t.Fatalf("missing path status = %d", recMissing.Code)
	}
	var missingResp fsDirsResponse
	_ = json.Unmarshal(recMissing.Body.Bytes(), &missingResp)
	if missingResp.Exists || missingResp.Path != projectsRoot {
		t.Fatalf("expected fallback to ~/projects with exists=false, got %+v", missingResp)
	}

	// Derive with project="agentmux" and empty cwd resolves to auto-discovered ~/projects/agentmux
	recDerive := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/derive", env.token, map[string]any{
		"project":    "agentmux",
		"cwd":        "",
		"agent_type": "shell",
	})
	if recDerive.Code != http.StatusOK {
		t.Fatalf("derive discovered project status = %d, body=%s", recDerive.Code, recDerive.Body.String())
	}
	env.tmux.mu.Lock()
	gotCWD := env.tmux.newCalls[len(env.tmux.newCalls)-1].CWD
	env.tmux.mu.Unlock()
	if gotCWD != agentmuxDir {
		t.Errorf("derived CWD = %q, want %q", gotCWD, agentmuxDir)
	}
}
