package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#28611, projectbluefin/documentation#2070: every review
// perspective, security included, asked a person; the accepted approver then
// posted a GitHub Approve on the head and the stage pass moved the PR to 095
// with reason `reviewer-verdict:requires_human:human-approved@Danathar`. The
// row kept asking for the security sign-off because only a `/hive decision`
// set reviewAnswered. The approval now answers the review's question on the
// row too, while a standing sentinel flag still asks.
func TestStageTrackerGitHubApprovalAnswersReview28611(t *testing.T) {
	asked := time.Date(2026, 12, 30, 13, 29, 1, 0, time.UTC)
	approvedAt := time.Date(2026, 12, 30, 13, 35, 43, 0, time.UTC)
	const approvedReason = "reviewer-verdict:requires_human:human-approved@Danathar"
	agg := &review.Aggregate{HeadSHA: consistencyHead, Verdict: review.VerdictRequiresHuman, RequiresHuman: true, RecordedAt: asked}
	pr := func(by, commit string, at time.Time) github.PullRequest {
		return github.PullRequest{Repo: "acme/api", Number: 7, HeadSHA: consistencyHead, Protection: &github.ProtectionFacts{
			LatestHumanReviewState: github.ReviewDecisionApproved, LatestHumanReviewBy: by, LatestHumanReviewSubmittedAt: at, LatestHumanReviewCommit: commit,
		}}
	}
	row := func(reason string) StageTrackerItem {
		it := consistencyPR(95, "passing", reviewStateHumanDecision)
		it.Reason, it.HumanApprover = reason, "Danathar"
		it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: reviewPerspectiveSecurity, Verdict: reviewVerdictRequiresHuman}}
		return it
	}

	for _, tc := range []struct {
		name   string
		it     StageTrackerItem
		pr     github.PullRequest
		rec    stagelabels.Record
		agg    *review.Aggregate
		answer bool
	}{
		{name: "the accepted approver approved the head after the ask", it: row(approvedReason), pr: pr("Danathar", consistencyHead, approvedAt), agg: agg, answer: true},
		{name: "the record's head approver at 085", it: row(""), pr: pr("Danathar", consistencyHead, approvedAt), rec: stagelabels.Record{ApprovedHead: consistencyHead, ApprovedBy: "Danathar"}, agg: agg, answer: true},
		{name: "a new push asks again", it: row(approvedReason), pr: pr("Danathar", "bbb2222", approvedAt), agg: agg},
		{name: "a later review that asks again", it: row(approvedReason), pr: pr("Danathar", consistencyHead, approvedAt),
			agg: &review.Aggregate{HeadSHA: consistencyHead, Verdict: review.VerdictRequiresHuman, RequiresHuman: true, RecordedAt: approvedAt.Add(time.Minute)}},
		{name: "an approver the stage pass did not accept", it: row(approvedReason), pr: pr("someone", consistencyHead, approvedAt), agg: agg},
		{name: "a reason about another head accepts nobody", it: func() StageTrackerItem { it := row(approvedReason); it.reasonOnOtherHead = true; return it }(), pr: pr("Danathar", consistencyHead, approvedAt), agg: agg},
		{name: "no verdict on the head", it: row(approvedReason), pr: pr("Danathar", consistencyHead, approvedAt)},
		{name: "a changes-requested review", it: row(approvedReason), pr: func() github.PullRequest {
			p := pr("Danathar", consistencyHead, approvedAt)
			p.Protection.LatestHumanReviewState = github.ReviewDecisionChangesRequested
			return p
		}(), agg: agg},
	} {
		if got := stageTrackerApprovalAnswersReview(tc.it, tc.pr, tc.rec, tc.agg); got != tc.answer {
			t.Errorf("%s: answered = %v, want %v", tc.name, got, tc.answer)
		}
	}

	// The answered row no longer reports the review's question to the one
	// rule for asks, the security perspective's included.
	answered := row(approvedReason)
	answered.reviewAnswered = stageTrackerApprovalAnswersReview(answered, pr("Danathar", consistencyHead, approvedAt), stagelabels.Record{}, agg)
	if f := stageTrackerAskFacts(answered); f.SecurityReviewRequiresPerson || f.ReviewRequiresPerson || f.ReviewOwnerQuestion != "" {
		t.Fatalf("answered row still asks the review's question: %+v", f)
	}
	unanswered := row(approvedReason)
	if f := stageTrackerAskFacts(unanswered); !f.SecurityReviewRequiresPerson {
		t.Fatalf("an unanswered security ask must still reach the rule: %+v", f)
	}
	// A sentinel flag that still stands is not the review's question: it
	// keeps asking after the approval.
	flagged := answered
	flagged.SentinelAlert = true
	if f := stageTrackerAskFacts(flagged); !f.SentinelFlag {
		t.Fatalf("a standing sentinel flag must keep asking: %+v", f)
	}
}
