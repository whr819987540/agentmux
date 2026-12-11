package agentsview

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetSessionsByIDsChunkingAndAuth(t *testing.T) {
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		requests = append(requests, r.URL.RawQuery)
		if r.URL.Query().Get("limit") != "100" || r.URL.Query().Get("include_children") != "true" {
			t.Errorf("missing limit=100 or include_children=true in %q", r.URL.RawQuery)
		}
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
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
	if len(requests) != 2 {
		t.Fatalf("expected 2 chunked requests for 150 IDs, got %d", len(requests))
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
