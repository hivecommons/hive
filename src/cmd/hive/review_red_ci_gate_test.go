package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#25168, #25259, #25422: the review gate reads a head as red
// only when a GATING check fails. This pins the wiring end to end: a head
// whose only failure is the report-only dupl job is dispatched, a head red on
// a real check is not, and the plan reports the second as rework-required.

func actionableWithCIFailure(failing []string) *github.ActionableResult {
	a := actionableWithPR("hive-bot")
	a.PRs.Items[0].CIStatus = "failure"
	a.PRs.Items[0].FailingChecks = failing
	// v6's shape: no required-status-check rule, so the set is known and
	// empty (RequiredChecksKnown true, RequiredChecksAllReported false).
	a.PRs.Items[0].Protection = &github.ProtectionFacts{RequiredChecksKnown: true}
	return a
}

func TestPlanReviewDispatch_ReportOnlyFailureIsStillReviewed(t *testing.T) {
	redirectReviewPaths(t)
	plan := planReviewDispatch(reviewSwarmConfig(), actionableWithCIFailure([]string{"dupl (report only)"}), nil, nil, restoreTestLogger())

	if len(plan.RedCISkipped) != 0 {
		t.Fatalf("red-CI skips = %+v, want none: a report-only check never gates", plan.RedCISkipped)
	}
	if len(plan.ReviewKicks) != 1 {
		t.Fatalf("review kicks = %d, want the head reviewed", len(plan.ReviewKicks))
	}
	if plan.ReviewKicks[0].Number != 4321 {
		t.Fatalf("kick = %+v, want PR 4321", plan.ReviewKicks[0])
	}
}

func TestPlanReviewDispatch_GatingFailureIsReworkNotReview(t *testing.T) {
	redirectReviewPaths(t)
	plan := planReviewDispatch(reviewSwarmConfig(), actionableWithCIFailure([]string{"dupl (report only)", "unit"}), nil, nil, restoreTestLogger())

	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("review kicks = %+v, want none on a red head", plan.ReviewKicks)
	}
	if len(plan.RedCISkipped) != 1 {
		t.Fatalf("red-CI skips = %+v, want the head reported", plan.RedCISkipped)
	}
	w := plan.RedCISkipped[0]
	if w.Number != 4321 || w.HeadSHA != reviewTestSHA {
		t.Fatalf("skipped = %+v, want PR 4321 at %s", w, reviewTestSHA)
	}
	if !strings.HasPrefix(w.Reason, review.ReviewReworkRequired+": ") || !strings.Contains(w.Reason, "unit") {
		t.Fatalf("reason = %q, want rework-required naming the gating check", w.Reason)
	}
	if strings.Contains(w.Reason, "report only") {
		t.Fatalf("reason = %q, must not name the advisory check", w.Reason)
	}
	if len(plan.State.Pending) != 0 {
		t.Fatalf("pending = %+v, want none: no perspective was admitted for the red head", plan.State.Pending)
	}
}

// reviewCIFailing is the wiring point, so pin it directly too.
func TestReviewCIFailing_UsesOnlyGatingChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pr     github.PullRequest
		want   bool
		checks []string
	}{
		{
			name: "report only",
			pr:   github.PullRequest{CIStatus: "failure", FailingChecks: []string{"dupl (report only)"}, Protection: &github.ProtectionFacts{RequiredChecksKnown: true}},
		},
		{
			name:   "real failure",
			pr:     github.PullRequest{CIStatus: "failure", FailingChecks: []string{"unit"}, Protection: &github.ProtectionFacts{RequiredChecksKnown: true}},
			want:   true,
			checks: []string{"unit"},
		},
		{
			name: "pending",
			pr:   github.PullRequest{CIStatus: "pending", CIChecksRunning: true},
		},
		{
			name: "green",
			pr:   github.PullRequest{CIStatus: "success"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, checks := reviewCIFailing(tc.pr)
			if got != tc.want {
				t.Fatalf("reviewCIFailing = %v, want %v", got, tc.want)
			}
			if tc.want && strings.Join(checks, ",") != strings.Join(tc.checks, ",") {
				t.Fatalf("checks = %v, want %v", checks, tc.checks)
			}
		})
	}
}
