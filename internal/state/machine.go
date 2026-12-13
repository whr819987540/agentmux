package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	// AgentPaneWidth / AgentPaneHeight are the agent pane's size (0 = unknown). A size change makes
	// full-screen TUIs re-render, which must not read as agent activity.
	AgentPaneWidth  int
	AgentPaneHeight int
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

const (
	focusLeaseTTL              = 90 * time.Second
	postStopBellSuppressWindow = 5 * time.Second
	// paneResizeRedrawGrace covers the poll tick after an agent pane resize: the pane content a
	// full-screen TUI re-renders at the new size is a redraw, not agent activity.
	paneResizeRedrawGrace = 5 * time.Second

	bracketedPasteStart       = "\x1b[200~"
	bracketedPasteEnd         = "\x1b[201~"
	bracketedPasteIdleTimeout = 5 * time.Second
	bracketedPasteMaxDuration = 30 * time.Second
)

type bracketedPasteTracker struct {
	inPaste   bool
	matchLen  int
	startedAt time.Time
	lastAt    time.Time
}

func (t *bracketedPasteTracker) reset() {
	t.inPaste = false
	t.matchLen = 0
	t.startedAt = time.Time{}
	t.lastAt = time.Time{}
}

// feed scans PTY input bytes incrementally across frames for unbracketed Enter (\r or \n)
// while tracking bracketed paste start (\x1b[200~) and end (\x1b[201~) markers, even when
// split across chunk boundaries. Ctrl+C (\x03) and idle/max-duration timeouts recover from
// an unterminated paste so input handling can never wedge permanently.
func (t *bracketedPasteTracker) feed(data []byte, now time.Time) bool {
	if len(data) == 0 {
		return false
	}
	if t.inPaste || t.matchLen > 0 {
		if (!t.lastAt.IsZero() && now.Sub(t.lastAt) > bracketedPasteIdleTimeout) ||
			(t.inPaste && !t.startedAt.IsZero() && now.Sub(t.startedAt) > bracketedPasteMaxDuration) {
			t.reset()
		}
	}

	hasSubmit := false
	for _, b := range data {
		if b == 0x03 { // Ctrl+C aborts any active/stuck bracketed paste
			t.reset()
			continue
		}

		if !t.inPaste {
			if b == '\r' || b == '\n' {
				hasSubmit = true
				t.matchLen = 0
				continue
			}
			if b == bracketedPasteStart[t.matchLen] {
				t.matchLen++
				if t.matchLen == len(bracketedPasteStart) {
					t.inPaste = true
					t.matchLen = 0
					t.startedAt = now
				}
			} else if b == bracketedPasteStart[0] {
				t.matchLen = 1
			} else {
				t.matchLen = 0
			}
		} else {
			if b == bracketedPasteEnd[t.matchLen] {
				t.matchLen++
				if t.matchLen == len(bracketedPasteEnd) {
					t.reset()
				}
			} else if b == bracketedPasteEnd[0] {
				t.matchLen = 1
			} else {
				t.matchLen = 0
			}
		}
	}

	if t.inPaste || t.matchLen > 0 {
		t.lastAt = now
	} else {
		t.lastAt = time.Time{}
	}
	return hasSubmit
}

type persistOp struct {
	upsert       *store.RuntimeState
	deleteKey    string
	deleteTmuxID string
}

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
	avBoundByHook  bool
	updatedAt      time.Time
	lastOutputAt   time.Time
	lastBellAt     time.Time
	lastStopAt     time.Time
	tmuxActivityAt int64
	lastCaptureSum string
	paneWidth      int
	paneHeight     int
	paneResizedAt  time.Time
	bellFlagActive bool
	paste          bracketedPasteTracker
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
	nowFn atomic.Pointer[func() time.Time]

	mu      sync.RWMutex
	records []*sessionRecord
	byTmux  map[string]*sessionRecord
	byAV    map[string]*sessionRecord

	avToTmux map[string]string
	tmuxToAV map[string]string

	hasSyncedLive bool
	liveTopology  map[string]liveTopologyEntry

	focusClients map[string]focusTarget

	persistCh chan persistOp

	subMu       sync.RWMutex
	nextSubID   uint64
	subscribers map[uint64]chan SSEEvent

	wg sync.WaitGroup
}

func NewMachine(st *store.Store) *Machine {
	m := &Machine{
		store:        st,
		byTmux:       make(map[string]*sessionRecord),
		byAV:         make(map[string]*sessionRecord),
		avToTmux:     make(map[string]string),
		tmuxToAV:     make(map[string]string),
		focusClients: make(map[string]focusTarget),
		persistCh:    make(chan persistOp, 512),
		subscribers:  make(map[uint64]chan SSEEvent),
	}
	defaultNow := time.Now
	m.nowFn.Store(&defaultNow)
	if st != nil {
		m.loadInitialStates(context.Background())
	}
	return m
}

func (m *Machine) SetNowFunc(fn func() time.Time) {
	if fn != nil {
		f := fn
		m.nowFn.Store(&f)
	}
}

func (m *Machine) now() time.Time {
	if fnPtr := m.nowFn.Load(); fnPtr != nil && *fnPtr != nil {
		return (*fnPtr)().UTC()
	}
	return time.Now().UTC()
}

func (m *Machine) loadInitialStates(ctx context.Context) {
	rows, err := m.store.ListRuntimeStates(ctx)
	if err != nil {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool {
		ti, errI := time.Parse(time.RFC3339Nano, rows[i].UpdatedAt)
		tj, errJ := time.Parse(time.RFC3339Nano, rows[j].UpdatedAt)
		if errI == nil && errJ == nil && !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return rows[i].UpdatedAt < rows[j].UpdatedAt
	})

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
		if rec.tmuxSessionID == "" {
			// Legacy unmatched external hook row without a tmux session: discard and clean up.
			m.enqueueDeleteLocked(rec.nodeKey)
			continue
		}
		if prev, exists := m.byTmux[rec.tmuxSessionID]; exists && prev != rec {
			m.cleanupRecordAliasesLocked(prev)
			m.removeRecordLocked(prev)
			m.enqueueDeleteLocked(prev.nodeKey)
		}
		m.byTmux[rec.tmuxSessionID] = rec
		m.records = append(m.records, rec)

		isTmuxKey := strings.HasPrefix(rec.nodeKey, "tmux:")
		if rec.avSessionID != "" && (!isTmuxKey || m.byAV[rec.avSessionID] == nil) {
			m.byAV[rec.avSessionID] = rec
			if rec.tmuxSessionID != "" {
				m.avToTmux[rec.avSessionID] = rec.tmuxSessionID
				m.tmuxToAV[rec.tmuxSessionID] = rec.avSessionID
			}
		}
	}
}

func (m *Machine) cleanupRecordAliasesLocked(rec *sessionRecord) {
	if rec == nil {
		return
	}
	if rec.tmuxSessionID != "" {
		if m.byTmux[rec.tmuxSessionID] == rec {
			delete(m.byTmux, rec.tmuxSessionID)
		}
		if rec.avSessionID != "" && m.tmuxToAV[rec.tmuxSessionID] == rec.avSessionID {
			delete(m.tmuxToAV, rec.tmuxSessionID)
		}
	}
	if rec.avSessionID != "" {
		if m.byAV[rec.avSessionID] == rec {
			delete(m.byAV, rec.avSessionID)
		}
		if rec.tmuxSessionID != "" && m.avToTmux[rec.avSessionID] == rec.tmuxSessionID {
			delete(m.avToTmux, rec.avSessionID)
		}
	}
}

func (m *Machine) enqueuePersistLocked(row store.RuntimeState) {
	if m.store == nil || row.SessionKey == "" {
		return
	}
	cp := row
	select {
	case m.persistCh <- persistOp{upsert: &cp}:
	default:
		// Drop if channel saturated so hook handler stays <50ms
	}
}

func (m *Machine) enqueueDeleteLocked(sessionKey string) {
	if m.store == nil || strings.TrimSpace(sessionKey) == "" {
		return
	}
	select {
	case m.persistCh <- persistOp{deleteKey: sessionKey}:
	default:
	}
}

func (m *Machine) enqueueDeleteByTmuxLocked(tmuxSessionID string) {
	if m.store == nil || strings.TrimSpace(tmuxSessionID) == "" {
		return
	}
	select {
	case m.persistCh <- persistOp{deleteTmuxID: tmuxSessionID}:
	default:
	}
}

func (m *Machine) execPersistOp(op persistOp) {
	if m.store == nil {
		return
	}
	saveCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if op.upsert != nil {
		_ = m.store.UpsertRuntimeState(saveCtx, *op.upsert)
	} else if op.deleteKey != "" {
		_ = m.store.DeleteRuntimeState(saveCtx, op.deleteKey)
	} else if op.deleteTmuxID != "" {
		_ = m.store.DeleteRuntimeStateByTmux(saveCtx, op.deleteTmuxID)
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
				case op := <-m.persistCh:
					m.execPersistOp(op)
				default:
					return
				}
			}
		case op := <-m.persistCh:
			m.execPersistOp(op)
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

func avOwnershipPriority(info LiveSessionInfo) int {
	if info.AVSessionID == "" {
		return 0
	}
	if strings.HasPrefix(info.NodeKey, "tmux:") {
		return 1
	}
	if info.Hidden {
		return 2
	}
	return 3
}

func (m *Machine) hasOtherLiveRecordWithNodeKeyLocked(nodeKey string, exclude *sessionRecord) bool {
	if nodeKey == "" {
		return false
	}
	for _, r := range m.records {
		if r == exclude {
			continue
		}
		if r.tmuxSessionID != "" && r.nodeKey == nodeKey {
			return true
		}
	}
	return false
}

func (m *Machine) promoteAVOwnerLocked(avSessionID string, nonHiddenOnly bool) {
	if avSessionID == "" {
		return
	}
	var candidate *sessionRecord
	for _, r := range m.records {
		if r.tmuxSessionID == "" || r.avSessionID != avSessionID {
			continue
		}
		if m.byTmux[r.tmuxSessionID] != r {
			continue
		}
		if nonHiddenOnly && r.hidden {
			continue
		}
		if candidate == nil {
			candidate = r
			continue
		}
		if candidate.hidden && !r.hidden {
			candidate = r
		} else if candidate.hidden == r.hidden &&
			strings.HasPrefix(candidate.nodeKey, "tmux:") && !strings.HasPrefix(r.nodeKey, "tmux:") {
			candidate = r
		}
	}
	if candidate != nil {
		if prev := m.byAV[avSessionID]; prev != nil && prev != candidate &&
			prev.tmuxSessionID != "" && m.tmuxToAV[prev.tmuxSessionID] == avSessionID {
			delete(m.tmuxToAV, prev.tmuxSessionID)
		}
		m.byAV[avSessionID] = candidate
		m.avToTmux[avSessionID] = candidate.tmuxSessionID
		m.tmuxToAV[candidate.tmuxSessionID] = avSessionID
	}
}

func focusTargetsTmux(ft focusTarget, tmuxSessionID string) bool {
	if ft.tmuxSessionID == tmuxSessionID {
		return true
	}
	if ft.tmuxSessionID == "" && (ft.nodeKey == "tmux:"+tmuxSessionID || strings.HasPrefix(ft.nodeKey, "tmux:"+tmuxSessionID+":")) {
		return true
	}
	return false
}

// RemoveTmuxSession removes in-memory records, aliases, focus targets, topology entries,
// and queues ordered SQLite deletions for a killed tmux session.
func (m *Machine) RemoveTmuxSession(tmuxSessionID string) {
	tmuxSessionID = strings.TrimSpace(tmuxSessionID)
	if tmuxSessionID == "" {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var removedKeys []string
	var removedAVs []string
	kept := m.records[:0]
	for _, rec := range m.records {
		if rec.tmuxSessionID == tmuxSessionID {
			m.cleanupRecordAliasesLocked(rec)
			if rec.nodeKey != "" {
				removedKeys = append(removedKeys, rec.nodeKey)
			}
			if rec.avSessionID != "" {
				removedAVs = append(removedAVs, rec.avSessionID)
			}
			continue
		}
		kept = append(kept, rec)
	}
	m.records = kept

	if rec, ok := m.byTmux[tmuxSessionID]; ok {
		m.cleanupRecordAliasesLocked(rec)
	}
	if mappedAV, ok := m.tmuxToAV[tmuxSessionID]; ok {
		delete(m.tmuxToAV, tmuxSessionID)
		if m.avToTmux[mappedAV] == tmuxSessionID {
			delete(m.avToTmux, mappedAV)
		}
	}

	for _, avID := range removedAVs {
		if m.byAV[avID] == nil {
			m.promoteAVOwnerLocked(avID, false)
		}
	}

	for _, key := range removedKeys {
		if !m.hasOtherLiveRecordWithNodeKeyLocked(key, nil) {
			m.enqueueDeleteLocked(key)
		}
	}
	m.enqueueDeleteByTmuxLocked(tmuxSessionID)

	if m.liveTopology != nil {
		delete(m.liveTopology, tmuxSessionID)
	}
	for cid, ft := range m.focusClients {
		if focusTargetsTmux(ft, tmuxSessionID) {
			delete(m.focusClients, cid)
		}
	}
}

// SetSessionHidden immediately updates the hidden flag for a live tmux session in memory,
// pruning stale focus targets and transferring AV hook ownership away from collapsed sessions.
func (m *Machine) SetSessionHidden(tmuxSessionID string, hidden bool) {
	tmuxSessionID = strings.TrimSpace(tmuxSessionID)
	if tmuxSessionID == "" {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	var affected []*sessionRecord
	for _, rec := range m.records {
		if rec.tmuxSessionID == tmuxSessionID {
			rec.hidden = hidden
			affected = append(affected, rec)
		}
	}
	if entry, ok := m.liveTopology[tmuxSessionID]; ok {
		entry.hidden = hidden
		m.liveTopology[tmuxSessionID] = entry
	}

	if hidden {
		for cid, ft := range m.focusClients {
			if focusTargetsTmux(ft, tmuxSessionID) {
				delete(m.focusClients, cid)
			}
		}
		for _, rec := range affected {
			if rec.avSessionID != "" && m.byAV[rec.avSessionID] == rec {
				m.promoteAVOwnerLocked(rec.avSessionID, true)
			}
		}
	} else {
		for _, rec := range affected {
			if rec.avSessionID != "" {
				cur := m.byAV[rec.avSessionID]
				if cur == nil || cur.hidden {
					if cur != nil && cur != rec && cur.tmuxSessionID != "" && m.tmuxToAV[cur.tmuxSessionID] == rec.avSessionID {
						delete(m.tmuxToAV, cur.tmuxSessionID)
					}
					m.byAV[rec.avSessionID] = rec
					m.avToTmux[rec.avSessionID] = rec.tmuxSessionID
					m.tmuxToAV[rec.tmuxSessionID] = rec.avSessionID
				}
			}
		}
	}
}

func (m *Machine) syncLiveSessions(sessions []LiveSessionInfo) bool {
	m.mu.Lock()

	liveInfoByTmux := make(map[string]LiveSessionInfo, len(sessions))
	for _, info := range sessions {
		if info.TmuxSessionID != "" {
			liveInfoByTmux[info.TmuxSessionID] = info
		}
	}

	var newlyBoundRecs []*sessionRecord
	upsert := func(info LiveSessionInfo) {
		rec, emitBound := m.upsertLiveRecordLocked(info, liveInfoByTmux)
		if emitBound && rec != nil {
			newlyBoundRecs = append(newlyBoundRecs, rec)
		}
	}

	// Process active non-hidden primary AV sessions first, then hidden primary AV sessions,
	// then remaining sessions (no AVSessionID or explicit duplicate tmux:-keyed) so active
	// primary sessions deterministically retain byAV / avToTmux ownership.
	for _, info := range sessions {
		if !info.Hidden && info.AVSessionID != "" && !strings.HasPrefix(info.NodeKey, "tmux:") {
			upsert(info)
		}
	}
	for _, info := range sessions {
		if info.Hidden && info.AVSessionID != "" && !strings.HasPrefix(info.NodeKey, "tmux:") {
			upsert(info)
		}
	}
	for _, info := range sessions {
		if info.AVSessionID == "" || strings.HasPrefix(info.NodeKey, "tmux:") {
			upsert(info)
		}
	}

	// Prune records whose tmux session disappeared, orphaned non-canonical duplicates
	// sharing a live tmuxSessionID, plus stale unmatched external hooks.
	now := m.now()
	kept := m.records[:0]
	var prunedKeys []string
	for _, rec := range m.records {
		if rec.tmuxSessionID != "" {
			_, alive := liveInfoByTmux[rec.tmuxSessionID]
			isCanonical := m.byTmux[rec.tmuxSessionID] == rec
			if !alive || !isCanonical {
				m.cleanupRecordAliasesLocked(rec)
				if rec.nodeKey != "" {
					prunedKeys = append(prunedKeys, rec.nodeKey)
				}
				continue
			}
		} else if now.Sub(rec.updatedAt) > 30*time.Second {
			m.cleanupRecordAliasesLocked(rec)
			if rec.nodeKey != "" {
				prunedKeys = append(prunedKeys, rec.nodeKey)
			}
			continue
		}
		kept = append(kept, rec)
	}
	m.records = kept
	for _, key := range prunedKeys {
		if !m.hasOtherLiveRecordWithNodeKeyLocked(key, nil) {
			m.enqueueDeleteLocked(key)
		}
	}

	var bindEvents []SSEEvent
	if len(newlyBoundRecs) > 0 {
		unreadCount := m.unreadCountLocked()
		seen := make(map[*sessionRecord]struct{}, len(newlyBoundRecs))
		for _, rec := range newlyBoundRecs {
			if _, dup := seen[rec]; dup || rec.tmuxSessionID == "" {
				continue
			}
			seen[rec] = struct{}{}
			key := rec.nodeKey
			if key == "" && rec.tmuxSessionID != "" {
				key = "tmux:" + rec.tmuxSessionID
			} else if key == "" && rec.avSessionID != "" {
				key = "av:" + rec.avSessionID
			}
			shouldNotify := (rec.state == StateWaitingInput || rec.state == StateDone) && m.isCanonicalLiveLocked(rec)
			bindEvents = append(bindEvents, SSEEvent{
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
					UnreadCount:   unreadCount,
					ShouldNotify:  shouldNotify,
					Timestamp:     now.Format(time.RFC3339Nano),
				},
			})
		}
	}

	nextTopo := buildLiveTopology(sessions)
	topologyChanged := m.hasSyncedLive && !topologiesEqual(m.liveTopology, nextTopo)
	m.liveTopology = nextTopo
	m.hasSyncedLive = true
	m.mu.Unlock()

	for _, evt := range bindEvents {
		m.Broadcast(evt)
	}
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

func (m *Machine) upsertLiveRecordLocked(info LiveSessionInfo, liveInfoByTmux map[string]LiveSessionInfo) (*sessionRecord, bool) {
	var recTmux, recAV *sessionRecord
	if info.TmuxSessionID != "" {
		recTmux = m.byTmux[info.TmuxSessionID]
	}
	if info.AVSessionID != "" {
		recAV = m.byAV[info.AVSessionID]
	}

	avOwnedByOtherLiveTmux := false
	var avOwnerInfo LiveSessionInfo
	if recAV != nil && recAV.tmuxSessionID != "" && recAV.tmuxSessionID != info.TmuxSessionID {
		if ownerInfo, stillLive := liveInfoByTmux[recAV.tmuxSessionID]; stillLive {
			avOwnedByOtherLiveTmux = true
			avOwnerInfo = ownerInfo
		}
	}
	isExplicitDuplicate := info.AVSessionID != "" && strings.HasPrefix(info.NodeKey, "tmux:") && avOwnedByOtherLiveTmux

	var rec *sessionRecord
	shouldPersist := false
	adoptedAVState := false
	boundOrphanPending := false
	mergedAVNodeKey := ""

	switch {
	case recTmux != nil && recAV != nil && recTmux != recAV:
		if !avOwnedByOtherLiveTmux && !isExplicitDuplicate {
			if recTmux.avSessionID != "" && recTmux.avSessionID != info.AVSessionID {
				// Existing tmux session switched from a previous conversation to info.AVSessionID;
				// adopt recAV's state rather than carrying over the old conversation's state.
				recTmux.state = recAV.state
				recTmux.detail = recAV.detail
				recTmux.unreadDone = recAV.unreadDone
				recTmux.updatedAt = recAV.updatedAt
				recTmux.hasHooks = recAV.hasHooks
				recTmux.lastStopAt = recAV.lastStopAt
				recTmux.lastBellAt = recAV.lastBellAt
				recTmux.bellFlagActive = recAV.bellFlagActive
				if recAV.tmuxSessionID == "" && (recTmux.state == StateWaitingInput || recTmux.state == StateDone) {
					boundOrphanPending = true
				}
			} else {
				// Merge hook-created (or stale) AV record with tmux-created record for the same session.
				if recAV.updatedAt.After(recTmux.updatedAt) || StatePriority(recAV.state) > StatePriority(recTmux.state) {
					recTmux.state = recAV.state
					recTmux.detail = recAV.detail
					recTmux.unreadDone = recAV.unreadDone
					recTmux.updatedAt = recAV.updatedAt
					if recAV.tmuxSessionID == "" && (recTmux.state == StateWaitingInput || recTmux.state == StateDone) {
						boundOrphanPending = true
					}
				}
				recTmux.hasHooks = recTmux.hasHooks || recAV.hasHooks
				if recAV.lastStopAt.After(recTmux.lastStopAt) {
					recTmux.lastStopAt = recAV.lastStopAt
				}
				if recAV.lastBellAt.After(recTmux.lastBellAt) {
					recTmux.lastBellAt = recAV.lastBellAt
				}
			}
			adoptedAVState = true
			shouldPersist = true
			mergedAVNodeKey = recAV.nodeKey
			m.cleanupRecordAliasesLocked(recAV)
			m.removeRecordLocked(recAV)
		}
		rec = recTmux
	case recTmux != nil:
		rec = recTmux
	case recAV != nil && !avOwnedByOtherLiveTmux && !isExplicitDuplicate:
		if recAV.tmuxSessionID != "" && recAV.tmuxSessionID != info.TmuxSessionID {
			if m.byTmux[recAV.tmuxSessionID] == recAV {
				delete(m.byTmux, recAV.tmuxSessionID)
			}
			if m.tmuxToAV[recAV.tmuxSessionID] == recAV.avSessionID {
				delete(m.tmuxToAV, recAV.tmuxSessionID)
			}
		}
		if recAV.tmuxSessionID == "" && info.TmuxSessionID != "" &&
			(recAV.state == StateWaitingInput || recAV.state == StateDone) {
			boundOrphanPending = true
		}
		if recAV.tmuxSessionID != info.TmuxSessionID {
			shouldPersist = true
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

	oldAV := rec.avSessionID
	oldNodeKey := rec.nodeKey
	oldAgentType := rec.agentType
	tmuxRecycled := rec.tmuxCreatedAt != 0 && info.TmuxCreatedAt != 0 && rec.tmuxCreatedAt != info.TmuxCreatedAt

	// If tmux session was recycled (same $id? rare, or created_at changed), reset stale state
	if tmuxRecycled {
		rec.state = defaultStateForAgent(info.AgentType)
		rec.detail = ""
		rec.unreadDone = false
		rec.hasHooks = false
		rec.avBoundByHook = false
		rec.lastStopAt = time.Time{}
		rec.lastBellAt = time.Time{}
		rec.bellFlagActive = false
		rec.lastCaptureSum = ""
		shouldPersist = true
	}

	// Preserve a hook-bound avSessionID across transient polls that momentarily return
	// info.AVSessionID == "" while the agent is still running (and no other live tmux
	// session has claimed oldAV). Legitimate conversation switches (non-empty new
	// info.AVSessionID) or returning to shell/other still reset normally.
	preserveHookAV := recTmux != nil &&
		!tmuxRecycled &&
		oldAV != "" &&
		info.AVSessionID == "" &&
		rec.avBoundByHook &&
		(info.AgentType == "" || info.AgentType == "agy" || info.AgentType == "claude") &&
		m.byAV[oldAV] == rec

	// If an active tmux session switched to a different conversation (without adopting a fresh
	// hook record — including when the target AVSessionID is owned by another live tmux session)
	// or closed its agent conversation (e.g. returned to shell / started /new), reset stale state.
	if recTmux != nil && !adoptedAVState {
		if oldAV != "" && oldAV != info.AVSessionID && !preserveHookAV {
			rec.state = defaultStateForAgent(info.AgentType)
			rec.detail = ""
			rec.unreadDone = false
			rec.hasHooks = false
			rec.avBoundByHook = false
			rec.lastStopAt = time.Time{}
			rec.lastBellAt = time.Time{}
			rec.bellFlagActive = false
			shouldPersist = true
		} else if info.AgentType == "shell" && (oldAgentType == "agy" || oldAgentType == "claude") {
			rec.state = StateShell
			rec.detail = ""
			rec.unreadDone = false
			rec.hasHooks = false
			rec.avBoundByHook = false
			rec.lastStopAt = time.Time{}
			rec.lastBellAt = time.Time{}
			rec.bellFlagActive = false
			shouldPersist = true
		}
	}

	// If agent upgraded from shell/other to agy/claude and state was shell/other, normalize to idle
	if (info.AgentType == "agy" || info.AgentType == "claude") && (rec.state == StateShell || rec.state == StateOther) {
		rec.state = StateIdle
	}

	if oldAV != "" && oldAV != info.AVSessionID && !preserveHookAV {
		if m.byAV[oldAV] == rec {
			delete(m.byAV, oldAV)
		}
		if (rec.tmuxSessionID != "" && m.avToTmux[oldAV] == rec.tmuxSessionID) ||
			(info.TmuxSessionID != "" && m.avToTmux[oldAV] == info.TmuxSessionID) {
			delete(m.avToTmux, oldAV)
		}
		if rec.tmuxSessionID != "" && m.tmuxToAV[rec.tmuxSessionID] == oldAV {
			delete(m.tmuxToAV, rec.tmuxSessionID)
		}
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

	canClaimAV := !avOwnedByOtherLiveTmux && !isExplicitDuplicate
	if avOwnedByOtherLiveTmux && info.AVSessionID != "" {
		if avOwnerInfo.AVSessionID != info.AVSessionID ||
			avOwnershipPriority(info) > avOwnershipPriority(avOwnerInfo) {
			canClaimAV = true
		}
	}

	if info.AVSessionID != "" {
		rec.avSessionID = info.AVSessionID
		rec.avBoundByHook = false
		if canClaimAV {
			if prevOwner := m.byAV[info.AVSessionID]; prevOwner != nil && prevOwner != rec &&
				prevOwner.tmuxSessionID != "" && m.tmuxToAV[prevOwner.tmuxSessionID] == info.AVSessionID {
				delete(m.tmuxToAV, prevOwner.tmuxSessionID)
			}
			m.byAV[info.AVSessionID] = rec
			if rec.tmuxSessionID != "" {
				m.avToTmux[rec.avSessionID] = rec.tmuxSessionID
				m.tmuxToAV[rec.tmuxSessionID] = rec.avSessionID
			}
		}
	} else if oldAV != "" && !preserveHookAV {
		rec.avSessionID = ""
		rec.avBoundByHook = false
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

	// If an orphan Stop hook arrived before the first poller tick while the user was already
	// focused on this tmux session, re-evaluate the focused-stop -> idle rule on first bind.
	if boundOrphanPending && rec.state == StateDone && m.isFocusedLocked(rec) {
		rec.state = StateIdle
		rec.detail = ""
		rec.unreadDone = false
	}

	if oldNodeKey != "" && oldNodeKey != rec.nodeKey {
		if !m.hasOtherLiveRecordWithNodeKeyLocked(oldNodeKey, rec) {
			m.enqueueDeleteLocked(oldNodeKey)
		}
		shouldPersist = true
	}
	if mergedAVNodeKey != "" && mergedAVNodeKey != rec.nodeKey && mergedAVNodeKey != oldNodeKey &&
		!m.hasOtherLiveRecordWithNodeKeyLocked(mergedAVNodeKey, rec) {
		m.enqueueDeleteLocked(mergedAVNodeKey)
	}
	if shouldPersist && rec.nodeKey != "" && rec.tmuxSessionID != "" {
		agentType := rec.agentType
		if agentType == "" {
			agentType = "other"
		}
		m.enqueuePersistLocked(store.RuntimeState{
			SessionKey:    rec.nodeKey,
			AVSessionID:   rec.avSessionID,
			TmuxSessionID: rec.tmuxSessionID,
			AgentType:     agentType,
			ProfileID:     rec.profileID,
			State:         rec.state,
			Detail:        rec.detail,
			UnreadDone:    rec.unreadDone,
		})
	}
	return rec, boundOrphanPending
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

func (m *Machine) isCanonicalLiveLocked(rec *sessionRecord) bool {
	if rec == nil || rec.hidden || rec.tmuxSessionID == "" {
		return false
	}
	return m.byTmux[rec.tmuxSessionID] == rec
}

func isPendingRecord(rec *sessionRecord) bool {
	if rec == nil {
		return false
	}
	return rec.state == StateWaitingInput || rec.state == StateDone || rec.unreadDone
}

func (m *Machine) SnapshotStates() map[string]SessionState {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make(map[string]SessionState, len(m.records))
	for _, rec := range m.records {
		if !m.isCanonicalLiveLocked(rec) {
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
		if !m.isCanonicalLiveLocked(rec) {
			continue
		}
		if isPendingRecord(rec) {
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
		if ft.tmuxSessionID != "" && rec.tmuxSessionID != "" {
			if ft.tmuxSessionID == rec.tmuxSessionID {
				return true
			}
			continue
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

func (m *Machine) resolveRecordByPaneLocked(paneID string) *sessionRecord {
	if paneID == "" {
		return nil
	}
	var fallback *sessionRecord
	for _, r := range m.records {
		if r.tmuxSessionID == "" || r.agentPaneID != paneID {
			continue
		}
		if m.byTmux[r.tmuxSessionID] != r {
			continue
		}
		if !r.hidden {
			return r
		}
		if fallback == nil {
			fallback = r
		}
	}
	return fallback
}

// HandleHook ingests a normalized HookSignal (Layer 1) in <1ms without blocking on SQLite.
func (m *Machine) HandleHook(_ context.Context, sig *provider.HookSignal) error {
	if sig == nil || strings.TrimSpace(sig.EventName) == "" {
		return nil
	}

	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked("", "", sig.AVSessionID)
	if rec == nil || rec.tmuxSessionID == "" {
		var hinted *sessionRecord
		if sig.TmuxSessionID != "" {
			hinted = m.resolveRecordLocked("", sig.TmuxSessionID, "")
		}
		if hinted == nil && sig.TmuxPaneID != "" {
			hinted = m.resolveRecordByPaneLocked(sig.TmuxPaneID)
		}
		if hinted != nil && (sig.AVSessionID == "" || hinted.avSessionID == "" || hinted.avSessionID == sig.AVSessionID) {
			if rec != nil && rec != hinted && rec.tmuxSessionID == "" {
				m.cleanupRecordAliasesLocked(rec)
				m.removeRecordLocked(rec)
			}
			rec = hinted
		}
	}
	if rec != nil && rec.tmuxSessionID != "" && rec.avSessionID == "" && sig.AVSessionID != "" {
		existingAV := m.byAV[sig.AVSessionID]
		avClaimedByOtherLive := existingAV != nil && existingAV != rec &&
			existingAV.tmuxSessionID != "" && m.byTmux[existingAV.tmuxSessionID] == existingAV
		if !avClaimedByOtherLive {
			if existingAV != nil && existingAV != rec && existingAV.tmuxSessionID == "" {
				m.cleanupRecordAliasesLocked(existingAV)
				m.removeRecordLocked(existingAV)
			}
			rec.avSessionID = sig.AVSessionID
			rec.avBoundByHook = true
			m.byAV[sig.AVSessionID] = rec
			m.avToTmux[sig.AVSessionID] = rec.tmuxSessionID
			m.tmuxToAV[rec.tmuxSessionID] = sig.AVSessionID
		}
	}
	if rec == nil {
		now := m.now()
		nodeKey := ""
		if sig.AVSessionID != "" {
			nodeKey = "av:" + sig.AVSessionID
		}
		profileID := sig.ProfileID
		if profileID == "" {
			switch sig.AgentType {
			case "agy":
				profileID = "agy"
			case "claude":
				profileID = "claude"
			}
		}
		rec = &sessionRecord{
			nodeKey:      nodeKey,
			avSessionID:  sig.AVSessionID,
			agentType:    sig.AgentType,
			profileID:    profileID,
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
	} else if rec.profileID == "" {
		switch sig.AgentType {
		case "agy":
			rec.profileID = "agy"
		case "claude":
			rec.profileID = "claude"
		}
	}
	rec.hasHooks = true

	var newState, newDetail string
	var newUnread bool
	switch sig.EventName {
	case "session_start", "session_end":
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
			newUnread = rec.unreadDone
		}
	case "post_tool", "post_invocation":
		newState = StateWorking
		newDetail = ""
		newUnread = rec.unreadDone
	case "stop":
		switch {
		case sig.Canceled:
			rec.lastStopAt = m.now()
			newState = StateIdle
			newDetail = ""
			newUnread = false
		case sig.ErrorText != "" || sig.WaitingHint:
			rec.lastStopAt = m.now()
			newState = StateWaitingInput
			if sig.ErrorText != "" {
				newDetail = sig.ErrorText
			} else {
				newDetail = sig.Detail
			}
			newUnread = false
		case sig.NotFullyIdle:
			// Turn ended while background tasks/subagents are still active (e.g. fullyIdle=false):
			// session is NOT finished yet, so keep working and suppress completion notification.
			newState = StateWorking
			newDetail = ""
			newUnread = rec.unreadDone
		case m.isFocusedLocked(rec):
			rec.lastStopAt = m.now()
			newState = StateIdle
			newDetail = ""
			newUnread = false
		default:
			rec.lastStopAt = m.now()
			newState = StateDone
			newDetail = ""
			newUnread = true
		}
	}

	if newState != "" {
		evt = m.applyTransitionLocked(rec, newState, newDetail, newUnread, true)
	}
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
	return nil
}

// HandleBellOrOSC processes Layer 2 bell/OSC signals from PTY stream or tmux window_bell_flag.
// Bare BEL (\x07, detail=="") is suppressed when Layer 1 hooks are active on the session,
// shortly after a Stop hook, or while the user is actively focused on an idle terminal.
func (m *Machine) HandleBellOrOSC(tmuxID, detail string) {
	if tmuxID == "" {
		return
	}
	trimmedDetail := strings.TrimSpace(detail)
	isOSC := trimmedDetail != ""

	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked("", tmuxID, "")
	if rec != nil {
		now := m.now()
		if now.Sub(rec.lastBellAt) >= 2*time.Second &&
			(rec.lastStopAt.IsZero() || now.Sub(rec.lastStopAt) >= postStopBellSuppressWindow) {
			eligible := false
			if rec.hasHooks {
				// Layer 1 hooks already classify ask_question/errors/stop accurately; ignore bare BEL
				// (such as completion-notifier ring_bell()) and only allow explicit OSC while working.
				eligible = isOSC && rec.state == StateWorking
			} else if rec.state == StateWorking {
				eligible = true
			} else if rec.state == StateIdle && (rec.agentType == "agy" || rec.agentType == "claude") {
				// Never turn an idle terminal the user is actively focused on into waiting_input.
				eligible = !m.isFocusedLocked(rec)
			}
			if eligible {
				rec.lastBellAt = now
				evt = m.applyTransitionLocked(rec, StateWaitingInput, trimmedDetail, false, true)
			}
		}
	}
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
}

// HandlePTYInput detects Enter (\r / \n) sent by user outside bracketed paste
// (\x1b[200~ ... \x1b[201~) to clear waiting_input/done.
func (m *Machine) HandlePTYInput(tmuxID string, data []byte) {
	if tmuxID == "" || len(data) == 0 {
		return
	}
	now := m.now()
	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked("", tmuxID, "")
	if rec != nil && rec.paste.feed(data, now) {
		rec.lastOutputAt = now
		switch {
		case rec.state == StateWaitingInput:
			evt = m.applyTransitionLocked(rec, StateWorking, "", false, false)
		case rec.state == StateDone:
			evt = m.applyTransitionLocked(rec, defaultStateForAgent(rec.agentType), "", false, false)
		case rec.unreadDone:
			evt = m.applyTransitionLocked(rec, rec.state, rec.detail, false, false)
		}
	}
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
}

// ResetPTYInput clears transient PTY input parser state (such as an incomplete
// bracketed paste) when a WebSocket client disconnects.
func (m *Machine) ResetPTYInput(tmuxID string) {
	if tmuxID == "" {
		return
	}
	m.mu.Lock()
	if rec := m.resolveRecordLocked("", tmuxID, ""); rec != nil {
		rec.paste.reset()
	}
	m.mu.Unlock()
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
		if rec.state != StateWaitingInput && (rec.state == StateDone || rec.unreadDone) {
			nextState := rec.state
			nextDetail := rec.detail
			if nextState == StateDone {
				nextState = defaultStateForAgent(rec.agentType)
				nextDetail = ""
			}
			evt = m.applyTransitionLocked(rec, nextState, nextDetail, false, false)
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

// ClearPending manually dismisses waiting_input / done / unread_done on a session,
// resetting done/waiting_input back to its default idle/shell/other state (or preserving
// working while clearing unread_done) and broadcasting the change.
func (m *Machine) ClearPending(_ context.Context, nodeKey, tmuxID string) (unreadCount int, currentState string, cleared bool) {
	nodeKey = strings.TrimSpace(nodeKey)
	tmuxID = strings.TrimSpace(tmuxID)

	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked(nodeKey, tmuxID, "")
	if rec != nil && tmuxID != "" && rec.tmuxSessionID != tmuxID {
		rec = nil
	}
	if rec != nil {
		if isPendingRecord(rec) {
			nextState := defaultStateForAgent(rec.agentType)
			nextDetail := ""
			if rec.state == StateWorking {
				nextState = StateWorking
				nextDetail = rec.detail
			}
			evt = m.applyTransitionLocked(rec, nextState, nextDetail, false, false)
			cleared = true
		}
		currentState = rec.state
	}
	unreadCount = m.unreadCountLocked()
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
	return unreadCount, currentState, cleared
}

// MarkUnread manually marks a canonical live session as unread/pending so it increments
// UnreadCount and is reachable via JumpNext without triggering toast notifications.
// Active focus leases targeting this session are cleared so subsequent completion hooks
// do not treat the session as already attended.
func (m *Machine) MarkUnread(_ context.Context, nodeKey, tmuxID string) (unreadCount int, currentState string, unreadDone bool, marked bool, found bool) {
	nodeKey = strings.TrimSpace(nodeKey)
	tmuxID = strings.TrimSpace(tmuxID)

	var evt *SSEEvent
	m.mu.Lock()
	rec := m.resolveRecordLocked(nodeKey, tmuxID, "")
	if rec != nil && tmuxID != "" && rec.tmuxSessionID != tmuxID {
		rec = nil
	}
	if rec == nil || !m.isCanonicalLiveLocked(rec) {
		unreadCount = m.unreadCountLocked()
		m.mu.Unlock()
		return unreadCount, "", false, false, false
	}

	found = true
	for cid, ft := range m.focusClients {
		if focusTargetsTmux(ft, rec.tmuxSessionID) {
			delete(m.focusClients, cid)
		}
	}

	if !isPendingRecord(rec) {
		if rec.state == StateWorking {
			evt = m.applyTransitionLocked(rec, StateWorking, rec.detail, true, false)
		} else {
			evt = m.applyTransitionLocked(rec, StateDone, "", true, false)
		}
		marked = true
	} else if rec.state == StateDone && !rec.unreadDone {
		evt = m.applyTransitionLocked(rec, StateDone, rec.detail, true, false)
		marked = true
	}

	currentState = rec.state
	unreadDone = rec.unreadDone
	unreadCount = m.unreadCountLocked()
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
	return unreadCount, currentState, unreadDone, marked, found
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
		if !m.isCanonicalLiveLocked(rec) {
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
		bellRising bool
	}
	var toCapture []captureReq

	tickStart := m.now()
	m.mu.Lock()
	for _, info := range live {
		rec := m.byTmux[info.TmuxSessionID]
		if rec == nil {
			continue
		}
		if info.AgentPaneWidth > 0 && info.AgentPaneHeight > 0 {
			if rec.paneWidth > 0 && (rec.paneWidth != info.AgentPaneWidth || rec.paneHeight != info.AgentPaneHeight) {
				rec.paneResizedAt = tickStart
			}
			rec.paneWidth, rec.paneHeight = info.AgentPaneWidth, info.AgentPaneHeight
		}
		bellRising := info.BellFlag && !rec.bellFlagActive
		rec.bellFlagActive = info.BellFlag
		if info.Hidden {
			continue
		}
		needCapture := info.AgentPaneID != "" && (rec.state == StateWorking || (info.ActivityAt != 0 && info.ActivityAt != rec.tmuxActivityAt))
		if needCapture || bellRising {
			toCapture = append(toCapture, captureReq{
				tmuxID:     info.TmuxSessionID,
				paneID:     info.AgentPaneID,
				activityAt: info.ActivityAt,
				bellRising: bellRising,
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

		// Layer 2: tmux window_bell_flag rising edge (skipped when Layer 1 hooks are active or right after Stop)
		if res.req.bellRising &&
			!rec.hasHooks &&
			now.Sub(rec.lastBellAt) >= 2*time.Second &&
			(rec.lastStopAt.IsZero() || now.Sub(rec.lastStopAt) >= postStopBellSuppressWindow) {
			eligible := false
			bellDetail := lastNonEmptyLine(res.captureText)
			if rec.state == StateWorking {
				eligible = true
			} else if rec.state == StateIdle && (rec.agentType == "agy" || rec.agentType == "claude") && !m.isFocusedLocked(rec) {
				if matchLine := matchApprovalPrompt(res.captureText); matchLine != "" {
					eligible = true
					bellDetail = matchLine
				}
			}
			if eligible {
				rec.lastBellAt = now
				if evt := m.applyTransitionLocked(rec, StateWaitingInput, bellDetail, false, true); evt != nil {
					events = append(events, *evt)
				}
				continue
			}
		}

		// Layer 2: >=8s output silence + approval prompt regex while working
		if rec.state == StateWorking && now.Sub(rec.lastOutputAt) >= 8*time.Second {
			if matchLine := matchApprovalPrompt(res.captureText); matchLine != "" {
				if evt := m.applyTransitionLocked(rec, StateWaitingInput, matchLine, false, true); evt != nil {
					events = append(events, *evt)
				}
				continue
			}
		}

		// Layer 3: non-hooked claude/other activity fallback (passive visual state only;
		// never triggers toast/taskbar-flash notifications because a 5s stdout pause does not
		// prove a turn has actually completed). Activity is only ever the agent pane's own content
		// changing: the attached clients' byte stream also carries tmux's full-screen repaints
		// (attach, resize) and status-line refreshes, so it is not used here. A change right after
		// the pane was resized is the TUI re-rendering at the new size, not the agent working.
		if !rec.hasHooks && (rec.agentType == "claude" || rec.agentType == "other") {
			resizeRedraw := !rec.paneResizedAt.IsZero() && now.Sub(rec.paneResizedAt) < paneResizeRedrawGrace
			if activityChanged && captureChanged && !resizeRedraw &&
				(rec.state == StateIdle || rec.state == StateOther || rec.state == StateDone) {
				if evt := m.applyTransitionLocked(rec, StateWorking, "", false, false); evt != nil {
					events = append(events, *evt)
				}
				continue
			}
			if rec.state == StateWorking && now.Sub(rec.lastOutputAt) >= 5*time.Second {
				if m.isFocusedLocked(rec) {
					if evt := m.applyTransitionLocked(rec, StateIdle, "", false, false); evt != nil {
						events = append(events, *evt)
					}
				} else {
					if evt := m.applyTransitionLocked(rec, StateDone, "", true, false); evt != nil {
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

func (m *Machine) applyTransitionLocked(rec *sessionRecord, newState, newDetail string, newUnread, allowNotify bool) *SSEEvent {
	now := m.now()
	changed := rec.state != newState || rec.detail != newDetail || rec.unreadDone != newUnread
	rec.state = newState
	rec.detail = newDetail
	rec.unreadDone = newUnread
	rec.updatedAt = now
	if newState == StateWorking {
		rec.lastOutputAt = now
	}

	if !changed || rec.tmuxSessionID == "" {
		return nil
	}

	key := rec.nodeKey
	if key == "" && rec.tmuxSessionID != "" {
		key = "tmux:" + rec.tmuxSessionID
	} else if key == "" && rec.avSessionID != "" {
		key = "av:" + rec.avSessionID
	}

	if m.store != nil && key != "" && rec.tmuxSessionID != "" {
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
		m.enqueuePersistLocked(row)
	}

	shouldNotify := allowNotify && (newState == StateWaitingInput || newState == StateDone) && m.isCanonicalLiveLocked(rec)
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
