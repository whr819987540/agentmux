package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/whr-pc/agentmux/internal/tmux"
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

func TestEnsureAuthTokenPreservesExistingFileWithoutOverrides(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	initial := strings.Join([]string{
		`listen_addr = "127.0.0.1:22999"`,
		`data_dir = "~/custom-data"`,
		`custom_key = "preserve-me"`,
		"",
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	envDataDir := filepath.Join(tmp, "env-data")
	t.Setenv("AGENTMUX_LISTEN_ADDR", "127.0.0.1:23000")
	t.Setenv("AGENTMUX_DATA_DIR", envDataDir)
	t.Setenv("AGENTMUX_TMUX_SOCKET", "temp-sock")
	t.Setenv("AGENTMUX_UPDATE_REPO", "override/repo")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	// Simulate --listen CLI override.
	cfg.ListenAddr = "0.0.0.0:24000"

	generated, err := cfg.EnsureAuthToken()
	if err != nil {
		t.Fatalf("EnsureAuthToken() error = %v", err)
	}
	if !generated {
		t.Fatalf("expected generated = true")
	}

	// Runtime overrides must remain active in memory.
	if cfg.ListenAddr != "0.0.0.0:24000" {
		t.Errorf("in-memory ListenAddr = %q, want 0.0.0.0:24000", cfg.ListenAddr)
	}
	if cfg.DataDir != envDataDir {
		t.Errorf("in-memory DataDir = %q, want %q", cfg.DataDir, envDataDir)
	}
	if cfg.TmuxSocket != "temp-sock" {
		t.Errorf("in-memory TmuxSocket = %q, want temp-sock", cfg.TmuxSocket)
	}
	if cfg.UpdateRepo != "override/repo" {
		t.Errorf("in-memory UpdateRepo = %q, want override/repo", cfg.UpdateRepo)
	}

	// Permissions must remain 0600.
	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", cfgPath, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("config file mode = %o, want 0600", mode)
	}

	// Persisted TOML must contain generated auth_token and original file keys only,
	// with zero CLI or env overrides baked in.
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", cfgPath, err)
	}
	raw := make(map[string]any)
	if _, err := toml.Decode(string(data), &raw); err != nil {
		t.Fatalf("decode persisted config: %v\n%s", err, string(data))
	}
	if raw["auth_token"] != cfg.AuthToken {
		t.Errorf("persisted auth_token = %v, want %q", raw["auth_token"], cfg.AuthToken)
	}
	if raw["listen_addr"] != "127.0.0.1:22999" {
		t.Errorf("persisted listen_addr = %v, want 127.0.0.1:22999", raw["listen_addr"])
	}
	if raw["data_dir"] != "~/custom-data" {
		t.Errorf("persisted data_dir = %v, want ~/custom-data", raw["data_dir"])
	}
	if raw["custom_key"] != "preserve-me" {
		t.Errorf("persisted custom_key = %v, want preserve-me", raw["custom_key"])
	}
	if _, exists := raw["tmux_socket"]; exists {
		t.Errorf("unexpected env override tmux_socket persisted: %v", raw["tmux_socket"])
	}
	if _, exists := raw["update_repo"]; exists {
		t.Errorf("unexpected env override update_repo persisted: %v", raw["update_repo"])
	}
}

func TestEnsureAuthTokenMissingFileDoesNotPersistOverrides(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "nested", "config.toml")

	envDataDir := filepath.Join(tmp, "ephemeral-data")
	t.Setenv("AGENTMUX_LISTEN_ADDR", "127.0.0.1:23111")
	t.Setenv("AGENTMUX_DATA_DIR", envDataDir)
	t.Setenv("AGENTMUX_TMUX_SOCKET", "ephemeral-sock")
	t.Setenv("AGENTMUX_AGENTSVIEW_URL", "http://127.0.0.1:29999")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	// Simulate --listen CLI flag.
	cfg.ListenAddr = "0.0.0.0:25000"

	generated, err := cfg.EnsureAuthToken()
	if err != nil {
		t.Fatalf("EnsureAuthToken() error = %v", err)
	}
	if !generated {
		t.Fatalf("expected generated = true")
	}

	// Runtime overrides remain active in memory.
	if cfg.ListenAddr != "0.0.0.0:25000" {
		t.Errorf("in-memory ListenAddr = %q, want 0.0.0.0:25000", cfg.ListenAddr)
	}
	if cfg.DataDir != envDataDir {
		t.Errorf("in-memory DataDir = %q, want %q", cfg.DataDir, envDataDir)
	}
	if cfg.TmuxSocket != "ephemeral-sock" {
		t.Errorf("in-memory TmuxSocket = %q, want ephemeral-sock", cfg.TmuxSocket)
	}
	if cfg.AgentsViewURL != "http://127.0.0.1:29999" {
		t.Errorf("in-memory AgentsViewURL = %q, want http://127.0.0.1:29999", cfg.AgentsViewURL)
	}

	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("Stat(%s) error = %v", cfgPath, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("config file mode = %o, want 0600", mode)
	}

	// Persisted file must contain defaults + generated auth_token, NOT env/CLI overrides.
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile(%s) error = %v", cfgPath, err)
	}
	var persisted Config
	if _, err := toml.Decode(string(data), &persisted); err != nil {
		t.Fatalf("decode persisted config: %v\n%s", err, string(data))
	}
	def := DefaultConfig()
	if persisted.AuthToken != cfg.AuthToken {
		t.Errorf("persisted AuthToken = %q, want %q", persisted.AuthToken, cfg.AuthToken)
	}
	if persisted.ListenAddr != def.ListenAddr {
		t.Errorf("persisted ListenAddr = %q, want default %q", persisted.ListenAddr, def.ListenAddr)
	}
	if persisted.DataDir != def.DataDir {
		t.Errorf("persisted DataDir = %q, want default %q", persisted.DataDir, def.DataDir)
	}
	if persisted.TmuxSocket != "" {
		t.Errorf("persisted TmuxSocket = %q, want empty", persisted.TmuxSocket)
	}
	if persisted.AgentsViewURL != def.AgentsViewURL {
		t.Errorf("persisted AgentsViewURL = %q, want default %q", persisted.AgentsViewURL, def.AgentsViewURL)
	}
}

func TestSecretEnvVarsAreScrubbedFromTmuxEnvironment(t *testing.T) {
	if len(SecretEnvVars) == 0 {
		t.Fatal("SecretEnvVars must list the secret-bearing environment variables")
	}
	for _, key := range SecretEnvVars {
		if got := tmux.SanitizedEnviron([]string{key + "=secret"}); len(got) != 0 {
			t.Fatalf("tmux.SanitizedEnviron keeps secret %s: %v", key, got)
		}
	}
}

func TestLoadWSAllowedOriginsFromFileAndEnv(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(`ws_allowed_origins = ["https://agentmux.example"]`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTMUX_AGENTSVIEW_CONFIG_PATH", filepath.Join(tmp, "missing-av.toml"))

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.WSAllowedOrigins) != 1 || cfg.WSAllowedOrigins[0] != "https://agentmux.example" {
		t.Fatalf("WSAllowedOrigins from file = %v", cfg.WSAllowedOrigins)
	}

	t.Setenv("AGENTMUX_WS_ALLOWED_ORIGINS", " https://a.example, b.example:8443 ,,http://localhost:5173 ")
	cfg, err = Load(cfgPath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []string{"https://a.example", "b.example:8443", "http://localhost:5173"}
	if strings.Join(cfg.WSAllowedOrigins, "|") != strings.Join(want, "|") {
		t.Fatalf("WSAllowedOrigins from env = %v, want %v", cfg.WSAllowedOrigins, want)
	}

	// An unset list is not persisted when the token is generated into a new file.
	fresh := filepath.Join(tmp, "fresh.toml")
	c := &Config{ConfigPath: fresh}
	if _, err := c.EnsureAuthToken(); err != nil {
		t.Fatalf("EnsureAuthToken: %v", err)
	}
	data, err := os.ReadFile(fresh)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "ws_allowed_origins") {
		t.Fatalf("empty ws_allowed_origins must be omitted from persisted config:\n%s", data)
	}
}
