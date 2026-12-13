package server

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// checkWebSocketOrigin validates the Origin of a WebSocket handshake.
//
// A WebSocket handshake is not subject to CORS, so without this check any page
// a user visits could open /ws/pty/* cross-origin once it got hold of a token.
// Accepted:
//   - no Origin header: non-browser clients (scripts, verify-e2e.sh); they still
//     need the token enforced by authMiddleware;
//   - same origin: the Origin host equals the request Host (or the first
//     X-Forwarded-Host set by a reverse proxy that rewrites Host);
//   - an entry of allowed: either a full origin ("https://agentmux.example",
//     scheme and host compared) or a bare host ("agentmux.example:8443");
//   - a loopback Origin on a direct loopback request to a loopback Host, i.e. a
//     local dev proxy such as `vite` forwarding to 127.0.0.1:22180.
//
// "null" and malformed origins are rejected.
func checkWebSocketOrigin(r *http.Request, allowed []string) error {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return nil
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" {
		return fmt.Errorf("origin %q is not allowed", origin)
	}
	scheme := strings.ToLower(u.Scheme)
	originHost := normalizeHostPort(u.Host)

	for _, h := range requestHosts(r) {
		if originHost == h {
			return nil
		}
	}
	for _, entry := range allowed {
		entry = strings.TrimRight(strings.ToLower(strings.TrimSpace(entry)), "/")
		if entry == "" {
			continue
		}
		if i := strings.Index(entry, "://"); i >= 0 {
			if entry[:i] == scheme && normalizeHostPort(entry[i+3:]) == originHost {
				return nil
			}
			continue
		}
		if normalizeHostPort(entry) == originHost {
			return nil
		}
	}
	if isLoopbackHost(u.Host) && isLoopbackHost(r.Host) && isLoopbackRequest(r) {
		return nil
	}
	return fmt.Errorf("origin %q is not allowed for host %q", origin, r.Host)
}

func requestHosts(r *http.Request) []string {
	hosts := []string{normalizeHostPort(r.Host)}
	if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
		if i := strings.IndexByte(xfh, ','); i >= 0 {
			xfh = xfh[:i]
		}
		if xfh = strings.TrimSpace(xfh); xfh != "" {
			hosts = append(hosts, normalizeHostPort(xfh))
		}
	}
	return hosts
}

// normalizeHostPort lower-cases host[:port] and drops the default HTTP(S)
// ports, which browsers omit from Origin.
func normalizeHostPort(hp string) string {
	hp = strings.ToLower(strings.TrimSpace(hp))
	for _, suffix := range []string{":443", ":80"} {
		if strings.HasSuffix(hp, suffix) {
			return strings.TrimSuffix(hp, suffix)
		}
	}
	return hp
}

func isLoopbackHost(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsLoopback()
}
