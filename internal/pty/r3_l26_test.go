package pty

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// R3-L-26: the PTY -> WebSocket pump sends its read buffer without copying it. Every
// frame must still arrive exactly as read, even when the next read overwrites the
// buffer at once (output bursts of different sizes, an OSC split across reads).
func TestR3L26_PumpReusesReadBufferWithoutCorruptingFrames(t *testing.T) {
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
		bridgeErr <- mgr.BridgeWebSocket(r.Context(), conn, "$126", 120, 40, nil)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):], nil)
	if err != nil {
		t.Fatalf("dial ws: %v", err)
	}
	defer client.CloseNow()

	var want [][]byte
	for i := 0; i < 200; i++ {
		size := 1 + (i*977)%(20*1024) // sizes from 1 B to 20 KiB, longer before shorter
		chunk := bytes.Repeat([]byte{byte('a' + i%26)}, size)
		copy(chunk, fmt.Sprintf("#%03d|", i))
		want = append(want, chunk)
	}
	go func() {
		for _, c := range want {
			fake.readCh <- c
		}
	}()

	var got []byte
	var wantAll []byte
	for _, c := range want {
		wantAll = append(wantAll, c...)
	}
	for len(got) < len(wantAll) {
		mt, data, err := client.Read(ctx)
		if err != nil {
			t.Fatalf("read after %d of %d bytes: %v", len(got), len(wantAll), err)
		}
		if mt == websocket.MessageBinary {
			got = append(got, data...)
		}
	}
	if !bytes.Equal(got, wantAll) {
		for i := range got {
			if got[i] != wantAll[i] {
				t.Fatalf("stream differs at byte %d of %d: got %q, want %q", i, len(wantAll), got[i:min(i+16, len(got))], wantAll[i:min(i+16, len(wantAll))])
			}
		}
		t.Fatalf("stream length %d, want %d", len(got), len(wantAll))
	}

	_ = client.Close(websocket.StatusNormalClosure, "done")
	if err := <-bridgeErr; err != nil {
		t.Fatalf("BridgeWebSocket error: %v", err)
	}
}
