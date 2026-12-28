package github

import (
	"strings"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The reviewer lane and the external verdict route must agree on which heads
// a reviewer can be paid for. Measured on a live hive (hivecommons/hive#25950):
// the lane offered every head with no complete verdict, the worker ran the
// whole review, and SubmitExternalVerdict then refused it (red_ci,
// author_self_review, a repository outside the grant). Nothing was recorded,
// so the head stayed unreviewed and was offered again on the next poll.
//
// The rules below are the route's own admission checks, lifted out so both
// sides call the same code: SubmitExternalVerdict refuses with them, and the
// lane (pkg/dashboard reviewerLaneAdmission) withholds with them. Only the
// refusals that cannot change while the head stays the same are here. A
// rate_limited refusal depends on the clock, not on the head, so it is
// deliberately not one of them: the same head is admissible again when the
// window slides.

// externalVerdictSelfReview is the author_self_review rule before the owner
// exemption: the reviewer's login is the PR author's. An unknown author
// refuses nothing, exactly as the route has always treated it.
func externalVerdictSelfReview(author, login string) bool {
	author = strings.TrimSpace(author)
	return author != "" && strings.EqualFold(author, strings.TrimSpace(login))
}

// externalVerdictRedHead is the red_ci rule: at least one completed gating
// check failed (PullRequest.ReviewBlockingChecks). Checks that are still
// running, and failures the merge policy ignores, name nothing and so refuse
// nothing: a pending head is reviewable.
func externalVerdictRedHead(failingGating []string) bool {
	return len(failingGating) > 0
}

// ExternalVerdictHeadRefusal names the refusal SubmitExternalVerdict would
// answer login for the queue entry's current head, for the reasons that hold
// as long as the head does: the grant does not cover the repository
// (unauthorized), login authored the PR and is not a hive owner
// (author_self_review), or a gating check on the head failed (red_ci). The
// checks run in the route's order, so the reason is the one the route would
// give first. ok is false when none applies.
//
// The red read differs in freshness only: the queue entry carries the last
// enumeration's ReviewBlockingChecks, the route reads the checks live. Both
// apply externalVerdictRedHead to the same PullRequest.ReviewBlockingChecks
// rule, so a head the lane withholds as red is one the route refuses until
// its checks change, and the next enumeration lifts the withhold.
func (c *Client) ExternalVerdictHeadRefusal(login string, e ReviewQueueEntry) (ExternalVerdictStatus, bool) {
	login = strings.TrimSpace(login)
	if login == "" {
		return ExternalVerdictRefusedUnauthorized, true
	}
	if allowed, _ := c.externalReviewerAllowed(login, strings.TrimSpace(e.Repo)); !allowed {
		return ExternalVerdictRefusedUnauthorized, true
	}
	if externalVerdictSelfReview(e.Author, login) && !c.externalVerdictOwner(login) {
		return ExternalVerdictRefusedAuthor, true
	}
	if e.ReworkRequired() {
		return ExternalVerdictRefusedRedCI, true
	}
	return "", false
}

// ReworkRequired reports whether the entry's head is definitely red: a gating
// check failed at the last enumeration (ReviewQueueStateReworkRequired, set by
// the same externalVerdictRedHead rule the verdict route refuses red_ci with).
// A head whose CI is pending, or red only on checks the merge policy ignores,
// is not rework.
func (e ReviewQueueEntry) ReworkRequired() bool {
	return e.ReviewState == ReviewQueueStateReworkRequired
}

// reviewQueueStageOutOfReview reports whether s is a stage in which the PR is
// not waiting on a reviewer: the three "author must act" repair stages
// (stagelabels.AuthorBlocked: 070 fixing, 071 needs-author, 072
// returned-to-contributor) and 085 needs-decision, where a person owes a
// decision. Every other stage, and no stage at all, leaves the head with the
// reviewers: 050 review-pending is the review stage itself, and a head in a
// later stage is withheld by its settled verdict, not by its stage.
func reviewQueueStageOutOfReview(s stagelabels.Stage) bool {
	return stagelabels.AuthorBlocked(s) || s == stagelabels.NeedsDecision
}

// OutOfReviewStage reports whether the stage engine's record places the PR
// outside the review lane (reviewQueueStageOutOfReview), and names that stage
// ("072-returned-to-contributor"). A PR the engine has not staged yet
// (Stage nil: the engine is off, or has not seen the PR) is still reviewable,
// as is one whose recorded stage is not in the current stage table. So is one
// parked only for whose name is on a commit (LaneReasonHiveSignoffAttribution,
// alone or as the lane a stalled adoption stopped on): that asks nothing about
// the change itself (hivecommons/hive#27633).
func (e ReviewQueueEntry) OutOfReviewStage() (string, bool) {
	if e.Stage == nil {
		return "", false
	}
	name := strings.TrimSpace(e.Stage.Stage)
	reason := strings.TrimPrefix(strings.TrimSpace(e.Stage.Reason), stagelabels.LaneReasonAdoptionStalledPrefix)
	signoffOnly := reason == stagelabels.LaneReasonHiveSignoffAttribution
	for _, d := range stagelabels.Table {
		if d.Stage.String() == name {
			return name, reviewQueueStageOutOfReview(d.Stage) && !signoffOnly
		}
	}
	return "", false
}
