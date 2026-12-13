package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

const DefaultConfigRelPath = ".config/agentmux/config.toml"

// Environment variables carrying secrets. They are scrubbed from the
// environment of every tmux process AgentMux spawns (tmux.SanitizedEnviron).
const (
	EnvAuthToken   = "AGENTMUX_AUTH_TOKEN"
	EnvAVAuthToken = "AGENTMUX_AV_TOKEN"
)

// SecretEnvVars lists every secret-bearing environment variable read by Load.
var SecretEnvVars = []string{EnvAuthToken, EnvAVAuthToken}

type Config struct {
	ListenAddr           string `toml:"listen_addr"`
	AuthToken            string `toml:"auth_token"`
	DataDir              string `toml:"data_dir"`
	AgentsViewURL        string `toml:"agentsview_url"`
	AgentsViewPublicURL  string `toml:"agentsview_public_url"`
	AgentsViewConfigPath string `toml:"agentsview_config_path"`
	ProjectsTOMLPath     string `toml:"projects_toml_path"`
	AGYMainDir           string `toml:"agy_main_dir"`
	AGYProfilesDir       string `toml:"agy_profiles_dir"`
	TmuxSocket           string `toml:"tmux_socket"`
	UpdateRepo           string `toml:"update_repo"`
	// WSAllowedOrigins lists extra browser origins allowed to open the PTY
	// WebSocket besides AgentMux's own origin, e.g. ["https://agentmux.example"]
	// or bare hosts ["agentmux.example:8443"]. Leave empty when AgentMux is
	// served on its own origin (recommended).
	WSAllowedOrigins []string `toml:"ws_allowed_origins,omitempty"`

	// Runtime-only fields (never serialized to agentmux config.toml)
	AVAuthToken string `toml:"-"`
	ConfigPath  string `toml:"-"`
}

func DefaultConfig() Config {
	return Config{
		ListenAddr:           "127.0.0.1:22180",
		AuthToken:            "",
		DataDir:              "~/.local/share/agentmux",
		AgentsViewURL:        "http://127.0.0.1:22000",
		AgentsViewPublicURL:  "https://av.whrpc",
		AgentsViewConfigPath: "~/.agentsview/config.toml",
		ProjectsTOMLPath:     "~/.cc/projects.toml",
		AGYMainDir:           "~/.gemini/antigravity-cli",
		AGYProfilesDir:       "~/.local/share/agy-profiles",
		TmuxSocket:           "",
	}
}

func DefaultConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return filepath.Join(home, DefaultConfigRelPath), nil
}

// ExpandPath expands a leading "~" or "~/" using the current user's home directory.
func ExpandPath(p string) string {
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return p
		}
		if p == "~" {
			return home
		}
		return filepath.Join(home, p[2:])
	}
	return p
}

// Load reads config from path (or default path if empty), applies environment overrides,
// expands ~ paths, and resolves the AgentsView auth token.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()

	if path == "" {
		if envCfg := strings.TrimSpace(os.Getenv("AGENTMUX_CONFIG")); envCfg != "" {
			path = envCfg
		} else {
			defPath, err := DefaultConfigPath()
			if err != nil {
				return nil, err
			}
			path = defPath
		}
	}
	path = ExpandPath(path)
	cfg.ConfigPath = path

	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	if err == nil && len(bytes.TrimSpace(data)) > 0 {
		if _, err := toml.Decode(string(data), &cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}

	applyEnvOverrides(&cfg)
	expandConfigPaths(&cfg)

	if cfg.AVAuthToken == "" && cfg.AgentsViewConfigPath != "" {
		token, err := LoadAgentsViewToken(cfg.AgentsViewConfigPath)
		if err == nil {
			cfg.AVAuthToken = token
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read agentsview config %s: %w", cfg.AgentsViewConfigPath, err)
		}
	}

	return &cfg, nil
}

func applyEnvOverrides(cfg *Config) {
	if v := os.Getenv("AGENTMUX_LISTEN_ADDR"); v != "" {
		cfg.ListenAddr = v
	}
	if v := os.Getenv(EnvAuthToken); v != "" {
		cfg.AuthToken = v
	}
	if v := os.Getenv("AGENTMUX_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("AGENTMUX_AGENTSVIEW_URL"); v != "" {
		cfg.AgentsViewURL = v
	}
	if v := os.Getenv("AGENTMUX_AGENTSVIEW_PUBLIC_URL"); v != "" {
		cfg.AgentsViewPublicURL = v
	}
	if v := os.Getenv("AGENTMUX_AGENTSVIEW_CONFIG_PATH"); v != "" {
		cfg.AgentsViewConfigPath = v
	}
	if v := os.Getenv("AGENTMUX_PROJECTS_TOML_PATH"); v != "" {
		cfg.ProjectsTOMLPath = v
	}
	if v := os.Getenv("AGENTMUX_AGY_MAIN_DIR"); v != "" {
		cfg.AGYMainDir = v
	}
	if v := os.Getenv("AGENTMUX_AGY_PROFILES_DIR"); v != "" {
		cfg.AGYProfilesDir = v
	}
	if v := os.Getenv("AGENTMUX_TMUX_SOCKET"); v != "" {
		cfg.TmuxSocket = v
	}
	if v := os.Getenv("AGENTMUX_UPDATE_REPO"); v != "" {
		cfg.UpdateRepo = v
	}
	if v := os.Getenv(EnvAVAuthToken); v != "" {
		cfg.AVAuthToken = v
	}
	if v := os.Getenv("AGENTMUX_WS_ALLOWED_ORIGINS"); v != "" {
		cfg.WSAllowedOrigins = splitList(v)
	}
}

// splitList parses a comma- or whitespace-separated list, dropping empty items.
func splitList(v string) []string {
	fields := strings.FieldsFunc(v, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\n'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func expandConfigPaths(cfg *Config) {
	cfg.DataDir = ExpandPath(cfg.DataDir)
	cfg.AgentsViewConfigPath = ExpandPath(cfg.AgentsViewConfigPath)
	cfg.ProjectsTOMLPath = ExpandPath(cfg.ProjectsTOMLPath)
	cfg.AGYMainDir = ExpandPath(cfg.AGYMainDir)
	cfg.AGYProfilesDir = ExpandPath(cfg.AGYProfilesDir)
	cfg.AgentsViewURL = strings.TrimRight(cfg.AgentsViewURL, "/")
	cfg.AgentsViewPublicURL = strings.TrimRight(cfg.AgentsViewPublicURL, "/")
}

// GenerateToken returns a cryptographically random 32-byte URL-safe base64 token.
func GenerateToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// EnsureAuthToken generates and persists a random auth_token with 0600 permissions
// if cfg.AuthToken is currently empty. Only the persisted config file (or clean
// defaults when the file does not exist) is written, so temporary CLI flags and
// environment overrides remain active in memory without being saved to config.toml.
func (c *Config) EnsureAuthToken() (bool, error) {
	if strings.TrimSpace(c.AuthToken) != "" {
		return false, nil
	}
	tok, err := GenerateToken()
	if err != nil {
		return false, err
	}
	if c.ConfigPath != "" {
		if err := persistAuthToken(c.ConfigPath, tok); err != nil {
			return false, err
		}
	}
	c.AuthToken = tok
	return true, nil
}

func persistAuthToken(path, token string) error {
	path = ExpandPath(path)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read config %s: %w", path, err)
	}

	if err == nil && len(bytes.TrimSpace(data)) > 0 {
		raw := make(map[string]any)
		if _, decErr := toml.Decode(string(data), &raw); decErr != nil {
			return fmt.Errorf("parse config %s: %w", path, decErr)
		}
		raw["auth_token"] = token
		var buf bytes.Buffer
		if encErr := toml.NewEncoder(&buf).Encode(raw); encErr != nil {
			return fmt.Errorf("encode config: %w", encErr)
		}
		return writeConfigFileAtomic(path, buf.Bytes())
	}

	diskCfg := DefaultConfig()
	diskCfg.AuthToken = token
	return Save(path, &diskCfg)
}

// Save writes cfg as TOML with 0700 parent dir and 0600 file permissions.
func Save(path string, cfg *Config) error {
	path = ExpandPath(path)
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(cfg); err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	return writeConfigFileAtomic(path, buf.Bytes())
}

func writeConfigFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir %s: %w", dir, err)
	}

	tmpFile, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("create config temp in %s: %w", dir, err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmpFile.Chmod(0o600); err != nil {
		return fmt.Errorf("chmod config temp %s: %w", tmpPath, err)
	}
	if _, err := tmpFile.Write(data); err != nil {
		return fmt.Errorf("write config temp %s: %w", tmpPath, err)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync config temp %s: %w", tmpPath, err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close config temp %s: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename config %s: %w", path, err)
	}
	cleanup = false
	return nil
}

// LoadAgentsViewToken reads auth_token from an AgentsView config.toml file.
func LoadAgentsViewToken(path string) (string, error) {
	path = ExpandPath(path)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var parsed struct {
		AuthToken string `toml:"auth_token"`
	}
	if _, err := toml.Decode(string(data), &parsed); err != nil {
		return "", fmt.Errorf("decode agentsview config: %w", err)
	}
	return strings.TrimSpace(parsed.AuthToken), nil
}
