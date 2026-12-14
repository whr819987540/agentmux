package health

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeLog struct{ lines []string }

func (f *fakeLog) logf(format string, args ...any) {
	f.lines = append(f.lines, fmt.Sprintf(format, args...))
}

func newTestProbe() (*Probe, *fakeLog, *time.Time) {
	p := NewProbe("agentsview")
	l := &fakeLog{}
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	p.SetClock(func() time.Time { return now })
	p.SetLogger(l.logf)
	p.SetInterval(5 * time.Minute)
	return p, l, &now
}

// R3-M-20: an outage is logged once at its start, then at most once per
// interval with a count, and its end once; a poll every 2 s for an hour of
// outage must not write 1800 lines, nor nothing at all.
func TestR3M20_ProbeLogsOutagesRateLimitedAndRecoveryOnce(t *testing.T) {
	p, l, now := newTestProbe()
	if st := p.Status(); st.State != "unknown" {
		t.Fatalf("fresh probe state = %q, want unknown", st.State)
	}
	p.Report(nil)
	if len(l.lines) != 0 || !p.OK() {
		t.Fatalf("success logged %v / ok=%v", l.lines, p.OK())
	}

	boom := errors.New("connection refused")
	for i := 0; i < 1800; i++ { // one hour at a 2 s poll
		*now = now.Add(2 * time.Second)
		p.Report(boom)
	}
	if n := len(l.lines); n < 2 || n > 13 {
		t.Fatalf("an hour of failures logged %d lines, want the start plus about one per 5 min: %v", n, l.lines)
	}
	if !strings.Contains(l.lines[0], "agentsview: failing: connection refused") {
		t.Fatalf("first line = %q", l.lines[0])
	}
	if !strings.Contains(l.lines[1], "still failing") {
		t.Fatalf("second line = %q", l.lines[1])
	}
	st := p.Status()
	if st.State != "failing" || st.ConsecutiveFailures != 1800 || st.LastError != "connection refused" || st.FailingSince == "" {
		t.Fatalf("status during outage = %+v", st)
	}

	before := len(l.lines)
	p.Report(nil)
	if len(l.lines) != before+1 || !strings.Contains(l.lines[before], "recovered after 1800 failed attempts") {
		t.Fatalf("recovery lines = %v", l.lines[before:])
	}
	p.Report(nil)
	if len(l.lines) != before+1 {
		t.Fatal("recovery logged twice")
	}
	if st := p.Status(); st.State != "ok" || st.ConsecutiveFailures != 0 || st.LastError != "connection refused" {
		t.Fatalf("status after recovery = %+v (last error kept for diagnostics)", st)
	}
}

// A dependency flapping every other call logs a bounded number of lines.
func TestR3M20_ProbeFlappingIsBounded(t *testing.T) {
	p, l, now := newTestProbe()
	for i := 0; i < 300; i++ { // 10 minutes at 2 s
		*now = now.Add(2 * time.Second)
		if i%2 == 0 {
			p.Report(errors.New("timeout"))
		} else {
			p.Report(nil)
		}
	}
	if n := len(l.lines); n > 6 {
		t.Fatalf("flapping for 10 min logged %d lines: %v", n, l.lines)
	}
}

func TestR3M20_ProbeIgnoresCancellationAndNil(t *testing.T) {
	p, l, _ := newTestProbe()
	p.Report(context.Canceled)
	p.Report(fmt.Errorf("wrapped: %w", context.Canceled))
	if len(l.lines) != 0 || p.Status().State != "unknown" {
		t.Fatalf("cancellation was reported: %v %+v", l.lines, p.Status())
	}
	var nilProbe *Probe
	nilProbe.Report(errors.New("x"))
	if nilProbe.Status().State != "unknown" || nilProbe.OK() {
		t.Fatal("nil probe")
	}
}
