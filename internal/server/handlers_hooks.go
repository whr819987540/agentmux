package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
)

func (s *Server) handlePostFocus(w http.ResponseWriter, r *http.Request) {
	if s.deps.StateMachine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "state machine unavailable")
		return
	}
	var req struct {
		ClientID      string `json:"client_id"`
		NodeKey       string `json:"node_key"`
		TmuxSessionID string `json:"tmux_session_id"`
		Clear         bool   `json:"clear"`
	}
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if req.Clear || (strings.TrimSpace(req.NodeKey) == "" && strings.TrimSpace(req.TmuxSessionID) == "") {
		s.deps.StateMachine.ClearFocus(req.ClientID)
		writeJSON(w, http.StatusOK, map[string]any{
			"unread_count": s.deps.StateMachine.UnreadCount(),
			"state":        "",
		})
		return
	}
	unread, curState := s.deps.StateMachine.SetFocus(r.Context(), req.ClientID, req.NodeKey, req.TmuxSessionID)
	writeJSON(w, http.StatusOK, map[string]any{
		"unread_count": unread,
		"state":        curState,
	})
}

func (s *Server) handleDeleteFocus(w http.ResponseWriter, r *http.Request) {
	if s.deps.StateMachine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "state machine unavailable")
		return
	}
	clientID := strings.TrimSpace(r.URL.Query().Get("client_id"))
	if clientID == "" && r.Body != nil {
		var req struct {
			ClientID string `json:"client_id"`
		}
		if err := decodeJSONBody(r, &req, 64<<10); err == nil {
			clientID = strings.TrimSpace(req.ClientID)
		}
	}
	s.deps.StateMachine.ClearFocus(clientID)
	writeJSON(w, http.StatusOK, map[string]any{
		"unread_count": s.deps.StateMachine.UnreadCount(),
		"state":        "",
	})
}

func (s *Server) handleJumpNext(w http.ResponseWriter, _ *http.Request) {
	if s.deps.StateMachine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "state machine unavailable")
		return
	}
	target := s.deps.StateMachine.JumpNext()
	if target == nil {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, target)
}

func (s *Server) handleClearPendingSession(w http.ResponseWriter, r *http.Request) {
	if s.deps.StateMachine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "state machine unavailable")
		return
	}
	tmuxID := strings.TrimSpace(r.PathValue("tmuxID"))
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		NodeKey string `json:"node_key"`
	}
	if r.Body != nil {
		if err := decodeJSONBody(r, &req, 64<<10); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
	}
	unread, curState, cleared := s.deps.StateMachine.ClearPending(r.Context(), req.NodeKey, tmuxID)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"cleared":      cleared,
		"state":        curState,
		"unread_count": unread,
	})
}

func (s *Server) handleMarkUnreadSession(w http.ResponseWriter, r *http.Request) {
	if s.deps.StateMachine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "state machine unavailable")
		return
	}
	tmuxID := strings.TrimSpace(r.PathValue("tmuxID"))
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		NodeKey string `json:"node_key"`
	}
	if r.Body != nil {
		if err := decodeJSONBody(r, &req, 64<<10); err != nil && !errors.Is(err, io.EOF) {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
	}
	unread, curState, unreadDone, marked, found := s.deps.StateMachine.MarkUnread(r.Context(), req.NodeKey, tmuxID)
	if !found && s.deps.Builder != nil {
		if live, err := s.deps.Builder.ScanLiveSessions(r.Context()); err == nil {
			s.deps.StateMachine.SyncLiveSessions(live)
			unread, curState, unreadDone, marked, found = s.deps.StateMachine.MarkUnread(r.Context(), req.NodeKey, tmuxID)
		}
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "live session not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"marked":       marked,
		"state":        curState,
		"unread_done":  unreadDone,
		"unread_count": unread,
	})
}

func (s *Server) handlePostHook(w http.ResponseWriter, r *http.Request) {
	agent := strings.TrimSpace(r.PathValue("agent"))
	if agent == "" || s.deps.Registry == nil {
		writeJSONError(w, http.StatusNotFound, "unknown agent provider")
		return
	}
	prov, ok := s.deps.Registry.Get(agent)
	if !ok {
		writeJSONError(w, http.StatusNotFound, fmt.Sprintf("unknown agent provider %q", agent))
		return
	}

	payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read hook payload")
		return
	}
	sig, err := prov.ParseHook(payload)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if sig != nil {
		if sig.TmuxPaneID == "" {
			paneHint := strings.TrimSpace(r.Header.Get("X-Tmux-Pane"))
			if paneHint == "" {
				paneHint = strings.TrimSpace(r.URL.Query().Get("tmux_pane"))
			}
			if paneHint != "" && tmux.ValidatePaneID(paneHint) == nil {
				sig.TmuxPaneID = paneHint
			}
		}
		if sig.TmuxSessionID == "" {
			sessHint := strings.TrimSpace(r.Header.Get("X-Tmux-Session-Id"))
			if sessHint == "" {
				sessHint = strings.TrimSpace(r.URL.Query().Get("tmux_session_id"))
			}
			if sessHint != "" && tmux.ValidateTmuxID(sessHint) == nil {
				sig.TmuxSessionID = sessHint
			}
		}
	}
	if s.deps.StateMachine != nil {
		if err := s.deps.StateMachine.HandleHook(r.Context(), sig); err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	if s.deps.StateMachine == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "state machine unavailable")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	rc := http.NewResponseController(w)
	flush := func() {
		if err := rc.Flush(); err != nil {
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		}
	}

	_, ch, cancel := s.deps.StateMachine.Subscribe()
	defer cancel()

	// Build initial snapshot if Builder is available; degrade cleanly to states-only snapshot if not.
	snapshot := map[string]any{
		"states":       s.deps.StateMachine.SnapshotStates(),
		"unread_count": s.deps.StateMachine.UnreadCount(),
	}
	if s.deps.Builder != nil {
		if res, err := s.deps.Builder.Build(r.Context(), false); err == nil && res != nil && res.Tree != nil {
			if res.Tree.Roots == nil {
				res.Tree.Roots = []*tree.TreeNode{}
			}
			snapshot["tree"] = res.Tree
			snapshot["states"] = s.deps.StateMachine.SnapshotStates()
			snapshot["unread_count"] = res.Tree.UnreadCount
		}
	}
	if err := writeSSEFrame(w, "snapshot", snapshot); err != nil {
		return
	}
	flush()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case evt, ok := <-ch:
			if !ok {
				return
			}
			if err := writeSSEFrame(w, evt.Event, evt.Data); err != nil {
				return
			}
			flush()
		}
	}
}

func writeSSEFrame(w io.Writer, eventName string, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if eventName != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", eventName); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", payload)
	return err
}
