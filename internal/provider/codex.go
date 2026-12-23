package provider

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	// CodexColor is the default badge/profile color for OpenAI Codex sessions.
	CodexColor = "#10B981"

	codexTitleDBMinRefresh  = 10 * time.Second
	codexTitleCacheIdleTTL  = 10 * time.Minute
	codexTitleCacheLimit    = 512
	codexRolloutHeadMaxLine = 512 << 10
	codexRolloutScanLines   = 80
)

var (
	codexCmdRe               = regexp.MustCompile(`^codex$`)
	codexScriptRe            = regexp.MustCompile(`^codex(\.(m?js|cjs|ts))?$`)
	codexUUIDPattern         = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	codexCIDPattern          = codexUUIDPattern + `(?:_` + codexUUIDPattern + `)?`
	codexUUIDRe              = regexp.MustCompile(`^` + codexUUIDPattern + `$`)
	codexCIDRe               = regexp.MustCompile(`^` + codexCIDPattern + `$`)
	codexRevertPageIDRe      = regexp.MustCompile(`^(` + codexUUIDPattern + `)_` + codexUUIDPattern + `$`)
	codexRolloutFileIDRe     = regexp.MustCompile(`rollout-.*-(` + codexCIDPattern + `)\.jsonl(?:\.zst)?$`)
	codexStateDBNameRe       = regexp.MustCompile(`^state_(\d+)\.sqlite$`)
	codexGoalContextSourceRe = regexp.MustCompile(`\bsource\s*=\s*(?:"goal"|'goal')`)

	// codexHelperSubcmds are non-interactive or auxiliary Codex CLI subcommands
	// that may live alongside or under an interactive session. Interactive
	// candidates (bare `codex`, `codex resume`, `codex fork`, `codex agents`)
	// always take precedence over helpers in InspectPane.
	codexHelperSubcmds = map[string]struct{}{
		"exec":             {},
		"e":                {},
		"review":           {},
		"login":            {},
		"logout":           {},
		"mcp":              {},
		"plugin":           {},
		"app-server":       {},
		"remote-control":   {},
		"completion":       {},
		"update":           {},
		"doctor":           {},
		"sandbox":          {},
		"debug":            {},
		"apply":            {},
		"a":                {},
		"queue":            {},
		"archive":          {},
		"delete":           {},
		"migrate-rollouts": {},
		"migrate-nfs-db":   {},
		"unarchive":        {},
		"cloud":            {},
		"exec-server":      {},
		"features":         {},
		"help":             {},
	}

	// codexValueFlags are CLI options that consume the next argv token when
	// written without "=".
	codexValueFlags = map[string]struct{}{
		"-c": {}, "--config": {},
		"-i": {}, "--image": {},
		"-m": {}, "--model": {},
		"-p": {}, "--profile": {},
		"-s": {}, "--sandbox": {},
		"-a": {}, "--ask-for-approval": {},
		"-C": {}, "--cd": {},
		"--add-dir":        {},
		"--local-provider": {},
		"--enable":         {},
		"--disable":        {},
	}
)

// CodexOptions configures CodexProvider.
type CodexOptions struct {
	ProcRoot  string
	CodexHome string
	Binary    string
}

type codexIndexCacheEntry struct {
	stamp  fileStamp
	titles map[string]string
}

type codexTitleCacheEntry struct {
	indexStamp   fileStamp
	dbStamp      fileStamp
	walStamp     fileStamp
	rolloutStamp fileStamp
	title        string
	resolvedAt   time.Time
	usedAt       time.Time
}

// CodexProvider detects, launches, and parses hooks for OpenAI Codex CLI.
type CodexProvider struct {
	procRoot         string
	defaultCodexHome string
	binary           string
	nowFn            func() time.Time

	cacheMu    sync.Mutex
	indexCache map[string]codexIndexCacheEntry
	titleCache map[string]codexTitleCacheEntry
	metaCache  map[string]codexRolloutMeta // by rollout path
}

func NewCodexProvider(procRoot string) *CodexProvider {
	return NewCodexProviderWithOptions(CodexOptions{ProcRoot: procRoot})
}

func NewCodexProviderWithOptions(opts CodexOptions) *CodexProvider {
	procRoot := opts.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	codexHome := strings.TrimSpace(opts.CodexHome)
	if codexHome == "" {
		if env := strings.TrimSpace(os.Getenv("CODEX_HOME")); env != "" {
			codexHome = expandCodexPath(env)
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			codexHome = filepath.Clean(filepath.Join(home, ".codex"))
		}
	} else {
		codexHome = expandCodexPath(codexHome)
	}
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "codex"
	}
	return &CodexProvider{
		procRoot:         procRoot,
		defaultCodexHome: codexHome,
		binary:           binary,
		indexCache:       make(map[string]codexIndexCacheEntry),
		titleCache:       make(map[string]codexTitleCacheEntry),
	}
}

func (p *CodexProvider) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *CodexProvider) Type() string { return "codex" }

func (p *CodexProvider) Profiles() []Profile {
	return []Profile{
		{
			ID:        "codex",
			Label:     "codex",
			AgentType: "codex",
			Color:     CodexColor,
			DataDir:   p.defaultCodexHome,
			Binary:    p.binary,
		},
	}
}

func (p *CodexProvider) procRootDir() string { return p.procRoot }

func (p *CodexProvider) MatchCommand(paneCmd string, panePID int) bool {
	return p.matchCommandIn(newProcView(p.procRoot), paneCmd, panePID)
}

func (p *CodexProvider) matchCommandIn(v *procView, paneCmd string, panePID int) bool {
	if codexCmdRe.MatchString(strings.TrimSpace(paneCmd)) {
		return true
	}
	if panePID <= 0 {
		return false
	}
	for _, pid := range v.Descendants(panePID) {
		if isCodexProcess(v, pid) {
			return true
		}
	}
	return false
}

func (p *CodexProvider) classifyProcIn(v *procView, pid int) (agent, helper bool) {
	if !isCodexProcess(v, pid) {
		return false, false
	}
	switch codexSubcommand(v, pid) {
	case "exec", "e", "review":
		return true, false // non-interactive, but an agent at work
	}
	return true, isCodexHelperProcess(v, pid)
}

func (p *CodexProvider) InspectPane(paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	return p.inspectPaneIn(newProcView(p.procRoot), paneCmd, panePID, paneTitle)
}

func (p *CodexProvider) inspectPaneIn(v *procView, paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	prof := p.Profiles()[0]
	det := &DetectedSession{
		AgentType: "codex",
		Profile:   &prof,
	}

	var (
		matchedCID         string
		matchedPID         int
		matchedCodexHome   string
		matchedCWD         string
		matchedRolloutPath string
		matchedFDLinks     []linkStamp
	)

	if panePID > 0 {
		pids := v.Descendants(panePID)
		var interactivePIDs []int
		var helperPIDs []int
		for _, pid := range pids {
			if !isCodexProcess(v, pid) {
				continue
			}
			if isCodexHelperProcess(v, pid) {
				helperPIDs = append(helperPIDs, pid)
			} else {
				interactivePIDs = append(interactivePIDs, pid)
			}
		}
		candidatePIDs := interactivePIDs
		if len(candidatePIDs) == 0 {
			candidatePIDs = helperPIDs
		}

		type codexCandidate struct {
			pid       int
			codexHome string
			procCWD   string
		}
		candidates := make([]codexCandidate, 0, len(candidatePIDs))
		for _, pid := range candidatePIDs {
			candidates = append(candidates, codexCandidate{
				pid:       pid,
				codexHome: p.resolveCodexHome(pid),
				procCWD:   readProcCWD(p.procRoot, pid),
			})
		}

		// P1a: /proc/<pid>/fd symlinks pointing to an open rollout JSONL file.
		// Live Codex keeps its active rollout transcript open while running.
		for _, cand := range candidates {
			if cid, rolloutPath, links := p.inspectProcCodexFD(cand.pid); cid != "" {
				matchedCID = cid
				matchedPID = cand.pid
				matchedCodexHome = cand.codexHome
				matchedCWD = cand.procCWD
				matchedRolloutPath = rolloutPath
				matchedFDLinks = links
				break
			}
		}

		// P1b: CODEX_THREAD_ID environment variable (set in some Codex launch paths).
		if matchedCID == "" {
			for _, cand := range candidates {
				if envID := NormalizeCodexCID(readProcEnvVar(p.procRoot, cand.pid, "CODEX_THREAD_ID")); codexCIDRe.MatchString(envID) {
					matchedCID = envID
					matchedPID = cand.pid
					matchedCodexHome = cand.codexHome
					matchedCWD = cand.procCWD
					break
				}
			}
		}

		// P2: /proc/<pid>/cmdline (`codex resume <uuid>` — ignores `codex fork`).
		if matchedCID == "" {
			for _, cand := range candidates {
				if cid := extractCodexCmdlineCID(v.Cmdline(cand.pid)); cid != "" {
					matchedCID = cid
					matchedPID = cand.pid
					matchedCodexHome = cand.codexHome
					matchedCWD = cand.procCWD
					break
				}
			}
		}

		// A TUI attached to the shared daemon has no rollout descriptor of its own
		// (R4-state-01): the tiers below look its thread up by working directory.
		peers := &codexPeers{p: p, own: make(map[int]bool, len(candidates))}
		for _, cand := range candidates {
			peers.own[cand.pid] = true
		}

		// P3: <codexHome>/state_*.sqlite threads table matched by CWD + recency
		// (only when unambiguous, excluding CIDs claimed by other live Codex PIDs).
		if matchedCID == "" {
			for _, cand := range candidates {
				if cid, rolloutPath := p.resolveCodexCIDFromStateDB(cand.pid, cand.codexHome, cand.procCWD, paneTitle, peers); cid != "" {
					matchedCID = cid
					matchedPID = cand.pid
					matchedCodexHome = cand.codexHome
					matchedCWD = cand.procCWD
					matchedRolloutPath = rolloutPath
					break
				}
			}
		}

		// P4: <codexHome>/sessions/YYYY/MM/DD/rollout-*.jsonl fallback matched by
		// session_meta.cwd + mtime when unambiguous (covers older Codex builds or
		// before state_*.sqlite is flushed).
		if matchedCID == "" {
			for _, cand := range candidates {
				if cid, rolloutPath := p.resolveCodexCIDFromSessionsDir(cand.pid, cand.codexHome, cand.procCWD, paneTitle, peers); cid != "" {
					matchedCID = cid
					matchedPID = cand.pid
					matchedCodexHome = cand.codexHome
					matchedCWD = cand.procCWD
					matchedRolloutPath = rolloutPath
					break
				}
			}
		}

		if matchedCodexHome == "" && len(candidates) > 0 {
			matchedCodexHome = candidates[0].codexHome
		}
		if matchedPID == 0 && len(candidates) > 0 {
			matchedPID = candidates[0].pid
		}
	}

	if matchedCodexHome == "" {
		matchedCodexHome = p.defaultCodexHome
	}
	if matchedCodexHome != "" {
		det.SourceDir = filepath.Join(matchedCodexHome, "sessions")
		prof.DataDir = matchedCodexHome
	}
	_ = matchedCWD

	cleanedPaneTitle := cleanCodexPaneTitle(paneTitle)
	if matchedCID != "" {
		det.RawCID = matchedCID
		det.AVSessionID = "codex:" + matchedCID
		if matchedPID > 0 {
			if st, ok := readProcStatStartTime(p.procRoot, matchedPID); ok {
				det.fp = &detectionFingerprint{
					procRoot:  p.procRoot,
					pid:       matchedPID,
					startTime: st,
					links:     matchedFDLinks,
				}
			}
		}

		codexHome := matchedCodexHome
		cid := matchedCID
		rolloutPath := matchedRolloutPath
		resolveTitle := func() (string, string) {
			if t := p.resolveCodexTitleCached(codexHome, cid, rolloutPath); t != "" {
				return t, ""
			}
			return cleanedPaneTitle, ""
		}
		det.Title, det.FallbackTitle = resolveTitle()
		det.retitle = resolveTitle
	} else {
		det.Title = cleanedPaneTitle
	}

	return det, nil
}

func (p *CodexProvider) BuildLaunchPlan(req LaunchRequest) (LaunchPlan, error) {
	bin := strings.TrimSpace(p.binary)
	if bin == "" {
		bin = "codex"
	}
	binCmd := bin
	if strings.ContainsAny(bin, " \t\n'\"\\$`!&|;<>()*?[]{}") {
		binCmd = tmux.ShellQuote(bin)
	}

	if req.ResumeCID != "" {
		resumeCID := NormalizeCodexResumeCID(req.ResumeCID)
		// Codex uses positional `codex resume <thread-id>` rather than `--resume`.
		inner := binCmd + " resume " + tmux.ShellQuote(resumeCID)
		if req.Mode == "shell" {
			return LaunchPlan{
				ShellCommand: "",
				PrefillText:  inner,
			}, nil
		}
		return LaunchPlan{ShellCommand: WrapResilientShell(inner)}, nil
	}

	if req.Mode == "shell" {
		prefill := req.PrefillText
		if prefill == "" {
			prefill = req.InitialPrompt
		}
		if prefill != "" {
			return LaunchPlan{PrefillText: formatCodexPromptCmd(binCmd, prefill)}, nil
		}
		return LaunchPlan{}, nil
	}

	inner := binCmd
	if req.InitialPrompt != "" {
		inner = formatCodexPromptCmd(binCmd, req.InitialPrompt)
	}
	plan := LaunchPlan{ShellCommand: WrapResilientShell(inner)}
	if req.InitialPrompt == "" && req.PrefillText != "" {
		plan.PrefillText = req.PrefillText
	}
	return plan, nil
}

// formatCodexPromptCmd passes prompt after "--": clap then takes it as the prompt even if
// it starts with "-" or is the name of a subcommand (`codex -- review`).
func formatCodexPromptCmd(binCmd, prompt string) string {
	return binCmd + " -- " + tmux.ShellQuote(prompt)
}

func (p *CodexProvider) ParseHook(payload []byte) (*HookSignal, error) {
	if len(bytes.TrimSpace(payload)) == 0 {
		return nil, errors.New("empty codex hook payload")
	}
	var raw struct {
		HookEventName        string         `json:"hook_event_name"`
		EventCamel           string         `json:"hookEventName"`
		SessionID            string         `json:"session_id"`
		SessionIDCamel       string         `json:"sessionId"`
		ThreadID             string         `json:"thread_id"`
		TranscriptPath       string         `json:"transcript_path"`
		TranscriptPathCamel  string         `json:"transcriptPath"`
		CWD                  string         `json:"cwd"`
		Source               string         `json:"source"`
		AgentID              string         `json:"agent_id"`
		AgentIDCamel         string         `json:"agentId"`
		AgentType            string         `json:"agent_type"`
		ToolName             string         `json:"tool_name"`
		ToolNameCamel        string         `json:"toolName"`
		ToolInput            map[string]any `json:"tool_input"`
		ToolInputCamel       map[string]any `json:"toolInput"`
		Message              string         `json:"message"`
		NotificationType     string         `json:"notification_type"`
		NotificationTypeC    string         `json:"notificationType"`
		Reason               string         `json:"reason"`
		Error                any            `json:"error"`
		ErrorDetails         string         `json:"error_details"`
		LastAssistantMessage string         `json:"last_assistant_message"`
		TmuxPane             string         `json:"tmux_pane"`
		TmuxPaneCamel        string         `json:"tmuxPane"`
		TmuxSessionID        string         `json:"tmux_session_id"`
		TmuxSessionIDCamel   string         `json:"tmuxSessionId"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("parse codex hook payload: %w", err)
	}

	ev := firstNonEmpty(raw.HookEventName, raw.EventCamel)
	rawCID := NormalizeCodexCID(firstNonEmpty(raw.SessionID, raw.SessionIDCamel, raw.ThreadID))
	if rawCID == "" {
		if tp := firstNonEmpty(raw.TranscriptPath, raw.TranscriptPathCamel); tp != "" {
			rawCID = extractCodexTranscriptID(tp)
		}
	}
	avSessionID := ""
	if rawCID != "" {
		avSessionID = "codex:" + rawCID
	}

	toolName := firstNonEmpty(raw.ToolName, raw.ToolNameCamel)
	toolInput := raw.ToolInput
	if toolInput == nil {
		toolInput = raw.ToolInputCamel
	}
	isSubagent := strings.TrimSpace(firstNonEmpty(raw.AgentID, raw.AgentIDCamel)) != ""

	sig := &HookSignal{
		AgentType:   "codex",
		RawCID:      rawCID,
		AVSessionID: avSessionID,
		ProfileID:   "codex",
		ToolName:    toolName,
		CWD:         strings.TrimSpace(raw.CWD),
	}
	if pane := firstNonEmpty(raw.TmuxPane, raw.TmuxPaneCamel); pane != "" && tmux.ValidatePaneID(pane) == nil {
		sig.TmuxPaneID = pane
	}
	if sid := firstNonEmpty(raw.TmuxSessionID, raw.TmuxSessionIDCamel); sid != "" && tmux.ValidateTmuxID(sid) == nil {
		sig.TmuxSessionID = sid
	}

	switch ev {
	case "SessionStart", "session_start":
		switch {
		case isSubagent:
			sig.EventName = "post_tool"
		case raw.Source == "compact":
			// A compaction in the middle of a turn: no state change (R4-state-06).
		default:
			sig.EventName = "session_start"
		}
	case "UserPromptSubmit", "user_prompt_submit":
		sig.EventName = "pre_invocation"
	case "PreToolUse", "pre_tool":
		sig.EventName = "pre_tool"
		if isCodexWaitingTool(toolName) {
			sig.WaitingHint = true
			sig.Detail = extractCodexToolDetail(toolName, toolInput)
		}
	case "PermissionRequest", "permission_request":
		sig.EventName = "pre_tool"
		sig.WaitingHint = true
		sig.Detail = firstNonEmpty(raw.Message, extractCodexPermissionDetail(toolName, toolInput), toolName)
	case "PostToolUse", "post_tool", "PostToolUseFailure", "post_tool_failure",
		"SubagentStart", "subagent_start", "SubagentStop", "subagent_stop",
		"PreCompact", "pre_compact", "PostCompact", "post_compact":
		// Subagent lifecycle and compaction events indicate the session is still
		// actively working and must not prematurely clear working state.
		sig.EventName = "post_tool"
	case "Notification", "notification":
		ntype := strings.TrimSpace(firstNonEmpty(raw.NotificationType, raw.NotificationTypeC))
		msg := strings.TrimSpace(raw.Message)
		waiting := false
		switch ntype {
		case "permission_prompt", "elicitation_dialog":
			waiting = true
		case "":
			waiting = claudeInputRequestRe.MatchString(msg)
		}
		if waiting {
			sig.EventName = "pre_tool"
			sig.WaitingHint = true
			sig.Detail = msg
		} else {
			sig.EventName = ""
		}
	case "Stop", "stop":
		if isSubagent {
			// A subagent finishing its turn must not mark the parent thread done.
			sig.EventName = "post_tool"
		} else {
			sig.EventName = "stop"
		}
	case "Interrupt", "interrupt":
		// Codex fires a dedicated Interrupt event when the user cancels a turn.
		if isSubagent {
			sig.EventName = "post_tool"
		} else {
			sig.EventName = "stop"
			sig.Canceled = true
		}
	case "StopFailure", "stop_failure":
		if isSubagent {
			sig.EventName = "post_tool"
		} else {
			sig.EventName = "stop"
			sig.WaitingHint = true
			errText := firstNonEmpty(extractErrorText(raw.Error), raw.ErrorDetails, raw.LastAssistantMessage, "Stopped with error")
			sig.ErrorText = errText
			sig.Detail = errText
		}
	case "SessionEnd", "session_end":
		if isSubagent {
			sig.EventName = "post_tool"
		} else {
			sig.EventName = "session_end"
		}
	default:
		return nil, fmt.Errorf("unknown codex hook event %q", ev)
	}

	return sig, nil
}

// --- CID & Boilerplate Helpers ---

// NormalizeCodexCID strips AgentMux/AgentsView prefixes ("av:", "codex:") from a
// Codex conversation ID while preserving revert-page IDs (<thread>_<rollout>).
func NormalizeCodexCID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "av:")
	s = strings.TrimPrefix(s, "codex:")
	return strings.TrimSpace(s)
}

// NormalizeCodexResumeCID maps a Codex session ID (including AgentsView's
// "codex:" prefix and revert-page "<thread>_<rollout>" IDs) to the thread UUID
// accepted by `codex resume <id>`.
func NormalizeCodexResumeCID(raw string) string {
	cid := NormalizeCodexCID(raw)
	if m := codexRevertPageIDRe.FindStringSubmatch(cid); len(m) == 2 {
		return m[1]
	}
	return cid
}

func extractCodexTranscriptID(transcriptPath string) string {
	base := filepath.Base(strings.TrimSpace(transcriptPath))
	if m := codexRolloutFileIDRe.FindStringSubmatch(base); len(m) == 2 {
		return m[1]
	}
	stem := strings.TrimSuffix(strings.TrimSuffix(base, ".zst"), ".jsonl")
	if codexCIDRe.MatchString(stem) {
		return stem
	}
	return ""
}

func isCodexWaitingTool(name string) bool {
	if isAGYWaitingTool(name) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "request_user_input", "ask_user_question", "askuserquestion":
		return true
	default:
		return false
	}
}

func extractCodexToolDetail(toolName string, args map[string]any) string {
	if args == nil {
		return toolName
	}
	if detail := extractToolDetail(toolName, args); detail != "" && detail != toolName {
		return detail
	}
	if qs, ok := args["questions"].([]any); ok && len(qs) > 0 {
		if q0, ok := qs[0].(map[string]any); ok {
			for _, key := range []string{"question", "header", "prompt"} {
				if v, ok := q0[key].(string); ok && strings.TrimSpace(v) != "" {
					return clipCodexText(strings.TrimSpace(v), 120)
				}
			}
		}
	}
	return toolName
}

func extractCodexPermissionDetail(toolName string, args map[string]any) string {
	if args == nil {
		return toolName
	}
	// Codex exec_command / shell_command uses "cmd"; legacy shell uses "command"
	// (either a string or []string like ["bash","-lc","..."]).
	if cmd := extractCodexCommandArg(args); cmd != "" {
		return clipCodexText(cmd, 120)
	}
	if patch, ok := args["patch"].(string); ok && strings.TrimSpace(patch) != "" {
		if file := firstPatchedFile(patch); file != "" {
			return clipCodexText(file, 120)
		}
	}
	if detail := extractClaudePermissionDetail(toolName, args); detail != "" {
		return detail
	}
	return toolName
}

func extractCodexCommandArg(args map[string]any) string {
	for _, key := range []string{"cmd", "command"} {
		v, ok := args[key]
		if !ok {
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		if arr, ok := v.([]any); ok && len(arr) > 0 {
			parts := make([]string, 0, len(arr))
			for _, item := range arr {
				if s, ok := item.(string); ok {
					parts = append(parts, s)
				}
			}
			if cmd := unwrapShellCommandSlice(parts); cmd != "" {
				return cmd
			}
		}
	}
	return ""
}

// unwrapShellCommandSlice converts a legacy Codex `shell` argv slice such as
// ["bash", "-lc", "git status"] into "git status".
func unwrapShellCommandSlice(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	if len(parts) >= 3 {
		sh := strings.ToLower(filepath.Base(strings.TrimSpace(parts[0])))
		if (sh == "bash" || sh == "sh" || sh == "zsh" || sh == "dash" || sh == "fish") &&
			(parts[1] == "-c" || parts[1] == "-lc" || parts[1] == "-cl") {
			if body := strings.TrimSpace(parts[2]); body != "" {
				return body
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

func firstPatchedFile(patch string) string {
	for _, line := range strings.Split(patch, "\n") {
		for _, prefix := range []string{
			"*** Update File: ",
			"*** Add File: ",
			"*** Delete File: ",
			"*** Move to: ",
		} {
			if strings.HasPrefix(line, prefix) {
				if f := strings.TrimSpace(strings.TrimPrefix(line, prefix)); f != "" {
					return f
				}
			}
		}
	}
	return ""
}

// --- Process Detection Helpers ---

func codexScriptArgIndex(args []string) int {
	if len(args) < 2 {
		return -1
	}
	runner := strings.ToLower(filepath.Base(strings.TrimSpace(args[0])))
	if runner == "env" {
		i := 1
		for i < len(args) {
			tok := strings.TrimSpace(args[i])
			if tok == "" {
				i++
				continue
			}
			if tok == "--" {
				i++
				break
			}
			if strings.HasPrefix(tok, "-") || strings.Contains(tok, "=") {
				i++
				continue
			}
			break
		}
		if i >= len(args) {
			return -1
		}
		if isCodexScriptToken(args[i]) {
			return i
		}
		runner = strings.ToLower(filepath.Base(strings.TrimSpace(args[i])))
		args = args[i:]
		offset := i
		idx := codexScriptArgIndex(args)
		if idx < 0 {
			return -1
		}
		return offset + idx
	}

	switch runner {
	case "node", "nodejs", "bun", "deno", "tsx", "ts-node":
	default:
		return -1
	}
	for i := 1; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		if tok == "--" {
			if i+1 < len(args) && isCodexScriptToken(args[i+1]) {
				return i + 1
			}
			return -1
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		if isCodexScriptToken(tok) {
			return i
		}
		return -1
	}
	return -1
}

func isCodexScriptToken(tok string) bool {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return false
	}
	slash := filepath.ToSlash(tok)
	base := strings.ToLower(filepath.Base(slash))
	return codexScriptRe.MatchString(base) ||
		strings.Contains(slash, "/@openai/codex/") ||
		strings.Contains(slash, "/@openai/codex-")
}

func codexArgStartIndex(args []string) int {
	if len(args) == 0 {
		return 0
	}
	if idx := codexScriptArgIndex(args); idx >= 0 {
		return idx + 1
	}
	return 1
}

func isCodexProcess(v *procView, pid int) bool {
	comm := strings.TrimSpace(v.Comm(pid))
	if !IsShellCommand(comm) && codexCmdRe.MatchString(comm) {
		return true
	}
	if exe := v.Exe(pid); exe != "" {
		exeSlash := filepath.ToSlash(exe)
		exeBase := strings.ToLower(filepath.Base(exeSlash))
		if !IsShellCommand(exeBase) &&
			(codexCmdRe.MatchString(exeBase) ||
				strings.Contains(exeSlash, "/@openai/codex") ||
				strings.Contains(exeSlash, "/codex-linux-")) {
			return true
		}
	}
	if args := v.Cmdline(pid); len(args) > 0 {
		arg0Slash := filepath.ToSlash(strings.TrimSpace(args[0]))
		arg0Base := strings.ToLower(filepath.Base(arg0Slash))
		if !IsShellCommand(arg0Base) &&
			(codexCmdRe.MatchString(arg0Base) || strings.Contains(arg0Slash, "/@openai/codex")) {
			return true
		}
		if codexScriptArgIndex(args) >= 0 {
			return true
		}
	}
	return false
}

func isCodexHelperProcess(v *procView, pid int) bool {
	_, ok := codexHelperSubcmds[codexSubcommand(v, pid)]
	return ok
}

// codexSubcommand returns the lower-cased subcommand pid was started with, "" for none.
func codexSubcommand(v *procView, pid int) string {
	args := v.Cmdline(pid)
	sub, _ := findCodexSubcommand(args, codexArgStartIndex(args))
	return strings.ToLower(sub)
}

// isCodexSharedDaemon reports whether pid is the background app-server that every Codex
// TUI of the user attaches to: it holds the rollouts of all their threads.
func isCodexSharedDaemon(v *procView, pid int) bool {
	return codexSubcommand(v, pid) == "app-server" && slices.Contains(v.Cmdline(pid), "--managed-daemon")
}

// findCodexSubcommand returns the first non-option token after start and its
// index in args, skipping flags and their separate option values.
func findCodexSubcommand(args []string, start int) (string, int) {
	for i := start; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		if tok == "--" {
			return "", -1
		}
		if strings.HasPrefix(tok, "-") {
			if !strings.Contains(tok, "=") {
				if _, takesVal := codexValueFlags[tok]; takesVal {
					i++
				}
			}
			continue
		}
		return tok, i
	}
	return "", -1
}

func expandCodexPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return filepath.Clean(home)
			}
			return filepath.Clean(filepath.Join(home, p[2:]))
		}
	}
	return filepath.Clean(p)
}

func (p *CodexProvider) resolveCodexHome(pid int) string {
	if envDir := readProcEnvVar(p.procRoot, pid, "CODEX_HOME"); envDir != "" {
		return expandCodexPath(envDir)
	}
	return p.defaultCodexHome
}

// --- Session CID Detection Helpers ---

type codexRolloutFD struct {
	cid  string
	path string
	link linkStamp
}

// listProcCodexRollouts returns every rollout file pid holds open.
func listProcCodexRollouts(procRoot string, pid int) []codexRolloutFD {
	fdDir := filepath.Join(procRoot, strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil
	}
	var out []codexRolloutFD
	for _, entry := range entries {
		linkPath := filepath.Join(fdDir, entry.Name())
		target, err := os.Readlink(linkPath)
		if err != nil {
			continue
		}
		cleanTarget := strings.TrimSuffix(target, " (deleted)")
		base := filepath.Base(filepath.ToSlash(cleanTarget))
		if m := codexRolloutFileIDRe.FindStringSubmatch(base); len(m) == 2 {
			out = append(out, codexRolloutFD{cid: m[1], path: cleanTarget, link: linkStamp{path: linkPath, target: target}})
		}
	}
	return out
}

// inspectProcCodexFD returns the main thread pid is currently writing. R4-state-02: one
// process holds several rollouts open: its subagents' ones, and those left behind by
// /new and /fork for a while. Subagents are skipped and the most recently written of the
// others wins. links covers all of them, so a cached detection is checked again as soon
// as any is closed or replaced.
func (p *CodexProvider) inspectProcCodexFD(pid int) (cid string, rolloutPath string, links []linkStamp) {
	var bestTime time.Time
	for _, fd := range listProcCodexRollouts(p.procRoot, pid) {
		links = append(links, fd.link)
		if fd.path == rolloutPath || p.codexRolloutMetaCached(fd.path).subagent {
			continue
		}
		var written time.Time
		if st, err := os.Stat(fd.path); err == nil {
			written = st.ModTime()
		}
		// Thread IDs are UUIDv7: on equal times the greater one is the newer thread.
		if cid == "" || written.After(bestTime) || (written.Equal(bestTime) && fd.cid > cid) {
			cid, rolloutPath, bestTime = fd.cid, fd.path, written
		}
	}
	if cid == "" {
		return "", "", nil
	}
	return cid, rolloutPath, links
}

// extractCodexCmdlineCID parses `codex [flags] resume [flags] <uuid>`.
// `codex fork <uuid>` is explicitly ignored because fork creates a new thread ID.
func extractCodexCmdlineCID(args []string) string {
	start := codexArgStartIndex(args)
	sub, idx := findCodexSubcommand(args, start)
	if !strings.EqualFold(sub, "resume") {
		return ""
	}
	for i := idx + 1; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		if tok == "" {
			continue
		}
		if tok == "--" {
			if i+1 < len(args) {
				cand := NormalizeCodexCID(args[i+1])
				if codexCIDRe.MatchString(cand) {
					return cand
				}
			}
			return ""
		}
		if strings.HasPrefix(tok, "-") {
			if !strings.Contains(tok, "=") {
				if _, takesVal := codexValueFlags[tok]; takesVal {
					i++
				}
			}
			continue
		}
		cand := NormalizeCodexCID(tok)
		if codexCIDRe.MatchString(cand) {
			return cand
		}
		// Positional session name (not a UUID) or prompt: stop looking for UUID.
		return ""
	}
	return ""
}

// codexPeers is what the other live Codex processes say about a thread looked up by
// working directory. The /proc scan runs once per inspected pane, and only when there is
// a candidate to check.
type codexPeers struct {
	p   *CodexProvider
	own map[int]bool // the inspected pane's own Codex processes

	codexHome string
	scanned   bool
	claimed   map[string]struct{} // threads that belong to another process
	unnamed   map[string]bool     // cwds of other interactive processes whose thread is unknown
}

func (c *codexPeers) scan(codexHome string) {
	if c.scanned && c.codexHome == codexHome {
		return
	}
	c.codexHome, c.scanned = codexHome, true
	c.claimed = make(map[string]struct{})
	c.unnamed = make(map[string]bool)
	entries, err := os.ReadDir(c.p.procRoot)
	if err != nil {
		return
	}
	v := newProcView(c.p.procRoot)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || c.own[pid] {
			continue
		}
		// The shared daemon holds the threads of every TUI, this pane's included: an open
		// rollout there does not mean the thread is taken (R4-state-01).
		if !isCodexProcess(v, pid) || isCodexSharedDaemon(v, pid) {
			continue
		}
		if c.p.resolveCodexHome(pid) != codexHome {
			continue
		}
		if fds := listProcCodexRollouts(c.p.procRoot, pid); len(fds) > 0 {
			for _, fd := range fds {
				c.claimed[fd.cid] = struct{}{}
				c.claimed[NormalizeCodexResumeCID(fd.cid)] = struct{}{}
			}
			continue
		}
		if envID := NormalizeCodexCID(readProcEnvVar(c.p.procRoot, pid, "CODEX_THREAD_ID")); codexCIDRe.MatchString(envID) {
			c.claimed[envID] = struct{}{}
			continue
		}
		if cid := extractCodexCmdlineCID(v.Cmdline(pid)); cid != "" {
			c.claimed[cid] = struct{}{}
			continue
		}
		// A launcher (`node codex.js`) says nothing: its child is the TUI.
		if !isCodexHelperProcess(v, pid) && !slices.ContainsFunc(v.Children(pid), func(kid int) bool { return isCodexProcess(v, kid) }) {
			c.unnamed[readProcCWD(c.p.procRoot, pid)] = true
		}
	}
}

// codexThreadCandidate is a recent thread of a pane's working directory.
type codexThreadCandidate struct {
	cid         string
	rolloutPath string
	titles      func() []string
}

// pickCodexThread returns the candidate the pane is showing: the only one whose title is
// the pane's, else the only one there is. The latter is no proof while another TUI in the
// same directory has an unknown thread too, since it may just as well be that one's.
func pickCodexThread(cands []codexThreadCandidate, codexHome, procCWD, paneTitle string, peers *codexPeers) (cid, rolloutPath string) {
	if len(cands) == 0 {
		return "", ""
	}
	peers.scan(codexHome)
	cands = slices.DeleteFunc(cands, func(c codexThreadCandidate) bool {
		_, taken := peers.claimed[c.cid]
		return taken
	})
	contested := peers.unnamed[procCWD]
	if len(cands) == 1 && !contested {
		return cands[0].cid, cands[0].rolloutPath
	}
	// Codex may put other items before the thread title ("[ ! ] Action Required | ..."), and
	// the title itself may contain the separator: try the longest text first.
	for want := codexThreadTitleOfPane(paneTitle, procCWD); want != ""; {
		var matched []codexThreadCandidate
		for _, c := range cands {
			if slices.ContainsFunc(c.titles(), func(t string) bool { return codexTitleMatches(want, t) }) {
				matched = append(matched, c)
			}
		}
		if len(matched) == 1 {
			return matched[0].cid, matched[0].rolloutPath
		}
		if len(matched) > 1 {
			break
		}
		_, want, _ = strings.Cut(want, codexTitleSep)
	}
	return "", ""
}

// codexTitleSep separates the items of a Codex pane title.
const codexTitleSep = " | "

// codexThreadTitleOfPane extracts the thread title from a Codex pane title,
// "<spinner> <thread title> | <directory name>"; "" while the thread has none (the pane
// title is then just the directory name).
func codexThreadTitleOfPane(paneTitle, procCWD string) string {
	title := cleanCodexPaneTitle(paneTitle)
	if procCWD == "" {
		return title
	}
	dir := filepath.Base(procCWD)
	if title == dir {
		return ""
	}
	return strings.TrimSpace(strings.TrimSuffix(title, codexTitleSep+dir))
}

// codexTitleMatches compares a pane's thread title with a stored one. Codex cuts long
// titles in the pane title and ends them with "...".
func codexTitleMatches(paneTitle, stored string) bool {
	paneTitle, stored = strings.ToLower(collapseWhitespace(paneTitle)), strings.ToLower(collapseWhitespace(stored))
	if paneTitle == "" || stored == "" {
		return false
	}
	if paneTitle == stored {
		return true
	}
	for _, ellipsis := range []string{"...", "…"} {
		if head, ok := strings.CutSuffix(paneTitle, ellipsis); ok {
			head = strings.TrimSpace(head)
			return head != "" && strings.HasPrefix(stored, head)
		}
	}
	return false
}

func latestCodexStateDB(codexHome string) string {
	if codexHome == "" {
		return ""
	}
	entries, err := os.ReadDir(codexHome)
	if err != nil {
		return ""
	}
	bestNum := -1
	bestPath := ""
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		m := codexStateDBNameRe.FindStringSubmatch(entry.Name())
		if len(m) != 2 {
			continue
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		if n > bestNum {
			bestNum = n
			bestPath = filepath.Join(codexHome, entry.Name())
		}
	}
	return bestPath
}

func openSQLiteReadOnly(dbPath string) (*sql.DB, error) {
	absPath, err := filepath.Abs(dbPath)
	if err == nil {
		dbPath = absPath
	}
	u := url.URL{Scheme: "file", Path: dbPath}
	dsn := u.String() + "?mode=ro&_pragma=busy_timeout(2000)"
	return sql.Open("sqlite", dsn)
}

func codexUnixTime(ts int64) time.Time {
	if ts <= 0 {
		return time.Time{}
	}
	// Codex uses unix seconds in updated_at and unix milliseconds in updated_at_ms.
	if ts > 1_000_000_000_000 {
		return time.UnixMilli(ts)
	}
	return time.Unix(ts, 0)
}

func (p *CodexProvider) resolveCodexCIDFromStateDB(pid int, codexHome, procCWD, paneTitle string, peers *codexPeers) (string, string) {
	if codexHome == "" || procCWD == "" {
		return "", ""
	}
	dbPath := latestCodexStateDB(codexHome)
	if dbPath == "" {
		return "", ""
	}
	procStart, ok := readProcStartWallTime(p.procRoot, pid)
	if !ok {
		return "", ""
	}
	db, err := openSQLiteReadOnly(dbPath)
	if err != nil {
		return "", ""
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cols := sqliteTableColumns(ctx, db, "threads")
	if !cols["id"] || !cols["cwd"] || !cols["updated_at"] {
		return "", ""
	}

	rolloutExpr := "''"
	if cols["rollout_path"] {
		rolloutExpr = "COALESCE(rollout_path, '')"
	}
	nameExpr := "''"
	if cols["name"] {
		nameExpr = "COALESCE(name, '')"
	}
	titleExpr := "''"
	if cols["title"] {
		titleExpr = "COALESCE(title, '')"
	}
	filters := ""
	if cols["archived"] {
		filters += " AND COALESCE(archived, 0) = 0"
	}
	// Subagent threads share the parent's cwd but are never what a pane shows.
	for _, col := range []string{"source", "thread_source"} {
		if cols[col] {
			filters += " AND COALESCE(" + col + ", '') NOT LIKE '%subagent%'"
		}
	}

	query := `SELECT id, ` + rolloutExpr + `, updated_at, ` + nameExpr + `, ` + titleExpr +
		` FROM threads WHERE cwd = ?` + filters + ` ORDER BY updated_at DESC LIMIT 32`
	rows, err := db.QueryContext(ctx, query, filepath.Clean(procCWD))
	if err != nil {
		return "", ""
	}
	defer rows.Close()

	cutoff := procStart.Add(-5 * time.Second)
	var cands []codexThreadCandidate
	for rows.Next() {
		var id, rolloutPath, name, title string
		var updatedRaw int64
		if err := rows.Scan(&id, &rolloutPath, &updatedRaw, &name, &title); err != nil {
			continue
		}
		id = NormalizeCodexCID(id)
		if !codexCIDRe.MatchString(id) || codexUnixTime(updatedRaw).Before(cutoff) {
			continue
		}
		cands = append(cands, codexThreadCandidate{cid: id, rolloutPath: rolloutPath, titles: func() []string { return []string{name, title} }})
	}
	return pickCodexThread(cands, codexHome, procCWD, paneTitle, peers)
}

func sqliteTableColumns(ctx context.Context, db *sql.DB, table string) map[string]bool {
	cols := make(map[string]bool)
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(`+table+`)`)
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err == nil {
			cols[strings.ToLower(strings.TrimSpace(name))] = true
		}
	}
	return cols
}

func (p *CodexProvider) resolveCodexCIDFromSessionsDir(pid int, codexHome, procCWD, paneTitle string, peers *codexPeers) (string, string) {
	if codexHome == "" || procCWD == "" {
		return "", ""
	}
	sessionsDir := filepath.Join(codexHome, "sessions")
	if _, err := os.Stat(sessionsDir); err != nil {
		return "", ""
	}
	procStart, ok := readProcStartWallTime(p.procRoot, pid)
	if !ok {
		return "", ""
	}
	cutoff := procStart.Add(-5 * time.Second)
	cleanCWD := filepath.Clean(procCWD)
	var cands []codexThreadCandidate

	// Walk at most the recent dated directories (sessions/YYYY/MM/DD) and flat files.
	_ = walkRecentCodexRollouts(sessionsDir, cutoff, func(path string) {
		m := codexRolloutFileIDRe.FindStringSubmatch(filepath.Base(path))
		if len(m) != 2 {
			return
		}
		cid := m[1]
		meta := p.codexRolloutMetaCached(path)
		if meta.subagent || meta.cwd == "" || filepath.Clean(meta.cwd) != cleanCWD {
			return
		}
		cands = append(cands, codexThreadCandidate{cid: cid, rolloutPath: path, titles: func() []string {
			return []string{p.resolveCodexTitleCached(codexHome, cid, path)}
		}})
	})
	return pickCodexThread(cands, codexHome, procCWD, paneTitle, peers)
}

// walkRecentCodexRollouts inspects JSONL rollout files whose mtime >= cutoff
// under sessionsDir (either flat or YYYY/MM/DD). Directories whose own mtime is
// far older than cutoff are pruned to keep polls cheap.
func walkRecentCodexRollouts(sessionsDir string, cutoff time.Time, visit func(path string)) error {
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		// Sort descending so newest YYYY/MM/DD are visited first.
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() > entries[j].Name()
		})
		for _, entry := range entries {
			full := filepath.Join(dir, entry.Name())
			if entry.IsDir() {
				if depth >= 4 {
					continue
				}
				walk(full, depth+1)
				continue
			}
			name := entry.Name()
			if !strings.HasPrefix(name, "rollout-") || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			info, err := entry.Info()
			if err != nil || info.ModTime().Before(cutoff) {
				continue
			}
			visit(full)
		}
	}
	walk(sessionsDir, 0)
	return nil
}

// codexRolloutMeta is what a rollout's session_meta record says about its thread.
type codexRolloutMeta struct {
	cwd      string
	subagent bool
}

// codexRolloutMetaCached reads path's session_meta. The record is written once, at the
// top of the file, so it is read once per file; a file without it yet is read again.
func (p *CodexProvider) codexRolloutMetaCached(path string) codexRolloutMeta {
	p.cacheMu.Lock()
	meta, ok := p.metaCache[path]
	p.cacheMu.Unlock()
	if ok {
		return meta
	}
	meta, ok = readCodexRolloutMeta(path)
	if ok {
		p.cacheMu.Lock()
		if p.metaCache == nil || len(p.metaCache) >= codexTitleCacheLimit {
			p.metaCache = make(map[string]codexRolloutMeta)
		}
		p.metaCache[path] = meta
		p.cacheMu.Unlock()
	}
	return meta
}

func readCodexRolloutMeta(path string) (codexRolloutMeta, bool) {
	if strings.HasSuffix(path, ".zst") {
		return codexRolloutMeta{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return codexRolloutMeta{}, false
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 16<<10), codexRolloutHeadMaxLine)
	for i := 0; i < 16 && sc.Scan(); i++ {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var env struct {
			Type    string `json:"type"`
			Payload struct {
				CWD string `json:"cwd"`
				// "cli" for a TUI thread, {"subagent": ...} for a spawned or review one.
				Source       json.RawMessage `json:"source"`
				ThreadSource json.RawMessage `json:"thread_source"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &env) == nil && env.Type == "session_meta" {
			return codexRolloutMeta{
				cwd:      strings.TrimSpace(env.Payload.CWD),
				subagent: bytes.Contains(env.Payload.Source, []byte("subagent")) || bytes.Contains(env.Payload.ThreadSource, []byte("subagent")),
			}, true
		}
	}
	return codexRolloutMeta{}, false
}

// --- Title Resolution Helpers ---

func (p *CodexProvider) resolveCodexTitleCached(codexHome, cid, rolloutPath string) string {
	if codexHome == "" || cid == "" {
		return ""
	}
	now := p.now()
	indexPath := filepath.Join(codexHome, "session_index.jsonl")
	dbPath := latestCodexStateDB(codexHome)

	indexStamp := stampFile(indexPath)
	dbStamp := fileStamp{}
	walStamp := fileStamp{}
	if dbPath != "" {
		dbStamp = stampFile(dbPath)
		walStamp = stampFile(dbPath + "-wal")
	}
	rolloutStamp := fileStamp{}
	if rolloutPath != "" {
		rolloutStamp = stampFile(rolloutPath)
	}

	key := codexHome + "\x00" + cid
	p.cacheMu.Lock()
	if e, ok := p.titleCache[key]; ok {
		exact := e.indexStamp == indexStamp && e.dbStamp == dbStamp && e.walStamp == walStamp && e.rolloutStamp == rolloutStamp
		dbOnlyThrottled := e.indexStamp == indexStamp && e.rolloutStamp == rolloutStamp && now.Sub(e.resolvedAt) < codexTitleDBMinRefresh
		if exact || dbOnlyThrottled {
			e.usedAt = now
			p.titleCache[key] = e
			title := e.title
			p.cacheMu.Unlock()
			return title
		}
	}
	p.cacheMu.Unlock()

	title := p.resolveCodexTitle(codexHome, indexPath, dbPath, cid, rolloutPath)

	p.cacheMu.Lock()
	if p.titleCache == nil {
		p.titleCache = make(map[string]codexTitleCacheEntry)
	}
	p.titleCache[key] = codexTitleCacheEntry{
		indexStamp:   indexStamp,
		dbStamp:      dbStamp,
		walStamp:     walStamp,
		rolloutStamp: rolloutStamp,
		title:        title,
		resolvedAt:   now,
		usedAt:       now,
	}
	if len(p.titleCache) > codexTitleCacheLimit {
		for k, e := range p.titleCache {
			if now.Sub(e.usedAt) > codexTitleCacheIdleTTL {
				delete(p.titleCache, k)
			}
		}
		if len(p.titleCache) > codexTitleCacheLimit {
			p.titleCache = map[string]codexTitleCacheEntry{key: p.titleCache[key]}
		}
	}
	p.cacheMu.Unlock()
	return title
}

func (p *CodexProvider) resolveCodexTitle(codexHome, indexPath, dbPath, cid, rolloutPath string) string {
	threadID := NormalizeCodexResumeCID(cid)

	// 1. session_index.jsonl (explicit thread_name written by Codex rename/title sync).
	if titles := p.loadSessionIndexTitles(indexPath); len(titles) > 0 {
		if t := strings.TrimSpace(titles[cid]); t != "" {
			return clipCodexText(collapseWhitespace(t), 120)
		}
		if threadID != cid {
			if t := strings.TrimSpace(titles[threadID]); t != "" {
				return clipCodexText(collapseWhitespace(t), 120)
			}
		}
	}

	// 2. state_*.sqlite threads row (name -> title -> stripped first_user_message).
	if dbPath != "" {
		if dbTitle, dbRollout := readCodexStateDBTitle(dbPath, threadID); dbTitle != "" {
			return clipCodexText(collapseWhitespace(dbTitle), 120)
		} else if rolloutPath == "" && dbRollout != "" {
			rolloutPath = dbRollout
		}
	}

	// 3. Rollout JSONL first genuine user prompt (stripping Codex synthetic envelopes).
	if rolloutPath != "" {
		if t := readCodexRolloutFirstPrompt(rolloutPath); t != "" {
			return clipCodexText(collapseWhitespace(t), 120)
		}
	}
	return ""
}

func (p *CodexProvider) loadSessionIndexTitles(indexPath string) map[string]string {
	stamp := stampFile(indexPath)
	if !stamp.exists {
		return nil
	}
	p.cacheMu.Lock()
	if e, ok := p.indexCache[indexPath]; ok && e.stamp == stamp {
		titles := e.titles
		p.cacheMu.Unlock()
		return titles
	}
	p.cacheMu.Unlock()

	f, err := os.Open(indexPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	titles := make(map[string]string)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 32<<10), 256<<10)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec struct {
			ID         string  `json:"id"`
			ThreadName *string `json:"thread_name"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.ID == "" || rec.ThreadName == nil {
			continue
		}
		titles[strings.TrimSpace(rec.ID)] = strings.TrimSpace(*rec.ThreadName)
	}

	p.cacheMu.Lock()
	if p.indexCache == nil {
		p.indexCache = make(map[string]codexIndexCacheEntry)
	}
	p.indexCache[indexPath] = codexIndexCacheEntry{stamp: stamp, titles: titles}
	p.cacheMu.Unlock()
	return titles
}

func readCodexStateDBTitle(dbPath, threadID string) (title string, rolloutPath string) {
	db, err := openSQLiteReadOnly(dbPath)
	if err != nil {
		return "", ""
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cols := sqliteTableColumns(ctx, db, "threads")
	if !cols["id"] {
		return "", ""
	}
	nameExpr := "''"
	if cols["name"] {
		nameExpr = "COALESCE(name, '')"
	}
	titleExpr := "''"
	if cols["title"] {
		titleExpr = "COALESCE(title, '')"
	}
	firstMsgExpr := "''"
	if cols["first_user_message"] {
		firstMsgExpr = "COALESCE(first_user_message, '')"
	}
	rolloutExpr := "''"
	if cols["rollout_path"] {
		rolloutExpr = "COALESCE(rollout_path, '')"
	}

	var name, dbTitle, firstMsg, rp string
	query := fmt.Sprintf(`SELECT %s, %s, %s, %s FROM threads WHERE id = ? LIMIT 1`, nameExpr, titleExpr, firstMsgExpr, rolloutExpr)
	if err := db.QueryRowContext(ctx, query, threadID).Scan(&name, &dbTitle, &firstMsg, &rp); err != nil {
		return "", ""
	}
	if t := strings.TrimSpace(name); t != "" {
		return t, rp
	}
	if t := CleanCodexUserText(dbTitle); t != "" {
		return t, rp
	}
	if t := CleanCodexUserText(firstMsg); t != "" {
		return t, rp
	}
	return "", rp
}

func readCodexRolloutFirstPrompt(path string) string {
	if strings.HasSuffix(path, ".zst") {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 32<<10)
	for i := 0; i < codexRolloutScanLines; i++ {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if text := extractCodexRolloutUserText(line); text != "" {
				return text
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			break
		}
	}
	return ""
}

func extractCodexRolloutUserText(line []byte) string {
	var env struct {
		Type    string `json:"type"`
		Payload struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(bytes.TrimSpace(line), &env) != nil {
		return ""
	}
	if env.Type != "response_item" || env.Payload.Role != "user" {
		return ""
	}
	var blocks []string
	var strContent string
	if json.Unmarshal(env.Payload.Content, &strContent) == nil {
		if strContent != "" {
			blocks = []string{strContent}
		}
	} else {
		var items []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(env.Payload.Content, &items) == nil {
			for _, it := range items {
				if (it.Type == "" || it.Type == "input_text" || it.Type == "text") && it.Text != "" {
					blocks = append(blocks, it.Text)
				}
			}
		}
	}
	if len(blocks) == 0 {
		return ""
	}
	var kept []string
	for idx, b := range blocks {
		if idx == 0 {
			b = stripCodexRecommendedPlugins(b)
		}
		if cleaned := CleanCodexUserText(b); cleaned != "" {
			kept = append(kept, cleaned)
		}
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// CleanCodexUserText strips Codex CLI's synthetic context envelopes
// (# AGENTS.md / <INSTRUCTIONS>, <environment_context>, <recommended_plugins>,
// <skill>, <turn_aborted>, <subagent_notification>, <goal_context>,
// <codex_internal_context source="goal">) from a user message, returning any
// genuine user prompt text that remains.
func CleanCodexUserText(content string) string {
	content = stripCodexRecommendedPlugins(content)
	content = stripCodexSystemPrefix(content)
	trimmed := strings.TrimSpace(content)
	if trimmed == "" || isCodexSyntheticEnvelope(trimmed) {
		return ""
	}
	return trimmed
}

func stripCodexRecommendedPlugins(content string) string {
	const (
		openTag  = "<recommended_plugins>"
		closeTag = "</recommended_plugins>"
	)
	start := strings.Index(content, openTag)
	if start < 0 {
		return content
	}
	relEnd := strings.Index(content[start+len(openTag):], closeTag)
	if relEnd < 0 {
		return content
	}
	end := start + len(openTag) + relEnd + len(closeTag)
	prefix := content[:start]
	suffix := strings.TrimLeft(content[end:], "\r\n")
	if strings.TrimSpace(prefix) == "" {
		return suffix
	}
	return prefix + suffix
}

func stripCodexSystemPrefix(content string) string {
	for {
		trimmed := strings.TrimLeft(content, " \t\r\n")
		var closeTag string
		switch {
		case strings.HasPrefix(trimmed, "# AGENTS.md"):
			closeTag = "</INSTRUCTIONS>"
		case strings.HasPrefix(trimmed, "<environment_context>"):
			closeTag = "</environment_context>"
		case strings.HasPrefix(trimmed, "<INSTRUCTIONS>"):
			closeTag = "</INSTRUCTIONS>"
		default:
			return content
		}
		_, after, ok := strings.Cut(trimmed, closeTag)
		if !ok {
			return content
		}
		content = strings.TrimLeft(after, "\r\n")
	}
}

func isCodexSyntheticEnvelope(trimmed string) bool {
	if strings.HasPrefix(trimmed, "# AGENTS.md") ||
		strings.HasPrefix(trimmed, "<environment_context>") ||
		strings.HasPrefix(trimmed, "<INSTRUCTIONS>") ||
		strings.HasPrefix(trimmed, "<turn_aborted>") ||
		strings.HasPrefix(trimmed, "<skill>") ||
		strings.HasPrefix(trimmed, "<subagent_notification>") ||
		strings.HasPrefix(trimmed, "<goal_context>") {
		return true
	}
	if strings.HasPrefix(trimmed, "<codex_internal_context") {
		openTag, _, ok := strings.Cut(trimmed, ">")
		return ok && codexGoalContextSourceRe.MatchString(openTag)
	}
	return false
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func clipCodexText(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return strings.TrimSpace(s[:i]) + "…"
		}
		n++
	}
	return s
}

func cleanCodexPaneTitle(paneTitle string) string {
	s := strings.TrimSpace(paneTitle)
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		if isClaudeSpinnerGlyph(r) || unicode.IsSpace(r) {
			s = s[size:]
			continue
		}
		break
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if IsShellCommand(s) {
		return ""
	}
	if strings.EqualFold(s, "codex") || strings.EqualFold(s, "codex cli") || strings.EqualFold(s, "codex-cli") || strings.EqualFold(s, "openai codex") {
		return ""
	}
	if claudeUserHostRe.MatchString(s) {
		return ""
	}
	return s
}
