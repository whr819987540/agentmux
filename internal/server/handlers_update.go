package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/whr-pc/agentmux/internal/updater"
	"github.com/whr-pc/agentmux/internal/version"
)

const updateCheckRequestTimeout = 20 * time.Second

func (s *Server) enrichedUpdateStatus(ctx context.Context, st updater.Status) updater.Status {
	if s.deps.Store != nil {
		if prefs, err := s.deps.Store.GetPreferences(ctx); err == nil {
			st.SkippedVersion = prefs.SkippedUpdateVersion
		}
	}
	return st
}

func (s *Server) handleGetUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if s.deps.Updater == nil {
		st := updater.Status{
			CurrentVersion:   version.Normalized(),
			State:            updater.StateIdle,
			CanSelfUpdate:    false,
			SelfUpdateReason: "updater not configured",
		}
		writeJSON(w, http.StatusOK, s.enrichedUpdateStatus(r.Context(), st))
		return
	}
	st := s.enrichedUpdateStatus(r.Context(), s.deps.Updater.Status())
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleCheckUpdate(w http.ResponseWriter, r *http.Request) {
	if s.deps.Updater == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	// Detach the check from the request: the result is shared state broadcast
	// to every client over SSE, so a user closing the page must not turn it into
	// a global "context canceled" error. The updater bounds the check itself;
	// the timeout here is a second, explicit guard.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), updateCheckRequestTimeout)
	defer cancel()
	st, err := s.deps.Updater.Check(ctx)
	st = s.enrichedUpdateStatus(ctx, st)
	if err != nil {
		if errors.Is(err, updater.ErrUpdateInProgress) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":  err.Error(),
				"status": st,
			})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":  err.Error(),
			"status": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleApplyUpdate(w http.ResponseWriter, r *http.Request) {
	if s.deps.Updater == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	var req struct {
		Version string `json:"version"`
	}
	if r.Body != nil {
		if err := decodeJSONBody(r, &req, 64<<10); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
	}

	st, err := s.deps.Updater.StartApply(req.Version)
	st = s.enrichedUpdateStatus(r.Context(), st)
	if err != nil {
		switch {
		case errors.Is(err, updater.ErrUpdateInProgress):
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":  err.Error(),
				"status": st,
			})
		case errors.Is(err, updater.ErrNoUpdateAvailable), errors.Is(err, updater.ErrVersionMismatch), errors.Is(err, updater.ErrSelfUpdateUnsupported):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

func (s *Server) handleSkipUpdate(w http.ResponseWriter, r *http.Request) {
	if s.deps.Store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "store unavailable")
		return
	}
	var req struct {
		Version string `json:"version"`
	}
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	ver := strings.TrimSpace(req.Version)
	if ver != "" {
		ver = updater.NormalizeTag(ver)
	}
	if _, err := s.deps.Store.UpdatePreferences(r.Context(), map[string]any{
		"skipped_update_version": ver,
	}); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var st updater.Status
	if s.deps.Updater != nil {
		st = s.deps.Updater.Status()
	} else {
		st = updater.Status{
			CurrentVersion: version.Normalized(),
			State:          updater.StateIdle,
		}
	}
	st.SkippedVersion = ver
	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastUpdateStatus(st)
	}
	writeJSON(w, http.StatusOK, st)
}
