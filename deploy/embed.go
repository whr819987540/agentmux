// Package deploy embeds the deployment files that `agentmux hooks install`
// writes on the host (R3-M-21). The rest of this directory is copied into
// release archives as is.
package deploy

import _ "embed"

// HookForwarder is agentmux_hook.py, the hook forwarder for Claude Code,
// Codex CLI and the Antigravity CLI.
//
//go:embed agentmux_hook.py
var HookForwarder []byte
