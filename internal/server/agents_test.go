package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/tmux"
)

const (
	agentCIDA     = "aaaaaaaa-1111-4aaa-8aaa-aaaaaaaaaaaa"
	agentCIDB     = "bbbbbbbb-2222-4bbb-8bbb-bbbbbbbbbbbb"
	agentCIDOther = "cccccccc-3333-4ccc-8ccc-cccccccccccc"
)

// setupMultiAgentEnv builds tmux session $20 with two Claude panes (one of them
// unknown to AgentsView), a shell pane, and tmux session $21 with one Claude pane.
func setupMultiAgentEnv(t *testing.T) *claudeE2EEnv {
	t.Helper()
	env := setupClaudeE2EEnv(t)
	env.writeFakeClaudePID(t, 2001, agentCIDA, "/tmp/proj", nil)
	env.writeFakeClaudePID(t, 2002, agentCIDB, "/tmp/proj/sub", nil)
	env.writeFakeClaudePID(t, 2003, agentCIDOther, "/tmp/proj", nil)

	env.tmux.mu.Lock()
	env.tmux.sessions = []tmux.Session{
		{ID: "$20", Name: "agentmux-1", CreatedAt: 1700000020, CCProject: "agentmux"},
		{ID: "$21", Name: "agentmux-2", CreatedAt: 1700000021, CCProject: "agentmux"},
	}
	env.tmux.panes = []tmux.Pane{
		{SessionID: "$20", WindowID: "@21", WindowActive: false, PaneID: "%31", PaneActive: true, Command: "2.1.336", PID: 2002, CWD: "/tmp/proj/sub"},
		{SessionID: "$20", WindowID: "@20", WindowActive: true, PaneID: "%30", PaneActive: true, Command: "2.1.336", PID: 2001, CWD: "/tmp/proj"},
		{SessionID: "$20", WindowID: "@20", WindowActive: true, PaneID: "%32", PaneActive: false, Command: "zsh", CWD: "/tmp/proj"},
		{SessionID: "$21", WindowID: "@22", WindowActive: true, PaneID: "%33", PaneActive: true, Command: "2.1.336", PID: 2003, CWD: "/tmp/proj"},
	}
	env.tmux.mu.Unlock()

	env.av.mu.Lock()
	env.av.sessions[agentCIDA] = agentsview.Session{ID: agentCIDA, Agent: "claude", DisplayName: "实现登录", FirstMessage: "please add login"}
	env.av.sessions[agentCIDOther] = agentsview.Session{ID: agentCIDOther, Agent: "claude", DisplayName: "other"}
	env.av.mu.Unlock()
	return env
}

func TestListSessionAgents_ListsEveryAgentPane(t *testing.T) {
	env := setupMultiAgentEnv(t)

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/sessions/$20/agents", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp sessionAgentsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.TmuxSessionName != "agentmux-1" {
		t.Fatalf("tmux_session_name = %q", resp.TmuxSessionName)
	}
	if len(resp.Agents) != 2 {
		t.Fatalf("want 2 agents (shell pane skipped), got %+v", resp.Agents)
	}
	a, b := resp.Agents[0], resp.Agents[1]
	if a.PaneID != "%30" || a.AVSessionID != agentCIDA || !a.Active || a.AgentType != "claude" {
		t.Fatalf("first agent = %+v", a)
	}
	if !a.InAgentsView || a.DisplayName != "实现登录" || a.FirstMessage != "please add login" {
		t.Fatalf("first agent AgentsView fields = %+v", a)
	}
	if b.PaneID != "%31" || b.AVSessionID != agentCIDB || b.Active || b.InAgentsView || b.DisplayName != "" {
		t.Fatalf("second agent = %+v", b)
	}

	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/sessions/$99/agents", env.token, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tmux status = %d", rec.Code)
	}
	rec = doAuthReq(t, env.handler, http.MethodGet, "/api/sessions/bogus/agents", env.token, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid tmux id status = %d", rec.Code)
	}
}

func TestRenameAgentSession_WritesAgentsViewDisplayName(t *testing.T) {
	env := setupMultiAgentEnv(t)

	rec := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/$20/agent-name", env.token, map[string]any{
		"av_session_id": agentCIDA,
		"name":          "  修复登录\n bug\t",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var out renameAgentSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.DisplayName != "修复登录 bug" || out.AVSessionID != agentCIDA {
		t.Fatalf("response = %+v", out)
	}
	if got := env.av.renameCalls; len(got) != 1 || got[0] != [2]string{agentCIDA, "修复登录 bug"} {
		t.Fatalf("AgentsView rename calls = %v", got)
	}
	// The tmux session itself is left alone.
	if len(env.tmux.renameCalls) != 0 {
		t.Fatalf("tmux renamed unexpectedly: %v", env.tmux.renameCalls)
	}

	// An empty name clears the override in AgentsView.
	rec = doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/$20/agent-name", env.token, map[string]any{
		"av_session_id": agentCIDA,
		"name":          "   ",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("clear status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if last := env.av.renameCalls[len(env.av.renameCalls)-1]; last != [2]string{agentCIDA, ""} {
		t.Fatalf("clear call = %v", last)
	}
}

func TestRenameAgentSession_RejectsAgentsOutsideTheTmuxSession(t *testing.T) {
	env := setupMultiAgentEnv(t)

	cases := []struct {
		name   string
		tmuxID string
		avID   string
		want   int
	}{
		{"agent of another tmux session", "$20", agentCIDOther, http.StatusNotFound},
		{"arbitrary AgentsView id", "$20", "antigravity-cli:deadbeef", http.StatusNotFound},
		{"missing av id", "$20", "", http.StatusBadRequest},
		{"unknown tmux session", "$99", agentCIDA, http.StatusNotFound},
		{"not yet in AgentsView", "$20", agentCIDB, http.StatusNotFound},
	}
	for _, tc := range cases {
		rec := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/"+tc.tmuxID+"/agent-name", env.token, map[string]any{
			"av_session_id": tc.avID,
			"name":          "x",
		})
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d (body=%s)", tc.name, rec.Code, tc.want, rec.Body.String())
		}
	}
	// Only the "not yet in AgentsView" case reaches AgentsView, and it fails there.
	if got := env.av.renameCalls; len(got) != 1 || got[0][0] != agentCIDB {
		t.Fatalf("AgentsView rename calls = %v", got)
	}

	env.av.mu.Lock()
	env.av.renameErr = &agentsview.APIError{StatusCode: http.StatusServiceUnavailable, Message: "down"}
	env.av.mu.Unlock()
	rec := doAuthReq(t, env.handler, http.MethodPatch, "/api/sessions/$20/agent-name", env.token, map[string]any{
		"av_session_id": agentCIDA,
		"name":          "x",
	})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("AgentsView failure status = %d, want 502", rec.Code)
	}
}

func TestSanitizeAgentDisplayName(t *testing.T) {
	long := make([]rune, 0, 300)
	for i := 0; i < 300; i++ {
		long = append(long, '名')
	}
	cases := map[string]string{
		"":               "",
		"  a  b ":        "a b",
		"line1\r\nline2": "line1 line2",
		"tab\there\x00!": "tab here !",
		string(long):     string(long[:maxAgentDisplayNameRunes]),
		"中文 名称":          "中文 名称",
	}
	for in, want := range cases {
		if got := sanitizeAgentDisplayName(in); got != want {
			t.Errorf("sanitizeAgentDisplayName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestListSessionAgents_OmitsSlashCommandFirstMessage(t *testing.T) {
	env := setupMultiAgentEnv(t)
	env.av.mu.Lock()
	env.av.sessions[agentCIDA] = agentsview.Session{ID: agentCIDA, Agent: "claude", FirstMessage: "/model"}
	env.av.sessions[agentCIDOther] = agentsview.Session{ID: agentCIDOther, Agent: "claude", FirstMessage: "/boost run checks"}
	env.av.mu.Unlock()

	rec := doAuthReq(t, env.handler, http.MethodGet, "/api/sessions/$20/agents", env.token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var resp sessionAgentsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp.Agents) == 0 || resp.Agents[0].FirstMessage != "" {
		t.Fatalf("slash-command FirstMessage should be omitted, got %+v", resp.Agents)
	}

	rec2 := doAuthReq(t, env.handler, http.MethodGet, "/api/sessions/$21/agents", env.token, nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec2.Code, rec2.Body.String())
	}
	var resp2 sessionAgentsResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(resp2.Agents) != 1 || resp2.Agents[0].FirstMessage != "/boost run checks" {
		t.Fatalf("prompt-carrying slash FirstMessage should be preserved, got %+v", resp2.Agents)
	}
}
