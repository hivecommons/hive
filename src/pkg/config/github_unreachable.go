package config

import (
	"os"
	"strconv"
	"strings"
)

const (
	// DefaultGitHubUnreachableThreshold is the consecutive failed governor
	// ticks before the dashboard reports GitHub as unreachable.
	DefaultGitHubUnreachableThreshold = 3
	// GitHubUnreachableThresholdEnv overrides github.unreachable_threshold.
	GitHubUnreachableThresholdEnv = "HIVE_GITHUB_UNREACHABLE_THRESHOLD"
)

// EffectiveUnreachableThreshold resolves the env override, then the YAML key,
// then the default. Non-positive or unparsable values fall through.
func (g GitHubConfig) EffectiveUnreachableThreshold() int {
	if raw := strings.TrimSpace(os.Getenv(GitHubUnreachableThresholdEnv)); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	if g.UnreachableThreshold > 0 {
		return g.UnreachableThreshold
	}
	return DefaultGitHubUnreachableThreshold
}
