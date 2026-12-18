package config

import (
	"strings"
	"testing"
)

func TestRepoReviewEventDefaultsToComment(t *testing.T) {
	cfg := &Config{}
	cfg.Project.Org = "acme"
	cfg.Project.RepoPolicies = []RepoPolicy{
		{Repo: "widget", ReviewEvent: "request_changes"},
		{Repo: "gadget"},
		{Repo: "gizmo", ReviewEvent: "request-changes"},
	}
	for repo, want := range map[string]bool{
		"widget":      true,
		"acme/widget": true,
		"gadget":      false,
		"gizmo":       true,
		"unlisted":    false,
	} {
		if got := cfg.RepoRequestsChanges(repo); got != want {
			t.Errorf("RepoRequestsChanges(%q) = %v, want %v", repo, got, want)
		}
	}
	var nilCfg *Config
	if nilCfg.RepoRequestsChanges("widget") {
		t.Error("a nil config must read as comment")
	}
}

func TestValidateRepoReviewEventIsStrict(t *testing.T) {
	cfg := &Config{}
	cfg.Project.RepoPolicies = []RepoPolicy{{Repo: "a"}, {Repo: "b", ReviewEvent: "comment"}, {Repo: "c", ReviewEvent: "request_changes"}}
	if err := cfg.validateRepoReviewEvent(); err != nil {
		t.Fatalf("valid values refused: %v", err)
	}
	cfg.Project.RepoPolicies = append(cfg.Project.RepoPolicies, RepoPolicy{Repo: "d", ReviewEvent: "approve"})
	if err := cfg.validateRepoReviewEvent(); err == nil || !strings.Contains(err.Error(), "repo_policies[3].review_event") {
		t.Fatalf("approve accepted or error unclear: %v", err)
	}
}

// A row whose only override is review_event is not empty: clearing another
// override (auto_merge, a hold, label_driven) from the dashboard prunes empty
// rows, and must not drop the repo back to comment.
func TestRepoPolicyWithReviewEventIsNotEmpty(t *testing.T) {
	if repoPolicyHasNoOverrides(RepoPolicy{Repo: "widget", ReviewEvent: "request_changes"}) {
		t.Fatal("a row setting review_event reads as having no overrides and would be pruned")
	}
	if !repoPolicyHasNoOverrides(RepoPolicy{Repo: "widget"}) {
		t.Fatal("a bare row reads as having overrides")
	}
}
