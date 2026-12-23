package dashboard

import (
	"strings"

	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageTrackerReviewGateReread is what an approved 050 row waits on when its
// stage record still carries the merge lane's earlier "no verdict" reading.
const stageTrackerReviewGateReread = "the merge lane held this head before the verdict was recorded and re-reads it on its next pass"

// stageTrackerReviewGateOwedOutcome reports whether reason is the merge
// lane's review gate saying the swarm has not settled the head
// (review-gate:no-review-bundle, review-gate:awaiting-review-approval): the
// two readings an approve recorded afterwards makes out of date.
func stageTrackerReviewGateOwedOutcome(reason string) bool {
	outcome, ok := strings.CutPrefix(strings.TrimSpace(reason), stageengineprstage.AutoMergeReasonReviewGatePrefix)
	return ok && (outcome == stageengineprstage.ReviewGateOutcomeNoBundle || outcome == stageengineprstage.ReviewGateOutcomeAwaiting)
}

// stageTrackerApplyReviewGateCaption rewrites the caption and next-move line
// of a 050 PR whose Review track says approved on the current head while its
// stage reason is still the review gate's "no bundle" or "awaiting approval".
//
// The reason is a record: the merge lane wrote it the last time it evaluated
// the head, and it stays until the lane evaluates the head again. The Review
// track is read live from the verified evidence bundle and the aggregate.
// So once the verdict lands, the row said "Review approved" in one column
// and "waiting for a verdict on the current head, review gate: no review
// bundle, waiting for a free reviewer for 7 cycles" in the next, about the
// same commit (hivecommons/hotshot#418 to #424 on 2026-12-22,
// hivecommons/hive#26132). The verdict the track shows is the one the gate
// accepts (an approve aggregate that is merge-eligible), so nothing is owed
// by a reviewer: the row waits on the lane's next pass and says so. A head
// still under review, or an approval on another head, keeps the stage's
// words.
func stageTrackerApplyReviewGateCaption(it *StageTrackerItem) {
	if it == nil || it.Kind != "pr" || stageByNumber(it.Stage) != stagelabels.ReviewPending {
		return
	}
	if !stageTrackerReviewGateOwedOutcome(it.Reason) {
		return
	}
	if !stageTrackerActivityOnHead(it, it.ReviewActivity) || it.ReviewActivity.State != "approved" {
		return
	}
	it.Caption = stageTrackerApprovedWord(it.ReviewActivity) + " · " + stageTrackerReviewGateReread
	it.Actor = "automerge lane"
	if it.StageActor != nil && it.StageActor.Kind == StageActorHive {
		it.StageActor.Why = "approved — " + stageTrackerReviewGateReread
	}
}
