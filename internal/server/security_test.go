package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestCheckWebSocketOrigin(t *testing.T) {
	allowed := []string{"https://agentmux.example", "dev.example:8443", "  "}
	cases := []struct {
		name    string
		host    string
		origin  string
		remote  string
		headers map[string]string
		ok      bool
	}{
		{name: "no origin (non-browser client)", host: "av.example", ok: true},
		{name: "same origin", host: "av.example", origin: "https://av.example", ok: true},
		{name: "same origin, case and default port", host: "AV.example:443", origin: "https://av.EXAMPLE", ok: true},
		{name: "same origin with port", host: "127.0.0.1:22180", origin: "http://127.0.0.1:22180", ok: true},
		{name: "foreign origin", host: "agentmux.example", origin: "https://av.example", ok: false},
		{name: "sibling subdomain", host: "agentmux.example", origin: "https://evil.agentmux.example", ok: false},
		{name: "null origin", host: "av.example", origin: "null", ok: false},
		{name: "malformed origin", host: "av.example", origin: "://", ok: false},
		{name: "allowlisted full origin", host: "other.example", origin: "https://agentmux.example", ok: true},
		{name: "allowlisted origin wrong scheme", host: "other.example", origin: "http://agentmux.example", ok: false},
		{name: "allowlisted bare host", host: "other.example", origin: "https://dev.example:8443", ok: true},
		{
			name: "reverse proxy rewrote Host, X-Forwarded-Host matches", host: "127.0.0.1:22180",
			origin: "https://agentmux.example.org", remote: "127.0.0.1:5000",
			headers: map[string]string{"X-Forwarded-Host": "agentmux.example.org, internal"}, ok: true,
		},
		{name: "loopback dev proxy", host: "127.0.0.1:22180", origin: "http://localhost:5173", remote: "127.0.0.1:40000", ok: true},
		{name: "loopback dev proxy over ::1", host: "[::1]:22180", origin: "http://[::1]:5173", remote: "[::1]:40000", ok: true},
		{
			name: "loopback origin via forwarding proxy", host: "127.0.0.1:22180", origin: "http://localhost:5173",
			remote: "127.0.0.1:40000", headers: map[string]string{"X-Forwarded-For": "100.64.0.9"}, ok: false,
		},
		{name: "loopback origin to public host", host: "agentmux.example", origin: "http://localhost:5173", remote: "127.0.0.1:40000", ok: false},
		{name: "loopback origin from remote peer", host: "127.0.0.1:22180", origin: "http://localhost:5173", remote: "100.64.0.9:40000", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/ws/pty/$1", nil)
			req.Host = tc.host
			if tc.remote != "" {
				req.RemoteAddr = tc.remote
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			err := checkWebSocketOrigin(req, allowed)
			if (err == nil) != tc.ok {
				t.Fatalf("checkWebSocketOrigin(host=%q, origin=%q) err = %v, want ok=%v", tc.host, tc.origin, err, tc.ok)
			}
		})
	}
}

// R2-M-02: the PTY WebSocket handshake rejects cross-origin browsers even with
// a valid token, and still accepts same-origin and Origin-less clients.
func TestPTYWebSocket_RejectsCrossOriginHandshake(t *testing.T) {
	env := setupTestEnv(t)
	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/pty/%2410?token=" + env.token

	evil := http.Header{}
	evil.Set("Origin", "https://av.example")
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: evil})
	if err == nil {
		conn.CloseNow()
		t.Fatal("cross-origin WebSocket handshake unexpectedly succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin handshake status = %v, want 403 (err=%v)", resp, err)
	}

	same := http.Header{}
	same.Set("Origin", httpSrv.URL)
	conn, _, err = websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: same})
	if err != nil {
		t.Fatalf("same-origin handshake failed: %v", err)
	}
	conn.CloseNow()

	conn, _, err = websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatalf("Origin-less handshake failed: %v", err)
	}
	conn.CloseNow()

	// The Origin check never replaces the token requirement.
	noTokenURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/pty/%2410"
	conn, resp, err = websocket.Dial(ctx, noTokenURL, &websocket.DialOptions{HTTPHeader: same})
	if err == nil {
		conn.CloseNow()
		t.Fatal("same-origin handshake without token unexpectedly succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token-less handshake status = %v, want 401", resp)
	}
}

// R2-L-02: a local browser page cannot forge hook events.
func TestHooks_RejectBrowserAndNonJSONRequests(t *testing.T) {
	env := setupTestEnv(t)
	const body = `{"hookEventName":"PreInvocation","conversationId":"cid-csrf"}`

	post := func(contentType string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/hooks/agy?tmux_session_id=$10", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:40000"
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct {
		name        string
		contentType string
		headers     map[string]string
		want        int
	}{
		{name: "text/plain simple request", contentType: "text/plain", want: http.StatusUnsupportedMediaType},
		{name: "form simple request", contentType: "application/x-www-form-urlencoded", want: http.StatusUnsupportedMediaType},
		{name: "missing content type", want: http.StatusUnsupportedMediaType},
		{name: "cross-site browser fetch", contentType: "application/json", headers: map[string]string{"Origin": "https://evil.example"}, want: http.StatusForbidden},
		{name: "opaque origin", contentType: "text/plain", headers: map[string]string{"Origin": "null"}, want: http.StatusForbidden},
		{name: "fetch metadata only", contentType: "application/json", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, want: http.StatusForbidden},
		{name: "hook forwarder", contentType: "application/json", want: http.StatusOK},
		{name: "node fetch forwarder (sec-fetch-mode only)", contentType: "application/json", headers: map[string]string{"Sec-Fetch-Mode": "cors"}, want: http.StatusOK},
		{name: "hook forwarder with charset", contentType: "application/json; charset=utf-8", want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := post(tc.contentType, tc.headers); rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

// R2-L-03: auth decisions use the same path structure ServeMux routes on.
func TestAuthMiddleware_RejectsPathsWhoseDecodedAndRoutedFormsDiffer(t *testing.T) {
	env := setupTestEnv(t)

	for _, target := range []string{
		"/api/continuations/x%2F..%2F..%2Fhooks%2Fy",
		"/api/continuations/x%2f..%2f..%2fhooks%2fy",
		"/api/sessions/%2e%2e/hooks/claude",
		"/api/workspaces/%2E/members",
		"/api/continuations/a%5C..%5Chooks",
	} {
		for _, method := range []string{http.MethodGet, http.MethodDelete, http.MethodPost} {
			req := httptest.NewRequest(method, target, strings.NewReader("{}"))
			req.RemoteAddr = "127.0.0.1:40000"
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			env.handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s %s from loopback without token = %d, want 400 (%s)", method, target, rec.Code, rec.Body.String())
			}
		}
	}

	// Ordinary percent-encoding (tmux "$" ids) keeps working.
	if rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/%2410/clear-pending", env.token, map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("encoded tmux id with token = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuthReq(t, env.handler, http.MethodPost, "/api/sessions/%2410/clear-pending", "", map[string]string{}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("encoded tmux id without token = %d, want 401", rec.Code)
	}
	// An encoded "hooks" segment is routed to the hook handler by ServeMux and
	// is classified as a hook as well (loopback-only, no token).
	req := httptest.NewRequest(http.MethodPost, "/api/%68ooks/agy", strings.NewReader(`{"hookEventName":"PreInvocation","conversationId":"cid-enc"}`))
	req.RemoteAddr = "100.64.0.5:40000"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote POST to encoded hooks path = %d, want 403", rec.Code)
	}
}
