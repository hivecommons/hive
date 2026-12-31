package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A merge lane parks a pull request at stage/085-needs-decision under
// merge-refused:review-required when GitHub refused its merge, or its merge
// queue enqueue, for a missing approving review. What the PR waits on is a
// person's approval, the same need the review rule names for a PR the hive
// has not tried to merge yet. The 085 label alone read as a needs-decision
// park, so the two landed in different Overview card bands (Decide and
// Approve) for the same ask. The rule below gives the refused one the review
// rule's decision. Every other 085 reason (a fork guard, held workflow runs,
// a reviewer's requires_human, a sign-off or merge method refusal) stays a
// decision.

// stageRecordFor is the stage store's record for a pull request, with a short
// repo name qualified by org; no GitHub call. ok is false when the store is
// not wired, the number is unset, or the store has no record. The ownership
// readers (stageReasonFor, prStageReasonFor, stageApproverFor,
// abandonedPRFor) share this lookup.
func stageRecordFor(org string, pr github.PullRequest) (stagelabels.Record, bool) {
	store := adoptedPushStore()
	if store == nil || pr.Number <= 0 {
		return stagelabels.Record{}, false
	}
	repo := strings.TrimSpace(pr.Repo)
	if !strings.Contains(repo, "/") && strings.TrimSpace(org) != "" {
		repo = strings.TrimSpace(org) + "/" + repo
	}
	return store.Get(stagelabels.Key(repo, pr.Number))
}

// prParkReasonFor is the ownership pass's read of the stage store's reason
// for a PR the store has at stage/085-needs-decision, or "" for any other
// stage or an unknown PR. A short repo name is qualified with org, as
// abandonedPRFor does. It reads the same record the stage tracker shows; no
// GitHub call. The reason is for the head the stage pass last saw
// (Record.ActivityHead, noted in the same pass): when both that head and the
// listed PR's head are known and differ, the reason is about an older commit
// and reads as none.
func prParkReasonFor(org string) func(pr github.PullRequest) string {
	return prStageReasonFor(org, stagelabels.NeedsDecision)
}

// prStageReasonFor reads the stage store's reason for a PR it has at stage,
// or "" for any other stage, an unknown PR, or a record from an older head.
// prParkReasonFor (085) and prMergeGateReasonFor (080) are its two readers.
func prStageReasonFor(org string, stage stagelabels.Stage) func(pr github.PullRequest) string {
	return func(pr github.PullRequest) string {
		rec, ok := stageRecordFor(org, pr)
		if !ok || rec.Stage != stage {
			return ""
		}
		seen, head := strings.TrimSpace(rec.ActivityHead), strings.TrimSpace(pr.HeadSHA)
		if seen != "" && head != "" && !strings.EqualFold(seen, head) {
			return ""
		}
		return rec.Reason
	}
}

// stageReasonFor is the ownership pass's read of the stage store's current
// reason for a pull request at any stage, the fact the one human-need rule
// (human_need.go) classifies. It reads the same record the Activity monitor
// shows; no GitHub call. A record observed on another head than the one the
// PR now has describes an older commit and reads as none, as prParkReasonFor
// does.
func stageReasonFor(org string) func(pr github.PullRequest) string {
	return func(pr github.PullRequest) string {
		rec, ok := stageRecordFor(org, pr)
		if !ok {
			return ""
		}
		seen, head := strings.TrimSpace(rec.ActivityHead), strings.TrimSpace(pr.HeadSHA)
		if seen != "" && head != "" && !strings.EqualFold(seen, head) {
			return ""
		}
		return rec.Reason
	}
}

// prParkedForRefusedReview reports a PR at stage/085-needs-decision whose
// stage reason is merge-refused:review-required (a human-approved suffix
// aside: an approval GitHub still counts short of its rule leaves the same
// ask).
func prParkedForRefusedReview(pr github.PullRequest, env ownershipEnv) bool {
	if env.prParkReason == nil || !labelSet(pr.Labels)[config.PRNeedsDecisionStageLabel] {
		return false
	}
	base, _ := stagelabels.HumanApprovedReason(env.prParkReason(pr))
	return strings.EqualFold(strings.TrimSpace(base), stageengineprstage.AutoMergeReasonMergeRefusedReview)
}

// prRefusedReviewOwnership decides a non-draft PR parked at 085 only
// because GitHub refused its merge for a missing approving review: the
// review rule's decision, with its reason, when GitHub's review decision
// still blocks the merge (HumanReviewBlocksMerge, which also names an
// outstanding code-owner review under a null decision) and no other gate or
// parking label holds the PR. A refusal under a change request is not one:
// the refusal's matcher also takes GitHub's "reviews requesting changes"
// wording, and approving is not the step there. ok is false otherwise, and
// the parking rule decides as before.
func prRefusedReviewOwnership(pr github.PullRequest, cfg config.DashboardIssueBandsConfig, env ownershipEnv) (Ownership, bool) {
	if pr.Draft || !prParkedForRefusedReview(pr, env) {
		return Ownership{}, false
	}
	if pr.Protection != nil && pr.Protection.ReviewDecision == github.ReviewDecisionChangesRequested {
		return Ownership{}, false
	}
	reason, blocks := pr.HumanReviewBlocksMerge()
	if !blocks {
		return Ownership{}, false
	}
	rest := pr
	rest.Labels = withoutLabel(pr.Labels, config.PRNeedsDecisionStageLabel)
	if _, gated := prGateLabelOwnership(rest, cfg, env); gated {
		return Ownership{}, false
	}
	return reviewDecisionOwnership(reason), true
}

// reviewDecisionOwnership is the review rule's decision: a person's review
// decision keeps the PR from merging, for the rule reason names.
func reviewDecisionOwnership(reason string) Ownership {
	return yourTurn(OwnershipReasonReviewDecision, "Waiting on a person's review: "+reason)
}

// prChangeRequestOnCurrentHead reports a trusted person's standing
// CHANGES_REQUESTED review submitted against the PR's current head, with
// nothing pushed since (hivecommons/hive#23981). The next move is the
// author's push, not an approval: nothing a reviewer does moves the PR until
// the author updates it. Once a new head is pushed the review no longer
// matches it and the reviewer's turn returns, and a review the hive already
// answered and had re-requested is a re-approval, not another author push
// (#19538). Without the commit the review was submitted against the card
// cannot prove the author has not pushed, so the reviewer's turn is kept.
func prChangeRequestOnCurrentHead(pr github.PullRequest) bool {
	f := pr.Protection
	if f == nil || f.ReviewDecision != github.ReviewDecisionChangesRequested {
		return false
	}
	if f.LatestHumanReviewState != github.ReviewDecisionChangesRequested || f.LatestHumanReviewAddressed {
		return false
	}
	head, commit := strings.TrimSpace(pr.HeadSHA), strings.TrimSpace(f.LatestHumanReviewCommit)
	if head == "" || commit == "" || !strings.EqualFold(head, commit) {
		return false
	}
	return len(stageTrackerChangesAddressedBy(pr)) == 0
}

// withoutLabel returns a copy of labels without name, compared without
// case; labels itself is not changed.
func withoutLabel(labels []string, name string) []string {
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		if !strings.EqualFold(strings.TrimSpace(l), name) {
			out = append(out, l)
		}
	}
	return out
}

// OwnershipReasonMergeGateFailedRun: the merge gate holds the PR at 080 on its
// current head and only a person clears it (hivecommons/hive#25791).
const OwnershipReasonMergeGateFailedRun = "merge_gate_failed_run"

func init() {
	ownershipReasonVerbs[OwnershipReasonMergeGateFailedRun] = OwnershipVerbReview
}

// prMergeGateReasonFor is prParkReasonFor for stage 080.
func prMergeGateReasonFor(org string) func(pr github.PullRequest) string {
	return prStageReasonFor(org, stagelabels.AwaitingMergeAdmission)
}

// mergeHeldOwnership is the your-turn decision for a PR whose 080 reason the
// one rule reads as held for a person (askpolicy.ApplyReason, Facts.MergeHeld),
// the answer the Activity monitor's row shows. A draft, or a PR with a hold or
// needs-human label, keeps its own decision.
func mergeHeldOwnership(pr github.PullRequest, env ownershipEnv) (Ownership, bool) {
	if env.prMergeGateReason == nil || pr.Draft || escalation.HasNeedsHumanLabel(pr.Labels) || github.HasHoldLabel(pr.Labels) {
		return Ownership{}, false
	}
	wait := askpolicy.OwnerWaitOf(askpolicy.ApplyReason(askpolicy.Facts{Kind: askpolicy.KindPR}, env.prMergeGateReason(pr)))
	if wait == nil || !wait.Listed {
		return Ownership{}, false
	}
	return yourTurn(OwnershipReasonMergeGateFailedRun, wait.Line()+". No required check is red, so no fixer acts on it. Open the failed run on GitHub: if the failure is not this change's (an outage or a flaky job), re-run its failed jobs; otherwise push a fix, or close or hold the PR."), true
}
