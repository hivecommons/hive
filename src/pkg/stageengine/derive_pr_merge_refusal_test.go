package stageengine

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A merge GitHub refuses with a 405 no retry cures is not "merge imminent":
// a missing approving review or a disabled merge method parks at 085 for a
// person, while a merge-queue-only base and an unclassified merge failure
// stay in the merge queue.
func TestClassifyStagePermanentMergeRefusals(t *testing.T) {
	approve := stageDetail{VerdictKnown: true, Verdict: ContributorLaneVerdict{Configured: true, Approved: true, Verdict: "approve"}}
	for _, tc := range []struct {
		name      string
		reason    string
		labels    []string
		want      stagelabels.Stage
		wantHuman bool
	}{
		{name: "review required", reason: autoMergeReasonMergeRefusedReview, want: stagelabels.NeedsDecision, wantHuman: true},
		{name: "method not allowed", reason: autoMergeReasonMergeRefusedMethod, want: stagelabels.NeedsDecision, wantHuman: true},
		{name: "review required but needs-rebase", reason: autoMergeReasonMergeRefusedReview, labels: []string{"needs-rebase"}, want: stagelabels.Fixing},
		{name: "merge queue required", reason: autoMergeReasonMergeQueueRequired, want: stagelabels.MergeQueue},
		{name: "native queued position", reason: "native-merge-queued: queued (position 2, AWAITING_CHECKS)", want: stagelabels.MergeQueue},
		{name: "native enqueue failure", reason: "native-merge-queue-enqueue", want: stagelabels.MergeQueue},
		// A failed enqueue the hive is waiting out carries GitHub's error
		// text inside the same reason, which ends in the hive's own words:
		// still the hive's to retry, whatever GitHub's text ends in.
		{name: "native enqueue backoff", reason: "native-merge-queue-enqueue: last try failed (graphql: UNPROCESSABLE: Pull request cannot be queued-pending), next try 4m after it", want: stagelabels.MergeQueue},
		{name: "native read failure", reason: "native-merge-queue-read", want: stagelabels.MergeQueue},
		{name: "native queue method refused", reason: "native-merge-queue-method", want: stagelabels.NeedsDecision, wantHuman: true},
		// The merge queue rejected the head once: the hive retries it, so
		// the stage stays 100. Twice on the same base tip: a person's call.
		{name: "native queue rejected", reason: "native-merge-queue-rejected", want: stagelabels.MergeQueue},
		{name: "native queue rejected repeatedly", reason: "native-merge-queue-rejected-repeatedly", want: stagelabels.NeedsDecision, wantHuman: true},
		{name: "native queue rejected repeatedly but needs-rebase", reason: "native-merge-queue-rejected-repeatedly", labels: []string{"needs-rebase"}, want: stagelabels.Fixing},
		{name: "unclassified merge failure", reason: "merge-failed", want: stagelabels.MergeQueue},
		// GitHub refused the enqueue for a required check that failed on
		// the head: the App cannot re-run it, so a person re-runs it or
		// pushes a fix. It used to back off at 100 under the generic
		// enqueue reason, which reads as merging on its own.
		{name: "required check refused", reason: "merge-refused:required-check-failing:Smoke", want: stagelabels.NeedsDecision, wantHuman: true},
		{name: "required check refused, a name like a CI reason", reason: "merge-refused:required-check-failing:e2e-pending", want: stagelabels.NeedsDecision, wantHuman: true},
		{name: "required check refused, no check named", reason: "merge-refused:required-check-failing", want: stagelabels.NeedsDecision, wantHuman: true},
		{name: "required check refused but needs-rebase", reason: "merge-refused:required-check-failing:Smoke", labels: []string{"needs-rebase"}, want: stagelabels.Fixing},
		// GitHub requires conversation resolution and a thread the hive may
		// not resolve is open: a person's call, not merge-imminent.
		{name: "unresolved review threads", reason: "unresolved-review-threads", want: stagelabels.NeedsDecision, wantHuman: true},
		{name: "unresolved review threads but needs-rebase", reason: "unresolved-review-threads", labels: []string{"needs-rebase"}, want: stagelabels.Fixing},
		// The hive resolved its own threads; the next pass merges.
		{name: "own review threads resolved", reason: "review-threads-resolved", want: stagelabels.MergeQueue},
		// A refusal nothing explained yet: retried by the hive, not a person's.
		{name: "review threads pending", reason: "review-threads-pending", want: stagelabels.MergeQueue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, lane := range []string{stageLaneSelf, stageLaneTrusted, stageLaneContributor} {
				got := ClassifyStage(stageObservation{Lane: lane, HeadSHA: "sha", Reason: tc.reason, Labels: tc.labels, Detail: approve})
				want := tc.want
				if want == stagelabels.Fixing {
					want = FixingStage(stageObservation{Lane: lane})
				}
				if got.Stage != want || got.Rank != stageRankOwned || got.Human != tc.wantHuman {
					t.Fatalf("%s lane: got %+v, want stage %v rank owned human=%v", lane, got, want, tc.wantHuman)
				}
			}
		})
	}
}

// A merge GitHub refused for a person's step parks at 085 although a check
// is red on the head: the lane sent the merge, so its own CI gate had passed
// and it merges past that check (stagelabels.Evidence.MergeRefused). The
// engine routes the evidence the stage pass recorded, so it lands on the
// same stage and reason the pass wrote. Without the refusal the same
// evidence is red CI.
func TestDerivePRMergeRefusedKeepsDecisionOverRedCheck(t *testing.T) {
	const head = "abc1234def"
	const cause = "GitHub refused the merge: branch protection requires an approving review"
	facts := func(reason string, refused bool) Facts {
		return Facts{
			Ref:  Ref{Owner: "o", Repo: "r", Number: 7, Kind: stagelabels.PRItem},
			Open: true,
			PR: &PRFacts{
				HeadSHA: head,
				Review:  ReviewFacts{State: stagelabels.VerdictApproved, Verdict: "approve", VerdictKnown: true},
				Lanes:   []LaneFact{{Lane: stageLaneSelf, Reason: reason, RedChecks: []string{"e2e"}, RedChecksHead: head}},
				Pass: &PRPassFacts{Route: &stagelabels.Evidence{
					Head:         head,
					Verdict:      stagelabels.VerdictApproved,
					SelfAuthored: true,
					Cause:        stagelabels.CauseDecision,
					CauseReason:  cause,
					LaneReason:   reason,
					Checks:       stagelabels.CheckSummary{Total: 3, Green: 2, Red: []string{"e2e"}, Known: true},
					MergeRefused: refused,
				}},
			},
		}
	}
	for _, reason := range []string{autoMergeReasonMergeRefusedReview, autoMergeReasonMergeRefusedMethod, prstage.AutoMergeReasonUnresolvedReviewThreads} {
		got := DerivePR(facts(reason, true))
		if got.Abstain || got.Stage != stagelabels.NeedsDecision || got.Reason != reason || got.Human == nil || got.Human.Stage != stagelabels.NeedsDecision {
			t.Fatalf("%s: derived %+v, want 085 under the lane's reason with its route", reason, got)
		}
		if !strings.Contains(got.Human.Summary, "2/3 checks green, red: e2e") {
			t.Fatalf("%s: route summary = %q, want the red check named", reason, got.Human.Summary)
		}
		red := DerivePR(facts(reason, false))
		if red.Stage != stagelabels.Fixing || red.Reason != "check-failing:e2e" {
			t.Fatalf("%s without a refused merge: derived %+v, want 070 check-failing:e2e", reason, red)
		}
	}
}

// The required-check refusal names GitHub's check, whatever that name ends
// in. It is never read as the lane's own CI state: a name ending like a CI
// reason ("-pending", "-skipped", "-neutral") used to read as pending, which
// fed the activity, regression and adoption reads.
func TestClassifyCIReasonRequiredCheckRefusalIsNone(t *testing.T) {
	for _, reason := range []string{
		"merge-refused:required-check-failing:e2e-pending",
		"merge-refused:required-check-failing:lint-skipped",
		"merge-refused:required-check-failing:docs-neutral",
		"merge-refused:required-check-failing:Smoke",
		"merge-refused:required-check-failing",
	} {
		if got := ClassifyCIReason(reason); got != CIReasonNone {
			t.Errorf("ClassifyCIReason(%q) = %v, want none", reason, got)
		}
	}
	if got := ClassifyCIReason("required-check-failing:e2e-pending"); got == CIReasonNone {
		t.Errorf("the lane's own red required check must still read as CI state, got %v", got)
	}
}
