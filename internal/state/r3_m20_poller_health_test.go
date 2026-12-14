package state

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// R3-M-20: a poller scan error that was not a tmux timeout (socket gone, tmux
// binary missing, permission denied) was dropped by `continue` without a log
// line. Now every outcome goes to PollerHealth, which logs the outage and the
// recovery.
func TestR3M20_PollerScanErrorsAreReportedAndLogged(t *testing.T) {
	m := NewMachine(nil)
	var lines []string
	m.PollerHealth().SetLogger(func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })

	ctx := context.Background()
	failing := func(context.Context) ([]LiveSessionInfo, error) {
		return nil, errors.New("tmux list: no server running on /tmp/tmux-1000/default")
	}
	m.pollOnce(ctx, nil, failing)
	st := m.PollerHealth().Status()
	if st.State != "failing" || !strings.Contains(st.LastError, "no server running") {
		t.Fatalf("status after failing scan = %+v", st)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "failing: tmux list: no server running") {
		t.Fatalf("log after failing scan = %v", lines)
	}

	m.pollOnce(ctx, nil, func(context.Context) ([]LiveSessionInfo, error) { return nil, nil })
	if st := m.PollerHealth().Status(); st.State != "ok" {
		t.Fatalf("status after recovery = %+v", st)
	}
	if len(lines) != 2 || !strings.Contains(lines[1], "recovered") {
		t.Fatalf("log after recovery = %v", lines)
	}

	// Shutdown cancellation is not an outage.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	m.pollOnce(cctx, nil, func(c context.Context) ([]LiveSessionInfo, error) { return nil, c.Err() })
	if st := m.PollerHealth().Status(); st.State != "ok" || len(lines) != 2 {
		t.Fatalf("cancelled scan reported: %+v %v", st, lines)
	}
}
