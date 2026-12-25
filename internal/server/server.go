package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/pty"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
	"github.com/whr-pc/agentmux/internal/updater"
	"github.com/whr-pc/agentmux/internal/version"
)

type Deps struct {
	AuthToken string
	// AllowedOrigins lists extra browser origins (e.g. "https://agentmux.example"
	// or a bare host "agentmux.example:8443") allowed to open /ws/pty/* and, for
	// browsers that send no Sec-Fetch-Site, to make cookie-authenticated
	// state-changing requests, in addition to the request's own origin. See
	// checkWebSocketOrigin and checkSameOriginRequest.
	AllowedOrigins      []string
	DataDir             string
	AgentsViewPublicURL string
	Store               *store.Store
	Tmux                tmux.Client
	AV                  agentsview.Client
	Registry            *provider.Registry
	Projects            *config.ProjectRegistry
	Builder             *tree.Builder
	Syncer              *tree.ContinuationSyncer
	StateMachine        *state.Machine
	PTYManager          *pty.Manager
	Updater             *updater.Manager
	WebUI               http.Handler
	// Runtime feeds GET /api/diagnostics (R3-M-20).
	Runtime RuntimeInfo
}

type Server struct {
	deps Deps
	mux  *http.ServeMux
	now  func() time.Time
	// sessions holds which session cookies were revoked and which requests each
	// cookie session has open (R3-L-03).
	sessions *sessionRegistry
	// hooks remembers when each provider last delivered a hook (R3-M-20).
	hooks hookTracker
}

func New(deps Deps) *Server {
	s := &Server{
		deps: deps,
		mux:  http.NewServeMux(),
		now:  time.Now,
	}
	s.sessions = newSessionRegistry(deps.Store, s.now())
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.authMiddleware(s.mux)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/diagnostics", s.handleDiagnostics)
	s.mux.HandleFunc("GET /api/auth/check", s.handleAuthCheck)
	s.mux.HandleFunc("POST /api/auth/session", s.handleCreateSession)
	s.mux.HandleFunc("DELETE /api/auth/session", s.handleDeleteSession)
	s.mux.HandleFunc("DELETE /api/auth/sessions", s.handleDeleteAllSessions)

	s.mux.HandleFunc("GET /api/tree", s.handleGetTree)
	s.mux.HandleFunc("POST /api/tree/reorder", s.handleReorderSession)
	s.mux.HandleFunc("POST /api/tree/reorder/reset", s.handleResetSessionOrder)
	s.mux.HandleFunc("POST /api/sessions/derive", s.handleDeriveSession)
	s.mux.HandleFunc("POST /api/sessions/revive", s.handleReviveSession)
	s.mux.HandleFunc("PATCH /api/sessions/{tmuxID}/rename", s.handleRenameSession)
	s.mux.HandleFunc("GET /api/sessions/{tmuxID}/agents", s.handleListSessionAgents)
	s.mux.HandleFunc("PATCH /api/sessions/{tmuxID}/agent-name", s.handleRenameAgentSession)
	s.mux.HandleFunc("PATCH /api/sessions/{tmuxID}/project", s.handleSetSessionProject)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/collapse", s.handleCollapseSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/restore", s.handleRestoreSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/clear-pending", s.handleClearPendingSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/mark-unread", s.handleMarkUnreadSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/highlight", s.handleSetHighlightSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/sync-continuation", s.handleSyncSessionContinuation)
	s.mux.HandleFunc("DELETE /api/sessions/{tmuxID}", s.handleKillSession)

	s.mux.HandleFunc("GET /api/transcript", s.handleGetTranscript)

	s.mux.HandleFunc("GET /api/session-archive", s.handleListSessionArchive)
	s.mux.HandleFunc("GET /api/session-archive/recoverable", s.handleListRecoverableSessions)
	s.mux.HandleFunc("POST /api/session-archive/restore", s.handleRestoreArchivedSessions)
	s.mux.HandleFunc("POST /api/session-archive/dismiss", s.handleDismissArchivedSessions)

	s.mux.HandleFunc("PUT /api/continuations/{childKey}", s.handlePutContinuation)
	s.mux.HandleFunc("DELETE /api/continuations/{avID}", s.handleDeleteContinuation)

	s.mux.HandleFunc("GET /api/preferences", s.handleGetPreferences)
	s.mux.HandleFunc("PUT /api/preferences", s.handleUpdatePreferences)
	s.mux.HandleFunc("GET /api/fs/dirs", s.handleListDirs)

	s.mux.HandleFunc("GET /api/update/status", s.handleGetUpdateStatus)
	s.mux.HandleFunc("POST /api/update/check", s.handleCheckUpdate)
	s.mux.HandleFunc("POST /api/update/apply", s.handleApplyUpdate)
	s.mux.HandleFunc("POST /api/update/skip", s.handleSkipUpdate)

	s.mux.HandleFunc("GET /api/workspaces", s.handleListWorkspaces)
	s.mux.HandleFunc("POST /api/workspaces", s.handleCreateWorkspace)
	s.mux.HandleFunc("PATCH /api/workspaces/{id}", s.handleUpdateWorkspace)
	s.mux.HandleFunc("DELETE /api/workspaces/{id}", s.handleDeleteWorkspace)
	s.mux.HandleFunc("POST /api/workspaces/{id}/members", s.handleAddWorkspaceMembers)
	s.mux.HandleFunc("POST /api/workspaces/{id}/members/remove", s.handleRemoveWorkspaceMembers)
	s.mux.HandleFunc("POST /api/workspaces/{id}/inactive-trees/keep", s.handleKeepInactiveWorkspaceTree)

	s.mux.HandleFunc("GET /api/notes", s.handleListNotes)
	s.mux.HandleFunc("POST /api/notes", s.handleCreateNote)
	s.mux.HandleFunc("GET /api/notes/{id}", s.handleGetNote)
	s.mux.HandleFunc("PATCH /api/notes/{id}", s.handleUpdateNote)
	s.mux.HandleFunc("DELETE /api/notes/{id}", s.handleDeleteNote)

	s.mux.HandleFunc("GET /api/folders", s.handleListFolders)
	s.mux.HandleFunc("POST /api/folders", s.handleCreateFolder)
	s.mux.HandleFunc("PATCH /api/folders/{id}", s.handleUpdateFolder)
	s.mux.HandleFunc("DELETE /api/folders/{id}", s.handleDeleteFolder)
	s.mux.HandleFunc("POST /api/folders/reorder", s.handleReorderFolder)
	s.mux.HandleFunc("PUT /api/folders/membership", s.handleSetFolderMembership)

	s.mux.HandleFunc("POST /api/focus", s.handlePostFocus)
	s.mux.HandleFunc("DELETE /api/focus", s.handleDeleteFocus)
	s.mux.HandleFunc("GET /api/jump-next", s.handleJumpNext)
	s.mux.HandleFunc("POST /api/hooks/{agent}", s.handlePostHook)
	s.mux.HandleFunc("GET /api/events", s.handleEventsSSE)

	s.mux.HandleFunc("POST /api/uploads/image", s.handleUploadImage)
	s.mux.HandleFunc("POST /api/uploads/file", s.handleUploadFile)
	s.mux.HandleFunc("GET /ws/pty/{tmuxID}", s.handlePTYWebSocket)

	s.mux.HandleFunc("/", s.handleFallback)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	ver := version.Normalized()
	if s.deps.Updater != nil {
		if st := s.deps.Updater.Status(); st.CurrentVersion != "" {
			ver = st.CurrentVersion
		}
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"version": ver,
	})
}

func (s *Server) handleFallback(w http.ResponseWriter, r *http.Request) {
	p, _ := routingPath(r)
	if strings.HasPrefix(p, "/api/") || p == "/api" ||
		strings.HasPrefix(p, "/ws/") || p == "/ws" {
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	if s.deps.WebUI != nil {
		s.deps.WebUI.ServeHTTP(w, r)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := routingPath(r)
		if !ok {
			writeJSONError(w, http.StatusBadRequest, "invalid request path: encoded path separators and dot segments are not allowed")
			return
		}

		if p == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}

		if strings.HasPrefix(p, "/api/hooks/") || p == "/api/hooks" {
			if !isLoopbackRequest(r) {
				writeJSONError(w, http.StatusForbidden, "forbidden: hooks accept loopback requests only")
				return
			}
			// Hooks carry no token, so loopback alone must not let a web page in a
			// local browser forge events: browsers always attach Origin to POSTs
			// (and Sec-Fetch-Site), whereas hook forwarders never do.
			if isBrowserRequest(r) {
				writeJSONError(w, http.StatusForbidden, "forbidden: hooks do not accept browser requests")
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		// Login / logout authenticate (or need no credential) themselves.
		if p == "/api/auth/session" {
			next.ServeHTTP(w, r)
			return
		}

		if strings.HasPrefix(p, "/api/") || p == "/api" || strings.HasPrefix(p, "/ws/") || p == "/ws" {
			method, session := s.authenticate(r)
			if method == authNone {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
			// A browser attaches the session cookie by itself, so a cookie alone
			// does not show that AgentMux's own page sent the request (CSRF).
			if method == authCookie {
				if err := checkSameOriginRequest(r, s.deps.AllowedOrigins, true); err != nil {
					writeJSONError(w, http.StatusForbidden, "forbidden: "+err.Error())
					return
				}
				// R3-L-03: the request lives only as long as its session. A logout
				// cancels its context, which ends SSE streams and WebSocket
				// terminals the session opened.
				ctx, cancel := context.WithCancel(r.Context())
				defer cancel()
				id, ok := s.sessions.track(session, cancel, s.now())
				if !ok {
					writeJSONError(w, http.StatusUnauthorized, "unauthorized")
					return
				}
				defer s.sessions.untrack(id)
				r = r.WithContext(ctx)
				s.renewSessionCookie(w, r, session)
			}
			r = withAuthMethod(r, method)
		}

		next.ServeHTTP(w, r)
	})
}

// routingPath returns the cleaned request path used for auth decisions, with
// the same segment structure http.ServeMux routes on. ServeMux splits the
// ESCAPED path on '/' and unescapes each segment individually, while r.URL.Path
// is fully decoded; when a segment encodes '/' or a dot segment the two views
// disagree, e.g. /api/continuations/x%2F..%2F..%2Fhooks%2Fy decodes and cleans
// to the token-free /api/hooks/y although ServeMux dispatches it to the
// token-protected DELETE /api/continuations/{avID}. Such paths (encoded '/',
// '\', "." or "..") make ok false and must be rejected; for every other path
// both views have identical segments.
func routingPath(r *http.Request) (string, bool) {
	for _, seg := range strings.Split(r.URL.EscapedPath(), "/") {
		if !strings.Contains(seg, "%") {
			continue
		}
		dec, err := url.PathUnescape(seg)
		if err != nil || strings.ContainsAny(dec, "/\\") || dec == "." || dec == ".." {
			return "", false
		}
	}
	return path.Clean("/" + r.URL.Path), true
}

// isBrowserRequest reports whether r carries headers that only browsers send:
// Origin (attached to every non-GET request) or Sec-Fetch-Site (sent on every
// request by current browsers). Sec-Fetch-Mode is deliberately not used: Node's
// built-in fetch (undici) sends it too, e.g. from a Node-based hook forwarder.
func isBrowserRequest(r *http.Request) bool {
	for _, h := range []string{"Origin", "Sec-Fetch-Site"} {
		if len(r.Header.Values(h)) > 0 {
			return true
		}
	}
	return false
}

func extractBearerToken(header string) string {
	if len(header) < 7 {
		return ""
	}
	if !strings.EqualFold(header[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(header[7:])
}

func isLoopbackRequest(r *http.Request) bool {
	// Reject if any reverse-proxy forwarding headers exist (even if empty).
	for _, h := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		if len(r.Header.Values(h)) > 0 {
			return false
		}
	}

	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")

	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"error":"internal marshal error"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeJSONBody(r *http.Request, dst any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, maxBytes))
	return dec.Decode(dst)
}
