package server

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

var sameOrigin = map[string]string{"Sec-Fetch-Site": "same-origin"}

// liveSSE is an open /api/events response read line by line in the background.
type liveSSE struct {
	lines chan string
	done  chan struct{} // closed when the server ended the stream
	body  io.Closer
}

func openLiveSSE(t *testing.T, ctx context.Context, baseURL string, cookie *http.Cookie, bearer string) *liveSSE {
	t.Helper()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/events", nil)
	if cookie != nil {
		req.AddCookie(cookie)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		t.Fatalf("open SSE = %d, want 200", resp.StatusCode)
	}
	s := &liveSSE{lines: make(chan string, 256), done: make(chan struct{}), body: resp.Body}
	go func() {
		defer close(s.done)
		br := bufio.NewReader(resp.Body)
		for {
			line, err := br.ReadString('\n')
			if line != "" {
				select {
				case s.lines <- line:
				default:
				}
			}
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { resp.Body.Close() })
	return s
}

func (s *liveSSE) waitFor(t *testing.T, prefix string) {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case line := <-s.lines:
			if strings.HasPrefix(line, prefix) {
				return
			}
		case <-s.done:
			t.Fatalf("SSE stream ended while waiting for %q", prefix)
		case <-deadline:
			t.Fatalf("timed out waiting for %q on the SSE stream", prefix)
		}
	}
}

func (s *liveSSE) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		t.Fatal("SSE stream was not closed by the server")
	}
}

func (s *liveSSE) isOpen() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

func cookieGet(env *testEnv, path string, c *http.Cookie) *httptest.ResponseRecorder {
	return serve(env.handler, sessionReq(http.MethodGet, path, c, sameOrigin))
}

// R3-L-03: logging out in one tab must end that session everywhere it is used:
// other tabs' open terminals and event streams, and copies of the cookie, now
// and after a restart. Other browsers' sessions are untouched.
func TestR3L03_LogoutRevokesTheSessionAndClosesItsConnections(t *testing.T) {
	env := setupTestEnv(t)
	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, tabs := login(t, env, nil)  // browser 1 (tab A and tab B share this cookie)
	_, other := login(t, env, nil) // browser 2
	if tabs == nil || other == nil || tabs.Value == other.Value {
		t.Fatal("each login must get its own session cookie")
	}

	tabB := openLiveSSE(t, ctx, httpSrv.URL, tabs, "")
	tabB.waitFor(t, ": connected")
	otherSSE := openLiveSSE(t, ctx, httpSrv.URL, other, "")
	otherSSE.waitFor(t, ": connected")

	wsURL := "ws" + strings.TrimPrefix(httpSrv.URL, "http") + "/ws/pty/%2410?cols=80&rows=24"
	h := http.Header{}
	h.Set("Origin", httpSrv.URL)
	h.Set("Cookie", tabs.Name+"="+tabs.Value)
	term, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatalf("tab B terminal: %v", err)
	}
	defer term.CloseNow()
	termGone := make(chan error, 1)
	go func() {
		for {
			if _, _, err := term.Read(ctx); err != nil {
				termGone <- err
				return
			}
		}
	}()
	waitFor(t, func() bool { return env.srv.sessions.openConns() == 3 }, "3 tracked cookie connections")

	// Tab A logs out.
	rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/session", tabs, sameOrigin))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout = %d, want 204", rec.Code)
	}

	// Tab B's terminal and event stream are closed ...
	select {
	case <-termGone:
	case <-time.After(10 * time.Second):
		t.Fatal("tab B's terminal WebSocket stayed open after logout")
	}
	tabB.waitClosed(t)
	// ... and the cookie (or a copy of it) no longer authenticates.
	for _, path := range []string{"/api/auth/check", "/api/tree"} {
		if rec := cookieGet(env, path, tabs); rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s with the logged-out cookie = %d, want 401", path, rec.Code)
		}
	}
	if _, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: h}); err == nil {
		t.Fatal("logged-out cookie opened a terminal")
	}

	// The other browser keeps working, stream included.
	if !otherSSE.isOpen() {
		t.Fatal("the other browser's event stream was closed")
	}
	env.sm.BroadcastTreeUpdated("probe")
	otherSSE.waitFor(t, "event: tree_updated")
	if rec := cookieGet(env, "/api/tree", other); rec.Code != http.StatusOK {
		t.Fatalf("other browser after logout = %d, want 200", rec.Code)
	}

	// The revocation survives a restart.
	restarted := New(Deps{AuthToken: env.token, Store: env.st, StateMachine: env.sm})
	for name, want := range map[*http.Cookie]int{tabs: http.StatusUnauthorized, other: http.StatusOK} {
		if rec := serve(restarted.Handler(), sessionReq(http.MethodGet, "/api/auth/check", name, sameOrigin)); rec.Code != want {
			t.Fatalf("after restart cookie %q... = %d, want %d", name.Value[:8], rec.Code, want)
		}
	}
}

// R3-L-03: "sign out everywhere" invalidates every cookie through the session
// epoch and closes every cookie connection; Bearer clients (scripts, the
// desktop's background notifications) hold the token itself and are untouched.
// The desktop window then signs in again through its token hand-over and stays
// signed in: logging in never bumps the epoch, so there is no 401 loop.
func TestR3L03_SignOutEverywhereBumpsTheEpochAndDesktopSignsBackIn(t *testing.T) {
	env := setupTestEnv(t)
	httpSrv := httptest.NewServer(env.handler)
	defer httpSrv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	_, browser := login(t, env, nil)
	_, desktopWindow := login(t, env, nil)
	bSSE := openLiveSSE(t, ctx, httpSrv.URL, browser, "")
	dSSE := openLiveSSE(t, ctx, httpSrv.URL, desktopWindow, "")
	bearerSSE := openLiveSSE(t, ctx, httpSrv.URL, nil, env.token)
	for _, s := range []*liveSSE{bSSE, dSSE, bearerSSE} {
		s.waitFor(t, ": connected")
	}
	waitFor(t, func() bool { return env.srv.sessions.openConns() == 2 }, "2 tracked cookie connections")

	// Needs credentials, and a cookie caller must be AgentMux's own page.
	if rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/sessions", nil, sameOrigin)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("sign out everywhere without credentials = %d, want 401", rec.Code)
	}
	if rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/sessions", browser, map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"})); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site sign out everywhere = %d, want 403", rec.Code)
	}
	if rec := cookieGet(env, "/api/tree", browser); rec.Code != http.StatusOK {
		t.Fatalf("refused attempts must not sign anyone out (got %d)", rec.Code)
	}

	rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/sessions", browser, sameOrigin))
	if rec.Code != http.StatusOK {
		t.Fatalf("sign out everywhere = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	var res struct {
		SignedOut         bool  `json:"signed_out"`
		SessionEpoch      int64 `json:"session_epoch"`
		ClosedConnections int   `json:"closed_connections"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	// The DELETE request itself was a tracked cookie request too.
	if !res.SignedOut || res.SessionEpoch != 1 || res.ClosedConnections != 3 {
		t.Fatalf("result = %+v, want signed out, epoch 1, 3 connections closed", res)
	}
	if c := findSessionCookie(t, rec); c == nil || c.MaxAge >= 0 {
		t.Fatalf("caller's cookie = %+v, want it cleared", c)
	}

	bSSE.waitClosed(t)
	dSSE.waitClosed(t)
	if !bearerSSE.isOpen() {
		t.Fatal("a Bearer event stream was closed by sign out everywhere")
	}
	for _, c := range []*http.Cookie{browser, desktopWindow} {
		if rec := cookieGet(env, "/api/auth/check", c); rec.Code != http.StatusUnauthorized {
			t.Fatalf("old cookie after sign out everywhere = %d, want 401", rec.Code)
		}
	}
	if rec := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil); rec.Code != http.StatusOK {
		t.Fatalf("Bearer after sign out everywhere = %d, want 200", rec.Code)
	}

	// The desktop window: its 401 reloads the page, the init script hands the
	// token over and the page exchanges it for a new cookie. It stays valid.
	_, again := login(t, env, nil)
	if again == nil {
		t.Fatal("desktop could not sign back in")
	}
	_, secondTab := login(t, env, nil)
	for i := 0; i < 3; i++ {
		for _, c := range []*http.Cookie{again, secondTab} {
			if rec := cookieGet(env, "/api/auth/check", c); rec.Code != http.StatusOK {
				t.Fatalf("re-signed-in cookie check %d = %d, want 200", i, rec.Code)
			}
		}
	}
	reSSE := openLiveSSE(t, ctx, httpSrv.URL, again, "")
	reSSE.waitFor(t, "event: snapshot")
	if epoch, _ := env.srv.sessions.currentEpoch(time.Now()); epoch != 1 {
		t.Fatalf("epoch after signing back in = %d, want 1 (logging in must not bump it)", epoch)
	}

	// After a restart the old cookies stay out and the new one stays in.
	restarted := New(Deps{AuthToken: env.token, Store: env.st, StateMachine: env.sm})
	for c, want := range map[*http.Cookie]int{browser: http.StatusUnauthorized, again: http.StatusOK} {
		if rec := serve(restarted.Handler(), sessionReq(http.MethodGet, "/api/auth/check", c, sameOrigin)); rec.Code != want {
			t.Fatalf("after restart = %d, want %d", rec.Code, want)
		}
	}
}

func legacyCookie(env *testEnv, exp time.Time) *http.Cookie {
	v := legacySessionCookieVersion + "." + strconv.FormatInt(exp.Unix(), 10) + "." +
		base64.RawURLEncoding.EncodeToString(legacySessionMAC(env.token, exp.Unix()))
	return &http.Cookie{Name: sessionCookieName, Value: v}
}

// Cookies issued before R3-L-03 keep working after the upgrade (no forced
// sign-in), are replaced by a v2 cookie on their next request, and stop working
// at the first logout so an old copy cannot outlive it.
func TestR3L03_LegacyCookiesAreUpgradedAndRetiredAtTheFirstLogout(t *testing.T) {
	env := setupTestEnv(t)
	old := legacyCookie(env, time.Now().Add(20*24*time.Hour))

	rec := cookieGet(env, "/api/tree", old)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy cookie after upgrade = %d, want 200", rec.Code)
	}
	upgraded := findSessionCookie(t, rec)
	if upgraded == nil || !strings.HasPrefix(upgraded.Value, "v2.") {
		t.Fatalf("legacy cookie was not replaced by a v2 cookie: %+v", upgraded)
	}

	// Logging out the upgraded session also retires every legacy cookie.
	if rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/session", upgraded, sameOrigin)); rec.Code != http.StatusNoContent {
		t.Fatalf("logout = %d", rec.Code)
	}
	if rec := cookieGet(env, "/api/tree", old); rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy cookie after a logout = %d, want 401", rec.Code)
	}

	// A legacy cookie logging out retires legacy cookies as well.
	env2 := setupTestEnv(t)
	old2 := legacyCookie(env2, time.Now().Add(time.Hour))
	if rec := serve(env2.handler, sessionReq(http.MethodDelete, "/api/auth/session", old2, sameOrigin)); rec.Code != http.StatusNoContent {
		t.Fatalf("legacy logout = %d", rec.Code)
	}
	if rec := cookieGet(env2, "/api/tree", old2); rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy cookie after its own logout = %d, want 401", rec.Code)
	}
}

// R3-L-04: the cookie used to slide only on GET /api/auth/check. A window that
// stays open for weeks without an SSE error never called it and was locked out
// after 30 days. Every cookie-authenticated request now renews it, at most once
// a day, keeping its session ID.
func TestR3L04_AnyCookieRequestSlidesTheExpiryOnceADay(t *testing.T) {
	env := setupTestEnv(t)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := base
	env.srv.now = func() time.Time { return now }
	_, c := login(t, env, nil)
	id := strings.Split(c.Value, ".")[2]

	// Fresh: no Set-Cookie.
	if rec := cookieGet(env, "/api/tree", c); rec.Code != http.StatusOK || findSessionCookie(t, rec) != nil {
		t.Fatalf("fresh cookie: %d, renewed=%v; want 200 without renewal", rec.Code, findSessionCookie(t, rec) != nil)
	}

	// A WebSocket handshake never renews (Set-Cookie on a 101 is not relied on).
	now = base.Add(sessionRenewInterval + time.Minute)
	wsReq := sessionReq(http.MethodGet, "/ws/pty/%2499", c, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"})
	if rec := serve(env.handler, wsReq); findSessionCookie(t, rec) != nil {
		t.Fatal("WebSocket handshake renewed the cookie")
	}

	// Simulate 45 days of a window that only fetches the tree about once a day.
	cur := c
	for day := 1; day <= 45; day++ {
		now = base.Add(time.Duration(day) * (sessionRenewInterval + time.Minute))
		rec := cookieGet(env, "/api/tree", cur)
		if rec.Code != http.StatusOK {
			t.Fatalf("day %d: /api/tree = %d, want 200 (locked out)", day, rec.Code)
		}
		renewed := findSessionCookie(t, rec)
		if renewed == nil {
			t.Fatalf("day %d: cookie not renewed", day)
		}
		if got := strings.Split(renewed.Value, ".")[2]; got != id {
			t.Fatalf("day %d: renewal changed the session ID", day)
		}
		exp, ok := env.srv.sessionExpiry(renewed.Value)
		if !ok || !exp.Equal(now.Add(sessionTTL).Truncate(time.Second)) {
			t.Fatalf("day %d: renewed expiry = %v (ok=%v), want now+TTL", day, exp, ok)
		}
		// Renewed at most once a day.
		if rec := cookieGet(env, "/api/tree", renewed); findSessionCookie(t, rec) != nil {
			t.Fatalf("day %d: renewed twice in a row", day)
		}
		cur = renewed
	}

	// A renewal keeps the session ID, so logging out still revokes renewed copies.
	if rec := serve(env.handler, sessionReq(http.MethodDelete, "/api/auth/session", cur, sameOrigin)); rec.Code != http.StatusNoContent {
		t.Fatal("logout failed")
	}
	if rec := cookieGet(env, "/api/tree", cur); rec.Code != http.StatusUnauthorized || findSessionCookie(t, rec) != nil {
		t.Fatalf("revoked session: %d, renewed=%v; want 401 without a cookie", rec.Code, findSessionCookie(t, rec) != nil)
	}

	// Bearer requests never mint cookies.
	if rec := doAuthReq(t, env.handler, http.MethodGet, "/api/tree", env.token, nil); findSessionCookie(t, rec) != nil {
		t.Fatal("Bearer request got a session cookie")
	}
}

// While the revocation state cannot be read, cookies are refused (fail closed)
// rather than accepting a cookie that may have been revoked; Bearer still works.
func TestR3L03_UnreadableRevocationStateRefusesCookies(t *testing.T) {
	env := setupTestEnv(t)
	_, c := login(t, env, nil)
	if err := env.st.Close(); err != nil {
		t.Fatal(err)
	}
	broken := New(Deps{AuthToken: env.token, Store: env.st, StateMachine: env.sm})
	if rec := serve(broken.Handler(), sessionReq(http.MethodGet, "/api/auth/check", c, sameOrigin)); rec.Code != http.StatusUnauthorized {
		t.Fatalf("cookie with unreadable revocation state = %d, want 401", rec.Code)
	}
	rec := serve(broken.Handler(), sessionReq(http.MethodPost, "/api/auth/session", nil, map[string]string{
		"Authorization": "Bearer " + env.token, "Sec-Fetch-Site": "same-origin",
	}))
	if rec.Code != http.StatusServiceUnavailable || findSessionCookie(t, rec) != nil {
		t.Fatalf("login with unreadable revocation state = %d, want 503 without cookie", rec.Code)
	}
	if _, _, err := broken.sessions.revokeAll(time.Now()); !errors.Is(err, errSessionStateUnavailable) {
		t.Fatalf("revokeAll with unreadable state: err = %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
