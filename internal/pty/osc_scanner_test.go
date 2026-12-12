package pty

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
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
	// Transition to working so HandleBellOrOSC can transition to waiting_input
	_ = sm.HandleHook(context.Background(), nil)
	sm.HandlePTYOutput("$117", []byte("hi"))
	// Simulate working via PollTick / direct state: set via Hook
	// Wait: SyncLiveSessions created record in idle, and AGY idle IS eligible for HandleBellOrOSC!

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
