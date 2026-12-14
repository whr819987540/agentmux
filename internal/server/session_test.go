package server

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// sessionReq builds a request against the test env; headers are applied as-is.
func sessionReq(method, target string, cookie *http.Cookie, headers map[string]string) *http.Request {
	var body *strings.Reader
	if method == http.MethodGet || method == http.MethodHead {
		body = strings.NewReader("")
	} else {
		body = strings.NewReader("{}")
	}
	req := httptest.NewRequest(method, target, body)
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func findSessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			return c
		}
	}
	return nil
}

// login exchanges the env token for a session cookie, as the web UI does.
func login(t *testing.T, env *testEnv, headers map[string]string) (*httptest.ResponseRecorder, *http.Cookie) {
	t.Helper()
	h := map[string]string{"Authorization": "Bearer " + env.token, "Sec-Fetch-Site": "same-origin"}
	for k, v := range headers {
		h[k] = v
	}
	rec := serve(env.handler, sessionReq(http.MethodPost, "/api/auth/session", nil, h))
	return rec, findSessionCookie(t, rec)
}

func TestCreateSession_SetsHttpOnlyStrictCookieOnlyForValidBearer(t *testing.T) {
	env := setupTestEnv(t)

	rec, c := login(t, env, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if c == nil {
		t.Fatal("login did not set the session cookie")
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != int(sessionTTL/time.Second) {
		t.Fatalf("cookie attributes = %+v, want HttpOnly, SameSite=Strict, Path=/, Max-Age=30d", c)
	}
	if c.Secure {
		t.Fatal("cookie set over plain HTTP must not be Secure (browsers would drop it)")
	}
	if strings.Contains(c.Value, env.token) {
		t.Fatal("session cookie must not contain the auth token itself")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}

	// Behind a TLS-terminating proxy the cookie is Secure.
	_, secure := login(t, env, map[string]string{"X-Forwarded-Proto": "https"})
	if secure == nil || !secure.Secure {
		t.Fatalf("cookie behind https proxy = %+v, want Secure", secure)
	}

	// Anything but the right Bearer token gets no cookie.
	for name, req := range map[string]*http.Request{
		"no credential":    sessionReq(http.MethodPost, "/api/auth/session", nil, nil),
		"wrong token":      sessionReq(http.MethodPost, "/api/auth/session", nil, map[string]string{"Authorization": "Bearer nope"}),
		"query token only": sessionReq(http.MethodPost, "/api/auth/session?token="+env.token, nil, nil),
		"cookie only":      sessionReq(http.MethodPost, "/api/auth/session", c, map[string]string{"Sec-Fetch-Site": "same-origin"}),
	} {
		rec := serve(env.handler, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: login status = %d, want 401", name, rec.Code)
		}
		if findSessionCookie(t, rec) != nil {
			t.Fatalf("%s: login set a cookie despite failing", name)
		}
	}

	// A foreign page cannot log the browser in, even with the token.
	rec = serve(env.handler, sessionReq(http.MethodPost, "/api/auth/session", nil, map[string]string{
		"Authorization": "Bearer " + env.token, "Sec-Fetch-Site": "cross-site",
	}))
	if rec.Code != http.StatusForbidden || findSessionCookie(t, rec) != nil {
		t.Fatalf("cross-site login = %d, want 403 without cookie", rec.Code)
	}
}

func TestSessionCookie_AuthenticatesAPI_SSE_AndWebSocket(t *testing.T) {
	env := setupTestEnv(t)
	_, c := login(t, env, nil)

	for _, path := range []string{"/api/auth/check", "/api/tree", "/api/preferences"} {
		if rec := serve(env.handler, sessionReq(http.MethodGet, path, c, map[string]string{"Sec-Fetch-Site": "same-origin"})); rec.Code != http.StatusOK {
			t.Fatalf("GET %s with session cookie = %d, want 200 (%s)", path, rec.Code, rec.Body.String())
		}
	}

	// A non-Bearer Authorization header (e.g. Basic auth replayed for a proxy)
	// does not hide the cookie; a wrong Bearer token is never rescued by it.
	if rec := serve(env.handler, sessionReq(http.MethodGet, "/api/tree", c, map[string]string{"Authorization": "Basic dXNlcjpwYXNz"})); rec.Code != http.StatusOK {
		t.Fatalf("cookie + Basic header = %d, want 200", rec.Code)
	}
	if rec := serve(env.handler, sessionReq(http.MethodGet, "/api/tree", c, map[string]string{"Authorization": "Bearer wrong"})); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie + wrong Bearer = %d, want 401", rec.Code)
	}
	if rec := serve(env.handler, sessionReq(http.MethodGet, "/api/events?token=wrong", c, nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie + wrong ?token= = %d, want 401", rec.Code)
	}

	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// SSE: EventSource sends the cookie, no token in the URL.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, httpSrv.URL+"/api/events", nil)
	req.AddCookie(c)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		resp.Body.Close()
		t.Fatalf("SSE with cookie = %d %q, want 200 text/event-stream", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if line, err := bufio.NewReader(resp.Body).ReadString('\n'); err != nil || !strings.HasPrefix(line, ": connected") {
		resp.Body.Close()
		t.Fatalf("first SSE line = %q (%v), want ': connected'", line, err)
	}
	resp.Body.Close()

	// WebSocket: same-origin handshake with the cookie works ...
	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/pty/%2410?cols=80&rows=24"
	same := http.Header{}
	same.Set("Origin", httpSrv.URL)
	same.Set("Cookie", c.Name+"="+c.Value)
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: same})
	if err != nil {
		t.Fatalf("same-origin cookie WebSocket failed: %v", err)
	}
	conn.CloseNow()

	// ... a sibling origin that gets the SameSite cookie attached does not.
	for name, hdr := range map[string]map[string]string{
		"foreign Origin":            {"Origin": "https://av.example"},
		"Sec-Fetch-Site: same-site": {"Origin": httpSrv.URL, "Sec-Fetch-Site": "same-site"},
	} {
		h := http.Header{}
		h.Set("Cookie", c.Name+"="+c.Value)
		for k, v := range hdr {
			h.Set(k, v)
		}
		conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: h})
		if err == nil {
			conn.CloseNow()
			t.Fatalf("%s: cookie WebSocket unexpectedly succeeded", name)
		}
		if resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s: status = %v, want 403", name, resp)
		}
	}
}

func TestSessionCookie_RejectsTamperedExpiredAndRotatedSessions(t *testing.T) {
	env := setupTestEnv(t)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	env.srv.now = func() time.Time { return base }
	_, c := login(t, env, nil)
	if c == nil {
		t.Fatal("no session cookie")
	}
	check := func(value string) int {
		return serve(env.handler, sessionReq(http.MethodGet, "/api/tree", &http.Cookie{Name: sessionCookieName, Value: value}, nil)).Code
	}
	if code := check(c.Value); code != http.StatusOK {
		t.Fatalf("fresh cookie = %d, want 200", code)
	}

	// v2.<epoch>.<session id>.<expiry>.<mac>
	parts := strings.Split(c.Value, ".")
	if len(parts) != 5 || parts[0] != "v2" {
		t.Fatalf("cookie = %q, want v2.<epoch>.<id>.<expiry>.<mac>", c.Value)
	}
	join := func(p ...string) string { return strings.Join(p, ".") }
	otherID := strings.Repeat("B", len(parts[2]))
	for name, v := range map[string]string{
		"empty":            "",
		"garbage":          "not-a-session",
		"forged expiry":    join(parts[0], parts[1], parts[2], "4102444800", parts[4]),
		"forged epoch":     join(parts[0], "1", parts[2], parts[3], parts[4]),
		"forged id":        join(parts[0], parts[1], otherID, parts[3], parts[4]),
		"flipped mac":      join(parts[0], parts[1], parts[2], parts[3], strings.Repeat("A", len(parts[4]))),
		"padded expiry":    join(parts[0], parts[1], parts[2], "+"+parts[3], parts[4]),
		"padded epoch":     join(parts[0], "0"+parts[1], parts[2], parts[3], parts[4]),
		"short id":         join(parts[0], parts[1], parts[2][:10], parts[3], parts[4]),
		"unknown version":  join("v3", parts[1], parts[2], parts[3], parts[4]),
		"v1 shape, v2 mac": join("v1", parts[3], parts[4]),
		"raw token":        env.token,
		"extra segment":    c.Value + ".x",
	} {
		if code := check(v); code != http.StatusUnauthorized {
			t.Fatalf("%s cookie = %d, want 401", name, code)
		}
	}

	// Expiry is enforced.
	env.srv.now = func() time.Time { return base.Add(sessionTTL + time.Second) }
	if code := check(c.Value); code != http.StatusUnauthorized {
		t.Fatalf("expired cookie = %d, want 401", code)
	}

	// Rotating auth_token revokes every session.
	env.srv.now = func() time.Time { return base }
	rotated := New(Deps{AuthToken: "rotated-token", Store: env.st, StateMachine: env.sm})
	rotated.now = env.srv.now
	rec := serve(rotated.Handler(), sessionReq(http.MethodGet, "/api/auth/check", c, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie after token rotation = %d, want 401", rec.Code)
	}

	// No auth token configured: nothing authenticates, not even a cookie.
	empty := New(Deps{})
	if rec := serve(empty.Handler(), sessionReq(http.MethodGet, "/api/auth/check", c, nil)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie with empty auth token = %d, want 401", rec.Code)
	}
}

func TestSessionCookie_CSRFProtection(t *testing.T) {
	env := setupTestEnv(t)
	_, c := login(t, env, nil)
	const target = "/api/sessions/%2410/clear-pending"
	host := "example.com" // httptest.NewRequest's default Host

	cases := []struct {
		name    string
		method  string
		headers map[string]string
		want    int
	}{
		{"POST same-origin fetch metadata", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"POST same-origin Origin (no fetch metadata)", http.MethodPost, map[string]string{"Origin": "http://" + host}, http.StatusOK},
		{"POST without Origin or fetch metadata", http.MethodPost, nil, http.StatusForbidden},
		{"POST cross-site", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"POST same-site sibling", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://av.example.com"}, http.StatusForbidden},
		{"POST foreign Origin (no fetch metadata)", http.MethodPost, map[string]string{"Origin": "https://av.example.com"}, http.StatusForbidden},
		{"POST null Origin", http.MethodPost, map[string]string{"Origin": "null"}, http.StatusForbidden},
		{"POST Sec-Fetch-Site none", http.MethodPost, map[string]string{"Sec-Fetch-Site": "none"}, http.StatusForbidden},
		{"GET cross-site", http.MethodGet, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"GET same-site", http.MethodGet, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"GET typed into address bar", http.MethodGet, map[string]string{"Sec-Fetch-Site": "none"}, http.StatusOK},
		{"GET without fetch metadata", http.MethodGet, nil, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := target
			if tc.method == http.MethodGet {
				path = "/api/tree"
			}
			rec := serve(env.handler, sessionReq(tc.method, path, c, tc.headers))
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d, want %d (%s)", tc.method, path, rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	// Bearer clients (scripts, desktop) are not subject to the browser checks.
	if rec := doAuthReq(t, env.handler, http.MethodPost, target, env.token, map[string]string{}); rec.Code != http.StatusOK {
		t.Fatalf("Bearer POST without Origin = %d, want 200", rec.Code)
	}
}

func TestDeleteSession_ClearsCookieAndRejectsForeignOrigins(t *testing.T) {
	env := setupTestEnv(t)
	_, c := login(t, env, nil)

	// Logout works even with a stale or missing cookie.
	for _, cookie := range []*http.Cookie{c, nil, {Name: sessionCookieName, Value: "stale"}} {
		rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/session", cookie, map[string]string{"Sec-Fetch-Site": "same-origin"}))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("logout = %d, want 204", rec.Code)
		}
		cleared := findSessionCookie(t, rec)
		if cleared == nil || cleared.MaxAge >= 0 || cleared.Value != "" || cleared.Path != "/" {
			t.Fatalf("logout cookie = %+v, want an expiring empty cookie on Path=/", cleared)
		}
	}

	rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/session", c, map[string]string{"Origin": "https://evil.example"}))
	if rec.Code != http.StatusForbidden || findSessionCookie(t, rec) != nil {
		t.Fatalf("cross-origin logout = %d, want 403 without Set-Cookie", rec.Code)
	}
}

func TestAuthCheck_RenewsAgingCookieSession(t *testing.T) {
	env := setupTestEnv(t)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	env.srv.now = func() time.Time { return base }
	_, c := login(t, env, nil)

	check := func(cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
		req := sessionReq(http.MethodGet, "/api/auth/check", cookie, nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		return serve(env.handler, req)
	}

	// Fresh session: no re-issue.
	if rec := check(c, ""); rec.Code != http.StatusOK || findSessionCookie(t, rec) != nil {
		t.Fatalf("fresh session check = %d, renewed=%v; want 200 without renewal", rec.Code, findSessionCookie(t, rec) != nil)
	}

	// Older than the renew interval: re-issued with a full lifetime.
	env.srv.now = func() time.Time { return base.Add(sessionRenewInterval + time.Minute) }
	rec := check(c, "")
	renewed := findSessionCookie(t, rec)
	if rec.Code != http.StatusOK || renewed == nil || renewed.Value == c.Value {
		t.Fatalf("aging session check = %d, renewed=%+v; want a new cookie", rec.Code, renewed)
	}
	exp, ok := env.srv.sessionExpiry(renewed.Value)
	if !ok || !exp.Equal(env.srv.now().Add(sessionTTL).Truncate(time.Second)) {
		t.Fatalf("renewed expiry = %v (ok=%v), want now+TTL", exp, ok)
	}

	// Bearer-authenticated checks never mint cookies.
	if rec := check(nil, env.token); rec.Code != http.StatusOK || findSessionCookie(t, rec) != nil {
		t.Fatalf("Bearer check = %d, set cookie=%v; want 200 without cookie", rec.Code, findSessionCookie(t, rec) != nil)
	}
}

// The deprecated ?token= stays accepted where it used to be (old web UI tabs,
// scripts), and nowhere else.
func TestQueryToken_DeprecatedButStillScopedToStreamingEndpoints(t *testing.T) {
	env := setupTestEnv(t)
	if rec := serve(env.handler, sessionReq(http.MethodGet, "/api/auth/check?token="+env.token, nil, nil)); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/auth/check?token= = %d, want 200", rec.Code)
	}
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/tree?token=" + env.token},
		{http.MethodPost, "/api/sessions/%2410/clear-pending?token=" + env.token},
	} {
		if rec := serve(env.handler, sessionReq(tc.method, tc.path, nil, nil)); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}
}
