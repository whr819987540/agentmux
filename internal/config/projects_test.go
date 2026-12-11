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
