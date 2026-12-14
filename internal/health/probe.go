// Package health tracks whether AgentMux's background dependencies (the tmux
// poller, AgentsView) currently work, and logs their failures without flooding
// the journal (R3-M-20).
//
// Before, the poller dropped every non-timeout error and AgentsView failures
// silently fell back to cached data: a broken tmux socket or AgentsView token
// showed up only as a flat tree or stale titles, with nothing in the log.
package health

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

// DefaultLogInterval spaces out repeated failure logs of one probe.
const DefaultLogInterval = 5 * time.Minute

// Probe records the outcome of repeated calls to one dependency.
//
// Logging: the first failure of an outage is logged at once, a continuing
// outage at most once per interval (with the count since the last line), and
// the recovery once. An outage that starts within interval of the last failure
// line is not logged at its start, so a flapping dependency costs at most a few
// lines per interval.
type Probe struct {
	name     string
	interval time.Duration
	now      func() time.Time
	logf     func(format string, args ...any)

	mu           sync.Mutex
	seen         bool
	ok           bool
	lastErr      string
	lastOK       time.Time
	lastFail     time.Time
	failingSince time.Time
	failures     int // consecutive failures of the current outage
	suppressed   int // failures not mentioned in a log line yet
	lastLog      time.Time
	outageLogged bool
}

// Status is a probe's state for diagnostics output.
type Status struct {
	Name string `json:"name"`
	// State is "unknown" (never reported), "ok" or "failing".
	State               string `json:"state"`
	LastError           string `json:"last_error,omitempty"`
	LastOKAt            string `json:"last_ok_at,omitempty"`
	LastFailureAt       string `json:"last_failure_at,omitempty"`
	FailingSince        string `json:"failing_since,omitempty"`
	ConsecutiveFailures int    `json:"consecutive_failures,omitempty"`
}

// NewProbe returns a probe logging through log.Printf.
func NewProbe(name string) *Probe {
	return &Probe{name: name, interval: DefaultLogInterval, now: time.Now, logf: log.Printf}
}

// SetClock and SetLogger are for tests.
func (p *Probe) SetClock(now func() time.Time) { p.mu.Lock(); p.now = now; p.mu.Unlock() }

func (p *Probe) SetLogger(logf func(format string, args ...any)) {
	p.mu.Lock()
	p.logf = logf
	p.mu.Unlock()
}

// SetInterval changes the minimum time between failure log lines.
func (p *Probe) SetInterval(d time.Duration) { p.mu.Lock(); p.interval = d; p.mu.Unlock() }

// Report records one call's outcome. A nil probe and context cancellation (the
// caller went away, shutdown) are ignored.
func (p *Probe) Report(err error) {
	if p == nil || errors.Is(err, context.Canceled) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	if err == nil {
		if p.seen && !p.ok && p.outageLogged {
			p.logf("%s: recovered after %d failed attempts over %s", p.name, p.failures, roundDuration(now.Sub(p.failingSince)))
		}
		p.seen, p.ok = true, true
		p.lastOK = now
		p.failures, p.suppressed = 0, 0
		p.outageLogged = false
		return
	}

	msg := err.Error()
	newOutage := !p.seen || p.ok
	p.seen, p.ok = true, false
	p.lastErr = msg
	p.lastFail = now
	if newOutage {
		p.failingSince = now
		p.failures = 0
		p.outageLogged = false
	}
	p.failures++
	p.suppressed++
	quiet := !p.lastLog.IsZero() && now.Sub(p.lastLog) < p.interval
	switch {
	case quiet:
		return
	case !p.outageLogged && p.failures == 1:
		p.logf("%s: failing: %s", p.name, msg)
	case !p.outageLogged:
		p.logf("%s: failing (%d failed attempts since %s): %s", p.name, p.failures, p.failingSince.UTC().Format(time.RFC3339), msg)
	default:
		p.logf("%s: still failing (%d more failed attempts, %d since %s): %s", p.name, p.suppressed, p.failures, p.failingSince.UTC().Format(time.RFC3339), msg)
	}
	p.outageLogged = true
	p.lastLog = now
	p.suppressed = 0
}

// Status returns the probe's current state.
func (p *Probe) Status() Status {
	if p == nil {
		return Status{State: "unknown"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st := Status{Name: p.name, State: "unknown"}
	if !p.seen {
		return st
	}
	if p.ok {
		st.State = "ok"
	} else {
		st.State = "failing"
		st.FailingSince = formatTime(p.failingSince)
		st.ConsecutiveFailures = p.failures
	}
	st.LastError = p.lastErr
	st.LastOKAt = formatTime(p.lastOK)
	st.LastFailureAt = formatTime(p.lastFail)
	return st
}

// OK reports whether the last reported call succeeded (false before any).
func (p *Probe) OK() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen && p.ok
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func roundDuration(d time.Duration) string {
	if d < time.Second {
		return d.Round(time.Millisecond).String()
	}
	return d.Round(time.Second).String()
}
