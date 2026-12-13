package server

import (
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"path"
	"strings"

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
	AuthToken           string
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
}

type Server struct {
	deps Deps
	mux  *http.ServeMux
}

func New(deps Deps) *Server {
	s := &Server{
		deps: deps,
		mux:  http.NewServeMux(),
	}
	s.registerRoutes()
	return s
}

func (s *Server) Handler() http.Handler {
	return s.authMiddleware(s.mux)
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/auth/check", s.handleAuthCheck)

	s.mux.HandleFunc("GET /api/tree", s.handleGetTree)
	s.mux.HandleFunc("POST /api/sessions/derive", s.handleDeriveSession)
	s.mux.HandleFunc("POST /api/sessions/revive", s.handleReviveSession)
	s.mux.HandleFunc("PATCH /api/sessions/{tmuxID}/rename", s.handleRenameSession)
	s.mux.HandleFunc("PATCH /api/sessions/{tmuxID}/project", s.handleSetSessionProject)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/collapse", s.handleCollapseSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/restore", s.handleRestoreSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/clear-pending", s.handleClearPendingSession)
	s.mux.HandleFunc("POST /api/sessions/{tmuxID}/mark-unread", s.handleMarkUnreadSession)
	s.mux.HandleFunc("DELETE /api/sessions/{tmuxID}", s.handleKillSession)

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

	s.mux.HandleFunc("POST /api/focus", s.handlePostFocus)
	s.mux.HandleFunc("DELETE /api/focus", s.handleDeleteFocus)
	s.mux.HandleFunc("GET /api/jump-next", s.handleJumpNext)
	s.mux.HandleFunc("POST /api/hooks/{agent}", s.handlePostHook)
	s.mux.HandleFunc("GET /api/events", s.handleEventsSSE)

	s.mux.HandleFunc("POST /api/uploads/image", s.handleUploadImage)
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

func (s *Server) handleAuthCheck(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

func (s *Server) handleFallback(w http.ResponseWriter, r *http.Request) {
	p := path.Clean("/" + r.URL.Path)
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
		p := path.Clean("/" + r.URL.Path)

		if p == "/api/health" {
			next.ServeHTTP(w, r)
			return
		}

		if strings.HasPrefix(p, "/api/hooks/") || p == "/api/hooks" {
			if !isLoopbackRequest(r) {
				writeJSONError(w, http.StatusForbidden, "forbidden: hooks accept loopback requests only")
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		if strings.HasPrefix(p, "/api/") || p == "/api" || strings.HasPrefix(p, "/ws/") || p == "/ws" {
			if !s.isAuthorized(r) {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) isAuthorized(r *http.Request) bool {
	expected := s.deps.AuthToken
	if expected == "" {
		return false
	}

	provided := extractBearerToken(r.Header.Get("Authorization"))
	if provided == "" && allowsQueryToken(r) {
		provided = r.URL.Query().Get("token")
	}
	if provided == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func allowsQueryToken(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	p := path.Clean("/" + r.URL.Path)
	return p == "/api/events" || strings.HasPrefix(p, "/ws/pty/") || p == "/api/auth/check"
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
