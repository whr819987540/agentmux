package state

import (
	"bytes"
	"sync/atomic"
	"testing"
)

// countingPayload counts how often it is encoded.
type countingPayload struct{ n *atomic.Int32 }

func (p countingPayload) MarshalJSON() ([]byte, error) {
	p.n.Add(1)
	return []byte(`{"x":1}`), nil
}

// R3-L-26: every SSE stream used to json.Marshal each event for itself. Broadcast now
// encodes it once for all subscribers.
func TestR3L26_BroadcastEncodesOnceForAllSubscribers(t *testing.T) {
	m := NewMachine(nil)
	const subs = 4
	var chans []<-chan SSEEvent
	for i := 0; i < subs; i++ {
		_, ch, cancel := m.Subscribe()
		defer cancel()
		chans = append(chans, ch)
	}
	var n atomic.Int32
	m.Broadcast(SSEEvent{Event: "tree_updated", Data: countingPayload{&n}})
	for _, ch := range chans {
		evt := <-ch
		b, err := evt.EncodedData()
		if err != nil || !bytes.Equal(b, []byte(`{"x":1}`)) {
			t.Fatalf("EncodedData = %q, %v", b, err)
		}
	}
	if got := n.Load(); got != 1 {
		t.Fatalf("event encoded %d times for %d subscribers, want once", got, subs)
	}

	// An event that did not come through Broadcast is encoded on demand.
	b, err := SSEEvent{Data: countingPayload{&n}}.EncodedData()
	if err != nil || string(b) != `{"x":1}` || n.Load() != 2 {
		t.Fatalf("direct EncodedData = %q, %v (encodes %d)", b, err, n.Load())
	}
}
