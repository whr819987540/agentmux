package archive

import (
	"strings"
	"testing"

	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
)

func TestPlanRestore_CodexUsesPositionalResumeAndStripsRevertSuffix(t *testing.T) {
	reg := provider.NewRegistry(
		provider.NewCodexProviderWithOptions(provider.CodexOptions{Binary: "codex"}),
	)
	threadID := "019d0000-0000-7000-8000-000000000001"
	rolloutID := "019d0000-0000-7000-8000-000000000099"
	row := store.SessionArchive{
		AgentType:   "codex",
		ProfileID:   "codex",
		AVSessionID: "codex:" + threadID + "_" + rolloutID,
		RawCID:      threadID + "_" + rolloutID,
		LaunchMode:  "direct",
	}

	plan, err := PlanRestore(row, reg, PlanOptions{})
	if err != nil {
		t.Fatalf("PlanRestore: %v", err)
	}
	if plan.Kind != RestoreResume {
		t.Fatalf("Kind = %q, want %q", plan.Kind, RestoreResume)
	}
	if plan.ResumeCID != threadID {
		t.Fatalf("ResumeCID = %q, want %q", plan.ResumeCID, threadID)
	}
	if !strings.HasPrefix(plan.Display, "codex resume ") || strings.Contains(plan.Display, "--resume") {
		t.Fatalf("Display = %q, want `codex resume ...`", plan.Display)
	}
	if !strings.Contains(plan.ShellCommand, "codex resume ") || strings.Contains(plan.ShellCommand, "--resume") {
		t.Fatalf("ShellCommand = %q", plan.ShellCommand)
	}
}
