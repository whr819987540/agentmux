package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/whr-pc/agentmux/internal/store"
)

func (s *Server) handleListWorkspaces(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"workspaces": []store.Workspace{}})
		return
	}
	list, err := s.deps.Store.ListWorkspaces(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspaces": list})
}

func (s *Server) handleCreateWorkspace(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Name        string                  `json:"name"`
		Color       string                  `json:"color"`
		Description string                  `json:"description"`
		Members     []store.WorkspaceMember `json:"members"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeJSONError(w, http.StatusBadRequest, "workspace name is required")
		return
	}
	ws, err := s.deps.Store.CreateWorkspace(r.Context(), store.Workspace{
		Name:        req.Name,
		Color:       req.Color,
		Description: req.Description,
		Members:     req.Members,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
	writeJSON(w, http.StatusCreated, ws)
}

func (s *Server) handleUpdateWorkspace(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "workspace id is required")
		return
	}
	var req struct {
		Name        *string                  `json:"name"`
		Color       *string                  `json:"color"`
		Description *string                  `json:"description"`
		Members     *[]store.WorkspaceMember `json:"members"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	ws, err := s.deps.Store.UpdateWorkspace(r.Context(), id, req.Name, req.Color, req.Description, req.Members)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "workspace not found")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) handleDeleteWorkspace(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "workspace id is required")
		return
	}
	if err := s.deps.Store.DeleteWorkspace(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "workspace not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAddWorkspaceMembers(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "workspace id is required")
		return
	}
	var req struct {
		Members []store.WorkspaceMember `json:"members"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	ws, err := s.deps.Store.AddWorkspaceMembers(r.Context(), id, req.Members)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "workspace not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
	writeJSON(w, http.StatusOK, ws)
}

func (s *Server) handleRemoveWorkspaceMembers(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "workspace id is required")
		return
	}
	var req struct {
		MemberKeys     []string `json:"member_keys"`
		AVSessionIDs   []string `json:"av_session_ids"`
		TmuxSessionIDs []string `json:"tmux_session_ids"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	ws, err := s.deps.Store.RemoveWorkspaceMembers(r.Context(), id, req.MemberKeys, req.AVSessionIDs, req.TmuxSessionIDs)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "workspace not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
	writeJSON(w, http.StatusOK, ws)
}
