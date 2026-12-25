package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

const maxFolderRequestBytes = 32 << 10

type folderScopeRequest struct {
	AVSessionID   string `json:"av_session_id"`
	TmuxSessionID string `json:"tmux_session_id"`
	TmuxCreatedAt int64  `json:"tmux_created_at"`
}

func (sc folderScopeRequest) toStore() store.FolderScope {
	return store.FolderScope{
		AVSessionID:   sc.AVSessionID,
		TmuxSessionID: sc.TmuxSessionID,
		TmuxCreatedAt: sc.TmuxCreatedAt,
	}
}

func (s *Server) broadcastFoldersUpdated(reason, folderID, clientID string) {
	if s.deps.StateMachine == nil {
		return
	}
	s.deps.StateMachine.BroadcastFoldersUpdated(state.FoldersUpdatedPayload{
		Reason:   reason,
		FolderID: folderID,
		ClientID: strings.TrimSpace(clientID),
	})
}

func writeFolderStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "folder not found")
	case errors.Is(err, store.ErrFolderNameRequired),
		errors.Is(err, store.ErrFolderSessionRef):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrFolderCycle),
		errors.Is(err, store.ErrFolderScopeMismatch),
		errors.Is(err, store.ErrFolderNotSiblings):
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) handleListFolders(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Store == nil {
		writeJSON(w, http.StatusOK, store.FolderSnapshot{
			Folders: []store.SessionFolder{},
			Items:   []store.SessionFolderItem{},
		})
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Store.ListFolders())
}

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Name               string             `json:"name"`
		Color              string             `json:"color"`
		Scope              folderScopeRequest `json:"scope"`
		ParentFolderID     string             `json:"parent_folder_id"`
		CreatedWorkspaceID string             `json:"created_workspace_id"`
		ClientID           string             `json:"client_id"`
	}
	if err := decodeJSONBody(r, &req, maxFolderRequestBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	folder, err := s.deps.Store.CreateFolder(r.Context(), store.SessionFolder{
		Name:               req.Name,
		Color:              req.Color,
		Scope:              req.Scope.toStore(),
		ParentFolderID:     req.ParentFolderID,
		CreatedWorkspaceID: req.CreatedWorkspaceID,
	})
	if err != nil {
		writeFolderStoreError(w, err)
		return
	}
	s.broadcastFoldersUpdated("created", folder.ID, req.ClientID)
	writeJSON(w, http.StatusCreated, folder)
}

func (s *Server) handleUpdateFolder(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Name           *string `json:"name"`
		Color          *string `json:"color"`
		ParentFolderID *string `json:"parent_folder_id"`
		ClientID       string  `json:"client_id"`
	}
	if err := decodeJSONBody(r, &req, maxFolderRequestBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	folder, err := s.deps.Store.UpdateFolder(r.Context(), id, store.FolderPatch{
		Name:           req.Name,
		Color:          req.Color,
		ParentFolderID: req.ParentFolderID,
	})
	if err != nil {
		writeFolderStoreError(w, err)
		return
	}
	s.broadcastFoldersUpdated("updated", folder.ID, req.ClientID)
	writeJSON(w, http.StatusOK, folder)
}

func (s *Server) handleDeleteFolder(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.deps.Store.DeleteFolder(r.Context(), id); err != nil {
		writeFolderStoreError(w, err)
		return
	}
	s.broadcastFoldersUpdated("deleted", id, r.URL.Query().Get("client_id"))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleReorderFolder(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		FolderID  string `json:"folder_id"`
		TargetID  string `json:"target_id"`
		Placement string `json:"placement"`
		ClientID  string `json:"client_id"`
	}
	if err := decodeJSONBody(r, &req, maxFolderRequestBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if req.FolderID == "" || req.TargetID == "" || (req.Placement != "before" && req.Placement != "after") {
		writeJSONError(w, http.StatusBadRequest, `folder_id, target_id and placement ("before" or "after") are required`)
		return
	}
	if err := s.deps.Store.ReorderFolder(r.Context(), req.FolderID, req.TargetID, req.Placement == "before"); err != nil {
		writeFolderStoreError(w, err)
		return
	}
	s.broadcastFoldersUpdated("reordered", req.FolderID, req.ClientID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSetFolderMembership(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		FolderID      string `json:"folder_id"`
		AVSessionID   string `json:"av_session_id"`
		TmuxSessionID string `json:"tmux_session_id"`
		TmuxCreatedAt int64  `json:"tmux_created_at"`
		ClientID      string `json:"client_id"`
	}
	if err := decodeJSONBody(r, &req, maxFolderRequestBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	ref := store.FolderSessionRef{
		AVSessionID:   req.AVSessionID,
		TmuxSessionID: req.TmuxSessionID,
		TmuxCreatedAt: req.TmuxCreatedAt,
	}
	if err := s.deps.Store.AssignSessionFolder(r.Context(), req.FolderID, ref); err != nil {
		writeFolderStoreError(w, err)
		return
	}
	s.broadcastFoldersUpdated("membership_updated", req.FolderID, req.ClientID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) clearSessionFolderOutsideScope(ctx context.Context, resolved childTargetInfo, targetParentAVID string) {
	if s.deps.Store == nil {
		return
	}
	ref := store.FolderSessionRef{
		AVSessionID:   resolved.avID,
		TmuxSessionID: resolved.tmuxID,
		TmuxCreatedAt: resolved.tmuxCreatedAt,
	}
	if removed, err := s.deps.Store.ClearSessionFolderOutsideScope(ctx, ref, targetParentAVID); err == nil && removed {
		s.broadcastFoldersUpdated("membership_updated", "", "")
	}
}
