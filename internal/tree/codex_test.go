package tree

import (
	"context"
	"testing"

	"github.com/whr-pc/agentmux/internal/agentsview"
	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/state"
	"github.com/whr-pc/agentmux/internal/tmux"
)

func TestBuildTree_CodexGhostParentAndContinuationReason(t *testing.T) {
	parentID := "codex:019d0000-0000-7000-8000-000000000001"
	childID := "codex:019d0000-0000-7000-8000-000000000002"

	mt := &mockTmux{
		sessions: []tmux.Session{{ID: "$1", Name: "proj-1", CreatedAt: 1700000001}},
		panes: []tmux.Pane{{
			SessionID: "$1", WindowID: "@1", WindowActive: true,
			PaneID: "%1", PaneActive: true, Command: "codex", PID: 0, CWD: "/repo",
		}},
	}
	av := &mockAV{
		sessions: map[string]agentsview.Session{
			parentID: {ID: parentID, Agent: "codex", Project: "proj", FirstMessage: "Parent Codex task", CWD: "/repo"},
			childID:  {ID: childID, Agent: "codex", Project: "proj", FirstMessage: "Child Codex task", CWD: "/repo"},
		},
		continuations: []agentsview.Continuation{
			{SessionID: childID, PreviousSessionID: parentID},
		},
	}
	codexProv := &stubCodexProvider{
		det: &provider.DetectedSession{
			AgentType:   "codex",
			Profile:     &provider.Profile{ID: "codex", Label: "codex", AgentType: "codex", Color: provider.CodexColor},
			RawCID:      "019d0000-0000-7000-8000-000000000002",
			AVSessionID: childID,
			Title:       "Child Codex task",
			SourceDir:   "/home/u/.codex/sessions",
		},
	}
	reg := provider.NewRegistry(codexProv)
	sm := state.NewMachine(nil)
	b := NewBuilder(mt, av, nil, reg, nil, sm)

	res, err := b.Build(context.Background(), false)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if len(res.Tree.Roots) != 1 {
		t.Fatalf("roots = %d, want 1", len(res.Tree.Roots))
	}
	ghost := res.Tree.Roots[0]
	if ghost.Kind != "ghost" || ghost.AgentType != "codex" || ghost.ProfileID != "codex" || ghost.ProfileColor != provider.CodexColor {
		t.Fatalf("ghost = %+v", ghost)
	}
	if len(ghost.Children) != 1 || ghost.Children[0].AgentType != "codex" || ghost.Children[0].AVSessionID != childID {
		t.Fatalf("children = %+v", ghost.Children)
	}
	if got := avAgentName("codex"); got != "codex" {
		t.Fatalf("avAgentName(codex) = %q", got)
	}
}

type stubCodexProvider struct {
	det *provider.DetectedSession
}

func (s *stubCodexProvider) Type() string                                   { return "codex" }
func (s *stubCodexProvider) MatchCommand(paneCmd string, _ int) bool        { return paneCmd == "codex" }
func (s *stubCodexProvider) InspectPane(_ string, _ int, _ string) (*provider.DetectedSession, error) {
	return s.det, nil
}
func (s *stubCodexProvider) Profiles() []provider.Profile {
	return []provider.Profile{{ID: "codex", Label: "codex", AgentType: "codex", Color: provider.CodexColor}}
}
func (s *stubCodexProvider) BuildLaunchPlan(provider.LaunchRequest) (provider.LaunchPlan, error) {
	return provider.LaunchPlan{}, nil
}
func (s *stubCodexProvider) ParseHook([]byte) (*provider.HookSignal, error) { return nil, nil }
