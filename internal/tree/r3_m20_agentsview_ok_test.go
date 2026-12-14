package tree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

// contAVFails is mockAV whose continuations endpoint fails (that failure used to
// be dropped without a trace).
type contAVFails struct {
	*mockAV
	err error
}

func (m *contAVFails) GetContinuations(context.Context) ([]agentsview.Continuation, error) {
	return nil, m.err
}

// R3-M-20: when AgentsView cannot be reached the tree silently went flat. The
// tree response now says so (agentsview_ok=false plus a short reason, the
// contract the web UI implements since #84), and the failure is recorded on the
// AgentsView health probe.
func TestR3M20_TreeReportsAgentsViewOutage(t *testing.T) {
	ctx := context.Background()
	newBuilder := func(t *testing.T, av agentsview.Client) *Builder {
		st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		const cid = "cid-r3m20"
		reg := makeTestAGYRegistry(t, map[int]string{101: cid})
		tm := &mockTmux{
			sessions: []tmux.Session{{ID: "$1", Name: "agentmux-1", CreatedAt: 1001, CCProject: "agentmux"}},
			panes:    []tmux.Pane{{SessionID: "$1", WindowID: "@1", WindowActive: true, PaneID: "%1", PaneActive: true, Command: "agy", PID: 101, CWD: "/w"}},
		}
		var avClient agentsview.Client
		if av != nil {
			avClient = av
		}
		return NewBuilder(tm, avClient, st, reg, &config.ProjectRegistry{}, state.NewMachine(st))
	}
	field := func(t *testing.T, tr *TreeResponse) map[string]any {
		raw, _ := json.Marshal(tr)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}

	// Healthy AgentsView: agentsview_ok=true, no error.
	ok := &mockAV{sessions: map[string]agentsview.Session{"antigravity-cli:cid-r3m20": {ID: "antigravity-cli:cid-r3m20", Agent: "antigravity-cli"}}}
	b := newBuilder(t, ok)
	res, err := b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if m := field(t, res.Tree); m["agentsview_ok"] != true || m["agentsview_error"] != nil {
		t.Fatalf("healthy AV: agentsview_ok=%v error=%v", m["agentsview_ok"], m["agentsview_error"])
	}
	if b.AgentsViewHealth().Status().State != "ok" {
		t.Fatalf("probe = %+v", b.AgentsViewHealth().Status())
	}

	// Sessions endpoint refused: false with a reason that names the cause but not the URL.
	refused := &mockAV{sessions: ok.sessions, getByIDsErr: fmt.Errorf("agentsview GET http://127.0.0.1:22000/api/v1/sessions?ids=antigravity-cli%%3Acid-r3m20: %w",
		&wrappedOpErr{syscall.ECONNREFUSED})}
	b = newBuilder(t, refused)
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	m := field(t, res.Tree)
	msg, _ := m["agentsview_error"].(string)
	if m["agentsview_ok"] != false || !strings.Contains(msg, "connection refused") || strings.Contains(msg, "http://") || strings.Contains(msg, "cid-r3m20") {
		t.Fatalf("refused AV: agentsview_ok=%v error=%q", m["agentsview_ok"], msg)
	}
	if st := b.AgentsViewHealth().Status(); st.State != "failing" || !strings.Contains(st.LastError, "connection refused") {
		t.Fatalf("probe after refused = %+v", st)
	}

	// Wrong token (401 on continuations, which was ignored before): false, auth hint.
	b = newBuilder(t, &contAVFails{mockAV: ok, err: &agentsview.APIError{StatusCode: 401, Message: "unauthorized"}})
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	m = field(t, res.Tree)
	if msg, _ := m["agentsview_error"].(string); m["agentsview_ok"] != false || !strings.Contains(msg, "authentication failed (HTTP 401)") {
		t.Fatalf("401 AV: agentsview_ok=%v error=%q", m["agentsview_ok"], msg)
	}

	// No AgentsView client: the fields are absent (old clients and the web UI treat absent as fine).
	b = newBuilder(t, nil)
	res, err = b.Build(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	m = field(t, res.Tree)
	if _, has := m["agentsview_ok"]; has {
		t.Fatalf("no AV client: agentsview_ok present = %v", m["agentsview_ok"])
	}

	// The poller's AV fetch reports to the same probe and recovers.
	flaky := &mockAV{sessions: ok.sessions, getByIDsErr: errors.New("boom")}
	b = newBuilder(t, flaky)
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if st := b.AgentsViewHealth().Status(); st.State != "failing" || st.LastError != "boom" {
		t.Fatalf("probe after poll failure = %+v", st)
	}
	flaky.getByIDsErr = nil
	if _, err := b.PollLiveSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if st := b.AgentsViewHealth().Status(); st.State != "ok" {
		t.Fatalf("probe after poll recovery = %+v", st)
	}
}

// wrappedOpErr stands in for the *net.OpError a refused dial produces.
type wrappedOpErr struct{ err error }

func (e *wrappedOpErr) Error() string { return "dial tcp 127.0.0.1:22000: connect: " + e.err.Error() }
func (e *wrappedOpErr) Unwrap() error { return e.err }
