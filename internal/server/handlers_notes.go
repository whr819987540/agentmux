package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
)

// Request body limit for note writes: the content limit plus room for JSON
// escaping and the other fields.
const maxNoteRequestBytes = 2*store.MaxNoteBytes + 64<<10

type noteAnchorRequest struct {
	AVSessionID   string `json:"av_session_id"`
	TmuxSessionID string `json:"tmux_session_id"`
	TmuxCreatedAt int64  `json:"tmux_created_at"`
	Title         string `json:"title"`
}

func (a noteAnchorRequest) toStore() store.NoteAnchor {
	return store.NoteAnchor{
		AVSessionID:   a.AVSessionID,
		TmuxSessionID: a.TmuxSessionID,
		TmuxCreatedAt: a.TmuxCreatedAt,
		Title:         a.Title,
	}
}

func (s *Server) broadcastNotesUpdated(reason, noteID string, revision int64, clientID string) {
	if s.deps.StateMachine == nil {
		return
	}
	s.deps.StateMachine.BroadcastNotesUpdated(state.NotesUpdatedPayload{
		Reason:   reason,
		NoteID:   noteID,
		Revision: revision,
		ClientID: strings.TrimSpace(clientID),
	})
}

func writeNoteStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeJSONError(w, http.StatusNotFound, "note not found")
	case errors.Is(err, store.ErrNoteTooLarge):
		writeJSONError(w, http.StatusRequestEntityTooLarge, "note content too large (max 1 MiB)")
	case errors.Is(err, store.ErrNoteAnchorRequired):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		writeJSONError(w, http.StatusInternalServerError, err.Error())
	}
}

func (s *Server) handleListNotes(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSON(w, http.StatusOK, map[string]any{"notes": []store.NoteMeta{}})
		return
	}
	notes, err := s.deps.Store.ListNotes(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"notes": notes})
}

func (s *Server) handleGetNote(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	note, err := s.deps.Store.GetNote(r.Context(), strings.TrimSpace(r.PathValue("id")))
	if err != nil {
		writeNoteStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, note)
}

func (s *Server) handleCreateNote(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Anchor   noteAnchorRequest `json:"anchor"`
		Title    string            `json:"title"`
		Content  string            `json:"content"`
		ClientID string            `json:"client_id"`
	}
	if err := decodeJSONBody(r, &req, maxNoteRequestBytes); err != nil {
		if isBodyTooLarge(err) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	note, err := s.deps.Store.CreateNote(r.Context(), req.Anchor.toStore(), req.Title, req.Content)
	if err != nil {
		writeNoteStoreError(w, err)
		return
	}
	s.broadcastNotesUpdated("created", note.ID, note.Revision, req.ClientID)
	writeJSON(w, http.StatusCreated, note)
}

func (s *Server) handleUpdateNote(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		BaseRevision *int64             `json:"base_revision"`
		Title        *string            `json:"title"`
		Content      *string            `json:"content"`
		Anchor       *noteAnchorRequest `json:"anchor"`
		ClientID     string             `json:"client_id"`
	}
	if err := decodeJSONBody(r, &req, maxNoteRequestBytes); err != nil {
		if isBodyTooLarge(err) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if req.BaseRevision == nil {
		writeJSONError(w, http.StatusBadRequest, "base_revision is required")
		return
	}
	patch := store.NotePatch{Title: req.Title, Content: req.Content}
	if req.Anchor != nil {
		a := req.Anchor.toStore()
		patch.Anchor = &a
	}
	note, err := s.deps.Store.UpdateNote(r.Context(), id, *req.BaseRevision, patch)
	if errors.Is(err, store.ErrNoteConflict) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":   "note was changed elsewhere",
			"current": note,
		})
		return
	}
	if err != nil {
		writeNoteStoreError(w, err)
		return
	}
	reason := "updated"
	if req.Anchor != nil {
		reason = "reanchored"
	}
	s.broadcastNotesUpdated(reason, note.ID, note.Revision, req.ClientID)
	writeJSON(w, http.StatusOK, note)
}

func (s *Server) handleDeleteNote(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if err := s.deps.Store.DeleteNote(r.Context(), id); err != nil {
		writeNoteStoreError(w, err)
		return
	}
	s.broadcastNotesUpdated("deleted", id, 0, r.URL.Query().Get("client_id"))
	w.WriteHeader(http.StatusNoContent)
}
