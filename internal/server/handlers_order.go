package server

import (
	"errors"
	"net/http"

	"github.com/whr-pc/agentmux/internal/tree"
)

const maxReorderRequestBytes = 16 << 10

func writeReorderResult(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, tree.ErrOrderNodeNotFound):
		writeJSONError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, tree.ErrNotSiblings):
		writeJSONError(w, http.StatusConflict, err.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	}
}

// handleReorderSession moves a session directly before or after one of its siblings.
func (s *Server) handleReorderSession(w http.ResponseWriter, r *http.Request) {
	if s.deps.Builder == nil || s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tree builder unavailable")
		return
	}
	var req struct {
		NodeKey   string `json:"node_key"`
		TargetKey string `json:"target_key"`
		Placement string `json:"placement"`
	}
	if err := decodeJSONBody(r, &req, maxReorderRequestBytes); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if req.NodeKey == "" || req.TargetKey == "" || (req.Placement != "before" && req.Placement != "after") {
		writeJSONError(w, http.StatusBadRequest, `node_key, target_key and placement ("before" or "after") are required`)
		return
	}
	writeReorderResult(w, s.deps.Builder.MoveSibling(r.Context(), req.NodeKey, req.TargetKey, req.Placement == "before"))
}

// handleResetSessionOrder puts a session and its siblings back to the default order.
func (s *Server) handleResetSessionOrder(w http.ResponseWriter, r *http.Request) {
	if s.deps.Builder == nil || s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tree builder unavailable")
		return
	}
	var req struct {
		NodeKey string `json:"node_key"`
	}
	if err := decodeJSONBody(r, &req, maxReorderRequestBytes); err != nil || req.NodeKey == "" {
		writeJSONError(w, http.StatusBadRequest, "node_key is required")
		return
	}
	writeReorderResult(w, s.deps.Builder.ResetSiblingOrder(r.Context(), req.NodeKey))
}
