package main

import (
	"context"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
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

// On a mixed hive the forge relay answers every request the GitHub watchers
// leave for it (a forge repo's pr, issue, push-branch and drop-box review
// requests), so none waits unanswered, and leaves every other request to the
// GitHub watchers.
func TestForgeRelayServesLeftRequestsOnMixedHive(t *testing.T) {
	h := newRelayHarness(t)
	h.cfg = mixedHiveConfig("https://fj.example")
	if !hiveMixesForges(h.cfg) {
		t.Fatal("mixedHiveConfig is not a mixed hive")
	}
	left := requestRepoOnGitHub(func() *config.Config { return h.cfg })
	if left("widgets") || !left("gh-repo") {
		t.Fatal("the GitHub watchers would not leave widgets, and only widgets, for the forge relay")
	}

	forgePR := writeRelayRequest(t, h.relay.prDir, "a.json", goodPR())
	ghPRReq := goodPR()
	ghPRReq.Repo = "gh-repo"
	ghPR := writeRelayRequest(t, h.relay.prDir, "b.json", ghPRReq)
	noRepoReq := goodPR()
	noRepoReq.Repo = ""
	noRepo := writeRelayRequest(t, h.relay.prDir, "c.json", noRepoReq)
	forgeIssue := writeRelayRequest(t, h.relay.issueDir, "1.json", github.IssueRequest{Kind: "comment", Repo: "widgets", Number: 5, Body: "hi", Agent: "worker"})
	ghIssue := writeRelayRequest(t, h.relay.issueDir, "2.json", github.IssueRequest{Kind: "comment", Repo: "gh-repo", Number: 5, Body: "hi", Agent: "worker"})
	forgeReview := writeRelayRequest(t, h.relay.reviewDir, "r1.json", github.ReviewRequest{Repo: "widgets", Number: 7, Event: "approve", Agent: "worker"})
	ghReview := writeRelayRequest(t, h.relay.reviewDir, "r2.json", github.ReviewRequest{Repo: "gh-repo", Number: 7, Event: "approve", Agent: "worker"})
	merge := writeRelayRequest(t, h.relay.mergeDir, "m.json", github.MergeRequest{Repo: "widgets", Number: 42, Agent: "worker"})
	h.relay.scanOnce(context.Background())

	var pr github.PRResponse
	readRelayResult(t, forgePR, &pr)
	if !pr.OK || pr.Number != 42 {
		t.Errorf("forge repo PR resp = %+v", pr)
	}
	assertExists(t, forgePR, false)
	var issue github.IssueResponse
	readRelayResult(t, forgeIssue, &issue)
	if !issue.OK {
		t.Errorf("forge repo issue resp = %+v", issue)
	}
	assertExists(t, forgeIssue, false)
	var review github.ReviewResponse
	readRelayResult(t, forgeReview, &review)
	if review.OK || review.Error == "" {
		t.Errorf("forge repo review resp = %+v, want an answer with a reason", review)
	}
	assertExists(t, forgeReview+".rejected", true)
	if len(h.writer.specs) != 1 || len(h.writer.comments) != 1 {
		t.Errorf("forge writes = %+v, want one PR and one comment, both for widgets", h.writer)
	}

	// The GitHub watchers' requests, a request with no repo (the watcher
	// refuses its shape) and a merge (the merge watcher lands a forge repo's
	// merge itself) are left exactly as they were.
	for _, p := range []string{ghPR, noRepo, ghIssue, ghReview, merge} {
		assertExists(t, p, true)
		assertExists(t, strings.TrimSuffix(p, ".json")+".result.json", false)
	}
}
