package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
)

// TestDuplicatePRGuardKeepsForgeIssuesOffGitHubOnMixedHive pins the
// duplicate-PR guard on a mixed hive (hivecommons/hive#20690): the claim scan
// never lists the forge repo on GitHub, and the guard's GitHub-writing sweeps
// (claim labels, in-progress, stage labels, blocked) never touch a forge
// issue on a same-named GitHub repo. The forge issue stays actionable, and the
// GitHub issue a hive PR covers is still suppressed.
func TestDuplicatePRGuardKeepsForgeIssuesOffGitHubOnMixedHive(t *testing.T) {
	resetClaimLedgerForTest(t)
	var (
		mu    sync.Mutex
		paths []string
	)
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/gh-repo/pulls" {
			if r.URL.Query().Get("state") == "open" {
				_, _ = w.Write([]byte(`[{"number":9,"state":"open","title":"Fixes #7","body":"","user":{"login":"hive-ai"},"head":{"ref":"scanner/fix-7"},"html_url":"pr-9-url"}]`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
	}))
	defer gh.Close()

	cfg := mixedHiveConfig("http://forgejo.invalid")
	cfg.Project.AIAuthor = "hive-ai"
	cfg.Escalation.Disabled = true
	logger := discardLogger()
	ghClient := github.NewClientForTest(gh.URL, "acme", []string{"widgets", "gh-repo"}, logger)

	actionable := &github.ActionableResult{
		Issues: github.IssueResultFromItems([]github.Issue{
			{Repo: "widgets", Number: 7, Title: "forge issue, same number as the covered GitHub one", Labels: []string{claims.LabelPRInProgress}},
			{Repo: "gh-repo", Number: 7, Title: "GitHub issue covered by hive PR 9"},
			{Repo: "widgets", Number: 900, Title: "forge issue"},
		}),
		WorkDetailsByRepo: map[string]github.RepoWorkDetails{
			"widgets": {Issues: []github.RepoWorkIssue{{Repo: "widgets", Number: 906, Title: "blocked forge issue", Bucket: "filtered", Reason: "blocked: waiting", Labels: []string{"blocked"}}}},
			"gh-repo": {},
		},
	}
	applyDuplicatePRGuard(context.Background(), cfg, ghClient, actionable, logger)

	mu.Lock()
	got := append([]string(nil), paths...)
	mu.Unlock()
	scannedGitHub := false
	for _, p := range got {
		if strings.Contains(p, "/widgets") {
			t.Errorf("GitHub saw a request for the forge repo: %s", p)
		}
		if p == "GET /repos/acme/gh-repo/pulls" {
			scannedGitHub = true
		}
	}
	if !scannedGitHub {
		t.Errorf("claim scan never listed the GitHub repo; requests: %v", got)
	}

	var kept []string
	for _, issue := range actionable.Issues.Items {
		kept = append(kept, issue.Repo+"#"+strconv.Itoa(issue.Number))
	}
	if strings.Join(kept, ",") != "widgets#7,widgets#900" {
		t.Errorf("actionable issues = %v, want the forge issues kept in order and gh-repo#7 suppressed", kept)
	}
	if actionable.Issues.Count != 2 {
		t.Errorf("issue count = %d, want 2", actionable.Issues.Count)
	}
}

// TestClaimScanReposForGitHubOnlyHive pins that a GitHub-only hive scans every
// repo and withholds no issue, exactly as before.
func TestClaimScanReposForGitHubOnlyHive(t *testing.T) {
	cfg := guardConfig()
	cfg.Project.Repos = []string{"widget"}
	if claimScanReposFor(cfg) != nil {
		t.Error("GitHub-only hive got a claim-scan repo filter")
	}
	actionable := &github.ActionableResult{Issues: github.IssueResultFromItems([]github.Issue{{Repo: "widget", Number: 1}})}
	before := actionable.Issues
	withholdForgeIssues(cfg, actionable)()
	if len(actionable.Issues.Items) != 1 || actionable.Issues.Count != before.Count {
		t.Errorf("GitHub-only hive issues changed: %+v", actionable.Issues)
	}
	if githubIssueSweepView(cfg, actionable) != actionable {
		t.Error("GitHub-only hive got a sweep view copy")
	}
}
