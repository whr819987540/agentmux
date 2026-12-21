package agentsview

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAV knows a fixed set of session IDs and records the IDs of every request.
type fakeAV struct {
	mu       sync.Mutex
	known    map[string]bool
	requests [][]string
}

func (f *fakeAV) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	f.requests = append(f.requests, ids)
	var out []Session
	for _, id := range ids {
		if f.known[id] {
			out = append(out, Session{ID: id, Agent: "claude"})
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"sessions": out})
}

func (f *fakeAV) take() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.requests
	f.requests = nil
	return r
}

func newFakeAVClient(t *testing.T, known ...string) (*HTTPClient, *fakeAV, *time.Time) {
	t.Helper()
	f := &fakeAV{known: map[string]bool{}}
	for _, id := range known {
		f.known[id] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	c := NewClient(srv.URL, "")
	c.nowFn = func() time.Time { return now }
	return c, f, &now
}

// R3-M-25: the poller asks for every live session's ID every 2 s. One ID AgentsView
// does not know (a session it has not ingested) used to be requested again on every
// poll, doubling the request rate; the 5 s TTL refetched the rest 12 times a minute.
func TestR3M25_UnknownIDIsNotRequestedOnEveryPoll(t *testing.T) {
	var ids, known []string
	for i := 0; i < 40; i++ {
		known = append(known, fmt.Sprintf("claude:%02d", i))
	}
	ids = append(append(ids, known...), "claude:unknown")
	c, f, now := newFakeAVClient(t, known...)

	ctx := context.Background()
	const polls = 30 // one minute
	for i := 0; i < polls; i++ {
		got, err := c.GetSessionsByIDs(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(known) {
			t.Fatalf("poll %d returned %d sessions, want %d", i, len(got), len(known))
		}
		*now = now.Add(2 * time.Second)
	}
	reqs := f.take()
	unknownAsked := 0
	for _, r := range reqs {
		if slices.Contains(r, "claude:unknown") {
			unknownAsked++
		}
	}
	t.Logf("%d polls in 60 s: %d AgentsView requests, the unknown ID in %d of them", polls, len(reqs), unknownAsked)
	// 15 s TTL: the whole set is refreshed 4 times a minute, in 2 requests each
	// (41 IDs, 25 per request), the unknown ID riding along.
	if len(reqs) > 8 {
		t.Fatalf("%d requests in a minute, want <= 8", len(reqs))
	}
	if unknownAsked > 4 {
		t.Fatalf("unknown ID requested %d times in a minute, want <= 4", unknownAsked)
	}
}

// R3-M-25: an ID AgentsView did not know is asked again once its entry expires, and at
// once after InvalidateCache (refresh=1, AgentMux's own writes).
func TestR3M25_UnknownIDIsAskedAgainLater(t *testing.T) {
	c, f, now := newFakeAVClient(t)
	ctx := context.Background()
	if got, _ := c.GetSessionsByIDs(ctx, []string{"claude:new"}); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
	f.mu.Lock()
	f.known["claude:new"] = true // AgentsView ingests the session
	f.mu.Unlock()

	*now = now.Add(5 * time.Second)
	if got, _ := c.GetSessionsByIDs(ctx, []string{"claude:new"}); len(got) != 0 {
		t.Fatalf("within the TTL: got %+v, want the cached miss", got)
	}
	*now = now.Add(defaultCacheTTL)
	if got, _ := c.GetSessionsByIDs(ctx, []string{"claude:new"}); len(got) != 1 {
		t.Fatalf("after the TTL: got %+v, want the session", got)
	}

	if got, _ := c.GetSessionsByIDs(ctx, []string{"claude:other"}); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
	f.mu.Lock()
	f.known["claude:other"] = true
	f.mu.Unlock()
	c.InvalidateCache()
	if got, _ := c.GetSessionsByIDs(ctx, []string{"claude:other"}); len(got) != 1 {
		t.Fatalf("after InvalidateCache: got %+v", got)
	}
}

// R3-M-25: an ID that first shows up between two refreshes is fetched together with
// the entries about to expire, so the set stays on one refresh cycle.
func TestR3M25_EntriesAboutToExpireRideAlong(t *testing.T) {
	c, f, now := newFakeAVClient(t, "a", "b", "c")
	ctx := context.Background()
	_, _ = c.GetSessionsByIDs(ctx, []string{"a", "b"})
	*now = now.Add(defaultCacheTTL - 3*time.Second)
	_, _ = c.GetSessionsByIDs(ctx, []string{"a", "b", "c"})
	reqs := f.take()
	if len(reqs) != 2 || !slices.Equal(reqs[1], []string{"c", "a", "b"}) {
		t.Fatalf("requests = %v, want [a b] then [c a b]", reqs)
	}
	// All three now expire together: one request, not two.
	*now = now.Add(defaultCacheTTL)
	_, _ = c.GetSessionsByIDs(ctx, []string{"a", "b", "c"})
	if reqs := f.take(); len(reqs) != 1 {
		t.Fatalf("requests after the next expiry = %v, want one", reqs)
	}
}

// R3-L-24: a continuation write forgets only what it changes; every other cached
// session stays.
func TestR3L24_ContinuationWriteInvalidatesOnlyItsSessions(t *testing.T) {
	c, f, _ := newFakeAVClient(t, "x", "y", "z")
	ctx := context.Background()
	_, _ = c.GetSessionsByIDs(ctx, []string{"x", "y", "z"})
	f.take()
	if err := c.PutContinuation(ctx, "x", "y"); err != nil {
		t.Fatal(err)
	}
	_, _ = c.GetSessionsByIDs(ctx, []string{"x", "y", "z"})
	if reqs := f.take(); len(reqs) != 1 || !slices.Equal(reqs[0], []string{"x", "y"}) {
		t.Fatalf("requests after PutContinuation = %v, want one for [x y]", reqs)
	}
	if err := c.DeleteContinuation(ctx, "z"); err != nil {
		t.Fatal(err)
	}
	_, _ = c.GetSessionsByIDs(ctx, []string{"x", "y", "z"})
	if reqs := f.take(); len(reqs) != 1 || !slices.Equal(reqs[0], []string{"z"}) {
		t.Fatalf("requests after DeleteContinuation = %v, want one for [z]", reqs)
	}
}

func TestHTTPClient_InvalidateUnknownClearsOnlySpecifiedNegativeEntries(t *testing.T) {
	c, f, _ := newFakeAVClient(t, "known")
	ctx := context.Background()

	// Populate positive cache for "known" and negative cache for "fresh" and "still-missing".
	if got, err := c.GetSessionsByIDs(ctx, []string{"known", "fresh", "still-missing"}); err != nil || len(got) != 1 {
		t.Fatalf("initial fetch = (%+v, %v), want 1 known session", got, err)
	}
	f.take()

	// AgentsView ingests "fresh".
	f.mu.Lock()
	f.known["fresh"] = true
	f.mu.Unlock()

	// Still hidden by unknownCache until invalidated.
	if got, err := c.GetSessionsByIDs(ctx, []string{"fresh"}); err != nil || len(got) != 0 {
		t.Fatalf("before InvalidateUnknown: got (%+v, %v), want cached miss", got, err)
	}

	c.InvalidateUnknown([]string{"fresh"})

	// "fresh" is re-fetched immediately; "known" stays positively cached and "still-missing" stays negatively cached.
	got, err := c.GetSessionsByIDs(ctx, []string{"known", "fresh", "still-missing"})
	if err != nil || len(got) != 2 {
		t.Fatalf("after InvalidateUnknown: got (%+v, %v), want 2 sessions", got, err)
	}
	if reqs := f.take(); len(reqs) != 1 || !slices.Equal(reqs[0], []string{"fresh"}) {
		t.Fatalf("requests after InvalidateUnknown = %v, want only [fresh]", reqs)
	}
}
