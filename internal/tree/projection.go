package tree

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/archive"
	"github.com/whr-pc/agentmux/internal/config"
	"github.com/whr-pc/agentmux/internal/health"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

type TreeNode struct {
	NodeKey         string      `json:"node_key"`                    // "av:<av_id>" if av_id known, else "tmux:<sid>:<created>"
	Kind            string      `json:"kind"`                        // "live" | "ghost"
	AgentType       string      `json:"agent_type"`                  // "agy" | "claude" | "codex" | "shell" | "other"
	ProfileID       string      `json:"profile_id"`                  // "agy" | "agy2" | ...
	ProfileColor    string      `json:"profile_color"`               // hex color
	ProfileDetected bool        `json:"profile_detected,omitempty"`  // true when ghost profile was matched on local disk or live process
	Title           string      `json:"title"`
	Project         string      `json:"project"`
	ProjectColor    string      `json:"project_color"`
	CWD             string      `json:"cwd"`
	AVSessionID     string      `json:"av_session_id,omitempty"`
	RawCID          string      `json:"raw_cid,omitempty"`
	TmuxSessionID   string      `json:"tmux_session_id,omitempty"`   // "$117"
	TmuxSessionName string      `json:"tmux_session_name,omitempty"` // "autodl-tmp-10"
	AgentPaneID     string      `json:"agent_pane_id,omitempty"`     // "%175"
	TmuxCreatedAt   int64       `json:"tmux_created_at,omitempty"`
	TmuxAttached    bool        `json:"tmux_attached,omitempty"`
	Collapsed       bool        `json:"collapsed,omitempty"`
	ParentNodeKey   string      `json:"parent_node_key,omitempty"`
	PendingSync     bool        `json:"pending_sync,omitempty"`
	PendingStatus   string      `json:"pending_status,omitempty"` // "pending" | "failed"
	// PendingReason says why a failed relation did not sync and what fixes it;
	// PendingDir is the directory to add in AgentsView when that is the cause.
	PendingReason string `json:"pending_reason,omitempty"`
	PendingDir    string `json:"pending_dir,omitempty"`
	State           string      `json:"state"`                    // "working"|"waiting_input"|"done"|"idle"|"shell"|"other"|"ghost"
	StateDetail     string      `json:"state_detail,omitempty"`
	UnreadDone      bool        `json:"unread_done"`
	Highlighted     bool        `json:"highlighted"`
	StartedAt       string      `json:"started_at,omitempty"`
	EndedAt         string      `json:"ended_at,omitempty"`
	MessageCount    int         `json:"message_count,omitempty"`
	// ManualOrder: the user arranged this node among its siblings by hand.
	ManualOrder bool `json:"manual_order,omitempty"`
	// OrderIndex (roots only, from 1) is the place among all top-level trees, the exited
	// ones in InactiveWorkspaceTrees included.
	OrderIndex int `json:"order_index,omitempty"`
	manualPos  int // 1-based manual position, 0 when not arranged (see applyManualOrder)
	Children        []*TreeNode `json:"children"`
}

type InactiveWorkspaceTree struct {
	WorkspaceID string    `json:"workspace_id"`
	TreeKey     string    `json:"tree_key"`
	Status      string    `json:"status"` // "pending" (asks the user) | "retained" (kept, or not known to have ended)
	Root        *TreeNode `json:"root"`
}

type TreeResponse struct {
	Roots       []*TreeNode `json:"roots"`
	Collapsed   []*TreeNode `json:"collapsed"`
	UnreadCount int         `json:"unread_count"`
	Projects    []string    `json:"projects"`
	SyncedAt    string      `json:"synced_at"`
	// RecoverableSessions lists archived sessions lost with their tmux server
	// (R2-F-01); empty when nothing can be restored.
	RecoverableSessions []archive.RecoverableSession `json:"recoverable_sessions"`
	// AgentsViewOK reports whether every AgentsView request of this build
	// succeeded (R3-M-20). Nil (omitted) when no AgentsView client is configured.
	// Only false means parent / child links, titles and history may be missing:
	// the web UI warns on false and treats an absent field as fine.
	AgentsViewOK *bool `json:"agentsview_ok,omitempty"`
	// AgentsViewError is a short reason when AgentsViewOK is false. It never
	// contains the AgentsView token or request URLs.
	AgentsViewError string `json:"agentsview_error,omitempty"`
	// IncludeExitedChildren reports whether this tree snapshot expanded exited
	// historical descendants from AgentsView as ghost nodes.
	IncludeExitedChildren bool `json:"include_exited_children,omitempty"`
	// InactiveWorkspaceTrees holds pure-ghost session trees belonging to custom
	// workspaces whose live sessions have all exited (either pending user
	// confirmation to keep/remove or explicitly retained in that workspace).
	InactiveWorkspaceTrees []*InactiveWorkspaceTree `json:"inactive_workspace_trees,omitempty"`
}

// BuildOptions controls how Builder constructs a projection tree.
type BuildOptions struct {
	Refresh               bool
	IncludeExitedChildren bool
}

type BuildResult struct {
	Tree         *TreeResponse
	LiveSessions []state.LiveSessionInfo
}

type Builder struct {
	tmux         tmux.Client
	av           agentsview.Client
	store        *store.Store
	registry     *provider.Registry
	projects     *config.ProjectRegistry
	stateMachine *state.Machine
	onPendingCID func()
	archiver     *archive.Archiver
	syncer       *ContinuationSyncer

	// avMemo remembers the last agent detection that carried an AV session ID per
	// pane, to bridge transient detection misses (see bridgeTransientAVMiss).
	avMemoMu sync.Mutex
	avMemo   map[avMemoKey]avDetectionMemo

	// lastLiveAV and lastLiveConts cache the most recently fetched AgentsView
	// metadata and logical continuations for live sessions so PollLiveSessions
	// does not flap titles or parent links on transient AV errors, and
	// ScanLiveSessions can reuse known AV metadata without network I/O.
	liveAVMu      sync.RWMutex
	lastLiveAV    map[string]agentsview.Session
	lastLiveConts map[string]string // sessionID -> previousSessionID

	// buildMu guards lastBuild, the newest Build (running or finished) per
	// IncludeExitedChildren mode that Build callers may share (R3-M-28).
	buildMu   sync.Mutex
	lastBuild [2]*sharedBuild

	// reorderMu serializes changes to the manual sibling order (read, then write).
	reorderMu sync.Mutex

	// avHealth records the outcome of every AgentsView call (R3-M-20): failures
	// used to fall back to cached data without a trace.
	avHealth *health.Probe

	nowFn func() time.Time
}

// AgentsViewHealth tracks whether AgentsView requests succeed (R3-M-20).
func (b *Builder) AgentsViewHealth() *health.Probe {
	return b.avHealth
}

// sharedBuildTTL is how long a finished Build result is handed to further callers
// while nothing has been broadcast since it started (R3-M-28). A var for tests.
var sharedBuildTTL = time.Second

// sharedBuild is one Build run that concurrent and closely following callers share.
type sharedBuild struct {
	seq      uint64 // state machine broadcast sequence when the build started
	done     chan struct{}
	res      *BuildResult
	err      error
	finished time.Time
}

// transientAVMissGrace is how long a tmux session whose agent is still detected but
// momentarily without an AV session ID keeps its last detected ID. Detection misses
// for a running agent are transient (Claude rewriting sessions/<pid>.json mid-read,
// an ambiguous cwd match, an AGY presence lock flickering); without this bridge the
// node key flips av: -> tmux: -> av: and the selected node changes under the user
// (R2-M-05). Genuine changes still apply at once: another AV ID, another agent
// type/profile, or another agent pane.
const transientAVMissGrace = 6 * time.Second

type avMemoKey struct {
	session store.TmuxIdentity
	paneID  string
}

type avDetectionMemo struct {
	agentType     string
	profile       *provider.Profile
	rawCID        string
	avID          string
	title         string
	fallbackTitle string
	parentAVID    string
	seenAt        time.Time
}

func NewBuilder(
	tmuxClient tmux.Client,
	avClient agentsview.Client,
	st *store.Store,
	reg *provider.Registry,
	proj *config.ProjectRegistry,
	sm *state.Machine,
) *Builder {
	return &Builder{
		tmux:          tmuxClient,
		av:            avClient,
		store:         st,
		registry:      reg,
		projects:      proj,
		stateMachine:  sm,
		avMemo:        make(map[avMemoKey]avDetectionMemo),
		lastLiveAV:    make(map[string]agentsview.Session),
		lastLiveConts: make(map[string]string),
		avHealth:      health.NewProbe("agentsview"),
		nowFn:         time.Now,
	}
}

func (b *Builder) now() time.Time {
	if b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

// bridgeTransientAVMiss returns det, or a copy carrying the AV session ID last
// detected for the same tmux session generation, agent pane, agent type and profile
// when det is that agent without an AV ID and the last detection is recent enough.
func (b *Builder) bridgeTransientAVMiss(id store.TmuxIdentity, paneID string, det *provider.DetectedSession, now time.Time) *provider.DetectedSession {
	b.avMemoMu.Lock()
	defer b.avMemoMu.Unlock()
	if b.avMemo == nil {
		b.avMemo = make(map[avMemoKey]avDetectionMemo)
	}
	key := avMemoKey{session: id, paneID: paneID}
	for key, memo := range b.avMemo {
		if now.Sub(memo.seenAt) > 10*transientAVMissGrace {
			delete(b.avMemo, key)
		}
	}
	if det == nil || (det.AgentType != "agy" && det.AgentType != "claude" && det.AgentType != "codex") {
		delete(b.avMemo, key)
		return det
	}
	if det.AVSessionID != "" {
		b.avMemo[key] = avDetectionMemo{
			agentType:     det.AgentType,
			profile:       det.Profile,
			rawCID:        det.RawCID,
			avID:          det.AVSessionID,
			title:         det.Title,
			fallbackTitle: det.FallbackTitle,
			parentAVID:    det.ParentAVSessionID,
			seenAt:        now,
		}
		return det
	}
	memo, ok := b.avMemo[key]
	if !ok {
		return det
	}
	sameProfile := det.Profile == nil || memo.profile == nil || det.Profile.ID == memo.profile.ID
	if memo.agentType != det.AgentType || !sameProfile {
		delete(b.avMemo, key)
		return det
	}
	if now.Sub(memo.seenAt) >= transientAVMissGrace {
		return det
	}
	bridged := *det
	bridged.AVSessionID = memo.avID
	bridged.RawCID = memo.rawCID
	if bridged.Profile == nil {
		bridged.Profile = memo.profile
	}
	if strings.TrimSpace(bridged.Title) == "" {
		bridged.Title = memo.title
	}
	if strings.TrimSpace(bridged.FallbackTitle) == "" {
		bridged.FallbackTitle = memo.fallbackTitle
	}
	if strings.TrimSpace(bridged.ParentAVSessionID) == "" {
		bridged.ParentAVSessionID = memo.parentAVID
	}
	return &bridged
}

func (b *Builder) SetOnPendingCIDCallback(fn func()) {
	b.onPendingCID = fn
}

// SetContinuationSyncer makes PollLiveSessions hand every poll's tmux listing to s,
// which then needs no tmux calls of its own (R3-L-24).
func (b *Builder) SetContinuationSyncer(s *ContinuationSyncer) {
	b.syncer = s
}

// SetArchiver makes PollLiveSessions record every poll in the session archive and
// Build report recoverable sessions (R2-F-01).
func (b *Builder) SetArchiver(a *archive.Archiver) {
	b.archiver = a
}

type inspectedLive struct {
	tmuxSess     tmux.Session
	selectedPane tmux.Pane
	bellFlag     bool
	detected     *provider.DetectedSession
	project      string
	projectColor string
	hidden       bool
	nodeKey      string
	// otherAVs are the conversations running in the session's other panes (R4-tree-02).
	otherAVs []string
}

const pollAVFetchTimeout = 2 * time.Second

// ScanLiveSessions inspects live tmux sessions & panes without calling AgentsView.
// To apply the result with state.Machine.SyncLiveSessionsAt, reserve the snapshot
// ticket with BeginLiveSnapshot before calling it.
func (b *Builder) ScanLiveSessions(ctx context.Context) ([]state.LiveSessionInfo, error) {
	return b.scanLiveSessions(ctx, false, false)
}

// PollLiveSessions is ScanLiveSessions for the background poller: it also refreshes
// AgentsView metadata for live sessions (bounded by pollAVFetchTimeout and backed by
// the AV client's short cache) so AgentsView display_name changes propagate to live
// titles and trigger tree_updated, and records the live sessions in the session
// archive. A failed tmux scan (timeout or any tmux error) records nothing.
func (b *Builder) PollLiveSessions(ctx context.Context) ([]state.LiveSessionInfo, error) {
	return b.scanLiveSessions(ctx, true, true)
}

func (b *Builder) scanLiveSessions(ctx context.Context, record bool, fetchAV bool) ([]state.LiveSessionInfo, error) {
	listedAt := time.Now() // wall clock: the syncer compares it with row timestamps
	noteGen := b.store.NoteAnchorGen()
	sessions, panes, err := b.fetchTmuxState(ctx)
	if err != nil {
		return nil, err
	}
	hiddenSet, err := b.loadAndGCHidden(ctx, sessions)
	if err != nil {
		return nil, err
	}
	inspected := b.inspectAllSessions(sessions, panes, hiddenSet)
	assignLiveNodeKeys(inspected)

	b.syncWorkspaceMembers(ctx, inspected)
	b.promoteLiveLegacyWorkspaceMembers(ctx, inspected)
	b.backfillNoteAVIDs(ctx, inspected, noteGen)
	b.syncSessionOrder(ctx, inspected)
	if record && b.archiver != nil {
		b.archiver.Observe(ctx, toArchiveObservations(inspected))
	}
	var (
		avSessions    map[string]agentsview.Session
		logicalParent map[string]string
	)
	if fetchAV {
		avSessions, logicalParent = b.fetchLiveAVMetadata(ctx, inspected)
	} else {
		avSessions = b.cachedLiveAVSnapshot(inspected)
		logicalParent = b.cachedLiveContsSnapshot()
	}
	if record && b.syncer != nil {
		// Last use of sessions / panes here: the syncer reads them from now on.
		b.syncer.OfferSnapshot(listedAt, sessions, panes)
	}
	live := toStateLiveSessions(inspected, avSessions, logicalParent)
	if record {
		b.recordLiveTitles(ctx, live, avSessions)
	}
	return live, nil
}

func (b *Builder) fetchLiveAVMetadata(ctx context.Context, inspected []inspectedLive) (map[string]agentsview.Session, map[string]string) {
	if b.av == nil {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(inspected))
	ids := make([]string, 0, len(inspected))
	for i := range inspected {
		if inspected[i].detected == nil {
			continue
		}
		id := strings.TrimSpace(inspected[i].detected.AVSessionID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		b.replaceLiveAVCache(inspected, nil)
		return nil, nil
	}
	avCtx, cancel := context.WithTimeout(ctx, pollAVFetchTimeout)
	defer cancel()

	fetched, sessErr := b.av.GetSessionsByIDs(avCtx, ids)
	conts, contErr := b.av.GetContinuations(avCtx)

	firstErr := sessErr
	if firstErr == nil {
		firstErr = contErr
	}
	if ctx.Err() == nil {
		b.avHealth.Report(agentsview.Describe(firstErr))
	}

	var avSessions map[string]agentsview.Session
	if sessErr != nil {
		avSessions = b.cachedLiveAVSnapshot(inspected)
	} else {
		out := make(map[string]agentsview.Session, len(fetched))
		for _, s := range fetched {
			if s.ID == "" || s.DeletedAt != "" {
				continue
			}
			out[s.ID] = s
		}
		b.replaceLiveAVCache(inspected, out)
		avSessions = out
	}

	var logicalParent map[string]string
	if contErr != nil {
		logicalParent = b.cachedLiveContsSnapshot()
	} else {
		logicalParent = continuationsToMap(conts)
		b.replaceLiveContsCache(logicalParent)
	}

	return avSessions, logicalParent
}

func continuationsToMap(conts []agentsview.Continuation) map[string]string {
	if len(conts) == 0 {
		return nil
	}
	out := make(map[string]string, len(conts))
	for _, c := range conts {
		sid := strings.TrimSpace(c.SessionID)
		prev := strings.TrimSpace(c.PreviousSessionID)
		if sid != "" && prev != "" {
			out[sid] = prev
		}
	}
	return out
}

func filterLiveAVSessions(inspected []inspectedLive, avSessions map[string]agentsview.Session) map[string]agentsview.Session {
	if len(avSessions) == 0 {
		return nil
	}
	var next map[string]agentsview.Session
	for i := range inspected {
		if inspected[i].detected == nil {
			continue
		}
		id := strings.TrimSpace(inspected[i].detected.AVSessionID)
		if id == "" {
			continue
		}
		if s, ok := avSessions[id]; ok {
			if next == nil {
				next = make(map[string]agentsview.Session, len(inspected))
			}
			next[id] = s
		}
	}
	return next
}

func (b *Builder) replaceLiveAVCache(inspected []inspectedLive, avSessions map[string]agentsview.Session) {
	next := filterLiveAVSessions(inspected, avSessions)
	if next == nil {
		next = make(map[string]agentsview.Session)
	}
	b.liveAVMu.Lock()
	b.lastLiveAV = next
	b.liveAVMu.Unlock()
}

func (b *Builder) replaceLiveContsCache(conts map[string]string) {
	var next map[string]string
	if len(conts) > 0 {
		next = make(map[string]string, len(conts))
		for k, v := range conts {
			next[k] = v
		}
	}
	b.liveAVMu.Lock()
	b.lastLiveConts = next
	b.liveAVMu.Unlock()
}

func (b *Builder) cachedLiveContsSnapshot() map[string]string {
	b.liveAVMu.RLock()
	defer b.liveAVMu.RUnlock()
	if len(b.lastLiveConts) == 0 {
		return nil
	}
	out := make(map[string]string, len(b.lastLiveConts))
	for k, v := range b.lastLiveConts {
		out[k] = v
	}
	return out
}

func (b *Builder) cachedLiveAVSnapshot(inspected []inspectedLive) map[string]agentsview.Session {
	b.liveAVMu.RLock()
	defer b.liveAVMu.RUnlock()
	if len(b.lastLiveAV) == 0 {
		return nil
	}
	var out map[string]agentsview.Session
	for i := range inspected {
		if inspected[i].detected == nil {
			continue
		}
		id := strings.TrimSpace(inspected[i].detected.AVSessionID)
		if id == "" {
			continue
		}
		if s, ok := b.lastLiveAV[id]; ok {
			if out == nil {
				out = make(map[string]agentsview.Session)
			}
			out[id] = s
		}
	}
	return out
}

// toArchiveObservations converts inspected live sessions into session archive observations.
func toArchiveObservations(inspected []inspectedLive) []archive.Observation {
	out := make([]archive.Observation, 0, len(inspected))
	for _, it := range inspected {
		row := store.SessionArchive{
			TmuxSessionID: it.tmuxSess.ID,
			TmuxCreatedAt: it.tmuxSess.CreatedAt,
			SessionName:   it.tmuxSess.Name,
			NameOrigin:    it.tmuxSess.NameOrigin,
			CCProject:     it.tmuxSess.CCProject,
			Project:       it.project,
			CWD:           it.selectedPane.CWD,
			AgentType:     "other",
			Hidden:        it.hidden,
		}
		if it.detected != nil {
			row.AgentType = it.detected.AgentType
			row.AVSessionID = it.detected.AVSessionID
			row.RawCID = it.detected.RawCID
			if it.detected.Profile != nil {
				row.ProfileID = it.detected.Profile.ID
			}
		}
		out = append(out, archive.Observation{Session: row, PanePID: it.selectedPane.PID})
	}
	return out
}

// Build constructs the active projection tree and updates state.Machine's live session registry.
//
// R3-M-28: every tree request and every SSE (re)connect ran a whole build: tmux list,
// /proc inspection of every pane, AgentsView requests, SQL. A tree_updated event makes
// every open client refetch at about the same time. Callers now share builds: one
// that is running, or one that finished within sharedBuildTTL, is handed out as long
// as the state machine has broadcast nothing since it started (no state change, no
// tree_updated a client could have seen and expect reflected). refresh always builds.
// The result is shared: callers must not modify it.
func (b *Builder) Build(ctx context.Context, refresh bool) (*BuildResult, error) {
	return b.BuildWithOptions(ctx, BuildOptions{Refresh: refresh})
}

func buildCacheSlot(includeExited bool) int {
	if includeExited {
		return 1
	}
	return 0
}

// BuildWithOptions constructs the projection tree according to opts.
// Concurrent and closely following callers with the same IncludeExitedChildren mode
// share a single build run while nothing has been broadcast since it started (R3-M-28).
// The result is shared: callers must not modify it.
func (b *Builder) BuildWithOptions(ctx context.Context, opts BuildOptions) (*BuildResult, error) {
	if b.stateMachine == nil || opts.Refresh {
		return b.runSharedBuild(ctx, opts, nil)
	}
	slot := buildCacheSlot(opts.IncludeExitedChildren)
	seq := b.stateMachine.BroadcastSeq()
	b.buildMu.Lock()
	if f := b.lastBuild[slot]; f != nil && f.seq == seq {
		select {
		case <-f.done:
			if f.err == nil && b.now().Sub(f.finished) < sharedBuildTTL {
				b.buildMu.Unlock()
				return f.res, nil
			}
		default:
			b.buildMu.Unlock()
			select {
			case <-f.done:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			if f.err == nil {
				return f.res, nil
			}
			// The run failed, perhaps only because its caller went away: build anew.
			return b.runSharedBuild(ctx, BuildOptions{IncludeExitedChildren: opts.IncludeExitedChildren}, nil)
		}
	}
	f := &sharedBuild{seq: seq, done: make(chan struct{})}
	b.lastBuild[slot] = f
	b.buildMu.Unlock()
	return b.runSharedBuild(ctx, BuildOptions{IncludeExitedChildren: opts.IncludeExitedChildren}, f)
}

// runSharedBuild runs one build and, when f is given (or for refresh), publishes it for
// later callers.
func (b *Builder) runSharedBuild(ctx context.Context, opts BuildOptions, f *sharedBuild) (*BuildResult, error) {
	slot := buildCacheSlot(opts.IncludeExitedChildren)
	if f == nil && opts.Refresh && b.stateMachine != nil {
		f = &sharedBuild{seq: b.stateMachine.BroadcastSeq(), done: make(chan struct{})}
		b.buildMu.Lock()
		b.lastBuild[slot] = f
		b.lastBuild[1-slot] = nil
		b.buildMu.Unlock()
	}
	res, err := b.build(ctx, opts)
	if f != nil {
		f.res, f.err, f.finished = res, err, b.now()
		close(f.done)
	}
	return res, err
}

func (b *Builder) build(ctx context.Context, opts BuildOptions) (*BuildResult, error) {
	if opts.Refresh && b.av != nil {
		b.av.InvalidateCache()
	}

	// Order this tmux snapshot against the poller's: the AgentsView calls below can
	// take seconds, and the state machine must not roll back to it if a newer
	// snapshot was applied meanwhile (R2-M-03).
	var snapshotSeq uint64
	if b.stateMachine != nil {
		snapshotSeq = b.stateMachine.BeginLiveSnapshot()
	}
	noteGen := b.store.NoteAnchorGen()
	sessions, panes, err := b.fetchTmuxState(ctx)
	if err != nil {
		return nil, err
	}
	hiddenSet, err := b.loadAndGCHidden(ctx, sessions)
	if err != nil {
		return nil, err
	}

	inspected := b.inspectAllSessions(sessions, panes, hiddenSet)
	primaryByAV, hiddenByAV := assignLiveNodeKeys(inspected)

	b.syncWorkspaceMembers(ctx, inspected)
	b.backfillNoteAVIDs(ctx, inspected, noteGen)
	b.syncSessionOrder(ctx, inspected)

	// Separate active (non-collapsed) vs collapsed sessions in deterministic order
	var activeLive []*inspectedLive
	var collapsedLive []*inspectedLive
	for i := range inspected {
		item := &inspected[i]
		if item.hidden {
			collapsedLive = append(collapsedLive, item)
		} else {
			activeLive = append(activeLive, item)
		}
	}
	sort.SliceStable(activeLive, func(i, j int) bool {
		return compareInspectedLiveOrder(activeLive[i], activeLive[j])
	})
	sort.SliceStable(collapsedLive, func(i, j int) bool {
		return compareInspectedLiveOrder(collapsedLive[i], collapsedLive[j])
	})

	// Load the relations AgentsView does not hold yet. pendingByTmux has the ones that
	// apply to what a live session runs now.
	pendingByTmux := make(map[string]store.PendingContinuation)
	var unsynced []store.PendingContinuation
	if b.store != nil {
		rows, err := b.store.ListPendingContinuations(ctx, "pending", "failed")
		if err == nil {
			unsynced = rows
			liveLookup := make(map[store.TmuxIdentity]*inspectedLive, len(inspected))
			for i := range inspected {
				it := &inspected[i]
				liveLookup[store.TmuxIdentity{TmuxSessionID: it.tmuxSess.ID, TmuxCreatedAt: it.tmuxSess.CreatedAt}] = it
			}
			for i := range rows {
				row := &rows[i]
				id := store.TmuxIdentity{TmuxSessionID: row.TmuxSessionID, TmuxCreatedAt: row.TmuxCreatedAt}
				liveMatch, ok := liveLookup[id]
				if !ok {
					continue
				}
				if det := liveMatch.detected; det != nil &&
					det.AVSessionID != "" &&
					det.AVSessionID != row.ChildAVSessionID &&
					det.AVSessionID != row.ParentAVSessionID {
					switch {
					case row.Status == "pending":
						if err := b.store.UpdatePendingContinuationChild(ctx, row.ID, det.RawCID, det.AVSessionID); err == nil {
							row.ChildCID = det.RawCID
							row.ChildAVSessionID = det.AVSessionID
							if b.onPendingCID != nil {
								b.onPendingCID()
							}
						}
					case row.Status == "failed" && row.ChildAVSessionID == "":
						// Failed waiting for its child, which has now started (an AGY
						// conversation begins with the first prompt): pending again.
						if ok, err := b.store.RevivePendingContinuationChild(ctx, row.ID, det.RawCID, det.AVSessionID, time.Now()); err == nil && ok {
							row.Status = "pending"
							row.ErrorMessage = ""
							row.ChildCID = det.RawCID
							row.ChildAVSessionID = det.AVSessionID
							if b.onPendingCID != nil {
								b.onPendingCID()
							}
						}
					}
				}
				// A pending row follows its terminal's conversation (above). A failed one
				// is about the child it failed for: after /clear the terminal runs
				// another conversation, which has no such relation (R4-tree-05).
				if row.Status == "failed" && row.ChildAVSessionID != "" &&
					(liveMatch.detected == nil || liveMatch.detected.AVSessionID != row.ChildAVSessionID) {
					continue
				}
				pendingByTmux[row.TmuxSessionID] = *row
			}
		}
	}
	// Explaining a failed relation may need the directories AgentsView watches.
	var avAgentDirs map[string][]string
	for _, row := range pendingByTmux {
		if row.Status == "failed" && row.ChildAVSessionID != "" {
			if r, ok := b.av.(agentsview.AgentDirsReader); ok && r != nil {
				if dirs, err := r.GetAgentDirs(ctx); err == nil {
					avAgentDirs = dirs
				}
			}
			break
		}
	}

	// Local pending continuation overrides by canonical AV session ID: those of all known
	// children, exited ones included (R4-tree-04), then those of the live sessions, which
	// take precedence. No AV ID is in both live maps.
	pendingParentByAV := unsyncedParents(unsynced)
	for _, byAV := range []map[string]*inspectedLive{primaryByAV, hiddenByAV} {
		for avID, it := range byAV {
			if pending, ok := pendingByTmux[it.tmuxSess.ID]; ok && pending.ParentAVSessionID != "" && pending.ParentAVSessionID != avID {
				pendingParentByAV[avID] = pending.ParentAVSessionID
			}
		}
	}

	// Locally detected native parent IDs (e.g. AGY parent_references) as 0ms
	// fallback before AgentsView ingests a brand-new /fork conversation.
	localParentByAV := make(map[string]string)
	for avID, it := range primaryByAV {
		if it.detected != nil {
			if pAV := strings.TrimSpace(it.detected.ParentAVSessionID); pAV != "" && pAV != avID {
				localParentByAV[avID] = pAV
			}
		}
	}
	for avID, it := range hiddenByAV {
		if _, exists := localParentByAV[avID]; exists {
			continue
		}
		if it.detected != nil {
			if pAV := strings.TrimSpace(it.detected.ParentAVSessionID); pAV != "" && pAV != avID {
				localParentByAV[avID] = pAV
			}
		}
	}

	// Fetch AgentsView continuations and ancestor chains (graceful degradation if AV is unavailable)
	logicalParent := make(map[string]string)
	avSessions := make(map[string]agentsview.Session)
	resolveParentAVID := func(avID string) string {
		if pAV := pendingParentByAV[avID]; pAV != "" && pAV != avID {
			return pAV
		}
		if s, ok := avSessions[avID]; ok && s.ParentSessionID != "" && s.ParentSessionID != avID {
			return s.ParentSessionID
		}
		if pAV := logicalParent[avID]; pAV != "" && pAV != avID {
			return pAV
		}
		if pAV := localParentByAV[avID]; pAV != "" && pAV != avID {
			return pAV
		}
		return ""
	}

	// R3-M-20: the first AgentsView failure of this build, reported on the tree.
	var avErr error
	noteAV := func(err error) {
		if err != nil && avErr == nil {
			avErr = err
		}
	}
	fetchedIDs := make(map[string]struct{})
	avFetchFailed := false
	contsFetchFailed := false
	if b.av != nil {
		if conts, err := b.av.GetContinuations(ctx); err == nil {
			logicalParent = continuationsToMap(conts)
			b.replaceLiveContsCache(logicalParent)
		} else {
			// The links of the last successful request, like the poller (R4-tree-06).
			logicalParent = b.cachedLiveContsSnapshot()
			contsFetchFailed = true
			noteAV(err)
		}

		frontier := make([]string, 0, len(activeLive)+len(pendingByTmux))
		frontierSet := make(map[string]struct{})
		enqueue := func(id string) {
			if id == "" {
				return
			}
			if _, done := fetchedIDs[id]; done {
				return
			}
			if _, queued := frontierSet[id]; queued {
				return
			}
			frontierSet[id] = struct{}{}
			frontier = append(frontier, id)
		}

		for _, it := range activeLive {
			if it.detected != nil && it.detected.AVSessionID != "" {
				enqueue(it.detected.AVSessionID)
			}
			if pending, ok := pendingByTmux[it.tmuxSess.ID]; ok && pending.ParentAVSessionID != "" {
				enqueue(pending.ParentAVSessionID)
			}
		}

		const maxDepth = 64
		for depth := 0; depth < maxDepth && len(frontier) > 0; depth++ {
			batch := frontier
			frontier = nil
			frontierSet = make(map[string]struct{})

			toFetch := make([]string, 0, len(batch))
			for _, id := range batch {
				if _, done := fetchedIDs[id]; !done {
					fetchedIDs[id] = struct{}{}
					toFetch = append(toFetch, id)
				}
			}
			if len(toFetch) == 0 {
				break
			}

			fetched, err := b.av.GetSessionsByIDs(ctx, toFetch)
			if err != nil {
				noteAV(err)
				avFetchFailed = true
				break
			}
			for _, s := range fetched {
				if s.ID == "" || s.DeletedAt != "" {
					continue
				}
				avSessions[s.ID] = s
			}
			for _, id := range toFetch {
				_, isLive := primaryByAV[id]
				_, isCollapsed := hiddenByAV[id]
				_, isFetched := avSessions[id]
				if !isLive && !isCollapsed && !isFetched {
					continue
				}
				if parentID := resolveParentAVID(id); parentID != "" && parentID != id {
					enqueue(parentID)
				}
			}
		}

		// Fetch metadata for any collapsed live sessions not already visited by the
		// active ancestor BFS (without walking their parents, so dead collapsed
		// branches stay pruned).
		if !avFetchFailed {
			var extraCollapsed []string
			for _, it := range collapsedLive {
				if it.detected == nil || it.detected.AVSessionID == "" {
					continue
				}
				id := it.detected.AVSessionID
				if _, done := fetchedIDs[id]; done {
					continue
				}
				fetchedIDs[id] = struct{}{}
				extraCollapsed = append(extraCollapsed, id)
			}
			if len(extraCollapsed) > 0 {
				if fetched, err := b.av.GetSessionsByIDs(ctx, extraCollapsed); err == nil {
					for _, s := range fetched {
						if s.ID == "" || s.DeletedAt != "" {
							continue
						}
						avSessions[s.ID] = s
					}
				} else {
					noteAV(err)
					avFetchFailed = true
				}
			}
		}
		if !avFetchFailed {
			b.replaceLiveAVCache(inspected, avSessions)
		}
	}

	// Sync live sessions into state.Machine before reading node states. A stale
	// snapshot is rejected; node states are then read from the newer one applied.
	// Topology changes are broadcast by the poller, which this sync never pre-empts.
	// Pass the live-scoped AV snapshot so Build and PollLiveSessions compute
	// identical AVParentChain values.
	liveStateInfos := toStateLiveSessions(inspected, filterLiveAVSessions(inspected, avSessions), logicalParent)
	b.recordLiveTitles(ctx, liveStateInfos, avSessions)
	if b.stateMachine != nil {
		b.stateMachine.SyncLiveSessionsAt(snapshotSeq, liveStateInfos)
	}

	// Build nodes map and parent links
	nodeByKey := make(map[string]*TreeNode)
	parentEdge := make(map[string]string) // childNodeKey -> parentNodeKey

	buildLiveNode := func(it *inspectedLive) *TreeNode {
		var avSess *agentsview.Session
		avID := ""
		rawCID := ""
		agentType := "other"
		profileID := ""
		profileColor := ""
		pbTitle := ""
		pbFallbackTitle := ""
		if it.detected != nil {
			agentType = it.detected.AgentType
			rawCID = it.detected.RawCID
			avID = it.detected.AVSessionID
			pbTitle = it.detected.Title
			pbFallbackTitle = it.detected.FallbackTitle
			if it.detected.Profile != nil {
				profileID = it.detected.Profile.ID
				profileColor = it.detected.Profile.Color
			}
		}
		if avID != "" {
			if s, ok := avSessions[avID]; ok {
				avSess = &s
			}
		}

		project := it.project
		projectColor := it.projectColor
		cwd := it.selectedPane.CWD
		var startedAt, endedAt string
		var msgCount int
		if avSess != nil {
			startedAt = avSess.StartedAt
			endedAt = avSess.EndedAt
			msgCount = avSess.MessageCount
			if cwd == "" {
				cwd = avSess.CWD
			}
			if project == "" && avSess.Project != "" {
				project = avSess.Project
				projectColor = b.projects.ColorFor(project)
			}
		}

		manualTmuxName := isManualTmuxSessionName(it.tmuxSess, project, cwd, agentType, profileID)
		title := resolveLiveTitle(it.tmuxSess.Name, manualTmuxName, pbTitle, pbFallbackTitle, avSess)

		nodeState := defaultFallbackState(agentType)
		stateDetail := ""
		unreadDone := false
		highlighted := false
		if b.stateMachine != nil {
			st := b.stateMachine.GetNodeState(it.nodeKey, it.tmuxSess.ID, avID, agentType)
			nodeState = st.State
			stateDetail = st.Detail
			unreadDone = st.UnreadDone
			highlighted = st.Highlighted
		}

		node := &TreeNode{
			NodeKey:         it.nodeKey,
			Kind:            "live",
			AgentType:       agentType,
			ProfileID:       profileID,
			ProfileColor:    profileColor,
			Title:           title,
			Project:         project,
			ProjectColor:    projectColor,
			CWD:             cwd,
			AVSessionID:     avID,
			RawCID:          rawCID,
			TmuxSessionID:   it.tmuxSess.ID,
			TmuxSessionName: it.tmuxSess.Name,
			AgentPaneID:     it.selectedPane.PaneID,
			TmuxCreatedAt:   it.tmuxSess.CreatedAt,
			TmuxAttached:    it.tmuxSess.Attached,
			Collapsed:       it.hidden,
			State:           nodeState,
			StateDetail:     stateDetail,
			UnreadDone:      unreadDone,
			Highlighted:     highlighted,
			StartedAt:       startedAt,
			EndedAt:         endedAt,
			MessageCount:    msgCount,
			Children:        []*TreeNode{},
		}
		if pending, ok := pendingByTmux[it.tmuxSess.ID]; ok {
			node.PendingSync = true
			node.PendingStatus = pending.Status
			if pending.Status == "failed" {
				node.PendingReason, node.PendingDir = failedContinuationReason(pending, it.detected, avAgentDirs)
			}
		}
		return node
	}

	buildGhostNode := func(avID string) *TreeNode {
		s, hasAV := avSessions[avID]
		collapsedItem, isCollapsedAncestor := hiddenByAV[avID]

		agentType := "agy"
		if hasAV {
			agentType = mapAVAgentToType(s.Agent)
		} else if isCollapsedAncestor && collapsedItem.detected != nil {
			agentType = collapsedItem.detected.AgentType
		}

		rawCID := extractRawCIDFromAV(avID)
		profileID := ""
		profileColor := ""
		profileDetected := false
		if agentType == "agy" {
			if b.registry != nil && rawCID != "" {
				if prof, ok := b.registry.ResolveProfileByCID("agy", rawCID); ok && prof != nil {
					profileID = prof.ID
					profileColor = prof.Color
					profileDetected = true
				}
			}
			if profileID == "" {
				profileID = "agy"
				profileColor = provider.AGYColors[0]
			}
		} else if agentType == "claude" {
			profileID = "claude"
			profileColor = "#D97706"
			if b.registry != nil {
				if prof, ok := b.registry.FindProfile("claude"); ok && prof != nil {
					if prof.ID != "" {
						profileID = prof.ID
					}
					if prof.Color != "" {
						profileColor = prof.Color
					}
				}
			}
		} else if agentType == "codex" {
			profileID = "codex"
			profileColor = provider.CodexColor
			if b.registry != nil {
				if prof, ok := b.registry.FindProfile("codex"); ok && prof != nil {
					if prof.ID != "" {
						profileID = prof.ID
					}
					if prof.Color != "" {
						profileColor = prof.Color
					}
				}
			}
		}
		if isCollapsedAncestor && collapsedItem.detected != nil && collapsedItem.detected.Profile != nil {
			profileID = collapsedItem.detected.Profile.ID
			profileColor = collapsedItem.detected.Profile.Color
			profileDetected = true
		}

		proj := ""
		cwd := ""
		var startedAt, endedAt string
		var msgCount int
		if hasAV {
			proj = s.Project
			cwd = s.CWD
			startedAt = s.StartedAt
			endedAt = s.EndedAt
			msgCount = s.MessageCount
		}
		if proj == "" && isCollapsedAncestor {
			proj = collapsedItem.project
		}
		if cwd == "" && isCollapsedAncestor {
			cwd = collapsedItem.selectedPane.CWD
		}
		if proj == "" && cwd != "" && b.projects != nil {
			proj, _ = b.projects.InferProject("", cwd, "")
		}

		title := avID
		if isCollapsedAncestor && isManualTmuxSessionName(collapsedItem.tmuxSess, proj, cwd, agentType, profileID) {
			title = strings.TrimSpace(collapsedItem.tmuxSess.Name)
		} else if isCollapsedAncestor {
			pbTitle := ""
			pbFallbackTitle := ""
			if collapsedItem.detected != nil {
				pbTitle = collapsedItem.detected.Title
				pbFallbackTitle = collapsedItem.detected.FallbackTitle
			}
			var avPtr *agentsview.Session
			if hasAV {
				avPtr = &s
			}
			if resolved := resolveLiveTitle(collapsedItem.tmuxSess.Name, false, pbTitle, pbFallbackTitle, avPtr); resolved != "" {
				title = resolved
			}
		} else if hasAV {
			title = b.ghostTitle(s, avID)
		}

		return &TreeNode{
			NodeKey:         "av:" + avID,
			Kind:            "ghost",
			AgentType:       agentType,
			ProfileID:       profileID,
			ProfileColor:    profileColor,
			ProfileDetected: profileDetected,
			Title:           title,
			Project:      proj,
			ProjectColor: b.projects.ColorFor(proj),
			CWD:          cwd,
			AVSessionID:  avID,
			RawCID:       rawCID,
			Collapsed:    isCollapsedAncestor,
			State:        state.StateGhost,
			StartedAt:    startedAt,
			EndedAt:      endedAt,
			MessageCount: msgCount,
			Children:     []*TreeNode{},
		}
	}

	// Ensure all active live nodes and their reachable skeleton ancestors exist
	resolvedChain := make(map[string]bool)
	var ensureAncestorChain func(avID string, depth int, pathVisited map[string]bool) string
	ensureAncestorChain = func(avID string, depth int, pathVisited map[string]bool) string {
		if avID == "" || depth >= 64 || pathVisited[avID] {
			return ""
		}
		// Must exist in either live, hidden, or fetched AV metadata
		_, isLive := primaryByAV[avID]
		_, isCollapsed := hiddenByAV[avID]
		_, isFetched := avSessions[avID]
		if !isLive && !isCollapsed && !isFetched {
			return ""
		}

		key := "av:" + avID
		if resolvedChain[avID] {
			return key
		}

		pathVisited[avID] = true
		if _, exists := nodeByKey[key]; !exists {
			if liveIt, ok := primaryByAV[avID]; ok {
				nodeByKey[key] = buildLiveNode(liveIt)
			} else {
				nodeByKey[key] = buildGhostNode(avID)
			}
		}

		// Determine parent AV ID using the same priority as BFS
		// (local pending continuation overrides AgentsView parent/continuation).
		pAV := resolveParentAVID(avID)
		if pAV != "" && pAV != avID {
			if parentKey := ensureAncestorChain(pAV, depth+1, pathVisited); parentKey != "" && !wouldCreateCycle(key, parentKey, parentEdge) {
				parentEdge[key] = parentKey
			}
		}
		delete(pathVisited, avID)
		resolvedChain[avID] = true
		return key
	}

	for _, it := range activeLive {
		if _, exists := nodeByKey[it.nodeKey]; !exists {
			nodeByKey[it.nodeKey] = buildLiveNode(it)
		}

		var parentAV string
		if pending, ok := pendingByTmux[it.tmuxSess.ID]; ok && pending.ParentAVSessionID != "" {
			parentAV = pending.ParentAVSessionID
		} else if it.detected != nil && it.detected.AVSessionID != "" {
			parentAV = resolveParentAVID(it.detected.AVSessionID)
		}

		if it.detected != nil && it.detected.AVSessionID != "" && it.nodeKey == "av:"+it.detected.AVSessionID {
			// Primary live node with AV ID: walk full chain
			ensureAncestorChain(it.detected.AVSessionID, 0, make(map[string]bool))
		} else if parentAV != "" {
			// Duplicate AV session or pending continuation without cid yet: attach under parentAV
			if parentKey := ensureAncestorChain(parentAV, 0, make(map[string]bool)); parentKey != "" && parentKey != it.nodeKey && !wouldCreateCycle(it.nodeKey, parentKey, parentEdge) {
				parentEdge[it.nodeKey] = parentKey
			}
		}
	}

	// Attach children to parents (deterministic iteration order)
	orderedKeys := make([]string, 0, len(nodeByKey))
	for key := range nodeByKey {
		orderedKeys = append(orderedKeys, key)
	}
	sort.Strings(orderedKeys)

	roots := make([]*TreeNode, 0)
	for _, key := range orderedKeys {
		node := nodeByKey[key]
		pKey := parentEdge[key]
		if pKey == "" || pKey == key {
			roots = append(roots, node)
			continue
		}
		parentNode, ok := nodeByKey[pKey]
		if !ok || wouldCreateCycle(key, pKey, parentEdge) {
			roots = append(roots, node)
			continue
		}
		node.ParentNodeKey = pKey
		parentNode.Children = append(parentNode.Children, node)
	}
	roots = pruneDeadGhosts(roots)
	// Before exited children are attached: only nodes of the active tree become members.
	b.expandWorkspaceTrees(ctx, roots)

	// Exited children AgentsView does not know the parent of yet belong there too.
	childLinks := maps.Clone(pendingParentByAV)
	for child, parent := range logicalParent {
		if _, pending := childLinks[child]; !pending {
			childLinks[child] = parent
		}
	}
	if opts.IncludeExitedChildren && b.av != nil && !avFetchFailed {
		b.expandExitedChildren(
			ctx,
			roots,
			avSessions,
			fetchedIDs,
			childLinks,
			primaryByAV,
			hiddenByAV,
			resolveParentAVID,
			buildGhostNode,
			noteAV,
		)
	}

	inactiveWorkspaceTrees := b.resolveInactiveWorkspaceTrees(
		ctx,
		roots,
		inspected,
		collapsedLive,
		avSessions,
		fetchedIDs,
		childLinks,
		primaryByAV,
		hiddenByAV,
		resolveParentAVID,
		buildGhostNode,
		noteAV,
		avFetchFailed,
		contsFetchFailed,
		opts.IncludeExitedChildren,
	)

	var avOK *bool
	var avErrText string
	if b.av != nil {
		described := agentsview.Describe(avErr)
		if ctx.Err() == nil {
			b.avHealth.Report(described)
		}
		ok := avErr == nil
		avOK = &ok
		if described != nil {
			avErrText = described.Error()
		}
	}

	// Build collapsed list
	collapsedNodes := make([]*TreeNode, 0, len(collapsedLive))
	for _, it := range collapsedLive {
		collapsedNodes = append(collapsedNodes, buildLiveNode(it))
	}

	if b.store != nil {
		applyManualOrder(roots, "", b.store.SessionOrder())
	}
	sortTreeRecursive(roots)
	assignRootOrder(roots, inactiveWorkspaceTrees)
	sortCollapsed(collapsedNodes)

	// Unread count & project list
	unreadCount := countUnreadRecursive(roots)
	projects := collectProjects(b.projects, roots, collapsedNodes)

	recoverable := []archive.RecoverableSession{}
	if b.archiver != nil {
		recoverable = b.archiver.Recoverable(ctx)
	}
	if roots == nil {
		// Serialized as [] (callers used to patch this in the shared result).
		roots = []*TreeNode{}
	}

	return &BuildResult{
		Tree: &TreeResponse{
			Roots:                  roots,
			Collapsed:              collapsedNodes,
			UnreadCount:            unreadCount,
			Projects:               projects,
			SyncedAt:               time.Now().UTC().Format(time.RFC3339),
			RecoverableSessions:    recoverable,
			AgentsViewOK:           avOK,
			AgentsViewError:        avErrText,
			IncludeExitedChildren:  opts.IncludeExitedChildren,
			InactiveWorkspaceTrees: inactiveWorkspaceTrees,
		},
		LiveSessions: liveStateInfos,
	}, nil
}

const (
	maxExitedDescendantDepth = 64
	maxExitedDescendants     = 500
	childFetchConcurrency    = 6
)

// expandExitedChildren walks downward from every canonical AgentsView node already
// in the active projection tree, pulling historical child branches (both native
// forks/continuations via ChildSessionsReader and logical continuations from
// childLinks) and attaching them as ghost nodes.
//
// Internal subagent runs (relationship_type == "subagent"), soft-deleted sessions,
// and live collapsed sessions (still running in "已收起") are skipped.
func (b *Builder) expandExitedChildren(
	ctx context.Context,
	roots []*TreeNode,
	avSessions map[string]agentsview.Session,
	fetchedIDs map[string]struct{},
	childLinks map[string]string,
	primaryByAV map[string]*inspectedLive,
	hiddenByAV map[string]*inspectedLive,
	resolveParentAVID func(string) string,
	buildGhostNode func(string) *TreeNode,
	noteAV func(error),
) {
	activeNodeByAV := make(map[string]*TreeNode)
	var collectActive func([]*TreeNode)
	collectActive = func(nodes []*TreeNode) {
		for _, n := range nodes {
			if n.AVSessionID != "" && n.NodeKey == "av:"+n.AVSessionID {
				activeNodeByAV[n.AVSessionID] = n
			}
			if len(n.Children) > 0 {
				collectActive(n.Children)
			}
		}
	}
	collectActive(roots)
	if len(activeNodeByAV) == 0 {
		return
	}

	logicalChildren := make(map[string][]string)
	for childID, parentID := range childLinks {
		if childID == "" || parentID == "" || childID == parentID {
			continue
		}
		logicalChildren[parentID] = append(logicalChildren[parentID], childID)
	}
	for parentID := range logicalChildren {
		sort.Strings(logicalChildren[parentID])
	}

	frontier := make([]string, 0, len(activeNodeByAV))
	for avID := range activeNodeByAV {
		frontier = append(frontier, avID)
	}
	sort.Strings(frontier)

	childReader, hasChildReader := b.av.(agentsview.ChildSessionsReader)
	expanded := make(map[string]struct{}, len(frontier))
	added := 0

	for depth := 0; depth < maxExitedDescendantDepth && len(frontier) > 0 && added < maxExitedDescendants; depth++ {
		if ctx.Err() != nil {
			break
		}
		batch := make([]string, 0, len(frontier))
		for _, parentID := range frontier {
			if _, seen := expanded[parentID]; seen {
				continue
			}
			expanded[parentID] = struct{}{}
			batch = append(batch, parentID)
		}
		if len(batch) == 0 {
			break
		}

		// 1. Fetch direct native children (forks, native continuations) in bounded parallel.
		nativeCandidates := make(map[string][]string)
		if hasChildReader && childReader != nil {
			type nativeResult struct {
				children []agentsview.Session
				err      error
			}
			results := make([]nativeResult, len(batch))
			workers := min(len(batch), childFetchConcurrency)
			jobs := make(chan int, len(batch))
			for i := range batch {
				jobs <- i
			}
			close(jobs)

			var wg sync.WaitGroup
			wg.Add(workers)
			for w := 0; w < workers; w++ {
				go func() {
					defer wg.Done()
					for idx := range jobs {
						if ctx.Err() != nil {
							return
						}
						ch, err := childReader.GetChildSessions(ctx, batch[idx])
						results[idx] = nativeResult{children: ch, err: err}
					}
				}()
			}
			wg.Wait()

			for i, parentID := range batch {
				res := results[i]
				if res.err != nil {
					noteAV(res.err)
					continue
				}
				for _, child := range res.children {
					if child.ID == "" || child.DeletedAt != "" {
						continue
					}
					if child.ParentSessionID == "" {
						child.ParentSessionID = parentID
					}
					avSessions[child.ID] = child
					fetchedIDs[child.ID] = struct{}{}
					if strings.EqualFold(child.RelationshipType, "subagent") {
						continue
					}
					nativeCandidates[parentID] = append(nativeCandidates[parentID], child.ID)
				}
			}
		}

		// 2. Batch-fetch any logical continuation children whose metadata is not loaded yet.
		var missingLogical []string
		missingSeen := make(map[string]struct{})
		for _, parentID := range batch {
			for _, childID := range logicalChildren[parentID] {
				if childID == "" || childID == parentID {
					continue
				}
				if activeNodeByAV[childID] != nil {
					continue
				}
				if _, isLive := primaryByAV[childID]; isLive {
					continue
				}
				if _, isCollapsed := hiddenByAV[childID]; isCollapsed {
					continue
				}
				if _, hasMeta := avSessions[childID]; hasMeta {
					continue
				}
				if _, done := fetchedIDs[childID]; done {
					continue
				}
				if _, queued := missingSeen[childID]; queued {
					continue
				}
				missingSeen[childID] = struct{}{}
				missingLogical = append(missingLogical, childID)
			}
		}
		if len(missingLogical) > 0 {
			sort.Strings(missingLogical)
			for _, id := range missingLogical {
				fetchedIDs[id] = struct{}{}
			}
			if fetched, err := b.av.GetSessionsByIDs(ctx, missingLogical); err == nil {
				for _, s := range fetched {
					if s.ID == "" || s.DeletedAt != "" {
						continue
					}
					avSessions[s.ID] = s
				}
			} else {
				noteAV(err)
			}
		}

		// 3. Attach discovered historical children under their authoritative parent.
		var nextFrontier []string
		for _, parentID := range batch {
			if added >= maxExitedDescendants {
				break
			}
			parentNode := activeNodeByAV[parentID]
			if parentNode == nil {
				continue
			}

			candSet := make(map[string]struct{})
			for _, id := range nativeCandidates[parentID] {
				candSet[id] = struct{}{}
			}
			for _, id := range logicalChildren[parentID] {
				candSet[id] = struct{}{}
			}
			if len(candSet) == 0 {
				continue
			}
			cands := make([]string, 0, len(candSet))
			for id := range candSet {
				cands = append(cands, id)
			}
			sort.Strings(cands)

			for _, childID := range cands {
				if added >= maxExitedDescendants {
					break
				}
				if childID == "" || childID == parentID {
					continue
				}
				if activeNodeByAV[childID] != nil {
					continue
				}
				if _, isLive := primaryByAV[childID]; isLive {
					continue
				}
				if _, isCollapsed := hiddenByAV[childID]; isCollapsed {
					continue
				}
				sess, ok := avSessions[childID]
				if !ok || sess.DeletedAt != "" {
					continue
				}
				if strings.EqualFold(sess.RelationshipType, "subagent") {
					continue
				}
				if resolveParentAVID(childID) != parentID {
					continue
				}

				ghost := buildGhostNode(childID)
				ghost.ParentNodeKey = parentNode.NodeKey
				parentNode.Children = append(parentNode.Children, ghost)
				activeNodeByAV[childID] = ghost
				added++
				nextFrontier = append(nextFrontier, childID)
			}
		}
		frontier = nextFrontier
	}
}

func (b *Builder) fetchTmuxState(ctx context.Context) ([]tmux.Session, []tmux.Pane, error) {
	return listTmuxSnapshot(ctx, b.tmux)
}

// listTmuxSnapshot lists sessions and panes, with one tmux process when the client
// supports it (R3-M-24) and with list-sessions + list-panes otherwise.
func listTmuxSnapshot(ctx context.Context, c tmux.Client) ([]tmux.Session, []tmux.Pane, error) {
	if sl, ok := c.(tmux.SnapshotLister); ok {
		return sl.ListSessionsAndPanes(ctx)
	}
	sessions, err := c.ListSessions(ctx)
	if err != nil {
		return nil, nil, err
	}
	panes, err := c.ListPanes(ctx)
	if err != nil {
		return nil, nil, err
	}
	return sessions, panes, nil
}

// syncWorkspaceMembers keeps workspace memberships attached to the live sessions while
// their conversations and terminals change (see store.SyncWorkspaceMembers). When any row
// changes, it broadcasts workspaces_updated so clients don't stay stuck on stale members.
func (b *Builder) syncWorkspaceMembers(ctx context.Context, inspected []inspectedLive) {
	if b.store == nil {
		return
	}
	live := make([]store.LiveTerminal, 0, len(inspected))
	// The terminal whose node stands for the conversation first (see assignLiveNodeKeys).
	for _, primary := range []bool{true, false} {
		for i := range inspected {
			it := &inspected[i]
			if strings.HasPrefix(it.nodeKey, "av:") != primary {
				continue
			}
			t := store.LiveTerminal{
				TmuxIdentity:      store.TmuxIdentity{TmuxSessionID: it.tmuxSess.ID, TmuxCreatedAt: it.tmuxSess.CreatedAt},
				OtherAVSessionIDs: it.otherAVs,
			}
			if it.detected != nil {
				t.AVSessionID = it.detected.AVSessionID
			}
			live = append(live, t)
		}
	}
	// On an error the next poll tries again.
	if n, err := b.store.SyncWorkspaceMembers(ctx, live); err == nil && n > 0 && b.stateMachine != nil {
		b.stateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
}

// promoteLiveLegacyWorkspaceMembers promotes migrated 'legacy' workspace members
// seen live during polling so a session that exits before the first Build() after
// upgrade is not silently ignored.
func (b *Builder) promoteLiveLegacyWorkspaceMembers(ctx context.Context, inspected []inspectedLive) {
	if b.store == nil || len(inspected) == 0 {
		return
	}
	keys := make([]string, 0, len(inspected))
	avIDs := make([]string, 0, len(inspected))
	tmuxIDs := make([]store.TmuxIdentity, 0, len(inspected))
	for i := range inspected {
		it := &inspected[i]
		if it.nodeKey != "" {
			keys = append(keys, it.nodeKey)
		}
		if it.detected != nil && it.detected.AVSessionID != "" {
			avIDs = append(avIDs, it.detected.AVSessionID)
		}
		if it.tmuxSess.ID != "" {
			tmuxIDs = append(tmuxIDs, store.TmuxIdentity{
				TmuxSessionID: it.tmuxSess.ID,
				TmuxCreatedAt: it.tmuxSess.CreatedAt,
			})
		}
	}
	if n, err := b.store.PromoteLiveLegacyWorkspaceMembers(ctx, keys, avIDs, tmuxIDs); err == nil && n > 0 && b.stateMachine != nil {
		b.stateMachine.BroadcastTreeUpdated("workspaces_updated")
	}
}

// backfillNoteAVIDs writes discovered av_session_ids into notes anchored only by a
// tmux identity, so a note stays attached after its session's node key upgrades from
// tmux:<sid>:<created> to av:<id> and after the session exits. Steady state costs no
// statement: the store skips the lookup while no note awaits an AV ID (R3-L-23).
// noteGen is store.NoteAnchorGen from before inspected was listed: a note anchored since
// may belong to a session inspected does not have yet, not to one that is gone (R4F-10).
func (b *Builder) backfillNoteAVIDs(ctx context.Context, inspected []inspectedLive, noteGen uint64) {
	if b.store == nil {
		return
	}
	awaiting, err := b.store.NotesAwaitingAVID(ctx)
	if err != nil || len(awaiting) == 0 {
		return
	}
	live := make(map[string][]*inspectedLive, len(inspected))
	for i := range inspected {
		it := &inspected[i]
		live[it.tmuxSess.ID] = append(live[it.tmuxSess.ID], it)
	}
	changed := int64(0)
	stillPending := false
	for _, id := range awaiting {
		var match *inspectedLive
		for _, it := range live[id.TmuxSessionID] {
			if id.TmuxCreatedAt == 0 || it.tmuxSess.CreatedAt == id.TmuxCreatedAt {
				match = it
				break
			}
		}
		if match == nil {
			continue // the session is gone: its notes can never gain an AV ID
		}
		if match.detected == nil || match.detected.AVSessionID == "" {
			stillPending = true
			continue
		}
		n, err := b.store.BackfillNoteAVID(ctx, match.tmuxSess.ID, match.tmuxSess.CreatedAt, match.detected.AVSessionID)
		if err != nil {
			stillPending = true
			continue
		}
		changed += n
	}
	if !stillPending {
		b.store.SettleNotesAVBackfill(noteGen)
	}
	if changed > 0 && b.stateMachine != nil {
		b.stateMachine.BroadcastNotesUpdated(state.NotesUpdatedPayload{Reason: "anchor_backfilled"})
	}
}

// loadAndGCHidden returns the hidden live sessions and drops hidden_sessions rows of
// sessions that no longer exist. R3-L-23: one SELECT per call; the GC (which lists
// again) runs only when a row is stale.
func (b *Builder) loadAndGCHidden(ctx context.Context, sessions []tmux.Session) (map[store.TmuxIdentity]bool, error) {
	hiddenSet := make(map[store.TmuxIdentity]bool)
	if b.store == nil {
		return hiddenSet, nil
	}
	rows, err := b.store.ListHiddenSessions(ctx)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return hiddenSet, nil
	}
	live := make(map[store.TmuxIdentity]bool, len(sessions))
	liveIDs := make([]store.TmuxIdentity, 0, len(sessions))
	for _, s := range sessions {
		id := store.TmuxIdentity{TmuxSessionID: s.ID, TmuxCreatedAt: s.CreatedAt}
		live[id] = true
		liveIDs = append(liveIDs, id)
	}
	stale := false
	for _, r := range rows {
		id := store.TmuxIdentity{TmuxSessionID: r.TmuxSessionID, TmuxCreatedAt: r.TmuxCreatedAt}
		if live[id] {
			hiddenSet[id] = true
		} else {
			stale = true
		}
	}
	if stale {
		_, _ = b.store.GCStaleHiddenSessions(ctx, liveIDs)
	}
	return hiddenSet, nil
}

func compareInspectedLiveOrder(a, b *inspectedLive) bool {
	if a.tmuxSess.CreatedAt != b.tmuxSess.CreatedAt {
		return a.tmuxSess.CreatedAt < b.tmuxSess.CreatedAt
	}
	return NaturalLess(a.tmuxSess.ID, b.tmuxSess.ID)
}

// assignLiveNodeKeys deterministically assigns unique nodeKey values to all inspected
// live sessions so Builder.Build() and Builder.ScanLiveSessions() always agree.
//
// Priority:
//  1. Active (!hidden) sessions sorted by (CreatedAt asc, NaturalLess(ID)):
//     the first active session for a non-empty avID claims "av:" + avID;
//     duplicate active sessions (or empty avID) receive "tmux:<id>:<created>".
//  2. Collapsed (hidden) sessions sorted by (CreatedAt asc, NaturalLess(ID)):
//     only when avID != "" and unclaimed by any active or earlier collapsed session
//     may it claim "av:" + avID; otherwise it receives "tmux:<id>:<created>".
func assignLiveNodeKeys(inspected []inspectedLive) (primaryByAV map[string]*inspectedLive, hiddenByAV map[string]*inspectedLive) {
	active := make([]*inspectedLive, 0, len(inspected))
	collapsed := make([]*inspectedLive, 0)
	for i := range inspected {
		it := &inspected[i]
		if it.hidden {
			collapsed = append(collapsed, it)
		} else {
			active = append(active, it)
		}
	}

	sort.SliceStable(active, func(i, j int) bool {
		return compareInspectedLiveOrder(active[i], active[j])
	})
	sort.SliceStable(collapsed, func(i, j int) bool {
		return compareInspectedLiveOrder(collapsed[i], collapsed[j])
	})

	claimedAV := make(map[string]struct{}, len(inspected))
	primaryByAV = make(map[string]*inspectedLive)
	hiddenByAV = make(map[string]*inspectedLive)

	for _, it := range active {
		avID := ""
		if it.detected != nil {
			avID = it.detected.AVSessionID
		}
		if avID != "" {
			if _, taken := claimedAV[avID]; !taken {
				claimedAV[avID] = struct{}{}
				primaryByAV[avID] = it
				it.nodeKey = "av:" + avID
				continue
			}
		}
		it.nodeKey = fmt.Sprintf("tmux:%s:%d", it.tmuxSess.ID, it.tmuxSess.CreatedAt)
	}

	for _, it := range collapsed {
		avID := ""
		if it.detected != nil {
			avID = it.detected.AVSessionID
		}
		if avID != "" {
			if _, taken := claimedAV[avID]; !taken {
				claimedAV[avID] = struct{}{}
				hiddenByAV[avID] = it
				it.nodeKey = "av:" + avID
				continue
			}
		}
		it.nodeKey = fmt.Sprintf("tmux:%s:%d", it.tmuxSess.ID, it.tmuxSess.CreatedAt)
	}

	return primaryByAV, hiddenByAV
}

func selectedWindowBellFlag(sessPanes []tmux.Pane, selectedPane tmux.Pane) bool {
	if selectedPane.WindowBellFlag {
		return true
	}
	if selectedPane.WindowID != "" {
		for _, p := range sessPanes {
			if p.WindowID == selectedPane.WindowID && p.WindowBellFlag {
				return true
			}
		}
		return false
	}
	for _, p := range sessPanes {
		if p.WindowActive && p.WindowBellFlag {
			return true
		}
	}
	return false
}

func (b *Builder) inspectAllSessions(sessions []tmux.Session, panes []tmux.Pane, hiddenSet map[store.TmuxIdentity]bool) []inspectedLive {
	panesBySess := make(map[string][]tmux.Pane)
	for _, p := range panes {
		panesBySess[p.SessionID] = append(panesBySess[p.SessionID], p)
	}

	now := b.now()
	out := make([]inspectedLive, 0, len(sessions))
	for _, s := range sessions {
		sessPanes := panesBySess[s.ID]
		selectedPane, detected, otherAVs := b.selectBestPane(store.TmuxIdentity{TmuxSessionID: s.ID, TmuxCreatedAt: s.CreatedAt}, sessPanes, now)
		bellFlag := selectedWindowBellFlag(sessPanes, selectedPane)
		projName, projColor := b.projects.InferProject(s.CCProject, selectedPane.CWD, s.Name)

		out = append(out, inspectedLive{
			tmuxSess:     s,
			selectedPane: selectedPane,
			bellFlag:     bellFlag,
			detected:     detected,
			project:      projName,
			projectColor: projColor,
			hidden:       hiddenSet[store.TmuxIdentity{TmuxSessionID: s.ID, TmuxCreatedAt: s.CreatedAt}],
			nodeKey:      fmt.Sprintf("tmux:%s:%d", s.ID, s.CreatedAt),
			otherAVs:     otherAVs,
		})
	}
	return out
}

type paneCandidate struct {
	pane     tmux.Pane
	detected *provider.DetectedSession
	tier     int
	pri      int
}

func rankSessionPanes(reg *provider.Registry, sessPanes []tmux.Pane) []paneCandidate {
	if len(sessPanes) == 0 {
		return nil
	}

	cands := make([]paneCandidate, 0, len(sessPanes))
	for _, p := range sessPanes {
		var det *provider.DetectedSession
		if reg != nil {
			// R3-M-23: every poll inspects every pane; reuse each pane's recent detection.
			det, _ = reg.InspectPaneCached(p.PaneID, p.Command, p.PID, p.Title)
		}
		if det == nil {
			det = &provider.DetectedSession{AgentType: "other"}
		}

		isAgent := det.AgentType == "agy" || det.AgentType == "claude" || det.AgentType == "codex"
		isActive := p.WindowActive && p.PaneActive

		tier := 1
		switch {
		case isActive && isAgent:
			tier = 4 // (a) active pane in active window running an agent
		case isAgent:
			tier = 3 // (b) highest-priority agent pane
		case isActive:
			tier = 2 // (c) active pane in active window
		}

		cands = append(cands, paneCandidate{
			pane:     p,
			detected: det,
			tier:     tier,
			pri:      provider.AgentPriority(det.AgentType),
		})
	}

	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].tier != cands[j].tier {
			return cands[i].tier > cands[j].tier
		}
		if cands[i].pri != cands[j].pri {
			return cands[i].pri > cands[j].pri
		}
		if cands[i].pane.WindowActive != cands[j].pane.WindowActive {
			return cands[i].pane.WindowActive
		}
		if cands[i].pane.PaneActive != cands[j].pane.PaneActive {
			return cands[i].pane.PaneActive
		}
		return NaturalLess(cands[i].pane.PaneID, cands[j].pane.PaneID)
	})

	return cands
}

// selectBestPane returns the pane that stands for a tmux session, what runs in it, and the
// conversations running in the session's other panes.
func (b *Builder) selectBestPane(id store.TmuxIdentity, sessPanes []tmux.Pane, now time.Time) (tmux.Pane, *provider.DetectedSession, []string) {
	cands := rankSessionPanes(b.registry, sessPanes)
	if len(cands) == 0 {
		return tmux.Pane{}, &provider.DetectedSession{AgentType: "other"}, nil
	}
	var otherAVs []string
	for i := range cands {
		det := b.bridgeTransientAVMiss(id, cands[i].pane.PaneID, cands[i].detected, now)
		cands[i].detected = det
		if i > 0 && det != nil && det.AVSessionID != "" {
			otherAVs = append(otherAVs, det.AVSessionID)
		}
	}
	return cands[0].pane, cands[0].detected, otherAVs
}

func toStateLiveSessions(inspected []inspectedLive, avSessions map[string]agentsview.Session, logicalParent map[string]string) []state.LiveSessionInfo {
	localParentByAV := make(map[string]string)
	for _, it := range inspected {
		if it.detected == nil {
			continue
		}
		avID := strings.TrimSpace(it.detected.AVSessionID)
		pAV := strings.TrimSpace(it.detected.ParentAVSessionID)
		if avID == "" || pAV == "" || pAV == avID {
			continue
		}
		if it.nodeKey == "av:"+avID {
			localParentByAV[avID] = pAV
		} else if _, exists := localParentByAV[avID]; !exists {
			localParentByAV[avID] = pAV
		}
	}

	out := make([]state.LiveSessionInfo, 0, len(inspected))
	for _, it := range inspected {
		agentType := "other"
		profileID := ""
		avID := ""
		rawCID := ""
		pbTitle := ""
		pbFallbackTitle := ""
		if it.detected != nil {
			agentType = it.detected.AgentType
			avID = it.detected.AVSessionID
			rawCID = it.detected.RawCID
			pbTitle = it.detected.Title
			pbFallbackTitle = it.detected.FallbackTitle
			if it.detected.Profile != nil {
				profileID = it.detected.Profile.ID
			}
		}
		var avSess *agentsview.Session
		if avID != "" && avSessions != nil {
			if s, ok := avSessions[avID]; ok {
				avSess = &s
			}
		}
		project := it.project
		cwd := it.selectedPane.CWD
		if avSess != nil {
			if cwd == "" {
				cwd = avSess.CWD
			}
			if project == "" && avSess.Project != "" {
				project = avSess.Project
			}
		}
		manualTmuxName := isManualTmuxSessionName(it.tmuxSess, project, cwd, agentType, profileID)
		title := resolveLiveTitle(it.tmuxSess.Name, manualTmuxName, pbTitle, pbFallbackTitle, avSess)
		avDisplayName := ""
		avFirstMessage := ""
		if !manualTmuxName && avSess != nil {
			avDisplayName = strings.TrimSpace(avSess.DisplayName)
			if fm := usablePreviewTitle(avSess.FirstMessage); fm != "" {
				avFirstMessage = truncateRunes(fm, 60)
			}
		}
		avParentChain := computeAVParentChain(avID, avSessions, logicalParent, localParentByAV)
		out = append(out, state.LiveSessionInfo{
			NodeKey:         it.nodeKey,
			TmuxSessionID:   it.tmuxSess.ID,
			TmuxCreatedAt:   it.tmuxSess.CreatedAt,
			TmuxSessionName: it.tmuxSess.Name,
			AgentPaneID:     it.selectedPane.PaneID,
			AgentPaneWidth:  it.selectedPane.Width,
			AgentPaneHeight: it.selectedPane.Height,
			BellFlag:        it.bellFlag,
			ActivityAt:      agentPaneActivityAt(it),
			InputAt:         clientInputAt(it),
			AgentType:       agentType,
			ProfileID:       profileID,
			AVSessionID:     avID,
			AVDisplayName:   avDisplayName,
			AVFirstMessage:  avFirstMessage,
			AVParentChain:   avParentChain,
			RawCID:          rawCID,
			Title:           title,
			Project:         project,
			Hidden:          it.hidden,
		})
	}
	return out
}

func computeAVParentChain(
	avID string,
	avSessions map[string]agentsview.Session,
	logicalParent map[string]string,
	localParent map[string]string,
) string {
	avID = strings.TrimSpace(avID)
	if avID == "" {
		return ""
	}
	nextParent := func(id string) string {
		if avSessions != nil {
			if s, ok := avSessions[id]; ok {
				if p := strings.TrimSpace(s.ParentSessionID); p != "" && p != id {
					return p
				}
			}
		}
		if logicalParent != nil {
			if p := strings.TrimSpace(logicalParent[id]); p != "" && p != id {
				return p
			}
		}
		if localParent != nil {
			if p := strings.TrimSpace(localParent[id]); p != "" && p != id {
				return p
			}
		}
		return ""
	}

	const maxDepth = 64
	visited := map[string]bool{avID: true}
	var chain []string
	cur := avID
	for depth := 0; depth < maxDepth; depth++ {
		p := nextParent(cur)
		if p == "" || visited[p] {
			break
		}
		visited[p] = true
		chain = append(chain, p)
		cur = p
	}
	return strings.Join(chain, ">")
}

// agentPaneActivityAt is the Layer 3 activity time of a live session: #{window_activity} of
// the window holding the selected agent pane, which tmux bumps on that window's pane output.
// #{session_activity} is only a fallback (no pane, or a tmux that does not report it): it moves
// on client key input / attach only, so it misses an agent that starts working without a
// keypress through a tmux client (R2-M-11).
func agentPaneActivityAt(it inspectedLive) int64 {
	if it.selectedPane.PaneID != "" && it.selectedPane.WindowActivity != 0 {
		return it.selectedPane.WindowActivity
	}
	return it.tmuxSess.ActivityAt
}

// clientInputAt is the last client input of a live session: #{session_activity}, which tmux moves
// on key / mouse / focus events from any attached client (the web terminal is one) and on attach,
// but not on pane output. Layer 3 reads pane output that closely follows it as the TUI echoing the
// user, not the agent working. 0 when agentPaneActivityAt itself fell back to #{session_activity}:
// output and input times are then the same number and cannot be told apart.
func clientInputAt(it inspectedLive) int64 {
	if it.selectedPane.PaneID != "" && it.selectedPane.WindowActivity != 0 {
		return it.tmuxSess.ActivityAt
	}
	return 0
}

// resolveLiveTitle resolves the display title of a live session in priority order:
// 1. Manually provided / user-renamed tmux session name
// 2. AgentsView DisplayName
// 3. Agent-detected explicit title (AGY pbtxt / conversation_summaries.title, Claude JSONL/pane title, Codex thread title)
// 4. AgentsView truncated FirstMessage (already fork-trimmed by AgentsView, excluding client slash commands)
// 5. Agent-detected preview fallback (AGY conversation_summaries.preview, excluding client slash commands)
// 6. Auto-incremented default tmux session name
func resolveLiveTitle(tmuxName string, manualTmuxName bool, pbTitle, pbFallbackTitle string, avSess *agentsview.Session) string {
	if manualTmuxName && strings.TrimSpace(tmuxName) != "" {
		return strings.TrimSpace(tmuxName)
	}
	if avSess != nil {
		if dn := strings.TrimSpace(avSess.DisplayName); dn != "" {
			return dn
		}
	}
	if strings.TrimSpace(pbTitle) != "" {
		return strings.TrimSpace(pbTitle)
	}
	if avSess != nil {
		if fm := usablePreviewTitle(avSess.FirstMessage); fm != "" {
			return truncateRunes(fm, 60)
		}
	}
	if fb := usablePreviewTitle(pbFallbackTitle); fb != "" {
		return fb
	}
	return tmuxName
}

// clientControlSlashCommands lists interactive CLI control commands whose
// arguments (if any) are settings or session identifiers rather than task
// prompts, so they should never be promoted into automatic session titles.
var clientControlSlashCommands = map[string]struct{}{
	"/agents":      {},
	"/clear":       {},
	"/compact":     {},
	"/config":      {},
	"/copy":        {},
	"/cost":        {},
	"/doctor":      {},
	"/effort":      {},
	"/exit":        {},
	"/fork":        {},
	"/help":        {},
	"/hooks":       {},
	"/login":       {},
	"/logout":      {},
	"/mcp":         {},
	"/memory":      {},
	"/model":       {},
	"/new":         {},
	"/permissions": {},
	"/quit":        {},
	"/rename":      {},
	"/resume":      {},
	"/status":      {},
	"/theme":       {},
	"/usage":       {},
	"/vim":         {},
}

// IsSlashCommandTitle reports whether s is a client-side slash command
// (such as "/model", "/effort xhigh", "/resume <id>", or bare "/compact")
// that should not be used as an automatic session title fallback.
// Prompt-carrying slash invocations (e.g. "/boost <task>", "/swarm <task>",
// "/plan <task>") and filesystem paths (e.g. "/home/user/file.png ...")
// return false so meaningful first prompts are preserved.
func IsSlashCommandTitle(s string) bool {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	cmd, args, hasArgs := splitLeadingSlashCommand(trimmed)
	if cmd == "" {
		return false
	}
	if !hasArgs || args == "" {
		return true
	}
	_, isControl := clientControlSlashCommands[strings.ToLower(cmd)]
	return isControl
}

func splitLeadingSlashCommand(trimmed string) (cmd, args string, hasArgs bool) {
	rest := trimmed[1:]
	i := 0
	for i < len(rest) {
		r, size := utf8.DecodeRuneInString(rest[i:])
		if unicode.IsSpace(r) {
			if i == 0 {
				return "", "", false
			}
			return trimmed[:1+i], strings.TrimSpace(rest[i:]), true
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != ':' {
			// Another "/" (e.g. "/home/user/file") or punctuation means this is not a slash command.
			return "", "", false
		}
		i += size
	}
	if i == 0 {
		return "", "", false
	}
	return trimmed, "", false
}

func usablePreviewTitle(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" || IsSlashCommandTitle(trimmed) {
		return ""
	}
	return trimmed
}

// isManualTmuxSessionName determines whether a tmux session name was manually provided
// by the user rather than auto-incremented by default naming rules.
func isManualTmuxSessionName(sess tmux.Session, project, cwd, agentType, profileID string) bool {
	name := strings.TrimSpace(sess.Name)
	if name == "" {
		return false
	}

	origin := strings.TrimSpace(sess.NameOrigin)
	if strings.HasPrefix(origin, "manual:") {
		return true
	}
	if strings.HasPrefix(origin, "auto:") {
		recorded := strings.TrimSpace(strings.TrimPrefix(origin, "auto:"))
		// If the user later renamed an auto-named session directly via tmux CLI,
		// its current name diverges from the recorded auto name -> treat as manual.
		return recorded != "" && name != recorded
	}

	// Fallback heuristic when @agentmux_name_origin is unset (external sessions or
	// sessions created prior to tracking @agentmux_name_origin):
	// 1. Pure numeric names ("0", "1", ...) are tmux's own default session names.
	if isAllDigits(name) {
		return false
	}
	// 2. "<prefix>-<digits>" matching a known auto-naming prefix is treated as default.
	if prefix, ok := splitAutoNumericSuffix(name); ok {
		for _, cand := range autoNameCandidatePrefixes(project, sess.CCProject, cwd, agentType, profileID) {
			if cand != "" && strings.EqualFold(prefix, cand) {
				return false
			}
		}
	}
	return true
}

func autoNameCandidatePrefixes(project, ccProject, cwd, agentType, profileID string) []string {
	raw := []string{project, ccProject, agentType, profileID, "agentmux"}
	if cleanCWD := strings.TrimSpace(cwd); cleanCWD != "" {
		base := filepath.Base(filepath.Clean(cleanCWD))
		if base != "" && base != "/" && base != "." && base != "~" {
			raw = append(raw, base)
		}
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if sanitized := tmux.SanitizeSessionName(item); sanitized != "" {
			out = append(out, sanitized)
		}
	}
	return out
}

func splitAutoNumericSuffix(name string) (string, bool) {
	idx := strings.LastIndexByte(name, '-')
	if idx <= 0 || idx >= len(name)-1 {
		return "", false
	}
	if !isAllDigits(name[idx+1:]) {
		return "", false
	}
	return name[:idx], true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func resolveGhostTitle(s agentsview.Session, fallback string) string {
	if strings.TrimSpace(s.DisplayName) != "" {
		return strings.TrimSpace(s.DisplayName)
	}
	if fm := usablePreviewTitle(s.FirstMessage); fm != "" {
		return truncateRunes(fm, 60)
	}
	return fallback
}

func truncateRunes(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}

func mapAVAgentToType(avAgent string) string {
	switch avAgent {
	case "antigravity-cli", "agy":
		return "agy"
	case "claude-code", "claude":
		return "claude"
	case "codex", "codex-cli":
		return "codex"
	default:
		if avAgent != "" {
			return avAgent
		}
		return "other"
	}
}

func extractRawCIDFromAV(avID string) string {
	if idx := strings.Index(avID, ":"); idx >= 0 && idx+1 < len(avID) {
		return avID[idx+1:]
	}
	return avID
}

func defaultFallbackState(agentType string) string {
	switch agentType {
	case "agy", "claude", "codex":
		return state.StateIdle
	case "shell":
		return state.StateShell
	default:
		return state.StateOther
	}
}

func pruneDeadGhosts(nodes []*TreeNode) []*TreeNode {
	if nodes == nil {
		return make([]*TreeNode, 0)
	}
	kept := make([]*TreeNode, 0, len(nodes))
	for _, n := range nodes {
		n.Children = pruneDeadGhosts(n.Children)
		if n.Kind == "ghost" && len(n.Children) == 0 {
			continue
		}
		kept = append(kept, n)
	}
	return kept
}

func wouldCreateCycle(childKey, parentKey string, parentEdge map[string]string) bool {
	cur := parentKey
	visited := map[string]bool{childKey: true}
	for steps := 0; steps < 128 && cur != ""; steps++ {
		if visited[cur] {
			return true
		}
		visited[cur] = true
		cur = parentEdge[cur]
	}
	return false
}

func countUnreadRecursive(nodes []*TreeNode) int {
	total := 0
	for _, n := range nodes {
		if n.Kind == "live" && !n.Collapsed && (n.State == state.StateWaitingInput || n.State == state.StateDone || n.UnreadDone) {
			total++
		}
		total += countUnreadRecursive(n.Children)
	}
	return total
}

func collectProjects(reg *config.ProjectRegistry, roots, collapsed []*TreeNode) []string {
	seen := make(map[string]struct{})
	if reg != nil {
		for _, p := range reg.List() {
			if p.Name != "" {
				seen[p.Name] = struct{}{}
			}
		}
	}
	var walk func([]*TreeNode)
	walk = func(nodes []*TreeNode) {
		for _, n := range nodes {
			if n.Project != "" {
				seen[n.Project] = struct{}{}
			}
			walk(n.Children)
		}
	}
	walk(roots)
	walk(collapsed)

	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Slice(out, func(i, j int) bool { return NaturalLess(out[i], out[j]) })
	return out
}

// compareTreeNodes orders siblings: manually arranged nodes first, in that order, then
// the others by Title / TmuxSessionName in natural order. A live and an exited node
// compare the same way, so a session keeps its place when its terminal is destroyed.
func compareTreeNodes(a, b *TreeNode) bool {
	if a.manualPos != b.manualPos {
		if a.manualPos == 0 || b.manualPos == 0 {
			return b.manualPos == 0
		}
		return a.manualPos < b.manualPos
	}
	aLabel := a.Title
	if aLabel == "" {
		aLabel = a.TmuxSessionName
	}
	bLabel := b.Title
	if bLabel == "" {
		bLabel = b.TmuxSessionName
	}
	if aLabel != bLabel {
		return NaturalLess(aLabel, bLabel)
	}
	return NaturalLess(a.NodeKey, b.NodeKey)
}

func sortTreeRecursive(nodes []*TreeNode) {
	if len(nodes) == 0 {
		return
	}
	sort.SliceStable(nodes, func(i, j int) bool {
		return compareTreeNodes(nodes[i], nodes[j])
	})
	for _, n := range nodes {
		sortTreeRecursive(n.Children)
	}
}

func sortCollapsed(nodes []*TreeNode) {
	sort.SliceStable(nodes, func(i, j int) bool {
		if nodes[i].TmuxSessionName != nodes[j].TmuxSessionName {
			return NaturalLess(nodes[i].TmuxSessionName, nodes[j].TmuxSessionName)
		}
		if nodes[i].TmuxSessionID != nodes[j].TmuxSessionID {
			return NaturalLess(nodes[i].TmuxSessionID, nodes[j].TmuxSessionID)
		}
		return NaturalLess(nodes[i].NodeKey, nodes[j].NodeKey)
	})
}

// NaturalLess compares strings with embedded ASCII numbers ordered numerically
// (e.g. "proj-2" < "proj-10") using UTF-8 rune-aware case folding and
// overflow-free numeric comparison. It defines a strict total order over all strings.
func NaturalLess(a, b string) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da, db := isASCIIDigit(a[ia]), isASCIIDigit(b[ib])
		if da && db {
			endA := scanDigits(a, ia)
			endB := scanDigits(b, ib)
			if cmp := compareDigitRuns(a[ia:endA], b[ib:endB]); cmp != 0 {
				return cmp < 0
			}
			ia, ib = endA, endB
			continue
		}
		ra, sizeA := utf8.DecodeRuneInString(a[ia:])
		rb, sizeB := utf8.DecodeRuneInString(b[ib:])
		la := unicode.ToLower(ra)
		lb := unicode.ToLower(rb)
		if la != lb {
			return la < lb
		}
		ia += sizeA
		ib += sizeB
	}
	if ia < len(a) || ib < len(b) {
		return ia == len(a)
	}
	return a < b
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func scanDigits(s string, start int) int {
	end := start
	for end < len(s) && isASCIIDigit(s[end]) {
		end++
	}
	return end
}

// compareDigitRuns compares two non-empty ASCII digit runs numerically without
// integer overflow, breaking numerically equal ties by raw run length ("1" < "01").
func compareDigitRuns(a, b string) int {
	ta := strings.TrimLeft(a, "0")
	tb := strings.TrimLeft(b, "0")
	if len(ta) != len(tb) {
		if len(ta) < len(tb) {
			return -1
		}
		return 1
	}
	if ta != tb {
		if ta < tb {
			return -1
		}
		return 1
	}
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return 0
}
