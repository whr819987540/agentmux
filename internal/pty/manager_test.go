package pty

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/whr-pc/agentmux/internal/state"
)

func TestBuildAttachArgs_SharedAndDetach(t *testing.T) {
	shared := BuildAttachArgs("", "$12", false)
	wantShared := []string{"-u", "attach-session", "-t", "$12"}
	if !reflect.DeepEqual(shared, wantShared) {
		t.Fatalf("shared args = %v, want %v", shared, wantShared)
	}

	sharedSock := BuildAttachArgs("custom", "$12", false)
	wantSharedSock := []string{"-u", "-L", "custom", "attach-session", "-t", "$12"}
	if !reflect.DeepEqual(sharedSock, wantSharedSock) {
		t.Fatalf("shared socket args = %v, want %v", sharedSock, wantSharedSock)
	}

	detach := BuildAttachArgs("", "$12", true)
	wantDetach := []string{"-u", "attach-session", "-d", "-t", "$12"}
	if !reflect.DeepEqual(detach, wantDetach) {
		t.Fatalf("detach args = %v, want %v", detach, wantDetach)
	}
}

func TestBuildHasSessionArgs(t *testing.T) {
	got := BuildHasSessionArgs("", "$12")
	want := []string{"-u", "has-session", "-t", "$12"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("has-session args = %v, want %v", got, want)
	}

	gotSock := BuildHasSessionArgs("custom", "$12")
	wantSock := []string{"-u", "-L", "custom", "has-session", "-t", "$12"}
	if !reflect.DeepEqual(gotSock, wantSock) {
		t.Fatalf("has-session socket args = %v, want %v", gotSock, wantSock)
	}
}

func TestBridgeWebSocket_LargeFrameAccepted(t *testing.T) {
	fake := newFakePTYSession()
	mgr := NewManagerWithStarter(func(_ context.Context, _ string, _, _ uint16) (Session, error) {
		return fake, nil
	})

	bridgeErr := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			t.Errorf("accept ws: %v", err)
			return
		}
		bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$120", 120, 40, nil)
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

	// Build a >64 KiB UTF-8 payload (well above coder/websocket's 32 KiB default read limit).
	largePayload := []byte("\x1b[200~" + strings.Repeat("大段粘贴内容-🚀-line\n", 2600) + "\x1b[201~")
	if len(largePayload) <= 64*1024 {
		t.Fatalf("test payload too small: %d bytes", len(largePayload))
	}

	if err := client.Write(ctx, websocket.MessageBinary, largePayload); err != nil {
		t.Fatalf("write large binary frame: %v", err)
	}

	// Send a follow-up ping to confirm the connection stayed healthy (no 1009 close).
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("write ping after large frame: %v", err)
	}
	mt, pongBytes, err := client.Read(ctx)
	if err != nil || mt != websocket.MessageText {
		t.Fatalf("expected pong after large frame, got mt=%v data=%q err=%v", mt, string(pongBytes), err)
	}
	var pong map[string]any
	if err := json.Unmarshal(pongBytes, &pong); err != nil || pong["type"] != "pong" {
		t.Fatalf("unexpected pong payload: %s", string(pongBytes))
	}

	fake.mu.Lock()
	gotWritten := append([]byte(nil), fake.written...)
	fake.mu.Unlock()
	if !bytes.Equal(gotWritten, largePayload) {
		t.Fatalf("forwarded payload mismatch: got %d bytes, want %d bytes", len(gotWritten), len(largePayload))
	}

	_ = client.Close(websocket.StatusNormalClosure, "done")
	if err := <-bridgeErr; err != nil {
		t.Fatalf("BridgeWebSocket error: %v", err)
	}
}

func TestBridgeWebSocket_DetachedVsSessionEnded(t *testing.T) {
	t.Run("alive tmux session emits detached without session_ended broadcast", func(t *testing.T) {
		fake := newFakePTYSession()
		mgr := NewManagerWithStarter(func(_ context.Context, _ string, _, _ uint16) (Session, error) {
			return fake, nil
		})

		var checkedTmuxID atomic.Value
		var hadDeadline atomic.Bool
		mgr.SetSessionAliveChecker(func(ctx context.Context, tmuxID string) bool {
			checkedTmuxID.Store(tmuxID)
			_, ok := ctx.Deadline()
			hadDeadline.Store(ok && ctx.Err() == nil)
			return true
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
			bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$121", 100, 30, sm)
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		client, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		defer client.CloseNow()

		// Simulate external `tmux attach -d` kicking this attach process while tmux session $121 lives on.
		close(fake.readCh)

		mt, data, err := client.Read(ctx)
		if err != nil || mt != websocket.MessageText {
			t.Fatalf("expected closed text frame, got mt=%v data=%q err=%v", mt, string(data), err)
		}
		var closedMsg map[string]any
		if err := json.Unmarshal(data, &closedMsg); err != nil {
			t.Fatalf("unmarshal closed msg: %v", err)
		}
		if closedMsg["type"] != "closed" || closedMsg["reason"] != "detached" {
			t.Fatalf("closed msg = %v, want type=closed reason=detached", closedMsg)
		}
		_ = client.Close(websocket.StatusNormalClosure, "ack")

		if err := <-bridgeErr; err != nil {
			t.Fatalf("BridgeWebSocket returned error: %v", err)
		}

		if gotID, _ := checkedTmuxID.Load().(string); gotID != "$121" {
			t.Fatalf("sessionAlive checked tmuxID = %q, want $121", gotID)
		}
		if !hadDeadline.Load() {
			t.Fatalf("expected sessionAlive checker to receive a live bounded-timeout context")
		}

		select {
		case evt := <-subCh:
			t.Fatalf("detached client unexpectedly broadcast SSE event: %+v", evt)
		case <-time.After(100 * time.Millisecond):
		}
	})

	t.Run("gone tmux session emits session_ended and broadcasts tree_updated", func(t *testing.T) {
		fake := newFakePTYSession()
		mgr := NewManagerWithStarter(func(_ context.Context, _ string, _, _ uint16) (Session, error) {
			return fake, nil
		})
		mgr.SetSessionAliveChecker(func(_ context.Context, _ string) bool {
			return false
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
			bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$122", 100, 30, sm)
		}))
		defer srv.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		client, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
		if err != nil {
			t.Fatalf("dial ws: %v", err)
		}
		defer client.CloseNow()

		close(fake.readCh)

		mt, data, err := client.Read(ctx)
		if err != nil || mt != websocket.MessageText {
			t.Fatalf("expected closed text frame, got mt=%v data=%q err=%v", mt, string(data), err)
		}
		var closedMsg map[string]any
		if err := json.Unmarshal(data, &closedMsg); err != nil {
			t.Fatalf("unmarshal closed msg: %v", err)
		}
		if closedMsg["type"] != "closed" || closedMsg["reason"] != "session_ended" {
			t.Fatalf("closed msg = %v, want type=closed reason=session_ended", closedMsg)
		}
		_ = client.Close(websocket.StatusNormalClosure, "ack")

		if err := <-bridgeErr; err != nil {
			t.Fatalf("BridgeWebSocket returned error: %v", err)
		}

		select {
		case evt := <-subCh:
			p, ok := evt.Data.(state.TreeUpdatedPayload)
			if evt.Event != "tree_updated" || !ok || p.Reason != "session_ended" {
				t.Fatalf("unexpected SSE event: %+v", evt)
			}
		case <-time.After(time.Second):
			t.Fatalf("expected tree_updated SSE event with reason session_ended")
		}
	})
}
