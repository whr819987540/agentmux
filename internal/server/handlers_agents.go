package server

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/tmux"
	"github.com/whr-pc/agentmux/internal/tree"
)

// maxAgentDisplayNameRunes caps an agent session name written to AgentsView.
const maxAgentDisplayNameRunes = 200

// agentLookupTimeout bounds the AgentsView read that fills in agent names.
const agentLookupTimeout = 5 * time.Second

// sessionAgent is one agent (Claude / AGY) running in a pane of a tmux session.
type sessionAgent struct {
	PaneID      string `json:"pane_id"`
	WindowID    string `json:"window_id"`
	Active      bool   `json:"active"`
	AgentType   string `json:"agent_type"`
	ProfileID   string `json:"profile_id,omitempty"`
	AVSessionID string `json:"av_session_id,omitempty"`
	CWD         string `json:"cwd,omitempty"`
	// DisplayName is the name AgentsView shows: the user's rename, else the
	// agent's own session title. Empty when AgentsView has not indexed it.
	DisplayName  string `json:"display_name,omitempty"`
	FirstMessage string `json:"first_message,omitempty"`
	// DetectedTitle is the title read from the agent's local files.
	DetectedTitle string `json:"detected_title,omitempty"`
	// InAgentsView reports whether AgentsView knows the session; only those
	// can be renamed.
	InAgentsView bool `json:"in_agentsview"`
}

type sessionAgentsResponse struct {
	TmuxSessionID   string         `json:"tmux_session_id"`
	TmuxSessionName string         `json:"tmux_session_name"`
	Agents          []sessionAgent `json:"agents"`
	// AgentsViewError is set when AgentsView could not be read, so names are missing.
	AgentsViewError string `json:"agentsview_error,omitempty"`
}

// listTmuxSessionAgents finds every pane of the tmux session that runs an
// agent. ok is false when the tmux session does not exist.
func (s *Server) listTmuxSessionAgents(ctx context.Context, tmuxID string) (resp sessionAgentsResponse, ok bool, err error) {
	sessions, err := s.deps.Tmux.ListSessions(ctx)
	if err != nil {
		return resp, false, err
	}
	for _, ts := range sessions {
		if ts.ID == tmuxID {
			resp.TmuxSessionID = ts.ID
			resp.TmuxSessionName = ts.Name
			ok = true
			break
		}
	}
	if !ok {
		return resp, false, nil
	}
	panes, err := s.deps.Tmux.ListPanes(ctx)
	if err != nil {
		return resp, true, err
	}

	agents := []sessionAgent{}
	seenAV := make(map[string]bool)
	for _, p := range panes {
		if p.SessionID != tmuxID || s.deps.Registry == nil {
			continue
		}
		det, derr := s.deps.Registry.InspectPane(p.Command, p.PID, p.Title)
		if derr != nil || det == nil || !isContinuationAgentType(det.AgentType) {
			continue
		}
		avID := strings.TrimSpace(det.AVSessionID)
		if avID != "" {
			if seenAV[avID] {
				continue
			}
			seenAV[avID] = true
		}
		a := sessionAgent{
			PaneID:        p.PaneID,
			WindowID:      p.WindowID,
			Active:        p.WindowActive && p.PaneActive,
			AgentType:     det.AgentType,
			AVSessionID:   avID,
			CWD:           p.CWD,
			DetectedTitle: strings.TrimSpace(det.Title),
		}
		if det.Profile != nil {
			a.ProfileID = det.Profile.ID
		}
		agents = append(agents, a)
	}
	sort.SliceStable(agents, func(i, j int) bool {
		if agents[i].WindowID != agents[j].WindowID {
			return tree.NaturalLess(agents[i].WindowID, agents[j].WindowID)
		}
		return tree.NaturalLess(agents[i].PaneID, agents[j].PaneID)
	})

	var ids []string
	for _, a := range agents {
		if a.AVSessionID != "" {
			ids = append(ids, a.AVSessionID)
		}
	}
	if len(ids) > 0 && s.deps.AV != nil {
		avCtx, cancel := context.WithTimeout(ctx, agentLookupTimeout)
		found, aerr := s.deps.AV.GetSessionsByIDs(avCtx, ids)
		cancel()
		if aerr != nil {
			resp.AgentsViewError = aerr.Error()
		} else {
			byID := make(map[string]agentsview.Session, len(found))
			for _, sess := range found {
				if sess.DeletedAt == "" {
					byID[sess.ID] = sess
				}
			}
			for i := range agents {
				if sess, hit := byID[agents[i].AVSessionID]; hit {
					agents[i].InAgentsView = true
					agents[i].DisplayName = strings.TrimSpace(sess.DisplayName)
					if fm := strings.TrimSpace(sess.FirstMessage); fm != "" && !tree.IsSlashCommandTitle(fm) {
						agents[i].FirstMessage = clipRunes(fm, 120)
					}
				}
			}
		}
	}
	resp.Agents = agents
	return resp, true, nil
}

// handleListSessionAgents serves GET /api/sessions/{tmuxID}/agents: the agent
// sessions running in the tmux session's panes, with their AgentsView names.
func (s *Server) handleListSessionAgents(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tmux client unavailable")
		return
	}
	resp, ok, err := s.listTmuxSessionAgents(r.Context(), tmuxID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "tmux session not found")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type renameAgentSessionResponse struct {
	AVSessionID string `json:"av_session_id"`
	DisplayName string `json:"display_name"`
}

// handleRenameAgentSession serves PATCH /api/sessions/{tmuxID}/agent-name. It
// renames one agent session of the tmux session in AgentsView (its
// display_name). Only an agent that runs in one of this tmux session's panes
// can be renamed through here. An empty name clears the rename.
func (s *Server) handleRenameAgentSession(w http.ResponseWriter, r *http.Request) {
	tmuxID := r.PathValue("tmuxID")
	if err := tmux.ValidateTmuxID(tmuxID); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.deps.Tmux == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tmux client unavailable")
		return
	}
	if s.deps.AV == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "AgentsView client unavailable")
		return
	}

	var req struct {
		AVSessionID string `json:"av_session_id"`
		Name        string `json:"name"`
	}
	if err := decodeJSONBody(r, &req, 64<<10); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
		return
	}
	avID := strings.TrimSpace(req.AVSessionID)
	if avID == "" {
		writeJSONError(w, http.StatusBadRequest, "av_session_id is required")
		return
	}
	name := sanitizeAgentDisplayName(req.Name)

	ctx := r.Context()
	resp, ok, err := s.listTmuxSessionAgents(ctx, tmuxID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "tmux session not found")
		return
	}
	belongs := false
	for _, a := range resp.Agents {
		if a.AVSessionID == avID {
			belongs = true
			break
		}
	}
	if !belongs {
		writeJSONError(w, http.StatusNotFound, "agent session is not running in this tmux session")
		return
	}

	sess, err := s.deps.AV.RenameSession(ctx, avID, name)
	switch {
	case err == nil:
	case agentsview.IsNotFound(err):
		writeJSONError(w, http.StatusNotFound, "AgentsView has not indexed this agent session yet")
		return
	case agentsview.IsBadRequest(err):
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	default:
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	if s.deps.StateMachine != nil {
		s.deps.StateMachine.BroadcastTreeUpdated("agent_session_renamed")
	}
	out := renameAgentSessionResponse{AVSessionID: avID, DisplayName: name}
	if sess != nil {
		out.DisplayName = strings.TrimSpace(sess.DisplayName)
	}
	writeJSON(w, http.StatusOK, out)
}

// sanitizeAgentDisplayName folds line breaks and other control characters to
// spaces, collapses runs of whitespace and caps the length.
func sanitizeAgentDisplayName(name string) string {
	var b strings.Builder
	space := false
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			space = true
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	return clipRunes(b.String(), maxAgentDisplayNameRunes)
}

// clipRunes cuts s to at most max runes.
func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}
