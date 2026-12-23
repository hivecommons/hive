package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Rework that waits on a re-review (hivecommons/hive#26470).
//
// A person's change request stands until they review again, and the stage
// record keeps the reason it was given for. A PR reworked after the request
// therefore stayed a rework row: a worker claimed it, found nothing to push
// and handed it back, while nothing on the board named the reviewer it waited
// on. The rows below wait on that person instead.

// reworkReasonsPersonChanges are the lane reasons that say a person asked for
// changes. The hive's own reviewer verdict (LaneReasonChangesRequested) is not
// one of them: no person's re-review answers it.
var reworkReasonsPersonChanges = []string{stagelabels.LaneReasonHumanChangesRequested, reworkReasonChangesRequested, reworkReasonLaneChanges}

// stageTrackerReReviewWaits returns the logins whose re-review pr waits on:
// every change request standing on it is on an older commit than its green
// head, and none is recorded against the head itself (a request the hive
// carried over a merge of the base, or one given with /hive decision). repo is
// pr's owner/name.
func stageTrackerReReviewWaits(pr github.PullRequest, repo string) []string {
	waits := pr.ReReviewWaits()
	if len(waits) == 0 || review.HumanChangeRequestFor(ownershipDecisionAnswers(), repo, pr.Number, pr.HeadSHA) != nil {
		return nil
	}
	out := make([]string, 0, len(waits))
	for _, w := range waits {
		out = append(out, w.Reviewer)
	}
	return out
}

// stageTrackerWaitsOnReReview reports a row whose only ask is a person's
// change request the head has moved past, so it waits on that person and no
// worker has anything to push. A red check, a conflict, the hive's own change
// request on the head, or any other recorded reason keeps it what it was.
func stageTrackerWaitsOnReReview(it StageTrackerItem) bool {
	return len(it.AwaitingReReviewBy) > 0 && stageTrackerPersonChangesReason(it.Reason) && !stageTrackerReworkDefects(it).any()
}

func stageTrackerPersonChangesReason(reason string) bool {
	reason, _ = stagelabels.HumanApprovedReason(reason)
	return slices.Contains(reworkReasonsPersonChanges, strings.ToLower(strings.TrimSpace(reason)))
}

// stageTrackerReReviewWaitWords names who the row waits on.
func stageTrackerReReviewWaitWords(it StageTrackerItem) string {
	return "waiting on " + decisionReReviewNames(it.AwaitingReReviewBy) + " to re-review: the change request is on an older commit"
}

// stageTrackerApplyReReviewWait gives a rework row that waits on a re-review
// the caption and the next mover that say so. A row something else has in hand
// (a running check, a worker, an operator's hold or decision) keeps its own
// words.
func stageTrackerApplyReReviewWait(it *StageTrackerItem) {
	if it == nil || !slices.Contains(stageTrackerHiveAuthoredLaneStages, it.Stage) || !stageTrackerWaitsOnReReview(*it) {
		return
	}
	if it.Decided != nil || it.Superseded != nil || stageTrackerAuthorOwnedLaneHold(*it) != "" {
		return
	}
	if _, working := hiveAuthoredReworkResidentWorking(*it); working {
		return
	}
	words := stageTrackerReReviewWaitWords(*it)
	it.Caption, it.Actor = words, it.AwaitingReReviewBy[0]
	it.StageActor = &StageTrackerActor{Kind: StageActorHuman, Login: it.AwaitingReReviewBy[0], Since: it.StageSince, Why: words, HumanReason: "re-review"}
}
