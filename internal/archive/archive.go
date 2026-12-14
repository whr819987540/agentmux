// Package archive keeps a persistent record of every tmux session AgentMux has
// seen (the session_archive table) and decides how archived sessions end and how
// lost ones are restored (R2-F-01).
//
// Every poll the archiver records what it sees. A session that disappears is never
// deleted, only re-classified, and only after a fresh tmux probe confirms it:
//
//   - lost:   tmux explicitly reports that no server runs (tmux.IsNoServerRunning);
//     the session can be restored.
//   - exited: the server still runs but the session is gone.
//   - killed: the session was destroyed from the AgentMux UI (recorded by the kill
//     handler); it is never offered for restore.
//
// Timeouts and any other tmux error leave the record active, so a hung tmux server
// or an AgentMux restart can never produce false "lost" records.
package archive

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	// DefaultRetention is how long ended records (lost, exited, killed, restored,
	// dismissed) are kept before they are pruned.
	DefaultRetention = 30 * 24 * time.Hour

	pruneInterval = time.Hour
	// refreshInterval re-writes an unchanged live session at most this often, to keep
	// last_seen_at reasonably fresh without a database write on every 2 s poll.
	refreshInterval = 5 * time.Minute
	probeTimeout    = 5 * time.Second
)

// Restore kinds.
const (
	// RestoreResume: an AGY / Claude conversation resumed with "--resume <cid>" under
	// the recorded account. The original command (which may carry an initial
	// prompt) is never replayed.
	RestoreResume = "resume"
	// RestoreFreshAgent: an AGY / Claude session without a recorded conversation ID;
	// the agent is started again under the recorded account, without any prompt.
	RestoreFreshAgent = "fresh_agent"
	// RestoreShell: shell / other sessions get a fresh shell in the recorded working
	// directory. The original command is shown for reference only.
	RestoreShell = "shell"
)

// Observation is one live tmux session as seen by a poll.
type Observation struct {
	Session store.SessionArchive
	// PanePID is the agent pane's root process; its /proc cmdline is recorded as the
	// reference launch command of sessions AgentMux did not create.
	PanePID int
}

type observationKey struct {
	name, origin, ccProject, project, cwd string
	agentType, profileID, avID, rawCID    string
	hidden                                bool
}

func keyOf(a store.SessionArchive) observationKey {
	return observationKey{
		name: a.SessionName, origin: a.NameOrigin, ccProject: a.CCProject, project: a.Project, cwd: a.CWD,
		agentType: a.AgentType, profileID: a.ProfileID, avID: a.AVSessionID, rawCID: a.RawCID,
		hidden: a.Hidden,
	}
}

type cacheEntry struct {
	key       observationKey
	writtenAt time.Time
}

// Options configures an Archiver.
type Options struct {
	Store    *store.Store
	Prober   tmux.ServerProber
	Registry *provider.Registry
	// Retention overrides DefaultRetention when > 0.
	Retention time.Duration
	// OnChange is called (outside the archiver lock) when sessions became lost, so
	// the UI can refresh its recoverable list.
	OnChange func(reason string)
}

// Archiver records live sessions and classifies vanished ones.
type Archiver struct {
	store     *store.Store
	prober    tmux.ServerProber
	registry  *provider.Registry
	retention time.Duration
	onChange  func(reason string)

	nowFn       func() time.Time
	readCmdline func(pid int) string

	mu          sync.Mutex
	cache       map[store.TmuxIdentity]cacheEntry
	lastPrune   time.Time
	startupDone bool
	onStartup   func()
	lastErrLog  time.Time
}

// New returns an Archiver. A nil store makes every method a no-op.
func New(opts Options) *Archiver {
	retention := opts.Retention
	if retention <= 0 {
		retention = DefaultRetention
	}
	return &Archiver{
		store:       opts.Store,
		prober:      opts.Prober,
		registry:    opts.Registry,
		retention:   retention,
		onChange:    opts.OnChange,
		nowFn:       time.Now,
		readCmdline: ReadProcCmdline,
		cache:       make(map[store.TmuxIdentity]cacheEntry),
	}
}

// SetNowFunc overrides the clock (tests).
func (a *Archiver) SetNowFunc(fn func() time.Time) {
	if a == nil || fn == nil {
		return
	}
	a.mu.Lock()
	a.nowFn = fn
	a.mu.Unlock()
}

// SetCmdlineReader overrides how a pane's launch command is read (tests).
func (a *Archiver) SetCmdlineReader(fn func(pid int) string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.readCmdline = fn
	a.mu.Unlock()
}

// SetOnStartupReconciled registers fn to run (in its own goroutine) once, after the
// first poll since AgentMux started whose vanished sessions could all be
// classified. The server uses it for the auto-restore-on-startup preference.
func (a *Archiver) SetOnStartupReconciled(fn func()) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.onStartup = fn
	a.mu.Unlock()
}

// Registry returns the provider registry used to plan restores.
func (a *Archiver) Registry() *provider.Registry {
	if a == nil {
		return nil
	}
	return a.registry
}

func (a *Archiver) now() time.Time {
	if a.nowFn != nil {
		return a.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (a *Archiver) logErr(format string, args ...any) {
	now := time.Now()
	if now.Sub(a.lastErrLog) < 30*time.Second {
		return
	}
	a.lastErrLog = now
	log.Printf("session archive: "+format, args...)
}

// Observe records one successful poll of the tmux server. live must be the complete
// list of sessions the poll saw; call it only when listing tmux succeeded. Active
// records missing from live are re-checked with a fresh probe and marked lost or
// exited (see the package documentation). It reports whether any record became lost.
func (a *Archiver) Observe(ctx context.Context, live []Observation) bool {
	if a == nil || a.store == nil {
		return false
	}
	a.mu.Lock()
	now := a.now()
	seen := make(map[store.TmuxIdentity]bool, len(live))
	for _, obs := range live {
		row := obs.Session
		if strings.TrimSpace(row.TmuxSessionID) == "" {
			continue
		}
		if row.AgentType == "" {
			row.AgentType = "other"
		}
		id := row.Identity()
		seen[id] = true
		key := keyOf(row)
		entry, cached := a.cache[id]
		if cached && entry.key == key && now.Sub(entry.writtenAt) < refreshInterval {
			continue
		}
		if !cached && row.LaunchCommand == "" && obs.PanePID > 0 && a.readCmdline != nil {
			row.LaunchCommand = a.readCmdline(obs.PanePID)
		}
		if err := a.store.ObserveArchiveSession(ctx, row, now); err != nil {
			a.logErr("record %s: %v", row.TmuxSessionID, err)
			continue
		}
		a.cache[id] = cacheEntry{key: key, writtenAt: now}
	}
	for id := range a.cache {
		if !seen[id] {
			delete(a.cache, id)
		}
	}

	becameLost, startupFn := a.reconcileLocked(ctx, seen, now)

	if now.Sub(a.lastPrune) >= pruneInterval {
		a.lastPrune = now
		if _, err := a.store.PruneSessionArchive(ctx, now.Add(-a.retention)); err != nil {
			a.logErr("prune: %v", err)
		}
	}
	onChange := a.onChange
	a.mu.Unlock()

	if becameLost && onChange != nil {
		onChange("sessions_lost")
	}
	if startupFn != nil {
		go startupFn()
	}
	return becameLost
}

// reconcileLocked classifies active records that the poll did not see. It returns
// whether any became lost, and the startup callback when this was the first
// complete reconciliation since the archiver was created.
func (a *Archiver) reconcileLocked(ctx context.Context, seen map[store.TmuxIdentity]bool, now time.Time) (bool, func()) {
	active, err := a.store.ListSessionArchive(ctx, store.ArchiveActive)
	if err != nil {
		a.logErr("list active: %v", err)
		return false, nil
	}
	var missing []store.SessionArchive
	for _, row := range active {
		if !seen[row.Identity()] {
			missing = append(missing, row)
		}
	}
	if len(missing) == 0 {
		return false, a.finishStartupLocked()
	}
	if a.prober == nil {
		return false, nil
	}

	// Re-check with a fresh probe instead of trusting the (possibly stale) poll: a
	// session created after the poll read tmux must not be marked exited, and only
	// tmux's explicit "no server running" may mark sessions lost.
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeTimeout)
	probe, err := a.prober.ProbeServer(probeCtx)
	cancel()
	if err != nil {
		if !tmux.LogIfTimeout("session archive", err) {
			a.logErr("probe tmux server: %v", err)
		}
		return false, nil
	}

	becameLost := false
	for _, row := range missing {
		var status, reason string
		switch {
		case !probe.Running:
			status, reason = store.ArchiveLost, "tmux server not running"
		case probe.Has(row.TmuxSessionID, row.TmuxCreatedAt):
			continue
		default:
			status, reason = store.ArchiveExited, "tmux session ended"
		}
		changed, err := a.store.MarkSessionArchiveEnded(ctx, row.ID, status, reason, now)
		if err != nil {
			a.logErr("mark %s %s: %v", row.TmuxSessionID, status, err)
			continue
		}
		if changed && status == store.ArchiveLost {
			becameLost = true
		}
	}
	return becameLost, a.finishStartupLocked()
}

func (a *Archiver) finishStartupLocked() func() {
	if a.startupDone {
		return nil
	}
	a.startupDone = true
	return a.onStartup
}

// RecoverableSession is a lost archived session as offered for restore.
type RecoverableSession struct {
	ID                int64  `json:"id"`
	TmuxSessionID     string `json:"tmux_session_id"`
	TmuxCreatedAt     int64  `json:"tmux_created_at"`
	SessionName       string `json:"session_name"`
	Project           string `json:"project"`
	CWD               string `json:"cwd"`
	AgentType         string `json:"agent_type"`
	ProfileID         string `json:"profile_id"`
	ProfileDetected   bool   `json:"profile_detected"`
	AVSessionID       string `json:"av_session_id,omitempty"`
	RawCID            string `json:"raw_cid,omitempty"`
	Hidden            bool   `json:"hidden"`
	ParentAVSessionID string `json:"parent_av_session_id,omitempty"`
	// LaunchCommand is the original command, for reference only: restores never run it.
	LaunchCommand string `json:"launch_command,omitempty"`
	LaunchSource  string `json:"launch_source,omitempty"`
	// RestoreKind / RestoreCommand describe what a restore will do (see PlanRestore).
	RestoreKind    string `json:"restore_kind"`
	RestoreCommand string `json:"restore_command,omitempty"`
	FirstSeenAt    string `json:"first_seen_at"`
	LastSeenAt     string `json:"last_seen_at"`
	LostAt         string `json:"lost_at"`
}

// Recoverable lists the lost sessions, oldest first, with a preview of how each
// will be restored. It never fails: errors yield an empty list.
func (a *Archiver) Recoverable(ctx context.Context) []RecoverableSession {
	out := []RecoverableSession{}
	if a == nil || a.store == nil {
		return out
	}
	rows, err := a.store.ListSessionArchive(ctx, store.ArchiveLost)
	if err != nil {
		return out
	}
	for _, row := range rows {
		out = append(out, ToRecoverable(row, a.registry))
	}
	return out
}

// ToRecoverable converts a lost archive row into its API form. The profile is not
// resolved on disk here (that happens when the restore runs).
func ToRecoverable(row store.SessionArchive, reg *provider.Registry) RecoverableSession {
	plan, _ := PlanRestore(row, reg, PlanOptions{})
	return RecoverableSession{
		ID:                row.ID,
		TmuxSessionID:     row.TmuxSessionID,
		TmuxCreatedAt:     row.TmuxCreatedAt,
		SessionName:       row.SessionName,
		Project:           row.Project,
		CWD:               row.CWD,
		AgentType:         row.AgentType,
		ProfileID:         plan.ProfileID,
		ProfileDetected:   plan.ProfileDetected,
		AVSessionID:       row.AVSessionID,
		RawCID:            row.RawCID,
		Hidden:            row.Hidden,
		ParentAVSessionID: row.ParentAVSessionID,
		LaunchCommand:     row.LaunchCommand,
		LaunchSource:      row.LaunchSource,
		RestoreKind:       plan.Kind,
		RestoreCommand:    plan.Display,
		FirstSeenAt:       row.FirstSeenAt,
		LastSeenAt:        row.LastSeenAt,
		LostAt:            row.EndedAt,
	}
}

// PlanOptions tunes PlanRestore.
type PlanOptions struct {
	// ProfileOverride is a profile chosen by the user for this restore.
	ProfileOverride string
	// ResolveProfileOnDisk asks the AGY provider which local profile owns the
	// conversation (the revive logic of #34). It reads the disk, so previews skip it.
	ResolveProfileOnDisk bool
}

// RestorePlan says how an archived session is brought back.
type RestorePlan struct {
	Kind      string
	AgentType string
	ProfileID string
	// ProfileDetected is true when the account is known (detected while the session
	// ran, chosen by the user, or resolved on disk) rather than a default.
	ProfileDetected bool
	LaunchMode      string
	ResumeCID       string
	// ShellCommand / PrefillText come from the provider's BuildLaunchPlan; both are
	// empty for RestoreShell (plain shell).
	ShellCommand string
	PrefillText  string
	// Display is a short human-readable form of what will run ("" for a shell).
	Display string
}

// IsAgentType reports whether agentType is an agent AgentMux can resume.
func IsAgentType(agentType string) bool {
	return agentType == "agy" || agentType == "claude"
}

// ResumeCID returns the raw conversation ID to resume for row ("" if unknown).
func ResumeCID(row store.SessionArchive) string {
	cid := strings.TrimSpace(row.RawCID)
	if cid == "" {
		av := strings.TrimPrefix(strings.TrimSpace(row.AVSessionID), "av:")
		if idx := strings.Index(av, ":"); idx >= 0 {
			av = av[idx+1:]
		}
		cid = strings.TrimSpace(av)
	}
	if row.AgentType == "claude" {
		cid = strings.TrimPrefix(cid, "claude-code:")
	}
	return cid
}

func profileMatchesAgent(reg *provider.Registry, profileID, agentType string) bool {
	if profileID == "" {
		return false
	}
	if reg == nil {
		return (agentType == "claude") == (profileID == "claude")
	}
	prof, ok := reg.FindProfile(profileID)
	if !ok || prof == nil {
		return false
	}
	pt := strings.TrimSpace(prof.AgentType)
	return pt == "" || pt == agentType
}

// PlanRestore decides how row is restored:
//
//   - agy / claude with a conversation ID: "<agent> --resume <cid>" under the
//     recorded profile (the provider's ResumeCID launch branch). The original
//     launch command is never replayed, so an initial prompt is not sent again.
//   - agy / claude without a conversation ID: the agent alone, no prompt.
//   - anything else: a fresh shell; the original command is only for reference.
func PlanRestore(row store.SessionArchive, reg *provider.Registry, opts PlanOptions) (RestorePlan, error) {
	agentType := strings.TrimSpace(row.AgentType)
	if !IsAgentType(agentType) {
		return RestorePlan{Kind: RestoreShell, AgentType: agentType, LaunchMode: "direct"}, nil
	}

	plan := RestorePlan{AgentType: agentType, LaunchMode: "direct", ResumeCID: ResumeCID(row)}
	if row.LaunchMode == "shell" && plan.ResumeCID != "" {
		plan.LaunchMode = "shell"
	}

	override := strings.TrimSpace(opts.ProfileOverride)
	switch {
	case override != "" && profileMatchesAgent(reg, override, agentType):
		plan.ProfileID, plan.ProfileDetected = override, true
	case agentType == "agy" && opts.ResolveProfileOnDisk && plan.ResumeCID != "" && reg != nil:
		if prof, ok := reg.ResolveProfileByCID("agy", plan.ResumeCID); ok && prof != nil && prof.ID != "" {
			plan.ProfileID, plan.ProfileDetected = prof.ID, true
		}
	}
	if plan.ProfileID == "" && strings.TrimSpace(row.ProfileID) != "" {
		plan.ProfileID, plan.ProfileDetected = strings.TrimSpace(row.ProfileID), true
	}
	if plan.ProfileID == "" {
		plan.ProfileID = agentType
	}

	req := provider.LaunchRequest{ProfileID: plan.ProfileID, Mode: plan.LaunchMode}
	if plan.ResumeCID != "" {
		plan.Kind = RestoreResume
		req.ResumeCID = plan.ResumeCID
		plan.Display = displayBinary(agentType, plan.ProfileID) + " --resume " + tmux.ShellQuote(plan.ResumeCID)
	} else {
		plan.Kind = RestoreFreshAgent
		plan.Display = displayBinary(agentType, plan.ProfileID)
	}
	if reg == nil {
		return plan, fmt.Errorf("no provider registry to launch %s", agentType)
	}
	prov, ok := reg.Get(agentType)
	if !ok || prov == nil {
		return plan, fmt.Errorf("no provider for agent type %q", agentType)
	}
	lp, err := prov.BuildLaunchPlan(req)
	if err != nil {
		return plan, err
	}
	plan.ShellCommand = lp.ShellCommand
	plan.PrefillText = lp.PrefillText
	return plan, nil
}

func displayBinary(agentType, profileID string) string {
	if agentType == "claude" {
		return "claude"
	}
	if profileID != "" {
		return profileID
	}
	return agentType
}

// NameIsManual reports whether row's session name was chosen by the user (as
// opposed to an auto-incremented "<project>-N" default), following
// @agentmux_name_origin and, when that is unset, the tree's naming heuristic.
func NameIsManual(row store.SessionArchive) bool {
	name := strings.TrimSpace(row.SessionName)
	if name == "" {
		return false
	}
	origin := strings.TrimSpace(row.NameOrigin)
	if strings.HasPrefix(origin, "manual:") {
		return true
	}
	if rec, ok := strings.CutPrefix(origin, "auto:"); ok {
		rec = strings.TrimSpace(rec)
		return rec != "" && rec != name
	}
	if isAllDigits(name) {
		return false
	}
	idx := strings.LastIndexByte(name, '-')
	if idx > 0 && idx < len(name)-1 && isAllDigits(name[idx+1:]) {
		prefix := name[:idx]
		for _, cand := range []string{row.Project, row.CCProject, row.AgentType, row.ProfileID, "agentmux", filepath.Base(filepath.Clean(row.CWD))} {
			if c := tmux.SanitizeSessionName(cand); c != "" && strings.EqualFold(c, prefix) {
				return false
			}
		}
	}
	return true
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

// ReadProcCmdline returns /proc/<pid>/cmdline as a shell-like string ("" on any error).
func ReadProcCmdline(pid int) string {
	if pid <= 0 {
		return ""
	}
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(data) == 0 {
		return ""
	}
	return FormatArgv(strings.Split(strings.TrimRight(string(data), "\x00"), "\x00"))
}

// FormatArgv joins argv for display, quoting arguments that need it.
func FormatArgv(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, arg := range argv {
		if arg != "" && strings.IndexFunc(arg, func(r rune) bool {
			return !(r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '=' || r == '@' || r == ',' || r == '+' ||
				(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'))
		}) < 0 {
			parts = append(parts, arg)
			continue
		}
		parts = append(parts, tmux.ShellQuote(arg))
	}
	return strings.Join(parts, " ")
}
