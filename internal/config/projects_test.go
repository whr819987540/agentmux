package config

import (
	"os"
	"path/filepath"
	"testing"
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
