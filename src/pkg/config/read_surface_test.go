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
