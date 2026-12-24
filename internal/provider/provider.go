package provider

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/whr-pc/agentmux/internal/tmux"
)

type Profile struct {
	ID        string `json:"id"`                   // "agy", "agy2", "agy3", "agy4", "claude", "codex"
	Label     string `json:"label"`                // "agy", "agy2", ...
	AgentType string `json:"agent_type,omitempty"` // "agy", "claude", "codex", ...
	Color     string `json:"color"`                // "#1565C0", "#E65100", "#8E24AA", "#00838F", "#D97706", "#10B981"
	DataDir   string `json:"-"`
	Binary    string `json:"-"`
}

type DetectedSession struct {
	AgentType         string   // "agy" | "claude" | "codex" | "shell" | "other"
	Profile           *Profile // nil if N/A
	RawCID            string   // e.g. UUID from presence/<cid>.lock
	AVSessionID       string   // e.g. "antigravity-cli:<cid>" | "<cid>" | "codex:<cid>"
	Title             string   // Agent-derived explicit title (pbtxt / summaries.title / JSONL / rollout)
	FallbackTitle     string   // Low-priority preview fallback (AGY summaries.preview), below AV FirstMessage
	ParentAVSessionID string   // Locally detected native parent AV session ID (e.g. AGY parent_references)
	// SourceDir is the directory AgentsView has to watch to ingest this session
	// (Claude: <CLAUDE_CONFIG_DIR>/projects; AGY: the profile's data dir; Codex: <CODEX_HOME>/sessions). "" if unknown.
	SourceDir string

	// fp, retitle and resolveParent serve Registry.InspectPaneCached (R3-M-23):
	// the checks a cached detection must still pass, how to re-resolve its title
	// from the agent's own title sources without inspecting the pane again, and
	// how to lazily fill a missing local parent ID if the DB appeared after launch.
	fp            *detectionFingerprint
	retitle       func() (title, fallbackTitle string)
	resolveParent func() string
}

type LaunchRequest struct {
	ProfileID     string
	Mode          string // "direct" | "shell"
	ResumeCID     string // non-empty for Revive
	InitialPrompt string // non-empty when -i / --prompt-interactive should be used
	PrefillText   string // non-empty when interactive prompt should be prefilled without Enter
}

type LaunchPlan struct {
	ShellCommand string // command passed to tmux new-session; "" for plain shell
	PrefillText  string // text to type via tmux send-keys -l after startup delay (when not using -i)
}

type HookSignal struct {
	AgentType     string
	RawCID        string
	AVSessionID   string
	ProfileID     string
	EventName     string // normalized: "session_start"|"pre_invocation"|"pre_tool"|"post_tool"|"post_invocation"|"stop"|"session_end"
	ToolName      string
	WaitingHint   bool // true for ask_question / AskUserQuestion / ExitPlanMode / Stop error
	Detail        string
	CWD           string
	ErrorText     string
	Canceled      bool
	NotFullyIdle  bool // true when Stop fires while background tasks/subagents are still running (e.g. fullyIdle: false)
	TmuxPaneID    string
	TmuxSessionID string

	// PermissionRequest: the hook that reports a permission dialog the moment it opens.
	// DialogReminder: a notification about a dialog that has been open for a while, which
	// can arrive after it was answered (R4F-06).
	PermissionRequest bool
	DialogReminder    bool
}

type AgentProvider interface {
	Type() string
	MatchCommand(paneCmd string, panePID int) bool
	InspectPane(paneCmd string, panePID int, paneTitle string) (*DetectedSession, error)
	Profiles() []Profile
	BuildLaunchPlan(req LaunchRequest) (LaunchPlan, error)
	ParseHook(payload []byte) (*HookSignal, error)
}

// CIDProfileResolver is an optional interface implemented by providers that can
// locate which profile owns a historical conversation ID on local disk
// (for example, AGY checking <profileDir>/conversations/<cid>.db).
type CIDProfileResolver interface {
	ResolveProfileByCID(rawCID string) *Profile
}

// WrapResilientShell wraps an interactive launch command so that if the command
// exits with a non-zero status, the error code is printed and the user is
// dropped into their interactive shell instead of immediately closing the tmux pane.
func WrapResilientShell(innerCmd string) string {
	script := fmt.Sprintf(
		`%s; ret=$?; if [ $ret -ne 0 ]; then printf "\r\n[agentmux] exited with status %%d\r\n" "$ret"; exec "${SHELL:-/bin/zsh}"; fi`,
		innerCmd,
	)
	return "sh -lc " + tmux.ShellQuote(script)
}

type Registry struct {
	mu        sync.RWMutex
	providers []AgentProvider
	byType    map[string]AgentProvider

	// Pane detection cache of InspectPaneCached (R3-M-23).
	paneMu      sync.Mutex
	paneCache   map[string]paneCacheEntry
	paneSweptAt time.Time
	nowFn       func() time.Time
}

func NewRegistry(providers ...AgentProvider) *Registry {
	r := &Registry{
		byType: make(map[string]AgentProvider),
	}
	for _, p := range providers {
		r.Register(p)
	}
	return r
}

func (r *Registry) Register(p AgentProvider) {
	if p == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byType[p.Type()]; !exists {
		r.providers = append(r.providers, p)
	} else {
		for i, cur := range r.providers {
			if cur.Type() == p.Type() {
				r.providers[i] = p
				break
			}
		}
	}
	r.byType[p.Type()] = p
	r.invalidatePaneCache()
}

func (r *Registry) Get(agentType string) (AgentProvider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.byType[agentType]
	return p, ok
}

func (r *Registry) AllProfiles() []Profile {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Profile
	for _, p := range r.providers {
		agentType := p.Type()
		for _, prof := range p.Profiles() {
			if strings.TrimSpace(prof.AgentType) == "" {
				prof.AgentType = agentType
			}
			out = append(out, prof)
		}
	}
	return out
}

func (r *Registry) FindProfile(profileID string) (*Profile, bool) {
	if profileID == "" {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.providers {
		agentType := p.Type()
		for _, prof := range p.Profiles() {
			if prof.ID == profileID {
				cp := prof
				if strings.TrimSpace(cp.AgentType) == "" {
					cp.AgentType = agentType
				}
				return &cp, true
			}
		}
	}
	return nil, false
}

// ResolveProfileByCID queries the provider for agentType (when it implements
// CIDProfileResolver) to determine which local profile owns rawCID.
func (r *Registry) ResolveProfileByCID(agentType, rawCID string) (*Profile, bool) {
	if r == nil || strings.TrimSpace(agentType) == "" || strings.TrimSpace(rawCID) == "" {
		return nil, false
	}
	prov, ok := r.Get(agentType)
	if !ok || prov == nil {
		return nil, false
	}
	resolver, ok := prov.(CIDProfileResolver)
	if !ok {
		return nil, false
	}
	prof := resolver.ResolveProfileByCID(rawCID)
	if prof == nil {
		return nil, false
	}
	cp := *prof
	if strings.TrimSpace(cp.AgentType) == "" {
		cp.AgentType = prov.Type()
	}
	return &cp, true
}

func IsShellCommand(cmd string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(cmd)))
	base = strings.TrimPrefix(base, "-")
	switch base {
	case "zsh", "bash", "sh", "fish", "nu", "dash":
		return true
	default:
		return false
	}
}

func AgentPriority(agentType string) int {
	switch agentType {
	case "agy":
		return 30
	case "claude", "codex":
		return 20
	case "shell":
		return 2
	case "other":
		return 1
	default:
		return 0
	}
}

// paneMatchRank orders the providers matching one pane: matches on an interactive agent
// process before those on auxiliary processes only (`codex app-server`), then by the
// process's depth below the pane's root process.
type paneMatchRank struct {
	helper bool
	depth  int
}

func (r paneMatchRank) before(o paneMatchRank) bool {
	if r.helper != o.helper {
		return !r.helper
	}
	return r.depth < o.depth
}

// rankPaneMatch reports whether pv matches the pane and how near its best process is. The
// search ends at the depth where it could no longer beat nearest, the best match of the
// providers before (nil = none), which spares reading the rest of the process tree. The
// pane's current command alone, without a process to back it, is the weakest match.
func rankPaneMatch(pv procViewInspector, v *procView, paneCmd string, panePID int, nearest *paneMatchRank) (paneMatchRank, bool) {
	best := paneMatchRank{helper: true, depth: procMaxDepth + 1}
	found := false
	if panePID > 0 {
		for _, pid := range v.Descendants(panePID) { // breadth-first
			depth := v.Depth(panePID, pid)
			if nearest != nil && !nearest.helper && depth >= nearest.depth {
				break
			}
			agent, helper := pv.classifyProcIn(v, pid)
			if !agent {
				continue
			}
			if rank := (paneMatchRank{helper: helper, depth: depth}); !found || rank.before(best) {
				best, found = rank, true
			}
			if !helper {
				break
			}
		}
	}
	return best, found || pv.matchCommandIn(v, paneCmd, 0)
}

func (r *Registry) InspectPane(paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	r.mu.RLock()
	providers := append([]AgentProvider(nil), r.providers...)
	r.mu.RUnlock()

	// One procView per call: the match + inspect steps of all providers share the
	// pane's /proc reads instead of each walking the process tree again.
	views := procViewSet{}
	type match struct {
		p       AgentProvider
		rank    paneMatchRank
		inspect func() (*DetectedSession, error)
	}
	var (
		matches []match
		nearest *paneMatchRank
	)
	for _, p := range providers {
		if pv, ok := p.(procViewInspector); ok {
			v := views.get(pv.procRootDir())
			if rank, ok := rankPaneMatch(pv, v, paneCmd, panePID, nearest); ok {
				if nearest == nil || rank.before(*nearest) {
					nearest = &rank
				}
				matches = append(matches, match{p, rank, func() (*DetectedSession, error) { return pv.inspectPaneIn(v, paneCmd, panePID, paneTitle) }})
			}
		} else if p.MatchCommand(paneCmd, panePID) {
			matches = append(matches, match{p, paneMatchRank{}, func() (*DetectedSession, error) { return p.InspectPane(paneCmd, panePID, paneTitle) }})
		}
	}
	// R4-state-07: an agent may run another agent's CLI as a tool (`claude -p` inside
	// Codex), so the pane belongs to the match nearest to its root process. Equally near
	// matches keep the registration order.
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].rank.before(matches[j].rank) })
	for _, m := range matches {
		det, err := m.inspect()
		if err == nil && det != nil {
			if det.Profile != nil && strings.TrimSpace(det.Profile.AgentType) == "" {
				cp := *det.Profile
				cp.AgentType = m.p.Type()
				det.Profile = &cp
			}
			return det, nil
		}
	}

	if IsShellCommand(paneCmd) {
		return &DetectedSession{AgentType: "shell"}, nil
	}
	return &DetectedSession{AgentType: "other"}, nil
}
