package agentsview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sessionsBatchChunkSize = 25
	sessionsBatchLimit     = 250

	// defaultCacheTTL is how long sessions (and IDs AgentsView does not know) are
	// reused. The poller asks for every live session every 2 s; AgentsView-side
	// changes (a rename in AgentsView, a newly ingested session) show up within this
	// time, and AgentMux's own writes invalidate the entries they touch (R3-M-25).
	defaultCacheTTL = 15 * time.Second
)

type Session struct {
	ID               string `json:"id"`
	Project          string `json:"project"`
	Machine          string `json:"machine,omitempty"`
	Agent            string `json:"agent"`
	FirstMessage     string `json:"first_message,omitempty"`
	DisplayName      string `json:"display_name,omitempty"`
	StartedAt        string `json:"started_at,omitempty"`
	EndedAt          string `json:"ended_at,omitempty"`
	MessageCount     int    `json:"message_count"`
	ParentSessionID  string `json:"parent_session_id,omitempty"`
	RelationshipType string `json:"relationship_type,omitempty"`
	CWD              string `json:"cwd,omitempty"`
	DeletedAt        string `json:"deleted_at,omitempty"`
}

type Continuation struct {
	SessionID         string `json:"session_id"`
	PreviousSessionID string `json:"previous_session_id"`
	CreatedAt         string `json:"created_at,omitempty"`
	UpdatedAt         string `json:"updated_at,omitempty"`
}

type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("agentsview HTTP %d: %s", e.StatusCode, e.Message)
	}
	return fmt.Sprintf("agentsview HTTP %d", e.StatusCode)
}

func (e *APIError) IsNotFound() bool {
	return e.StatusCode == http.StatusNotFound
}

func (e *APIError) IsBadRequest() bool {
	return e.StatusCode == http.StatusBadRequest
}

func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.IsNotFound()
}

func IsBadRequest(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.IsBadRequest()
}

type Client interface {
	GetSessionsByIDs(ctx context.Context, ids []string) ([]Session, error)
	GetSession(ctx context.Context, id string) (*Session, error)
	GetContinuations(ctx context.Context) ([]Continuation, error)
	PutContinuation(ctx context.Context, sessionID, previousSessionID string) error
	DeleteContinuation(ctx context.Context, sessionID string) error
	// RenameSession sets the session's display name in AgentsView. An empty
	// name clears the override, so AgentsView shows the agent's own title again.
	RenameSession(ctx context.Context, sessionID, displayName string) (*Session, error)
	// GetMessages reads one page of a session's transcript, newest first.
	GetMessages(ctx context.Context, sessionID string, q MessageQuery) ([]Message, error)
	InvalidateCache()
}

// AgentDirsReader is implemented by clients that can tell which directories
// AgentsView watches per agent (GET /api/v1/settings, agent_dirs). It is optional:
// callers type-assert for it.
type AgentDirsReader interface {
	// GetAgentDirs maps AgentsView's agent names ("claude", "antigravity-cli", ...)
	// to the directories it watches for them.
	GetAgentDirs(ctx context.Context) (map[string][]string, error)
}

// ChildSessionsReader is implemented by clients that can list direct native
// children of a session (GET /api/v1/sessions/{id}/children). It is optional:
// callers type-assert for it.
type ChildSessionsReader interface {
	GetChildSessions(ctx context.Context, parentID string) ([]Session, error)
}

// UnknownCacheInvalidator clears negative ("unknown ID") cache entries so
// callers reconstructing newly-exited sessions can bypass a stale negative
// cache hit without evicting positive session metadata. It is optional:
// callers type-assert for it.
type UnknownCacheInvalidator interface {
	InvalidateUnknown(ids []string)
}

// agentDirsTTL: how long GetAgentDirs reuses an answer. The directories change only
// when the user edits AgentsView's configuration.
const agentDirsTTL = 30 * time.Second

// MessageQuery selects one page of GET /api/v1/sessions/{id}/messages, read
// newest first (direction=desc).
type MessageQuery struct {
	// Before, when set, returns only messages with an ordinal below it; nil
	// starts at the newest message.
	Before *int
	// Limit caps the page; AgentsView clamps it to 1..1000 (default 100).
	Limit int
}

// Message is one transcript row as GET /api/v1/sessions/{id}/messages returns
// it. Content carries AgentsView's inline renderings: "[Thinking]…[/Thinking]"
// blocks and one "[Tool: label]" block per tool call (see transcript.go).
type Message struct {
	Ordinal           int        `json:"ordinal"`
	Role              string     `json:"role"`
	Content           string     `json:"content"`
	ThinkingText      string     `json:"thinking_text,omitempty"`
	Timestamp         string     `json:"timestamp,omitempty"`
	HasThinking       bool       `json:"has_thinking"`
	HasToolUse        bool       `json:"has_tool_use"`
	IsSystem          bool       `json:"is_system"`
	SourceType        string     `json:"source_type,omitempty"`
	SourceSubtype     string     `json:"source_subtype,omitempty"`
	IsCompactBoundary bool       `json:"is_compact_boundary,omitempty"`
	ToolCalls         []ToolCall `json:"tool_calls,omitempty"`
}

// ToolCall is the part of AgentsView's structured tool call AgentMux reads.
type ToolCall struct {
	ToolName  string `json:"tool_name"`
	Category  string `json:"category,omitempty"`
	InputJSON string `json:"input_json,omitempty"`
}

type HTTPClient struct {
	baseURL    string
	token      string
	httpClient *http.Client
	nowFn      func() time.Time

	mu                 sync.RWMutex
	cacheTTL           time.Duration
	sessionsCache      map[string]cachedSession
	continuationsCache *cachedContinuations
	childrenCache      map[string]cachedChildren
	// unknownCache holds requested IDs AgentsView did not return, until their expiry
	// (R3-M-25: without it each unknown ID was requested again on every poll).
	unknownCache map[string]time.Time

	agentDirs        map[string][]string
	agentDirsExpires time.Time
}

type cachedSession struct {
	sess      Session
	expiresAt time.Time
}

type cachedContinuations struct {
	items     []Continuation
	expiresAt time.Time
}

type cachedChildren struct {
	items     []Session
	expiresAt time.Time
}

func NewClient(baseURL, token string) *HTTPClient {
	return &HTTPClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		httpClient: &http.Client{
			Timeout: 10 * time.Second,
		},
		nowFn:         time.Now,
		cacheTTL:      defaultCacheTTL,
		sessionsCache: make(map[string]cachedSession),
		childrenCache: make(map[string]cachedChildren),
		unknownCache:  make(map[string]time.Time),
	}
}

func (c *HTTPClient) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *HTTPClient) evictExpiredSessionsLocked(now time.Time) {
	for id, entry := range c.sessionsCache {
		if !now.Before(entry.expiresAt) {
			delete(c.sessionsCache, id)
		}
	}
	for id, entry := range c.childrenCache {
		if !now.Before(entry.expiresAt) {
			delete(c.childrenCache, id)
		}
	}
	for id, exp := range c.unknownCache {
		if !now.Before(exp) {
			delete(c.unknownCache, id)
		}
	}
}

func (c *HTTPClient) SetCacheTTL(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cacheTTL = d
	if d <= 0 {
		c.sessionsCache = make(map[string]cachedSession)
		c.childrenCache = make(map[string]cachedChildren)
		c.unknownCache = make(map[string]time.Time)
		c.continuationsCache = nil
	}
}

func (c *HTTPClient) InvalidateCache() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionsCache = make(map[string]cachedSession)
	c.childrenCache = make(map[string]cachedChildren)
	c.unknownCache = make(map[string]time.Time)
	c.continuationsCache = nil
}

// InvalidateUnknown evicts specific negative-cache entries so freshly-exited
// sessions that were polled before AgentsView finished indexing them are
// re-fetched immediately instead of waiting for cacheTTL.
func (c *HTTPClient) InvalidateUnknown(ids []string) {
	if len(ids) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, raw := range ids {
		if id := strings.TrimSpace(raw); id != "" {
			delete(c.unknownCache, id)
		}
	}
}

// invalidateContinuation forgets what a continuation write can change: the
// continuation list and the sessions involved (R3-L-24: a successful PUT used to
// drop every cached session, so the next poll fetched all of them again).
func (c *HTTPClient) invalidateContinuation(ids ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.continuationsCache = nil
	for _, id := range ids {
		delete(c.sessionsCache, id)
		delete(c.childrenCache, id)
		delete(c.unknownCache, id)
	}
}

func (c *HTTPClient) doRequest(ctx context.Context, method, reqURL string, body any) ([]byte, int, error) {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("agentsview %s %s: %w", method, reqURL, err)
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read response: %w", err)
	}
	return respBytes, resp.StatusCode, nil
}

func parseAPIError(status int, body []byte) error {
	var parsed struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &parsed) == nil {
		if parsed.Error != "" {
			msg = parsed.Error
		} else if parsed.Message != "" {
			msg = parsed.Message
		}
	}
	return &APIError{StatusCode: status, Message: msg}
}

func (c *HTTPClient) GetSessionsByIDs(ctx context.Context, ids []string) ([]Session, error) {
	if len(ids) == 0 {
		return nil, nil
	}

	now := c.now()
	seen := make(map[string]struct{}, len(ids))
	uniqueIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return nil, nil
	}

	var result []Session
	var missing []string
	seenResult := make(map[string]struct{}, len(uniqueIDs))
	hasExpired := false

	c.mu.RLock()
	ttl := c.cacheTTL
	if ttl > 0 {
		// Entries that expire soon ride along when a request is made anyway, so the
		// entries of one poll stay in step and expire together instead of each
		// costing a request of its own later.
		refreshAhead := ttl / 3
		var soon []string
		for _, id := range uniqueIDs {
			if cached, ok := c.sessionsCache[id]; ok {
				if now.Before(cached.expiresAt) {
					if _, dup := seenResult[cached.sess.ID]; !dup {
						seenResult[cached.sess.ID] = struct{}{}
						result = append(result, cached.sess)
					}
					if cached.expiresAt.Sub(now) <= refreshAhead {
						soon = append(soon, id)
					}
					continue
				}
				hasExpired = true
			} else if exp, ok := c.unknownCache[id]; ok {
				// R3-M-25: AgentsView did not know this ID a moment ago.
				if now.Before(exp) {
					if exp.Sub(now) <= refreshAhead {
						soon = append(soon, id)
					}
					continue
				}
				hasExpired = true
			}
			missing = append(missing, id)
		}
		if len(missing) > 0 && len(soon) > 0 {
			// Only as many as fit in the last request.
			room := (sessionsBatchChunkSize - len(missing)%sessionsBatchChunkSize) % sessionsBatchChunkSize
			missing = append(missing, soon[:min(room, len(soon))]...)
		}
	} else {
		missing = uniqueIDs
	}
	c.mu.RUnlock()

	if hasExpired {
		c.mu.Lock()
		c.evictExpiredSessionsLocked(c.now())
		c.mu.Unlock()
	}

	for start := 0; start < len(missing); start += sessionsBatchChunkSize {
		end := start + sessionsBatchChunkSize
		if end > len(missing) {
			end = len(missing)
		}
		chunk := missing[start:end]

		q := url.Values{}
		q.Set("ids", strings.Join(chunk, ","))
		q.Set("limit", strconv.Itoa(sessionsBatchLimit))
		// include_children stays (R3-M-25): current AgentsView (d7560c384) returns
		// exactly the requested rows for ids= and ignores it, but older versions
		// filter sessions with a sidebar child relationship (continuations,
		// subagents) out of the result without it, even when their ID was asked for.
		q.Set("include_children", "true")
		reqURL := c.baseURL + "/api/v1/sessions?" + q.Encode()

		body, status, err := c.doRequest(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, parseAPIError(status, body)
		}

		var payload struct {
			Sessions []Session `json:"sessions"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode sessions response: %w", err)
		}

		if ttl > 0 {
			writeNow := c.now()
			c.mu.Lock()
			c.evictExpiredSessionsLocked(writeNow)
			if c.cacheTTL > 0 {
				exp := writeNow.Add(c.cacheTTL)
				returned := make(map[string]struct{}, len(payload.Sessions))
				for _, s := range payload.Sessions {
					c.sessionsCache[s.ID] = cachedSession{sess: s, expiresAt: exp}
					delete(c.unknownCache, s.ID)
					returned[s.ID] = struct{}{}
				}
				for _, id := range chunk {
					if _, ok := returned[id]; !ok {
						delete(c.sessionsCache, id)
						c.unknownCache[id] = exp
					}
				}
			}
			c.mu.Unlock()
		}
		for _, s := range payload.Sessions {
			if _, dup := seenResult[s.ID]; dup {
				continue
			}
			seenResult[s.ID] = struct{}{}
			result = append(result, s)
		}
	}

	return result, nil
}

func (c *HTTPClient) GetSession(ctx context.Context, id string) (*Session, error) {
	if id == "" {
		return nil, errors.New("empty session id")
	}
	reqURL := c.baseURL + "/api/v1/sessions/" + url.PathEscape(id)
	body, status, err := c.doRequest(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parseAPIError(status, body)
	}
	var sess Session
	if err := json.Unmarshal(body, &sess); err != nil {
		return nil, fmt.Errorf("decode session %s: %w", id, err)
	}
	return &sess, nil
}

// GetChildSessions calls GET /api/v1/sessions/{id}/children to retrieve direct
// native child sessions (forks, continuations, subagents) of parentID. Older
// AgentsView servers without this route (404/405/501) degrade cleanly to an
// empty list.
func (c *HTTPClient) GetChildSessions(ctx context.Context, parentID string) ([]Session, error) {
	parentID = strings.TrimSpace(parentID)
	if parentID == "" {
		return nil, nil
	}

	now := c.now()
	hasExpired := false
	c.mu.RLock()
	ttl := c.cacheTTL
	if ttl > 0 && c.childrenCache != nil {
		if cached, ok := c.childrenCache[parentID]; ok {
			if now.Before(cached.expiresAt) {
				items := append([]Session(nil), cached.items...)
				c.mu.RUnlock()
				return items, nil
			}
			hasExpired = true
		}
	}
	c.mu.RUnlock()

	if hasExpired {
		c.mu.Lock()
		c.evictExpiredSessionsLocked(c.now())
		c.mu.Unlock()
	}

	reqURL := c.baseURL + "/api/v1/sessions/" + url.PathEscape(parentID) + "/children"
	body, status, err := c.doRequest(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed || status == http.StatusNotImplemented {
		if ttl > 0 {
			writeNow := c.now()
			c.mu.Lock()
			if c.cacheTTL > 0 {
				if c.childrenCache == nil {
					c.childrenCache = make(map[string]cachedChildren)
				}
				c.childrenCache[parentID] = cachedChildren{
					items:     nil,
					expiresAt: writeNow.Add(c.cacheTTL),
				}
			}
			c.mu.Unlock()
		}
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, parseAPIError(status, body)
	}

	var children []Session
	if err := json.Unmarshal(body, &children); err != nil {
		return nil, fmt.Errorf("decode child sessions for %s: %w", parentID, err)
	}

	if ttl > 0 {
		writeNow := c.now()
		c.mu.Lock()
		c.evictExpiredSessionsLocked(writeNow)
		if c.cacheTTL > 0 {
			exp := writeNow.Add(c.cacheTTL)
			if c.childrenCache == nil {
				c.childrenCache = make(map[string]cachedChildren)
			}
			c.childrenCache[parentID] = cachedChildren{
				items:     append([]Session(nil), children...),
				expiresAt: exp,
			}
			for _, s := range children {
				if s.ID == "" || s.DeletedAt != "" {
					continue
				}
				c.sessionsCache[s.ID] = cachedSession{sess: s, expiresAt: exp}
				delete(c.unknownCache, s.ID)
			}
		}
		c.mu.Unlock()
	}

	return children, nil
}

// GetAgentDirs reads the directories AgentsView watches per agent from its settings.
// Only agent_dirs is decoded: the settings carry AgentsView's own auth token, which
// must not travel any further.
func (c *HTTPClient) GetAgentDirs(ctx context.Context) (map[string][]string, error) {
	now := c.now()
	c.mu.RLock()
	if c.agentDirs != nil && now.Before(c.agentDirsExpires) {
		dirs := c.agentDirs
		c.mu.RUnlock()
		return dirs, nil
	}
	c.mu.RUnlock()

	body, status, err := c.doRequest(ctx, http.MethodGet, c.baseURL+"/api/v1/settings", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parseAPIError(status, body)
	}
	var payload struct {
		AgentDirs map[string][]string `json:"agent_dirs"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode settings response: %w", err)
	}
	if payload.AgentDirs == nil {
		payload.AgentDirs = map[string][]string{}
	}
	c.mu.Lock()
	c.agentDirs = payload.AgentDirs
	c.agentDirsExpires = c.now().Add(agentDirsTTL)
	c.mu.Unlock()
	return payload.AgentDirs, nil
}

func (c *HTTPClient) GetContinuations(ctx context.Context) ([]Continuation, error) {
	now := c.now()
	c.mu.RLock()
	if c.cacheTTL > 0 && c.continuationsCache != nil && now.Before(c.continuationsCache.expiresAt) {
		items := append([]Continuation(nil), c.continuationsCache.items...)
		c.mu.RUnlock()
		return items, nil
	}
	ttl := c.cacheTTL
	c.mu.RUnlock()

	reqURL := c.baseURL + "/api/v1/session-continuations"
	body, status, err := c.doRequest(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parseAPIError(status, body)
	}

	var payload struct {
		Continuations []Continuation `json:"continuations"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode continuations response: %w", err)
	}

	if ttl > 0 {
		writeNow := c.now()
		c.mu.Lock()
		if c.cacheTTL > 0 {
			c.continuationsCache = &cachedContinuations{
				items:     append([]Continuation(nil), payload.Continuations...),
				expiresAt: writeNow.Add(c.cacheTTL),
			}
		}
		c.mu.Unlock()
	}

	return payload.Continuations, nil
}

func (c *HTTPClient) PutContinuation(ctx context.Context, sessionID, previousSessionID string) error {
	if sessionID == "" || previousSessionID == "" {
		return errors.New("sessionID and previousSessionID are required")
	}
	reqURL := c.baseURL + "/api/v1/sessions/" + url.PathEscape(sessionID) + "/continuation"
	body, status, err := c.doRequest(ctx, http.MethodPut, reqURL, map[string]string{
		"previous_session_id": previousSessionID,
	})
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusNoContent {
		return parseAPIError(status, body)
	}
	c.invalidateContinuation(sessionID, previousSessionID)
	return nil
}

func (c *HTTPClient) DeleteContinuation(ctx context.Context, sessionID string) error {
	if sessionID == "" {
		return errors.New("sessionID is required")
	}
	reqURL := c.baseURL + "/api/v1/sessions/" + url.PathEscape(sessionID) + "/continuation"
	body, status, err := c.doRequest(ctx, http.MethodDelete, reqURL, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusOK || status == http.StatusNotFound {
		c.invalidateContinuation(sessionID)
		return nil
	}
	return parseAPIError(status, body)
}

// maxMessagesResponseBytes caps one messages page. Rows carry every tool
// call's full result (a subagent hand-back can be tens of MB), so the page is
// decoded one message at a time instead of being read through doRequest's 16 MB
// buffer: only the largest message is ever held in memory, not the page.
const maxMessagesResponseBytes = 96 << 20

// ErrResponseTooLarge reports a messages page above maxMessagesResponseBytes;
// a smaller page may still fit.
var ErrResponseTooLarge = errors.New("agentsview response too large")

// GetMessages calls GET /api/v1/sessions/{id}/messages?direction=desc. Results
// are not cached: a transcript page is read once, when the user opens it.
func (c *HTTPClient) GetMessages(ctx context.Context, sessionID string, mq MessageQuery) ([]Message, error) {
	if sessionID == "" {
		return nil, errors.New("sessionID is required")
	}
	q := url.Values{}
	q.Set("direction", "desc")
	if mq.Limit > 0 {
		q.Set("limit", strconv.Itoa(mq.Limit))
	}
	if mq.Before != nil {
		if *mq.Before <= 0 {
			// Nothing has an ordinal below 0; AgentsView would read "from=-1" as
			// a request for the newest page instead.
			return []Message{}, nil
		}
		// AgentsView's descending "from" is inclusive (ordinal <= from).
		q.Set("from", strconv.Itoa(*mq.Before-1))
	}
	reqURL := c.baseURL + "/api/v1/sessions/" + url.PathEscape(sessionID) + "/messages?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("agentsview GET %s: %w", reqURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, parseAPIError(resp.StatusCode, body)
	}
	lr := &io.LimitedReader{R: resp.Body, N: maxMessagesResponseBytes + 1}
	msgs, err := decodeMessagesPage(lr)
	if err != nil {
		if lr.N <= 0 {
			return nil, fmt.Errorf("%w: messages of %s exceed %d MB per page", ErrResponseTooLarge, sessionID, maxMessagesResponseBytes>>20)
		}
		return nil, fmt.Errorf("decode messages of %s: %w", sessionID, err)
	}
	return msgs, nil
}

// decodeMessagesPage reads {"messages": [...], ...}. Decoding the object as a whole
// would buffer the entire page first, including the tool results Message leaves out.
func decodeMessagesPage(r io.Reader) ([]Message, error) {
	msgs := []Message{}
	dec := json.NewDecoder(r)
	if tok, err := dec.Token(); err != nil {
		return nil, err
	} else if tok == nil { // null
		return msgs, nil
	} else if tok != json.Delim('{') {
		return nil, fmt.Errorf("unexpected %v, want an object", tok)
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if key != "messages" {
			var skipped json.RawMessage
			if err := dec.Decode(&skipped); err != nil {
				return nil, err
			}
			continue
		}
		if tok, err := dec.Token(); err != nil {
			return nil, err
		} else if tok == nil { // null
			continue
		} else if tok != json.Delim('[') {
			return nil, fmt.Errorf("unexpected %v, want an array of messages", tok)
		}
		for dec.More() {
			var m Message
			if err := dec.Decode(&m); err != nil {
				return nil, err
			}
			msgs = append(msgs, m)
		}
		if _, err := dec.Token(); err != nil { // the closing ]
			return nil, err
		}
	}
	if _, err := dec.Token(); err != nil { // the closing }
		return nil, err
	}
	return msgs, nil
}

// RenameSession calls PATCH /api/v1/sessions/{id}/rename. AgentsView stores the
// name as the session's display_name, a user override that its own re-syncs of
// the transcript never replace. An empty displayName sends null, which clears it.
func (c *HTTPClient) RenameSession(ctx context.Context, sessionID, displayName string) (*Session, error) {
	if sessionID == "" {
		return nil, errors.New("sessionID is required")
	}
	var name *string
	if displayName != "" {
		name = &displayName
	}
	reqURL := c.baseURL + "/api/v1/sessions/" + url.PathEscape(sessionID) + "/rename"
	body, status, err := c.doRequest(ctx, http.MethodPatch, reqURL, map[string]*string{
		"display_name": name,
	})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parseAPIError(status, body)
	}
	c.InvalidateCache()
	var sess Session
	if err := json.Unmarshal(body, &sess); err != nil {
		return nil, fmt.Errorf("decode renamed session %s: %w", sessionID, err)
	}
	return &sess, nil
}
