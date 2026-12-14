package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// R3-L-16: unknown keys were dropped silently (toml.MetaData was discarded).
// They now produce warnings with the nearest real key, and never an error: an
// old key left in the live config must not stop the service from starting.
func TestR3L16_UnknownKeysWarnWithSuggestion(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "config.toml")
	content := `# AgentMux
listen_adr = "127.0.0.1:23001"
auth_token = "tok"
data_dir = "` + tmp + `"
legacy_feature_flag = true
[tmux]
socket = "x"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load must not fail on unknown keys: %v", err)
	}
	joined := strings.Join(cfg.Warnings, "\n")
	for _, want := range []string{
		`unknown key "listen_adr" is ignored (did you mean "listen_addr"?)`,
		`unknown key "legacy_feature_flag" is ignored`,
		`unknown key "tmux.socket" is ignored (did you mean "tmux_socket"?)`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("warnings %q lack %q", joined, want)
		}
	}
	if strings.Contains(joined, `"legacy_feature_flag" is ignored (did you mean`) {
		t.Fatalf("an unrelated key got a suggestion: %q", joined)
	}
	if cfg.ListenAddr != "127.0.0.1:22180" || cfg.AuthToken != "tok" {
		t.Fatalf("known keys must still load: %+v", cfg)
	}

	clean := filepath.Join(tmp, "clean.toml")
	if err := os.WriteFile(clean, []byte(`listen_addr = "127.0.0.1:1"`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err := Load(clean); err != nil || len(cfg.Warnings) != 0 {
		t.Fatalf("clean config: %v %v", cfg.Warnings, err)
	}
}

// R3-L-16: every documented environment variable really overrides its key,
// and every config key with an override is listed.
func TestR3L16_EnvVarTableIsComplete(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	base, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range EnvVars {
		t.Run(ev.Name, func(t *testing.T) {
			t.Setenv(ev.Name, "/override-value")
			cfg, err := Load(cfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(cfg, base) {
				t.Fatalf("%s changed nothing", ev.Name)
			}
		})
	}
	listed := map[string]bool{}
	for _, ev := range EnvVars {
		listed[ev.Key] = true
	}
	for _, k := range KnownKeys() {
		if !listed[k] {
			t.Fatalf("config key %q has no documented environment override", k)
		}
	}
}

// R3-L-16: --rotate-token rewrites only the auth_token line; comments, other
// keys and tables stay. It refuses when the environment overrides the token.
func TestR3L16_RotateAuthToken(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "config.toml")
	orig := `# my AgentMux settings
listen_addr = "127.0.0.1:22180"   # keep
auth_token = "old-token"
data_dir = "` + tmp + `"
ws_allowed_origins = ["https://a.example"]
`
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := cfg.RotateAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	if tok == "" || tok == "old-token" || cfg.AuthToken != tok {
		t.Fatalf("new token = %q", tok)
	}
	got, _ := os.ReadFile(path)
	want := strings.Replace(orig, `auth_token = "old-token"`, `auth_token = "`+tok+`"`, 1)
	if string(got) != want {
		t.Fatalf("config after rotation:\n%s\nwant:\n%s", got, want)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode())
	}
	reloaded, err := Load(path)
	if err != nil || reloaded.AuthToken != tok {
		t.Fatalf("reload: %q %v", reloaded.AuthToken, err)
	}

	// No auth_token yet, and a table that has its own auth_token key.
	noTok := filepath.Join(tmp, "notok.toml")
	if err := os.WriteFile(noTok, []byte("listen_addr = \"127.0.0.1:1\"\n[other]\nauth_token = \"not-ours\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c2 := &Config{ConfigPath: noTok}
	tok2, err := c2.RotateAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(noTok)
	if !strings.HasPrefix(string(got), `auth_token = "`+tok2+`"`) || !strings.Contains(string(got), `auth_token = "not-ours"`) {
		t.Fatalf("rotation without a top-level token:\n%s", got)
	}

	// A missing file gets a fresh config with the token.
	fresh := &Config{ConfigPath: filepath.Join(tmp, "new", "config.toml")}
	if tok3, err := fresh.RotateAuthToken(); err != nil || tok3 == "" {
		t.Fatalf("rotation into a new file: %v", err)
	}

	t.Setenv(EnvAuthToken, "from-env")
	if _, err := cfg.RotateAuthToken(); err == nil || !strings.Contains(err.Error(), EnvAuthToken) {
		t.Fatalf("rotation with the env override: %v", err)
	}
}
