package provider

import (
	"fmt"
	"path/filepath"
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

func (r *Registry) InspectPane(paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	r.mu.RLock()
	providers := append([]AgentProvider(nil), r.providers...)
	r.mu.RUnlock()

	// One procView per call: the match + inspect steps of all providers share the
	// pane's /proc reads instead of each walking the process tree again.
	views := procViewSet{}
	for _, p := range providers {
		var (
			matched bool
			inspect func() (*DetectedSession, error)
		)
		if pv, ok := p.(procViewInspector); ok {
			v := views.get(pv.procRootDir())
			matched = pv.matchCommandIn(v, paneCmd, panePID)
			inspect = func() (*DetectedSession, error) { return pv.inspectPaneIn(v, paneCmd, panePID, paneTitle) }
		} else {
			matched = p.MatchCommand(paneCmd, panePID)
			inspect = func() (*DetectedSession, error) { return p.InspectPane(paneCmd, panePID, paneTitle) }
		}
		if matched {
			det, err := inspect()
			if err == nil && det != nil {
				if det.Profile != nil && strings.TrimSpace(det.Profile.AgentType) == "" {
					cp := *det.Profile
					cp.AgentType = p.Type()
					det.Profile = &cp
				}
				return det, nil
			}
		}
	}

	if IsShellCommand(paneCmd) {
		return &DetectedSession{AgentType: "shell"}, nil
	}
	return &DetectedSession{AgentType: "other"}, nil
}
