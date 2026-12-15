package tree

import (
	"path/filepath"
	"strings"

	"github.com/whr-pc/agentmux/internal/provider"
	"github.com/whr-pc/agentmux/internal/store"
)

// Error messages the syncer stores on rows that timed out.
const (
	errIngestTimeout  = "timed out waiting for agentsview ingestion (404)"
	errNoChildTimeout = "timed out waiting for child session ID"
)

// avAgentName maps an AgentMux agent type to the agent name AgentsView uses.
func avAgentName(agentType string) string {
	if agentType == "agy" {
		return "antigravity-cli"
	}
	return agentType
}

// dirWatched reports whether AgentsView may ingest sessions under dir: one of the
// watched directories is dir or one of its ancestors, or lies inside dir (a partial
// watch AgentMux cannot judge, so it is not reported as missing).
func dirWatched(dir string, watched []string) bool {
	dir = filepath.Clean(dir)
	for _, w := range watched {
		w = strings.TrimSpace(w)
		if w == "" {
			continue
		}
		w = filepath.Clean(w)
		if pathWithin(dir, w) || pathWithin(w, dir) {
			return true
		}
	}
	return false
}

// pathWithin reports whether p is base or lies under it.
func pathWithin(p, base string) bool {
	rel, err := filepath.Rel(base, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// failedContinuationReason explains a failed row to the user and, when AgentsView does
// not watch the directory the child session lives in, returns that directory too.
// det is the live pane's detection (nil if none); agentDirs is AgentsView's watched
// directories per agent (nil when unknown).
func failedContinuationReason(row store.PendingContinuation, det *provider.DetectedSession, agentDirs map[string][]string) (reason, missingDir string) {
	if row.ChildAVSessionID == "" {
		return "该会话还没有开始对话（还没有会话 ID），发出第一条消息后会自动同步", ""
	}
	if strings.HasPrefix(row.ErrorMessage, badRequestErrorPrefix) {
		return "AgentsView 拒绝了这条父子关系（" + row.ErrorMessage + "），可手动调整父会话", ""
	}
	sourceDir := ""
	if det != nil && det.AVSessionID == row.ChildAVSessionID {
		sourceDir = det.SourceDir
	}
	if sourceDir != "" && agentDirs != nil && !dirWatched(sourceDir, agentDirs[avAgentName(row.AgentType)]) {
		return "AgentsView 没有导入该会话所在的目录 " + sourceDir + "，在 AgentsView 中添加该目录后会自动同步", sourceDir
	}
	if row.ErrorMessage == errIngestTimeout || row.ErrorMessage == "" {
		return "AgentsView 一直没有收录该会话，后台每 5 分钟重试一次，也可右键「立即同步父子关系」", ""
	}
	return "推送到 AgentsView 失败（" + row.ErrorMessage + "），后台每 5 分钟重试一次", ""
}
