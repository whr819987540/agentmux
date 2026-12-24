package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/whr-pc/agentmux/internal/state"
)

type sseTestStream struct {
	t      *testing.T
	resp   *http.Response
	reader *bufio.Reader
}

// openSSE connects to /api/events and fails if the response headers do not
// arrive within headerTimeout.
func openSSE(t *testing.T, ctx context.Context, srv *httptest.Server, token string, headerTimeout time.Duration) *sseTestStream {
	t.Helper()
	return openSSEPath(t, ctx, srv, "/api/events", token, headerTimeout)
}

func openSSEPath(t *testing.T, ctx context.Context, srv *httptest.Server, path, token string, headerTimeout time.Duration) *sseTestStream {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("new sse request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")

	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		done <- result{resp, err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatalf("connect sse: %v", res.err)
		}
		t.Cleanup(func() { _ = res.resp.Body.Close() })
		if res.resp.StatusCode != http.StatusOK {
			t.Fatalf("sse status = %d, want 200", res.resp.StatusCode)
		}
		if ct := res.resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
			t.Fatalf("sse content-type = %q, want text/event-stream", ct)
		}
		return &sseTestStream{t: t, resp: res.resp, reader: bufio.NewReader(res.resp.Body)}
	case <-time.After(headerTimeout):
		t.Fatalf("SSE response headers not received within %v (headers must not wait for Builder.Build)", headerTimeout)
		return nil
	}
}

func (s *sseTestStream) readLine() string {
	s.t.Helper()
	line, err := s.reader.ReadString('\n')
	if err != nil {
		s.t.Fatalf("read sse line: %v", err)
	}
	return strings.TrimRight(line, "\r\n")
}

// readEvent returns the next named event, skipping SSE comment lines.
func (s *sseTestStream) readEvent() (string, string) {
	s.t.Helper()
	var name, data string
	for {
		line := s.readLine()
		switch {
		case line == "":
			if name != "" || data != "" {
				return name, data
			}
		case strings.HasPrefix(line, ":"):
			// comment / keep-alive
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		}
	}
}

// R2-M-01: the SSE response must be committed (headers + a first chunk) before
// the potentially slow tree Build, and the snapshot follows once Build is done.
func TestEventsSSE_FlushesHeadersBeforeSlowBuild(t *testing.T) {
	env := setupTestEnv(t)
	release := make(chan struct{})
	env.av.mu.Lock()
	env.av.contBlock = release
	env.av.mu.Unlock()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stream := openSSE(t, ctx, httpSrv, env.token, 3*time.Second)
	if first := stream.readLine(); !strings.HasPrefix(first, ":") {
		t.Fatalf("first SSE line = %q, want a comment line flushed before Build", first)
	}

	close(release)
	ev, data := stream.readEvent()
	if ev != "snapshot" || !strings.Contains(data, `"tree"`) || !strings.Contains(data, `"states"`) {
		t.Fatalf("event after Build = (%q, %s), want snapshot with tree and states", ev, data)
	}
}

// The desktop client's stream (tree=0) leaves out the tree and, once the live sessions
// are known, does not build one either.
func TestEventsSSE_WithoutTree(t *testing.T) {
	env := setupTestEnv(t)
	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snapshot := func() map[string]json.RawMessage {
		t.Helper()
		ev, data := openSSEPath(t, ctx, httpSrv, "/api/events?tree=0", env.token, 3*time.Second).readEvent()
		var snap map[string]json.RawMessage
		if err := json.Unmarshal([]byte(data), &snap); ev != "snapshot" || err != nil {
			t.Fatalf("first event = (%q, %s), %v", ev, data, err)
		}
		if _, ok := snap["tree"]; ok || snap["unread_count"] == nil {
			t.Fatalf("snapshot = %s, want no tree and an unread count", data)
		}
		return snap
	}

	// Just started: the live sessions are scanned first, or the client would take the
	// missing ones for gone.
	if env.sm.LiveSynced() {
		t.Fatal("the test needs a state machine that has not seen a scan")
	}
	first := snapshot()
	var states map[string]state.SessionState
	if err := json.Unmarshal(first["states"], &states); err != nil || len(states) == 0 {
		t.Fatalf("states before the first scan = %s, %v", first["states"], err)
	}
	if !env.sm.LiveSynced() {
		t.Fatal("the first snapshot did not scan the live sessions")
	}

	// AgentsView hangs from now on: a Build would hold the snapshot back.
	release := make(chan struct{})
	env.av.mu.Lock()
	env.av.contBlock = release
	env.av.mu.Unlock()
	t.Cleanup(func() { close(release) })
	start := time.Now()
	if second := snapshot(); string(second["states"]) != string(first["states"]) {
		t.Errorf("states = %s, want %s", second["states"], first["states"])
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("snapshot took %v: it waited for a tree nobody asked for", elapsed)
	}
}

// R2-M-01: a Build that exceeds its budget must not stall the stream; the
// client gets a (states-only, if needed) snapshot and live events afterwards.
func TestEventsSSE_BuildTimeoutStillDeliversSnapshotAndEvents(t *testing.T) {
	prev := sseSnapshotBuildTimeout
	sseSnapshotBuildTimeout = 150 * time.Millisecond
	t.Cleanup(func() { sseSnapshotBuildTimeout = prev })

	env := setupTestEnv(t)
	release := make(chan struct{})
	env.av.mu.Lock()
	env.av.contBlock = release // never released until cleanup: AgentsView hangs
	env.av.mu.Unlock()
	t.Cleanup(func() { close(release) })

	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stream := openSSE(t, ctx, httpSrv, env.token, 3*time.Second)
	start := time.Now()
	ev, data := stream.readEvent()
	if ev != "snapshot" || !strings.Contains(data, `"states"`) {
		t.Fatalf("first event = (%q, %s), want snapshot with states", ev, data)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("snapshot took %v despite a %v Build budget", elapsed, sseSnapshotBuildTimeout)
	}

	env.sm.BroadcastTreeUpdated("sse_test")
	ev, data = stream.readEvent()
	if ev != "tree_updated" || !strings.Contains(data, "sse_test") {
		t.Fatalf("event after snapshot = (%q, %s), want tree_updated", ev, data)
	}
}
