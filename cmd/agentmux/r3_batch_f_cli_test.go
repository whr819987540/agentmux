package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/hooks"
	"github.com/whr-pc/agentmux/internal/updater"
)

// writeTestConfig writes a config whose listen_addr points at srv (if any).
func writeTestConfig(t *testing.T, dir, listen, extra string) string {
	t.Helper()
	path := filepath.Join(dir, "config.toml")
	content := "listen_addr = \"" + listen + "\"\nauth_token = \"doctor-secret-token\"\ndata_dir = \"" + filepath.Join(dir, "data") + "\"\n" +
		"agentsview_config_path = \"" + filepath.Join(dir, "av.toml") + "\"\n" + extra
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeDoctorDeps(home string) doctorDeps {
	return doctorDeps{
		loadConfig:  config.Load,
		tmuxBin:     func() string { return "/fake/tmux" },
		tmuxVersion: func(context.Context, string) (string, error) { return "tmux 3.4", nil },
		tmuxList:    func(context.Context, string) (int, error) { return 3, nil },
		avPing:      func(context.Context, string, string) error { return nil },
		systemd: func(_ context.Context, unit string, user bool) updater.SupervisorStatus {
			return updater.SupervisorStatus{UnderSystemd: true, Unit: unit, UserUnit: user, KillMode: "process", Restart: "always", SelfUpdateOK: true}
		},
		httpClient: &http.Client{Transport: &http.Transport{Proxy: nil}},
		home:       home,
	}
}

// R3-M-20 / R3-L-16: `agentmux doctor` checks every layer locally and through
// the running server, prints no secret, and exits 1 on failures.
func TestR3F_DoctorReportsEachLayer(t *testing.T) {
	home := t.TempDir()
	var sawToken bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"v9.9.9"}`))
		case "/api/diagnostics":
			sawToken = r.Header.Get("Authorization") == "Bearer doctor-secret-token"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tmux":       map[string]any{"poller": map[string]any{"state": "ok"}},
				"agentsview": map[string]any{"probe": map[string]any{"state": "failing", "last_error": "timed out"}},
				"hooks": map[string]any{
					"claude": map[string]any{"live_sessions": 15, "sessions_with_hooks": 0},
					"agy":    map[string]any{"live_sessions": 2, "sessions_with_hooks": 2, "last_hook_at": "2026-12-14T10:00:00Z"},
					"codex":  map[string]any{"live_sessions": 1, "sessions_with_hooks": 1, "last_hook_at": "2026-12-14T10:05:00Z"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cfgPath := writeTestConfig(t, home, strings.TrimPrefix(srv.URL, "http://"), "listen_adress = \"x\"\n")

	// Claude settings without hooks; AGY hooks.json with the agentmux block.
	agySettings := hooks.DefaultSettingsPath(home, hooks.AgentAGY, "")
	if err := os.MkdirAll(filepath.Dir(agySettings), 0o755); err != nil {
		t.Fatal(err)
	}
	agy, _ := hooks.Snippet(hooks.AgentAGY, "/h/agy_hook_agentmux.py")
	if err := os.WriteFile(agySettings, agy, 0o644); err != nil {
		t.Fatal(err)
	}
	claudeSettings := filepath.Join(home, "rec-config", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudeSettings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettings, []byte(`{"model":"opus"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := runDoctor([]string{"--config", cfgPath, "--claude-settings", claudeSettings}, &out, &errOut, fakeDoctorDeps(home))
	s := out.String()
	if code != 0 {
		t.Fatalf("doctor exit %d:\n%s%s", code, s, errOut.String())
	}
	for _, want := range []string{
		"[OK  ] config",
		`unknown key "listen_adress" is ignored (did you mean "listen_addr"?)`,
		"[OK  ] auth         auth_token is set (not shown)",
		"tmux 3.4 (/fake/tmux), default socket: 3 session(s)",
		"[WARN] agentsview   no token",
		"runs v9.9.9",
		"[OK  ] poller       tmux scans ok",
		"AgentsView requests fail: timed out",
		"[WARN] hooks/claude 0 of 15 live session(s) send hooks",
		"[OK  ] hooks/agy    2 of 2 live session(s) send hooks",
		"[OK  ] hooks/codex  1 of 1 live session(s) send hooks",
		"has no AgentMux hooks (sessions rely on screen heuristics); install with: agentmux hooks install claude --settings " + claudeSettings,
		"forwards all 6 events to AgentMux",
		"KillMode=process Restart=always (self-update safe)",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("doctor output lacks %q:\n%s", want, s)
		}
	}
	if !sawToken {
		t.Fatal("doctor did not authenticate to /api/diagnostics")
	}
	if strings.Contains(s, "doctor-secret-token") {
		t.Fatal("doctor printed the auth token")
	}

	// Server down, tmux broken, AgentsView refusing, unsafe unit: failures, exit 1.
	srv.Close()
	deps := fakeDoctorDeps(home)
	deps.tmuxList = func(context.Context, string) (int, error) {
		return 0, errors.New("error connecting to /tmp/x (Permission denied)")
	}
	deps.avPing = func(context.Context, string, string) error { return errors.New("connection refused") }
	deps.systemd = func(_ context.Context, unit string, user bool) updater.SupervisorStatus {
		return updater.SupervisorStatus{UnderSystemd: true, Unit: unit, Problems: []string{"KillMode=control-group would kill tmux"}, Fix: "mkdir -p ~/.config/systemd/user/agentmux.service.d && ..."}
	}
	out.Reset()
	code = runDoctor([]string{"--config", cfgPath}, &out, &errOut, deps)
	s = out.String()
	if code != 1 {
		t.Fatalf("doctor exit %d with failures:\n%s", code, s)
	}
	for _, want := range []string{"[FAIL] tmux", "Permission denied", "[FAIL] agentsview", "[FAIL] server", "is not answering", "[WARN] systemd", "fix: mkdir -p"} {
		if !strings.Contains(s, want) {
			t.Fatalf("doctor output lacks %q:\n%s", want, s)
		}
	}
}

// R3-M-21: `agentmux hooks` under a temporary HOME only.
func TestR3M21_HooksCommandUnderTemporaryHome(t *testing.T) {
	home := t.TempDir()
	var out, errOut bytes.Buffer
	if code := runHooks([]string{"print", "claude"}, &out, &errOut, home, "", ""); code != 0 {
		t.Fatalf("print: %d %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), filepath.Join(home, ".local/share/agentmux/hooks/agentmux_hook.py")+" --agent claude") {
		t.Fatalf("print output:\n%s", out.String())
	}

	settings := filepath.Join(home, "rec", "settings.json")
	out.Reset()
	if code := runHooks([]string{"install", "claude", "--settings", settings, "--dry-run"}, &out, &errOut, home, "", ""); code != 0 {
		t.Fatalf("dry run: %d %s", code, errOut.String())
	}
	if _, err := os.Stat(settings); !os.IsNotExist(err) {
		t.Fatal("dry run wrote settings")
	}
	out.Reset()
	if code := runHooks([]string{"install", "claude", "--settings", settings}, &out, &errOut, home, "", ""); code != 0 {
		t.Fatalf("install: %d %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "hooks added to "+settings) {
		t.Fatalf("install output:\n%s", out.String())
	}
	out.Reset()
	if code := runHooks([]string{"install", "claude", "--settings", settings}, &out, &errOut, home, "", ""); code != 0 || !strings.Contains(out.String(), "hooks already registered") {
		t.Fatalf("second install: %d\n%s", code, out.String())
	}
	// CLAUDE_CONFIG_DIR picks the default settings file.
	out.Reset()
	cdir := filepath.Join(home, "cfgdir")
	if code := runHooks([]string{"install", "claude", "--dry-run"}, &out, &errOut, home, cdir, ""); code != 0 || !strings.Contains(out.String(), filepath.Join(cdir, "settings.json")) {
		t.Fatalf("CLAUDE_CONFIG_DIR default: %d\n%s", code, out.String())
	}
	// Codex hooks print + install under CODEX_HOME.
	out.Reset()
	if code := runHooks([]string{"print", "codex"}, &out, &errOut, home, "", ""); code != 0 {
		t.Fatalf("print codex: %d %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "--agent codex") || !strings.Contains(out.String(), `"Interrupt"`) {
		t.Fatalf("codex print output:\n%s", out.String())
	}
	out.Reset()
	codexHome := filepath.Join(home, "codex-home")
	if code := runHooks([]string{"install", "codex"}, &out, &errOut, home, "", codexHome); code != 0 || !strings.Contains(out.String(), filepath.Join(codexHome, "hooks.json")) {
		t.Fatalf("codex install: %d\n%s%s", code, out.String(), errOut.String())
	}
	if code := runHooks([]string{"install", "unknown-agent"}, &out, &errOut, home, "", ""); code != 2 {
		t.Fatalf("unknown agent exit = %d, want 2", code)
	}
}

// R3-L-16: --rotate-token prints only the new token on stdout and the next
// steps (including that only a new token locks out the desktop) on stderr.
func TestR3L16_RunRotateToken(t *testing.T) {
	dir := t.TempDir()
	cfgPath := writeTestConfig(t, dir, "127.0.0.1:1", "")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := runRotateToken(&out, &errOut, cfg); code != 0 {
		t.Fatalf("rotate: %d %s", code, errOut.String())
	}
	tok := strings.TrimSpace(out.String())
	if tok == "" || tok == "doctor-secret-token" || strings.Contains(tok, "\n") {
		t.Fatalf("stdout = %q, want only the new token", out.String())
	}
	if reloaded, _ := config.Load(cfgPath); reloaded.AuthToken != tok {
		t.Fatal("token not persisted")
	}
	for _, want := range []string{"systemctl --user restart agentmux.service", "desktop client"} {
		if !strings.Contains(errOut.String(), want) {
			t.Fatalf("stderr lacks %q:\n%s", want, errOut.String())
		}
	}
}

// R3-L-16: the usage text documents the config file, every environment
// variable, the reload rule, and token rotation vs. sign out everywhere.
func TestR3L16_UsageDocumentsConfigAndEnvironment(t *testing.T) {
	var b bytes.Buffer
	fs := flag.NewFlagSet("agentmux", flag.ContinueOnError)
	fs.Bool("rotate-token", false, "rotate")
	printUsage(&b, fs)
	s := b.String()
	for _, want := range []string{"~/.config/agentmux/config.toml", "AGENTMUX_CONFIG", "restart it after a change", "-rotate-token", "agentmux doctor", "hooks install", "revokes\n      browser session cookies only"} {
		if !strings.Contains(s, want) {
			t.Fatalf("usage lacks %q", want)
		}
	}
	for _, ev := range config.EnvVars {
		if !strings.Contains(s, ev.Name) {
			t.Fatalf("usage lacks %s", ev.Name)
		}
	}
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range config.EnvVars {
		if !strings.Contains(string(readme), ev.Name) {
			t.Fatalf("README does not document %s", ev.Name)
		}
	}
}
