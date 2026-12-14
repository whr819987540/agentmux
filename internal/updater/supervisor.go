package updater

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Supervisor check (R3-M-19).
//
// A self-update ends with the process exiting so the new binary starts. Under
// systemd that only works when the unit restarts the service after that exit,
// and it is only safe when stopping the service does not kill the rest of its
// cgroup: a tmux server forked by agentmux (and every agent in it) lives there,
// and KillMode=control-group (the default) or mixed kills it on every restart
// (R2-H-01). Hosts installed before the KillMode=process line shipped still run
// with the default. The check reads the unit's settings and, when they are not
// safe, marks self-update unavailable with the command that fixes the unit.

// RestartExitCode is the exit status used to ask systemd for a restart when
// the unit restarts on failure but not on a clean exit (EX_TEMPFAIL).
const RestartExitCode = 75

// SupervisorStatus describes how the running process is supervised.
type SupervisorStatus struct {
	// UnderSystemd is true when systemd started this process (INVOCATION_ID).
	UnderSystemd bool   `json:"under_systemd"`
	Unit         string `json:"unit,omitempty"`
	UserUnit     bool   `json:"user_unit,omitempty"`
	KillMode     string `json:"kill_mode,omitempty"`
	Restart      string `json:"restart,omitempty"`
	// RestartForceExitStatus as systemctl shows it (e.g. "75").
	RestartForceExitStatus string `json:"restart_force_exit_status,omitempty"`
	// SelfUpdateOK is true when a self-update can restart safely.
	SelfUpdateOK bool `json:"self_update_ok"`
	// Problems lists what is wrong, Fix the commands that repair it.
	Problems []string `json:"problems,omitempty"`
	Fix      string   `json:"fix,omitempty"`
	// ExitCode is the status to exit with after a self-update under systemd:
	// 0 when the unit restarts on a clean exit, RestartExitCode otherwise.
	ExitCode int `json:"exit_code"`
}

// Reason is a one-line explanation for /api/update/status and the log.
func (s SupervisorStatus) Reason() string {
	if s.SelfUpdateOK {
		return ""
	}
	msg := "self-update disabled: " + strings.Join(s.Problems, "; ")
	if s.Fix != "" {
		msg += ". Fix: " + s.Fix
	}
	return msg
}

// SystemdProbe inspects the systemd unit running this process. Every
// dependency is injectable so tests run on fake files and fake systemctl output.
type SystemdProbe struct {
	Getenv   func(string) string
	ReadFile func(string) ([]byte, error)
	// Systemctl runs systemctl with args and returns its standard output.
	Systemctl func(ctx context.Context, args ...string) ([]byte, error)
}

// DefaultSystemdProbe uses the real environment, /proc and systemctl.
func DefaultSystemdProbe() SystemdProbe {
	return SystemdProbe{
		Getenv:   os.Getenv,
		ReadFile: os.ReadFile,
		Systemctl: func(ctx context.Context, args ...string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, "systemctl", args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				if msg := strings.TrimSpace(stderr.String()); msg != "" {
					return out, fmt.Errorf("%w: %s", err, msg)
				}
			}
			return out, err
		},
	}
}

// Check reports whether a self-update can restart this process safely.
func (p SystemdProbe) Check(ctx context.Context) SupervisorStatus {
	getenv := p.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if getenv("INVOCATION_ID") == "" {
		// Not started by systemd: the update re-execs the new binary in place.
		return SupervisorStatus{SelfUpdateOK: true}
	}
	st := SupervisorStatus{UnderSystemd: true, ExitCode: 0}
	readFile := p.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}
	cg, err := readFile("/proc/self/cgroup")
	if err == nil {
		st.Unit, st.UserUnit = UnitFromCgroup(cg)
	}
	if st.Unit == "" {
		st.Problems = append(st.Problems, "cannot tell which systemd unit runs agentmux (no *.service in /proc/self/cgroup)")
		st.Fix = "run agentmux from its systemd unit (deploy/agentmux.service), or check `systemctl --user status agentmux.service`"
		return st
	}
	return p.checkUnit(ctx, st)
}

// CheckUnit checks a named unit from outside it (agentmux doctor): the same
// rules as Check, for the unit's current settings.
func (p SystemdProbe) CheckUnit(ctx context.Context, unit string, user bool) SupervisorStatus {
	return p.checkUnit(ctx, SupervisorStatus{UnderSystemd: true, Unit: unit, UserUnit: user})
}

func (p SystemdProbe) checkUnit(ctx context.Context, st SupervisorStatus) SupervisorStatus {
	if p.Systemctl == nil {
		st.Problems = append(st.Problems, "systemctl is unavailable")
		return st
	}
	args := []string{"show", st.Unit, "-p", "LoadState", "-p", "KillMode", "-p", "Restart", "-p", "RestartForceExitStatus"}
	if st.UserUnit {
		args = append([]string{"--user"}, args...)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := p.Systemctl(cctx, args...)
	if err != nil {
		st.Problems = append(st.Problems, fmt.Sprintf("cannot read the unit settings (systemctl %s: %v)", strings.Join(args, " "), err))
		st.Fix = "check that `systemctl " + userFlag(st.UserUnit) + "show " + st.Unit + "` works for the agentmux user"
		return st
	}
	props := parseShowOutput(out)
	if props["LoadState"] == "not-found" {
		st.Problems = append(st.Problems, fmt.Sprintf("unit %s is not installed", st.Unit))
		st.Fix = "install deploy/agentmux.service (see README, Host Deployment)"
		return st
	}
	st.KillMode = props["KillMode"]
	st.Restart = props["Restart"]
	st.RestartForceExitStatus = props["RestartForceExitStatus"]

	var lines []string
	switch st.KillMode {
	case "process", "none":
	default:
		mode := st.KillMode
		if mode == "" {
			mode = "unknown"
		}
		st.Problems = append(st.Problems, fmt.Sprintf("KillMode=%s would kill the tmux server and every agent in the service's cgroup on restart", mode))
		lines = append(lines, "KillMode=process")
	}
	forced := exitStatusListed(st.RestartForceExitStatus, RestartExitCode)
	switch {
	case st.Restart == "always" || st.Restart == "on-success":
		st.ExitCode = 0
	case st.Restart == "on-failure" || forced:
		st.ExitCode = RestartExitCode
	default:
		restart := st.Restart
		if restart == "" {
			restart = "unknown"
		}
		st.Problems = append(st.Problems, fmt.Sprintf("Restart=%s would not start agentmux again after the update", restart))
		lines = append(lines, "Restart=always")
	}
	if len(st.Problems) == 0 {
		st.SelfUpdateOK = true
		return st
	}
	if len(lines) > 0 {
		st.Fix = DropInFixCommand(st.Unit, st.UserUnit, lines)
	}
	return st
}

// DropInFixCommand is a shell command that adds lines to the unit's [Service]
// section in a drop-in and reloads systemd. It does not restart the service.
func DropInFixCommand(unit string, user bool, lines []string) string {
	body := "[Service]\\n" + strings.Join(lines, "\\n") + "\\n"
	if user {
		dir := "~/.config/systemd/user/" + unit + ".d"
		return fmt.Sprintf("mkdir -p %s && printf '%s' > %s/10-agentmux-self-update.conf && systemctl --user daemon-reload", dir, body, dir)
	}
	dir := "/etc/systemd/system/" + unit + ".d"
	return fmt.Sprintf("sudo mkdir -p %s && printf '%s' | sudo tee %s/10-agentmux-self-update.conf >/dev/null && sudo systemctl daemon-reload", dir, body, dir)
}

func userFlag(user bool) string {
	if user {
		return "--user "
	}
	return ""
}

// UnitFromCgroup returns the innermost *.service of a /proc/<pid>/cgroup file
// and whether it runs under a user manager (user@<uid>.service). Example (v2):
// "0::/user.slice/user-1000.slice/user@1000.service/app.slice/agentmux.service".
func UnitFromCgroup(data []byte) (unit string, user bool) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	var path string
	for sc.Scan() {
		line := sc.Text()
		// hierarchy-ID:controllers:path; prefer the unified (v2) hierarchy "0::".
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		if parts[0] == "0" && parts[1] == "" {
			path = parts[2]
			break
		}
		if path == "" && (parts[1] == "name=systemd" || strings.Contains(parts[1], "pids")) {
			path = parts[2]
		}
	}
	segs := strings.Split(path, "/")
	userManager := -1
	for i, seg := range segs {
		if strings.HasPrefix(seg, "user@") && strings.HasSuffix(seg, ".service") {
			userManager = i
		}
	}
	for i := len(segs) - 1; i >= 0; i-- {
		seg := segs[i]
		if strings.HasSuffix(seg, ".service") && !(strings.HasPrefix(seg, "user@") && i == userManager) {
			return seg, userManager >= 0 && i > userManager
		}
	}
	return "", false
}

func parseShowOutput(out []byte) map[string]string {
	props := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if ok {
			props[k] = strings.TrimSpace(v)
		}
	}
	return props
}

// exitStatusListed reports whether a systemd exit status list ("75 SIGTERM")
// contains code.
func exitStatusListed(list string, code int) bool {
	for _, f := range strings.Fields(list) {
		if n, err := strconv.Atoi(f); err == nil && n == code {
			return true
		}
	}
	return false
}

// CachedSupervisorCheck re-runs check at most once per ttl: the unit can be
// fixed (drop-in + daemon-reload) while agentmux runs, and systemd applies the
// new KillMode to the running service.
type CachedSupervisorCheck struct {
	check func(context.Context) SupervisorStatus
	ttl   time.Duration
	now   func() time.Time

	mu      sync.Mutex
	last    SupervisorStatus
	checked time.Time
	valid   bool
}

func NewCachedSupervisorCheck(check func(context.Context) SupervisorStatus, ttl time.Duration) *CachedSupervisorCheck {
	return &CachedSupervisorCheck{check: check, ttl: ttl, now: time.Now}
}

// Status returns the cached result, refreshing it when older than ttl.
func (c *CachedSupervisorCheck) Status(ctx context.Context) SupervisorStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.valid && c.now().Sub(c.checked) < c.ttl {
		return c.last
	}
	c.last = c.check(ctx)
	c.checked = c.now()
	c.valid = true
	return c.last
}
