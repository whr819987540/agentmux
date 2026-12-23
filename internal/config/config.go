package config

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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
	// Warnings lists problems that do not stop AgentMux from starting, e.g.
	// unknown keys in config.toml (R3-L-16). Callers log them.
	Warnings []string `toml:"-"`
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
		meta, err := toml.Decode(string(data), &cfg)
		if err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
		// R3-L-16: a misspelt key used to be ignored silently. Only warn: an old
		// key left in the live config must not keep the service from starting.
		cfg.Warnings = append(cfg.Warnings, unknownKeyWarnings(path, meta.Undecoded())...)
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

// EnvVar documents one environment variable read by Load (R3-L-16: they were
// undocumented). The list drives `agentmux --help` and is checked against the
// README by tests.
type EnvVar struct {
	Name string
	// Key is the config.toml key it overrides ("" when it has none).
	Key  string
	Desc string
	set  func(cfg *Config, v string)
}

// EnvVars lists every environment variable Load reads, besides AGENTMUX_CONFIG
// (the config file path). Set values override config.toml.
var EnvVars = []EnvVar{
	{"AGENTMUX_LISTEN_ADDR", "listen_addr", "HTTP listen address", func(c *Config, v string) { c.ListenAddr = v }},
	{EnvAuthToken, "auth_token", "access token (secret; overrides the file, so --rotate-token cannot change it)", func(c *Config, v string) { c.AuthToken = v }},
	{"AGENTMUX_DATA_DIR", "data_dir", "state directory (state.db, uploads)", func(c *Config, v string) { c.DataDir = v }},
	{"AGENTMUX_AGENTSVIEW_URL", "agentsview_url", "AgentsView API base URL", func(c *Config, v string) { c.AgentsViewURL = v }},
	{"AGENTMUX_AGENTSVIEW_PUBLIC_URL", "agentsview_public_url", "AgentsView URL for links shown in the UI", func(c *Config, v string) { c.AgentsViewPublicURL = v }},
	{"AGENTMUX_AGENTSVIEW_CONFIG_PATH", "agentsview_config_path", "AgentsView config.toml to read its auth_token from", func(c *Config, v string) { c.AgentsViewConfigPath = v }},
	{EnvAVAuthToken, "", "AgentsView token (secret; instead of agentsview_config_path)", func(c *Config, v string) { c.AVAuthToken = v }},
	{"AGENTMUX_PROJECTS_TOML_PATH", "projects_toml_path", "projects.toml with project names, paths and colors", func(c *Config, v string) { c.ProjectsTOMLPath = v }},
	{"AGENTMUX_AGY_MAIN_DIR", "agy_main_dir", "Antigravity CLI main directory", func(c *Config, v string) { c.AGYMainDir = v }},
	{"AGENTMUX_AGY_PROFILES_DIR", "agy_profiles_dir", "Antigravity profiles directory", func(c *Config, v string) { c.AGYProfilesDir = v }},
	{"AGENTMUX_TMUX_SOCKET", "tmux_socket", "tmux socket name (tmux -L) or, with a \"/\", socket path (tmux -S); empty = default server", func(c *Config, v string) { c.TmuxSocket = v }},
	{"AGENTMUX_UPDATE_REPO", "update_repo", "GitHub owner/repo checked for server updates", func(c *Config, v string) { c.UpdateRepo = v }},
	{"AGENTMUX_WS_ALLOWED_ORIGINS", "ws_allowed_origins", "extra browser origins for the terminal WebSocket (comma separated)", func(c *Config, v string) { c.WSAllowedOrigins = splitList(v) }},
}

func applyEnvOverrides(cfg *Config) {
	for _, ev := range EnvVars {
		if v := os.Getenv(ev.Name); v != "" {
			ev.set(cfg, v)
		}
	}
}

// KnownKeys lists the config.toml keys AgentMux reads.
func KnownKeys() []string {
	t := reflect.TypeOf(Config{})
	var keys []string
	for i := 0; i < t.NumField(); i++ {
		tag := strings.Split(t.Field(i).Tag.Get("toml"), ",")[0]
		if tag != "" && tag != "-" {
			keys = append(keys, tag)
		}
	}
	return keys
}

func unknownKeyWarnings(path string, undecoded []toml.Key) []string {
	var out []string
	known := KnownKeys()
	for i, k := range undecoded {
		name := k.String()
		// A table is reported through its keys ("tmux.socket", not also "tmux").
		parent := false
		for j, other := range undecoded {
			if j != i && strings.HasPrefix(other.String(), name+".") {
				parent = true
				break
			}
		}
		if parent {
			continue
		}
		msg := fmt.Sprintf("%s: unknown key %q is ignored", path, name)
		// "tmux.socket" is most likely meant as tmux_socket.
		if best := closestKey(strings.Join(k, "_"), known); best != "" {
			msg += fmt.Sprintf(" (did you mean %q?)", best)
		} else if best := closestKey(k[len(k)-1], known); best != "" {
			msg += fmt.Sprintf(" (did you mean %q?)", best)
		}
		out = append(out, msg)
	}
	return out
}

// closestKey returns the known key nearest to name by edit distance, or "" if
// none is close enough to be a likely typo.
func closestKey(name string, known []string) string {
	name = strings.ToLower(strings.ReplaceAll(name, "-", "_"))
	best, bestDist := "", -1
	for _, k := range known {
		d := editDistance(name, k)
		if bestDist < 0 || d < bestDist {
			best, bestDist = k, d
		}
	}
	limit := len(name) / 3
	if limit < 2 {
		limit = 2
	}
	if bestDist < 0 || bestDist > limit {
		return ""
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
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
	cfg.TmuxSocket = ExpandPath(cfg.TmuxSocket)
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

// RotateAuthToken replaces auth_token in the config file with a new random
// token and returns it (R3-L-16: rotation took four manual steps). Only the
// auth_token line changes; comments and the other keys stay as they are. The
// running server keeps the old token until it is restarted (the config is not
// reloaded). It refuses when AGENTMUX_AUTH_TOKEN is set, because that variable
// overrides the file.
func (c *Config) RotateAuthToken() (string, error) {
	if os.Getenv(EnvAuthToken) != "" {
		return "", fmt.Errorf("%s is set and overrides auth_token in %s: change the token there instead", EnvAuthToken, c.ConfigPath)
	}
	if c.ConfigPath == "" {
		return "", errors.New("no config file path")
	}
	tok, err := GenerateToken()
	if err != nil {
		return "", err
	}
	path := ExpandPath(c.ConfigPath)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read config %s: %w", path, err)
	}
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		if err := persistAuthToken(path, tok); err != nil {
			return "", err
		}
	} else {
		updated, err := replaceTopLevelKey(data, "auth_token", tok)
		if err != nil {
			return "", fmt.Errorf("update %s: %w", path, err)
		}
		if err := writeConfigFileAtomic(path, updated); err != nil {
			return "", err
		}
	}
	c.AuthToken = tok
	return tok, nil
}

// replaceTopLevelKey sets a top-level string key in TOML text, editing only its
// line (or adding one at the top), and checks the result still parses.
func replaceTopLevelKey(data []byte, key, value string) ([]byte, error) {
	lines := strings.SplitAfter(string(data), "\n")
	quoted := strconv.Quote(value)
	replaced := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			break // tables start: top-level keys end here
		}
		k, _, ok := strings.Cut(trimmed, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		nl := ""
		if strings.HasSuffix(line, "\n") {
			nl = "\n"
		}
		lines[i] = key + " = " + quoted + nl
		replaced = true
		break
	}
	out := strings.Join(lines, "")
	if !replaced {
		out = key + " = " + quoted + "\n" + out
	}
	var check map[string]any
	if _, err := toml.Decode(out, &check); err != nil {
		return nil, err
	}
	if got, _ := check[key].(string); got != value {
		return nil, fmt.Errorf("%s did not end up as a top-level string key", key)
	}
	return []byte(out), nil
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

// ResolveWritePath returns the file an atomic write (temp file + rename) to path must
// replace: path itself, or the file it points to when it is a symlink. Renaming over
// the link would turn it into a regular file and leave its target, typically in a
// dotfiles repository, with the old content (R4-server-05).
//
// A link whose target does not exist yet resolves to that target, so the write creates
// it. It is an error when the target's directory is missing too: the volume or
// repository is probably just not there right now.
func ResolveWritePath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("resolve %s: %w", path, err)
	}
	target := path
	for hops := 0; hops < 40; hops++ {
		next, err := os.Readlink(target)
		if err != nil { // not a link: this is the file to create
			if target != path {
				if _, err := os.Stat(filepath.Dir(target)); err != nil {
					return "", fmt.Errorf("%s is a symlink to %s, whose directory is not available: %w", path, target, err)
				}
			}
			return target, nil
		}
		if !filepath.IsAbs(next) {
			dir, err := filepath.EvalSymlinks(filepath.Dir(target))
			if err != nil {
				return "", fmt.Errorf("resolve %s: %w", path, err)
			}
			next = filepath.Join(dir, next)
		}
		target = next
	}
	return "", fmt.Errorf("resolve %s: too many symlinks", path)
}

func writeConfigFileAtomic(path string, data []byte) error {
	path, err := ResolveWritePath(path)
	if err != nil {
		return err
	}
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
