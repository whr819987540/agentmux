package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/whr-pc/agentmux/internal/tmux"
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
		// Reserve the snapshot ticket before scanning so a poller snapshot applied
		// meanwhile is not rolled back by this one (R2-M-03).
		seq := s.deps.StateMachine.BeginLiveSnapshot()
		if live, err := s.deps.Builder.ScanLiveSessions(r.Context()); err == nil {
			s.deps.StateMachine.SyncLiveSessionsAt(seq, live)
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

func (s *Server) handleSetHighlightSession(w http.ResponseWriter, r *http.Request) {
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
		NodeKey     string `json:"node_key"`
		Highlighted *bool  `json:"highlighted"`
	}
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	if req.Highlighted == nil {
		writeJSONError(w, http.StatusBadRequest, "highlighted boolean is required")
		return
	}
	unread, curState, curHighlighted, changed, found := s.deps.StateMachine.SetHighlighted(r.Context(), req.NodeKey, tmuxID, *req.Highlighted)
	if !found && s.deps.Builder != nil {
		// Reserve the snapshot ticket before scanning so a poller snapshot applied
		// meanwhile is not rolled back by this one (R2-M-03).
		seq := s.deps.StateMachine.BeginLiveSnapshot()
		if live, err := s.deps.Builder.ScanLiveSessions(r.Context()); err == nil {
			s.deps.StateMachine.SyncLiveSessionsAt(seq, live)
			unread, curState, curHighlighted, changed, found = s.deps.StateMachine.SetHighlighted(r.Context(), req.NodeKey, tmuxID, *req.Highlighted)
		}
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "live session not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"changed":      changed,
		"highlighted":  curHighlighted,
		"state":        curState,
		"unread_count": unread,
	})
}

// maxHookPayloadBytes bounds one hook event. PostToolUse carries the tool's whole
// output, e.g. an image as base64, so events over the former 1 MiB limit are normal
// (R4-server-06). Only loopback requests get here (authMiddleware).
const maxHookPayloadBytes = 16 << 20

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

	// Require a JSON body: browsers can only send application/json cross-origin
	// after a CORS preflight, which AgentMux never grants, so a page cannot use a
	// "simple" text/plain or form POST to forge hook events (R2-L-02).
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeJSONError(w, http.StatusUnsupportedMediaType, "hooks require Content-Type: application/json")
		return
	}

	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHookPayloadBytes))
	if isBodyTooLarge(err) {
		writeJSONError(w, http.StatusRequestEntityTooLarge, "hook payload too large (max 16 MiB)")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read hook payload")
		return
	}
	sig, err := prov.ParseHook(payload)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.hooks.note(agent, s.now())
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
	// Bound every frame write: a client that stops reading must not pin this handler
	// in a blocked Write while its subscription overflows (R2-L-11). Ignored where
	// the ResponseWriter does not support deadlines.
	armWriteDeadline := func() {
		_ = rc.SetWriteDeadline(time.Now().Add(sseWriteTimeout))
	}

	_, ch, cancel := s.deps.StateMachine.Subscribe()
	defer cancel()

	// Commit the response headers and a first chunk BEFORE building the tree:
	// net/http sends no headers until the first Write/Flush, and Build may spend
	// many seconds in serial AgentsView requests. Clients with a response-header
	// timeout (desktop: 20s) would otherwise give up and reconnect forever,
	// triggering a fresh Build each time. An SSE comment line is ignored by
	// EventSource and by the desktop parser. Events published meanwhile stay
	// queued on ch and are delivered after the snapshot, as before.
	armWriteDeadline()
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, ": connected\n\n"); err != nil {
		return
	}
	flush()

	// Build initial snapshot if Builder is available; degrade cleanly to a
	// states-only snapshot if it is missing, fails, or exceeds the time budget.
	// A client that does not use the tree (desktop notifications) asks for tree=0 and
	// gets the states at once. Right after a start they are not known yet: a snapshot
	// without them would make that client forget which sessions were waiting, so the
	// scan that comes with Build is still needed then.
	withTree := r.URL.Query().Get("tree") != "0"
	snapshot := map[string]any{
		"states":       s.deps.StateMachine.SnapshotStates(),
		"unread_count": s.deps.StateMachine.UnreadCount(),
	}
	if s.deps.Builder != nil && (withTree || !s.deps.StateMachine.LiveSynced()) {
		buildCtx, buildCancel := context.WithTimeout(r.Context(), sseSnapshotBuildTimeout)
		res, err := s.deps.Builder.Build(buildCtx, false)
		buildCancel()
		if err == nil && res != nil && res.Tree != nil {
			if withTree {
				snapshot["tree"] = res.Tree // shared with other callers: read-only (R3-M-28)
			}
			snapshot["states"] = s.deps.StateMachine.SnapshotStates()
			snapshot["unread_count"] = res.Tree.UnreadCount
		} else if err != nil && r.Context().Err() == nil {
			log.Printf("sse: initial tree snapshot unavailable, sending states only: %v", err)
			snapshot["states"] = s.deps.StateMachine.SnapshotStates()
			snapshot["unread_count"] = s.deps.StateMachine.UnreadCount()
		}
	}
	if r.Context().Err() != nil {
		return
	}
	armWriteDeadline()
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
				// The state machine dropped this subscriber because it fell too far
				// behind: end the stream so the client reconnects and gets a fresh
				// snapshot instead of silently missing events (R2-L-11).
				return
			}
			armWriteDeadline()
			payload, err := evt.EncodedData()
			if err != nil {
				return
			}
			if err := writeSSEPayload(w, evt.Event, payload); err != nil {
				return
			}
			flush()
		}
	}
}

// sseWriteTimeout bounds each SSE frame write (including its flush).
var sseWriteTimeout = 15 * time.Second

// sseSnapshotBuildTimeout bounds the tree Build behind the initial SSE
// snapshot so a slow AgentsView cannot stall the stream indefinitely.
var sseSnapshotBuildTimeout = 10 * time.Second

func writeSSEFrame(w io.Writer, eventName string, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return writeSSEPayload(w, eventName, payload)
}

// writeSSEPayload writes one SSE frame whose data is already JSON.
func writeSSEPayload(w io.Writer, eventName string, payload []byte) error {
	if eventName != "" {
		if _, err := fmt.Fprintf(w, "event: %s\n", eventName); err != nil {
			return err
		}
	}
	_, err := fmt.Fprintf(w, "data: %s\n\n", payload)
	return err
}
