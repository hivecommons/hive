package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Reclassifying work that is not a person's decision out of the Needs human
// list (operator request: drive the board's needs-human count to zero and fix
// what puts items there when no person is actually asked).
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
//   - a requires_human hold whose only remaining step is an approval GitHub
//     refuses from the author (ownership_review_holds.go,
//     OwnershipReasonReviewSecondApprover).
//
// Each helper below is display-only: none of them releases a hold, removes a
// label or admits a head. The real gates stay exactly where they were. Only
// the row's placement and wording change.

// stageTrackerAuthorWorkOnly reports a PR parked on its author where the
// head's own CI is the only named blocker: a red check, or a required check
// that produced no verdict. The CI activity gate already names both, and a
// held, sentinel-flagged or unauthorized row is never this (those wait on a
// person for their own reason).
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
	switch stageTrackerHumanGateCIState(it) {
	case gateCIRed, gateCIInconclusive:
		return true
	}
	return false
}

// stageTrackerForkTakeoverInReach reports a row whose recorded blocker is the
// hive's refusal to re-home a fork head while the hive can now supersede it
// itself: the same guards the adoption engine re-reads, as far as the row
// knows them (forkRehomeSupersedeInReach). The row keeps its caption; it is
// no longer a person's to move.
func stageTrackerForkTakeoverInReach(it StageTrackerItem) bool {
	if it.Adoption == nil || it.Adoption.BlockedBy != stagelabels.AdoptBlockedForkRehomeRefused {
		return false
	}
	return forkRehomeSupersedeInReach(it, stageTrackerOnHold(it))
}

// stageTrackerReviewDecisionAnsweredHere reports a PR the review swarm parked
// on a requires_human question a person has already answered on this head:
// the recorded answer clears the ask instead of the hive asking again. A
// hold, sentinel alert, unauthorized step or second blocker keeps its own
// ask, and a head that is not the one the review asked about never counts.
func stageTrackerReviewDecisionAnsweredHere(it StageTrackerItem) bool {
	if !it.reviewAnswered || it.Kind != "pr" {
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

// stageTrackerRecordedReviewAnswer reports whether a person's recorded
// decision (a `/hive decision` reply, a dashboard Approve, or a trusted
// review the un-park sweep recorded) stands on head after the verdict that
// asked it. It reads the same ledger ownership's answeredApproval and
// answeredChangeRequest read, so the row and the decision cannot disagree.
// repos are the spellings the snapshot may carry for one repository; the
// ledger records owner/repo.
func stageTrackerRecordedReviewAnswer(repos []string, number int, head string, agg *review.Aggregate) bool {
	if agg == nil || strings.TrimSpace(head) == "" {
		return false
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
		return false
	}
	at := req.CommentedAt
	if at.IsZero() {
		at = req.RecordedAt
	}
	since := agg.FirstRecorded()
	if at.IsZero() || since.IsZero() {
		// An answer with no time cannot be placed against the question; an
		// untimed verdict is answered by any recorded answer on the head.
		return at.IsZero() || !since.After(at)
	}
	return !at.Before(since)
}

// forkTakeoverInReachFor builds the ownership hook that tells a needs-human
// labelled fork PR the hive can now supersede. org qualifies a bare
// repository name the snapshot carries. A nil store, a head with no record,
// an adopted head, or a recorded workflow-path fence leaves the PR a
// person's, exactly as the tracker's own rule does.
func forkTakeoverInReachFor(store *stagelabels.Store, org string) func(github.PullRequest) bool {
	if store == nil {
		return nil
	}
	return func(pr github.PullRequest) bool {
		head := strings.TrimSpace(pr.HeadSHA)
		if !pr.FromFork || !pr.MaintainerCanModify || head == "" {
			return false
		}
		rec, ok := forkTakeoverRecord(store, pr.Repo, org, pr.Number)
		if !ok || !rec.ForkRehomeRefused(head) {
			return false
		}
		if rec.Adopted(head) || rec.AdoptedInPlace() {
			return false
		}
		return !stageTrackerWorkflowPathHeld("", rec, true)
	}
}

// forkTakeoverRecord reads the stage record under either spelling the
// snapshot may carry for the repository.
func forkTakeoverRecord(store *stagelabels.Store, repo, org string, number int) (stagelabels.Record, bool) {
	if rec, ok := store.Get(stagelabels.Key(repo, number)); ok {
		return rec, true
	}
	repo = strings.TrimSpace(repo)
	org = strings.TrimSpace(org)
	if org == "" || repo == "" || strings.Contains(repo, "/") {
		return stagelabels.Record{}, false
	}
	return store.Get(stagelabels.Key(org+"/"+repo, number))
}
