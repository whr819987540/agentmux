package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/health"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/updater"
)

type downTmux struct{ *mockTmux }

func (downTmux) ListSessions(context.Context) ([]tmux.Session, error) {
	return nil, errors.New("tmux list-sessions: no server running on /tmp/tmux-1000/default")
}

// pingAV is the test AgentsView with a live check that rejects the token.
type pingAV struct {
	*mockAV
	err error
}

func (p *pingAV) Ping(context.Context) error { return p.err }

// R3-M-20: GET /api/diagnostics tells which layer is broken (tmux, AgentsView,
// hooks, the systemd unit), needs authentication, and never contains a secret.
func TestR3M20_DiagnosticsReportsEachLayerWithoutSecrets(t *testing.T) {
	env := setupTestEnv(t)
	oldVersion := tmuxVersionFn
	tmuxVersionFn = func(context.Context, string) (string, error) { return "tmux 3.4", nil }
	t.Cleanup(func() { tmuxVersionFn = oldVersion })

	exe := filepath.Join(t.TempDir(), "agentmux")
	for _, p := range []string{exe, updater.PreviousPath(exe)} {
		if err := os.WriteFile(p, []byte("\x7fELF"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const avToken = "av-token-must-not-leak"
	poller := health.NewProbe("state poller (tmux scan)")
	poller.SetLogger(func(string, ...any) {})
	poller.Report(nil)
	avProbe := health.NewProbe("agentsview")
	avProbe.SetLogger(func(string, ...any) {})
	env.srv.deps.AV = &pingAV{mockAV: env.av, err: &agentsview.APIError{StatusCode: 401, Message: "bad token " + avToken}}
	env.srv.deps.Runtime = RuntimeInfo{
		ListenAddr:        "127.0.0.1:22180",
		ConfigPath:        "/home/u/.config/agentmux/config.toml",
		AgentsViewURL:     "http://127.0.0.1:22000",
		AVTokenConfigured: true,
		StartedAt:         time.Now().Add(-time.Hour),
		Executable:        exe,
		Supervisor: func(context.Context) updater.SupervisorStatus {
			return updater.SupervisorStatus{UnderSystemd: true, Unit: "agentmux.service", UserUnit: true, KillMode: "control-group", Restart: "always",
				Problems: []string{"KillMode=control-group would kill the tmux server"}, Fix: "mkdir -p ..."}
		},
		PollerHealth:     poller,
		AgentsViewHealth: avProbe,
	}

	// Authentication required.
	if rec := serve(env.handler, httptest.NewRequest(http.MethodGet, "/api/diagnostics", nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated diagnostics = %d, want 401", rec.Code)
	}

	// A hook arrives from a Claude session.
	hook := httptest.NewRequest(http.MethodPost, "/api/hooks/claude", strings.NewReader(`{"hook_event_name":"Stop","session_id":"s-1"}`))
	hook.Header.Set("Content-Type", "application/json")
	hook.RemoteAddr = "127.0.0.1:40000"
	if rec := serve(env.handler, hook); rec.Code != http.StatusOK {
		t.Fatalf("hook = %d (%s)", rec.Code, rec.Body.String())
	}
	// The poller has seen the live sessions.
	if res, err := env.srv.deps.Builder.Build(context.Background(), true); err != nil || res == nil {
		t.Fatalf("build: %v", err)
	}

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/diagnostics", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("diagnostics = %d (%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{env.token, avToken} {
		if strings.Contains(body, secret) {
			t.Fatalf("diagnostics leaks a secret %q: %s", secret, body)
		}
	}
	var d diagnosticsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if !d.Tmux.Reachable || d.Tmux.Sessions != 1 || d.Tmux.Version != "tmux 3.4" || d.Tmux.Poller.State != "ok" {
		t.Fatalf("tmux = %+v", d.Tmux)
	}
	if !d.AgentsView.Reachable || d.AgentsView.Authenticated || !strings.Contains(d.AgentsView.Error, "authentication failed (HTTP 401)") ||
		!d.AgentsView.TokenConfigured || d.AgentsView.URL != "http://127.0.0.1:22000" {
		t.Fatalf("agentsview = %+v", d.AgentsView)
	}
	if c := d.Hooks["claude"]; c.LastHookAt == "" {
		t.Fatalf("hooks = %+v, want claude's last hook time", d.Hooks)
	}
	if _, ok := d.Hooks["agy"]; !ok {
		t.Fatalf("hooks = %+v, want an agy entry too", d.Hooks)
	}
	if d.Systemd == nil || d.Systemd.KillMode != "control-group" || d.Systemd.SelfUpdateOK {
		t.Fatalf("systemd = %+v", d.Systemd)
	}
	if !d.SelfUpdate.RollbackAvailable || d.SelfUpdate.Executable != exe {
		t.Fatalf("self update = %+v", d.SelfUpdate)
	}
	if d.ListenAddr != "127.0.0.1:22180" || d.DataDir == "" || d.UptimeSeconds < 3500 {
		t.Fatalf("runtime = listen %q data %q uptime %d", d.ListenAddr, d.DataDir, d.UptimeSeconds)
	}

	// tmux unreachable: the error is reported, not a 500.
	env.srv.deps.Tmux = downTmux{env.tmux}
	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/diagnostics", env.token, nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("diagnostics with tmux down = %d %v", rec.Code, err)
	}
	if d.Tmux.Reachable || !strings.Contains(d.Tmux.Error, "no server running") {
		t.Fatalf("tmux down = %+v", d.Tmux)
	}
}
