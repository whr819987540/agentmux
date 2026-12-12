package state

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	StateWorking      = "working"
	StateWaitingInput = "waiting_input"
	StateDone         = "done"
	StateIdle         = "idle"
	StateShell        = "shell"
	StateOther        = "other"
	StateGhost        = "ghost"
)

var approvalPromptRe = regexp.MustCompile(`(?i)(\[y/n\]|\(y/n\)|allow once|always allow|approve|press enter|do you want to)`)

func StatePriority(st string) int {
	switch st {
	case StateWaitingInput:
		return 3
	case StateDone:
		return 2
	case StateWorking:
		return 1
	default:
		return 0
	}
}

type LiveSessionInfo struct {
	NodeKey         string
	TmuxSessionID   string
	TmuxCreatedAt   int64
	TmuxSessionName string
	AgentPaneID     string
	BellFlag        bool
	ActivityAt      int64
	AgentType       string
	ProfileID       string
	AVSessionID     string
	RawCID          string
	Title           string
	Project         string
	Hidden          bool
}

type SessionState struct {
	NodeKey       string `json:"node_key"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	AVSessionID   string `json:"av_session_id,omitempty"`
	AgentType     string `json:"agent_type"`
	ProfileID     string `json:"profile_id,omitempty"`
	State         string `json:"state"`
	Detail        string `json:"detail,omitempty"`
	UnreadDone    bool   `json:"unread_done"`
	UpdatedAt     string `json:"updated_at"`
}

type JumpTarget struct {
	NodeKey       string `json:"node_key,omitempty"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	State         string `json:"state,omitempty"`
}

type SSEEvent struct {
	Event string `json:"-"`
	Data  any    `json:"data"`
}

type StateChangedPayload struct {
	NodeKey       string `json:"node_key"`
	TmuxSessionID string `json:"tmux_session_id,omitempty"`
	AVSessionID   string `json:"av_session_id,omitempty"`
	Title         string `json:"title"`
	Project       string `json:"project"`
	ProfileID     string `json:"profile_id"`
	State         string `json:"state"`
	Detail        string `json:"detail"`
	UnreadDone    bool   `json:"unread_done"`
	UnreadCount   int    `json:"unread_count"`
	ShouldNotify  bool   `json:"should_notify"`
	Timestamp     string `json:"timestamp"`
}

type TreeUpdatedPayload struct {
	Reason    string `json:"reason"`
	Timestamp string `json:"timestamp"`
}

type HeartbeatPayload struct {
	TS string `json:"ts"`
}

const focusLeaseTTL = 90 * time.Second

type focusTarget struct {
	nodeKey       string
	tmuxSessionID string
	avSessionID   string
	updatedAt     time.Time
}

type sessionRecord struct {
	nodeKey        string
	tmuxSessionID  string
	tmuxCreatedAt  int64
	avSessionID    string
	agentType      string
	profileID      string
	title          string
	project        string
	agentPaneID    string
	hidden         bool
	state          string
	detail         string
	unreadDone     bool
	hasHooks       bool
	updatedAt      time.Time
	lastOutputAt   time.Time
	lastBellAt     time.Time
	burstStart     time.Time
	burstBytes     int
	tmuxActivityAt int64
	lastCaptureSum string
}

type liveTopologyEntry struct {
	tmuxCreatedAt   int64
	tmuxSessionName string
	agentType       string
	profileID       string
	avSessionID     string
	agyTitle        string
	project         string
	hidden          bool
}

type Machine struct {
	store *store.Store
	nowFn func() time.Time

	mu      sync.RWMutex
	records []*sessionRecord
	byTmux  map[string]*sessionRecord
	byAV    map[string]*sessionRecord

	avToTmux map[string]string
	tmuxToAV map[string]string

	hasSyncedLive bool
	liveTopology  map[string]liveTopologyEntry

	focusClients map[string]focusTarget

	persistCh chan store.RuntimeState

	subMu       sync.RWMutex
	nextSubID   uint64
	subscribers map[uint64]chan SSEEvent

	wg sync.WaitGroup
}

func NewMachine(st *store.Store) *Machine {
	m := &Machine{
		store:        st,
		nowFn:        time.Now,
		byTmux:       make(map[string]*sessionRecord),
		byAV:         make(map[string]*sessionRecord),
		avToTmux:     make(map[string]string),
		tmuxToAV:     make(map[string]string),
		focusClients: make(map[string]focusTarget),
		persistCh:    make(chan store.RuntimeState, 512),
		subscribers:  make(map[uint64]chan SSEEvent),
	}
	if st != nil {
		m.loadInitialStates(context.Background())
	}
	return m
}

func (m *Machine) SetNowFunc(fn func() time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if fn != nil {
		m.nowFn = fn
	}
}

func (m *Machine) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (m *Machine) loadInitialStates(ctx context.Context) {
	rows, err := m.store.ListRuntimeStates(ctx)
	if err != nil {
		return
	}
	for _, row := range rows {
		ts, err := time.Parse(time.RFC3339Nano, row.UpdatedAt)
		if err != nil {
			ts = m.now()
		}
		rec := &sessionRecord{
			nodeKey:       row.SessionKey,
			tmuxSessionID: row.TmuxSessionID,
			avSessionID:   row.AVSessionID,
			agentType:     row.AgentType,
			profileID:     row.ProfileID,
			state:         row.State,
			detail:        row.Detail,
			unreadDone:    row.UnreadDone,
			updatedAt:     ts,
			lastOutputAt:  ts,
		}
		m.records = append(m.records, rec)
		if rec.tmuxSessionID != "" {
			m.byTmux[rec.tmuxSessionID] = rec
		}
		if rec.avSessionID != "" {
			m.byAV[rec.avSessionID] = rec
		}
		if rec.tmuxSessionID != "" && rec.avSessionID != "" {
			m.avToTmux[rec.avSessionID] = rec.tmuxSessionID
			m.tmuxToAV[rec.tmuxSessionID] = rec.avSessionID
		}
	}
}

// Start runs background persistence & SSE heartbeat loops until ctx is cancelled.
func (m *Machine) Start(ctx context.Context) {
	m.wg.Add(2)
	go func() {
		defer m.wg.Done()
		m.persistLoop(ctx)
	}()
	go func() {
		defer m.wg.Done()
		m.heartbeatLoop(ctx)
	}()
}

// Wait blocks until Start's background goroutines have drained and exited.
func (m *Machine) Wait() {
	m.wg.Wait()
}

func (m *Machine) persistLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			// Drain remaining queued states before exit
			for {
				select {
				case item := <-m.persistCh:
					if m.store != nil {
						saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
						_ = m.store.UpsertRuntimeState(saveCtx, item)
						cancel()
					}
				default:
					return
				}
			}
		case item := <-m.persistCh:
			if m.store != nil {
				saveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				_ = m.store.UpsertRuntimeState(saveCtx, item)
				cancel()
			}
		}
	}
}

func (m *Machine) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.Broadcast(SSEEvent{
				Event: "heartbeat",
				Data:  HeartbeatPayload{TS: m.now().Format(time.RFC3339)},
			})
		}
	}
}

// RunPoller runs the 2-second background tmux poll loop using liveFn to obtain
// current tmux sessions & pane selections.
func (m *Machine) RunPoller(ctx context.Context, tmuxClient tmux.Client, liveFn func(context.Context) ([]LiveSessionInfo, error)) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if liveFn == nil {
				continue
			}
			live, err := liveFn(ctx)
			if err != nil {
				continue
			}
			m.PollTick(ctx, tmuxClient, live)
		}
	}
}

// SyncLiveSessions reconciles live tmux sessions with in-memory state records
// and bidirectional avToTmux / tmuxToAV alias maps.
func (m *Machine) SyncLiveSessions(sessions []LiveSessionInfo) {
	m.syncLiveSessions(sessions)
}

func (m *Machine) syncLiveSessions(sessions []LiveSessionInfo) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	liveTmux := make(map[string]struct{}, len(sessions))
	for _, info := range sessions {
		if info.TmuxSessionID != "" {
			liveTmux[info.TmuxSessionID] = struct{}{}
		}
	}

	// Process primary AV-keyed sessions before duplicate tmux-keyed sessions so
	// primary sessions deterministically retain byAV / avToTmux ownership.
	for _, info := range sessions {
		if info.AVSessionID != "" && !strings.HasPrefix(info.NodeKey, "tmux:") {
			m.upsertLiveRecordLocked(info, liveTmux)
		}
	}
	for _, info := range sessions {
		if info.AVSessionID == "" || strings.HasPrefix(info.NodeKey, "tmux:") {
			m.upsertLiveRecordLocked(info, liveTmux)
		}
	}

	// Prune records whose tmux session disappeared, plus stale unmatched external hooks
	now := m.now()
	kept := m.records[:0]
	for _, rec := range m.records {
		if rec.tmuxSessionID != "" {
			if _, alive := liveTmux[rec.tmuxSessionID]; !alive {
				delete(m.byTmux, rec.tmuxSessionID)
				delete(m.tmuxToAV, rec.tmuxSessionID)
				if rec.avSessionID != "" && m.avToTmux[rec.avSessionID] == rec.tmuxSessionID {
					delete(m.avToTmux, rec.avSessionID)
				}
				if rec.avSessionID != "" && m.byAV[rec.avSessionID] == rec {
					delete(m.byAV, rec.avSessionID)
				}
				continue
			}
		} else if now.Sub(rec.updatedAt) > 30*time.Second {
			if rec.avSessionID != "" && m.byAV[rec.avSessionID] == rec {
				delete(m.byAV, rec.avSessionID)
			}
			continue
		}
		kept = append(kept, rec)
	}
	m.records = kept

	nextTopo := buildLiveTopology(sessions)
	topologyChanged := m.hasSyncedLive && !topologiesEqual(m.liveTopology, nextTopo)
	m.liveTopology = nextTopo
	m.hasSyncedLive = true
	return topologyChanged
}

func buildLiveTopology(sessions []LiveSessionInfo) map[string]liveTopologyEntry {
	topo := make(map[string]liveTopologyEntry, len(sessions))
	for _, info := range sessions {
		if info.TmuxSessionID == "" {
			continue
		}
		agyTitle := ""
		if info.AgentType == "agy" {
			agyTitle = info.Title
		}
		topo[info.TmuxSessionID] = liveTopologyEntry{
			tmuxCreatedAt:   info.TmuxCreatedAt,
			tmuxSessionName: info.TmuxSessionName,
			agentType:       info.AgentType,
			profileID:       info.ProfileID,
			avSessionID:     info.AVSessionID,
			agyTitle:        agyTitle,
			project:         info.Project,
			hidden:          info.Hidden,
		}
	}
	return topo
}

func topologiesEqual(a, b map[string]liveTopologyEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func defaultStateForAgent(agentType string) string {
	switch agentType {
	case "agy", "claude":
		return StateIdle
	case "shell":
		return StateShell
	default:
		return StateOther
	}
}

func (m *Machine) upsertLiveRecordLocked(info LiveSessionInfo, liveTmux map[string]struct{}) *sessionRecord {
	var recTmux, recAV *sessionRecord
	if info.TmuxSessionID != "" {
		recTmux = m.byTmux[info.TmuxSessionID]
	}
	if info.AVSessionID != "" {
		recAV = m.byAV[info.AVSessionID]
	}

	avOwnedByOtherLiveTmux := false
	if recAV != nil && recAV.tmuxSessionID != "" && recAV.tmuxSessionID != info.TmuxSessionID {
		if _, stillLive := liveTmux[recAV.tmuxSessionID]; stillLive {
			avOwnedByOtherLiveTmux = true
		}
	}
	isExplicitDuplicate := info.AVSessionID != "" && strings.HasPrefix(info.NodeKey, "tmux:") && avOwnedByOtherLiveTmux

	var rec *sessionRecord
	switch {
	case recTmux != nil && recAV != nil && recTmux != recAV:
		if !avOwnedByOtherLiveTmux && !isExplicitDuplicate {
			// Merge hook-created (or stale) AV record with tmux-created record
			if recAV.updatedAt.After(recTmux.updatedAt) || StatePriority(recAV.state) > StatePriority(recTmux.state) {
				recTmux.state = recAV.state
				recTmux.detail = recAV.detail
				recTmux.unreadDone = recAV.unreadDone
				recTmux.updatedAt = recAV.updatedAt
			}
			recTmux.hasHooks = recTmux.hasHooks || recAV.hasHooks
			m.removeRecordLocked(recAV)
		}
		rec = recTmux
	case recTmux != nil:
		rec = recTmux
	case recAV != nil && !avOwnedByOtherLiveTmux && !isExplicitDuplicate:
		if recAV.tmuxSessionID != "" && recAV.tmuxSessionID != info.TmuxSessionID {
			delete(m.byTmux, recAV.tmuxSessionID)
			delete(m.tmuxToAV, recAV.tmuxSessionID)
		}
		rec = recAV
	default:
		now := m.now()
		rec = &sessionRecord{
			state:          defaultStateForAgent(info.AgentType),
			updatedAt:      now,
			lastOutputAt:   now,
			tmuxActivityAt: info.ActivityAt,
		}
		m.records = append(m.records, rec)
	}

	// If tmux session was recycled (same $id? rare, or created_at changed), reset stale state
	if rec.tmuxCreatedAt != 0 && info.TmuxCreatedAt != 0 && rec.tmuxCreatedAt != info.TmuxCreatedAt {
		rec.state = defaultStateForAgent(info.AgentType)
		rec.detail = ""
		rec.unreadDone = false
		rec.hasHooks = false
	}

	// If agent upgraded from shell/other to agy/claude and state was shell/other, normalize to idle
	if (info.AgentType == "agy" || info.AgentType == "claude") && (rec.state == StateShell || rec.state == StateOther) {
		rec.state = StateIdle
	}

	if info.NodeKey != "" {
		rec.nodeKey = info.NodeKey
	} else if rec.nodeKey == "" {
		if info.AVSessionID != "" {
			rec.nodeKey = "av:" + info.AVSessionID
		} else if info.TmuxSessionID != "" {
			rec.nodeKey = "tmux:" + info.TmuxSessionID
		}
	}
	if info.TmuxSessionID != "" {
		rec.tmuxSessionID = info.TmuxSessionID
		m.byTmux[info.TmuxSessionID] = rec
	}
	if info.TmuxCreatedAt != 0 {
		rec.tmuxCreatedAt = info.TmuxCreatedAt
	}
	if info.AVSessionID != "" {
		rec.avSessionID = info.AVSessionID
		if !avOwnedByOtherLiveTmux && !isExplicitDuplicate {
			m.byAV[info.AVSessionID] = rec
			if rec.tmuxSessionID != "" {
				m.avToTmux[rec.avSessionID] = rec.tmuxSessionID
				m.tmuxToAV[rec.tmuxSessionID] = rec.avSessionID
			}
		}
	}
	if info.AgentType != "" {
		rec.agentType = info.AgentType
	}
	if info.ProfileID != "" {
		rec.profileID = info.ProfileID
	}
	if info.Title != "" {
		rec.title = info.Title
	} else if rec.title == "" && info.TmuxSessionName != "" {
		rec.title = info.TmuxSessionName
	}
	if info.Project != "" {
		rec.project = info.Project
	}
	if info.AgentPaneID != "" {
		rec.agentPaneID = info.AgentPaneID
	}
	rec.hidden = info.Hidden
	return rec
}

func (m *Machine) removeRecordLocked(target *sessionRecord) {
	for i, r := range m.records {
		if r == target {
			m.records = append(m.records[:i], m.records[i+1:]...)
			break
		}
	}
}

func (m *Machine) resolveRecordLocked(nodeKey, tmuxID, avID string) *sessionRecord {
	if tmuxID != "" {
		if rec, ok := m.byTmux[tmuxID]; ok {
			return rec
		}
		if mappedAV := m.tmuxToAV[tmuxID]; mappedAV != "" {
			if rec, ok := m.byAV[mappedAV]; ok {
				return rec
			}
		}
	}
	if avID != "" {
		if rec, ok := m.byAV[avID]; ok {
			return rec
		}
		if mappedTmux := m.avToTmux[avID]; mappedTmux != "" {
			if rec, ok := m.byTmux[mappedTmux]; ok {
				return rec
			}
		}
	}
	if nodeKey != "" {
		if strings.HasPrefix(nodeKey, "av:") {
			id := strings.TrimPrefix(nodeKey, "av:")
			if rec, ok := m.byAV[id]; ok {
				return rec
			}
			if mappedTmux := m.avToTmux[id]; mappedTmux != "" {
				if rec, ok := m.byTmux[mappedTmux]; ok {
					return rec
				}
			}
		}
		if strings.HasPrefix(nodeKey, "tmux:") {
			parts := strings.SplitN(strings.TrimPrefix(nodeKey, "tmux:"), ":", 2)
			if len(parts) >= 1 && parts[0] != "" {
				if rec, ok := m.byTmux[parts[0]]; ok {
					return rec
				}
			}
		}
		for _, rec := range m.records {
			if rec.nodeKey == nodeKey {
				return rec
			}
		}
	}
	return nil
}

// GetNodeState returns the current runtime state for a live node.
func (m *Machine) GetNodeState(nodeKey, tmuxID, avID, agentType string) SessionState {
	m.mu.RLock()
	defer m.mu.RUnlock()

	rec := m.resolveRecordLocked(nodeKey, tmuxID, avID)
	if rec == nil {
		return SessionState{
			NodeKey:       nodeKey,
			TmuxSessionID: tmuxID,
			AVSessionID:   avID,
			AgentType:     agentType,
			State:         defaultStateForAgent(agentType),
			UpdatedAt:     m.now().Format(time.RFC3339Nano),
		}
	}
	return rec.toSessionState()
}

func (r *sessionRecord) toSessionState() SessionState {
	return SessionState{
		NodeKey:       r.nodeKey,
		TmuxSessionID: r.tmuxSessionID,
		AVSessionID:   r.avSessionID,
		AgentType:     r.agentType,
		ProfileID:     r.profileID,
		State:         r.state,
		Detail:        r.detail,
		UnreadDone:    r.unreadDone,
		UpdatedAt:     r.updatedAt.UTC().Format(time.RFC3339Nano),
	}
}

func (m *Machine) SnapshotStates() map[string]SessionState {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make(map[string]SessionState, len(m.records))
	for _, rec := range m.records {
		if rec.hidden || rec.tmuxSessionID == "" {
			continue
		}
		key := rec.nodeKey
		if key == "" && rec.tmuxSessionID != "" {
			key = "tmux:" + rec.tmuxSessionID
		} else if key == "" && rec.avSessionID != "" {
			key = "av:" + rec.avSessionID
		}
		if key != "" {
			out[key] = rec.toSessionState()
		}
	}
	return out
}

func (m *Machine) UnreadCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.unreadCountLocked()
}

func (m *Machine) unreadCountLocked() int {
	count := 0
	for _, rec := range m.records {
		if rec.hidden || rec.tmuxSessionID == "" {
			continue
		}
		if rec.state == StateWaitingInput || rec.unreadDone {
			count++
		}
	}
	return count
}

func (m *Machine) isFocusedLocked(rec *sessionRecord) bool {
	if rec == nil {
		return false
	}
	now := m.now()
	for cid, ft := range m.focusClients {
		if !ft.updatedAt.IsZero() && now.Sub(ft.updatedAt) > focusLeaseTTL {
			delete(m.focusClients, cid)
			continue
		}
		if ft.tmuxSessionID != "" && rec.tmuxSessionID != "" && ft.tmuxSessionID == rec.tmuxSessionID {
			return true
		}
		if ft.avSessionID != "" && rec.avSessionID != "" && ft.avSessionID == rec.avSessionID {
			return true
		}
		if ft.nodeKey != "" && rec.nodeKey != "" && ft.nodeKey == rec.nodeKey {
			return true
		}
	}
	return false
}

// HandleHook ingests a normalized HookSignal (Layer 1) in <1ms without blocking on SQLite.
func (m *Machine) HandleHook(_ context.Context, sig *provider.HookSignal) error {
	if sig == nil {
		return nil
	}

	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked("", "", sig.AVSessionID)
	if rec == nil {
		now := m.now()
		nodeKey := ""
		if sig.AVSessionID != "" {
			nodeKey = "av:" + sig.AVSessionID
		}
		rec = &sessionRecord{
			nodeKey:      nodeKey,
			avSessionID:  sig.AVSessionID,
			agentType:    sig.AgentType,
			profileID:    sig.ProfileID,
			state:        defaultStateForAgent(sig.AgentType),
			updatedAt:    now,
			lastOutputAt: now,
		}
		m.records = append(m.records, rec)
		if sig.AVSessionID != "" {
			m.byAV[sig.AVSessionID] = rec
		}
	}
	if sig.AgentType != "" {
		rec.agentType = sig.AgentType
	}
	if sig.ProfileID != "" {
		rec.profileID = sig.ProfileID
	}
	rec.hasHooks = true

	var newState, newDetail string
	var newUnread bool
	switch sig.EventName {
	case "session_start":
		newState = StateIdle
		newDetail = ""
		newUnread = false
	case "pre_invocation":
		newState = StateWorking
		newDetail = ""
		newUnread = false
	case "pre_tool":
		if sig.WaitingHint {
			newState = StateWaitingInput
			newDetail = sig.Detail
			newUnread = false
		} else {
			newState = StateWorking
			newDetail = ""
			newUnread = false
		}
	case "post_tool", "post_invocation":
		newState = StateWorking
		newDetail = ""
		newUnread = false
	case "stop":
		switch {
		case sig.Canceled:
			newState = StateIdle
			newDetail = ""
			newUnread = false
		case sig.ErrorText != "" || sig.WaitingHint:
			newState = StateWaitingInput
			if sig.ErrorText != "" {
				newDetail = sig.ErrorText
			} else {
				newDetail = sig.Detail
			}
			newUnread = false
		case m.isFocusedLocked(rec):
			newState = StateIdle
			newDetail = ""
			newUnread = false
		default:
			newState = StateDone
			newDetail = ""
			newUnread = true
		}
	}

	if newState != "" {
		evt = m.applyTransitionLocked(rec, newState, newDetail, newUnread)
	}
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
	return nil
}

// HandleBellOrOSC processes Layer 2 bell/OSC signals from PTY stream or tmux window_bell_flag.
func (m *Machine) HandleBellOrOSC(tmuxID, detail string) {
	if tmuxID == "" {
		return
	}
	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked("", tmuxID, "")
	if rec != nil {
		now := m.now()
		if now.Sub(rec.lastBellAt) >= 2*time.Second {
			eligible := rec.state == StateWorking ||
				(rec.state == StateIdle && (rec.agentType == "agy" || rec.agentType == "claude"))
			if eligible {
				rec.lastBellAt = now
				evt = m.applyTransitionLocked(rec, StateWaitingInput, strings.TrimSpace(detail), false)
			}
		}
	}
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
}

// HandlePTYOutput processes Layer 3 stdout activity bursts (>32 non-control bytes in 500ms).
func (m *Machine) HandlePTYOutput(tmuxID string, chunk []byte) {
	if tmuxID == "" || len(chunk) == 0 {
		return
	}
	nonCtrl := countNonControlBytes(chunk)
	now := m.now()

	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked("", tmuxID, "")
	if rec != nil {
		rec.lastOutputAt = now
		if nonCtrl > 0 {
			if rec.burstStart.IsZero() || now.Sub(rec.burstStart) > 500*time.Millisecond {
				rec.burstStart = now
				rec.burstBytes = nonCtrl
			} else {
				rec.burstBytes += nonCtrl
			}
			if !rec.hasHooks && (rec.agentType == "claude" || rec.agentType == "other") &&
				(rec.state == StateIdle || rec.state == StateOther || rec.state == StateDone) && rec.burstBytes > 32 {
				evt = m.applyTransitionLocked(rec, StateWorking, "", false)
			}
		}
	}
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
}

// HandlePTYInput detects Enter (\r / \n) sent by user to clear waiting_input/done.
func (m *Machine) HandlePTYInput(tmuxID string, data []byte) {
	if tmuxID == "" || !bytes.ContainsAny(data, "\r\n") {
		return
	}
	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked("", tmuxID, "")
	if rec != nil {
		rec.lastOutputAt = m.now()
		switch rec.state {
		case StateWaitingInput:
			evt = m.applyTransitionLocked(rec, StateWorking, "", false)
		case StateDone:
			evt = m.applyTransitionLocked(rec, StateIdle, "", false)
		}
	}
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
}

// SetFocus records active focused node for a client and clears done -> idle (never waiting_input).
// Passing empty nodeKey and tmuxID clears focus for clientID.
func (m *Machine) SetFocus(_ context.Context, clientID, nodeKey, tmuxID string) (unreadCount int, currentState string) {
	if clientID == "" {
		clientID = "default"
	}
	nodeKey = strings.TrimSpace(nodeKey)
	tmuxID = strings.TrimSpace(tmuxID)
	if nodeKey == "" && tmuxID == "" {
		m.mu.Lock()
		delete(m.focusClients, clientID)
		unreadCount = m.unreadCountLocked()
		m.mu.Unlock()
		return unreadCount, ""
	}
	var evt *SSEEvent

	m.mu.Lock()
	rec := m.resolveRecordLocked(nodeKey, tmuxID, "")
	target := focusTarget{
		nodeKey:       nodeKey,
		tmuxSessionID: tmuxID,
		updatedAt:     m.now(),
	}
	if rec != nil {
		if target.tmuxSessionID == "" {
			target.tmuxSessionID = rec.tmuxSessionID
		}
		target.avSessionID = rec.avSessionID
		if target.nodeKey == "" {
			target.nodeKey = rec.nodeKey
		}
	} else if strings.HasPrefix(nodeKey, "av:") {
		target.avSessionID = strings.TrimPrefix(nodeKey, "av:")
		if mapped := m.avToTmux[target.avSessionID]; mapped != "" {
			target.tmuxSessionID = mapped
		}
	}
	m.focusClients[clientID] = target

	if rec != nil {
		if rec.state == StateDone {
			evt = m.applyTransitionLocked(rec, StateIdle, "", false)
		}
		currentState = rec.state
	}
	unreadCount = m.unreadCountLocked()
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
	return unreadCount, currentState
}

func (m *Machine) ClearFocus(clientID string) {
	if clientID == "" {
		clientID = "default"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.focusClients, clientID)
}

// JumpNext returns the highest-priority urgent node (waiting_input > done).
func (m *Machine) JumpNext() *JumpTarget {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var best *sessionRecord
	bestPri := 0
	for _, rec := range m.records {
		if rec.hidden || rec.tmuxSessionID == "" {
			continue
		}
		pri := 0
		if rec.state == StateWaitingInput {
			pri = 3
		} else if rec.state == StateDone || rec.unreadDone {
			pri = 2
		}
		if pri == 0 {
			continue
		}
		if best == nil || pri > bestPri || (pri == bestPri && rec.updatedAt.After(best.updatedAt)) {
			best = rec
			bestPri = pri
		}
	}
	if best == nil {
		return nil
	}
	return &JumpTarget{
		NodeKey:       best.nodeKey,
		TmuxSessionID: best.tmuxSessionID,
		State:         best.state,
	}
}

// PollTick runs one iteration of Layer 2 & Layer 3 detection across live sessions.
// It broadcasts tree_updated when the live tmux topology changes, and only invokes
// CapturePane when a session is working OR its tmux activity changed.
func (m *Machine) PollTick(ctx context.Context, tmuxClient tmux.Client, live []LiveSessionInfo) {
	if m.syncLiveSessions(live) {
		m.BroadcastTreeUpdated("sessions_changed")
	}

	type captureReq struct {
		tmuxID     string
		paneID     string
		activityAt int64
		bellFlag   bool
	}
	var toCapture []captureReq

	m.mu.Lock()
	for _, info := range live {
		if info.Hidden {
			continue
		}
		rec := m.byTmux[info.TmuxSessionID]
		if rec == nil {
			continue
		}
		needCapture := info.AgentPaneID != "" && (rec.state == StateWorking || (info.ActivityAt != 0 && info.ActivityAt != rec.tmuxActivityAt))
		if needCapture || info.BellFlag {
			toCapture = append(toCapture, captureReq{
				tmuxID:     info.TmuxSessionID,
				paneID:     info.AgentPaneID,
				activityAt: info.ActivityAt,
				bellFlag:   info.BellFlag,
			})
		}
	}
	m.mu.Unlock()

	type captureRes struct {
		req         captureReq
		captureText string
		captureSum  string
	}
	results := make([]captureRes, 0, len(toCapture))
	for _, req := range toCapture {
		res := captureRes{req: req}
		if tmuxClient != nil && req.paneID != "" && tmux.ValidatePaneID(req.paneID) == nil {
			if txt, err := tmuxClient.CapturePane(ctx, req.paneID, 10); err == nil {
				res.captureText = txt
				sum := sha256.Sum256([]byte(txt))
				res.captureSum = hex.EncodeToString(sum[:])
			}
		}
		results = append(results, res)
	}

	var events []SSEEvent
	now := m.now()

	m.mu.Lock()
	for _, res := range results {
		rec := m.byTmux[res.req.tmuxID]
		if rec == nil {
			continue
		}

		activityChanged := res.req.activityAt != 0 && res.req.activityAt != rec.tmuxActivityAt
		captureChanged := rec.lastCaptureSum != "" && res.captureSum != "" && res.captureSum != rec.lastCaptureSum
		if res.req.activityAt != 0 {
			rec.tmuxActivityAt = res.req.activityAt
		}
		if res.captureSum != "" {
			rec.lastCaptureSum = res.captureSum
		}
		if captureChanged {
			rec.lastOutputAt = now
		}

		// Layer 2: tmux window_bell_flag
		if res.req.bellFlag && now.Sub(rec.lastBellAt) >= 2*time.Second {
			eligible := rec.state == StateWorking ||
				(rec.state == StateIdle && (rec.agentType == "agy" || rec.agentType == "claude"))
			if eligible {
				rec.lastBellAt = now
				if evt := m.applyTransitionLocked(rec, StateWaitingInput, lastNonEmptyLine(res.captureText), false); evt != nil {
					events = append(events, *evt)
				}
				continue
			}
		}

		// Layer 2: >=8s output silence + approval prompt regex while working
		if rec.state == StateWorking && now.Sub(rec.lastOutputAt) >= 8*time.Second {
			if matchLine := matchApprovalPrompt(res.captureText); matchLine != "" {
				if evt := m.applyTransitionLocked(rec, StateWaitingInput, matchLine, false); evt != nil {
					events = append(events, *evt)
				}
				continue
			}
		}

		// Layer 3: non-hooked claude/other activity fallback
		if !rec.hasHooks && (rec.agentType == "claude" || rec.agentType == "other") {
			if activityChanged && captureChanged && (rec.state == StateIdle || rec.state == StateOther || rec.state == StateDone) {
				if evt := m.applyTransitionLocked(rec, StateWorking, "", false); evt != nil {
					events = append(events, *evt)
				}
				continue
			}
			if rec.state == StateWorking && now.Sub(rec.lastOutputAt) >= 5*time.Second {
				if m.isFocusedLocked(rec) {
					if evt := m.applyTransitionLocked(rec, StateIdle, "", false); evt != nil {
						events = append(events, *evt)
					}
				} else {
					if evt := m.applyTransitionLocked(rec, StateDone, "", true); evt != nil {
						events = append(events, *evt)
					}
				}
			}
		}
	}
	m.mu.Unlock()

	for _, evt := range events {
		m.Broadcast(evt)
	}
}

func (m *Machine) applyTransitionLocked(rec *sessionRecord, newState, newDetail string, newUnread bool) *SSEEvent {
	now := m.now()
	changed := rec.state != newState || rec.detail != newDetail || rec.unreadDone != newUnread
	rec.state = newState
	rec.detail = newDetail
	rec.unreadDone = newUnread
	rec.updatedAt = now
	if newState == StateWorking {
		rec.lastOutputAt = now
	}

	if !changed {
		return nil
	}

	key := rec.nodeKey
	if key == "" && rec.tmuxSessionID != "" {
		key = "tmux:" + rec.tmuxSessionID
	} else if key == "" && rec.avSessionID != "" {
		key = "av:" + rec.avSessionID
	}

	if m.store != nil && key != "" {
		row := store.RuntimeState{
			SessionKey:    key,
			AVSessionID:   rec.avSessionID,
			TmuxSessionID: rec.tmuxSessionID,
			AgentType:     rec.agentType,
			ProfileID:     rec.profileID,
			State:         rec.state,
			Detail:        rec.detail,
			UnreadDone:    rec.unreadDone,
		}
		if row.AgentType == "" {
			row.AgentType = "other"
		}
		select {
		case m.persistCh <- row:
		default:
			// Drop oldest or skip if channel saturated so hook handler stays <50ms
		}
	}

	shouldNotify := newState == StateWaitingInput || newState == StateDone
	return &SSEEvent{
		Event: "state_changed",
		Data: StateChangedPayload{
			NodeKey:       key,
			TmuxSessionID: rec.tmuxSessionID,
			AVSessionID:   rec.avSessionID,
			Title:         rec.title,
			Project:       rec.project,
			ProfileID:     rec.profileID,
			State:         rec.state,
			Detail:        rec.detail,
			UnreadDone:    rec.unreadDone,
			UnreadCount:   m.unreadCountLocked(),
			ShouldNotify:  shouldNotify,
			Timestamp:     now.Format(time.RFC3339Nano),
		},
	}
}

// --- SSE Broker ---

func (m *Machine) Subscribe() (uint64, <-chan SSEEvent, func()) {
	m.subMu.Lock()
	m.nextSubID++
	id := m.nextSubID
	ch := make(chan SSEEvent, 64)
	m.subscribers[id] = ch
	m.subMu.Unlock()

	cancel := func() {
		m.subMu.Lock()
		if c, ok := m.subscribers[id]; ok {
			delete(m.subscribers, id)
			close(c)
		}
		m.subMu.Unlock()
	}
	return id, ch, cancel
}

func (m *Machine) Broadcast(evt SSEEvent) {
	m.subMu.RLock()
	defer m.subMu.RUnlock()
	for _, ch := range m.subscribers {
		select {
		case ch <- evt:
		default:
		}
	}
}

func (m *Machine) BroadcastTreeUpdated(reason string) {
	m.Broadcast(SSEEvent{
		Event: "tree_updated",
		Data: TreeUpdatedPayload{
			Reason:    reason,
			Timestamp: m.now().Format(time.RFC3339Nano),
		},
	})
}

func (m *Machine) BroadcastUpdateStatus(payload any) {
	m.Broadcast(SSEEvent{
		Event: "update_status",
		Data:  payload,
	})
}

// --- Helpers ---

func countNonControlBytes(b []byte) int {
	n := 0
	for _, c := range b {
		if c >= 0x20 && c != 0x7f {
			n++
		}
	}
	return n
}

func lastNonEmptyLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			return line
		}
	}
	return ""
}

func matchApprovalPrompt(text string) string {
	lines := strings.Split(text, "\n")
	checked := 0
	for i := len(lines) - 1; i >= 0 && checked < 4; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		checked++
		if approvalPromptRe.MatchString(line) {
			return line
		}
	}
	return ""
}

// Ensure deterministic order helper for external callers if needed.
func SortedStateKeys(states map[string]SessionState) []string {
	keys := make([]string, 0, len(states))
	for k := range states {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
