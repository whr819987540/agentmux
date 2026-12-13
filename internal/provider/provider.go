package provider

import (
	"path/filepath"
	"strings"
	"sync"
)

type Profile struct {
	ID        string `json:"id"`                   // "agy", "agy2", "agy3", "agy4", "claude"
	Label     string `json:"label"`                // "agy", "agy2", ...
	AgentType string `json:"agent_type,omitempty"` // "agy", "claude", ...
	Color     string `json:"color"`                // "#1565C0", "#E65100", "#8E24AA", "#00838F"
	DataDir   string `json:"-"`
	Binary    string `json:"-"`
}

type DetectedSession struct {
	AgentType   string   // "agy" | "claude" | "shell" | "other"
	Profile     *Profile // nil if N/A
	RawCID      string   // e.g. UUID from presence/<cid>.lock
	AVSessionID string   // e.g. "antigravity-cli:<cid>"
	Title       string   // Agent-derived title (pbtxt / summaries db)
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

type Registry struct {
	mu        sync.RWMutex
	providers []AgentProvider
	byType    map[string]AgentProvider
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
	case "claude":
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

	for _, p := range providers {
		if p.MatchCommand(paneCmd, panePID) {
			det, err := p.InspectPane(paneCmd, panePID, paneTitle)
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
