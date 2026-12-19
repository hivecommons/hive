package dashboard

import (
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/fleetreport"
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
//   - an answered requires_human hold on a PR the hive owner authored, whose only
//     remaining step is an approval GitHub refuses the author: a second
//     trusted account's sign-off (OwnershipReasonReviewSecondApprover, the
//     ownership-side helpers at the bottom of this file).
//
// Every helper for the four states lives in this one file — the tracker
// predicates above and the ownership-side reason builders, the owner-author
// check and its env wiring below — so the reclassification rules have a
// single home instead of being spread over the files that call them.
//
// Each helper below is display-only: none of them releases a hold, removes a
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

// stageTrackerRecordedReviewAnswer reports whether a person's recorded
// decision (a `/hive decision` reply, a dashboard Approve, or a trusted
// review the un-park sweep recorded) stands on head after the verdict that
// asked it. It reads the same ledger ownership's answeredApproval and
// answeredChangeRequest read, so the row and the decision cannot disagree.
// repos are the spellings the snapshot may carry for one repository; the
// ledger records owner/repo.
func stageTrackerRecordedReviewAnswer(repos []string, number int, head string, agg *review.Aggregate) bool {
	_, ok := recordedReviewAnswer(repos, number, head, agg)
	return ok
}

// recordedReviewAnswer returns the current answer and whether it stands after the question.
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
	at := req.CommentedAt
	if at.IsZero() {
		at = req.RecordedAt
	}
	since := agg.FirstRecorded()
	if at.IsZero() || since.IsZero() {
		// An answer with no time cannot be placed against the question; an
		// untimed verdict is answered by any recorded answer on the head.
		return req, at.IsZero() || !since.After(at)
	}
	return req, !at.Before(since)
}

// forkTakeoverInReachFor builds the ownership hook that tells a needs-human
// labelled fork PR the hive can now supersede. org qualifies a bare
// repository name the snapshot carries. A nil store, a head with no record,
// an adopted head, a workflow-path fence, a sentinel alert or an unauthorized
// step leaves the PR a person's. The ownership pass has already handled
// holds before calling this hook.
func forkTakeoverInReachFor(store *stagelabels.Store, org, sentinelLabel string, server *Server) func(github.PullRequest) bool {
	if store == nil {
		return nil
	}
	if sentinelLabel == "" {
		sentinelLabel = config.DefaultSentinelLabel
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
		row := StageTrackerItem{
			Kind: "pr", FromFork: pr.FromFork, MaintainerCanModify: pr.MaintainerCanModify,
			Adopted:       rec.Adopted(head) || rec.AdoptedInPlace(),
			WorkflowPath:  stageTrackerWorkflowPathHeld(rec.Reason, rec, true),
			SentinelAlert: stageTrackerHasLabel(pr.Labels, sentinelLabel),
			Labels:        pr.Labels,
		}
		row.UnauthorizedStep, _ = stageTrackerUnauthorized(rec.Reason)
		// The reach check runs twice on purpose: this first pass is a cheap
		// early-out that skips the sentinel verifier's GitHub read below
		// for a row that can never be in reach, and the second re-checks
		// after that read, because a live sentinel alert it finds on the
		// head flips the row out of reach.
		if !forkRehomeSupersedeInReach(row, false) {
			return false
		}
		if server != nil {
			if verifier, err := server.reviewEvidenceVerifier(); err == nil {
				repo := pr.Repo
				if !strings.Contains(repo, "/") && org != "" {
					repo = org + "/" + repo
				}
				row.SentinelAlert, _, _, _ = server.stageTrackerSentinel(&verifier, repo, pr.Number, head, pr.Labels)
			}
		}
		return forkRehomeSupersedeInReach(row, false)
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

// forkRehomeTakeoverWaitReason is the wait for a fork PR the hive's supersede
// now carries. It names the actor (the hive) so the row never reads as a
// decision still owed by a person.
const forkRehomeTakeoverWaitReason = "The hive declined to re-home this fork once; its fork now allows maintainer edits, so the hive supersedes it with its own PR carrying the author's commits. Nothing here needs a person."

// authorIsOwner reports a PR the hive owner authored. GitHub refuses that
// login's own Approve review, so once the decision is recorded another
// trusted account must release the hold. Nil is nobody (fail closed).
func (e ownershipEnv) authorIsOwner(pr github.PullRequest) bool {
	return e.isOwner != nil && e.isOwner(pr.Author)
}

// ownerLoginCheck is shared by the ownership pass and Server.isOwnerLogin: the
// explicit owner identities in dashboard.authorized_users, normalised and
// compared case-insensitively. It is never the trust tier or a merge right, so
// a merger who is not an owner stays subject to every self-approval rule.
// A nil config returns nil, which treats nobody as an owner.
func ownerLoginCheck(cfg *config.Config) func(string) bool {
	if cfg == nil {
		return nil
	}
	owners := fleetreport.NormalizeLogins(cfg.Dashboard.OwnerLogins())
	if len(owners) == 0 {
		return nil
	}
	return func(login string) bool {
		want := fleetreport.NormalizeLogin(login)
		if want == "" {
			return false
		}
		for _, owner := range owners {
			if owner == want {
				return true
			}
		}
		return false
	}
}

// answeredSecondApproverReason is the wait once the author's own decision is
// recorded on the head: the answer stands, and only the second account's
// approval is outstanding.
func answeredSecondApproverReason(req review.HumanChangeRequest) string {
	who := "Your"
	if a := strings.TrimSpace(req.Actor); a != "" {
		who = "@" + a + "'s"
	}
	return "Waiting on a second trusted account: " + who + " decision is recorded on this head; the review hold lifts on another trusted account's GitHub Approve review or `/hive approve` reply, since GitHub refuses the author's own approval."
}
