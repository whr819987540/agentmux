package pty

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
)

func TestOSCScanner_BELAndOSCVariants(t *testing.T) {
	scanner := NewOSCScanner()

	input := []byte(
		"hello\x07world" +
			"\x1b]9;Approve tool?\x07" +
			"\x1b]99;i=1:d=0;Question\x1b\\" +
			"\x1b]777;notify;AgentMux;Need input\x07" +
			"\x1b]7501;waiting\x1b\\" +
			"\x1b]0;Window Title\x07" + // Non-notification OSC (must NOT emit bell!)
			"\x1b]52;c;aGVsbG8=\x07" + // Clipboard OSC (must NOT emit bell!)
			"\x07",
	)

	sigs := scanner.Feed(input)
	want := []Signal{
		{Type: "bell"},
		{Type: "osc", Code: 9, Body: "Approve tool?"},
		{Type: "osc", Code: 99, Body: "i=1:d=0;Question"},
		{Type: "osc", Code: 777, Body: "notify;AgentMux;Need input"},
		{Type: "osc", Code: 7501, Body: "waiting"},
		{Type: "bell"},
	}

	if !reflect.DeepEqual(sigs, want) {
		t.Fatalf("signals mismatch:\ngot:  %#v\nwant: %#v", sigs, want)
	}
}

func TestOSCScanner_ChunkedByteByByte(t *testing.T) {
	scanner := NewOSCScanner()

	stream := []byte("prefix\x1b]9;Split across\x1b\\mid\x07\x1b]777;notify;Hi\x07suffix")
	var got []Signal
	for i := 0; i < len(stream); i++ {
		got = append(got, scanner.Feed(stream[i:i+1])...)
	}

	want := []Signal{
		{Type: "osc", Code: 9, Body: "Split across"},
		{Type: "bell"},
		{Type: "osc", Code: 777, Body: "notify;Hi"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("chunked signals mismatch:\ngot:  %#v\nwant: %#v", got, want)
	}
}

func TestOSCScanner_SplitSTAndInterruptedOSC(t *testing.T) {
	scanner := NewOSCScanner()

	// Split at ESC before ']' and ESC before '\'
	var got []Signal
	got = append(got, scanner.Feed([]byte("abc\x1b"))...)
	got = append(got, scanner.Feed([]byte("]99;Body"))...)
	got = append(got, scanner.Feed([]byte("\x1b"))...)
	got = append(got, scanner.Feed([]byte("\\done"))...)
	// Interrupted OSC (CAN) followed by valid OSC 7501
	got = append(got, scanner.Feed([]byte("\x1b]9;aborted\x18\x1b]7501;ok\x07"))...)

	want := []Signal{
		{Type: "osc", Code: 99, Body: "Body"},
		{Type: "osc", Code: 7501, Body: "ok"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestOSCScanner_UTF8SafeC1Bytes(t *testing.T) {
	// Ensure UTF-8 bytes 0x9c / 0x9d inside multi-byte Chinese characters inside OSC body
	// are NOT treated as 8-bit C1 ST/OSC terminators.
	scanner := NewOSCScanner()
	// "请确认" contains UTF-8 bytes that include 0x9c/0x9d in general CJK ranges; test explicit 0xe8 0x9c 0x9d
	msg := "\x1b]9;请\xe8\x9c\x9d确认\x07"
	got := scanner.Feed([]byte(msg))
	if len(got) != 1 || got[0].Code != 9 || got[0].Body != "请\xe8\x9c\x9d确认" {
		t.Fatalf("unexpected UTF-8 OSC result: %#v", got)
	}
}

type fakePTYSession struct {
	readCh  chan []byte
	closeCh chan struct{}
	once    sync.Once

	mu       sync.Mutex
	written  []byte
	resizes  [][2]uint16
	termCall int
}

func newFakePTYSession() *fakePTYSession {
	return &fakePTYSession{
		readCh:  make(chan []byte, 16),
		closeCh: make(chan struct{}),
	}
}

// waitForStateChanged blocks until subCh delivers a state_changed event for
// tmuxID with the wanted state. The bridge writes the WS osc/bell control frame
// BEFORE it feeds the state machine, so receiving that frame does not imply the
// transition already happened; waiting on the SSE broadcast makes assertions
// deterministic instead of depending on goroutine scheduling (R2-L-05).
func waitForStateChanged(t *testing.T, ctx context.Context, subCh <-chan state.SSEEvent, tmuxID, wantState string) state.StateChangedPayload {
	t.Helper()
	for {
		select {
		case evt, ok := <-subCh:
			if !ok {
				t.Fatalf("SSE subscription closed while waiting for %s on %s", wantState, tmuxID)
			}
			p, isState := evt.Data.(state.StateChangedPayload)
			if evt.Event == "state_changed" && isState && p.TmuxSessionID == tmuxID && p.State == wantState {
				return p
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for state_changed %s on %s: %v", wantState, tmuxID, ctx.Err())
		}
	}
}

func (f *fakePTYSession) Read(p []byte) (int, error) {
	select {
	case chunk, ok := <-f.readCh:
		if !ok {
			return 0, io.EOF
		}
		n := copy(p, chunk)
		return n, nil
	case <-f.closeCh:
		return 0, io.EOF
	}
}

func (f *fakePTYSession) Write(p []byte) (int, error) {
	f.mu.Lock()
	f.written = append(f.written, p...)
	f.mu.Unlock()
	return len(p), nil
}

func (f *fakePTYSession) Resize(cols, rows uint16) error {
	f.mu.Lock()
	f.resizes = append(f.resizes, [2]uint16{cols, rows})
	f.mu.Unlock()
	return nil
}

func (f *fakePTYSession) Close() error {
	f.once.Do(func() { close(f.closeCh) })
	return nil
}

func (f *fakePTYSession) Wait() error { return nil }

func (f *fakePTYSession) Terminate() error {
	f.mu.Lock()
	f.termCall++
	f.mu.Unlock()
	return f.Close()
}

func TestBridgeWebSocket_IO_Resize_Ping_OSC_And_GracefulClose(t *testing.T) {
	fake := newFakePTYSession()
	mgr := NewManagerWithStarter(func(_ context.Context, tmuxID string, cols, rows uint16) (Session, error) {
		if tmuxID != "$117" {
			t.Fatalf("unexpected tmuxID: %s", tmuxID)
		}
		_ = fake.Resize(cols, rows)
		return fake, nil
	})

	sm := state.NewMachine(nil)
	sm.SyncLiveSessions([]state.LiveSessionInfo{
		{
			NodeKey:       "tmux:$117:1700000000",
			TmuxSessionID: "$117",
			TmuxCreatedAt: 1700000000,
			AgentType:     "agy",
		},
	})
	// SyncLiveSessions creates the record idle, and an unfocused idle AGY is eligible for
	// HandleBellOrOSC -> waiting_input.

	bridgeErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Errorf("accept ws: %v", err)
			return
		}
		bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$117", 100, 30, sm)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + srv.URL[len("http"):]
	client, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer client.CloseNow()

	// Send resize & ping
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":140,"rows":45}`)); err != nil {
		t.Fatalf("write resize: %v", err)
	}
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("write ping: %v", err)
	}

	// Read pong
	mt, data, err := client.Read(ctx)
	if err != nil {
		t.Fatalf("read pong: %v", err)
	}
	if mt != websocket.MessageText {
		t.Fatalf("expected text pong, got %v", mt)
	}
	var pong map[string]any
	if err := json.Unmarshal(data, &pong); err != nil || pong["type"] != "pong" {
		t.Fatalf("unexpected pong payload: %s", string(data))
	}

	// Send binary keystroke with newline and wait until the server WS->PTY pump processes it
	// before injecting OSC 9, so HandlePTYInput("ls\r") cannot race after waiting_input.
	if err := client.Write(ctx, websocket.MessageBinary, []byte("ls\r")); err != nil {
		t.Fatalf("write binary: %v", err)
	}
	inputDeadline := time.Now().Add(time.Second)
	for time.Now().Before(inputDeadline) {
		fake.mu.Lock()
		wLen := len(fake.written)
		rLen := len(fake.resizes)
		fake.mu.Unlock()
		if wLen >= 3 && rLen >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	_, stateCh, stateCancel := sm.Subscribe()
	defer stateCancel()

	// Emit PTY output with OSC 9
	fake.readCh <- []byte("prompt\x1b]9;Approve?\x07")

	// Expect binary frame + osc text frame
	mt1, b1, err := client.Read(ctx)
	if err != nil || mt1 != websocket.MessageBinary || string(b1) != "prompt\x1b]9;Approve?\x07" {
		t.Fatalf("unexpected binary frame: mt=%v data=%q err=%v", mt1, string(b1), err)
	}

	mt2, t2, err := client.Read(ctx)
	if err != nil || mt2 != websocket.MessageText {
		t.Fatalf("unexpected osc text frame: mt=%v data=%q err=%v", mt2, string(t2), err)
	}
	var oscMsg struct {
		Type string `json:"type"`
		Code int    `json:"code"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal(t2, &oscMsg); err != nil {
		t.Fatalf("unmarshal osc: %v", err)
	}
	if oscMsg.Type != "osc" || oscMsg.Code != 9 || oscMsg.Body != "Approve?" {
		t.Fatalf("unexpected osc message: %+v", oscMsg)
	}

	// Verify state machine transitioned to waiting_input via OSC
	waitForStateChanged(t, ctx, stateCh, "$117", state.StateWaitingInput)
	st := sm.GetNodeState("", "$117", "", "agy")
	if st.State != state.StateWaitingInput || st.Detail != "Approve?" {
		t.Fatalf("expected waiting_input with detail 'Approve?', got %+v", st)
	}

	// Verify resize & stdin reached fake PTY
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		fake.mu.Lock()
		wLen := len(fake.written)
		rLen := len(fake.resizes)
		fake.mu.Unlock()
		if wLen >= 3 && rLen >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	fake.mu.Lock()
	if string(fake.written) != "ls\r" {
		t.Fatalf("pty stdin = %q, want %q", string(fake.written), "ls\r")
	}
	if len(fake.resizes) < 2 || fake.resizes[1] != [2]uint16{140, 45} {
		t.Fatalf("pty resizes = %v", fake.resizes)
	}
	fake.mu.Unlock()

	// Simulate tmux attach exit -> expect {"type":"closed","reason":"session_ended"}
	// and a tree_updated SSE broadcast with reason "session_ended".
	_, subCh, subCancel := sm.Subscribe()
	defer subCancel()

	close(fake.readCh)
	mt3, t3, err := client.Read(ctx)
	if err != nil || mt3 != websocket.MessageText {
		t.Fatalf("expected closed text frame, got mt=%v data=%q err=%v", mt3, string(t3), err)
	}
	var closedMsg map[string]any
	if err := json.Unmarshal(t3, &closedMsg); err != nil || closedMsg["type"] != "closed" || closedMsg["reason"] != "session_ended" {
		t.Fatalf("unexpected closed msg: %s", string(t3))
	}
	_ = client.Close(websocket.StatusNormalClosure, "done")

	if err := <-bridgeErr; err != nil {
		t.Fatalf("BridgeWebSocket returned error: %v", err)
	}

	select {
	case evt := <-subCh:
		p, ok := evt.Data.(state.TreeUpdatedPayload)
		if evt.Event != "tree_updated" || !ok || p.Reason != "session_ended" {
			t.Fatalf("unexpected SSE event on session end: %+v", evt)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected tree_updated SSE event on PTY session exit")
	}
}

func TestBridgeWebSocket_ClientDisconnectDoesNotBroadcastSessionEnded(t *testing.T) {
	fake := newFakePTYSession()
	mgr := NewManagerWithStarter(func(_ context.Context, _ string, _, _ uint16) (Session, error) {
		return fake, nil
	})

	sm := state.NewMachine(nil)
	_, subCh, subCancel := sm.Subscribe()
	defer subCancel()

	bridgeErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Errorf("accept ws: %v", err)
			return
		}
		bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$118", 80, 24, sm)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + srv.URL[len("http"):]
	client, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	// Normal client disconnect (e.g. switching sessions or closing tab)
	_ = client.Close(websocket.StatusNormalClosure, "client_leave")

	if err := <-bridgeErr; err != nil {
		t.Fatalf("BridgeWebSocket returned error: %v", err)
	}

	select {
	case evt := <-subCh:
		t.Fatalf("client disconnect unexpectedly emitted SSE event: %+v", evt)
	default:
	}
}

// Opening a terminal makes tmux repaint the whole screen (and later its status line) to the new
// client. Those bytes are not agent activity: they must not turn an idle, hook-less Claude
// session into working (which then ended as done + unread once the user switched away).
func TestBridgeWebSocket_AttachRepaintIsNotAgentActivity(t *testing.T) {
	fake := newFakePTYSession()
	mgr := NewManagerWithStarter(func(_ context.Context, _ string, _, _ uint16) (Session, error) {
		return fake, nil
	})

	sm := state.NewMachine(nil)
	sm.SyncLiveSessions([]state.LiveSessionInfo{{
		NodeKey:       "tmux:$119:1700000000",
		TmuxSessionID: "$119",
		TmuxCreatedAt: 1700000000,
		AgentPaneID:   "%119",
		AgentType:     "claude",
	}})
	_, subCh, subCancel := sm.Subscribe()
	defer subCancel()

	bridgeErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Errorf("accept ws: %v", err)
			return
		}
		bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$119", 162, 47, sm)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}

	repaint := "\x1b[H\x1b[2J" + strings.Repeat("\u2500", 80) + "\r\n\u276f Try \"write a test for projection.go\"\r\n" +
		strings.Repeat("\u2500", 80) + "\r\n  Opus ~/projects/agentmux (main*) ctx:0/1000k cost:$0.00\r\n" +
		"\x1b[47;1H\x1b[42m[agentmux-4] 0:rec*                                  \"host\" 12:34 13-Dec-26\x1b[0m"
	fake.readCh <- []byte(repaint)
	if mt, data, err := client.Read(ctx); err != nil || mt != websocket.MessageBinary || string(data) != repaint {
		t.Fatalf("unexpected repaint frame: mt=%v err=%v", mt, err)
	}

	// The user switches to another terminal. Once the bridge returns, the PTY pump has finished
	// handling every chunk it read.
	_ = client.Close(websocket.StatusNormalClosure, "client_leave")
	if err := <-bridgeErr; err != nil {
		t.Fatalf("BridgeWebSocket returned error: %v", err)
	}

	select {
	case evt := <-subCh:
		t.Fatalf("attach repaint emitted a state event: %+v", evt)
	default:
	}
	if st := sm.GetNodeState("tmux:$119:1700000000", "$119", "", "claude"); st.State != state.StateIdle || st.UnreadDone {
		t.Fatalf("attach repaint changed state to %+v, want idle and read", st)
	}
}

func TestOSCScanner_OversizedOSCDiscardBELAndST(t *testing.T) {
	t.Run("oversized OSC terminated by BEL emits no bell and recovers cleanly", func(t *testing.T) {
		scanner := NewOSCScanner()
		oversized := "\x1b]52;c;" + strings.Repeat("A", maxOSCBufferBytes+4096) + "\x07"
		stream := []byte(oversized + "\x1b]9;Real alert\x07" + "after\x07")

		got := scanner.Feed(stream)
		want := []Signal{
			{Type: "osc", Code: 9, Body: "Real alert"},
			{Type: "bell"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("oversized BEL signals = %#v, want %#v", got, want)
		}
	})

	t.Run("oversized OSC terminated by split ST emits no signal and recovers cleanly", func(t *testing.T) {
		scanner := NewOSCScanner()
		part1 := []byte("\x1b]52;c;" + strings.Repeat("B", maxOSCBufferBytes+2048) + "\x1b")
		part2 := []byte("\\normal\x1b]9;After ST\x1b\\")

		var got []Signal
		got = append(got, scanner.Feed(part1)...)
		got = append(got, scanner.Feed(part2)...)
		want := []Signal{
			{Type: "osc", Code: 9, Body: "After ST"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("oversized split ST signals = %#v, want %#v", got, want)
		}
	})

	t.Run("oversized OSC 9 byte-by-byte emits no bell and recovers on BEL, ST, CAN, and new OSC", func(t *testing.T) {
		scanner := NewOSCScanner()
		stream := []byte(
			"\x1b]9;" + strings.Repeat("X", maxOSCBufferBytes+256) + "\x07" +
				"\x1b]9;" + strings.Repeat("Y", maxOSCBufferBytes+256) + "\x1b\\" +
				"\x1b]52;c;" + strings.Repeat("Z", maxOSCBufferBytes+256) + "\x18" +
				"\x1b]52;c;" + strings.Repeat("W", maxOSCBufferBytes+256) + "\x1b]9;Fresh\x07",
		)
		var got []Signal
		for i := 0; i < len(stream); i++ {
			got = append(got, scanner.Feed(stream[i:i+1])...)
		}
		want := []Signal{
			{Type: "osc", Code: 9, Body: "Fresh"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("byte-by-byte oversized signals = %#v, want %#v", got, want)
		}
	})
}

func TestOSCScanner_FiltersOSC9ProgressAndCWD(t *testing.T) {
	scanner := NewOSCScanner()

	input := []byte(
		"\x1b]9;4\x07" +
			"\x1b]9;4;0\x07" +
			"\x1b]9;4;1;42\x07" +
			"\x1b]9;4;2;100\x1b\\" +
			"\x1b]9;4;3;0\x07" +
			"\x1b]9;9\x07" +
			"\x1b]9;9;/home/dev/project\x07" +
			"\x1b]9;9;\"C:\\Users\\dev\\repo\"\x1b\\" +
			"\x1b]9;Task done\x07" +
			"\x1b]9;4 tasks done\x07" +
			"\x1b]9;9 files modified\x1b\\",
	)

	got := scanner.Feed(input)
	want := []Signal{
		{Type: "osc", Code: 9, Body: "Task done"},
		{Type: "osc", Code: 9, Body: "4 tasks done"},
		{Type: "osc", Code: 9, Body: "9 files modified"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("OSC 9 filter signals = %#v, want %#v", got, want)
	}
}

func TestBridgeWebSocket_M02_HookedSessionIgnoresOSC9SubcommandsAndOversizedOSC(t *testing.T) {
	fake := newFakePTYSession()
	mgr := NewManagerWithStarter(func(_ context.Context, _ string, _, _ uint16) (Session, error) {
		return fake, nil
	})

	sm := state.NewMachine(nil)
	sm.SyncLiveSessions([]state.LiveSessionInfo{{
		NodeKey:       "av:antigravity-cli:m02",
		TmuxSessionID: "$130",
		TmuxCreatedAt: 1700000130,
		AVSessionID:   "antigravity-cli:m02",
		AgentType:     "agy",
	}})
	// Enable Layer 1 hooks (hasHooks=true) and put session into working state.
	if err := sm.HandleHook(context.Background(), &provider.HookSignal{
		AgentType:   "agy",
		AVSessionID: "antigravity-cli:m02",
		EventName:   "pre_invocation",
	}); err != nil {
		t.Fatal(err)
	}
	_, stateCh, stateCancel := sm.Subscribe()
	defer stateCancel()

	bridgeErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Errorf("accept ws: %v", err)
			return
		}
		bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$130", 100, 30, sm)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer client.CloseNow()

	// Emit ConEmu/WT progress bar, CWD report, and oversized OSC 52 clipboard payloads
	// in chunks < 32 KiB (matching fakePTYSession.Read's single-chunk copy behavior).
	noiseChunks := [][]byte{
		[]byte("\x1b]9;4;1;50\x07\x1b]9;9;/home/dev/agentmux\x1b\\"),
		[]byte("\x1b]52;c;" + strings.Repeat("a", maxOSCBufferBytes+1024) + "\x07"),
		[]byte("\x1b]52;c;" + strings.Repeat("b", maxOSCBufferBytes+1024) + "\x1b\\"),
	}
	realChunk := []byte("\x1b]9;Need approval\x07")

	wantBinary := len(realChunk)
	for _, c := range noiseChunks {
		wantBinary += len(c)
		fake.readCh <- c
	}
	fake.readCh <- realChunk

	var gotTextMsgs []string
	var binaryRead int
	for len(gotTextMsgs) == 0 || binaryRead < wantBinary {
		mt, data, err := client.Read(ctx)
		if err != nil {
			t.Fatalf("read ws: %v", err)
		}
		if mt == websocket.MessageBinary {
			binaryRead += len(data)
			continue
		}
		gotTextMsgs = append(gotTextMsgs, string(data))
	}

	if len(gotTextMsgs) != 1 {
		t.Fatalf("expected exactly 1 osc text frame, got %d: %v", len(gotTextMsgs), gotTextMsgs)
	}
	var oscMsg struct {
		Type string `json:"type"`
		Code int    `json:"code"`
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(gotTextMsgs[0]), &oscMsg); err != nil {
		t.Fatalf("unmarshal osc frame: %v", err)
	}
	if oscMsg.Type != "osc" || oscMsg.Code != 9 || oscMsg.Body != "Need approval" {
		t.Fatalf("unexpected osc frame: %+v", oscMsg)
	}

	waitForStateChanged(t, ctx, stateCh, "$130", state.StateWaitingInput)
	st := sm.GetNodeState("av:antigravity-cli:m02", "$130", "antigravity-cli:m02", "agy")
	if st.State != state.StateWaitingInput || st.Detail != "Need approval" {
		t.Fatalf("expected waiting_input with real OSC detail, got %+v", st)
	}

	_ = client.Close(websocket.StatusNormalClosure, "done")
	if err := <-bridgeErr; err != nil {
		t.Fatalf("BridgeWebSocket error: %v", err)
	}
}
