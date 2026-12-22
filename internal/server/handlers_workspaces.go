package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/whr-pc/agentmux/internal/store"
)

const maxWorkspaceCWDLen = 4096

// treeMemberLookupTimeout bounds the AgentsView calls made while removing a tree.
const treeMemberLookupTimeout = 5 * time.Second

func validateWorkspaceDefaults(defaultProject, defaultCWD string) error {
	project := strings.TrimSpace(defaultProject)
	if len(project) > maxProjectNameLen {
		return fmt.Errorf("default project name too long (max %d bytes)", maxProjectNameLen)
	}
	if strings.ContainsFunc(project, unicode.IsControl) {
		return errors.New("default project name contains control characters")
	}
	cwd := strings.TrimSpace(defaultCWD)
	if len(cwd) > maxWorkspaceCWDLen {
		return fmt.Errorf("default working directory too long (max %d bytes)", maxWorkspaceCWDLen)
	}
	if strings.ContainsFunc(cwd, unicode.IsControl) {
		return errors.New("default working directory contains control characters")
	}
	return nil
}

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
		Name           string                  `json:"name"`
		Color          string                  `json:"color"`
		Description    string                  `json:"description"`
		DefaultProject string                  `json:"default_project"`
		DefaultCWD     string                  `json:"default_cwd"`
		Members        []store.WorkspaceMember `json:"members"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeJSONError(w, http.StatusBadRequest, "workspace name is required")
		return
	}
	if err := validateWorkspaceDefaults(req.DefaultProject, req.DefaultCWD); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	ws, err := s.deps.Store.CreateWorkspace(r.Context(), store.Workspace{
		Name:           req.Name,
		Color:          req.Color,
		Description:    req.Description,
		DefaultProject: req.DefaultProject,
		DefaultCWD:     req.DefaultCWD,
		Members:        req.Members,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.broadcastWorkspacesUpdated(hasRetainedMember(req.Members))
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
		Name           *string                  `json:"name"`
		Color          *string                  `json:"color"`
		Description    *string                  `json:"description"`
		DefaultProject *string                  `json:"default_project"`
		DefaultCWD     *string                  `json:"default_cwd"`
		Members        *[]store.WorkspaceMember `json:"members"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	var projCheck, cwdCheck string
	if req.DefaultProject != nil {
		projCheck = *req.DefaultProject
	}
	if req.DefaultCWD != nil {
		cwdCheck = *req.DefaultCWD
	}
	if err := validateWorkspaceDefaults(projCheck, cwdCheck); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	ws, err := s.deps.Store.UpdateWorkspace(r.Context(), id, store.WorkspacePatch{
		Name:           req.Name,
		Color:          req.Color,
		Description:    req.Description,
		DefaultProject: req.DefaultProject,
		DefaultCWD:     req.DefaultCWD,
		Members:        req.Members,
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "workspace not found")
			return
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.broadcastWorkspacesUpdated(req.Members != nil)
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
	s.broadcastWorkspacesUpdated(false)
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
	s.broadcastWorkspacesUpdated(hasRetainedMember(req.Members))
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
		TmuxIdentities []struct {
			TmuxSessionID string `json:"tmux_session_id"`
			TmuxCreatedAt int64  `json:"tmux_created_at"`
		} `json:"tmux_identities"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}

	hasHint := make(map[string]bool)
	for _, key := range req.MemberKeys {
		key = strings.TrimSpace(key)
		if strings.HasPrefix(key, "tmux:") {
			parts := strings.SplitN(strings.TrimPrefix(key, "tmux:"), ":", 2)
			if len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
				if ts, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64); err == nil && ts > 0 {
					hasHint[strings.TrimSpace(parts[0])] = true
				}
			}
		}
	}

	tmuxSpecs := make([]string, 0, len(req.TmuxSessionIDs)+len(req.TmuxIdentities))
	for _, ident := range req.TmuxIdentities {
		tid := strings.TrimSpace(ident.TmuxSessionID)
		if tid == "" {
			continue
		}
		if ident.TmuxCreatedAt > 0 {
			hasHint[tid] = true
			tmuxSpecs = append(tmuxSpecs, fmt.Sprintf("tmux:%s:%d", tid, ident.TmuxCreatedAt))
		} else {
			tmuxSpecs = append(tmuxSpecs, fmt.Sprintf("tmux:%s:0", tid))
		}
	}

	for _, raw := range req.TmuxSessionIDs {
		stripped := strings.TrimPrefix(strings.TrimSpace(raw), "tmux:")
		if parts := strings.SplitN(stripped, ":", 2); len(parts) == 2 && strings.TrimSpace(parts[0]) != "" {
			if ts, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64); err == nil && ts > 0 {
				hasHint[strings.TrimSpace(parts[0])] = true
			}
		}
	}

	needsLiveLookup := false
	for _, raw := range req.TmuxSessionIDs {
		stripped := strings.TrimPrefix(strings.TrimSpace(raw), "tmux:")
		if stripped != "" && !strings.Contains(stripped, ":") && !hasHint[stripped] {
			needsLiveLookup = true
			break
		}
	}

	var liveCreatedByID map[string]int64
	if needsLiveLookup && s.deps.Tmux != nil {
		if sessions, err := s.deps.Tmux.ListSessions(r.Context()); err == nil {
			liveCreatedByID = make(map[string]int64, len(sessions))
			for _, ts := range sessions {
				if ts.ID != "" && ts.CreatedAt > 0 {
					liveCreatedByID[ts.ID] = ts.CreatedAt
				}
			}
		}
	}

	for _, raw := range req.TmuxSessionIDs {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		stripped := strings.TrimPrefix(trimmed, "tmux:")
		if !strings.Contains(stripped, ":") && !hasHint[stripped] {
			if createdAt, ok := liveCreatedByID[stripped]; ok && createdAt > 0 {
				tmuxSpecs = append(tmuxSpecs, fmt.Sprintf("tmux:%s:%d", stripped, createdAt))
				continue
			}
		}
		tmuxSpecs = append(tmuxSpecs, trimmed)
	}

	avSessionIDs := append(req.AVSessionIDs, s.unlistedTreeMembers(r.Context(), id, req.MemberKeys, req.AVSessionIDs)...)
	ws, err := s.deps.Store.RemoveWorkspaceMembers(r.Context(), id, req.MemberKeys, avSessionIDs, tmuxSpecs)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "workspace not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.broadcastWorkspacesUpdated(true)
	writeJSON(w, http.StatusOK, ws)
}

// unlistedTreeMembers returns the sessions recorded in the workspace that belong to the trees
// being removed although the client did not name them (it does not show them). When
// AgentsView cannot tell, only the named members are removed.
func (s *Server) unlistedTreeMembers(ctx context.Context, workspaceID string, memberKeys, avSessionIDs []string) []string {
	if s.deps.Builder == nil {
		return nil
	}
	treeAVIDs := append([]string(nil), avSessionIDs...)
	for _, key := range memberKeys {
		if id, ok := strings.CutPrefix(strings.TrimSpace(key), "av:"); ok {
			treeAVIDs = append(treeAVIDs, id)
		}
	}
	ws, err := s.deps.Store.GetWorkspace(ctx, workspaceID)
	if err != nil {
		return nil // reported by the removal itself
	}
	lookupCtx, cancel := context.WithTimeout(ctx, treeMemberLookupTimeout)
	defer cancel()
	ids, err := s.deps.Builder.MembersOfSameTrees(lookupCtx, ws.Members, treeAVIDs)
	if err != nil {
		log.Printf("workspaces: find the other members of the trees removed from %s: %v", workspaceID, err)
		return nil
	}
	return ids
}

// broadcastWorkspacesUpdated tells the clients to reload the workspaces, and the session
// tree too when inactive trees may have joined or left one: the tree response lists those,
// and "workspaces_updated" alone does not reload it.
func (s *Server) broadcastWorkspacesUpdated(inactiveTreesChanged bool) {
	if s.deps.StateMachine == nil {
		return
	}
	reason := "workspaces_updated"
	if inactiveTreesChanged {
		reason = "workspace_inactive_updated"
	}
	s.deps.StateMachine.BroadcastTreeUpdated(reason)
}

func hasRetainedMember(members []store.WorkspaceMember) bool {
	for _, m := range members {
		if m.LifecycleState == store.WorkspaceMemberLifecycleRetained {
			return true
		}
	}
	return false
}

func (s *Server) handleKeepInactiveWorkspaceTree(w http.ResponseWriter, r *http.Request) {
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
		MemberKeys   []string `json:"member_keys"`
		AVSessionIDs []string `json:"av_session_ids"`
	}
	if err := decodeJSONBody(r, &req, 256<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if len(req.MemberKeys) == 0 && len(req.AVSessionIDs) == 0 {
		writeJSONError(w, http.StatusBadRequest, "member_keys or av_session_ids is required")
		return
	}
	ws, err := s.deps.Store.SetWorkspaceMembersLifecycle(
		r.Context(),
		id,
		req.MemberKeys,
		req.AVSessionIDs,
		store.WorkspaceMemberLifecycleRetained,
	)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "workspace not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.broadcastWorkspacesUpdated(true)
	writeJSON(w, http.StatusOK, ws)
}
