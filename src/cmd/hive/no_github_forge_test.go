package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// hivecommons/hive#20222: nonGitHubForge feeds HIVE_NO_GITHUB_FORGE, which
// picks the gh wrapper's denial wording. It must be empty on any hive with a
// GitHub repo, and report "forgejo" only when every repo resolves to Forgejo,
// the same predicate the scheduler's hiveOnForgejoOnly uses for the kick text.
func TestNonGitHubForge(t *testing.T) {
	repos := []string{"org/a", "org/b"}
	for _, tc := range []struct {
		name     string
		forge    string
		policies []config.RepoPolicy
		want     string
	}{
		{name: "github hive", forge: "", want: ""},
		{name: "forgejo-only hive", forge: config.ForgeForgejo, want: config.ForgeForgejo},
		{name: "gitlab-only hive", forge: config.ForgeGitLab, want: config.ForgeGitLab},
		{
			name:     "forgejo hive with one repo on github",
			forge:    config.ForgeForgejo,
			policies: []config.RepoPolicy{{Repo: "org/b", Forge: config.ForgeGitHub}},
			want:     "",
		},
		{
			name:     "forgejo hive with one repo on gitlab",
			forge:    config.ForgeForgejo,
			policies: []config.RepoPolicy{{Repo: "org/b", Forge: config.ForgeGitLab}},
			want:     nonGitHubForgeMixed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Project: config.ProjectConfig{
				Org: "org", Repos: repos, Forge: tc.forge, RepoPolicies: tc.policies,
			}}
			b := &boot{cfg: cfg}
			if got := b.nonGitHubForge(); got != tc.want {
				t.Errorf("nonGitHubForge() = %q, want %q", got, tc.want)
			}
		})
	}
	if got := (&boot{}).nonGitHubForge(); got != "" {
		t.Errorf("nonGitHubForge() with nil cfg = %q, want empty", got)
	}
}
