package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDefaultsAndEnvOverrides(t *testing.T) {
	tmp := t.TempDir()
	avCfg := filepath.Join(tmp, "av.toml")
	if err := os.WriteFile(avCfg, []byte(`auth_token = "av-secret-token"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgPath := filepath.Join(tmp, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(`listen_addr = "127.0.0.1:22999"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AGENTMUX_LISTEN_ADDR", "127.0.0.1:23000")
	t.Setenv("AGENTMUX_AGENTSVIEW_CONFIG_PATH", avCfg)
	t.Setenv("AGENTMUX_TMUX_SOCKET", "custom-sock")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ListenAddr != "127.0.0.1:23000" {
		t.Errorf("ListenAddr = %q, want 127.0.0.1:23000", cfg.ListenAddr)
	}
	if cfg.AVAuthToken != "av-secret-token" {
		t.Errorf("AVAuthToken = %q, want av-secret-token", cfg.AVAuthToken)
	}
	if cfg.TmuxSocket != "custom-sock" {
		t.Errorf("TmuxSocket = %q, want custom-sock", cfg.TmuxSocket)
	}

	// AGENTMUX_AV_TOKEN overrides file
	t.Setenv("AGENTMUX_AV_TOKEN", "override-av-token")
	cfg2, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() with AV token override error = %v", err)
	}
	if cfg2.AVAuthToken != "override-av-token" {
		t.Errorf("AVAuthToken = %q, want override-av-token", cfg2.AVAuthToken)
	}
}

func TestEnsureAuthTokenPersistsWith0600(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "sub", "config.toml")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AuthToken != "" {
		t.Fatalf("expected empty AuthToken initially, got %q", cfg.AuthToken)
	}

	generated, err := cfg.EnsureAuthToken()
	if err != nil {
		t.Fatalf("EnsureAuthToken() error = %v", err)
	}
	if !generated {
		t.Fatalf("expected generated = true")
	}
	if len(cfg.AuthToken) < 40 {
		t.Fatalf("unexpected token length %d (%q)", len(cfg.AuthToken), cfg.AuthToken)
	}
	if strings.ContainsAny(cfg.AuthToken, "+/=") {
		t.Fatalf("expected URL-safe raw base64 token, got %q", cfg.AuthToken)
	}

	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", cfgPath, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("config file mode = %o, want 0600", mode)
	}

	// Reload and ensure EnsureAuthToken does not overwrite
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("reload error = %v", err)
	}
	if reloaded.AuthToken != cfg.AuthToken {
		t.Errorf("reloaded AuthToken = %q, want %q", reloaded.AuthToken, cfg.AuthToken)
	}
	generatedAgain, err := reloaded.EnsureAuthToken()
	if err != nil {
		t.Fatalf("second EnsureAuthToken() error = %v", err)
	}
	if generatedAgain {
		t.Errorf("expected generatedAgain = false")
	}
}

func TestExpandPath(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	if got := ExpandPath("~/foo/bar"); got != filepath.Join(home, "foo/bar") {
		t.Errorf("ExpandPath(~/foo/bar) = %q", got)
	}
	if got := ExpandPath("~"); got != home {
		t.Errorf("ExpandPath(~) = %q", got)
	}
	if got := ExpandPath("/abs/path"); got != "/abs/path" {
		t.Errorf("ExpandPath(/abs/path) = %q", got)
	}
}
