package config

import "testing"

func TestEffectiveUnreachableThreshold(t *testing.T) {
	g := GitHubConfig{}
	if got := g.EffectiveUnreachableThreshold(); got != DefaultGitHubUnreachableThreshold {
		t.Fatalf("default = %d", got)
	}
	g.UnreachableThreshold = 5
	if got := g.EffectiveUnreachableThreshold(); got != 5 {
		t.Fatalf("yaml = %d", got)
	}
	t.Setenv(GitHubUnreachableThresholdEnv, "7")
	if got := g.EffectiveUnreachableThreshold(); got != 7 {
		t.Fatalf("env = %d", got)
	}
	t.Setenv(GitHubUnreachableThresholdEnv, "bogus")
	if got := g.EffectiveUnreachableThreshold(); got != 5 {
		t.Fatalf("bad env = %d", got)
	}
}
