package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Browser sessions (R2-M-02).
//
// The web UI never keeps the long-lived auth token. It exchanges the token once,
// at POST /api/auth/session, for an HttpOnly, SameSite=Strict session cookie
// that page script cannot read. Browsers attach that cookie to same-origin
// fetches, EventSource streams and WebSocket handshakes, so no credential has
// to be put into a URL or into localStorage.
//
// The cookie is "v2.<epoch>.<session id>.<expiry unix seconds>.<mac>", where mac
// is an HMAC-SHA256 over the other fields, keyed by a key derived from the auth
// token. Sessions therefore survive restarts (self-update), and rotating
// auth_token revokes every session at once.
//
// R3-L-03: the MAC alone cannot be taken back, so logging out is remembered on
// the server (sessionRegistry): a logout revokes that cookie's random session ID,
// "sign out everywhere" (DELETE /api/auth/sessions) increments the epoch, and
// both close the requests (SSE, WebSocket terminals) the revoked sessions have
// open. Cookies from before session IDs ("v1.<expiry>.<mac>") stay valid until
// the first logout of any kind; each one is replaced by a v2 cookie on its next
// request.
//
// Cookie-authenticated requests must come from AgentMux's own origin
// (checkSameOriginRequest): SameSite=Strict keeps the cookie off cross-site
// requests, but a sibling origin of the same site (e.g. AgentsView on another
// subdomain) would still get it attached.
const (
	sessionCookieName          = "agentmux_session"
	sessionCookieVersion       = "v2"
	legacySessionCookieVersion = "v1"
	sessionTTL                 = 30 * 24 * time.Hour
	// sessionRenewInterval: a cookie-authenticated request re-issues the session
	// cookie once it is older than this (R3-L-04; before, only GET /api/auth/check
	// did), so a client in regular use stays signed in (sliding expiry) without a
	// Set-Cookie on every request.
	sessionRenewInterval = 24 * time.Hour
	// sessionIDBytes is the size of the random session ID (base64url encoded).
	sessionIDBytes = 16
)

// sessionClaims is what a correctly signed session cookie says about itself.
type sessionClaims struct {
	legacy bool // a v1 cookie: no epoch, no session ID
	epoch  int64
	id     string
	expiry time.Time
}

type authMethod int

const (
	authNone authMethod = iota
	authBearer
	// authQuery is the deprecated `?token=` form, kept for GET /api/events,
	// /ws/pty/* and /api/auth/check so scripts and web UI tabs loaded before
	// the upgrade keep working. The current web UI never sends it.
	authQuery
	authCookie
)

type authMethodKey struct{}

func withAuthMethod(r *http.Request, m authMethod) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), authMethodKey{}, m))
}

func authMethodFrom(ctx context.Context) authMethod {
	m, _ := ctx.Value(authMethodKey{}).(authMethod)
	return m
}

// authenticate reports how r proves knowledge of the auth token, and for a
// session cookie which session it is. An explicit credential that is wrong
// (Bearer or `?token=`) fails even if a valid session cookie is also present.
func (s *Server) authenticate(r *http.Request) (authMethod, sessionClaims) {
	if s.deps.AuthToken == "" {
		return authNone, sessionClaims{}
	}
	// Non-Bearer schemes (e.g. Basic credentials a browser replays for a
	// reverse proxy) are not AgentMux credentials: fall through to the cookie.
	if tok := extractBearerToken(r.Header.Get("Authorization")); tok != "" {
		if s.tokenMatches(tok) {
			return authBearer, sessionClaims{}
		}
		return authNone, sessionClaims{}
	}
	if allowsQueryToken(r) {
		if tok := r.URL.Query().Get("token"); tok != "" {
			if s.tokenMatches(tok) {
				return authQuery, sessionClaims{}
			}
			return authNone, sessionClaims{}
		}
	}
	if c, ok := s.requestSession(r); ok {
		return authCookie, c
	}
	return authNone, sessionClaims{}
}

func (s *Server) tokenMatches(provided string) bool {
	expected := s.deps.AuthToken
	if expected == "" || provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func allowsQueryToken(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	p, ok := routingPath(r)
	if !ok {
		return false
	}
	return p == "/api/events" || strings.HasPrefix(p, "/ws/pty/") || p == "/api/auth/check"
}

func sessionKey(authToken string) []byte {
	key := sha256.Sum256([]byte("agentmux-session-key\x00" + authToken))
	return key[:]
}

// legacySessionMAC is the MAC of a v1 cookie.
func legacySessionMAC(authToken string, expiry int64) []byte {
	mac := hmac.New(sha256.New, sessionKey(authToken))
	fmt.Fprintf(mac, "agentmux-session|%s|%d", legacySessionCookieVersion, expiry)
	return mac.Sum(nil)
}

func sessionMAC(authToken string, epoch int64, id string, expiry int64) []byte {
	mac := hmac.New(sha256.New, sessionKey(authToken))
	fmt.Fprintf(mac, "agentmux-session|%s|%d|%s|%d", sessionCookieVersion, epoch, id, expiry)
	return mac.Sum(nil)
}

func (s *Server) signSession(epoch int64, id string, expiry int64) string {
	return sessionCookieVersion + "." + strconv.FormatInt(epoch, 10) + "." + id + "." +
		strconv.FormatInt(expiry, 10) + "." +
		base64.RawURLEncoding.EncodeToString(sessionMAC(s.deps.AuthToken, epoch, id, expiry))
}

func newSessionID() (string, error) {
	b := make([]byte, sessionIDBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// parseCanonicalInt parses a non-negative decimal in canonical form (no sign,
// padding or leading zeros), so one value has exactly one encoding.
func parseCanonicalInt(raw string) (int64, bool) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || strconv.FormatInt(n, 10) != raw {
		return 0, false
	}
	return n, true
}

// parseSessionCookie checks the format, signature and expiry of a session
// cookie value. Whether the session was revoked is sessionRegistry's question.
func (s *Server) parseSessionCookie(value string) (sessionClaims, bool) {
	if s.deps.AuthToken == "" {
		return sessionClaims{}, false
	}
	parts := strings.Split(value, ".")
	var (
		c       sessionClaims
		expiry  int64
		gotMAC  string
		wantMAC []byte
	)
	switch {
	case len(parts) == 5 && parts[0] == sessionCookieVersion:
		epoch, ok := parseCanonicalInt(parts[1])
		if !ok {
			return sessionClaims{}, false
		}
		id := parts[2]
		if raw, err := base64.RawURLEncoding.DecodeString(id); err != nil || len(raw) != sessionIDBytes {
			return sessionClaims{}, false
		}
		if expiry, ok = parseCanonicalInt(parts[3]); !ok {
			return sessionClaims{}, false
		}
		c = sessionClaims{epoch: epoch, id: id}
		gotMAC = parts[4]
		wantMAC = sessionMAC(s.deps.AuthToken, epoch, id, expiry)
	case len(parts) == 3 && parts[0] == legacySessionCookieVersion:
		var ok bool
		if expiry, ok = parseCanonicalInt(parts[1]); !ok {
			return sessionClaims{}, false
		}
		c = sessionClaims{legacy: true}
		gotMAC = parts[2]
		wantMAC = legacySessionMAC(s.deps.AuthToken, expiry)
	default:
		return sessionClaims{}, false
	}
	mac, err := base64.RawURLEncoding.DecodeString(gotMAC)
	if err != nil || !hmac.Equal(mac, wantMAC) {
		return sessionClaims{}, false
	}
	c.expiry = time.Unix(expiry, 0)
	if !s.now().Before(c.expiry) {
		return sessionClaims{}, false
	}
	return c, true
}

// sessionExpiry returns the expiry of a session cookie value that is valid now:
// well-formed, correctly signed, unexpired and not revoked.
func (s *Server) sessionExpiry(value string) (time.Time, bool) {
	c, ok := s.parseSessionCookie(value)
	if !ok || !s.sessions.valid(c, s.now()) {
		return time.Time{}, false
	}
	return c.expiry, true
}

// requestSession checks every session cookie of r: a browser may send a stale
// one (e.g. from another cookie path) before the valid one.
func (s *Server) requestSession(r *http.Request) (sessionClaims, bool) {
	for _, ck := range r.CookiesNamed(sessionCookieName) {
		if c, ok := s.parseSessionCookie(ck.Value); ok && s.sessions.valid(c, s.now()) {
			return c, true
		}
	}
	return sessionClaims{}, false
}

// setSessionCookie issues a session cookie valid for sessionTTL from now. id
// continues an existing session (renewal); "" starts a new one.
func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request, id string) error {
	epoch, ok := s.sessions.currentEpoch(s.now())
	if !ok {
		return errSessionStateUnavailable
	}
	if id == "" {
		var err error
		if id, err = newSessionID(); err != nil {
			return err
		}
	}
	exp := s.now().Add(sessionTTL).Truncate(time.Second)
	http.SetCookie(w, &http.Cookie{
		Name:  sessionCookieName,
		Value: s.signSession(epoch, id, exp.Unix()),
		// The UI may sit under a reverse-proxy path prefix the server cannot see.
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteStrictMode,
	})
	return nil
}

// renewSessionCookie re-issues an aging or legacy session cookie (R3-L-04):
// any cookie-authenticated request slides the expiry, at most once a day. A
// WebSocket handshake is skipped (whether a browser honours Set-Cookie on a 101
// response is not something to rely on); the page's next fetch renews instead.
func (s *Server) renewSessionCookie(w http.ResponseWriter, r *http.Request, c sessionClaims) {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return
	}
	if !c.legacy && c.expiry.Sub(s.now()) >= sessionTTL-sessionRenewInterval {
		return
	}
	id := c.id
	if c.legacy {
		id = "" // upgrade to a v2 cookie with its own session ID
	}
	if err := s.setSessionCookie(w, r, id); err != nil {
		log.Printf("auth: renew session cookie: %v", err)
	}
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteStrictMode,
	})
}

// isHTTPSRequest reports whether the browser reached us over HTTPS, directly or
// through a TLS-terminating reverse proxy (Caddy sets X-Forwarded-Proto). A
// spoofed header only makes the browser drop the Secure cookie on plain HTTP.
func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

// checkSameOriginRequest rejects browser requests that do not come from
// AgentMux's own origin:
//   - Sec-Fetch-Site (set by the browser, not by page script) must be
//     "same-origin"; "none" (a URL typed into the address bar) is tolerated for
//     safe methods only; "same-site" / "cross-site" are refused;
//   - without Sec-Fetch-Site (older browsers), a state-changing request must
//     carry an Origin accepted by checkWebSocketOrigin. When requireProof is
//     set, a state-changing request with neither header is refused too: every
//     supported browser sends Origin on such requests, so only a cookie-less
//     non-browser client would omit both, and those authenticate with Bearer.
func checkSameOriginRequest(r *http.Request, allowed []string, requireProof bool) error {
	unsafe := !isSafeMethod(r.Method)
	switch site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); site {
	case "same-origin":
		return nil
	case "none":
		if !unsafe {
			return nil
		}
		return fmt.Errorf("%s request without an initiating origin is not allowed", r.Method)
	case "":
	default:
		return fmt.Errorf("cross-origin request refused (Sec-Fetch-Site: %s)", site)
	}
	if !unsafe {
		return nil
	}
	if strings.TrimSpace(r.Header.Get("Origin")) == "" {
		if requireProof {
			return errors.New("missing Origin header")
		}
		return nil
	}
	return checkWebSocketOrigin(r, allowed)
}

// handleCreateSession exchanges the auth token (Authorization: Bearer only)
// for a session cookie. A token in the query string or an existing cookie is
// not enough: the point is to prove knowledge of the token.
func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := checkSameOriginRequest(r, s.deps.AllowedOrigins, false); err != nil {
		writeJSONError(w, http.StatusForbidden, "forbidden: "+err.Error())
		return
	}
	if !s.tokenMatches(extractBearerToken(r.Header.Get("Authorization"))) {
		writeJSONError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err := s.setSessionCookie(w, r, ""); err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "cannot start a session: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

// handleDeleteSession logs the browser out. It needs no credential, so a stale
// or invalid cookie can always be cleared. A valid cookie's session is revoked
// on the server and its open SSE / WebSocket connections are closed (R3-L-03):
// other tabs sharing the cookie, and copies of it, stop working too.
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := checkSameOriginRequest(r, s.deps.AllowedOrigins, false); err != nil {
		writeJSONError(w, http.StatusForbidden, "forbidden: "+err.Error())
		return
	}
	var sessions []sessionClaims
	for _, ck := range r.CookiesNamed(sessionCookieName) {
		if c, ok := s.parseSessionCookie(ck.Value); ok {
			sessions = append(sessions, c)
		}
	}
	if len(sessions) > 0 {
		// Even if persisting fails the revocation holds until restart; the
		// browser's cookie is cleared either way.
		_, _ = s.sessions.revoke(sessions, s.now())
	}
	clearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// handleDeleteAllSessions signs out every browser and desktop window
// (R3-L-03): it increments the session epoch, so every cookie issued so far
// stops working, and closes the SSE / WebSocket connections they have open. The
// caller's own cookie is cleared as well. Clients that hold the auth token
// itself (Bearer: scripts, the desktop's background notifications) are not
// affected; the desktop window signs in again by itself through its token
// hand-over. Rotating the auth token is a separate step (--rotate-token).
func (s *Server) handleDeleteAllSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	closed, epoch, err := s.sessions.revokeAll(s.now())
	// Drop a renewal the middleware may have queued for the caller's cookie.
	w.Header().Del("Set-Cookie")
	clearSessionCookie(w, r)
	if errors.Is(err, errSessionStateUnavailable) {
		writeJSONError(w, http.StatusServiceUnavailable, "session state unavailable")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError,
			"sessions were signed out, but saving that failed (it lasts until the server restarts): "+err.Error())
		return
	}
	log.Printf("auth: signed out all browser sessions (session epoch %d, %d open connections closed)", epoch, closed)
	writeJSON(w, http.StatusOK, map[string]any{
		"signed_out":         true,
		"session_epoch":      epoch,
		"closed_connections": closed,
	})
}

func (s *Server) handleAuthCheck(w http.ResponseWriter, _ *http.Request) {
	// The session cookie is renewed by the auth middleware (R3-L-04).
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}
