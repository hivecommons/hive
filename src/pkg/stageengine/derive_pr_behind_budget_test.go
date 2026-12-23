package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// behind-update-budget-exhausted is answered as soon as GitHub reports the
// head behind and the update budget is spent, before CI and the review
// gate are read. It reads 100 only when the head's facts say ready
// (hivecommons/hive#26262).
func TestClassifyStageBehindBudgetNeedsReadyHead(t *testing.T) {
	const head = "abc1234def"
	approve := stageDetail{VerdictKnown: true, Verdict: prstage.ReviewVerdict{Configured: true, Approved: true, Verdict: "approve"}}
	for _, tc := range []struct {
		name       string
		lane       string
		detail     stageDetail
		wantStage  stagelabels.Stage
		wantReason string
	}{
		{
			name:      "approved green behind head past the budget stays at the merge queue",
			lane:      stageLaneTrusted,
			detail:    approve,
			wantStage: stagelabels.MergeQueue,
		},
		{
			name: "standing GitHub change request is with the author",
			lane: stageLaneTrusted,
			detail: func() stageDetail {
				d := approve
				d.ReviewsKnown = true
				d.StandingChangeRequests = []prstage.ChangeRequestRef{{Login: "reviewer", CommitID: head}}
				return d
			}(),
			wantStage:  stagelabels.NeedsAuthor,
			wantReason: autoMergeReasonHumanChangesRequested,
		},
		{
			name:       "standing change request on the hive's own PR is fixing",
			lane:       stageLaneSelf,
			detail:     stageDetail{ReviewsKnown: true, StandingChangeRequests: []prstage.ChangeRequestRef{{Login: "reviewer", CommitID: head}}},
			wantStage:  stagelabels.Fixing,
			wantReason: autoMergeReasonHumanChangesRequested,
		},
		{
			// A request on an older commit waits on its reviewer's
			// re-review, not on the author who pushed past it; it must not
			// stage or nudge the author (projectbluefin/chairlift#799).
			name: "change request on an older commit does not send the head to the author",
			lane: stageLaneTrusted,
			detail: func() stageDetail {
				d := approve
				d.ReviewsKnown = true
				d.StandingChangeRequests = []prstage.ChangeRequestRef{{Login: "reviewer", CommitID: "0ld0ld0ld0"}}
				return d
			}(),
			wantStage: stagelabels.MergeQueue,
		},
		{
			name: "change request with no recorded commit binds the head",
			lane: stageLaneTrusted,
			detail: func() stageDetail {
				d := approve
				d.ReviewsKnown = true
				d.StandingChangeRequests = []prstage.ChangeRequestRef{{Login: "reviewer"}}
				return d
			}(),
			wantStage:  stagelabels.NeedsAuthor,
			wantReason: autoMergeReasonHumanChangesRequested,
		},
		{
			name: "complete changes-requested review bundle is with the author",
			lane: stageLaneContributor,
			detail: stageDetail{VerdictKnown: true, Verdict: prstage.ReviewVerdict{
				Configured: true, Verdict: "incomplete",
				VerifiedBundleComplete: true, VerifiedBundleHead: head, VerifiedBundleVerdict: "changes_requested",
			}},
			wantStage:  stagelabels.NeedsAuthor,
			wantReason: stagelabels.LaneReasonChangesRequested,
		},
		{
			name: "red check on the head is fixing",
			lane: stageLaneTrusted,
			detail: func() stageDetail {
				d := approve
				d.RedChecks, d.RedChecksHead = []string{"lint"}, head
				return d
			}(),
			wantStage:  stagelabels.NeedsAuthor,
			wantReason: stageReasonOptionalCheckFailing + "lint",
		},
		{
			name:      "configured review not yet approving is review-pending",
			lane:      stageLaneContributor,
			detail:    stageDetail{VerdictKnown: true, Verdict: prstage.ReviewVerdict{Configured: true, Verdict: "incomplete"}},
			wantStage: stagelabels.ReviewPending,
		},
		{
			name:       "configured review with every reviewer paused is review-pending, naming the pause",
			lane:       stageLaneContributor,
			detail:     stageDetail{VerdictKnown: true, Verdict: prstage.ReviewVerdict{Configured: true, Verdict: "incomplete", ReviewPaused: true}},
			wantStage:  stagelabels.ReviewPending,
			wantReason: stagelabels.ReviewersPausedReason,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyStage(stageObservation{Lane: tc.lane, HeadSHA: head, Reason: autoMergeReasonBehindBudgetExhausted, Detail: tc.detail})
			if got.Stage != tc.wantStage || got.Reason != tc.wantReason || got.Rank != stageRankOwned {
				t.Fatalf("ClassifyStage = %+v, want owned stage %v reason %q", got, tc.wantStage, tc.wantReason)
			}
			if got.Stage != stagelabels.MergeQueue && MergeQueueReason(got.Reason) {
				t.Fatalf("not-ready head kept a merge-queue reason: %+v", got)
			}
		})
	}
}
