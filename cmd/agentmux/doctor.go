package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/hooks"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/updater"
)

// `agentmux doctor` (R3-M-20 / R3-L-16): the same questions as GET
// /api/diagnostics, answered locally, so they work while the server is down.
// It only reads: no tmux server is started, no file is written, and no secret
// is printed.

type doctorDeps struct {
	loadConfig  func(path string) (*config.Config, error)
	tmuxBin     func() string
	tmuxVersion func(ctx context.Context, bin string) (string, error)
	tmuxList    func(ctx context.Context, socket string) (int, error)
	avPing      func(ctx context.Context, url, token string) error
	systemd     func(ctx context.Context, unit string, user bool) updater.SupervisorStatus
	httpClient  *http.Client
	home        string
	claudeDir   string
	codexHome   string
}

func defaultDoctorDeps(home string) doctorDeps {
	return doctorDeps{
		loadConfig: config.Load,
		tmuxBin:    tmux.ResolveTmuxBinary,
		tmuxVersion: func(ctx context.Context, bin string) (string, error) {
			out, err := exec.CommandContext(ctx, bin, "-V").Output()
			return strings.TrimSpace(string(out)), err
		},
		tmuxList: func(ctx context.Context, socket string) (int, error) {
			// list-sessions never starts a tmux server.
			sessions, err := tmux.NewClient(socket).ListSessions(ctx)
			return len(sessions), err
		},
		avPing: func(ctx context.Context, url, token string) error {
			return agentsview.NewClient(url, token).Ping(ctx)
		},
		systemd: updater.DefaultSystemdProbe().CheckUnit,
		httpClient: &http.Client{
			Timeout:   5 * time.Second,
			Transport: &http.Transport{Proxy: nil}, // the server is local; never via a proxy
		},
		home:      home,
		claudeDir: os.Getenv("CLAUDE_CONFIG_DIR"),
		codexHome: os.Getenv("CODEX_HOME"),
	}
}

type doctorReport struct {
	w     io.Writer
	fails int
	warns int
}

func (r *doctorReport) line(level, name, format string, args ...any) {
	switch level {
	case "FAIL":
		r.fails++
	case "WARN":
		r.warns++
	}
	fmt.Fprintf(r.w, "[%-4s] %-12s %s\n", level, name, fmt.Sprintf(format, args...))
}

func runDoctor(args []string, stdout, stderr io.Writer, deps doctorDeps) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config.toml (default: $AGENTMUX_CONFIG or ~/.config/agentmux/config.toml)")
	unit := fs.String("unit", "agentmux.service", "systemd unit running AgentMux")
	system := fs.Bool("system", false, "the unit is a system unit (default: systemd --user)")
	claudeSettings := fs.String("claude-settings", "", "Claude Code settings.json to check for hooks (default: $CLAUDE_CONFIG_DIR/settings.json or ~/.claude/settings.json)")
	agyHooks := fs.String("agy-hooks", "", "Antigravity hooks.json to check (default: ~/.gemini/antigravity-cli/hooks/hooks.json)")
	codexHooks := fs.String("codex-hooks", "", "Codex CLI hooks.json to check (default: $CODEX_HOME/hooks.json or ~/.codex/hooks.json)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		rejectSubcommandArg(stderr, "doctor", fs.Arg(0), "")
		fs.Usage()
		return 2
	}
	r := &doctorReport{w: stdout}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// Config.
	cfg, err := deps.loadConfig(*cfgPath)
	if err != nil {
		r.line("FAIL", "config", "%v", err)
		fmt.Fprintf(stdout, "\n%d problem(s); fix the config first.\n", r.fails)
		return 1
	}
	if _, err := os.Stat(cfg.ConfigPath); err != nil {
		r.line("WARN", "config", "%s does not exist; using defaults (create it with agentmux --init-token)", cfg.ConfigPath)
	} else {
		r.line("OK", "config", "%s", cfg.ConfigPath)
	}
	for _, w := range cfg.Warnings {
		r.line("WARN", "config", "%s", w)
	}
	if strings.TrimSpace(cfg.AuthToken) == "" {
		r.line("WARN", "auth", "no auth_token yet: agentmux --init-token creates one")
	} else {
		r.line("OK", "auth", "auth_token is set (not shown)")
	}

	// Data directory.
	if probe, err := os.CreateTemp(cfg.DataDir, ".agentmux-doctor-*"); err != nil {
		r.line("FAIL", "data_dir", "%s is not writable: %v", cfg.DataDir, err)
	} else {
		name := probe.Name()
		_ = probe.Close()
		_ = os.Remove(name)
		db := filepath.Join(cfg.DataDir, "state.db")
		if _, err := os.Stat(db); err == nil {
			r.line("OK", "data_dir", "%s (state.db present)", cfg.DataDir)
		} else {
			r.line("OK", "data_dir", "%s (no state.db yet)", cfg.DataDir)
		}
	}

	// tmux.
	bin := deps.tmuxBin()
	socket := cfg.TmuxSocket
	socketLabel := socket
	if socketLabel == "" {
		socketLabel = "default socket"
	}
	tctx, tcancel := context.WithTimeout(ctx, 5*time.Second)
	ver, verr := deps.tmuxVersion(tctx, bin)
	tcancel()
	if verr != nil {
		r.line("FAIL", "tmux", "%s cannot run: %v", bin, verr)
	} else {
		tctx, tcancel = context.WithTimeout(ctx, 5*time.Second)
		n, lerr := deps.tmuxList(tctx, socket)
		tcancel()
		switch {
		case lerr == nil:
			r.line("OK", "tmux", "%s (%s), %s: %d session(s)", ver, bin, socketLabel, n)
		case strings.Contains(lerr.Error(), "no server running"):
			r.line("WARN", "tmux", "%s (%s): no tmux server on the %s yet", ver, bin, socketLabel)
		default:
			r.line("FAIL", "tmux", "%s (%s), %s: %v", ver, bin, socketLabel, lerr)
		}
	}

	// AgentsView.
	if cfg.AVAuthToken == "" {
		r.line("WARN", "agentsview", "no token (auth_token in %s, or %s)", cfg.AgentsViewConfigPath, config.EnvAVAuthToken)
	}
	actx, acancel := context.WithTimeout(ctx, 5*time.Second)
	perr := deps.avPing(actx, cfg.AgentsViewURL, cfg.AVAuthToken)
	acancel()
	if perr != nil {
		r.line("FAIL", "agentsview", "%s: %v (the tree loses parent/child links and titles)", cfg.AgentsViewURL, agentsview.Describe(perr))
	} else {
		r.line("OK", "agentsview", "%s answers and accepts the token", cfg.AgentsViewURL)
	}

	// The running server.
	doctorServer(ctx, r, deps, cfg)

	// systemd.
	st := deps.systemd(ctx, *unit, !*system)
	switch {
	case st.SelfUpdateOK:
		r.line("OK", "systemd", "%s: KillMode=%s Restart=%s (self-update safe)", *unit, st.KillMode, st.Restart)
	default:
		r.line("WARN", "systemd", "%s: %s", *unit, strings.Join(st.Problems, "; "))
		if st.Fix != "" {
			fmt.Fprintf(stdout, "       fix: %s\n", st.Fix)
		}
	}

	// Hooks.
	claudePath := *claudeSettings
	if claudePath == "" {
		claudePath = hooks.DefaultSettingsPath(deps.home, hooks.AgentClaude, deps.claudeDir)
	}
	doctorHooks(r, stdout, hooks.AgentClaude, claudePath, deps.home, *claudeSettings != "")
	agyPath := *agyHooks
	if agyPath == "" {
		agyPath = hooks.DefaultSettingsPath(deps.home, hooks.AgentAGY, "")
	}
	doctorHooks(r, stdout, hooks.AgentAGY, agyPath, deps.home, *agyHooks != "")
	codexPath := *codexHooks
	if codexPath == "" {
		codexPath = hooks.DefaultSettingsPath(deps.home, hooks.AgentCodex, deps.codexHome)
	}
	doctorHooks(r, stdout, hooks.AgentCodex, codexPath, deps.home, *codexHooks != "")

	fmt.Fprintf(stdout, "\n%d failure(s), %d warning(s).\n", r.fails, r.warns)
	if r.fails > 0 {
		return 1
	}
	return 0
}

func loopbackListenURL(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://" + listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func doctorServer(ctx context.Context, r *doctorReport, deps doctorDeps, cfg *config.Config) {
	base := loopbackListenURL(cfg.ListenAddr)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/health", nil)
	resp, err := deps.httpClient.Do(req)
	if err != nil {
		r.line("FAIL", "server", "%s is not answering (%s); check: systemctl --user status agentmux.service", base, httpErr(err))
		return
	}
	var health struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&health)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || health.Status != "ok" {
		r.line("FAIL", "server", "%s/api/health answered HTTP %d", base, resp.StatusCode)
		return
	}
	r.line("OK", "server", "%s runs %s", base, health.Version)
	if cfg.AuthToken == "" {
		return
	}

	req, _ = http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/diagnostics", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.AuthToken)
	resp, err = deps.httpClient.Do(req)
	if err != nil {
		r.line("WARN", "server", "diagnostics unavailable: %s", httpErr(err))
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		r.line("WARN", "server", "the running server predates /api/diagnostics; restart it after an update")
		return
	case http.StatusUnauthorized:
		r.line("WARN", "server", "the running server rejects the token in the config (changed since it started? restart it)")
		return
	default:
		r.line("WARN", "server", "diagnostics answered HTTP %d", resp.StatusCode)
		return
	}
	var d struct {
		Tmux struct {
			Poller struct {
				State     string `json:"state"`
				LastError string `json:"last_error"`
			} `json:"poller"`
		} `json:"tmux"`
		AgentsView struct {
			Probe struct {
				State     string `json:"state"`
				LastError string `json:"last_error"`
			} `json:"probe"`
		} `json:"agentsview"`
		Hooks map[string]struct {
			LastHookAt        string `json:"last_hook_at"`
			LiveSessions      int    `json:"live_sessions"`
			SessionsWithHooks int    `json:"sessions_with_hooks"`
		} `json:"hooks"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&d); err != nil {
		r.line("WARN", "server", "cannot read diagnostics: %v", err)
		return
	}
	if p := d.Tmux.Poller; p.State == "failing" {
		r.line("FAIL", "poller", "the server cannot scan tmux: %s", p.LastError)
	} else {
		r.line("OK", "poller", "tmux scans %s", p.State)
	}
	if p := d.AgentsView.Probe; p.State == "failing" {
		r.line("WARN", "poller", "the server's AgentsView requests fail: %s", p.LastError)
	}
	for _, agent := range []string{hooks.AgentClaude, hooks.AgentAGY, hooks.AgentCodex} {
		h, ok := d.Hooks[agent]
		if !ok || h.LiveSessions == 0 {
			continue
		}
		last := h.LastHookAt
		if last == "" {
			last = "none since the server started"
		}
		level := "OK"
		if h.SessionsWithHooks < h.LiveSessions {
			level = "WARN"
		}
		r.line(level, "hooks/"+agent, "%d of %d live session(s) send hooks (last hook: %s); the others rely on screen heuristics",
			h.SessionsWithHooks, h.LiveSessions, last)
	}
}

func doctorHooks(r *doctorReport, w io.Writer, agent, path, home string, explicit bool) {
	name := "hooks/" + agent
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if (agent == hooks.AgentAGY || agent == hooks.AgentCodex) && !explicit {
				if _, derr := os.Stat(filepath.Dir(path)); derr != nil {
					return // agent not installed here
				}
			}
			r.line("WARN", name, "%s does not exist: no %s hooks; install with: agentmux hooks install %s%s", path, agent, agent, settingsFlag(path, explicit))
			return
		}
		r.line("WARN", name, "cannot read %s: %v", path, err)
		return
	}
	st, err := hooks.Inspect(agent, data)
	if err != nil {
		r.line("WARN", name, "%s is not valid JSON: %v", path, err)
		return
	}
	switch {
	case st.Disabled:
		r.line("WARN", name, "the %q block in %s is disabled", hooks.AGYBlock, path)
	case len(st.Missing) == 0:
		r.line("OK", name, "%s forwards all %d events to AgentMux", path, len(st.Registered))
	case len(st.Registered) == 0:
		r.line("WARN", name, "%s has no AgentMux hooks (sessions rely on screen heuristics); install with: agentmux hooks install %s%s", path, agent, settingsFlag(path, explicit))
	default:
		r.line("WARN", name, "%s does not forward %s; fix with: agentmux hooks install %s%s", path, strings.Join(st.Missing, ", "), agent, settingsFlag(path, explicit))
	}
	if !st.Disabled {
		doctorForwarders(r, name, path, home, st.Commands)
	}
}

// doctorForwarders checks that the forwarder each registered hook runs is there: without
// it python3 exits with 2, which blocks Claude Code's prompts and tools (R4-server-01).
// `hooks install` leaves registered hooks alone, so the entries have to be removed first.
func doctorForwarders(r *doctorReport, name, settings, home string, commands []string) {
	for _, c := range commands {
		p, ok := hooks.ForwarderPath(c, home)
		if !ok {
			continue
		}
		if !filepath.IsAbs(p) {
			r.line("WARN", name, "hooks run the relative path %s, which fails in every other directory; remove them from %s and run hooks install again", p, settings)
			continue
		}
		if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
			r.line("WARN", name, "hooks run %s, which does not exist, so every hook fails; remove them from %s and run hooks install again", p, settings)
		}
	}
}

// httpErr drops the request URL from a client error.
func httpErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err.Error()
	}
	return err.Error()
}

func settingsFlag(path string, explicit bool) string {
	if !explicit {
		return ""
	}
	return " --settings " + path
}
