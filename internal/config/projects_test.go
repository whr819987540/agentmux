package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectsLoadAndInfer(t *testing.T) {
	tmp := t.TempDir()
	home := tmp
	t.Setenv("HOME", home)

	tomlContent := `
[rootproj]
host = "local"
path = "~/projects"
color = "#111111"

[agentsview]
host = "local"
path = "~/projects/agentsview"
color = "#6A1B9A"

[autodl-tmp]
host = "local"
path = "~/projects/autodl-tmp"
color = "#4E342E"
`
	pPath := filepath.Join(tmp, "projects.toml")
	if err := os.WriteFile(pPath, []byte(tomlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := LoadProjects(pPath)
	if err != nil {
		t.Fatalf("LoadProjects() error = %v", err)
	}

	// 1. Explicit @cc_project wins
	name, color := reg.InferProject("agentsview", filepath.Join(home, "projects/autodl-tmp"), "other-1")
	if name != "agentsview" || color != "#6A1B9A" {
		t.Errorf("explicit @cc_project got (%q, %q), want (agentsview, #6A1B9A)", name, color)
	}

	// 2. Longest prefix path match wins over shorter ~/projects
	name, color = reg.InferProject("", filepath.Join(home, "projects/agentsview/internal/server"), "random")
	if name != "agentsview" || color != "#6A1B9A" {
		t.Errorf("longest prefix got (%q, %q), want (agentsview, #6A1B9A)", name, color)
	}

	// Ensure /projects/agentsview2 does NOT match /projects/agentsview
	name, _ = reg.InferProject("", filepath.Join(home, "projects/agentsview2"), "plain")
	if name != "rootproj" {
		t.Errorf("boundary prefix match got %q, want rootproj", name)
	}

	// 3. Fallback <proj>-<num>
	name, color = reg.InferProject("", "/tmp/unrelated", "autodl-tmp-10")
	if name != "autodl-tmp" || color != "#4E342E" {
		t.Errorf("session name fallback got (%q, %q), want (autodl-tmp, #4E342E)", name, color)
	}

	// Unregistered <proj>-<num> still infers name
	name, color = reg.InferProject("", "/tmp/unrelated", "custom-2")
	if name != "custom" || color != "" {
		t.Errorf("unregistered fallback got (%q, %q), want (custom, '')", name, color)
	}

	// 4. Non-matching session name returns ""
	name, color = reg.InferProject("", "/tmp/unrelated", "scratch")
	if name != "" || color != "" {
		t.Errorf("non-matching got (%q, %q), want ('', '')", name, color)
	}
}

func TestProjectsAutoDiscoveryAndRefresh(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	projectsRoot := filepath.Join(home, "projects")
	for _, dir := range []string{
		filepath.Join(projectsRoot, "agentsview"),
		filepath.Join(projectsRoot, "agentmux"),
		filepath.Join(projectsRoot, ".hidden-dir"),
		filepath.Join(home, "Downloads"),
		filepath.Join(home, "chat"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Plain file inside ~/projects should not be discovered as a project directory
	if err := os.WriteFile(filepath.Join(projectsRoot, "README.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	tomlContent := `
[agentsview]
host = "local"
path = "~/projects/agentsview"
color = "#6A1B9A"

[chat]
host = "local"
path = "~/chat"
color = "#4E342E"
`
	pPath := filepath.Join(home, "projects.toml")
	if err := os.WriteFile(pPath, []byte(tomlContent), 0o600); err != nil {
		t.Fatal(err)
	}

	reg, err := LoadProjects(pPath)
	if err != nil {
		t.Fatalf("LoadProjects() error = %v", err)
	}

	// Unregistered ~/projects/agentmux must be auto-discovered
	am, ok := reg.Lookup("agentmux")
	if !ok {
		t.Fatalf("expected unregistered ~/projects/agentmux to be discovered, got list=%+v", reg.List())
	}
	if am.ExpandedPath != filepath.Join(projectsRoot, "agentmux") || am.Path != "~/projects/agentmux" || am.Source != "discovered" {
		t.Errorf("unexpected agentmux info: %+v", am)
	}

	// Registered agentsview preserves color and registered source
	av, ok := reg.Lookup("agentsview")
	if !ok || av.Color != "#6A1B9A" || av.Source != "registered" {
		t.Errorf("unexpected registered agentsview info: %+v (ok=%v)", av, ok)
	}

	// Hidden dirs, files, and ~/Downloads (directly under $HOME) must NOT be auto-discovered
	for _, excluded := range []string{".hidden-dir", "README.md", "Downloads"} {
		if _, found := reg.Lookup(excluded); found {
			t.Errorf("did not expect %q to be discovered", excluded)
		}
	}

	// InferProject matches discovered ~/projects/agentmux/web
	inferred, _ := reg.InferProject("", filepath.Join(projectsRoot, "agentmux", "web"), "random")
	if inferred != "agentmux" {
		t.Errorf("InferProject for discovered subdir = %q, want agentmux", inferred)
	}

	// Creating a new project directory at runtime shows up after ForceRefresh
	newProjDir := filepath.Join(projectsRoot, "brand-new-app")
	if err := os.MkdirAll(newProjDir, 0o755); err != nil {
		t.Fatal(err)
	}
	reg.ForceRefresh()
	if _, ok := reg.Lookup("brand-new-app"); !ok {
		t.Errorf("expected brand-new-app to appear after ForceRefresh")
	}
}

func TestFallbackProjectRegistryHotReloadAfterParseError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	alphaDir := filepath.Join(home, "projects", "alpha")
	if err := os.MkdirAll(alphaDir, 0o755); err != nil {
		t.Fatal(err)
	}

	pPath := filepath.Join(home, "projects.toml")
	if err := os.WriteFile(pPath, []byte("[alpha\npath = \"~/projects/alpha\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Startup LoadProjects fails on malformed TOML.
	if _, err := LoadProjects(pPath); err == nil {
		t.Fatalf("expected LoadProjects to fail on invalid TOML")
	}

	// Fallback registry remains dynamic and bound to pPath.
	curTime := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	reg := NewFallbackProjectRegistry(pPath)
	reg.nowFn = func() time.Time { return curTime }

	// Calling List/Lookup while file is still broken yields empty results without crashing.
	if got := reg.List(); len(got) != 0 {
		t.Fatalf("expected 0 projects while projects.toml is invalid, got %+v", got)
	}
	if _, ok := reg.Lookup("alpha"); ok {
		t.Fatalf("did not expect alpha while projects.toml is invalid")
	}

	// User fixes projects.toml -> hot reload succeeds immediately via Refresh() (via Lookup/InferProject),
	// even before the 2s TTL expires.
	validTOML := `
[alpha]
host = "local"
path = "~/projects/alpha"
color = "#123456"
`
	if err := os.WriteFile(pPath, []byte(validTOML), 0o600); err != nil {
		t.Fatal(err)
	}

	info, ok := reg.Lookup("alpha")
	if !ok {
		t.Fatalf("expected alpha to hot-reload after fixing projects.toml; list=%+v", reg.List())
	}
	if info.Color != "#123456" || info.Source != "registered" || info.ExpandedPath != alphaDir {
		t.Errorf("unexpected reloaded alpha info: %+v", info)
	}

	name, color := reg.InferProject("", filepath.Join(alphaDir, "cmd"), "random")
	if name != "alpha" || color != "#123456" {
		t.Errorf("InferProject after hot reload = (%q, %q), want (alpha, #123456)", name, color)
	}

	// Even if the file is later broken after TTL, previously loaded data stays intact
	// until the file is fixed again.
	curTime = curTime.Add(projectRefreshTTL + time.Second)
	if err := os.WriteFile(pPath, []byte("[broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info2, ok := reg.Lookup("alpha"); !ok || info2.Color != "#123456" {
		t.Errorf("expected previous valid alpha to survive transient parse error, got (%+v, %v)", info2, ok)
	}

	// Fixing the file with an updated color reloads immediately.
	updatedTOML := `
[alpha]
host = "local"
path = "~/projects/alpha"
color = "#654321"
`
	if err := os.WriteFile(pPath, []byte(updatedTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if info3, ok := reg.Lookup("alpha"); !ok || info3.Color != "#654321" {
		t.Errorf("expected alpha color to update to #654321 after second fix, got (%+v, %v)", info3, ok)
	}
}
