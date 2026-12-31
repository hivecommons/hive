package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/pipeline"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// githubApprovalAnswers reports the person whose GitHub Approve review answers
// a review verdict that asked a person on head (hivecommons/hive#28611). The
// approval answers only when all of these hold:
//
//   - it is the newest trusted human opinionated review on the pull request
//     (ProtectionFacts.LatestHumanReview*), it approves, and no change
//     request stands beside it: a changes-requested review never answers;
//   - it was given on head: a push after it asks again;
//   - it was submitted after since, when the verdict that asked was first
//     recorded: a later review that asks a person again asks again. A zero
//     since (an untimed question) is answered by any approval on head, as
//     decisionAnswersSince rules for a recorded decision; an approval with no
//     submission time answers no question;
//   - its author is accepted, the login the stage pass already took as the
//     head's trusted approver (the `:human-approved@login` stage reason or
//     Record.HeadApprover). Nobody else's approval counts, so no gate gets
//     looser: this only stops the dashboard asking a question the hive
//     already treats as answered.
//
// A sentinel flag or a breaking change is not a review question: each keeps
// its own ask, whatever this says.
func githubApprovalAnswers(f *github.ProtectionFacts, head string, since time.Time, accepted string) (string, bool) {
	accepted = strings.TrimPrefix(strings.TrimSpace(accepted), "@")
	if f == nil || accepted == "" || strings.TrimSpace(head) == "" {
		return "", false
	}
	if f.LatestHumanReviewState != github.ReviewDecisionApproved || len(f.ChangesRequestedBy) > 0 {
		return "", false
	}
	by := strings.TrimPrefix(strings.TrimSpace(f.LatestHumanReviewBy), "@")
	if by == "" || !strings.EqualFold(by, accepted) {
		return "", false
	}
	if commit := strings.TrimSpace(f.LatestHumanReviewCommit); commit == "" || !review.SameHeadSHA(commit, head) {
		return "", false
	}
	at := f.LatestHumanReviewSubmittedAt
	if at.IsZero() || (!since.IsZero() && !at.After(since)) {
		return "", false
	}
	return by, true
}

// stageTrackerApprovalAnswersReview reports a tracker row whose review verdict
// on the PR's head (agg) was answered by the accepted approver's GitHub Approve
// review given after it (githubApprovalAnswers). No verdict on the head, no
// answer.
func stageTrackerApprovalAnswersReview(it StageTrackerItem, pr github.PullRequest, rec stagelabels.Record, agg *review.Aggregate) bool {
	if agg == nil || (strings.TrimSpace(agg.HeadSHA) != "" && !review.SameHeadSHA(agg.HeadSHA, pr.HeadSHA)) {
		return false
	}
	accepted := stageTrackerAcceptedApprover(it.Reason, it.reasonOnOtherHead, rec, pr.HeadSHA)
	_, ok := githubApprovalAnswers(pr.Protection, pr.HeadSHA, agg.FirstRecorded(), accepted)
	return ok
}

// stageTrackerAcceptedApprover is the login the stage pass took as the trusted
// approver of head: the `:human-approved@login` suffix of a stage reason
// observed on that head, else the approval the record notes for it
// (Record.HeadApprover). "" when there is none.
func stageTrackerAcceptedApprover(reason string, reasonOnOtherHead bool, rec stagelabels.Record, head string) string {
	if !reasonOnOtherHead {
		if _, approver := stagelabels.HumanApprovedReason(reason); strings.TrimSpace(approver) != "" {
			return strings.TrimSpace(approver)
		}
	}
	return strings.TrimSpace(rec.HeadApprover(head))
}

// stageApproverFor is the ownership pass's read of the stage store's accepted
// approver for a pull request's current head (stageTrackerAcceptedApprover),
// from the same record the Activity monitor reads; no GitHub call. A record
// observed on another head reads its reason as none, as stageReasonFor does.
func stageApproverFor(org string) func(pr github.PullRequest) string {
	return func(pr github.PullRequest) string {
		rec, ok := stageRecordFor(org, pr)
		if !ok {
			return ""
		}
		return stageTrackerAcceptedApprover(rec.Reason, stageTrackerReasonOnOtherHead(rec, pr.HeadSHA), rec, pr.HeadSHA)
	}
}

// githubApprovedWaitTail ends every githubApprovedWaitReason;
// githubApprovalWaiting reads it back so the gate rules can still decide a
// row the approval answered.
const githubApprovedWaitTail = "; the hive merges it once its checks, soak and holds are clear"

// githubApprovedWaitReason is the wait once a person's GitHub approval
// answered the review's question on this head: the hive carries the pull
// request on.
func githubApprovedWaitReason(by string) string {
	return "@" + strings.TrimPrefix(strings.TrimSpace(by), "@") + " approved this head on GitHub, which answers Hive's review" + githubApprovedWaitTail
}

// githubApprovalWaiting reports a waiting decision reviewHoldOwnership made
// because the accepted approver's GitHub approval answered the review's
// question (githubApprovedWaitReason). Unlike the other review waits, the
// gate rules may still decide such a row (decidePROwnershipGated): the wait
// says the hive merges the pull request, which is false wherever no Hive
// lane merges it — a hand-merge verdict (auto-merge off, a hive below the
// autonomy level that merges, a breaking change), an author no lane admits —
// and the decisions that say so must not hide behind the wait
// (hivecommons/hive#28620 review).
func githubApprovalWaiting(o *Ownership) bool {
	return o != nil && o.WaitingElsewhere && !o.YourTurn && strings.HasSuffix(o.Reason, githubApprovedWaitTail)
}

// reviewAnsweredOwnership is the decision for a requires_human hold a person
// already answered: the missing-check answer, else the accepted approver's
// GitHub Approve review on this head, given after every hold began, which
// carries the pull request on with nobody's turn to answer again
// (hivecommons/hive#28611). Only when every hold is a requires_human one: a
// dispatch park or the loop cap keeps its own ask.
func (e ownershipEnv) reviewAnsweredOwnership(pr github.PullRequest, holds []pipeline.ReviewHold, since time.Time) (Ownership, bool) {
	if o, ok := e.reviewAnsweredMissingCheckOwnership(pr, holds, since); ok {
		return o, true
	}
	if by, ok := e.githubApprovalAnswered(pr, holds); ok {
		return waitingElsewhereFor(githubApprovedWaitReason(by)), true
	}
	return Ownership{}, false
}

// githubApprovalAnswered is the login whose GitHub Approve review on pr's
// current head answered every requires_human hold on it: the newest trusted
// human review, an approval, by the approver the stage pass accepted for the
// head, after each hold began (githubApprovalAnswers). Any other hold kind,
// or no accepted approver, answers nothing.
func (e ownershipEnv) githubApprovalAnswered(pr github.PullRequest, holds []pipeline.ReviewHold) (string, bool) {
	if e.stageApprover == nil || len(holds) == 0 {
		return "", false
	}
	accepted := e.stageApprover(pr)
	if accepted == "" {
		return "", false
	}
	by := ""
	for _, h := range holds {
		if h.Kind != pipeline.ReviewHoldRequiresHuman {
			return "", false
		}
		login, ok := githubApprovalAnswers(pr.Protection, pr.HeadSHA, h.Since, accepted)
		if !ok {
			return "", false
		}
		by = login
	}
	return by, true
}

// reasonIsReviewerQuestion reports the reviewer-question stage reason, bare or
// with the human-approved suffix (stagelabels.HumanApprovedReason, its only
// writer): the answer to the verdict's question, never a second ask of it.
func reasonIsReviewerQuestion(reason string) bool {
	base, _ := stagelabels.HumanApprovedReason(reason)
	return base == stagelabels.LaneReasonReviewerQuestion
}
