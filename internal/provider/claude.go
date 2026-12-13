package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/whr-pc/agentmux/internal/tmux"
)

var claudeCmdRe = regexp.MustCompile(`^(re)?claude$`)

type ClaudeProvider struct {
	procRoot string
	binary   string
}

func NewClaudeProvider(procRoot string) *ClaudeProvider {
	if procRoot == "" {
		procRoot = "/proc"
	}
	return &ClaudeProvider{
		procRoot: filepath.Clean(procRoot),
		binary:   "claude",
	}
}

func (p *ClaudeProvider) Type() string { return "claude" }

func (p *ClaudeProvider) Profiles() []Profile {
	return []Profile{
		{
			ID:        "claude",
			Label:     "claude",
			AgentType: "claude",
			Color:     "#D97706",
			Binary:    p.binary,
		},
	}
}

func (p *ClaudeProvider) MatchCommand(paneCmd string, panePID int) bool {
	if claudeCmdRe.MatchString(strings.TrimSpace(paneCmd)) {
		return true
	}
	if panePID <= 0 {
		return false
	}
	pids := collectDescendantPIDs(p.procRoot, panePID, procMaxDepth, procMaxVisitedPIDs)
	for _, pid := range pids {
		comm := readProcComm(p.procRoot, pid)
		if IsShellCommand(comm) {
			continue
		}
		if claudeCmdRe.MatchString(comm) {
			return true
		}
		args := readProcCmdline(p.procRoot, pid)
		if len(args) > 0 {
			base := filepath.Base(args[0])
			if !IsShellCommand(base) && claudeCmdRe.MatchString(base) {
				return true
			}
		}
	}
	return false
}

func (p *ClaudeProvider) InspectPane(paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	prof := p.Profiles()[0]
	det := &DetectedSession{
		AgentType: "claude",
		Profile:   &prof,
	}
	if strings.TrimSpace(paneTitle) != "" && !IsShellCommand(paneTitle) {
		det.Title = strings.TrimSpace(paneTitle)
	}
	return det, nil
}

func (p *ClaudeProvider) BuildLaunchPlan(req LaunchRequest) (LaunchPlan, error) {
	if req.ResumeCID != "" {
		inner := p.binary + " --resume " + tmux.ShellQuote(req.ResumeCID)
		return LaunchPlan{ShellCommand: wrapResilientShell(inner)}, nil
	}
	if req.Mode == "shell" {
		prefill := req.PrefillText
		if prefill == "" {
			prefill = req.InitialPrompt
		}
		if prefill != "" {
			return LaunchPlan{PrefillText: p.binary + " " + tmux.ShellQuote(prefill)}, nil
		}
		return LaunchPlan{}, nil
	}

	inner := p.binary
	if req.InitialPrompt != "" {
		inner = p.binary + " " + tmux.ShellQuote(req.InitialPrompt)
	}
	plan := LaunchPlan{ShellCommand: wrapResilientShell(inner)}
	if req.InitialPrompt == "" && req.PrefillText != "" {
		plan.PrefillText = req.PrefillText
	}
	return plan, nil
}

func (p *ClaudeProvider) ParseHook(payload []byte) (*HookSignal, error) {
	if len(bytes.TrimSpace(payload)) == 0 {
		return nil, errors.New("empty claude hook payload")
	}
	var raw struct {
		HookEventName        string         `json:"hook_event_name"`
		EventCamel           string         `json:"hookEventName"`
		SessionID            string         `json:"session_id"`
		CWD                  string         `json:"cwd"`
		ToolName             string         `json:"tool_name"`
		ToolInput            map[string]any `json:"tool_input"`
		Message              string         `json:"message"`
		NotificationType     string         `json:"notification_type"`
		StopReason           string         `json:"stop_reason"`
		Error                any            `json:"error"`
		ErrorDetails         string         `json:"error_details"`
		LastAssistantMessage string         `json:"last_assistant_message"`
		BackgroundTasks      []any          `json:"background_tasks"`
		SessionCrons         []any          `json:"session_crons"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("parse claude hook payload: %w", err)
	}

	ev := firstNonEmpty(raw.HookEventName, raw.EventCamel)
	sig := &HookSignal{
		AgentType: "claude",
		RawCID:    raw.SessionID,
		ProfileID: "claude",
		ToolName:  raw.ToolName,
		CWD:       raw.CWD,
	}
	if raw.SessionID != "" {
		sig.AVSessionID = "claude-code:" + raw.SessionID
	}

	switch ev {
	case "SessionStart":
		sig.EventName = "session_start"
	case "PreToolUse":
		sig.EventName = "pre_tool"
		if isAGYWaitingTool(raw.ToolName) {
			sig.WaitingHint = true
			sig.Detail = extractToolDetail(raw.ToolName, raw.ToolInput)
		}
	case "PostToolUse":
		sig.EventName = "post_tool"
	case "Notification":
		ntype := strings.TrimSpace(raw.NotificationType)
		switch ntype {
		case "", "permission_prompt", "elicitation_dialog", "idle_prompt":
			sig.EventName = "pre_tool"
			sig.WaitingHint = true
			sig.Detail = raw.Message
		default:
			// Ignore non-actionable informational notifications (e.g. auth_success, quota_*)
			sig.EventName = ""
		}
	case "Stop":
		sig.EventName = "stop"
		if len(raw.BackgroundTasks) > 0 || len(raw.SessionCrons) > 0 {
			sig.NotFullyIdle = true
		}
	case "StopFailure":
		sig.EventName = "stop"
		sig.WaitingHint = true
		errText := firstNonEmpty(extractErrorText(raw.Error), raw.ErrorDetails, raw.LastAssistantMessage, "Stopped with error")
		sig.ErrorText = errText
		sig.Detail = errText
	default:
		return nil, fmt.Errorf("unknown claude hook event %q", ev)
	}

	return sig, nil
}
