package state

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/whr-pc/agentmux/internal/health"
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

var approvalPromptRe = regexp.MustCompile(`(?i)(\[y/n\]|\(y/n\)|allow once|always allow|approve|press enter|do you want to|would you like to)`)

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
	// ActivityAt is tmux #{window_activity} of the window holding the agent pane (unix
	// seconds; #{session_activity} only when that is unknown). It moves with that window's
	// pane output, whether or not anyone typed through a tmux client (R2-M-11), and gates the
	// poller's capture-pane: a capture is taken only while working or after it changed.
	ActivityAt int64
	// InputAt is tmux #{session_activity} (unix seconds): the last key, mouse or focus event
	// any attached client (the web terminal included) sent to the session, or its last attach.
	// Layer 3 uses it to tell the TUI echoing the user (scrolling, typing, clicking) from the
	// agent printing on its own. 0 = unknown, which turns that check off (it is also 0 when
	// ActivityAt fell back to #{session_activity}, since the two cannot then be compared).
	InputAt       int64
	AgentType     string
	ProfileID     string
	AVSessionID   string
	AVParentChain string
	RawCID        string
	// Title is the title the session's tree node shows (Build copies it).
	Title   string
	Project string
	Hidden  bool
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
	Highlighted   bool   `json:"highlighted"`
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

	// encoded is Data as JSON, set once by Broadcast for all subscribers (R3-L-26).
	encoded []byte
}

// EncodedData returns Data as JSON: the encoding Broadcast made once for every
// subscriber, or a fresh one for an event that did not come from Broadcast.
func (e SSEEvent) EncodedData() ([]byte, error) {
	if e.encoded != nil {
		return e.encoded, nil
	}
	return json.Marshal(e.Data)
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
	Highlighted   bool   `json:"highlighted"`
	UnreadCount   int    `json:"unread_count"`
	ShouldNotify  bool   `json:"should_notify"`
	Timestamp     string `json:"timestamp"`
}

type TreeUpdatedPayload struct {
	Reason    string `json:"reason"`
	Timestamp string `json:"timestamp"`
}

// SessionTitle is the new title of a live session.
type SessionTitle struct {
	NodeKey       string `json:"node_key"`
	TmuxSessionID string `json:"tmux_session_id"`
	TmuxCreatedAt int64  `json:"tmux_created_at"`
	Title         string `json:"title"`
}

// TitlesChangedPayload lists the sessions whose title changed while the tree kept its
// shape (R4F-25). Clients retitle those nodes and order their siblings again.
type TitlesChangedPayload struct {
	Titles    []SessionTitle `json:"titles"`
	Timestamp string         `json:"timestamp"`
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
	// inputEchoWindowSecs: pane output at most this many seconds (tmux's activity times are
	// whole seconds) after the session's last client input is the TUI answering that input,
	// not the agent working. A full-screen TUI redraws the moment the user scrolls, types or
	// clicks; an agent turn keeps a spinner/timer moving every second, so its output soon
	// lands past the window and is detected a tick or two later.
	inputEchoWindowSecs = 2

	bracketedPasteStart       = "\x1b[200~"
	bracketedPasteEnd         = "\x1b[201~"
	bracketedPasteIdleTimeout = 5 * time.Second
	bracketedPasteMaxDuration = 30 * time.Second

	// A poll that detects the same agent but no AV session ID only drops the
	// previously detected ID (and resets state/unread/hasHooks) once the ID has been
	// missing for avMissResetPolls consecutive syncs spanning at least avMissResetAfter.
	// Single misses happen when Claude rewrites sessions/<pid>.json mid-read, when
	// several sessions share a cwd, or when an AGY presence lock flickers (R2-M-05).
	avMissResetPolls = 3
	avMissResetAfter = 5 * time.Second

	// restoredWorkingQuietAfter: a session restored from SQLite as working that is not
	// covered by Layer 3 (hooked, or AGY) is re-checked: once no hook has arrived since
	// the restart and its pane has been static this long, the Stop hook was most likely
	// missed while AgentMux was down (R2-L-10). Agent TUIs animate a spinner/timer while
	// a turn is running, so a static pane is a reliable "turn over" signal.
	restoredWorkingQuietAfter = 15 * time.Second

	// subscriberBuffer is the per-SSE-subscriber event queue. A subscriber whose
	// queue overflows is closed so its client reconnects and resyncs from a fresh
	// snapshot (R2-L-11); the buffer covers a slow initial snapshot Build (bounded
	// at 10s) even while update_status is published every ~150ms.
	subscriberBuffer = 256
)

// pollCaptureTimeout bounds each capture-pane call made by PollTick and
// pollScanTimeout bounds one live-session scan of the poller, so a hung tmux server
// cannot silence Layer 2/3 detection and topology broadcasts for good (R2-L-12).
// Vars for tests.
var (
	pollCaptureTimeout = 3 * time.Second
	pollScanTimeout    = 10 * time.Second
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
	highlighted    bool
	hasHooks       bool
	avBoundByHook  bool
	updatedAt      time.Time
	lastOutputAt   time.Time
	lastBellAt     time.Time
	lastStopAt     time.Time
	tmuxActivityAt int64
	lastCaptureSum string
	// lastCaptureText / lastCaptureWall (R3-M-24): the text behind lastCaptureSum and
	// the wall-clock second (of the poll tick) it was taken in. A working pane whose
	// #{window_activity} has not moved since is evaluated on this text instead of
	// being captured again.
	lastCaptureText string
	lastCaptureWall int64
	paneWidth       int
	paneHeight      int
	paneResizedAt   time.Time
	bellFlagActive  bool
	paste           bracketedPasteTracker

	// avMissCount / avMissSince track consecutive syncs that reported this session's
	// agent without its AV session ID (see avMissResetPolls).
	avMissCount int
	avMissSince time.Time

	// restoredWorking: state "working" was restored from SQLite and no hook has been
	// seen since (see restoredWorkingQuietAfter). restoreInferredDone: the resulting
	// done/unread was inferred, so a hook proving the turn is still running clears it.
	restoredWorking     bool
	restoreInferredDone bool

	// waitingSince / waitingSum (R3-M-02): when the session entered waiting_input and
	// the capture of its pane while waiting (the question / prompt on screen). Layer 3
	// leaves waiting_input once the pane moves away from that screen. An empty
	// waitingSum is taken from the next capture requested after waitingSince.
	waitingSince time.Time
	waitingSum   string

	// R4-state-03, see claude_screen.go. waitingOnDialog: a hook reported a permission or
	// question dialog; waitingPromptSeen: one was on screen since waitingSince;
	// dialogAnswered: it went away, and no hook has come since.
	// turnInBackground: the last turn ended with background tasks or crons pending, so the
	// session is working by design (#16) although its screen is quiet. turnOver*: the
	// screen that says the turn is over, since when, and its last output (tmux seconds).
	waitingOnDialog   bool
	waitingPromptSeen bool
	dialogAnswered    bool
	turnInBackground  bool
	claudeHintSeen    bool
	turnOverBody      string
	turnOverSince     time.Time
	turnOverOutputAt  int64
	// R4F-06: permissionHook: this session reports its permission dialogs itself.
	// dialogReminder*: a notification about one that has yet to be checked on screen.
	permissionHook       bool
	dialogReminderAt     time.Time
	dialogReminderDetail string

	// l3TurnFromSum / l3TurnFromState: the capture and state a Layer 3 turn started from,
	// recorded when pane activity took the session to working. Agent TUIs flash transient
	// notices on their own (Claude Code's periodic "Checking for updates…" for about a
	// second); a turn that goes quiet with the pane back on exactly the screen it started
	// from printed nothing that stayed, so it returns to that state instead of done + unread.
	l3TurnFromSum   string
	l3TurnFromState string

	// l3RevertSum / l3RevertState: when a Layer 3 turn that began from a read screen stays
	// changed past the 5 s quiet window (for example a >5 s daemon upgrade / bg-session
	// reattach overlay) and marks the session done + unread, remember that read screen so
	// settling back onto it later undoes the inferred unread mark. Cleared by explicit user
	// actions (MarkUnread, PTY submit, focus/clear leaving done), hooks, waiting_input, or
	// dropping the capture baseline.
	l3RevertSum   string
	l3RevertState string
}

// runtimeRow is the SQLite representation of rec (caller holds m.mu).
func (r *sessionRecord) runtimeRow(key string) store.RuntimeState {
	agentType := r.agentType
	if agentType == "" {
		agentType = "other"
	}
	return store.RuntimeState{
		SessionKey:    key,
		AVSessionID:   r.avSessionID,
		TmuxSessionID: r.tmuxSessionID,
		TmuxCreatedAt: r.tmuxCreatedAt,
		AgentType:     agentType,
		ProfileID:     r.profileID,
		State:         r.state,
		Detail:        r.detail,
		UnreadDone:    r.unreadDone,
		HasHooks:      r.hasHooks,
		Highlighted:   r.highlighted,

		TurnInBackground: r.turnInBackground,
	}
}

// dropCaptureBaseline forgets the last capture: the next one is a new baseline.
func (r *sessionRecord) dropCaptureBaseline() {
	r.lastCaptureSum = ""
	r.lastCaptureText = ""
	r.lastCaptureWall = 0
	r.turnOverBody = ""
	r.l3TurnFromSum = ""
	r.l3TurnFromState = ""
	r.l3RevertSum = ""
	r.l3RevertState = ""
}

// captureMayBeStale reports whether the agent pane of a working session may have
// changed since its last capture (R3-M-24). tmux bumps #{window_activity} on every
// output of the window's panes, so with the activity time unchanged the pane still
// shows what was captured, unless the output came later in the very second the
// capture was taken (tmux activity times are whole seconds). Without an activity
// time or a baseline the pane is always captured.
func (r *sessionRecord) captureMayBeStale(activityAt int64) bool {
	return activityAt == 0 ||
		r.lastCaptureSum == "" ||
		activityAt != r.tmuxActivityAt ||
		activityAt >= r.lastCaptureWall
}

// layer3Eligible reports whether rec is driven by the hookless Layer 3 heuristics.
func (r *sessionRecord) layer3Eligible() bool {
	return !r.hasHooks && (r.agentType == "claude" || r.agentType == "codex" || r.agentType == "other")
}

// tmuxCreatedAtFromKey extracts <created> from a "tmux:$id:<created>" node key, the
// fallback for runtime_states rows written before tmux_created_at was persisted.
func tmuxCreatedAtFromKey(key, tmuxSessionID string) int64 {
	rest, ok := strings.CutPrefix(key, "tmux:")
	if !ok {
		return 0
	}
	id, created, ok := strings.Cut(rest, ":")
	if !ok || (tmuxSessionID != "" && id != tmuxSessionID) {
		return 0
	}
	v, err := strconv.ParseInt(created, 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

// liveTopologyEntry holds what decides a session's place and kind in the tree. Titles are
// compared apart from it (liveTitles): they need no new tree (R4F-25).
type liveTopologyEntry struct {
	tmuxCreatedAt   int64
	tmuxSessionName string
	agentType       string
	profileID       string
	avSessionID     string
	avParentChain   string
	project         string
	hidden          bool
}

// liveChange is what a poll found different from the previous one.
type liveChange struct {
	topology bool           // clients need a new tree, which has the new titles too
	titles   []SessionTitle // otherwise: the sessions whose title changed
}

type Machine struct {
	store *store.Store
	nowFn atomic.Pointer[func() time.Time]
	// pollHealth records the poller's scan outcomes (R3-M-20).
	pollHealth *health.Probe

	mu      sync.RWMutex
	records []*sessionRecord
	byTmux  map[string]*sessionRecord
	byAV    map[string]*sessionRecord

	avToTmux map[string]string
	tmuxToAV map[string]string

	// liveTopology is the tmux topology last seen by the poller; only PollTick compares
	// against and replaces it, so a Build/scan-driven sync can never absorb a change
	// the poller has to broadcast as tree_updated (R2-M-03). Before the poller's first
	// tick, the first applied snapshot of any caller seeds it.
	// liveTitles are the titles of that same poll.
	hasSyncedLive bool
	liveTopology  map[string]liveTopologyEntry
	liveTitles    map[string]string

	// liveSnapshotSeq hands out tickets ordering tmux snapshots by when they were
	// taken (see BeginLiveSnapshot); appliedSnapshotSeq (guarded by mu) is the newest
	// ticket applied so far. Older snapshots are rejected instead of rolling back state.
	liveSnapshotSeq    atomic.Uint64
	appliedSnapshotSeq uint64

	focusClients map[string]focusTarget

	persistCh chan persistOp

	subMu       sync.RWMutex
	nextSubID   uint64
	subscribers map[uint64]chan SSEEvent

	// broadcastSeq counts Broadcast calls: anything a client may have been told about
	// (state changes, tree_updated) bumps it, so a tree built at an older value may
	// be out of date for it (R3-M-28).
	broadcastSeq atomic.Uint64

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
		pollHealth:   health.NewProbe("state poller (tmux scan)"),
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

// now keeps the monotonic clock reading (R3-L-08): silence thresholds, the focus
// lease and the other timers are measured with it, so a wall-clock step (NTP, resume
// from suspend) cannot stretch or shrink them. Timestamps are converted to UTC only
// when they are formatted.
func (m *Machine) now() time.Time {
	if fnPtr := m.nowFn.Load(); fnPtr != nil && *fnPtr != nil {
		return (*fnPtr)()
	}
	return time.Now()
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

	loadedAt := m.now()
	for _, row := range rows {
		ts, err := time.Parse(time.RFC3339Nano, row.UpdatedAt)
		if err != nil {
			ts = loadedAt
		}
		createdAt := row.TmuxCreatedAt
		if createdAt == 0 {
			createdAt = tmuxCreatedAtFromKey(row.SessionKey, row.TmuxSessionID)
		}
		rec := &sessionRecord{
			nodeKey:       row.SessionKey,
			tmuxSessionID: row.TmuxSessionID,
			tmuxCreatedAt: createdAt,
			avSessionID:   row.AVSessionID,
			agentType:     row.AgentType,
			profileID:     row.ProfileID,
			state:         row.State,
			detail:        row.Detail,
			unreadDone:    row.UnreadDone,
			highlighted:   row.Highlighted,
			hasHooks:      row.HasHooks,

			turnInBackground: row.TurnInBackground,
			updatedAt:     ts,
			// Output timers restart with the process: the persisted updatedAt can be
			// arbitrarily old and would make Layer 3 / silence checks fire on the
			// first tick after a restart.
			lastOutputAt: loadedAt,
		}
		// A turn that ended while AgentMux was down never delivered its Stop hook;
		// re-verify restored "working" sessions that Layer 3 does not cover (R2-L-10).
		rec.restoredWorking = rec.state == StateWorking && !rec.layer3Eligible()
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
				Data:  HeartbeatPayload{TS: m.now().UTC().Format(time.RFC3339)},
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
			m.pollOnce(ctx, tmuxClient, liveFn)
		}
	}
}

// pollOnce runs one poller iteration. Scan errors (tmux unreachable, a broken
// socket, a timeout) used to be dropped unless they were timeouts; they are now
// reported to PollerHealth, which logs them rate-limited and logs the recovery
// (R3-M-20).
func (m *Machine) pollOnce(ctx context.Context, tmuxClient tmux.Client, liveFn func(context.Context) ([]LiveSessionInfo, error)) {
	if liveFn == nil {
		return
	}
	// Reserve the snapshot ticket BEFORE reading tmux so the result is ordered
	// against concurrent Build / scan snapshots (R2-M-03).
	seq := m.BeginLiveSnapshot()
	scanCtx, cancel := context.WithTimeout(ctx, pollScanTimeout)
	live, err := liveFn(scanCtx)
	cancel()
	if ctx.Err() != nil {
		return // shutting down
	}
	m.pollHealth.Report(err)
	if err != nil {
		return
	}
	m.pollTick(ctx, tmuxClient, seq, live)
}

// PollerHealth tracks whether the poller's tmux scans succeed (R3-M-20).
func (m *Machine) PollerHealth() *health.Probe {
	return m.pollHealth
}

// invalidateOlderSnapshotsLocked makes every snapshot taken before now stale. Used by
// authoritative mutations (kill, collapse/restore) so an in-flight Build or poll
// that read tmux before them cannot resurrect a killed session or revert the
// hidden flag.
func (m *Machine) invalidateOlderSnapshotsLocked() {
	m.appliedSnapshotSeq = m.liveSnapshotSeq.Add(1)
}

// BeginLiveSnapshot reserves a ticket ordering a tmux snapshot against all others.
// Call it immediately BEFORE reading tmux state and hand the ticket to
// SyncLiveSessionsAt together with the sessions read.
func (m *Machine) BeginLiveSnapshot() uint64 {
	return m.liveSnapshotSeq.Add(1)
}

// SyncLiveSessions reconciles live tmux sessions with in-memory state records
// and bidirectional avToTmux / tmuxToAV alias maps. The sessions are treated as
// read just now (newer than every snapshot taken before this call).
func (m *Machine) SyncLiveSessions(sessions []LiveSessionInfo) {
	m.SyncLiveSessionsAt(m.BeginLiveSnapshot(), sessions)
}

// SyncLiveSessionsAt is SyncLiveSessions for a snapshot taken after
// BeginLiveSnapshot returned seq. A snapshot older than one already applied is
// dropped and false is returned: applying it would prune sessions created since,
// discard hook-written done/unread state and delete their persisted rows.
//
// It never broadcasts tree_updated and never touches the poller's topology
// baseline: topology changes are detected and broadcast by the poller alone.
func (m *Machine) SyncLiveSessionsAt(seq uint64, sessions []LiveSessionInfo) bool {
	_, applied := m.syncLiveSessions(seq, sessions, false)
	return applied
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
	m.invalidateOlderSnapshotsLocked()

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
	m.invalidateOlderSnapshotsLocked()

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

// syncLiveSessions applies a snapshot taken under ticket seq. trackTopology is set
// only by the poller: it compares the snapshot against the poller's previous one
// and reports what changed. applied is false for a stale snapshot.
func (m *Machine) syncLiveSessions(seq uint64, sessions []LiveSessionInfo, trackTopology bool) (change liveChange, applied bool) {
	m.mu.Lock()
	if seq < m.appliedSnapshotSeq {
		m.mu.Unlock()
		return liveChange{}, false
	}
	m.appliedSnapshotSeq = seq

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
					Highlighted:   rec.highlighted,
					UnreadCount:   unreadCount,
					ShouldNotify:  shouldNotify,
					Timestamp:     now.UTC().Format(time.RFC3339Nano),
				},
			})
		}
	}

	if trackTopology || !m.hasSyncedLive {
		nextTopo, nextTitles := buildLiveTopology(sessions)
		if trackTopology && m.hasSyncedLive {
			change.topology = !topologiesEqual(m.liveTopology, nextTopo)
			if !change.topology {
				change.titles = changedTitles(m.liveTitles, sessions)
			}
		}
		m.liveTopology, m.liveTitles = nextTopo, nextTitles
		m.hasSyncedLive = true
	}
	m.mu.Unlock()

	for _, evt := range bindEvents {
		m.Broadcast(evt)
	}
	return change, true
}

func buildLiveTopology(sessions []LiveSessionInfo) (map[string]liveTopologyEntry, map[string]string) {
	topo := make(map[string]liveTopologyEntry, len(sessions))
	titles := make(map[string]string, len(sessions))
	for _, info := range sessions {
		if info.TmuxSessionID == "" {
			continue
		}
		titles[info.TmuxSessionID] = info.Title
		topo[info.TmuxSessionID] = liveTopologyEntry{
			tmuxCreatedAt:   info.TmuxCreatedAt,
			tmuxSessionName: info.TmuxSessionName,
			agentType:       info.AgentType,
			profileID:       info.ProfileID,
			avSessionID:     info.AVSessionID,
			avParentChain:   info.AVParentChain,
			project:         info.Project,
			hidden:          info.Hidden,
		}
	}
	return topo, titles
}

// changedTitles lists the sessions titled differently than in prev, the titles of a poll
// that found the same sessions.
func changedTitles(prev map[string]string, sessions []LiveSessionInfo) []SessionTitle {
	var out []SessionTitle
	for _, info := range sessions {
		if old, ok := prev[info.TmuxSessionID]; ok && old != info.Title {
			out = append(out, SessionTitle{
				NodeKey:       info.NodeKey,
				TmuxSessionID: info.TmuxSessionID,
				TmuxCreatedAt: info.TmuxCreatedAt,
				Title:         info.Title,
			})
		}
	}
	return out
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
	case "agy", "claude", "codex":
		return StateIdle
	case "shell":
		return StateShell
	default:
		return StateOther
	}
}

func isManagedAgentType(agentType string) bool {
	return agentType == "agy" || agentType == "claude" || agentType == "codex"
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
	isNewRecord := false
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
				recTmux.turnInBackground = recAV.turnInBackground
				recTmux.permissionHook = recAV.permissionHook
				recTmux.lastStopAt = recAV.lastStopAt
				recTmux.lastBellAt = recAV.lastBellAt
				recTmux.bellFlagActive = recAV.bellFlagActive
				recTmux.l3TurnFromSum, recTmux.l3TurnFromState = "", ""
				recTmux.l3RevertSum, recTmux.l3RevertState = "", ""
				recTmux.highlighted = recTmux.highlighted || recAV.highlighted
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
					recTmux.l3TurnFromSum, recTmux.l3TurnFromState = "", ""
					recTmux.l3RevertSum, recTmux.l3RevertState = "", ""
					if recAV.tmuxSessionID == "" && (recTmux.state == StateWaitingInput || recTmux.state == StateDone) {
						boundOrphanPending = true
					}
				}
				recTmux.hasHooks = recTmux.hasHooks || recAV.hasHooks
				recTmux.turnInBackground = recTmux.turnInBackground || recAV.turnInBackground
				recTmux.permissionHook = recTmux.permissionHook || recAV.permissionHook
				recTmux.highlighted = recTmux.highlighted || recAV.highlighted
				if recAV.lastStopAt.After(recTmux.lastStopAt) {
					recTmux.lastStopAt = recAV.lastStopAt
				}
				if recAV.lastBellAt.After(recTmux.lastBellAt) {
					recTmux.lastBellAt = recAV.lastBellAt
				}
			}
			recTmux.waitingOnDialog, recTmux.waitingPromptSeen, recTmux.turnOverBody = recAV.waitingOnDialog, false, ""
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
		isNewRecord = true
		m.records = append(m.records, rec)
	}

	oldAV := rec.avSessionID
	oldNodeKey := rec.nodeKey
	oldAgentType := rec.agentType
	// rec.tmuxCreatedAt is restored from SQLite (or parsed from a legacy tmux: key), so
	// a "$N" recycled by a new tmux server is recognised after a restart too (R2-M-04).
	tmuxRecycled := rec.tmuxCreatedAt != 0 && info.TmuxCreatedAt != 0 && rec.tmuxCreatedAt != info.TmuxCreatedAt

	// If tmux session was recycled (same $id? rare, or created_at changed), reset stale state
	if tmuxRecycled {
		rec.state = defaultStateForAgent(info.AgentType)
		rec.detail = ""
		rec.unreadDone = false
		rec.highlighted = false
		rec.hasHooks = false
		rec.avBoundByHook = false
		rec.lastStopAt = time.Time{}
		rec.lastBellAt = time.Time{}
		rec.bellFlagActive = false
		rec.dropCaptureBaseline()
		rec.restoredWorking = false
		rec.restoreInferredDone = false
		rec.turnInBackground = false
		rec.avMissCount = 0
		rec.avMissSince = time.Time{}
		shouldPersist = true
	}

	// A poll that still sees the same agent (agy/claude) but momentarily no AV session
	// ID keeps the previous ID and the state attached to it (R2-M-05):
	//   - a hook-bound ID (never detected by polling) is kept for as long as the agent
	//     runs, since polling may never be able to detect it;
	//   - a poll-detected ID is kept until it has been missing for avMissResetPolls
	//     consecutive syncs spanning avMissResetAfter.
	// A different non-empty AV ID (conversation switch), a different agent type
	// (e.g. back to shell), a recycled tmux session, or another live session claiming
	// the ID still reset immediately.
	transientAVMiss := recTmux != nil &&
		!tmuxRecycled &&
		oldAV != "" &&
		info.AVSessionID == "" &&
		(isManagedAgentType(info.AgentType) || (info.AgentType == "" && isManagedAgentType(oldAgentType))) &&
		(info.AgentType == "" || oldAgentType == "" || info.AgentType == oldAgentType) &&
		m.byAV[oldAV] == rec
	preserveHookAV := false
	if transientAVMiss {
		if rec.avBoundByHook {
			preserveHookAV = true
		} else {
			now := m.now()
			if rec.avMissCount == 0 {
				rec.avMissSince = now
			}
			rec.avMissCount++
			preserveHookAV = rec.avMissCount < avMissResetPolls || now.Sub(rec.avMissSince) < avMissResetAfter
		}
	}
	if !preserveHookAV {
		rec.avMissCount = 0
		rec.avMissSince = time.Time{}
	}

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
			rec.restoredWorking = false
			rec.restoreInferredDone = false
			rec.turnInBackground = false
			rec.turnOverBody = ""
			rec.l3TurnFromSum, rec.l3TurnFromState = "", ""
			rec.l3RevertSum, rec.l3RevertState = "", ""
			shouldPersist = true
		} else if info.AgentType == "shell" && isManagedAgentType(oldAgentType) {
			rec.state = StateShell
			rec.detail = ""
			rec.unreadDone = false
			rec.hasHooks = false
			rec.avBoundByHook = false
			rec.lastStopAt = time.Time{}
			rec.lastBellAt = time.Time{}
			rec.bellFlagActive = false
			rec.restoredWorking = false
			rec.restoreInferredDone = false
			rec.turnInBackground = false
			rec.turnOverBody = ""
			rec.l3TurnFromSum, rec.l3TurnFromState = "", ""
			rec.l3RevertSum, rec.l3RevertState = "", ""
			shouldPersist = true
		}
	}

	// If agent upgraded from shell/other to agy/claude/codex and state was shell/other, normalize to idle
	if isManagedAgentType(info.AgentType) && (rec.state == StateShell || rec.state == StateOther) {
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
	if info.TmuxCreatedAt != 0 && rec.tmuxCreatedAt != info.TmuxCreatedAt {
		// Persist the session generation of an existing record so a restart can detect
		// tmux ID reuse (fills the column in for rows written before it existed). A
		// brand-new record has nothing worth restoring until its first transition.
		if !isNewRecord {
			shouldPersist = true
		}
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
		if rec.agentPaneID != "" && rec.agentPaneID != info.AgentPaneID {
			// Another pane (often in another window, with its own activity time) is now the
			// agent pane: its content and size are new baselines, not a change of the old pane.
			rec.dropCaptureBaseline()
			rec.paneWidth, rec.paneHeight = 0, 0
		}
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
		m.enqueuePersistLocked(rec.runtimeRow(rec.nodeKey))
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
			UpdatedAt:     m.now().UTC().Format(time.RFC3339Nano),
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
		Highlighted:   r.highlighted,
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

// trustPaneHintLocked reports whether a hook for a conversation no live session is known
// to run may be bound to hinted, the session of the pane it names.
//
// R4-state-01: Codex runs hooks in a daemon shared by all its TUIs, and forwarders
// installed before that was handled send the pane the daemon was started from. So a Codex
// hook is bound only to a pane running Codex, and only when no other session could be the
// one meant. Otherwise the event waits on a record of its own, which is merged into its
// session as soon as the poller detects the conversation there.
func (m *Machine) trustPaneHintLocked(sig *provider.HookSignal, hinted *sessionRecord) bool {
	if sig.AgentType != "codex" {
		return true
	}
	if hinted.agentType != "codex" {
		return false
	}
	for _, r := range m.records {
		if r != hinted && r.agentType == "codex" && r.avSessionID == "" && r.tmuxSessionID != "" && m.byTmux[r.tmuxSessionID] == r {
			return false
		}
	}
	return true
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
			if hinted != nil && !m.trustPaneHintLocked(sig, hinted) {
				hinted = nil
			}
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
			case "codex":
				profileID = "codex"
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
		case "codex":
			rec.profileID = "codex"
		}
	}
	if sig.DialogReminder && m.deferDialogReminderLocked(rec, sig) {
		m.mu.Unlock()
		return nil
	}
	rec.dialogReminderAt = time.Time{}
	rec.permissionHook = rec.permissionHook || sig.PermissionRequest
	hooksNewlySeen := !rec.hasHooks
	rec.hasHooks = true
	// Any hook is live evidence about the session, superseding the restart heuristics.
	// An unread flag that was only inferred by them must not survive a hook proving
	// the turn is still running.
	keepUnread := rec.unreadDone && !rec.restoreInferredDone
	rec.restoredWorking = false
	rec.restoreInferredDone = false
	rec.l3RevertSum, rec.l3RevertState = "", ""
	rec.turnOverBody = ""
	rec.dialogAnswered = false
	wasInBackground := rec.turnInBackground
	switch sig.EventName {
	case "stop":
		rec.turnInBackground = sig.NotFullyIdle && !sig.Canceled && sig.ErrorText == "" && !sig.WaitingHint
	case "session_start", "session_end":
		rec.turnInBackground = false
	}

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
			newUnread = keepUnread
		}
	case "post_tool", "post_invocation":
		newState = StateWorking
		newDetail = ""
		newUnread = keepUnread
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
			newUnread = keepUnread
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
		rec.waitingOnDialog = newState == StateWaitingInput && sig.EventName == "pre_tool"
		if newState == StateWaitingInput && !rec.waitingOnDialog {
			// An error, possibly right after a dialog: only a dialog from now on counts.
			rec.waitingSince, rec.waitingPromptSeen = m.now(), false
		}
	}
	if evt == nil && (hooksNewlySeen || rec.turnInBackground != wasInBackground) && rec.tmuxSessionID != "" && m.store != nil {
		// Persist has_hooks and turn_in_background even when this hook did not change the
		// visible state, so a restart keeps treating the session as hooked (R2-L-10) and
		// as busy in the background (R4F-05).
		key := rec.nodeKey
		if key == "" {
			key = "tmux:" + rec.tmuxSessionID
		}
		m.enqueuePersistLocked(rec.runtimeRow(key))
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
			} else if rec.state == StateIdle && isManagedAgentType(rec.agentType) {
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
		rec.l3RevertSum, rec.l3RevertState = "", ""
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
	rec.restoreInferredDone = false // an explicit mark is the user's, not a heuristic's
	rec.l3RevertSum, rec.l3RevertState = "", ""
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

// SetHighlighted sets or clears the user's manual highlight flag on a canonical live
// session. Highlighting is orthogonal to automatic state/unread detection: it persists
// across reloads and restarts, survives focus/input/idle transitions, never changes
// UnreadCount or triggers notifications, and broadcasts a state_changed SSE event so
// every connected client reflects the change immediately.
func (m *Machine) SetHighlighted(_ context.Context, nodeKey, tmuxID string, highlighted bool) (unreadCount int, currentState string, curHighlighted bool, changed bool, found bool) {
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
	if rec.highlighted != highlighted {
		now := m.now()
		rec.highlighted = highlighted
		rec.updatedAt = now
		changed = true

		key := rec.nodeKey
		if key == "" && rec.tmuxSessionID != "" {
			key = "tmux:" + rec.tmuxSessionID
		} else if key == "" && rec.avSessionID != "" {
			key = "av:" + rec.avSessionID
		}
		if m.store != nil && key != "" && rec.tmuxSessionID != "" {
			m.enqueuePersistLocked(rec.runtimeRow(key))
		}
		evt = &SSEEvent{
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
				Highlighted:   rec.highlighted,
				UnreadCount:   m.unreadCountLocked(),
				ShouldNotify:  false,
				Timestamp:     now.UTC().Format(time.RFC3339Nano),
			},
		}
	}

	currentState = rec.state
	curHighlighted = rec.highlighted
	unreadCount = m.unreadCountLocked()
	m.mu.Unlock()

	if evt != nil {
		m.Broadcast(*evt)
	}
	return unreadCount, currentState, curHighlighted, changed, found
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
// It broadcasts tree_updated when the live tmux topology changes, titles_changed when only
// titles did, and only invokes CapturePane when a session is working OR its tmux activity changed.
func (m *Machine) PollTick(ctx context.Context, tmuxClient tmux.Client, live []LiveSessionInfo) {
	m.pollTick(ctx, tmuxClient, m.BeginLiveSnapshot(), live)
}

func (m *Machine) pollTick(ctx context.Context, tmuxClient tmux.Client, seq uint64, live []LiveSessionInfo) {
	change, applied := m.syncLiveSessions(seq, live, true)
	if !applied {
		// A newer snapshot (e.g. from a concurrent Build) was applied meanwhile; this
		// one is stale. The next tick compares against the last poller topology, so
		// no change is lost.
		return
	}
	if change.topology {
		m.BroadcastTreeUpdated("sessions_changed")
	} else if len(change.titles) > 0 {
		m.broadcastTitlesChanged(change.titles)
	}

	type captureReq struct {
		tmuxID     string
		paneID     string
		activityAt int64
		inputAt    int64
		bellRising bool
		// reuse: evaluate rec's last capture instead of capturing (R3-M-24).
		reuse bool
	}
	type captureRes struct {
		req         captureReq
		captureText string
		captureSum  string
	}
	var (
		toCapture []captureReq
		results   []captureRes
	)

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
			// Collapsed sessions are not captured; drop the stale baseline so the first capture
			// after a restore is a new baseline instead of reading everything printed while
			// collapsed as fresh activity.
			rec.dropCaptureBaseline()
			continue
		}
		// ActivityAt follows the agent window's pane output (R2-M-11), so an idle agent that
		// starts printing without a keypress is captured too.
		//
		// An activity-only capture (session not working, no bell) feeds nothing but Layer 3,
		// so it is taken only for Layer 3 eligible sessions. Idle TUIs such as agy redraw a few
		// bytes every couple of seconds, which moves #{window_activity} without changing the
		// screen; capturing every such pane on every tick spawned ~30 tmux processes per tick
		// on a busy host. For the other sessions just follow the activity time and drop the
		// capture baseline (like collapsed sessions), so a later capture starts a fresh
		// baseline instead of comparing against stale content. Bell rising edges are always
		// captured, and entering working resets lastOutputAt.
		//
		// R3-M-24: a working session used to be captured on every tick as well. It is now
		// captured only when its pane may have changed (captureMayBeStale); otherwise its
		// last capture is evaluated again, which is exactly what a new capture would have
		// returned, so the Layer 2 / Layer 3 silence rules (8 s / 5 s / restored 15 s) still
		// run on every tick without a tmux process.
		activityChanged := info.ActivityAt != 0 && info.ActivityAt != rec.tmuxActivityAt
		// A Layer 3 session that just entered waiting_input is captured once more, even
		// without activity, to record the screen it waits on (R3-M-02).
		waitingBaseline := rec.state == StateWaitingInput && rec.waitingSum == "" && rec.layer3Eligible()
		working := info.AgentPaneID != "" && rec.state == StateWorking
		// A hooked Claude or Codex session waiting on a dialog is followed too, to see it go
		// away (R4-state-03, R4F-03). Claude's dialogs print nothing while they wait; Codex
		// blinks its pane title, which costs one capture per tick.
		hookedWaiting := rec.state == StateWaitingInput && (rec.hookedClaude() || rec.hookedCodex())
		needCapture := info.AgentPaneID != "" &&
			(((working || hookedWaiting) && rec.captureMayBeStale(info.ActivityAt)) || waitingBaseline ||
				(activityChanged && rec.layer3Eligible()) || !rec.dialogReminderAt.IsZero())
		if !needCapture && !bellRising && activityChanged {
			rec.tmuxActivityAt = info.ActivityAt
			rec.dropCaptureBaseline()
		}
		req := captureReq{
			tmuxID:     info.TmuxSessionID,
			paneID:     info.AgentPaneID,
			activityAt: info.ActivityAt,
			inputAt:    info.InputAt,
			bellRising: bellRising,
		}
		switch {
		case needCapture || bellRising:
			toCapture = append(toCapture, req)
		case working:
			req.reuse = true
			results = append(results, captureRes{req: req, captureText: rec.lastCaptureText, captureSum: rec.lastCaptureSum})
		}
	}
	m.mu.Unlock()

	paneIDs := make([]string, 0, len(toCapture))
	for _, req := range toCapture {
		paneIDs = append(paneIDs, req.paneID)
	}
	captured := capturePanes(ctx, tmuxClient, paneIDs)
	for _, req := range toCapture {
		res := captureRes{req: req}
		if txt, ok := captured[req.paneID]; ok {
			res.captureText = txt
			sum := sha256.Sum256([]byte(blankClaudeNoticeRow(txt)))
			res.captureSum = hex.EncodeToString(sum[:])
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
		if res.req.paneID != "" && rec.agentPaneID != "" && res.req.paneID != rec.agentPaneID {
			// A concurrent sync switched the agent pane while this capture ran; the old pane's
			// content must not become the new pane's baseline.
			continue
		}
		if res.req.reuse && (rec.lastCaptureSum == "" || rec.lastCaptureSum != res.captureSum) {
			// The baseline was dropped or replaced meanwhile; the next tick captures again.
			continue
		}

		activityChanged := res.req.activityAt != 0 && res.req.activityAt != rec.tmuxActivityAt
		prevCaptureSum := rec.lastCaptureSum
		captureChanged := prevCaptureSum != "" && res.captureSum != "" && res.captureSum != prevCaptureSum
		if res.req.activityAt != 0 {
			rec.tmuxActivityAt = res.req.activityAt
		}
		if res.captureSum != "" && !res.req.reuse {
			rec.lastCaptureSum = res.captureSum
			rec.lastCaptureText = res.captureText
			rec.lastCaptureWall = tickStart.Unix()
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
			} else if rec.state == StateIdle && isManagedAgentType(rec.agentType) && !m.isFocusedLocked(rec) {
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
				rec.waitingSum = res.captureSum
				continue
			}
		}

		// Layer 2: >=8s output silence + approval prompt regex while working
		if rec.state == StateWorking && now.Sub(rec.lastOutputAt) >= 8*time.Second {
			if matchLine := matchApprovalPrompt(res.captureText); matchLine != "" {
				if evt := m.applyTransitionLocked(rec, StateWaitingInput, matchLine, false, true); evt != nil {
					events = append(events, *evt)
				}
				rec.waitingSum = res.captureSum
				rec.waitingPromptSeen = true
				continue
			}
		}

		// Layer 3: non-hooked claude/other activity fallback (passive visual state only;
		// never triggers toast/taskbar-flash notifications because a 5s stdout pause does not
		// prove a turn has actually completed). Activity is only ever the agent pane's own content
		// changing: the attached clients' byte stream also carries tmux's full-screen repaints
		// (attach, resize) and status-line refreshes, so it is not used here. activityChanged is
		// the agent window's #{window_activity}, which pane output moves even when nobody typed
		// through a tmux client (R2-M-11) and which attach / status refreshes leave alone. A change
		// right after the pane was resized is the TUI re-rendering at the new size, not the agent
		// working. Neither is output that follows the user's own input: a full-screen TUI such as
		// Claude Code redraws when the user scrolls its transcript, types or clicks, and reading
		// that as a turn turned a session the user had just looked at into done + unread once
		// they switched away within the 5 s quiet window.
		if rec.layer3Eligible() {
			resizeRedraw := !rec.paneResizedAt.IsZero() && now.Sub(rec.paneResizedAt) < paneResizeRedrawGrace
			inputEcho := res.req.inputAt != 0 && res.req.activityAt <= res.req.inputAt+inputEchoWindowSecs
			if activityChanged && captureChanged && !resizeRedraw && !inputEcho &&
				(rec.state == StateIdle || rec.state == StateOther || rec.state == StateDone) {
				// Keep a manual / earlier unread mark, like the hook paths do (R2-L-14).
				fromState := rec.state
				if evt := m.applyTransitionLocked(rec, StateWorking, "", rec.unreadDone, false); evt != nil {
					events = append(events, *evt)
				}
				rec.l3TurnFromSum, rec.l3TurnFromState = prevCaptureSum, fromState
				continue
			}
			// R3-M-02: without hooks, waiting_input used to end only on an Enter typed
			// through the web terminal. A single-key answer ("1", Esc) or one given from a
			// native tmux / SSH client shows up as the pane moving on from the screen it
			// was waiting on. Redraws of the prompt itself (moving through a menu) keep it.
			// inputEcho does not apply here: the user's keypress is the answer.
			if rec.state == StateWaitingInput && res.captureSum != "" {
				if rec.waitingSum == "" {
					// Only a capture requested after the session started waiting shows the
					// screen it waits on; an older one may predate the question.
					if !tickStart.Before(rec.waitingSince) {
						rec.waitingSum = res.captureSum
					}
				} else if activityChanged && res.captureSum != rec.waitingSum && !resizeRedraw &&
					matchApprovalPrompt(res.captureText) == "" {
					if evt := m.applyTransitionLocked(rec, StateWorking, "", rec.unreadDone, false); evt != nil {
						events = append(events, *evt)
					}
					continue
				}
			}
			if rec.state == StateWorking && now.Sub(rec.lastOutputAt) >= 5*time.Second {
				// The pane is back on the screen the turn started from: a transient notice
				// came and went, nothing was printed. Return to where it was, keeping (but
				// never adding) an unread mark.
				if rec.l3TurnFromSum != "" && res.captureSum == rec.l3TurnFromSum {
					back := rec.l3TurnFromState
					if back == StateDone && !rec.unreadDone {
						back = defaultStateForAgent(rec.agentType) // read while it blinked
					}
					revertSum, revertState := rec.l3RevertSum, rec.l3RevertState
					if evt := m.applyTransitionLocked(rec, back, "", rec.unreadDone, false); evt != nil {
						events = append(events, *evt)
					}
					if back == StateDone && rec.unreadDone {
						rec.l3RevertSum, rec.l3RevertState = revertSum, revertState
					}
					continue
				}
				// A transient overlay or daemon reattach stayed on screen past the 5 s
				// quiet window (marking the session done + unread) and has now settled
				// back on the exact read screen from before it began: undo the Layer 3
				// inferred unread mark.
				if rec.l3RevertSum != "" && res.captureSum == rec.l3RevertSum {
					back := rec.l3RevertState
					if back == "" {
						back = defaultStateForAgent(rec.agentType)
					}
					if evt := m.applyTransitionLocked(rec, back, "", false, false); evt != nil {
						events = append(events, *evt)
					}
					continue
				}
				// R3-M-03: Layer 2's "silent + approval prompt -> waiting_input" (8 s) is
				// checked here first; Layer 3's 5 s quiet rule used to turn the prompt into
				// a passive done before it could fire.
				if matchLine := matchApprovalPrompt(res.captureText); matchLine != "" {
					if evt := m.applyTransitionLocked(rec, StateWaitingInput, matchLine, false, true); evt != nil {
						events = append(events, *evt)
					}
					rec.waitingSum = res.captureSum
					continue
				}
				if m.isFocusedLocked(rec) {
					if evt := m.applyTransitionLocked(rec, StateIdle, "", false, false); evt != nil {
						events = append(events, *evt)
					}
				} else {
					revertSum, revertState := rec.l3RevertSum, rec.l3RevertState
					if revertSum == "" && rec.l3TurnFromSum != "" && rec.l3TurnFromState != StateDone && !rec.unreadDone {
						revertSum, revertState = rec.l3TurnFromSum, rec.l3TurnFromState
					}
					if evt := m.applyTransitionLocked(rec, StateDone, "", true, false); evt != nil {
						events = append(events, *evt)
					}
					rec.l3RevertSum, rec.l3RevertState = revertSum, revertState
				}
			}
			continue
		}

		if rec.hookedClaude() {
			if evt := m.pollHookedClaudeLocked(rec, res.captureText, !res.req.reuse, tickStart, res.req.activityAt, res.req.inputAt); evt != nil {
				events = append(events, *evt)
			}
			continue
		}
		if rec.hookedCodex() && rec.state == StateWaitingInput && !res.req.reuse {
			if evt := m.pollCodexDialogLocked(rec, res.captureText, tickStart); evt != nil {
				events = append(events, *evt)
			}
			continue
		}

		// Restored "working" without Layer 3 coverage and without any hook since the
		// restart: a static pane means the turn ended while AgentMux was down and its
		// Stop hook was lost (R2-L-10). Surface it passively like Layer 3 does.
		// R4F-05: not for Claude, whose screen says whether the turn is over (see
		// pollHookedClaudeLocked), nor while its last turn left background tasks (#16).
		if rec.restoredWorking && !rec.turnInBackground && rec.state == StateWorking && now.Sub(rec.lastOutputAt) >= restoredWorkingQuietAfter {
			rec.restoredWorking = false
			var evt *SSEEvent
			if m.isFocusedLocked(rec) {
				evt = m.applyTransitionLocked(rec, defaultStateForAgent(rec.agentType), "", false, false)
			} else {
				evt = m.applyTransitionLocked(rec, StateDone, "", true, false)
				rec.restoreInferredDone = true
			}
			if evt != nil {
				events = append(events, *evt)
			}
		}
	}
	m.mu.Unlock()

	for _, evt := range events {
		m.Broadcast(evt)
	}
}

// pollCaptureLines is the scrollback captured above the visible screen of an agent pane.
const pollCaptureLines = 10

// capturePanes captures the given panes for one poll tick and returns the text of each
// pane captured successfully. R3-M-24: when the client can batch, all panes go to tmux
// in one invocation instead of one process per pane; panes the batch did not return
// (tmux stops a command list at a pane that has just gone away) are captured one by
// one. A timed-out batch is not retried pane by pane: tmux is not answering.
func capturePanes(ctx context.Context, tmuxClient tmux.Client, paneIDs []string) map[string]string {
	out := make(map[string]string, len(paneIDs))
	if tmuxClient == nil {
		return out
	}
	valid := make([]string, 0, len(paneIDs))
	seen := make(map[string]bool, len(paneIDs))
	for _, id := range paneIDs {
		if id == "" || seen[id] || tmux.ValidatePaneID(id) != nil {
			continue
		}
		seen[id] = true
		valid = append(valid, id)
	}
	if bc, ok := tmuxClient.(tmux.BatchCapturer); ok && len(valid) > 1 {
		captureCtx, cancel := context.WithTimeout(ctx, pollCaptureTimeout)
		texts, err := bc.CapturePanes(captureCtx, valid, pollCaptureLines)
		cancel()
		for id, txt := range texts {
			out[id] = txt
		}
		if err != nil && tmux.LogIfTimeout("state poller", err) {
			return out
		}
	}
	for _, id := range valid {
		if _, ok := out[id]; ok {
			continue
		}
		captureCtx, cancel := context.WithTimeout(ctx, pollCaptureTimeout)
		txt, err := tmuxClient.CapturePane(captureCtx, id, pollCaptureLines)
		cancel()
		if err != nil {
			tmux.LogIfTimeout("state poller", err)
			continue
		}
		out[id] = txt
	}
	return out
}

func (m *Machine) applyTransitionLocked(rec *sessionRecord, newState, newDetail string, newUnread, allowNotify bool) *SSEEvent {
	now := m.now()
	changed := rec.state != newState || rec.detail != newDetail || rec.unreadDone != newUnread
	if newState == StateWaitingInput && rec.state != StateWaitingInput {
		// R3-M-02: the screen it waits on is the next capture (see waitingSum).
		rec.waitingSince = now
		rec.waitingSum = ""
		rec.waitingOnDialog = false
		rec.waitingPromptSeen = false
	}
	rec.turnOverBody = ""
	rec.state = newState
	rec.detail = newDetail
	rec.unreadDone = newUnread
	rec.updatedAt = now
	if newState == StateWorking {
		rec.lastOutputAt = now
	} else {
		rec.restoredWorking = false
		rec.l3TurnFromSum, rec.l3TurnFromState = "", ""
		rec.l3RevertSum, rec.l3RevertState = "", ""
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
		m.enqueuePersistLocked(rec.runtimeRow(key))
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
			Highlighted:   rec.highlighted,
			UnreadCount:   m.unreadCountLocked(),
			ShouldNotify:  shouldNotify,
			Timestamp:     now.UTC().Format(time.RFC3339Nano),
		},
	}
}

// --- SSE Broker ---

// Subscribe registers an SSE subscriber. The returned channel is closed by the
// cancel func, or by Broadcast when the subscriber falls subscriberBuffer events
// behind: the stream must then end so the client reconnects and resyncs from a
// fresh snapshot instead of silently missing events (R2-L-11).
func (m *Machine) Subscribe() (uint64, <-chan SSEEvent, func()) {
	m.subMu.Lock()
	m.nextSubID++
	id := m.nextSubID
	ch := make(chan SSEEvent, subscriberBuffer)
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

// BroadcastSeq returns the number of events broadcast so far.
func (m *Machine) BroadcastSeq() uint64 {
	return m.broadcastSeq.Load()
}

func (m *Machine) Broadcast(evt SSEEvent) {
	m.broadcastSeq.Add(1)
	var overflowed []uint64
	m.subMu.RLock()
	if len(m.subscribers) > 0 && evt.encoded == nil {
		// R3-L-26: encode once here instead of once per subscriber stream.
		if b, err := json.Marshal(evt.Data); err == nil {
			evt.encoded = b
		}
	}
	for id, ch := range m.subscribers {
		select {
		case ch <- evt:
		default:
			overflowed = append(overflowed, id)
		}
	}
	m.subMu.RUnlock()
	if len(overflowed) == 0 {
		return
	}
	// Sends happen under the read lock, so closing under the write lock cannot race
	// a send on the same channel.
	m.subMu.Lock()
	for _, id := range overflowed {
		if ch, ok := m.subscribers[id]; ok {
			delete(m.subscribers, id)
			close(ch)
		}
	}
	m.subMu.Unlock()
}

func (m *Machine) BroadcastTreeUpdated(reason string) {
	m.Broadcast(SSEEvent{
		Event: "tree_updated",
		Data: TreeUpdatedPayload{
			Reason:    reason,
			Timestamp: m.now().UTC().Format(time.RFC3339Nano),
		},
	})
}

// broadcastTitlesChanged announces new titles without a tree refresh. Like every broadcast
// it moves BroadcastSeq, so no tree built before it is handed out afterwards.
func (m *Machine) broadcastTitlesChanged(titles []SessionTitle) {
	m.Broadcast(SSEEvent{
		Event: "titles_changed",
		Data: TitlesChangedPayload{
			Titles:    titles,
			Timestamp: m.now().UTC().Format(time.RFC3339Nano),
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

// matchApprovalPrompt returns the line of an approval prompt or question menu at the
// bottom of a captured pane, or "".
//
// R3-M-30: it used to scan only the last 4 non-empty lines. Claude Code's permission
// dialog puts "Do you want to proceed?" above three options and a footer hint, and a
// fullscreen TUI keeps its status line (often two lines) and mode line below that,
// so the question sat 6-8 lines up and Layer 2 / the R3-M-03 check never fired for
// hook-less Claude sessions. The menu is now recognised by its structure (a selected
// option "❯ 1. Yes" with the question right above the options) anywhere in the
// bottom approvalMenuScanLines lines; the plain regex still only reads the last 4
// lines, so ordinary output that merely mentions "proceed?" does not count.
func matchApprovalPrompt(text string) string {
	lines := strings.Split(text, "\n")
	if q := matchApprovalMenu(lines); q != "" {
		return q
	}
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

// approvalMenuScanLines bounds how far up from the bottom of a capture (non-empty
// lines) matchApprovalMenu looks for the selected option of a menu. A question menu
// with option descriptions, its footer, a two-line status line and the mode line
// stays well inside it (R3-M-30).
const approvalMenuScanLines = 18

var (
	// approvalSelectedOptionRe is the highlighted option of an agent TUI menu:
	// "❯ 1. Yes", "› 2) No", "> 3. ...".
	approvalSelectedOptionRe = regexp.MustCompile(`^(?:❯|›|▸|▶|>)\s*\d{1,2}[.)]\s+\S`)
	// approvalOptionRe is any option line of such a menu, selected or not.
	approvalOptionRe = regexp.MustCompile(`^(?:(?:❯|›|▸|▶|>)\s*)?\d{1,2}[.)]\s+\S`)
)

// matchApprovalMenu finds a selectable menu near the bottom of a capture and returns
// the question above it: the first non-empty line above the options (skipping option
// lines, their indented descriptions and separators between options) that ends with
// "?" or matches approvalPromptRe. A numbered list without the selection marker (agent
// prose) or a marked line without a question right above it (an answer typed into the
// input box under a rule) is not a menu.
func matchApprovalMenu(lines []string) string {
	nonEmpty := 0
	for i := len(lines) - 1; i >= 0 && nonEmpty < approvalMenuScanLines; i-- {
		line, _ := menuLine(lines[i])
		if line == "" {
			continue
		}
		nonEmpty++
		if approvalSelectedOptionRe.MatchString(line) {
			if q := menuQuestionAbove(lines, i); q != "" {
				return q
			}
		}
	}
	return ""
}

// menuQuestionAbove walks up from the selected option at index sel to the question.
func menuQuestionAbove(lines []string, sel int) string {
	_, optIndent := menuLine(lines[sel])
	steps := 0
	for j := sel - 1; j >= 0 && steps < approvalMenuScanLines; j-- {
		line, indent := menuLine(lines[j])
		if line == "" {
			continue
		}
		steps++
		switch {
		case approvalOptionRe.MatchString(line):
			continue
		case strings.HasSuffix(line, "?") || strings.HasSuffix(line, "？") || approvalPromptRe.MatchString(line):
			return line
		case indent > optIndent+1 || isCodexApprovalPreviewLine(line):
			// An option's description/wrapped label or a Codex approval preview line
			// (Reason / $ command / edited file summary) between the question and options.
			continue
		case isRuleLine(line):
			// A separator inside the menu (e.g. before "Chat about this") only when
			// another option sits above it; otherwise it is the menu's (or the input
			// box's) top border.
			if k := prevNonEmptyLine(lines, j); k >= 0 {
				if above, _ := menuLine(lines[k]); approvalOptionRe.MatchString(above) {
					continue
				}
			}
			return ""
		}
		return ""
	}
	return ""
}

// menuLine strips a dialog's side borders ("│ ... │") and surrounding spaces from a
// captured line and returns it with its indentation inside the border.
func isCodexApprovalPreviewLine(line string) bool {
	return strings.HasPrefix(line, "$ ") ||
		strings.HasPrefix(line, "Reason:") ||
		strings.HasPrefix(line, "• Edited ") ||
		strings.HasPrefix(line, "• Added ") ||
		strings.HasPrefix(line, "• Deleted ") ||
		strings.HasPrefix(line, "• Updated ")
}

func menuLine(raw string) (string, int) {
	s := strings.TrimRight(raw, " \t\r")
	s = strings.TrimLeft(s, " \t")
	lead := len(raw) - len(strings.TrimLeft(raw, " \t"))
	for _, border := range []string{"│", "┃", "|"} {
		if rest, ok := strings.CutPrefix(s, border); ok {
			lead = len(rest) - len(strings.TrimLeft(rest, " \t"))
			s = strings.TrimLeft(rest, " \t")
			break
		}
	}
	for _, border := range []string{"│", "┃"} {
		if rest, ok := strings.CutSuffix(s, border); ok {
			s = strings.TrimRight(rest, " \t")
			break
		}
	}
	return s, lead
}

// isRuleLine reports whether line consists only of box-drawing characters (a border
// or separator rule).
func isRuleLine(line string) bool {
	if line == "" {
		return false
	}
	for _, r := range line {
		if (r < 0x2500 || r > 0x257F) && r != ' ' {
			return false
		}
	}
	return true
}

func prevNonEmptyLine(lines []string, from int) int {
	for k := from - 1; k >= 0; k-- {
		if l, _ := menuLine(lines[k]); l != "" {
			return k
		}
	}
	return -1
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
