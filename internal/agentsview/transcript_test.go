package agentsview

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func seg(kind, text string) TranscriptSegment {
	return TranscriptSegment{Kind: kind, Text: text}
}

func toolSeg(tool, label, text string) TranscriptSegment {
	return TranscriptSegment{Kind: SegmentTool, Tool: tool, Label: label, Text: text}
}

func TestSplitContent_ClaudeInlineMarkers(t *testing.T) {
	m := Message{
		Role:        "assistant",
		HasThinking: true,
		HasToolUse:  true,
		Content: "[Thinking]\nLet me look.\nSecond line.\n[/Thinking]\n" +
			"I'll check the tree first.\n\n" +
			"[Bash: List recent commits]\n$ git log --oneline -5\n" +
			"[Read: /repo/internal/tree/projection.go]\n" +
			"[Tool: ToolSearch]\n\n" +
			"Done reading.",
		ThinkingText: "Let me look.\nSecond line.",
	}
	got := SplitContent(m)
	want := []TranscriptSegment{
		seg(SegmentThinking, "Let me look.\nSecond line."),
		seg(SegmentText, "I'll check the tree first."),
		toolSeg("Bash", "List recent commits", "$ git log --oneline -5"),
		toolSeg("Read", "/repo/internal/tree/projection.go", ""),
		toolSeg("Tool", "ToolSearch", ""),
		seg(SegmentText, "Done reading."),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments:\n got %#v\nwant %#v", got, want)
	}
}

func TestSplitContent_ThinkingOnlyInThinkingText(t *testing.T) {
	// antigravity-cli rows keep thinking out of the content.
	m := Message{
		Role:         "assistant",
		HasThinking:  true,
		HasToolUse:   true,
		Content:      "[Other: update_steps]\n[Bash: run_command]",
		ThinkingText: "  Planning the next step.  ",
		ToolCalls:    []ToolCall{{ToolName: "update_steps", Category: "Other"}, {ToolName: "run_command", Category: "Bash"}},
	}
	got := SplitContent(m)
	want := []TranscriptSegment{
		seg(SegmentThinking, "Planning the next step."),
		toolSeg("Other", "update_steps", ""),
		toolSeg("Bash", "run_command", ""),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments:\n got %#v\nwant %#v", got, want)
	}
}

func TestSplitContent_UserTextKeepsBrackets(t *testing.T) {
	// No tool use: a prompt that starts with "[Read ...]" or "[Bash]" is text.
	content := "[Bash]\n[Read: notes.md]\nPlease review [this](https://x).\n\n  indented line"
	got := SplitContent(Message{Role: "user", Content: content})
	want := []TranscriptSegment{seg(SegmentText, content)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments:\n got %#v\nwant %#v", got, want)
	}
}

func TestSplitContent_ToolHeaderEdgeCases(t *testing.T) {
	m := Message{
		Role:       "assistant",
		HasToolUse: true,
		Content: "[Grep: ^\\[(a|b)\\]$]\n" + // label holding brackets
			"[Read more](https://example.com) is a link, not a tool\n" +
			"[Edit: a.go] trailing text\n" +
			"[run_command]\n" + // a structured tool call's own name
			"[Unknown: x]",
		ToolCalls: []ToolCall{{ToolName: "run_command"}},
	}
	got := SplitContent(m)
	want := []TranscriptSegment{
		toolSeg("Grep", "^\\[(a|b)\\]$", ""),
		seg(SegmentText, "[Read more](https://example.com) is a link, not a tool"),
		toolSeg("Edit", "a.go", "trailing text"),
		toolSeg("run_command", "", ""),
		seg(SegmentText, "[Unknown: x]"),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments:\n got %#v\nwant %#v", got, want)
	}
}

func TestSplitContent_LegacyThinkingWithoutCloseMarker(t *testing.T) {
	m := Message{
		Role:        "assistant",
		HasThinking: true,
		Content:     "[Thinking]\nold style thought\n\nAnswer text.",
	}
	got := SplitContent(m)
	want := []TranscriptSegment{
		seg(SegmentThinking, "old style thought"),
		seg(SegmentText, "Answer text."),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments:\n got %#v\nwant %#v", got, want)
	}
}

func TestSplitContent_SameLineThinking(t *testing.T) {
	m := Message{Role: "assistant", HasThinking: true, Content: "[Thinking]quick[/Thinking]\nok"}
	got := SplitContent(m)
	want := []TranscriptSegment{seg(SegmentThinking, "quick"), seg(SegmentText, "ok")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments:\n got %#v\nwant %#v", got, want)
	}
}

func TestSplitContent_Truncates(t *testing.T) {
	long := strings.Repeat("界", maxTextRunes+10)
	got := SplitContent(Message{Role: "user", Content: long})
	if len(got) != 1 || !got[0].Truncated || utf8.RuneCountInString(got[0].Text) != maxTextRunes {
		t.Fatalf("text not capped: truncated=%v runes=%d", got[0].Truncated, utf8.RuneCountInString(got[0].Text))
	}
	if !utf8.ValidString(got[0].Text) {
		t.Fatal("truncation split a rune")
	}

	tool := SplitContent(Message{
		Role:       "assistant",
		HasToolUse: true,
		Content:    "[Bash: " + strings.Repeat("x", 400) + "]\n$ " + strings.Repeat("y", maxToolRunes),
	})
	if len(tool) != 1 || !tool[0].Truncated || utf8.RuneCountInString(tool[0].Text) != maxToolRunes ||
		utf8.RuneCountInString(tool[0].Label) != maxToolLabelRune {
		t.Fatalf("tool not capped: %+v", tool)
	}
}

func TestBuildTranscript_DropsSystemAndEmpty(t *testing.T) {
	msgs := []Message{
		{Ordinal: 0, Role: "user", Content: "hi", Timestamp: "2026-12-14T10:00:00Z"},
		{Ordinal: 1, Role: "user", Content: "hook output", IsSystem: true},
		{Ordinal: 2, Role: "system", Content: "compacted"},
		{Ordinal: 3, Role: "assistant", Content: "  \n "},
		{Ordinal: 4, Role: "assistant", Content: "hello"},
	}
	got := BuildTranscript(msgs)
	if len(got) != 2 || got[0].Ordinal != 0 || got[1].Ordinal != 4 {
		t.Fatalf("unexpected transcript: %+v", got)
	}
	if got[0].Timestamp != "2026-12-14T10:00:00Z" || got[0].Role != "user" {
		t.Fatalf("message fields lost: %+v", got[0])
	}
}

func TestHTTPClient_GetMessages(t *testing.T) {
	var gotPath, gotQuery, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		gotQuery = r.URL.RawQuery
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"messages":[{"ordinal":9,"role":"assistant","content":"hi","has_tool_use":false,"is_system":false,"tool_calls":[{"tool_name":"Bash","category":"Bash","input_json":"{}"}]}],"count":1}`))
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "tok")
	before := 10
	msgs, err := c.GetMessages(context.Background(), "codex:a/b", MessageQuery{Before: &before, Limit: 40})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/sessions/codex:a%2Fb/messages" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotQuery != "direction=desc&from=9&limit=40" {
		t.Fatalf("query = %q", gotQuery)
	}
	if gotAuth != "Bearer tok" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if len(msgs) != 1 || msgs[0].Ordinal != 9 || msgs[0].ToolCalls[0].ToolName != "Bash" {
		t.Fatalf("decoded = %+v", msgs)
	}

	// Newest page: no from.
	if _, err := c.GetMessages(context.Background(), "s1", MessageQuery{}); err != nil {
		t.Fatal(err)
	}
	if gotQuery != "direction=desc" {
		t.Fatalf("newest-page query = %q", gotQuery)
	}

	// Nothing is older than ordinal 0: no request at all.
	gotQuery = "unchanged"
	zero := 0
	msgs, err = c.GetMessages(context.Background(), "s1", MessageQuery{Before: &zero})
	if err != nil || len(msgs) != 0 || gotQuery != "unchanged" {
		t.Fatalf("before=0: msgs=%v err=%v query=%q", msgs, err, gotQuery)
	}
}

func TestHTTPClient_GetMessagesNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"detail":"session not found"}`))
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL, "").GetMessages(context.Background(), "nope", MessageQuery{})
	if !IsNotFound(err) {
		t.Fatalf("err = %v, want not found", err)
	}
}

func TestSplitContent_MultiLineShellCommandUsesToolCall(t *testing.T) {
	// AgentsView inlines "$ <command>" under the header, and the block ends at
	// the first blank line: a heredoc with blank lines spills into "text".
	cmd := "cat > a.txt <<'X'\nline one\n\nline two\nX\nwc -l a.txt"
	m := Message{
		Role:       "assistant",
		HasToolUse: true,
		Content:    "[Bash: Write file]\n$ " + cmd + "\n\nAll written.",
		ToolCalls: []ToolCall{{
			ToolName:  "Bash",
			Category:  "Bash",
			InputJSON: `{"command":"cat > a.txt <<'X'\nline one\n\nline two\nX\nwc -l a.txt","description":"Write file"}`,
		}},
	}
	got := SplitContent(m)
	want := []TranscriptSegment{
		toolSeg("Bash", "Write file", "$ "+cmd),
		seg(SegmentText, "All written."),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments:\n got %#v\nwant %#v", got, want)
	}

	// codex-style input uses "cmd"; a single-line command keeps the block as is.
	one := SplitContent(Message{
		Role:       "assistant",
		HasToolUse: true,
		Content:    "[Bash: run]\n$ ls",
		ToolCalls:  []ToolCall{{ToolName: "exec_command", Category: "Bash", InputJSON: `{"cmd":"ls"}`}},
	})
	if !reflect.DeepEqual(one, []TranscriptSegment{toolSeg("Bash", "run", "$ ls")}) {
		t.Fatalf("single-line: %#v", one)
	}
}

func TestSplitContent_ShellCommandWithBracketLine(t *testing.T) {
	// "[ -f x ]" starts a line inside the command: the content's tool block
	// stops there, the rest of the command must not show as text.
	cmd := "set -e\n[ -f go.mod ] && go test ./...\necho done"
	m := Message{
		Role:       "assistant",
		HasToolUse: true,
		Content:    "[Bash: Test]\n$ " + cmd,
		ToolCalls:  []ToolCall{{ToolName: "Bash", Category: "Bash", InputJSON: `{"command":"set -e\n[ -f go.mod ] && go test ./...\necho done"}`}},
	}
	got := SplitContent(m)
	if !reflect.DeepEqual(got, []TranscriptSegment{toolSeg("Bash", "Test", "$ "+cmd)}) {
		t.Fatalf("segments: %#v", got)
	}
}

func TestHTTPClient_GetMessagesTooLarge(t *testing.T) {
	// A body above the cap fails with ErrResponseTooLarge, not a JSON error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"messages":[{"ordinal":1,"role":"user","content":"`))
		chunk := []byte(strings.Repeat("x", 1<<20))
		for i := 0; i < (maxMessagesResponseBytes>>20)+2; i++ {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
		_, _ = w.Write([]byte(`"}]}`))
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL, "").GetMessages(context.Background(), "s", MessageQuery{})
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("err = %v, want ErrResponseTooLarge", err)
	}
}

func TestDecodeMessagesPage(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []int // ordinals
	}{
		{"fields around the messages", `{"count":2,"page":{"messages":[{"ordinal":7}]},"messages":[{"ordinal":3},{"ordinal":2}],"next":null}`, []int{3, 2}},
		{"null messages", `{"messages":null,"count":0}`, []int{}},
		{"empty", `{"messages":[]}`, []int{}},
		{"no messages field", `{"count":0}`, []int{}},
		{"null", `null`, []int{}},
	} {
		msgs, err := decodeMessagesPage(strings.NewReader(tc.body))
		if err != nil || msgs == nil || len(msgs) != len(tc.want) {
			t.Errorf("%s: %+v, %v", tc.name, msgs, err)
			continue
		}
		for i, m := range msgs {
			if m.Ordinal != tc.want[i] {
				t.Errorf("%s: message %d has ordinal %d, want %d", tc.name, i, m.Ordinal, tc.want[i])
			}
		}
	}
	for _, body := range []string{``, `[]`, `"x"`, `{"messages":{}}`, `{"messages":[1]}`, `{"messages":[{"ordinal":1}`, `{"messages":[{"ordinal":1}]`, `{"messages":[{"ordinal":1},`} {
		if msgs, err := decodeMessagesPage(strings.NewReader(body)); err == nil {
			t.Errorf("%q decoded as %+v, want an error", body, msgs)
		}
	}
}

// Tool results, which AgentMux does not use, can make a page tens of MB: reading one
// must not hold the page in memory.
func TestHTTPClient_GetMessagesDoesNotBufferThePage(t *testing.T) {
	const rows, resultBytes = 32, 1 << 20
	result := []byte(strings.Repeat("x", resultBytes))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"messages":[`))
		for i := range rows {
			if i > 0 {
				_, _ = w.Write([]byte(`,`))
			}
			_, _ = fmt.Fprintf(w, `{"ordinal":%d,"tool_calls":[{"tool_name":"Bash","result_content":"`, rows-i)
			_, _ = w.Write(result)
			_, _ = w.Write([]byte(`"}]}`))
		}
		_, _ = w.Write([]byte(`],"count":32}`))
	}))
	defer srv.Close()
	c := NewClient(srv.URL, "")
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	msgs, err := c.GetMessages(context.Background(), "s", MessageQuery{})
	runtime.ReadMemStats(&after)
	if err != nil || len(msgs) != rows || msgs[0].Ordinal != rows || msgs[rows-1].ToolCalls[0].ToolName != "Bash" {
		t.Fatalf("%d messages, %v", len(msgs), err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > rows*resultBytes/2 {
		t.Errorf("reading a %d MB page allocated %d MB", rows*resultBytes>>20, got>>20)
	}
}

func TestBuildTranscript_CodexSpecialFormats(t *testing.T) {
	patchBody := "*** Begin Patch\n*** Update File: a.go\n*** Update File: b.go\n*** End Patch"
	msgs := []Message{
		// Synthetic AGENTS.md-only user row -> dropped.
		{Ordinal: 0, Role: "user", Content: "# AGENTS.md\n<INSTRUCTIONS>\nrules\n</INSTRUCTIONS>"},
		// Synthetic environment_context followed by real prompt -> envelope stripped, prompt kept.
		{Ordinal: 1, Role: "user", Content: "<recommended_plugins>\np\n</recommended_plugins>\n<environment_context>\n<cwd>/repo</cwd>\n</environment_context>\nAdd Codex support"},
		// Codex turn_aborted and goal_context envelopes -> dropped.
		{Ordinal: 2, Role: "user", Content: "<turn_aborted>\nuser interrupted\n</turn_aborted>"},
		{Ordinal: 3, Role: "user", Content: `<codex_internal_context source="goal">Keep going</codex_internal_context>`},
		// Compaction boundary -> dropped.
		{Ordinal: 4, Role: "assistant", Content: "Compacted summary", IsCompactBoundary: true},
		// Orphan Codex subagent notification marked as role=user + source_subtype=tool_result -> folded assistant tool segment (NOT a user bubble).
		{Ordinal: 5, Role: "user", SourceSubtype: "tool_result", Content: "All unit tests passed in subagent."},
		// Raw <subagent_notification> XML/JSON on user row -> parsed & folded.
		{Ordinal: 6, Role: "user", Content: `<subagent_notification>{"agent_id":"a1","agent_path":"/root/reviewer","status":{"completed":"LGTM"}}</subagent_notification>`},
		// Legacy Codex `shell` tool using []string command array with multiline script.
		{
			Ordinal:    7,
			Role:       "assistant",
			HasToolUse: true,
			Content:    "[Bash]\n$ set -e",
			ToolCalls: []ToolCall{{
				ToolName:  "shell",
				Category:  "Bash",
				InputJSON: `{"command":["bash","-lc","set -e\ngo test ./..."]}`,
			}},
		},
		// Multi-file apply_patch emits N ToolCalls for 1 "[Edit: ...]" header; subsequent Bash call stays aligned.
		{
			Ordinal:    8,
			Role:       "assistant",
			HasToolUse: true,
			Content:    "[Edit: a.go (+1 more)]\na.go\nb.go\n[Bash: verify]\n$ echo 1",
			ToolCalls: []ToolCall{
				{ToolName: "apply_patch", Category: "Edit", InputJSON: patchBody},
				{ToolName: "apply_patch", Category: "Edit", InputJSON: patchBody},
				{ToolName: "exec_command", Category: "Bash", InputJSON: `{"cmd":"echo 1\necho 2"}`},
			},
		},
		// [Skill: name]...[/Skill] block spanning blank lines.
		{
			Ordinal:    9,
			Role:       "assistant",
			HasToolUse: true,
			Content:    "[Skill: review]\nStep 1\n\nStep 2\n[/Skill]\n\nFinished.",
			ToolCalls:  []ToolCall{{ToolName: "Skill", Category: "Skill"}},
		},
	}

	got := BuildTranscript(msgs)
	if len(got) != 6 {
		t.Fatalf("got %d messages, want 6: %#v", len(got), got)
	}

	// 1. User prompt stripped of Codex envelopes.
	if got[0].Ordinal != 1 || got[0].Role != "user" || !reflect.DeepEqual(got[0].Segments, []TranscriptSegment{seg(SegmentText, "Add Codex support")}) {
		t.Fatalf("msg[0] = %#v", got[0])
	}
	// 2. Orphan subagent notification folded as assistant tool, NOT user.
	if got[1].Ordinal != 5 || got[1].Role != "assistant" || got[1].Segments[0].Kind != SegmentTool || got[1].Segments[0].Text != "All unit tests passed in subagent." {
		t.Fatalf("msg[1] = %#v", got[1])
	}
	// 3. Raw <subagent_notification> parsed cleanly.
	if got[2].Ordinal != 6 || got[2].Role != "assistant" || got[2].Segments[0] != toolSeg("Subagent", "reviewer (completed)", "LGTM") {
		t.Fatalf("msg[2] = %#v", got[2])
	}
	// 4. Legacy Codex shell array command restored in full.
	if got[3].Ordinal != 7 || !reflect.DeepEqual(got[3].Segments, []TranscriptSegment{toolSeg("Bash", "", "$ set -e\ngo test ./...")}) {
		t.Fatalf("msg[3] = %#v", got[3])
	}
	// 5. Multi-file apply_patch didn't misalign the subsequent exec_command ToolCall.
	want5 := []TranscriptSegment{
		toolSeg("Edit", "a.go (+1 more)", "a.go\nb.go"),
		toolSeg("Bash", "verify", "$ echo 1\necho 2"),
	}
	if got[4].Ordinal != 8 || !reflect.DeepEqual(got[4].Segments, want5) {
		t.Fatalf("msg[4] = %#v, want %#v", got[4].Segments, want5)
	}
	// 6. Skill block across blank lines + trailing text.
	want6 := []TranscriptSegment{
		toolSeg("Skill", "review", "Step 1\n\nStep 2"),
		seg(SegmentText, "Finished."),
	}
	if got[5].Ordinal != 9 || !reflect.DeepEqual(got[5].Segments, want6) {
		t.Fatalf("msg[5] = %#v, want %#v", got[5].Segments, want6)
	}
}
