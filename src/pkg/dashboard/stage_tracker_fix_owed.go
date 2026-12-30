package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A head whose review asked for changes asks nobody to decide
// (hivecommons/hive#28794). The rule is askpolicy.Facts.FixOwed; this file
// states the two facts it reads and applies its answer to the row, so the
// column, the buttons, the reason, the "Your turn" count and the decision
// endpoint cannot disagree about it.

// stageTrackerSetChangeRequests states in f who asked for changes on the row's
// head: the hive's review, a person whose request blocks the merge, or both.
//
// "Asked for changes" is a blocking review by somebody who may, on the current
// commit. The forge layer names both (PullRequestProtection's change requests
// and the commit each was made on); a request whose commit the forge does not
// give counts as made on the current one, so it stays owed until its author
// withdraws it or approves, or the stage engine saw the push that answered it.
func stageTrackerSetChangeRequests(it StageTrackerItem, review StageTrackerActivity, f *askpolicy.Facts) {
	f.ChangesRequested = reviewAskedForChanges(review) || len(it.RequestedChanges) > 0 && !it.RequestedChanges.AllDone()
	if review.State == reviewStateHumanDecision && !it.reviewAnswered && stageTrackerReviewAsksOwner(review) {
		// The verdict on this head is the question. A change request goes
		// ahead of one (review.Aggregate), so what another perspective wants
		// here is notes, or the hive has no fix round left.
		f.ChangesRequested = false
	}
	if len(it.ChangesRequestedBy) == 0 && !stageTrackerSentBack(it) {
		return
	}
	f.PersonChangeRequest = true
	// The review must predate the push. An approval from the swarm alone says
	// nothing about when a maintainer asked for changes.
	_, reReview := stageengineprstage.ParseReReviewRequested(strings.TrimSpace(it.Reason))
	f.PushedSinceChangeRequest = it.changesRequestedOnOlderCommit || reReview && !it.reasonOnOtherHead && !it.changeRequestCommitKnown
	if f.PushedSinceChangeRequest && f.ChangesRequested {
		// The author answered the person, and the review of that push wants
		// more: the review's request is the one owed.
		f.PersonChangeRequest, f.PushedSinceChangeRequest = false, false
	}
}

// stageTrackerReviewAsksOwner reports a review with a question of its own for a
// person: the security perspective's, or one it recorded for the owner.
func stageTrackerReviewAsksOwner(review StageTrackerActivity) bool {
	return strings.TrimSpace(review.askedQuestion) != "" || stageTrackerSecurityAsks(review) || stageTrackerOwnerQuestion(review.Blocker) != ""
}

// stageTrackerSecurityAsks reports a review whose security perspective handed
// the head to a person.
func stageTrackerSecurityAsks(review StageTrackerActivity) bool {
	return slices.ContainsFunc(review.Perspectives, func(p StageTrackerPerspective) bool {
		return p.Verdict == reviewVerdictRequiresHuman && strings.EqualFold(strings.TrimSpace(p.Name), reviewPerspectiveSecurity)
	})
}

// stageTrackerSentBack reports a head the stage engine recorded as sent back by
// a person's change request.
func stageTrackerSentBack(it StageTrackerItem) bool {
	return !it.reasonOnOtherHead && strings.TrimSpace(it.Reason) == stagelabels.LaneReasonHumanChangesRequested
}

// stageTrackerFixOwed is askpolicy.Facts.FixOwed for a row whose review has
// reached its verdict: while the perspectives are still being taken together the
// row counts them in Review, and asks nobody either. It leaves out the rows no
// worker can move: one a person holds, one the adjudicator has or handed on, and
// one the hive's own fixing ran out on. Those keep saying so.
func stageTrackerFixOwed(it StageTrackerItem) bool {
	if it.Kind != "pr" || it.workerFinding != "" || stageTrackerHiveFixStalledReason(it) != "" || stageTrackerHeldAside(it) || adjudicatorWaiting(it.Ownership) ||
		it.Ownership != nil && it.Ownership.YourTurn && it.Ownership.ReasonCode == OwnershipReasonAdjudicatorHandedOff ||
		stageTrackerHasLabel(it.Labels, askpolicy.LabelNeedsHuman) {
		return false
	}
	review := StageTrackerActivity{}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) && it.ReviewActivity.State == reviewStateChangesRequested {
		review = *it.ReviewActivity
	}
	it.RequestedChanges = nil // its open points go back through the review verdict
	f := askpolicy.Facts{
		Kind:       askpolicy.KindPR,
		Finished:   it.Stage >= stageTrackerHumanGateTerminal || slices.Contains(it.Modifiers, "merged"),
		Superseded: stageTrackerSupersededAsks(it),
	}
	stageTrackerSetChangeRequests(it, review, &f)
	return f.FixOwed()
}

// stageTrackerAskNotOpen reports a pull request at the decision stage whose
// question waits for the hive's own work, not for a person: its fix is owed, or
// a security flag stands on a head the rule does not ask about yet.
func stageTrackerAskNotOpen(it StageTrackerItem) bool {
	return stageTrackerFixOwed(it) || it.Kind == "pr" && stageTrackerSentinelHeld(it) && !stageTrackerHasLabel(it.Labels, askpolicy.LabelNeedsHuman)
}

// stageTrackerSettleFixOwed takes the decision off the rows whose fix is owed
// and that still stand at the decision stage. The next stage pass moves them;
// until then a row must not offer what the rule refuses.
func stageTrackerSettleFixOwed(items []StageTrackerItem) {
	for i := range items {
		it := &items[i]
		if it.Stage == trackerNumberNeedsDecision && stageTrackerFixOwed(*it) {
			it.DecisionNeeded = nil
		}
	}
}
