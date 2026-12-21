package github

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/issueclaim"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// advisoryClaimResult is one issue wearing stageLabel with a live contributor
// claim the guard has just ruled advisory (hivecommons/hive#25661).
func advisoryClaimResult(t *testing.T, stageLabel string) *ActionableResult {
	t.Helper()
	expires := inProgressNow.Add(time.Hour)
	issue := claimIssue()
	issue.Labels = []string{"bug", stageLabel}
	issue.ClaimedBy = "carol"
	issue.ClaimKind = ClaimKindContributor
	issue.ClaimSource = issueclaim.SourceLease
	issue.ClaimExpiresAt = &expires
	result := &ActionableResult{Issues: IssueResultFromItems([]Issue{issue})}
	guard := NewContributorClaimGuard(4*time.Hour, func(string, int) (string, bool) {
		return "contributor cool-off: 3 drops in 2h0m0s", true
	})
	if n := guard.FilterLiveIssueClaims(result, inProgressNow, testLogger()); n != 0 {
		t.Fatalf("guard withheld %d, want 0", n)
	}
	if len(result.Issues.Items) != 1 || result.Issues.Items[0].ClaimAdvisory == "" {
		t.Fatalf("guard did not mark the claim advisory: %+v", result.Issues.Items)
	}
	return result
}

// The guard kept the issue actionable; the in-progress sweep must not take it
// back because it still wears stage/020-claimed.
func TestSweepInProgressIssues_AdvisoryClaimStaysActionable(t *testing.T) {
	server, removed := sweepServer(t, []string{"just a human comment"})
	c := newTestClient(t, server, "acme", []string{"widgets"})
	enableInProgress(c, "hive-a", 2*time.Hour)
	c.SetIssueClaimLedger(func(string, int) (issueclaim.Claim, bool) {
		return issueclaim.Claim{Identity: "carol", Kind: ClaimKindContributor, StartedAt: inProgressNow.Add(-5 * time.Hour), ExpiresAt: inProgressNow.Add(time.Hour), Source: issueclaim.SourceLease}, true
	})

	result := advisoryClaimResult(t, claims.LabelClaimed)
	if withheld := SweepInProgressIssues(context.Background(), c, result, inProgressNow, nil); withheld != 0 {
		t.Fatalf("withheld = %d, want 0: the claim is advisory", withheld)
	}
	if len(result.Issues.Items) != 1 {
		t.Fatalf("issue left the actionable list: %+v", result.Issues.Items)
	}
	// The label is the stage sync's to change, not the sweep's.
	if len(*removed) != 0 {
		t.Fatalf("sweep removed %v", *removed)
	}

	// The same claim without the advisory mark still withholds.
	result.Issues.Items[0].ClaimAdvisory = ""
	if withheld := SweepInProgressIssues(context.Background(), c, result, inProgressNow, nil); withheld != 1 {
		t.Fatalf("withheld = %d, want 1: the claim is not advisory", withheld)
	}
}

// With the 010 label on, the stage sync must leave the issue at 010.
func TestIssueStageInputFrom_AdvisoryClaimIsActionable(t *testing.T) {
	issue := advisoryClaimResult(t, stagelabels.Actionable.Label()).Issues.Items[0]
	if stage, _, reason := IssueStageFor(issueStageInputFrom(issue), nil); stage != stagelabels.Actionable {
		t.Fatalf("stage = %s (%s), want %s", stage.Label(), reason, stagelabels.Actionable.Label())
	}

	// The same claim without the advisory mark is still 020.
	issue.ClaimAdvisory = ""
	if stage, _, reason := IssueStageFor(issueStageInputFrom(issue), nil); stage != stagelabels.Claimed {
		t.Fatalf("stage = %s (%s), want %s", stage.Label(), reason, stagelabels.Claimed.Label())
	}
}
