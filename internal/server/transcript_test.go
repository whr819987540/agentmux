package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
)

func decodeTranscript(t *testing.T, body []byte) transcriptResponse {
	t.Helper()
	var out transcriptResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode transcript: %v (%s)", err, body)
	}
	return out
}

func TestTranscript_PagesOldestFirst(t *testing.T) {
	env := setupTestEnv(t)
	var rows []agentsview.Message
	for i := 0; i < 7; i++ {
		rows = append(rows, agentsview.Message{Ordinal: i, Role: "user", Content: fmt.Sprintf("m%d", i)})
	}
	env.av.messages = map[string][]agentsview.Message{"claude:abc": rows}

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=claude:abc&limit=3", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	page := decodeTranscript(t, rec.Body.Bytes())
	if page.SessionID != "claude:abc" || !page.HasMore || page.NextBefore != 4 {
		t.Fatalf("page meta = %+v", page)
	}
	if len(page.Messages) != 3 || page.Messages[0].Ordinal != 4 || page.Messages[2].Ordinal != 6 {
		t.Fatalf("newest page not oldest-first: %+v", page.Messages)
	}

	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=claude:abc&limit=3&before=1", env.token, nil)
	page = decodeTranscript(t, rec.Body.Bytes())
	if rec.Code != http.StatusOK || page.HasMore || len(page.Messages) != 1 || page.Messages[0].Ordinal != 0 {
		t.Fatalf("last page = %d %+v", rec.Code, page)
	}
}

func TestTranscript_SkipsPagesOfSystemRows(t *testing.T) {
	env := setupTestEnv(t)
	rows := []agentsview.Message{{Ordinal: 0, Role: "user", Content: "first prompt"}}
	for i := 1; i <= 4; i++ {
		rows = append(rows, agentsview.Message{Ordinal: i, Role: "user", Content: "hook", IsSystem: true})
	}
	env.av.messages = map[string][]agentsview.Message{"s1": rows}

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=s1&limit=2", env.token, nil)
	page := decodeTranscript(t, rec.Body.Bytes())
	if rec.Code != http.StatusOK || len(page.Messages) != 1 || page.Messages[0].Ordinal != 0 || page.HasMore {
		t.Fatalf("got %d %+v", rec.Code, page)
	}
	if n := len(env.av.msgCalls); n != 3 {
		t.Fatalf("AgentsView pages read = %d, want 3", n)
	}
}

func TestTranscript_Errors(t *testing.T) {
	env := setupTestEnv(t)
	env.av.messages = map[string][]agentsview.Message{}

	cases := []struct {
		target string
		want   int
	}{
		{"/api/transcript", http.StatusBadRequest},
		{"/api/transcript?id=a%20b", http.StatusBadRequest},
		{"/api/transcript?id=a%2Fb", http.StatusBadRequest},
		{"/api/transcript?id=s1&limit=0", http.StatusBadRequest},
		{"/api/transcript?id=s1&limit=x", http.StatusBadRequest},
		{"/api/transcript?id=s1&before=-1", http.StatusBadRequest},
		{"/api/transcript?id=missing", http.StatusNotFound},
	}
	for _, tc := range cases {
		rec := doAuthReq(t, env.handler, http.MethodGet, tc.target, env.token, nil)
		if rec.Code != tc.want {
			t.Errorf("%s: status %d, want %d (%s)", tc.target, rec.Code, tc.want, rec.Body)
		}
	}

	env.av.messagesErr = errors.New("connection refused")
	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=s1", env.token, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("AgentsView down: status %d", rec.Code)
	}

	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=s1", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: status %d", rec.Code)
	}
}

func TestTranscript_LimitIsCapped(t *testing.T) {
	env := setupTestEnv(t)
	env.av.messages = map[string][]agentsview.Message{"s1": {{Ordinal: 0, Role: "user", Content: "x"}}}
	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=s1&limit=5000", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	if got := env.av.msgCalls[0].Limit; got != transcriptMaxLimit {
		t.Fatalf("limit sent to AgentsView = %d, want %d", got, transcriptMaxLimit)
	}
}

func TestTranscript_ShrinksPageWhenAgentsViewAnswerIsTooLarge(t *testing.T) {
	env := setupTestEnv(t)
	var rows []agentsview.Message
	for i := 0; i < 50; i++ {
		rows = append(rows, agentsview.Message{Ordinal: i, Role: "user", Content: fmt.Sprintf("m%d", i)})
	}
	env.av.messages = map[string][]agentsview.Message{"big": rows}
	env.av.tooLargeAbove = 2

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=big", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	page := decodeTranscript(t, rec.Body.Bytes())
	if len(page.Messages) != 2 || page.Messages[1].Ordinal != 49 || !page.HasMore || page.NextBefore != 48 {
		t.Fatalf("page = %+v", page)
	}
	var limits []int
	for _, c := range env.av.msgCalls {
		limits = append(limits, c.Limit)
	}
	if fmt.Sprint(limits) != "[40 10 2]" {
		t.Fatalf("limits tried = %v", limits)
	}

	// Even one message is too large: the error reaches the client.
	env.av.tooLargeAbove = 0
	env.av.messagesErr = fmt.Errorf("%w: test", agentsview.ErrResponseTooLarge)
	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/transcript?id=big", env.token, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status %d", rec.Code)
	}
}
