package github

import (
	"testing"
	"time"
)

// hivecommons/hive#21670: a self-closing workflow issue whose fix merged
// waits on the workflow's next run. The duplicate-PR guard keeps it off the
// agent queue (no verify-once kick) and records it under
// ClosesOnNextRunBucket, until the workflow comments again.
func TestFilterClaimedIssuesClosesOnNextRun(t *testing.T) {
	merged := time.Now().Add(-48 * time.Hour)
	claim := IssueClaim{
		Repo: "r", Issue: 7, PRNumber: 42, PRRepo: "r", PRURL: "https://github.com/o/r/pull/42",
		MergedPR: true, MergedAt: merged, ObservedAt: merged, FirstObservedAt: merged,
	}
	run := func(issue Issue) (*ActionableResult, int) {
		ledger := NewClaimLedger("", testLogger())
		ledger.Reconcile([]IssueClaim{claim}, true)
		result := &ActionableResult{}
		result.Issues.Items = []Issue{issue}
		result.Issues.Count = 1
		return result, FilterClaimedIssues(result, ledger, nil, testLogger())
	}
	marked := Issue{Repo: "r", Number: 7, Title: "Scheduled run failing", Author: "github-actions[bot]", ClosesOnNextRun: true}

	result, suppressed := run(marked)
	if suppressed != 1 || len(result.Issues.Items) != 0 {
		t.Fatalf("suppressed = %d, items = %+v; want the issue off the agent queue", suppressed, result.Issues.Items)
	}
	rows := result.WorkDetailsByRepo["r"].Issues
	if len(rows) != 1 || rows[0].Bucket != ClosesOnNextRunBucket || rows[0].Reason != ClosesOnNextRunReason {
		t.Fatalf("work details = %+v, want one %s row", rows, ClosesOnNextRunBucket)
	}

	failedAgain := marked
	failedAgain.AuthorCommentedAt = merged.Add(time.Hour)
	if result, suppressed := run(failedAgain); suppressed != 0 || len(result.Issues.Items) != 1 {
		t.Fatalf("an author comment after the merge must make it work again: suppressed = %d", suppressed)
	}

	unmarked := marked
	unmarked.ClosesOnNextRun = false
	if result, suppressed := run(unmarked); suppressed != 0 || len(result.Issues.Items) != 1 {
		t.Fatalf("an unmarked merged-claim issue keeps the verify path: suppressed = %d", suppressed)
	}
}

// An unanswered release owner step outranks the wait on the next run, which
// may not pass until the owner acts.
func TestFilterClaimedIssuesReleaseOwnerStepBeforeNextRun(t *testing.T) {
	merged := time.Now().Add(-48 * time.Hour)
	ledger := NewClaimLedger("", testLogger())
	ledger.Reconcile([]IssueClaim{{
		Repo: "r", Issue: 7, PRNumber: 42, PRRepo: "r",
		MergedPR: true, MergedAt: merged, ObservedAt: merged, FirstObservedAt: merged,
	}}, true)
	result := &ActionableResult{}
	result.Issues.Items = []Issue{{Repo: "r", Number: 7, ClosesOnNextRun: true}}
	result.Issues.Count = 1

	pending := map[string]struct{}{claimKey("r", 7): {}}
	if suppressed := filterClaimedIssues(result, ledger, nil, pending, testLogger()); suppressed != 1 {
		t.Fatalf("suppressed = %d, want 1", suppressed)
	}
	rows := result.WorkDetailsByRepo["r"].Issues
	if len(rows) != 1 || rows[0].Bucket != "pending_release_owner_step" {
		t.Fatalf("work details = %+v, want one pending_release_owner_step row", rows)
	}
}

func TestClosesOnNextRunWaits(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mergedClaim := IssueClaim{MergedPR: true, MergedAt: at}
	cases := []struct {
		name      string
		marked    bool
		commented time.Time
		claim     IssueClaim
		want      bool
	}{
		{"merged, no comment", true, time.Time{}, mergedClaim, true},
		{"comment before the merge", true, at.Add(-time.Hour), mergedClaim, true},
		{"comment after the merge", true, at.Add(time.Hour), mergedClaim, false},
		{"not marked", false, time.Time{}, mergedClaim, false},
		{"merged reference claim", true, time.Time{}, IssueClaim{MergedPR: true, MergedAt: at, Reference: true}, false},
		{"open PR claim", true, time.Time{}, IssueClaim{PRNumber: 3}, false},
		{"no merge time: first observation", true, at.Add(-time.Hour), IssueClaim{MergedPR: true, FirstObservedAt: at}, true},
	}
	for _, tc := range cases {
		if got := ClosesOnNextRunWaits(tc.marked, tc.commented, tc.claim); got != tc.want {
			t.Errorf("%s: ClosesOnNextRunWaits = %v, want %v", tc.name, got, tc.want)
		}
	}
}
