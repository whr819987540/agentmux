package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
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
// The cookie is stateless: "v1.<expiry unix seconds>.<mac>", where mac is an
// HMAC-SHA256 over the version and expiry, keyed by a key derived from the auth
// token. Sessions therefore survive restarts (self-update), and rotating
// auth_token revokes every session at once.
//
// Cookie-authenticated requests must come from AgentMux's own origin
// (checkSameOriginRequest): SameSite=Strict keeps the cookie off cross-site
// requests, but a sibling origin of the same site (e.g. AgentsView on another
// subdomain) would still get it attached.
const (
	sessionCookieName    = "agentmux_session"
	sessionCookieVersion = "v1"
	sessionTTL           = 30 * 24 * time.Hour
	// sessionRenewInterval: GET /api/auth/check re-issues a cookie-authenticated
	// session once it is older than this, so a client in regular use stays
	// signed in (sliding expiry) without a Set-Cookie on every check.
	sessionRenewInterval = 24 * time.Hour
)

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

// authenticate reports how r proves knowledge of the auth token. An explicit
// credential that is wrong (Bearer or `?token=`) fails even if a valid session
// cookie is also present.
func (s *Server) authenticate(r *http.Request) authMethod {
	if s.deps.AuthToken == "" {
		return authNone
	}
	// Non-Bearer schemes (e.g. Basic credentials a browser replays for a
	// reverse proxy) are not AgentMux credentials: fall through to the cookie.
	if tok := extractBearerToken(r.Header.Get("Authorization")); tok != "" {
		if s.tokenMatches(tok) {
			return authBearer
		}
		return authNone
	}
	if allowsQueryToken(r) {
		if tok := r.URL.Query().Get("token"); tok != "" {
			if s.tokenMatches(tok) {
				return authQuery
			}
			return authNone
		}
	}
	if _, ok := s.requestSessionExpiry(r); ok {
		return authCookie
	}
	return authNone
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

func sessionMAC(authToken string, expiry int64) []byte {
	key := sha256.Sum256([]byte("agentmux-session-key\x00" + authToken))
	mac := hmac.New(sha256.New, key[:])
	fmt.Fprintf(mac, "agentmux-session|%s|%d", sessionCookieVersion, expiry)
	return mac.Sum(nil)
}

func (s *Server) signSession(expiry int64) string {
	return sessionCookieVersion + "." + strconv.FormatInt(expiry, 10) + "." +
		base64.RawURLEncoding.EncodeToString(sessionMAC(s.deps.AuthToken, expiry))
}

// sessionExpiry returns the expiry of a well-formed, correctly signed and not
// yet expired session cookie value.
func (s *Server) sessionExpiry(value string) (time.Time, bool) {
	if s.deps.AuthToken == "" {
		return time.Time{}, false
	}
	parts := strings.Split(value, ".")
	if len(parts) != 3 || parts[0] != sessionCookieVersion {
		return time.Time{}, false
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || strconv.FormatInt(expiry, 10) != parts[1] {
		return time.Time{}, false
	}
	mac, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(mac, sessionMAC(s.deps.AuthToken, expiry)) {
		return time.Time{}, false
	}
	exp := time.Unix(expiry, 0)
	if !s.now().Before(exp) {
		return time.Time{}, false
	}
	return exp, true
}

// requestSessionExpiry checks every session cookie of r: a browser may send
// a stale one (e.g. from another cookie path) before the valid one.
func (s *Server) requestSessionExpiry(r *http.Request) (time.Time, bool) {
	for _, c := range r.CookiesNamed(sessionCookieName) {
		if exp, ok := s.sessionExpiry(c.Value); ok {
			return exp, true
		}
	}
	return time.Time{}, false
}

func (s *Server) setSessionCookie(w http.ResponseWriter, r *http.Request) {
	exp := s.now().Add(sessionTTL).Truncate(time.Second)
	http.SetCookie(w, &http.Cookie{
		Name:  sessionCookieName,
		Value: s.signSession(exp.Unix()),
		// The UI may sit under a reverse-proxy path prefix the server cannot see.
		Path:     "/",
		Expires:  exp,
		MaxAge:   int(sessionTTL / time.Second),
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteStrictMode,
	})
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
	s.setSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

// handleDeleteSession logs the browser out. It needs no credential, so a stale
// or invalid cookie can always be cleared.
func (s *Server) handleDeleteSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := checkSameOriginRequest(r, s.deps.AllowedOrigins, false); err != nil {
		writeJSONError(w, http.StatusForbidden, "forbidden: "+err.Error())
		return
	}
	clearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAuthCheck(w http.ResponseWriter, r *http.Request) {
	if authMethodFrom(r.Context()) == authCookie {
		if exp, ok := s.requestSessionExpiry(r); ok && exp.Sub(s.now()) < sessionTTL-sessionRenewInterval {
			s.setSessionCookie(w, r)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}
