package agentsview

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Transcript segment kinds. AgentMux shows a read-only transcript of a closed
// (ghost) session: text in full, thinking and tool calls folded.
const (
	SegmentText     = "text"
	SegmentThinking = "thinking"
	SegmentTool     = "tool"
)

// Size caps per segment, in runes. The transcript travels to remote clients
// (phones, the Windows desktop over Tailscale) and only needs to be readable;
// AgentsView keeps the full record.
const (
	maxTextRunes     = 20000
	maxThinkingRunes = 4000
	maxToolRunes     = 1500
	maxToolLabelRune = 300
)

// TranscriptSegment is one part of a message, in the order it was written.
type TranscriptSegment struct {
	Kind string `json:"kind"`
	// Text is the body: the message text, the thinking text, or what the tool
	// rendering showed below its header (e.g. "$ git status").
	Text string `json:"text,omitempty"`
	// Tool and Label come from a tool rendering header "[Tool: Label]".
	Tool      string `json:"tool,omitempty"`
	Label     string `json:"label,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// TranscriptMessage is one message of the transcript AgentMux renders.
type TranscriptMessage struct {
	Ordinal   int                 `json:"ordinal"`
	Role      string              `json:"role"`
	Timestamp string              `json:"timestamp,omitempty"`
	Segments  []TranscriptSegment `json:"segments"`
}

// toolHeaderNames are the headers AgentsView's parsers write in front of an
// inlined tool call (its frontend's TOOL_NAMES). The names of the message's own
// structured tool calls are accepted too.
var toolHeaderNames = map[string]bool{
	"Tool": true, "Read": true, "Write": true, "Edit": true, "Patch": true, "Bash": true,
	"Glob": true, "Grep": true, "Other": true, "TaskCreate": true, "TaskUpdate": true,
	"TaskGet": true, "TaskList": true, "Task": true, "Agent": true, "Skill": true,
	"SendMessage": true, "Question": true, "Todo List": true, "Entering Plan Mode": true,
	"Exiting Plan Mode": true, "exec_command": true, "shell_command": true,
	"write_stdin": true, "apply_patch": true, "ApplyPatch": true, "shell": true,
	"parallel": true, "view_image": true, "request_user_input": true, "update_plan": true,
	"spawn_agent": true, "spawn_subagent": true, "wait": true, "wait_agent": true,
	"send_input": true, "close_agent": true, "list_files": true, "web_search": true,
	"web_search_call": true, "image_generation": true, "image_generation_call": true,
	"Subagent": true,
}

const (
	thinkingOpen  = "[Thinking]"
	thinkingClose = "[/Thinking]"
	skillClose    = "[/Skill]"
)

var codexGoalSourceAttrRe = regexp.MustCompile(`\bsource\s*=\s*(?:"goal"|'goal')`)

// BuildTranscript turns one page of AgentsView messages into what the
// transcript view shows. System rows (hook output, compaction notices) and
// messages left without content are dropped. Codex-specific special rows
// (orphan subagent notifications marked as role=user/source_subtype=tool_result,
// raw Codex harness envelopes like <environment_context>/<turn_aborted>/
// <subagent_notification>/<goal_context>) are folded or stripped so they never
// appear as user-authored prompts. The input order is kept.
func BuildTranscript(msgs []Message) []TranscriptMessage {
	out := make([]TranscriptMessage, 0, len(msgs))
	for _, m := range msgs {
		if m.IsSystem || m.Role == "system" || m.IsCompactBoundary {
			continue
		}
		if m.Role == "user" && m.SourceSubtype == "tool_result" {
			if tm, ok := buildSubagentOrToolResultMessage(m); ok {
				out = append(out, tm)
			}
			continue
		}
		if m.Role == "user" {
			if tm, handled := handleSpecialCodexUserMessage(m); handled {
				if len(tm.Segments) > 0 {
					out = append(out, tm)
				}
				continue
			}
		}
		segs := SplitContent(m)
		if len(segs) == 0 {
			continue
		}
		out = append(out, TranscriptMessage{
			Ordinal:   m.Ordinal,
			Role:      m.Role,
			Timestamp: m.Timestamp,
			Segments:  segs,
		})
	}
	return out
}

func buildSubagentOrToolResultMessage(m Message) (TranscriptMessage, bool) {
	body := strings.TrimSpace(strings.ReplaceAll(m.Content, "\r\n", "\n"))
	if body == "" {
		return TranscriptMessage{}, false
	}
	tool := "Tool"
	label := "result"
	if seg, ok := parseCodexSubagentNotificationSegment(body); ok {
		return TranscriptMessage{
			Ordinal:   m.Ordinal,
			Role:      "assistant",
			Timestamp: m.Timestamp,
			Segments:  []TranscriptSegment{capToolSegment(seg)},
		}, true
	}
	// AgentsView inserts orphan Codex subagent notifications as plain body text
	// with role="user" and source_subtype="tool_result". Fold them as activity
	// rather than displaying them as user bubbles.
	return TranscriptMessage{
		Ordinal:   m.Ordinal,
		Role:      "assistant",
		Timestamp: m.Timestamp,
		Segments: []TranscriptSegment{capToolSegment(TranscriptSegment{
			Kind:  SegmentTool,
			Tool:  tool,
			Label: label,
			Text:  body,
		})},
	}, true
}

func handleSpecialCodexUserMessage(m Message) (TranscriptMessage, bool) {
	content := strings.ReplaceAll(m.Content, "\r\n", "\n")
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return TranscriptMessage{}, true
	}

	// Raw <subagent_notification>...</subagent_notification> envelope on a user row.
	if seg, ok := parseCodexSubagentNotificationSegment(trimmed); ok {
		return TranscriptMessage{
			Ordinal:   m.Ordinal,
			Role:      "assistant",
			Timestamp: m.Timestamp,
			Segments:  []TranscriptSegment{capToolSegment(seg)},
		}, true
	}

	// Raw <skill>...</skill> envelope on a user row -> folded Skill segment.
	if seg, ok := parseCodexSkillEnvelopeSegment(trimmed); ok {
		return TranscriptMessage{
			Ordinal:   m.Ordinal,
			Role:      "assistant",
			Timestamp: m.Timestamp,
			Segments:  []TranscriptSegment{capToolSegment(seg)},
		}, true
	}

	// Leading synthetic Codex context envelopes (# AGENTS.md / <INSTRUCTIONS>,
	// <environment_context>, <recommended_plugins>) may precede a genuine user prompt.
	cleaned := stripCodexUserEnvelopes(content)
	if cleaned == content {
		// Check standalone harness envelopes with no trailing user text.
		if isStandaloneCodexEnvelope(trimmed) {
			return TranscriptMessage{}, true
		}
		return TranscriptMessage{}, false
	}
	cleanedTrimmed := strings.TrimSpace(cleaned)
	if cleanedTrimmed == "" || isStandaloneCodexEnvelope(cleanedTrimmed) {
		return TranscriptMessage{}, true
	}
	m.Content = cleaned
	segs := SplitContent(m)
	return TranscriptMessage{
		Ordinal:   m.Ordinal,
		Role:      m.Role,
		Timestamp: m.Timestamp,
		Segments:  segs,
	}, true
}

func stripCodexUserEnvelopes(content string) string {
	// Strip a leading <recommended_plugins>...</recommended_plugins> envelope if present.
	if trimmed := strings.TrimLeft(content, " \t\r\n"); strings.HasPrefix(trimmed, "<recommended_plugins>") {
		if _, after, ok := strings.Cut(trimmed, "</recommended_plugins>"); ok {
			content = strings.TrimLeft(after, "\r\n")
		}
	}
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

func isStandaloneCodexEnvelope(trimmed string) bool {
	if strings.HasPrefix(trimmed, "# AGENTS.md") ||
		strings.HasPrefix(trimmed, "<environment_context>") ||
		strings.HasPrefix(trimmed, "<INSTRUCTIONS>") ||
		strings.HasPrefix(trimmed, "<turn_aborted>") ||
		strings.HasPrefix(trimmed, "<goal_context>") {
		return true
	}
	if strings.HasPrefix(trimmed, "<codex_internal_context") {
		openTag, _, ok := strings.Cut(trimmed, ">")
		return ok && codexGoalSourceAttrRe.MatchString(openTag)
	}
	return false
}

func parseCodexSubagentNotificationSegment(trimmed string) (TranscriptSegment, bool) {
	const (
		openTag  = "<subagent_notification>"
		closeTag = "</subagent_notification>"
	)
	if !strings.HasPrefix(trimmed, openTag) {
		return TranscriptSegment{}, false
	}
	inner := strings.TrimPrefix(trimmed, openTag)
	if before, _, ok := strings.Cut(inner, closeTag); ok {
		inner = before
	}
	inner = strings.TrimSpace(inner)
	label := "notification"
	body := inner

	var payload struct {
		AgentID   string          `json:"agent_id"`
		AgentPath string          `json:"agent_path"`
		Status    json.RawMessage `json:"status"`
	}
	if json.Unmarshal([]byte(inner), &payload) == nil && (payload.AgentID != "" || len(payload.Status) > 0) {
		name := strings.TrimSpace(payload.AgentPath)
		if name != "" {
			if idx := strings.LastIndex(strings.Trim(name, "/"), "/"); idx >= 0 {
				name = strings.Trim(name, "/")[idx+1:]
			} else {
				name = strings.Trim(name, "/")
			}
		}
		if name == "" {
			name = strings.TrimSpace(payload.AgentID)
		}
		statusName, statusText := decodeCodexSubagentStatus(payload.Status)
		if name != "" && statusName != "" {
			label = name + " (" + statusName + ")"
		} else if name != "" {
			label = name
		} else if statusName != "" {
			label = statusName
		}
		if statusText != "" {
			body = statusText
		}
	}
	return TranscriptSegment{
		Kind:  SegmentTool,
		Tool:  "Subagent",
		Label: label,
		Text:  body,
	}, true
}

func decodeCodexSubagentStatus(raw json.RawMessage) (string, string) {
	if len(raw) == 0 {
		return "", ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s), ""
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return "", ""
	}
	for _, key := range []string{"completed", "errored", "failed", "interrupted"} {
		v, ok := obj[key]
		if !ok {
			continue
		}
		var text string
		if json.Unmarshal(v, &text) == nil {
			return key, strings.TrimSpace(text)
		}
		return key, strings.TrimSpace(string(v))
	}
	return "", ""
}

func parseCodexSkillEnvelopeSegment(trimmed string) (TranscriptSegment, bool) {
	const (
		openTag  = "<skill>"
		closeTag = "</skill>"
	)
	if !strings.HasPrefix(trimmed, openTag) {
		return TranscriptSegment{}, false
	}
	inner := strings.TrimPrefix(trimmed, openTag)
	if before, _, ok := strings.Cut(inner, closeTag); ok {
		inner = before
	}
	label := ""
	if i := strings.Index(inner, "<name>"); i >= 0 {
		rest := inner[i+len("<name>"):]
		if name, _, ok := strings.Cut(rest, "</name>"); ok {
			label = strings.TrimSpace(name)
		}
	}
	body := strings.TrimSpace(inner)
	if body == "" && label == "" {
		return TranscriptSegment{}, false
	}
	return TranscriptSegment{
		Kind:  SegmentTool,
		Tool:  "Skill",
		Label: label,
		Text:  body,
	}, true
}

func capToolSegment(seg TranscriptSegment) TranscriptSegment {
	seg = capSegment(seg, maxToolRunes)
	if label, cut := truncateRunes(seg.Label, maxToolLabelRune); cut {
		seg.Label = label
	}
	return seg
}

// SplitContent splits a message's content into text, thinking and tool
// segments, following the markers AgentsView inlines: a "[Thinking]" block runs
// to "[/Thinking]" (older rows without the close marker end at a blank line or
// the next "[" line), and a tool block is a "[Name]" or "[Name: label]" header
// line plus the lines below it up to a blank line or the next "[" line.
//
// Tool headers are only recognised in messages AgentsView flagged as using
// tools, so a user prompt starting with "[Read the docs]" stays text.
func SplitContent(m Message) []TranscriptSegment {
	content := strings.ReplaceAll(m.Content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	toolNames := map[string]bool{}
	if m.HasToolUse || len(m.ToolCalls) > 0 {
		for name := range toolHeaderNames {
			toolNames[name] = true
		}
		for _, tc := range m.ToolCalls {
			if tc.ToolName != "" {
				toolNames[tc.ToolName] = true
			}
			if tc.Category != "" {
				toolNames[tc.Category] = true
			}
		}
	}
	hasInlineThinking := strings.Contains(content, thinkingOpen) &&
		(m.HasThinking || strings.Contains(content, thinkingClose))

	var segs []TranscriptSegment
	var text []string
	flushText := func() {
		body := strings.Trim(strings.Join(text, "\n"), "\n")
		text = text[:0]
		if strings.TrimSpace(body) == "" {
			return
		}
		segs = append(segs, TranscriptSegment{Kind: SegmentText, Text: body})
	}

	for i := 0; i < len(lines); {
		line := lines[i]

		if hasInlineThinking && strings.HasPrefix(strings.TrimLeft(line, " \t"), thinkingOpen) {
			flushText()
			body, next := readThinking(lines, i)
			if strings.TrimSpace(body) != "" {
				segs = append(segs, TranscriptSegment{Kind: SegmentThinking, Text: body})
			}
			i = next
			continue
		}

		if name, label, rest, ok := parseToolHeader(line, toolNames); ok {
			flushText()
			if name == "Skill" {
				if body, next, closed := readClosedBlock(lines, i, rest, skillClose); closed {
					segs = append(segs, TranscriptSegment{
						Kind:  SegmentTool,
						Tool:  name,
						Label: label,
						Text:  body,
					})
					i = next
					continue
				}
			}
			body := []string{}
			if rest != "" {
				body = append(body, rest)
			}
			j := i + 1
			for j < len(lines) && strings.TrimSpace(lines[j]) != "" && !strings.HasPrefix(lines[j], "[") {
				body = append(body, lines[j])
				j++
			}
			segs = append(segs, TranscriptSegment{
				Kind:  SegmentTool,
				Tool:  name,
				Label: label,
				Text:  strings.Join(body, "\n"),
			})
			i = j
			continue
		}

		text = append(text, line)
		i++
	}
	flushText()

	segs = attachToolCalls(segs, m.ToolCalls)

	// Agents that keep thinking out of the content (AgentsView stores it in
	// thinking_text only) get it as a leading folded segment.
	if !hasInlineThinking && strings.TrimSpace(m.ThinkingText) != "" {
		th := TranscriptSegment{Kind: SegmentThinking, Text: strings.TrimSpace(m.ThinkingText)}
		segs = append([]TranscriptSegment{th}, segs...)
	}

	for i := range segs {
		switch segs[i].Kind {
		case SegmentText:
			segs[i] = capSegment(segs[i], maxTextRunes)
		case SegmentThinking:
			segs[i] = capSegment(segs[i], maxThinkingRunes)
		case SegmentTool:
			segs[i] = capSegment(segs[i], maxToolRunes)
			if label, cut := truncateRunes(segs[i].Label, maxToolLabelRune); cut {
				segs[i].Label = label
			}
		}
	}
	return segs
}

// attachToolCalls pairs tool segments with the message's structured tool calls
// in order, as AgentsView's own viewer does. A tool block in the content ends at
// the first blank line (or "[" line), so a multi-line shell command (a heredoc,
// a script with blank lines) is cut there and its remainder looks like message
// text. For shell calls the full command from input_json replaces the block,
// and the remainder is removed from the text that follows.
func attachToolCalls(segs []TranscriptSegment, calls []ToolCall) []TranscriptSegment {
	if len(calls) == 0 {
		return segs
	}
	out := make([]TranscriptSegment, 0, len(segs))
	next := 0
	for i := 0; i < len(segs); i++ {
		seg := segs[i]
		if seg.Kind != SegmentTool || next >= len(calls) {
			out = append(out, seg)
			continue
		}
		tc := calls[next]
		next++
		// AgentsView expands a single Codex apply_patch touching N files into N
		// ToolCall rows sharing identical ToolName/InputJSON while rendering one
		// "[Edit: file (+N more)]" header. Consume duplicate siblings together so
		// later tool segments stay aligned with their ToolCall.
		if tc.ToolName == "apply_patch" && tc.InputJSON != "" {
			for next < len(calls) && calls[next].ToolName == "apply_patch" && calls[next].InputJSON == tc.InputJSON {
				next++
			}
		}
		cmd := shellCommand(tc)
		if !strings.Contains(cmd, "\n") {
			out = append(out, seg)
			continue
		}
		rendered := "$ " + cmd
		captured := seg.Text
		seg.Text = rendered
		out = append(out, seg)

		if strings.HasPrefix(rendered, captured) {
			// The content continues with exactly the rest of the command.
			rest := strings.TrimSpace(rendered[len(captured):])
			for rest != "" && i+1 < len(segs) && segs[i+1].Kind == SegmentText {
				text := strings.TrimLeft(segs[i+1].Text, "\n ")
				if strings.HasPrefix(text, rest) {
					if after := strings.Trim(text[len(rest):], "\n"); strings.TrimSpace(after) != "" {
						segs[i+1].Text = after
					} else {
						i++
					}
					break
				}
				whole := strings.TrimSpace(text)
				if whole == "" || !strings.HasPrefix(rest, whole) {
					break
				}
				rest = strings.TrimSpace(rest[len(whole):])
				i++
			}
			continue
		}
		// Fallback (AgentsView's rule): drop following text that the command contains.
		for i+1 < len(segs) && segs[i+1].Kind == SegmentText {
			frag := strings.TrimSpace(segs[i+1].Text)
			if frag != "" && !strings.Contains(cmd, frag) {
				break
			}
			i++
		}
	}
	return out
}

// shellCommand returns the command of a shell tool call, or "".
// Handles both string inputs (Claude Bash `command`, Codex `exec_command`/`shell_command`
// `cmd`) and string-array inputs (legacy Codex `shell` `["bash", "-lc", "..."]`).
func shellCommand(tc ToolCall) string {
	if tc.InputJSON == "" {
		return ""
	}
	isBash := tc.Category == "Bash" ||
		tc.ToolName == "exec_command" ||
		tc.ToolName == "shell_command" ||
		tc.ToolName == "shell"
	if !isBash {
		return ""
	}
	var in struct {
		Command json.RawMessage `json:"command"`
		Cmd     json.RawMessage `json:"cmd"`
	}
	if json.Unmarshal([]byte(tc.InputJSON), &in) != nil {
		return ""
	}
	for _, raw := range []json.RawMessage{in.Command, in.Cmd} {
		if len(raw) == 0 {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && s != "" {
			return s
		}
		var arr []string
		if json.Unmarshal(raw, &arr) == nil && len(arr) > 0 {
			if cmd := unwrapShellCommandArray(arr); cmd != "" {
				return cmd
			}
		}
	}
	return ""
}

func unwrapShellCommandArray(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	if len(parts) >= 3 {
		sh := strings.ToLower(filepath.Base(strings.TrimSpace(parts[0])))
		if (sh == "bash" || sh == "sh" || sh == "zsh" || sh == "dash" || sh == "fish") &&
			(parts[1] == "-c" || parts[1] == "-lc" || parts[1] == "-cl") {
			if parts[2] != "" {
				return parts[2]
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// readClosedBlock reads a delimited block like "[Skill: foo]\n...\n[/Skill]"
// when the close marker appears on lines[start:] (even across blank lines).
func readClosedBlock(lines []string, start int, firstRest, closeMarker string) (string, int, bool) {
	if k := strings.Index(firstRest, closeMarker); k >= 0 {
		return strings.Trim(firstRest[:k], "\n "), start + 1, true
	}
	for j := start + 1; j < len(lines); j++ {
		if k := strings.Index(lines[j], closeMarker); k >= 0 {
			var body []string
			if firstRest != "" {
				body = append(body, firstRest)
			}
			body = append(body, lines[start+1:j]...)
			if before := lines[j][:k]; before != "" {
				body = append(body, before)
			}
			return strings.Trim(strings.Join(body, "\n"), "\n "), j + 1, true
		}
	}
	return "", start, false
}

// readThinking reads the thinking block whose open marker is on lines[start].
// It returns the block's text and the index of the first line after it.
func readThinking(lines []string, start int) (string, int) {
	first := lines[start]
	first = first[strings.Index(first, thinkingOpen)+len(thinkingOpen):]

	// Marked block: runs to the line holding the close marker.
	for j := start; j < len(lines); j++ {
		cand := lines[j]
		if j == start {
			cand = first
		}
		k := strings.Index(cand, thinkingClose)
		if k < 0 {
			continue
		}
		var body []string
		if j == start {
			body = append(body, cand[:k])
		} else {
			body = append(body, first)
			body = append(body, lines[start+1:j]...)
			body = append(body, cand[:k])
		}
		return strings.Trim(strings.Join(body, "\n"), "\n "), j + 1
	}

	// Legacy block without a close marker.
	body := []string{first}
	j := start + 1
	for j < len(lines) && strings.TrimSpace(lines[j]) != "" && !strings.HasPrefix(lines[j], "[") {
		body = append(body, lines[j])
		j++
	}
	return strings.Trim(strings.Join(body, "\n"), "\n "), j
}

// parseToolHeader recognises "[Name]" and "[Name: label]" at the start of a
// line, for a Name in names. Text after the header's closing bracket on the
// same line is returned as rest.
func parseToolHeader(line string, names map[string]bool) (name, label, rest string, ok bool) {
	if len(names) == 0 || !strings.HasPrefix(line, "[") {
		return "", "", "", false
	}
	inner := line[1:]
	if trimmed := strings.TrimRight(line, " "); strings.HasSuffix(trimmed, "]") {
		// The whole line is the header; the label may itself contain "]".
		inner = trimmed[1 : len(trimmed)-1]
	} else {
		end := strings.Index(inner, "]")
		if end < 0 {
			return "", "", "", false
		}
		rest = strings.TrimSpace(inner[end+1:])
		inner = inner[:end]
	}
	if k := strings.Index(inner, ":"); k >= 0 {
		name = inner[:k]
		label = strings.TrimSpace(inner[k+1:])
	} else {
		name = inner
	}
	if !names[name] {
		return "", "", "", false
	}
	return name, label, rest, true
}

func capSegment(seg TranscriptSegment, max int) TranscriptSegment {
	var cut bool
	seg.Text, cut = truncateRunes(seg.Text, max)
	seg.Truncated = seg.Truncated || cut
	return seg
}

// truncateRunes keeps at most max runes of s, never splitting a rune.
func truncateRunes(s string, max int) (string, bool) {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s, false
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i], true
		}
		n++
	}
	return s, false
}
