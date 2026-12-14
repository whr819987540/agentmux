package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	claudeJSONLTailBytes  = 64 << 10
	claudeTitleCacheLimit = 512
)

// claudeInputRequestRe recognises a Notification message that asks the user to act
// (permission / approval), as sent by Claude Code versions without notification_type,
// e.g. "Claude needs your permission to use Bash". The idle reminder ("Claude is
// waiting for your input") deliberately does not match.
var claudeInputRequestRe = regexp.MustCompile(`(?i)(permission|approv|authori[sz]|\ballow\b|\bconfirm)`)

var (
	claudeCmdRe         = regexp.MustCompile(`^(re)?claude$`)
	claudeScriptRe      = regexp.MustCompile(`^(re)?claude(\.(m?js|cjs|ts))?$`)
	claudeUUIDPattern   = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`
	claudeUUIDRe        = regexp.MustCompile(`^` + claudeUUIDPattern + `$`)
	claudeFDTaskRe      = regexp.MustCompile(`/claude-\d+/[^/]+/(` + claudeUUIDPattern + `)(?:/|$)`)
	claudeFDJSONLRe     = regexp.MustCompile(`/projects/[^/]+/(` + claudeUUIDPattern + `)\.jsonl$`)
	claudeEncodeCWDRe   = regexp.MustCompile(`[^A-Za-z0-9-]`)
	claudeUserHostRe    = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9._-]+(?::.*)?$`)
	claudeHelperSubcmds = map[string]struct{}{
		"daemon":      {},
		"bg-pty-host": {},
		"bg-spare":    {},
		"mcp":         {},
		"doctor":      {},
		"auth":        {},
		"update":      {},
		"upgrade":     {},
	}
)

type ClaudeOptions struct {
	ProcRoot  string
	ConfigDir string
	Binary    string
}

type claudeJSONLTitles struct {
	customTitle string
	aiTitle     string
	summary     string
}

type claudeTitleCacheEntry struct {
	size      int64
	mtimeNano int64
	titles    claudeJSONLTitles
}

type ClaudeProvider struct {
	procRoot         string
	defaultConfigDir string
	binary           string

	titleCacheMu sync.RWMutex
	titleCache   map[string]claudeTitleCacheEntry
}

func NewClaudeProvider(procRoot string) *ClaudeProvider {
	return NewClaudeProviderWithOptions(ClaudeOptions{ProcRoot: procRoot})
}

func NewClaudeProviderWithOptions(opts ClaudeOptions) *ClaudeProvider {
	procRoot := cleanOrEmpty(opts.ProcRoot)
	if procRoot == "" {
		procRoot = "/proc"
	}
	configDir := cleanOrEmpty(opts.ConfigDir)
	if configDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			configDir = filepath.Clean(filepath.Join(home, ".claude"))
		}
	}
	binary := strings.TrimSpace(opts.Binary)
	if binary == "" {
		binary = "claude"
	}
	return &ClaudeProvider{
		procRoot:         procRoot,
		defaultConfigDir: configDir,
		binary:           binary,
		titleCache:       make(map[string]claudeTitleCacheEntry),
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

func (p *ClaudeProvider) procRootDir() string { return p.procRoot }

func (p *ClaudeProvider) MatchCommand(paneCmd string, panePID int) bool {
	return p.matchCommandIn(newProcView(p.procRoot), paneCmd, panePID)
}

func (p *ClaudeProvider) matchCommandIn(v *procView, paneCmd string, panePID int) bool {
	if claudeCmdRe.MatchString(strings.TrimSpace(paneCmd)) {
		return true
	}
	if panePID <= 0 {
		return false
	}
	pids := v.Descendants(panePID)
	for _, pid := range pids {
		if isClaudeProcess(v, pid) {
			return true
		}
	}
	return false
}

func (p *ClaudeProvider) InspectPane(paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	return p.inspectPaneIn(newProcView(p.procRoot), paneCmd, panePID, paneTitle)
}

func (p *ClaudeProvider) inspectPaneIn(v *procView, paneCmd string, panePID int, paneTitle string) (*DetectedSession, error) {
	prof := p.Profiles()[0]
	det := &DetectedSession{
		AgentType: "claude",
		Profile:   &prof,
	}

	var (
		matchedCID       string
		matchedConfigDir string
		matchedCWD       string
		matchedSessFile  *claudeSessionFile
	)

	if panePID > 0 {
		allPIDs := v.Descendants(panePID)
		var interactivePIDs, helperPIDs []int
		for _, pid := range allPIDs {
			if !isClaudeProcess(v, pid) {
				continue
			}
			if isClaudeHelperProcess(v, pid) {
				helperPIDs = append(helperPIDs, pid)
			} else {
				interactivePIDs = append(interactivePIDs, pid)
			}
		}
		candidatePIDs := interactivePIDs
		if len(candidatePIDs) == 0 {
			candidatePIDs = helperPIDs
		}

		type claudeCandidate struct {
			pid       int
			configDir string
			procCWD   string
		}
		candidates := make([]claudeCandidate, 0, len(candidatePIDs))
		for _, pid := range candidatePIDs {
			candidates = append(candidates, claudeCandidate{
				pid:       pid,
				configDir: p.resolveConfigDir(pid),
				procCWD:   readProcCWD(p.procRoot, pid),
			})
		}

		// Run tiers outer-first across all candidate PIDs so a non-exec wrapper parent
		// (e.g. reclaude) never falls back to P3/P4 before its child's P1 session file is checked.
		// P1: <configDir>/sessions/<pid>.json (validated with PID & procStart reuse guard)
		for _, cand := range candidates {
			if parsedSF, ok := readValidClaudeSessionFile(p.procRoot, cand.configDir, cand.pid); ok {
				matchedCID = parsedSF.sessionID
				matchedConfigDir = cand.configDir
				matchedCWD = cand.procCWD
				if matchedCWD == "" && parsedSF.cwd != "" {
					matchedCWD = filepath.Clean(parsedSF.cwd)
				}
				matchedSessFile = parsedSF
				break
			}
		}

		// P2: /proc/<pid>/fd symlinks (/claude-<uid>/.../<uuid> or /projects/.../<uuid>.jsonl)
		if matchedCID == "" {
			for _, cand := range candidates {
				if cid := inspectProcClaudeFD(p.procRoot, cand.pid); cid != "" {
					matchedCID = cid
					matchedConfigDir = cand.configDir
					matchedCWD = cand.procCWD
					break
				}
			}
		}

		// P3: /proc/<pid>/cmdline (--session-id, or --resume/-r without --fork-session)
		if matchedCID == "" {
			for _, cand := range candidates {
				if cid := extractClaudeCmdlineCID(v.Cmdline(cand.pid)); cid != "" {
					matchedCID = cid
					matchedConfigDir = cand.configDir
					matchedCWD = cand.procCWD
					break
				}
			}
		}

		// P4: <configDir>/projects/<encodedCWD>/<uuid>.jsonl fallback (ONLY when unambiguous)
		if matchedCID == "" {
			for _, cand := range candidates {
				if cid := p.resolveClaudeCIDFromProjectDir(cand.pid, cand.configDir, cand.procCWD, paneTitle); cid != "" {
					matchedCID = cid
					matchedConfigDir = cand.configDir
					matchedCWD = cand.procCWD
					break
				}
			}
		}
	}

	var titles claudeJSONLTitles
	if matchedCID != "" {
		det.RawCID = matchedCID
		det.AVSessionID = matchedCID
		if matchedConfigDir != "" && matchedCWD != "" {
			jsonlPath := filepath.Join(matchedConfigDir, "projects", encodeClaudeCWD(matchedCWD), matchedCID+".jsonl")
			titles = p.readJSONLTitles(jsonlPath)
		}
	}

	cleanedPaneTitle := cleanClaudePaneTitle(paneTitle)
	sessFileName := ""
	if matchedSessFile != nil &&
		strings.TrimSpace(matchedSessFile.name) != "" &&
		!strings.EqualFold(strings.TrimSpace(matchedSessFile.nameSource), "derived") {
		sessFileName = strings.TrimSpace(matchedSessFile.name)
	}

	det.Title = firstNonEmpty(
		titles.customTitle,
		titles.aiTitle,
		cleanedPaneTitle,
		titles.summary,
		sessFileName,
	)
	return det, nil
}

func (p *ClaudeProvider) BuildLaunchPlan(req LaunchRequest) (LaunchPlan, error) {
	bin := strings.TrimSpace(p.binary)
	if bin == "" {
		bin = "claude"
	}
	binCmd := bin
	if strings.ContainsAny(bin, " \t\n'\"\\$`!&|;<>()*?[]{}") {
		binCmd = tmux.ShellQuote(bin)
	}

	if req.ResumeCID != "" {
		resumeCID := normalizeClaudeCID(req.ResumeCID)
		inner := binCmd + " --resume " + tmux.ShellQuote(resumeCID)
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
			return LaunchPlan{PrefillText: binCmd + " " + tmux.ShellQuote(prefill)}, nil
		}
		return LaunchPlan{}, nil
	}

	inner := binCmd
	if req.InitialPrompt != "" {
		inner = binCmd + " " + tmux.ShellQuote(req.InitialPrompt)
	}
	plan := LaunchPlan{ShellCommand: WrapResilientShell(inner)}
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
		SessionIDCamel       string         `json:"sessionId"`
		TranscriptPath       string         `json:"transcript_path"`
		TranscriptPathCamel  string         `json:"transcriptPath"`
		CWD                  string         `json:"cwd"`
		ToolName             string         `json:"tool_name"`
		ToolNameCamel        string         `json:"toolName"`
		ToolInput            map[string]any `json:"tool_input"`
		ToolInputCamel       map[string]any `json:"toolInput"`
		Message              string         `json:"message"`
		NotificationType     string         `json:"notification_type"`
		NotificationTypeC    string         `json:"notificationType"`
		StopReason           string         `json:"stop_reason"`
		Error                any            `json:"error"`
		ErrorDetails         string         `json:"error_details"`
		LastAssistantMessage string         `json:"last_assistant_message"`
		BackgroundTasks      []any          `json:"background_tasks"`
		SessionCrons         []any          `json:"session_crons"`
		TmuxPane             string         `json:"tmux_pane"`
		TmuxPaneCamel        string         `json:"tmuxPane"`
		TmuxSessionID        string         `json:"tmux_session_id"`
		TmuxSessionIDCamel   string         `json:"tmuxSessionId"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return nil, fmt.Errorf("parse claude hook payload: %w", err)
	}

	ev := firstNonEmpty(raw.HookEventName, raw.EventCamel)
	rawCID := normalizeClaudeCID(firstNonEmpty(raw.SessionID, raw.SessionIDCamel))
	if rawCID == "" {
		if tp := firstNonEmpty(raw.TranscriptPath, raw.TranscriptPathCamel); tp != "" {
			rawCID = extractTranscriptUUID(tp)
		}
	}

	toolName := firstNonEmpty(raw.ToolName, raw.ToolNameCamel)
	toolInput := raw.ToolInput
	if toolInput == nil {
		toolInput = raw.ToolInputCamel
	}

	sig := &HookSignal{
		AgentType:   "claude",
		RawCID:      rawCID,
		AVSessionID: rawCID,
		ProfileID:   "claude",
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
		sig.EventName = "session_start"
	case "UserPromptSubmit", "user_prompt_submit":
		sig.EventName = "pre_invocation"
	case "PreToolUse", "pre_tool":
		sig.EventName = "pre_tool"
		if isAGYWaitingTool(toolName) {
			sig.WaitingHint = true
			sig.Detail = extractToolDetail(toolName, toolInput)
		}
	case "PermissionRequest", "permission_request":
		sig.EventName = "pre_tool"
		sig.WaitingHint = true
		sig.Detail = firstNonEmpty(raw.Message, extractClaudePermissionDetail(toolName, toolInput), toolName)
	case "PostToolUse", "post_tool", "PostToolUseFailure", "post_tool_failure":
		sig.EventName = "post_tool"
	case "Notification", "notification":
		ntype := strings.TrimSpace(firstNonEmpty(raw.NotificationType, raw.NotificationTypeC))
		msg := strings.TrimSpace(raw.Message)
		waiting := false
		switch ntype {
		case "permission_prompt", "elicitation_dialog":
			// A permission dialog or an MCP elicitation form is blocking on the user.
			waiting = true
		case "":
			// Older Claude Code versions send no notification_type: only a message that
			// clearly asks for permission/approval means the session is blocked.
			waiting = claudeInputRequestRe.MatchString(msg)
		default:
			// idle_prompt is a reminder sent ~60s after a turn ended ("Claude is waiting
			// for your input"): the Stop hook already reported that turn, and the session
			// is idle, not blocked (R2-M-06). auth_success, quota_* etc. are informational.
		}
		if waiting {
			sig.EventName = "pre_tool"
			sig.WaitingHint = true
			sig.Detail = msg
		} else {
			sig.EventName = ""
		}
	case "Stop", "stop":
		sig.EventName = "stop"
		if len(raw.BackgroundTasks) > 0 || len(raw.SessionCrons) > 0 {
			sig.NotFullyIdle = true
		}
	case "StopFailure", "stop_failure":
		sig.EventName = "stop"
		sig.WaitingHint = true
		errText := firstNonEmpty(extractErrorText(raw.Error), raw.ErrorDetails, raw.LastAssistantMessage, "Stopped with error")
		sig.ErrorText = errText
		sig.Detail = errText
	case "SessionEnd", "session_end":
		sig.EventName = "session_end"
	default:
		return nil, fmt.Errorf("unknown claude hook event %q", ev)
	}

	return sig, nil
}

// --- Process & Session Detection Helpers ---

func normalizeClaudeCID(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "av:")
	s = strings.TrimPrefix(s, "claude-code:")
	return strings.TrimSpace(s)
}

func extractTranscriptUUID(transcriptPath string) string {
	slash := filepath.ToSlash(strings.TrimSpace(transcriptPath))
	if slash == "" {
		return ""
	}
	base := filepath.Base(slash)
	if strings.HasSuffix(strings.ToLower(base), ".jsonl") {
		base = base[:len(base)-len(".jsonl")]
	}
	if claudeUUIDRe.MatchString(base) {
		return base
	}
	return ""
}

func extractClaudePermissionDetail(toolName string, args map[string]any) string {
	if len(args) > 0 {
		for _, key := range []string{"question", "prompt", "message", "title", "plan", "description", "command", "file_path", "path"} {
			if v, ok := args[key]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		if qs, ok := args["questions"].([]any); ok && len(qs) > 0 {
			if first, ok := qs[0].(map[string]any); ok {
				if q, ok := first["question"].(string); ok && strings.TrimSpace(q) != "" {
					return strings.TrimSpace(q)
				}
			}
		}
	}
	return strings.TrimSpace(toolName)
}

func isJSRuntime(base string) bool {
	switch strings.ToLower(base) {
	case "node", "nodejs", "bun", "deno":
		return true
	default:
		return false
	}
}

func claudeScriptArgIndex(args []string) int {
	if len(args) < 2 {
		return -1
	}
	runtimeBase := strings.ToLower(filepath.Base(filepath.ToSlash(args[0])))
	if !isJSRuntime(runtimeBase) {
		return -1
	}
	i := 1
	if (runtimeBase == "bun" || runtimeBase == "deno") && i < len(args) && args[i] == "run" {
		i++
	}
	for i < len(args) {
		arg := args[i]
		if arg == "--" {
			i++
			break
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		if strings.HasPrefix(arg, "--eval=") || strings.HasPrefix(arg, "--print=") ||
			strings.HasPrefix(arg, "-e=") || strings.HasPrefix(arg, "-p=") {
			return -1
		}
		switch arg {
		case "-e", "--eval", "-p", "--print", "-c", "--check":
			return -1
		case "-r", "--require", "--import", "--loader", "-C", "--conditions",
			"--env-file", "--env-file-if-exists", "--input-type", "--title",
			"--max-old-space-size", "--config", "--import-map":
			i += 2
			continue
		}
		i++
	}
	if i >= len(args) {
		return -1
	}
	script := strings.TrimSpace(args[i])
	if script == "" {
		return -1
	}
	slash := filepath.ToSlash(script)
	base := filepath.Base(slash)
	if claudeScriptRe.MatchString(base) ||
		strings.Contains(slash, "/@anthropic-ai/claude-code/") ||
		strings.Contains(slash, "/claude-code/cli.") {
		return i
	}
	return -1
}

func claudeArgStartIndex(args []string) int {
	if len(args) == 0 {
		return 0
	}
	if idx := claudeScriptArgIndex(args); idx >= 0 {
		return idx + 1
	}
	return 1
}

func isClaudeProcess(v *procView, pid int) bool {
	comm := v.Comm(pid)
	if !IsShellCommand(comm) && claudeCmdRe.MatchString(comm) {
		return true
	}
	if exe := v.Exe(pid); exe != "" {
		exeSlash := filepath.ToSlash(exe)
		exeBase := filepath.Base(exeSlash)
		if !IsShellCommand(exeBase) &&
			(claudeCmdRe.MatchString(exeBase) || strings.Contains(exeSlash, "/claude/versions/")) {
			return true
		}
	}
	args := v.Cmdline(pid)
	if len(args) > 0 {
		arg0Slash := filepath.ToSlash(args[0])
		arg0Base := filepath.Base(arg0Slash)
		if !IsShellCommand(arg0Base) &&
			(claudeCmdRe.MatchString(arg0Base) || strings.Contains(arg0Slash, "/claude/versions/")) {
			return true
		}
		if claudeScriptArgIndex(args) >= 0 {
			return true
		}
	}
	return false
}

func isClaudeHelperProcess(v *procView, pid int) bool {
	args := v.Cmdline(pid)
	start := claudeArgStartIndex(args)
	if start >= len(args) {
		return false
	}
	sub := strings.ToLower(strings.TrimSpace(args[start]))
	_, ok := claudeHelperSubcmds[sub]
	return ok
}

func readProcExe(procRoot string, pid int) string {
	target, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pid), "exe"))
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.TrimSpace(target), " (deleted)")
}

func readProcCWD(procRoot string, pid int) string {
	target, err := os.Readlink(filepath.Join(procRoot, strconv.Itoa(pid), "cwd"))
	if err != nil {
		return ""
	}
	target = strings.TrimSuffix(strings.TrimSpace(target), " (deleted)")
	if target == "" {
		return ""
	}
	return filepath.Clean(target)
}

// readProcEnvVar reads ONLY the requested key from /proc/<pid>/environ without storing or logging any other env vars.
func readProcEnvVar(procRoot string, pid int, key string) string {
	if key == "" {
		return ""
	}
	f, err := os.Open(filepath.Join(procRoot, strconv.Itoa(pid), "environ"))
	if err != nil {
		return ""
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, 512<<10))
	if err != nil || len(data) == 0 {
		return ""
	}
	prefix := []byte(key + "=")
	for _, entry := range bytes.Split(data, []byte{0}) {
		if bytes.HasPrefix(entry, prefix) {
			return strings.TrimSpace(string(entry[len(prefix):]))
		}
	}
	return ""
}

func expandClaudePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Clean(home)
		}
	} else if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Clean(filepath.Join(home, p[2:]))
		}
	}
	return filepath.Clean(p)
}

func (p *ClaudeProvider) resolveConfigDir(pid int) string {
	if cfgDir := readProcEnvVar(p.procRoot, pid, "CLAUDE_CONFIG_DIR"); cfgDir != "" {
		return expandClaudePath(cfgDir)
	}
	return p.defaultConfigDir
}

// readProcStatStartTime parses field 22 (starttime) from /proc/<pid>/stat after the LAST ')'.
func readProcStatStartTime(procRoot string, pid int) (string, bool) {
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil || len(data) == 0 {
		return "", false
	}
	s := string(data)
	idx := strings.LastIndexByte(s, ')')
	if idx < 0 || idx+1 >= len(s) {
		return "", false
	}
	fields := strings.Fields(s[idx+1:])
	if len(fields) <= 19 {
		return "", false
	}
	start := strings.TrimSpace(fields[19])
	if start == "" {
		return "", false
	}
	return start, true
}

func readProcBootTime(procRoot string) (int64, bool) {
	f, err := os.Open(filepath.Join(procRoot, "stat"))
	if err != nil {
		return 0, false
	}
	defer f.Close()

	scanner := bufio.NewScanner(io.LimitReader(f, 256<<10))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "btime ") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if sec, err := strconv.ParseInt(fields[1], 10, 64); err == nil && sec > 0 {
					return sec, true
				}
			}
		}
	}
	return 0, false
}

func readProcStartWallTime(procRoot string, pid int) (time.Time, bool) {
	if startStr, ok := readProcStatStartTime(procRoot, pid); ok {
		if ticks, err := strconv.ParseInt(startStr, 10, 64); err == nil && ticks >= 0 {
			if btime, ok := readProcBootTime(procRoot); ok {
				sec := btime + ticks/100
				nsec := (ticks % 100) * 10 * int64(time.Millisecond)
				return time.Unix(sec, nsec).UTC(), true
			}
		}
	}
	if st, err := os.Stat(filepath.Join(procRoot, strconv.Itoa(pid))); err == nil {
		return st.ModTime().UTC(), true
	}
	return time.Time{}, false
}

type claudeSessionFile struct {
	pid        int
	sessionID  string
	cwd        string
	procStart  string
	name       string
	nameSource string
}

func parseJSONStringOrInt(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&n); err == nil {
		return strings.TrimSpace(n.String())
	}
	return ""
}

func readValidClaudeSessionFile(procRoot, configDir string, targetPID int) (*claudeSessionFile, bool) {
	if configDir == "" || targetPID <= 0 {
		return nil, false
	}
	path := filepath.Join(configDir, "sessions", strconv.Itoa(targetPID)+".json")
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	var raw struct {
		PID        int             `json:"pid"`
		SessionID  string          `json:"sessionId"`
		CWD        string          `json:"cwd"`
		ProcStart  json.RawMessage `json:"procStart"`
		Name       string          `json:"name"`
		NameSource string          `json:"nameSource"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, false
	}
	sid := normalizeClaudeCID(raw.SessionID)
	if sid == "" {
		return nil, false
	}
	if raw.PID != 0 && raw.PID != targetPID {
		return nil, false
	}
	procStart := parseJSONStringOrInt(raw.ProcStart)
	if procStart != "" {
		if statStart, ok := readProcStatStartTime(procRoot, targetPID); ok && statStart != "" && procStart != statStart {
			return nil, false
		}
	}
	return &claudeSessionFile{
		pid:        raw.PID,
		sessionID:  sid,
		cwd:        strings.TrimSpace(raw.CWD),
		procStart:  procStart,
		name:       strings.TrimSpace(raw.Name),
		nameSource: strings.TrimSpace(raw.NameSource),
	}, true
}

func inspectProcClaudeFD(procRoot string, pid int) string {
	fdDir := filepath.Join(procRoot, strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(fdDir, entry.Name()))
		if err != nil {
			continue
		}
		target = strings.TrimSuffix(strings.TrimSpace(target), " (deleted)")
		slash := filepath.ToSlash(target)
		if m := claudeFDTaskRe.FindStringSubmatch(slash); len(m) == 2 {
			return m[1]
		}
		if m := claudeFDJSONLRe.FindStringSubmatch(slash); len(m) == 2 {
			return m[1]
		}
	}
	return ""
}

func extractClaudeCmdlineCID(args []string) string {
	start := claudeArgStartIndex(args)
	if start >= len(args) {
		return ""
	}
	var (
		forkSession  bool
		sessionIDArg string
		resumeArg    string
	)
	for i := start; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == "--fork-session" || strings.EqualFold(arg, "--fork-session=true") || arg == "--fork-session=1":
			forkSession = true
		case strings.HasPrefix(arg, "--session-id="):
			sessionIDArg = strings.TrimPrefix(arg, "--session-id=")
		case arg == "--session-id":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				sessionIDArg = args[i+1]
				i++
			}
		case strings.HasPrefix(arg, "--resume="):
			resumeArg = strings.TrimPrefix(arg, "--resume=")
		case strings.HasPrefix(arg, "-r="):
			resumeArg = strings.TrimPrefix(arg, "-r=")
		case arg == "--resume" || arg == "-r":
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				resumeArg = args[i+1]
				i++
			}
		}
	}
	if cid := extractClaudeArgCID(sessionIDArg); cid != "" {
		return cid
	}
	if !forkSession {
		if cid := extractClaudeArgCID(resumeArg); cid != "" {
			return cid
		}
	}
	return ""
}

func extractClaudeArgCID(val string) string {
	val = normalizeClaudeCID(val)
	if val == "" {
		return ""
	}
	slash := filepath.ToSlash(val)
	if strings.HasSuffix(strings.ToLower(slash), ".jsonl") {
		base := filepath.Base(slash)
		val = base[:len(base)-len(".jsonl")]
	}
	if claudeUUIDRe.MatchString(val) {
		return val
	}
	return ""
}

func encodeClaudeCWD(cwd string) string {
	cleaned := filepath.Clean(strings.TrimSpace(cwd))
	return claudeEncodeCWDRe.ReplaceAllString(cleaned, "-")
}

func (p *ClaudeProvider) claimedClaudeSessionIDs(configDir string, excludePID int) map[string]struct{} {
	claimed := make(map[string]struct{})
	if configDir == "" {
		return claimed
	}
	entries, err := os.ReadDir(filepath.Join(configDir, "sessions"))
	if err != nil {
		return claimed
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		pidStr := strings.TrimSuffix(entry.Name(), ".json")
		otherPID, err := strconv.Atoi(pidStr)
		if err != nil || otherPID <= 0 || otherPID == excludePID {
			continue
		}
		// Require otherPID to still be alive in procRoot.
		if _, err := os.Stat(filepath.Join(p.procRoot, pidStr)); err != nil {
			continue
		}
		if sf, ok := readValidClaudeSessionFile(p.procRoot, configDir, otherPID); ok && sf.sessionID != "" {
			claimed[sf.sessionID] = struct{}{}
		}
	}
	return claimed
}

func (p *ClaudeProvider) resolveClaudeCIDFromProjectDir(pid int, configDir, procCWD, paneTitle string) string {
	if configDir == "" || procCWD == "" {
		return ""
	}
	projDir := filepath.Join(configDir, "projects", encodeClaudeCWD(procCWD))
	entries, err := os.ReadDir(projDir)
	if err != nil {
		return ""
	}
	claimed := p.claimedClaudeSessionIDs(configDir, pid)

	type candidate struct {
		uuid  string
		path  string
		mtime time.Time
	}
	var unclaimed []candidate
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		stem := strings.TrimSuffix(entry.Name(), ".jsonl")
		if !claudeUUIDRe.MatchString(stem) {
			continue
		}
		if _, taken := claimed[stem]; taken {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		unclaimed = append(unclaimed, candidate{
			uuid:  stem,
			path:  filepath.Join(projDir, entry.Name()),
			mtime: info.ModTime().UTC(),
		})
	}
	if len(unclaimed) == 0 {
		return ""
	}

	// (a) Cleaned paneTitle uniquely exact-matches a file's customTitle or aiTitle.
	if cleanedTitle := cleanClaudePaneTitle(paneTitle); cleanedTitle != "" {
		var titleMatches []string
		for _, cand := range unclaimed {
			titles := p.readJSONLTitles(cand.path)
			if titles.customTitle == cleanedTitle || titles.aiTitle == cleanedTitle {
				titleMatches = append(titleMatches, cand.uuid)
			}
		}
		if len(titleMatches) == 1 {
			return titleMatches[0]
		}
	}

	// (b) Exactly 1 unclaimed .jsonl has mtime >= procStartWallTime - 5s.
	if startWall, ok := readProcStartWallTime(p.procRoot, pid); ok {
		cutoff := startWall.Add(-5 * time.Second)
		var recentMatches []string
		for _, cand := range unclaimed {
			if !cand.mtime.Before(cutoff) {
				recentMatches = append(recentMatches, cand.uuid)
			}
		}
		if len(recentMatches) == 1 {
			return recentMatches[0]
		}
	}

	return ""
}

func (p *ClaudeProvider) readJSONLTitles(path string) claudeJSONLTitles {
	if path == "" {
		return claudeJSONLTitles{}
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return claudeJSONLTitles{}
	}
	size := st.Size()
	mtimeNano := st.ModTime().UnixNano()

	p.titleCacheMu.RLock()
	if entry, ok := p.titleCache[path]; ok && entry.size == size && entry.mtimeNano == mtimeNano {
		p.titleCacheMu.RUnlock()
		return entry.titles
	}
	p.titleCacheMu.RUnlock()

	titles := scanClaudeJSONLTailTitles(path)

	p.titleCacheMu.Lock()
	if p.titleCache == nil {
		p.titleCache = make(map[string]claudeTitleCacheEntry)
	}
	if _, exists := p.titleCache[path]; !exists && len(p.titleCache) >= claudeTitleCacheLimit {
		clear(p.titleCache)
	}
	p.titleCache[path] = claudeTitleCacheEntry{
		size:      size,
		mtimeNano: mtimeNano,
		titles:    titles,
	}
	p.titleCacheMu.Unlock()

	return titles
}

func scanClaudeJSONLTailTitles(path string) claudeJSONLTitles {
	f, err := os.Open(path)
	if err != nil {
		return claudeJSONLTitles{}
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || st.IsDir() || st.Size() == 0 {
		return claudeJSONLTitles{}
	}

	truncated := false
	if st.Size() > claudeJSONLTailBytes {
		if _, err := f.Seek(st.Size()-claudeJSONLTailBytes, io.SeekStart); err != nil {
			return claudeJSONLTitles{}
		}
		truncated = true
	}

	buf, err := io.ReadAll(io.LimitReader(f, claudeJSONLTailBytes))
	if err != nil || len(buf) == 0 {
		return claudeJSONLTitles{}
	}
	if truncated {
		nl := bytes.IndexByte(buf, '\n')
		if nl < 0 || nl+1 >= len(buf) {
			return claudeJSONLTitles{}
		}
		buf = buf[nl+1:]
	}

	var out claudeJSONLTitles
	for _, line := range bytes.Split(buf, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if !bytes.Contains(line, []byte(`"custom-title"`)) &&
			!bytes.Contains(line, []byte(`"ai-title"`)) &&
			!bytes.Contains(line, []byte(`"summary"`)) {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
			AITitle     string `json:"aiTitle"`
			Summary     string `json:"summary"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			continue
		}
		switch rec.Type {
		case "custom-title":
			if t := strings.TrimSpace(rec.CustomTitle); t != "" {
				out.customTitle = t
			}
		case "ai-title":
			if t := strings.TrimSpace(rec.AITitle); t != "" {
				out.aiTitle = t
			}
		case "summary":
			if t := strings.TrimSpace(rec.Summary); t != "" {
				out.summary = t
			}
		}
	}
	return out
}

func isClaudeSpinnerGlyph(r rune) bool {
	if r >= 0x2800 && r <= 0x28FF {
		return true
	}
	switch r {
	case '✳', '✱', '✽', '✶', '✢', '✻', '•', '·', '❯':
		return true
	default:
		return false
	}
}

func cleanClaudePaneTitle(paneTitle string) string {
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
	if strings.EqualFold(s, "claude") || strings.EqualFold(s, "reclaude") || strings.EqualFold(s, "claude code") {
		return ""
	}
	if claudeUserHostRe.MatchString(s) {
		return ""
	}
	return s
}
