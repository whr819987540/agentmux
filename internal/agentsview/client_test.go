package agentsview

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGetSessionsByIDsChunkingAndAuth(t *testing.T) {
	var requests []string
	var maxChunkLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		requests = append(requests, r.URL.RawQuery)
		wantLimit := strconv.Itoa(sessionsBatchLimit)
		if r.URL.Query().Get("limit") != wantLimit || r.URL.Query().Get("include_children") != "true" {
			t.Errorf("missing limit=%s or include_children=true in %q", wantLimit, r.URL.RawQuery)
		}
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
		if len(ids) > maxChunkLen {
			maxChunkLen = len(ids)
		}
		var out []Session
		for _, id := range ids {
			out = append(out, Session{ID: id, Agent: "antigravity-cli", DisplayName: "title-" + id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": out})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-token")
	client.SetCacheTTL(0)

	var ids []string
	for i := 0; i < 150; i++ {
		ids = append(ids, fmt.Sprintf("antigravity-cli:%03d", i))
	}

	sessions, err := client.GetSessionsByIDs(context.Background(), ids)
	if err != nil {
		t.Fatalf("GetSessionsByIDs error = %v", err)
	}
	if len(sessions) != 150 {
		t.Fatalf("len(sessions) = %d, want 150", len(sessions))
	}
	wantReqs := (len(ids) + sessionsBatchChunkSize - 1) / sessionsBatchChunkSize
	if len(requests) != wantReqs {
		t.Fatalf("expected %d chunked requests for %d IDs (chunkSize=%d), got %d", wantReqs, len(ids), sessionsBatchChunkSize, len(requests))
	}
	if maxChunkLen > sessionsBatchChunkSize {
		t.Fatalf("max chunk size = %d, want <= %d", maxChunkLen, sessionsBatchChunkSize)
	}
}

func TestContinuationsPutDeleteAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/session-continuations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"continuations": []Continuation{
					{SessionID: "antigravity-cli:c1", PreviousSessionID: "antigravity-cli:p1"},
				},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/sessions/antigravity-cli:ok/continuation":
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/sessions/antigravity-cli:missing/continuation":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"session not found"}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/sessions/antigravity-cli:cycle/continuation":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"cycle detected"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/sessions/antigravity-cli:ok/continuation":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/antigravity-cli:p1":
			_ = json.NewEncoder(w).Encode(Session{ID: "antigravity-cli:p1", DisplayName: "Parent"})
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	client := NewClient(srv.URL, "tok")
	client.SetCacheTTL(0)

	conts, err := client.GetContinuations(ctx)
	if err != nil || len(conts) != 1 || conts[0].PreviousSessionID != "antigravity-cli:p1" {
		t.Fatalf("GetContinuations = (%+v, %v)", conts, err)
	}

	sess, err := client.GetSession(ctx, "antigravity-cli:p1")
	if err != nil || sess.DisplayName != "Parent" {
		t.Fatalf("GetSession = (%+v, %v)", sess, err)
	}

	if err := client.PutContinuation(ctx, "antigravity-cli:ok", "antigravity-cli:p1"); err != nil {
		t.Fatalf("PutContinuation ok error = %v", err)
	}

	err = client.PutContinuation(ctx, "antigravity-cli:missing", "antigravity-cli:p1")
	if !IsNotFound(err) {
		t.Errorf("expected IsNotFound, got %v", err)
	}

	err = client.PutContinuation(ctx, "antigravity-cli:cycle", "antigravity-cli:p1")
	if !IsBadRequest(err) {
		t.Errorf("expected IsBadRequest, got %v", err)
	}

	if err := client.DeleteContinuation(ctx, "antigravity-cli:ok"); err != nil {
		t.Fatalf("DeleteContinuation error = %v", err)
	}
}

func TestGetSessionsByIDsEvictsExpiredCacheEntries(t *testing.T) {
	var failRequests atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if failRequests.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
		var out []Session
		for _, id := range ids {
			if id == "" {
				continue
			}
			out = append(out, Session{ID: id, Agent: "antigravity-cli", DisplayName: "title-" + id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": out})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	client := NewClient(srv.URL, "tok")
	client.SetCacheTTL(5 * time.Second)
	client.nowFn = func() time.Time { return now }

	// 1. Populate cache with s1 and s2 at t=0.
	got, err := client.GetSessionsByIDs(context.Background(), []string{"s1", "s2"})
	if err != nil || len(got) != 2 {
		t.Fatalf("initial fetch got (%d, %v), want (2, nil)", len(got), err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 HTTP request, got %d", hits.Load())
	}

	// 2. Cache hit at t=3s makes zero additional HTTP requests.
	now = now.Add(3 * time.Second)
	got, err = client.GetSessionsByIDs(context.Background(), []string{"s1"})
	if err != nil || len(got) != 1 || got[0].ID != "s1" {
		t.Fatalf("cached fetch got (%+v, %v)", got, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected cache hit without HTTP call, got %d requests", hits.Load())
	}

	// 3. After TTL expires (t=6s), reading an expired key evicts expired entries on read
	//    even if the backend request fails.
	now = now.Add(3 * time.Second)
	failRequests.Store(true)
	if _, err := client.GetSessionsByIDs(context.Background(), []string{"s1"}); err == nil {
		t.Fatalf("expected backend 500 error")
	}
	client.mu.RLock()
	cacheLenAfterReadEvict := len(client.sessionsCache)
	client.mu.RUnlock()
	if cacheLenAfterReadEvict != 0 {
		t.Fatalf("expected expired entries to be evicted on read, cache len = %d", cacheLenAfterReadEvict)
	}

	// 4. Populate stale-1 and stale-2, expire them, then query an unrelated fresh ID;
	//    writing the new entry sweeps expired stale entries.
	failRequests.Store(false)
	now = now.Add(4 * time.Second)
	if _, err := client.GetSessionsByIDs(context.Background(), []string{"stale-1", "stale-2"}); err != nil {
		t.Fatalf("populate stale entries: %v", err)
	}
	client.mu.RLock()
	if len(client.sessionsCache) != 2 {
		client.mu.RUnlock()
		t.Fatalf("expected 2 cached stale entries, got %d", len(client.sessionsCache))
	}
	client.mu.RUnlock()

	now = now.Add(6 * time.Second)
	got, err = client.GetSessionsByIDs(context.Background(), []string{"fresh-1"})
	if err != nil || len(got) != 1 || got[0].ID != "fresh-1" {
		t.Fatalf("fresh fetch got (%+v, %v)", got, err)
	}

	client.mu.RLock()
	defer client.mu.RUnlock()
	if len(client.sessionsCache) != 1 {
		t.Fatalf("expected only fresh-1 in sessionsCache after sweep, got %d entries: %+v", len(client.sessionsCache), client.sessionsCache)
	}
	if _, ok := client.sessionsCache["fresh-1"]; !ok {
		t.Fatalf("expected fresh-1 in sessionsCache")
	}
}

func TestGetSessionsByIDsMultiChunkWithChildrenNoTruncation(t *testing.T) {
	var reqCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount++
		q := r.URL.Query()
		if q.Get("include_children") != "true" {
			t.Errorf("expected include_children=true, got %q", q.Get("include_children"))
		}
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil || limit < sessionsBatchChunkSize*4 {
			t.Errorf("unexpected limit=%q (want >= %d)", q.Get("limit"), sessionsBatchChunkSize*4)
		}
		ids := strings.Split(q.Get("ids"), ",")
		if len(ids) > sessionsBatchChunkSize {
			t.Errorf("chunk size %d exceeds %d", len(ids), sessionsBatchChunkSize)
		}

		// Simulate each requested parent returning itself plus 3 child sessions,
		// enforcing the server-side limit cap to prove no silent truncation occurs.
		var out []Session
		for _, id := range ids {
			if id == "" {
				continue
			}
			out = append(out, Session{ID: id, Agent: "antigravity-cli"})
			for c := 1; c <= 3; c++ {
				out = append(out, Session{
					ID:              fmt.Sprintf("%s-child-%d", id, c),
					ParentSessionID: id,
					Agent:           "antigravity-cli",
				})
			}
		}
		if len(out) > limit {
			out = out[:limit]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": out})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	client.SetCacheTTL(0)

	// 60 parent IDs -> 3 chunks (25 + 25 + 10); each parent has 3 children => 240 total sessions.
	var parentIDs []string
	for i := 0; i < 60; i++ {
		parentIDs = append(parentIDs, fmt.Sprintf("antigravity-cli:p-%02d", i))
	}
	// Also request a child ID that was already returned with chunk 1 to verify deduplication.
	parentIDs = append(parentIDs, "antigravity-cli:p-00-child-1")

	got, err := client.GetSessionsByIDs(context.Background(), parentIDs)
	if err != nil {
		t.Fatalf("GetSessionsByIDs error = %v", err)
	}
	if reqCount != 3 {
		t.Fatalf("expected 3 chunked requests for 61 IDs, got %d", reqCount)
	}

	// Verify all 60 parents + 180 children (plus the 3 children of the explicitly requested child = 3)
	// are present without duplicates and without hitting limit truncation.
	seen := make(map[string]int, len(got))
	for _, s := range got {
		seen[s.ID]++
		if seen[s.ID] > 1 {
			t.Fatalf("duplicate session returned in GetSessionsByIDs: %q", s.ID)
		}
	}
	for i := 0; i < 60; i++ {
		pid := fmt.Sprintf("antigravity-cli:p-%02d", i)
		if seen[pid] != 1 {
			t.Fatalf("missing parent session %s", pid)
		}
		for c := 1; c <= 3; c++ {
			cid := fmt.Sprintf("%s-child-%d", pid, c)
			if seen[cid] != 1 {
				t.Fatalf("missing child session %s (truncated?)", cid)
			}
		}
	}
}

func TestRenameSessionSendsDisplayNameAndClears(t *testing.T) {
	type call struct {
		method, path string
		body         map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, call{method: r.Method, path: r.URL.EscapedPath(), body: body})
		if strings.Contains(r.URL.Path, "missing") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"title":"Not Found","status":404,"detail":"session not found"}`))
			return
		}
		name, _ := body["display_name"].(string)
		if name == "" {
			name = "agent-own-title"
		}
		_ = json.NewEncoder(w).Encode(Session{ID: "antigravity-cli:abc", DisplayName: name})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-token")
	ctx := context.Background()

	sess, err := client.RenameSession(ctx, "antigravity-cli:abc", "修复登录 bug")
	if err != nil {
		t.Fatalf("RenameSession error = %v", err)
	}
	if sess.DisplayName != "修复登录 bug" {
		t.Fatalf("DisplayName = %q", sess.DisplayName)
	}
	if calls[0].method != http.MethodPatch || calls[0].path != "/api/v1/sessions/antigravity-cli:abc/rename" {
		t.Fatalf("unexpected request %s %s", calls[0].method, calls[0].path)
	}
	if calls[0].body["display_name"] != "修复登录 bug" {
		t.Fatalf("body = %#v", calls[0].body)
	}

	sess, err = client.RenameSession(ctx, "antigravity-cli:abc", "")
	if err != nil {
		t.Fatalf("clear RenameSession error = %v", err)
	}
	if v, ok := calls[1].body["display_name"]; !ok || v != nil {
		t.Fatalf("clearing must send display_name: null, body = %#v", calls[1].body)
	}
	if sess.DisplayName != "agent-own-title" {
		t.Fatalf("DisplayName after clear = %q", sess.DisplayName)
	}

	_, err = client.RenameSession(ctx, "missing", "x")
	if !IsNotFound(err) {
		t.Fatalf("expected not found error, got %v", err)
	}
}

func TestHTTPClientGetChildSessions(t *testing.T) {
	var hits int
	var byIDsHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/antigravity-cli:p1/children":
			hits++
			_ = json.NewEncoder(w).Encode([]Session{
				{
					ID:               "antigravity-cli:c-fork",
					Agent:            "antigravity-cli",
					ParentSessionID:  "antigravity-cli:p1",
					RelationshipType: "fork",
					DisplayName:      "Fork Child",
				},
				{
					ID:               "antigravity-cli:c-sub",
					Agent:            "antigravity-cli",
					ParentSessionID:  "antigravity-cli:p1",
					RelationshipType: "subagent",
					DisplayName:      "Internal Subagent",
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/legacy/children":
			hits++
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/broken/children":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"db down"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions":
			byIDsHits++
			_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []Session{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "tok")
	ctx := context.Background()

	children, err := client.GetChildSessions(ctx, "antigravity-cli:p1")
	if err != nil {
		t.Fatalf("GetChildSessions error = %v", err)
	}
	if len(children) != 2 || children[0].ID != "antigravity-cli:c-fork" || children[1].RelationshipType != "subagent" {
		t.Fatalf("unexpected children: %+v", children)
	}
	if hits != 1 {
		t.Fatalf("expected 1 HTTP hit, got %d", hits)
	}

	// Second call is served from cache and returns a defensive copy.
	children[0].DisplayName = "mutated"
	cached, err := client.GetChildSessions(ctx, "antigravity-cli:p1")
	if err != nil {
		t.Fatalf("cached GetChildSessions error = %v", err)
	}
	if hits != 1 {
		t.Fatalf("expected cache hit (hits=1), got %d", hits)
	}
	if cached[0].DisplayName != "Fork Child" {
		t.Fatalf("cache was mutated through returned slice: %q", cached[0].DisplayName)
	}

	// sessionsCache was warmed by GetChildSessions, so GetSessionsByIDs needs no extra call.
	warmed, err := client.GetSessionsByIDs(ctx, []string{"antigravity-cli:c-fork"})
	if err != nil || len(warmed) != 1 || warmed[0].DisplayName != "Fork Child" || byIDsHits != 0 {
		t.Fatalf("expected warmed sessionsCache hit, got warmed=%+v err=%v byIDsHits=%d", warmed, err, byIDsHits)
	}

	// InvalidateCache clears childrenCache too.
	client.InvalidateCache()
	if _, err := client.GetChildSessions(ctx, "antigravity-cli:p1"); err != nil {
		t.Fatalf("GetChildSessions after invalidate error = %v", err)
	}
	if hits != 2 {
		t.Fatalf("expected refetch after InvalidateCache (hits=2), got %d", hits)
	}

	// 404 (older AgentsView without /children route) degrades cleanly to nil, nil and caches.
	legacy, err := client.GetChildSessions(ctx, "legacy")
	if err != nil || len(legacy) != 0 {
		t.Fatalf("expected graceful empty result for 404, got %+v, %v", legacy, err)
	}
	if hits != 3 {
		t.Fatalf("expected 3 hits after legacy miss, got %d", hits)
	}
	if _, err := client.GetChildSessions(ctx, "legacy"); err != nil || hits != 3 {
		t.Fatalf("expected cached empty result for legacy, hits=%d err=%v", hits, err)
	}

	// 500 surfaces as an error.
	if _, err := client.GetChildSessions(ctx, "broken"); err == nil {
		t.Fatal("expected error for 500 response")
	}
}
