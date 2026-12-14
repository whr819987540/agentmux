package agentsview

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// R3-M-20: the reason shown in the tree and diagnostics names the cause, never
// the request URL (it lists session IDs) nor the token.
func TestR3M20_DescribeAndPing(t *testing.T) {
	const token = "av-secret-token"
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		_, _ = w.Write([]byte(`{"continuations":[]}`))
	}))
	defer srv.Close()
	ctx := context.Background()

	good := NewClient(srv.URL, token)
	if err := good.Ping(ctx); err != nil {
		t.Fatalf("Ping with the right token: %v", err)
	}
	if err := good.Ping(ctx); err != nil || hits != 2 {
		t.Fatalf("Ping must not be cached (hits=%d, err=%v)", hits, err)
	}

	bad := NewClient(srv.URL, "wrong")
	err := Describe(bad.Ping(ctx))
	if err == nil || !strings.Contains(err.Error(), "authentication failed (HTTP 401)") {
		t.Fatalf("wrong token: %v", err)
	}

	srv.Close()
	_, err = good.GetSessionsByIDs(ctx, []string{"claude:secret-session-id"})
	d := Describe(err)
	if d == nil || !strings.Contains(d.Error(), "connection refused") {
		t.Fatalf("refused: %v (raw %v)", d, err)
	}
	for _, leak := range []string{"http://", "secret-session-id", token} {
		if strings.Contains(d.Error(), leak) {
			t.Fatalf("description %q leaks %q", d, leak)
		}
	}
	if !errors.Is(d, err) && errors.Unwrap(d) != err {
		t.Fatal("description must wrap the original error")
	}

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if d := Describe(NewClient(slow.URL, token).Ping(tctx)); d == nil || d.Error() != "timed out" {
		t.Fatalf("timeout: %v", d)
	}
	if Describe(nil) != nil {
		t.Fatal("Describe(nil) != nil")
	}
}
