package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The GitHub request watchers' repo check (hivecommons/hive#22102) leaves a
// request for the forge relay only on a mixed hive, and only for a repo that
// is not on GitHub.
func TestRequestRepoOnGitHub(t *testing.T) {
	ghOnly := &config.Config{}
	ghOnly.Project.Repos = []string{"a", "b"}

	ghWithForgeRepo := &config.Config{}
	ghWithForgeRepo.Project.Repos = []string{"a", "b"}
	ghWithForgeRepo.Project.RepoPolicies = []config.RepoPolicy{{Repo: "b", Forge: config.ForgeGitea}}

	cases := []struct {
		name string
		cfg  *config.Config
		repo string
		want bool
	}{
		{"nil config", nil, "b", true},
		{"github only", ghOnly, "b", true},
		{"forge only", forgejoOnlyConfig("https://fj.example"), "widgets", true},
		{"mixed: GitHub repo", ghWithForgeRepo, "a", true},
		{"mixed: forge repo", ghWithForgeRepo, "b", false},
		{"forge hive with a GH repo: GitHub repo", mixedHiveConfig("https://fj.example"), "gh-repo", true},
		{"forge hive with a GH repo: forge repo", mixedHiveConfig("https://fj.example"), "widgets", false},
	}
	for _, tc := range cases {
		cfg := tc.cfg
		check := requestRepoOnGitHub(func() *config.Config { return cfg })
		if got := check(tc.repo); got != tc.want {
			t.Errorf("%s: requestRepoOnGitHub(%q) = %v, want %v", tc.name, tc.repo, got, tc.want)
		}
	}
}

// The check reads the config live: a reload that stops mixing forges hands
// the forge repo's requests back to the GitHub watchers.
func TestRequestRepoOnGitHubReadsConfigLive(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Repos = []string{"a", "b"}
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "b", Forge: config.ForgeGitea}}
	check := requestRepoOnGitHub(func() *config.Config { return cfg })
	if check("b") {
		t.Fatal("forge repo on a mixed hive was not left for the forge relay")
	}
	cfg.Project.RepoPolicies = nil
	if !check("b") {
		t.Fatal("after the reload b is on GitHub, but the check still refuses it")
	}
}
