package version

import "strings"

const (
	// DefaultVersion is the fallback release version embedded in binaries when not overridden via -ldflags.
	DefaultVersion = "v0.10.2"

	// DefaultGitHubRepo is the upstream GitHub repository used for release update checks.
	DefaultGitHubRepo = "whr819987540/agentmux"
)

// Version holds the current AgentMux server version.
// Release builds override this at link time with:
//   -ldflags "-X github.com/whr-pc/agentmux/internal/version.Version=vX.Y.Z"
var Version = DefaultVersion

// Normalized returns Version with a leading "v" prefix (e.g. "v0.8.1").
func Normalized() string {
	v := strings.TrimSpace(Version)
	if v == "" {
		return DefaultVersion
	}
	if !strings.HasPrefix(v, "v") && !strings.HasPrefix(v, "V") {
		return "v" + v
	}
	return "v" + v[1:]
}
