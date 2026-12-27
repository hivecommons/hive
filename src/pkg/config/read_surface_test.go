package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestIssueListingBlocked(t *testing.T) {
	var nilCfg *Config
	if nilCfg.IssueListingBlocked("guide") {
		t.Error("nil config must not block")
	}
	enforcedOnly := &Config{WriteSurface: WriteSurfaceConfig{Enforce: []string{WriteSurfaceAllowAll}}}
	if enforcedOnly.IssueListingBlocked("guide") {
		t.Error("write_surface.enforce must not block issue listing; it is a separate opt-in")
	}

	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"guide":   {},
				"guide-2": {ReplicaOf: "guide"},
				"scanner": {},
			},
		},
	}
	if err := yaml.Unmarshal([]byte("block_issue_listing: [\" Guide \"]\n"), &cfg.ReadSurface); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"guide":   true,
		"GUIDE":   true,
		"guide-2": true, // replica follows its base lane
		"scanner": false,
		"":        false,
	} {
		if got := cfg.IssueListingBlocked(name); got != want {
			t.Errorf("IssueListingBlocked(%q) = %v, want %v", name, got, want)
		}
	}

	cfg.ReadSurface.BlockIssueListing = []string{WriteSurfaceAllowAll}
	if !cfg.IssueListingBlocked("scanner") || cfg.IssueListingBlocked("") {
		t.Error(`"*" must cover every named lane and no unnamed caller`)
	}
}

func TestPRListingBlocked(t *testing.T) {
	var nilCfg *Config
	if nilCfg.PRListingBlocked("guide") {
		t.Error("nil config must not block")
	}
	issueOnly := &Config{ReadSurface: ReadSurfaceConfig{BlockIssueListing: []string{"guide"}}}
	if issueOnly.PRListingBlocked("guide") {
		t.Error("block_issue_listing must not block PR listing; it is a separate opt-in")
	}

	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"guide":   {},
				"guide-2": {ReplicaOf: "guide"},
				"scanner": {},
			},
		},
	}
	if err := yaml.Unmarshal([]byte("block_pr_listing: [\" Guide \"]\n"), &cfg.ReadSurface); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"guide":   true,
		"GUIDE":   true,
		"guide-2": true, // replica follows its base lane
		"scanner": false,
		"":        false,
	} {
		if got := cfg.PRListingBlocked(name); got != want {
			t.Errorf("PRListingBlocked(%q) = %v, want %v", name, got, want)
		}
	}

	cfg.ReadSurface.BlockPRListing = []string{WriteSurfaceAllowAll}
	if !cfg.PRListingBlocked("scanner") || cfg.PRListingBlocked("") {
		t.Error(`"*" must cover every named lane and no unnamed caller`)
	}
}

func TestUnlistedRepoReadsBlocked(t *testing.T) {
	var nilCfg *Config
	if nilCfg.UnlistedRepoReadsBlocked("guide") || nilCfg.RepoListedForReads("o/r") {
		t.Error("nil config must not block or list anything")
	}
	issueOnly := &Config{ReadSurface: ReadSurfaceConfig{BlockIssueListing: []string{"guide"}}}
	if issueOnly.UnlistedRepoReadsBlocked("guide") {
		t.Error("block_issue_listing must not block unlisted repo reads; it is a separate opt-in")
	}

	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			Agents: map[string]AgentConfig{
				"sec-check":   {},
				"sec-check-2": {ReplicaOf: "sec-check"},
				"scanner":     {},
			},
		},
		Project: ProjectConfig{
			Org:            "marinated",
			Repos:          []string{"config", "other/tool"},
			ReferenceRepos: []ReferenceRepo{{Repo: "Publisher/Image"}},
		},
	}
	if err := yaml.Unmarshal([]byte("block_unlisted_repos: [\" Sec-Check \"]\n"), &cfg.ReadSurface); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"sec-check":   true,
		"SEC-CHECK":   true,
		"sec-check-2": true,
		"scanner":     false,
		"":            false,
	} {
		if got := cfg.UnlistedRepoReadsBlocked(name); got != want {
			t.Errorf("UnlistedRepoReadsBlocked(%q) = %v, want %v", name, got, want)
		}
	}
	for repo, want := range map[string]bool{
		"marinated/config": true,
		"Marinated/Config": true,
		"other/tool":       true,
		"publisher/image":  true,
		"publisher/other":  false,
		"marinated/secret": false,
		"config":           false,
		"":                 false,
	} {
		if got := cfg.RepoListedForReads(repo); got != want {
			t.Errorf("RepoListedForReads(%q) = %v, want %v", repo, got, want)
		}
	}
}
