package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/review"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Reclassifying work that is not a person's decision out of the Needs human
// list: rows whose next mover is the hive, a check or a second account are
// placed and worded as that mover's, so the list a person reads holds only
// what a person must actually decide.
//
// Four states used to read as "Needs human" although the next mover was the
// hive, a check, or a second account rather than the operator:
//
//   - a hive-authored or human-authored PR parked on its author where the
//     only named blocker is the head's own CI (stageTrackerAuthorWorkOnly).
//     A failing check is work, not a decision; the fix lane or the author
//     moves it.
//   - a fork PR the hive once declined to re-home, once the fork allows
//     maintainer edits and every guard the tracker can see is clear: the
//     supersede automation the hive already runs takes it over
//     (stageTrackerForkTakeoverInReach).
//   - a reviewer's requires_human question a person already answered on the
//     head: the ask is answered, not pending (stageTrackerReviewDecisionAnsweredHere).
//   - a requires_human hold on a PR the hive owner authored and answered, whose
//     only remaining step is an approval GitHub refuses the author: a second
//     trusted account's sign-off (OwnershipReasonReviewSecondApprover; the
//     ownership-side helpers live in the ownership_*.go files that call
//     them).
//
// Each helper here is display-only: none of them releases a hold, removes a
// label or admits a head. The real gates stay exactly where they were. Only
// the row's placement and wording change.

// stageTrackerAuthorWorkOnly reports a PR parked on its author where the
// head's own CI is the only named blocker: a red check, or a required check
// that produced no verdict. The CI activity gate already names both, and a
// held, sentinel-flagged or unauthorized row is never this (those wait on a
// person for their own reason). An outstanding rework request is a named
// blocker of its own — the author owes code changes on this head — so a red
// or verdict-less CI on a head the request stands on is not the only thing
// parked on the author; the row keeps its your-turn read until the rework
// is pushed (stageTrackerReworkFor).
func stageTrackerAuthorWorkOnly(it StageTrackerItem) bool {
	if it.Kind != "pr" || !slices.Contains(stageTrackerNeedsHumanAuthorStages, it.Stage) {
		return false
	}
	if it.Hold != nil || slices.Contains(it.Modifiers, modHold) || hasOwnHumanGate(it) {
		return false
	}
	if stageTrackerSentinelHeld(it) || strings.TrimSpace(it.UnauthorizedStep) != "" || it.BlockedOwnerReason != "" {
		return false
	}
	if it.Rework != nil && it.Rework.State != reworkStatePushed {
		return false
	}
	switch stageTrackerHumanGateCIState(it) {
	case gateCIRed, gateCIInconclusive:
		return true
	}
	return false
}

// stageTrackerForkTakeoverInReach reports a row whose recorded blocker is the
// hive's refusal to re-home a fork head while the hive can now supersede it
// itself: the same guards the adoption engine re-reads, as far as the row
// knows them (forkRehomeSupersedeInReach). With adoption off, a review that
// hands the head to a person, or a fork-guard park, the engine refuses the
// takeover, so the row stays a person's (forkTakeoverRefusedOnHead is the
// ownership pass's twin). The row keeps its caption; it is no longer a
// person's to move.
func stageTrackerForkTakeoverInReach(it StageTrackerItem) bool {
	if it.Adoption == nil || it.Adoption.BlockedBy != stagelabels.AdoptBlockedForkRehomeRefused {
		return false
	}
	if it.adoptionOff || strings.HasPrefix(strings.TrimSpace(it.Reason), stageengineprstage.StageReasonForkGuard) {
		return false
	}
	if it.ReviewActivity != nil && it.ReviewActivity.State == "human_decision" && stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) {
		return false
	}
	return forkRehomeSupersedeInReach(it, stageTrackerOnHold(it))
}

// stageTrackerReviewDecisionAnsweredHere reports a PR the review swarm parked
// on a requires_human question a person has already answered on this head:
// the recorded answer clears the ask instead of the hive asking again. A
// hold, sentinel alert, unauthorized step or second blocker keeps its own
// ask, a head that is not the one the review asked about never counts, and a
// row the ownership pass already returned to a person keeps that ask too —
// the your-turn decision leads, so this reader never reclassifies it.
func stageTrackerReviewDecisionAnsweredHere(it StageTrackerItem) bool {
	if !it.reviewAnswered || it.Kind != "pr" || (it.Ownership != nil && it.Ownership.YourTurn) {
		return false
	}
	if it.Stage != stagelabels.NeedsDecision.Number() && !slices.Contains(it.Modifiers, modNeedsDecision) {
		return false
	}
	if it.Hold != nil || slices.Contains(it.Modifiers, modHold) || stageTrackerSentinelHeld(it) || strings.TrimSpace(it.UnauthorizedStep) != "" {
		return false
	}
	// A park on its own agent's filed-for-help issue keeps its ask: answering
	// it starts from that issue, not the PR (stage_tracker_filed_for_help.go).
	if it.FiledForHelpIssue > 0 {
		return false
	}
	return it.ReviewActivity != nil && it.ReviewActivity.State == "human_decision" &&
		stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head)
}

// recordedReviewAnswer returns the person's recorded approval that stands on
// head after the verdict that asked it, and whether it stands. It reads the
// same ledger ownership's answeredApproval reads and applies the same
// filter — a bare approval recorded from a `/hive decision` — and the same
// time rule (decisionAnswersSince), so the row and the ownership pass cannot
// disagree: a changes_requested directive or a record from any other source
// never answers the ask. repos are the
// spellings the snapshot may carry for one repository; the ledger records
// owner/repo.
func recordedReviewAnswer(repos []string, number int, head string, agg *review.Aggregate) (review.HumanChangeRequest, bool) {
	if agg == nil || strings.TrimSpace(head) == "" {
		return review.HumanChangeRequest{}, false
	}
	store := ownershipDecisionAnswers()
	var req review.HumanChangeRequest
	found := false
	for _, repo := range repos {
		if strings.TrimSpace(repo) == "" {
			continue
		}
		if r, ok := review.DecisionAnswerFor(store, repo, number, head); ok {
			req, found = r, true
			break
		}
	}
	if !found {
		return review.HumanChangeRequest{}, false
	}
	// The same filter the ownership pass applies (answeredApproval): only a
	// person's approval-kind `/hive decision` answers the ask. A
	// changes_requested directive or a record from another source must not
	// clear a live requires_human ask on ownership-less rows.
	if !req.IsApproval() || req.Source != review.HumanChangeRequestSourceDecision {
		return review.HumanChangeRequest{}, false
	}
	if !decisionAnswersSince(req, agg.FirstRecorded()) {
		return review.HumanChangeRequest{}, false
	}
	return req, true
}
