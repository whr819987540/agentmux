package config

import (
	"os"
	"path/filepath"
	"testing"
)

// R4-server-05: --rotate-token replaced a symlinked config.toml by a regular file and
// left the old token in the file it pointed to.
func TestR4_TokenWritesFollowSymlinks(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "dotfiles")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(repo, "agentmux.toml")
	if err := os.WriteFile(target, []byte("auth_token = \"old-token\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "config.toml")
	if err := os.Symlink(filepath.Join("dotfiles", "agentmux.toml"), link); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(link)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := cfg.RotateAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("config.toml is no longer a symlink: %v %v", info, err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "auth_token = \""+tok+"\"\n" {
		t.Fatalf("link target = %q, %v; want the new token", data, err)
	}
	if info, _ := os.Stat(target); info.Mode().Perm() != 0o600 {
		t.Fatalf("target mode = %v, want 0600", info.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(repo, ".config-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	// The link exists before the file: the token is created where it points.
	dangling := filepath.Join(dir, "new.toml")
	if err := os.Symlink(filepath.Join(repo, "new.toml"), dangling); err != nil {
		t.Fatal(err)
	}
	c2 := &Config{ConfigPath: dangling}
	if _, err := c2.EnsureAuthToken(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(filepath.Join(repo, "new.toml")); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("target of the dangling link: %v %v", info, err)
	}

	// The repository is missing: an error, and the link stays.
	gone := filepath.Join(dir, "gone.toml")
	if err := os.Symlink(filepath.Join(dir, "not-mounted", "agentmux.toml"), gone); err != nil {
		t.Fatal(err)
	}
	c3 := &Config{ConfigPath: gone}
	if _, err := c3.EnsureAuthToken(); err == nil {
		t.Fatal("writing through a link into a missing directory should fail")
	}
	if info, err := os.Lstat(gone); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
}

// R4-server-02: tmux_socket takes a path too, with ~ like every other path key.
func TestR4_TmuxSocketExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "config.toml")
	for in, want := range map[string]string{
		"~/run/tmux.sock":     filepath.Join(home, "run", "tmux.sock"),
		"/tmp/tmux-1000/work": "/tmp/tmux-1000/work",
		"work":                "work",
	} {
		if err := os.WriteFile(path, []byte("tmux_socket = \""+in+"\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil || cfg.TmuxSocket != want {
			t.Errorf("tmux_socket %q loaded as %q, %v; want %q", in, cfg.TmuxSocket, err, want)
		}
	}
}
