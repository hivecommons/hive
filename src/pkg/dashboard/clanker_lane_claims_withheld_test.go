package dashboard

import (
	"context"
	"net/http"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A lane claim on an issue the enumeration withholds is a claim on OPEN work.
// Measured on a live hive: an agent claim, or the worker's own pull request,
// took the issue off the actionable list, and the sweep released the lane
// worker's claim as item_gone while the issue was still open.
func TestGoneReleaseKeepsAnIssueTheEnumerationWithholds(t *testing.T) {
	cases := []struct {
		name    string
		details ghpkg.RepoWorkDetails
	}{
		{"issue withheld for a live claim", ghpkg.RepoWorkDetails{Issues: []ghpkg.RepoWorkIssue{{Repo: "repo1", Number: 1, Bucket: "claimed"}}}},
		{"issue withheld for a covering pull request", ghpkg.RepoWorkDetails{Issues: []ghpkg.RepoWorkIssue{{Repo: "repo1", Number: 1, Bucket: "claimed_by_pr"}}}},
		{"item kept on the sidelined pull request rows", ghpkg.RepoWorkDetails{PRs: []ghpkg.RepoWorkPR{{Repo: "repo1", Number: 1, Bucket: "filtered"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := map[string]any{"number": float64(1), "title": "ordinary bug", "author": "bob", "url": "https://x/1",
				"labels": []any{"stage/010-actionable"}}
			s := roleWorkTestServer(t, issue)
			claims := s.clankerLaneClaims()
			rec := roleWorkPost(t, s, goneTestClaimURL, "alice", map[string]any{"role": "scanner", "repo": goneTestRepo, "number": 1})
			if rec.Code != http.StatusOK {
				t.Fatalf("claim = %d %s", rec.Code, rec.Body.String())
			}
			// The next enumeration withholds issue #1, and the status snapshot
			// the issue lane reads no longer offers it.
			s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
				GeneratedAt:       time.Now().Add(time.Minute),
				PRs:               ghpkg.PRResult{Items: []ghpkg.PullRequest{{Repo: "repo1", Number: 99, HeadSHA: "h99"}}},
				WorkDetailsByRepo: map[string]ghpkg.RepoWorkDetails{"repo1": tc.details},
			}}
			setStatusIssues(s)

			if n := s.sweepGoneLaneClaims(context.Background()); n != 0 {
				t.Fatalf("sweep released %d claim(s) on an open issue the enumeration withholds, want 0", n)
			}
			renewed := roleWorkPost(t, s, goneTestRenewURL, "alice", map[string]any{"role": "scanner", "repo": goneTestRepo, "number": 1})
			if status := goneTestStatus(t, renewed)["status"]; status != "renewed" {
				t.Fatalf("renew of an open, withheld issue = %v, want renewed", status)
			}
			if _, ok := claims.claimRecord("scanner", goneTestRepo, 1); !ok {
				t.Fatal("the claim on the open issue was released")
			}
		})
	}
}
