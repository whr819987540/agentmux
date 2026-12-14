package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/whr-pc/agentmux/internal/agentsview"
)

const (
	// transcriptDefaultLimit / transcriptMaxLimit bound one transcript page, in
	// AgentsView messages (before system rows are dropped).
	transcriptDefaultLimit = 40
	transcriptMaxLimit     = 100
	// transcriptMaxRounds bounds how many AgentsView pages one request reads
	// while every message it gets back is a system row.
	transcriptMaxRounds = 3
	transcriptTimeout   = 15 * time.Second
	maxAVSessionIDLen   = 256
)

type transcriptResponse struct {
	SessionID string                         `json:"session_id"`
	Messages  []agentsview.TranscriptMessage `json:"messages"`
	// HasMore reports whether older messages exist; read them with
	// before=NextBefore.
	HasMore    bool `json:"has_more"`
	NextBefore int  `json:"next_before"`
}

// handleGetTranscript serves GET /api/transcript?id=<AgentsView session ID>
// [&before=<ordinal>][&limit=<n>]: one page of the session's transcript, oldest
// first, read from AgentsView. Without before it is the newest page. The web
// UI shows it for sessions whose tmux terminal is gone (ghost nodes).
func (s *Server) handleGetTranscript(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := strings.TrimSpace(q.Get("id"))
	if !validAVSessionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid AgentsView session id")
		return
	}
	limit := transcriptDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeJSONError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = min(n, transcriptMaxLimit)
	}
	var before *int
	if raw := q.Get("before"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeJSONError(w, http.StatusBadRequest, "before must be a non-negative integer")
			return
		}
		before = &n
	}
	if s.deps.AV == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "AgentsView client unavailable")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), transcriptTimeout)
	defer cancel()
	resp, err := readTranscript(ctx, s.deps.AV, id, before, limit)
	switch {
	case err == nil:
	case agentsview.IsNotFound(err):
		writeJSONError(w, http.StatusNotFound, "AgentsView has no session with this id")
		return
	default:
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// readTranscript reads pages from AgentsView, newest first, until one holds a
// message the transcript shows or the session has no older messages.
func readTranscript(ctx context.Context, av agentsview.Client, id string, before *int, limit int) (transcriptResponse, error) {
	resp := transcriptResponse{SessionID: id, Messages: []agentsview.TranscriptMessage{}}
	for round := 0; round < transcriptMaxRounds; round++ {
		raw, err := av.GetMessages(ctx, id, agentsview.MessageQuery{Before: before, Limit: limit})
		// A page holding a huge tool result can exceed the client's cap: retry
		// with fewer messages (40 -> 10 -> 2 -> 1).
		for errors.Is(err, agentsview.ErrResponseTooLarge) && limit > 1 {
			limit = max(1, limit/4)
			raw, err = av.GetMessages(ctx, id, agentsview.MessageQuery{Before: before, Limit: limit})
		}
		if err != nil {
			return resp, err
		}
		if len(raw) == 0 {
			resp.HasMore = false
			return resp, nil
		}
		// AgentsView returns the page newest first; the transcript reads
		// oldest first.
		oldest := raw[0].Ordinal
		asc := make([]agentsview.Message, len(raw))
		for i, m := range raw {
			asc[len(raw)-1-i] = m
			oldest = min(oldest, m.Ordinal)
		}
		resp.NextBefore = oldest
		resp.HasMore = len(raw) >= limit && oldest > 0
		resp.Messages = agentsview.BuildTranscript(asc)
		if len(resp.Messages) > 0 || !resp.HasMore {
			return resp, nil
		}
		next := oldest
		before = &next
	}
	return resp, nil
}

// validAVSessionID accepts what AgentsView uses as session IDs ("uuid",
// "provider:uuid", "agent-<hex>"): printable, no whitespace, bounded length.
func validAVSessionID(id string) bool {
	if id == "" || len(id) > maxAVSessionIDLen {
		return false
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) || r == '/' || r == '\\' {
			return false
		}
	}
	return true
}
