package server

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/health"
	"github.com/whr-pc/agentmux/internal/updater"
	"github.com/whr-pc/agentmux/internal/version"
)

// RuntimeInfo describes how this server was started, for GET /api/diagnostics
// (R3-M-20). It never holds a secret: the AgentsView token is reported only as
// configured or not.
type RuntimeInfo struct {
	ListenAddr        string
	ConfigPath        string
	AgentsViewURL     string
	AVTokenConfigured bool
	StartedAt         time.Time
	// Executable is the binary a self-update replaces (and --rollback restores).
	Executable string
	// Supervisor reports the systemd unit's restart safety (R3-M-19).
	Supervisor func(ctx context.Context) updater.SupervisorStatus
	// PollerHealth and AgentsViewHealth are the background probes.
	PollerHealth     *health.Probe
	AgentsViewHealth *health.Probe
}

// hookTracker remembers when each provider last delivered a hook (since start).
type hookTracker struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (h *hookTracker) note(agent string, at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.last == nil {
		h.last = map[string]time.Time{}
	}
	h.last[agent] = at
}

func (h *hookTracker) snapshot() map[string]time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]time.Time, len(h.last))
	for k, v := range h.last {
		out[k] = v
	}
	return out
}

type diagTmux struct {
	Binary    string        `json:"binary"`
	Socket    string        `json:"socket"`
	Version   string        `json:"version,omitempty"`
	Reachable bool          `json:"reachable"`
	Sessions  int           `json:"sessions"`
	Error     string        `json:"error,omitempty"`
	Poller    health.Status `json:"poller"`
}

type diagAgentsView struct {
	URL             string        `json:"url"`
	TokenConfigured bool          `json:"token_configured"`
	Reachable       bool          `json:"reachable"`
	Authenticated   bool          `json:"authenticated"`
	Error           string        `json:"error,omitempty"`
	Probe           health.Status `json:"probe"`
}

type diagHookProvider struct {
	// LastHookAt is the last hook received since the server started.
	LastHookAt        string `json:"last_hook_at,omitempty"`
	LiveSessions      int    `json:"live_sessions"`
	SessionsWithHooks int    `json:"sessions_with_hooks"`
}

type diagSelfUpdate struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Executable and the copy a rollback would restore (R3-M-19).
	Executable          string `json:"executable,omitempty"`
	RollbackAvailable   bool   `json:"rollback_available"`
	PreviousBinaryMTime string `json:"previous_binary_modified,omitempty"`
}

type diagnosticsResponse struct {
	Version       string                      `json:"version"`
	StartedAt     string                      `json:"started_at,omitempty"`
	UptimeSeconds int64                       `json:"uptime_seconds,omitempty"`
	PID           int                         `json:"pid"`
	GoVersion     string                      `json:"go_version"`
	ListenAddr    string                      `json:"listen_addr,omitempty"`
	ConfigPath    string                      `json:"config_path,omitempty"`
	DataDir       string                      `json:"data_dir,omitempty"`
	Tmux          diagTmux                    `json:"tmux"`
	AgentsView    diagAgentsView              `json:"agentsview"`
	Hooks         map[string]diagHookProvider `json:"hooks"`
	Systemd       *updater.SupervisorStatus   `json:"systemd,omitempty"`
	SelfUpdate    diagSelfUpdate              `json:"self_update"`
}

// tmuxVersionFn runs `tmux -V` (no server involved); tests replace it.
var tmuxVersionFn = func(ctx context.Context, bin string) (string, error) {
	out, err := exec.CommandContext(ctx, bin, "-V").Output()
	return strings.TrimSpace(string(out)), err
}

// diagnosticsTimeout bounds each live check (tmux, AgentsView).
var diagnosticsTimeout = 3 * time.Second

// handleDiagnostics (GET /api/diagnostics, authenticated) answers "which layer
// is broken" when the tree is flat, titles are wrong or reminders do not come
// (R3-M-20): tmux reachability and version, AgentsView reachability and token,
// when each provider last sent a hook and how many sessions have hooks, the
// systemd unit settings self-update depends on, and where things live. It
// contains no secret: not the auth token, not the session-cookie key, not the
// AgentsView token.
func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	rt := s.deps.Runtime
	now := s.now()
	resp := diagnosticsResponse{
		Version:    version.Normalized(),
		PID:        os.Getpid(),
		GoVersion:  runtime.Version(),
		ListenAddr: rt.ListenAddr,
		ConfigPath: rt.ConfigPath,
		DataDir:    s.deps.DataDir,
		Hooks:      map[string]diagHookProvider{},
	}
	if !rt.StartedAt.IsZero() {
		resp.StartedAt = rt.StartedAt.UTC().Format(time.RFC3339)
		resp.UptimeSeconds = int64(now.Sub(rt.StartedAt) / time.Second)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		resp.Tmux = s.diagnoseTmux(r.Context())
	}()
	go func() {
		defer wg.Done()
		resp.AgentsView = s.diagnoseAgentsView(r.Context())
	}()

	if s.deps.StateMachine != nil {
		for agent, st := range s.deps.StateMachine.HookStatsByAgent() {
			if agent != "claude" && agent != "agy" && agent != "codex" {
				continue
			}
			resp.Hooks[agent] = diagHookProvider{LiveSessions: st.LiveSessions, SessionsWithHooks: st.SessionsWithHooks}
		}
	}
	for agent, at := range s.hooks.snapshot() {
		p := resp.Hooks[agent]
		p.LastHookAt = at.UTC().Format(time.RFC3339)
		resp.Hooks[agent] = p
	}
	for _, agent := range []string{"claude", "agy", "codex"} {
		if _, ok := resp.Hooks[agent]; !ok {
			resp.Hooks[agent] = diagHookProvider{}
		}
	}

	if rt.Supervisor != nil {
		st := rt.Supervisor(r.Context())
		resp.Systemd = &st
	}
	if s.deps.Updater != nil {
		us := s.deps.Updater.Status()
		resp.SelfUpdate.Available = us.CanSelfUpdate
		resp.SelfUpdate.Reason = us.SelfUpdateReason
	}
	if rt.Executable != "" {
		resp.SelfUpdate.Executable = rt.Executable
		if info, err := os.Stat(updater.PreviousPath(rt.Executable)); err == nil && info.Mode().IsRegular() {
			resp.SelfUpdate.RollbackAvailable = true
			resp.SelfUpdate.PreviousBinaryMTime = info.ModTime().UTC().Format(time.RFC3339)
		}
	}

	wg.Wait()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) diagnoseTmux(ctx context.Context) diagTmux {
	out := diagTmux{Poller: s.deps.Runtime.PollerHealth.Status()}
	if s.deps.Tmux == nil {
		out.Error = "tmux client not configured"
		return out
	}
	out.Binary = s.deps.Tmux.Bin()
	out.Socket = s.deps.Tmux.Socket()
	if out.Socket == "" {
		out.Socket = "(default)"
	}
	vctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	if v, err := tmuxVersionFn(vctx, out.Binary); err == nil {
		out.Version = v
	}
	cancel()
	lctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	defer cancel()
	sessions, err := s.deps.Tmux.ListSessions(lctx)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Reachable = true
	out.Sessions = len(sessions)
	return out
}

type avPinger interface {
	Ping(ctx context.Context) error
}

func (s *Server) diagnoseAgentsView(ctx context.Context) diagAgentsView {
	rt := s.deps.Runtime
	out := diagAgentsView{URL: rt.AgentsViewURL, TokenConfigured: rt.AVTokenConfigured, Probe: rt.AgentsViewHealth.Status()}
	if s.deps.AV == nil {
		out.Error = "AgentsView client not configured"
		return out
	}
	p, ok := s.deps.AV.(avPinger)
	if !ok {
		// No live check available (test doubles): report the probe only.
		out.Reachable = out.Probe.State == "ok"
		out.Authenticated = out.Reachable
		return out
	}
	pctx, cancel := context.WithTimeout(ctx, diagnosticsTimeout)
	defer cancel()
	err := p.Ping(pctx)
	if err == nil {
		out.Reachable, out.Authenticated = true, true
		return out
	}
	var apiErr *agentsview.APIError
	out.Reachable = errors.As(err, &apiErr)
	out.Error = agentsview.Describe(err).Error()
	return out
}
