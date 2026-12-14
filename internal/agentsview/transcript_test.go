package agentsview

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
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
