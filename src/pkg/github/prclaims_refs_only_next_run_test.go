package github

import (
	"testing"
	"time"
)

// A self-closing workflow issue is judged by its workflow's next run, so a
// merged pull request that only says "Refs #N" starts the wait too. The wait
// ends when the workflow reports another failure, or when the owner gives a
// direction newer than the pull request.
func TestFilterClaimedIssuesRefsOnlyMergeWaitsForNextRun(t *testing.T) {
	merged := time.Now().Add(-24 * time.Hour)
	marked := Issue{
		Repo: "r", Number: 7, Title: "Scheduled run failing", Author: "github-actions[bot]",
		Labels: []string{PartiallyAddressedLabel}, ClosesOnNextRun: true,
	}
	cases := []struct {
		name  string
		edit  func(*Issue)
		waits bool
	}{
		{"no report since the merge", func(*Issue) {}, true},
		{"the workflow failed again after the merge", func(i *Issue) { i.AuthorCommentedAt = merged.Add(time.Hour) }, false},
		{"owner direction newer than the pull request", func(i *Issue) {
			i.UnparkDecision, i.UnparkDecisionAt = "sync the list again", merged.Add(time.Hour)
		}, false},
		{"owner direction older than the pull request", func(i *Issue) {
			i.UnparkDecision, i.UnparkDecisionAt = "sync the list", merged.Add(-time.Hour)
		}, true},
		{"issue without the marker", func(i *Issue) { i.ClosesOnNextRun = false }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ledger := NewClaimLedger("", testLogger())
			ledger.Reconcile([]IssueClaim{{
				Repo: "r", Issue: 7, PRNumber: 42, PRRepo: "r", Reference: true,
				MergedPR: true, MergedAt: merged, ObservedAt: merged, FirstObservedAt: merged,
			}}, true)
			issue := marked
			issue.Labels = append([]string(nil), marked.Labels...)
			tc.edit(&issue)
			result := &ActionableResult{}
			result.Issues.Items = []Issue{issue}
			result.Issues.Count = 1

			FilterClaimedIssues(result, ledger, nil, testLogger())

			if waits := len(result.Issues.Items) == 0; waits != tc.waits {
				t.Fatalf("waits for the next run = %v, want %v", waits, tc.waits)
			}
			if !tc.waits {
				return
			}
			rows := result.WorkDetailsByRepo["r"].Issues
			if len(rows) != 1 || rows[0].Bucket != ClosesOnNextRunBucket {
				t.Fatalf("work details = %+v, want one %s row", rows, ClosesOnNextRunBucket)
			}
		})
	}
}
