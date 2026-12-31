package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// One rule for "does this item need a person now". The board derived that
// answer in more than one place - the server's your-turn decision
// (decidePROwnershipGated), the Activity monitor's needs_human flag
// (stageTrackerHumanCounts) and the status payload the inbox and the
// Overview count (computeCriticalPath and the governor) - and each read a
// different fact. A machine wait still in flight (CI running, the hive's own
// review gate waiting on a verdict, a fixer about to pick a red check up)
// read as a person's work on one surface and not on another, so the
// operator's needs-human figure never reached zero while nothing needed them.
//
// ClassifyHumanNeed is now the only classification: every surface asks it
// with the item's stage reason and the few facts that change the answer.
// Transient waits stay on the board with their own stage, caption and reason
// text; they are simply not counted as a human need. A genuine ask (a
// decision, a sentinel confirmation, a permission or push refusal the hive
// cannot supersede) is unchanged.

// HumanNeed is what an item is waiting on right now.
type HumanNeed int

const (
	// HumanNeedNone: no person is needed and no machine wait explains it.
	HumanNeedNone HumanNeed = iota
	// HumanNeedTransient: a machine wait in flight (CI, the review gate, a
	// fixer lane, a fallback). The item is moving; it is not human work.
	HumanNeedTransient
	// HumanNeedPerson: a person must act for the item to move.
	HumanNeedPerson
)

func (h HumanNeed) String() string {
	switch h {
	case HumanNeedTransient:
		return "transient"
	case HumanNeedPerson:
		return "person"
	default:
		return "none"
	}
}

// HumanNeedFacts are the facts beside the reason that can change the
// classification. Every field defaults to the conservative answer (false
// means "no machine fallback is known"), so a caller that cannot read a fact
// never hides a human need.
type HumanNeedFacts struct {
	// Reason is the stage/lane reason the item carries right now, e.g.
	// "check-pending" or "review-gate:awaiting-review-approval".
	Reason string
	// SelfAuthored: the item's author is this hive (its App, a clanker or a
	// relay lane), so a change request is the hive's own fix to make.
	SelfAuthored bool
	// FixerLane: an enabled fixer lane serves this repository (or the
	// review fix fallbacks are configured for it), so a red check has a
	// machine owner.
	FixerLane bool
	// FallbackReady: the fallback a refusal waits on has fired or is about
	// to (a fixer lane can carry the step; adoption can push the branch).
	FallbackReady bool
	// CanSupersedePush: the hive may push to (or adopt) the branch a fork
	// or workflow refusal names, so that refusal is machine-recoverable.
	CanSupersedePush bool
}

// Stage reasons the classifier reads. They are the tokens the stage engine
// and the merge lanes already write into the stage store and the stage
// labels, not new vocabulary. Where the producing package exports the token
// as a constant, this file aliases it so a producer-side rename cannot leave
// the classifier matching a string nothing writes any more. The remaining
// tokens have no exported constant in their producing package
// (pkg/github/commit_ci.go, pkg/stageengine's lane reasons and the decision
// vocabulary), so they stay literal here.
const (
	humanNeedReasonCheckPending       = "check-pending"
	humanNeedReasonCheckPendingPrefix = "required-check-pending:"
	humanNeedReasonStatusPending      = "status-pending"
	// prstage exports the review-gate prefix and each outcome it appends.
	humanNeedReasonReviewGateApproval = stageengineprstage.AutoMergeReasonReviewGatePrefix +
		stageengineprstage.ReviewGateOutcomeAwaiting
	humanNeedReasonReviewGateNoBundle = stageengineprstage.AutoMergeReasonReviewGatePrefix +
		stageengineprstage.ReviewGateOutcomeNoBundle
	humanNeedReasonCheckFailingPrefix = "check-failing:"
	humanNeedReasonRequiredFailPrefix = "required-check-failing:"
	humanNeedReasonOptionalFailPrefix = stageengineprstage.StageReasonOptionalCheckFailing
	// The contributor lane's own change request (prstage) and the review
	// lane's verdict (stagelabels), plus the bare outcome both vocabularies
	// share for a returned head.
	humanNeedReasonContributorChanges  = stageengineprstage.ContributorLaneReasonChangesRequested
	humanNeedReasonChangesRequested    = stageengineprstage.ReviewGateOutcomeChangesRequested
	humanNeedReasonVerdictChangesFirst = stagelabels.LaneReasonChangesRequested
	humanNeedReasonVerdictChangesAlt   = "reviewer-verdict:request_changes"
	humanNeedReasonAuthorPermission    = "author-permission-missing"
	humanNeedReasonUntrustedAuthorRole = "untrusted-author-role"
	humanNeedReasonUntrustedMerger     = "untrusted-merger"
	humanNeedReasonForkNonMember       = "fork-non-member"
	humanNeedReasonWorkflowPermission  = stageengineprstage.AutoMergeReasonWorkflowPermission
	humanNeedReasonDecision            = "decision"
	humanNeedReasonNeedsDecision       = "needs-decision"
	humanNeedReasonLinkedDecisionPre   = stageengineprstage.LinkedIssueReasonNeedsDecisionPrefix
	humanNeedReasonNeedsHumanSuffix    = ":needs-human"
	humanNeedReasonSentinel            = "sentinel"
	humanNeedReasonSentinelAlert       = "sentinel-alert"
	humanNeedReasonNeedsRebase         = "needs-rebase"
)

// ClassifyHumanNeed is the single rule. It reads the item's reason (with any
// `:human-approved@login` suffix removed) and the facts above.
func ClassifyHumanNeed(f HumanNeedFacts) HumanNeed {
	reason, _ := stagelabels.HumanApprovedReason(strings.TrimSpace(f.Reason))
	lower := strings.ToLower(strings.TrimSpace(reason))
	if lower == "" {
		return HumanNeedNone
	}
	switch {
	// A check still running, or the hive's own review gate waiting on its
	// verdict, is the pipeline moving. Both are transient whatever the
	// author: they end by themselves.
	case lower == humanNeedReasonCheckPending,
		strings.HasPrefix(lower, humanNeedReasonCheckPendingPrefix),
		lower == humanNeedReasonStatusPending,
		strings.HasPrefix(lower, humanNeedReasonReviewGateApproval),
		strings.HasPrefix(lower, humanNeedReasonReviewGateNoBundle):
		return HumanNeedTransient
	// A red check belongs to a fixer lane when one exists; without one a
	// person fixes it, exactly as before.
	case strings.HasPrefix(lower, humanNeedReasonCheckFailingPrefix),
		strings.HasPrefix(lower, humanNeedReasonRequiredFailPrefix),
		strings.HasPrefix(lower, humanNeedReasonOptionalFailPrefix):
		if f.FixerLane {
			return HumanNeedTransient
		}
		return HumanNeedPerson
	// A change request on the hive's own item is the hive's next head; on
	// anyone else's it is a person's review to act on.
	case lower == humanNeedReasonContributorChanges,
		lower == humanNeedReasonChangesRequested,
		lower == humanNeedReasonVerdictChangesFirst,
		lower == humanNeedReasonVerdictChangesAlt:
		if f.SelfAuthored {
			return HumanNeedTransient
		}
		return HumanNeedPerson
	// A missing App permission is a person's until the recorded fallback
	// takes it (adoption, a branch the hive may push); then it is the
	// fallback moving.
	case lower == humanNeedReasonAuthorPermission:
		if f.FallbackReady {
			return HumanNeedTransient
		}
		return HumanNeedPerson
	// A fork or workflow push refusal stays a person's unless the hive can
	// push to or adopt the branch itself.
	case lower == humanNeedReasonForkNonMember,
		lower == humanNeedReasonWorkflowPermission,
		lower == humanNeedReasonUntrustedAuthorRole,
		lower == humanNeedReasonUntrustedMerger:
		if f.CanSupersedePush {
			return HumanNeedTransient
		}
		return HumanNeedPerson
	// Genuine asks. A linked-issue decision carries its own needs-human
	// suffix; the rest are named decisions or confirmations.
	case lower == humanNeedReasonDecision,
		lower == humanNeedReasonNeedsDecision,
		strings.HasPrefix(lower, humanNeedReasonNeedsDecision+":"),
		strings.HasPrefix(lower, humanNeedReasonLinkedDecisionPre) && strings.HasSuffix(lower, humanNeedReasonNeedsHumanSuffix),
		lower == humanNeedReasonSentinel,
		lower == humanNeedReasonSentinelAlert,
		lower == humanNeedReasonNeedsRebase:
		return HumanNeedPerson
	}
	return HumanNeedNone
}

// ownershipNeedsPersonFirst reports the decisions that already name a
// person's step from facts the reason token cannot carry. They are never
// downgraded by a transient-looking reason.
func ownershipNeedsPersonFirst(code string) bool {
	switch code {
	case OwnershipReasonCIReportingStalled,
		// A held PR asks a person to review it and release the hold. The
		// stage reason it carries was recorded before the hold and stays
		// frozen while the sweep skips held PRs, so it cannot downgrade the
		// ask.
		OwnershipReasonLevelGateHold,
		OwnershipReasonOutreachHold,
		OwnershipReasonPolicyHold,
		OwnershipReasonHoldSourceUnknown,
		// The stale safety net exists for waits that do not resolve
		// (dashboard.md, "Safety net"): an item untouched for a stale period
		// is the operator's even when its frozen reason reads as a machine
		// wait, so a transient reason must not withdraw the guarantee in
		// exactly the unnoticed case the net covers.
		OwnershipReasonStaleSafetyNet,
		OwnershipReasonHivePRFixStalled,
		OwnershipReasonReviewAnsweredCheckMissing,
		OwnershipReasonReviewRequiresHuman,
		OwnershipReasonReviewRejected,
		OwnershipReasonReviewDispatchHold,
		OwnershipReasonReviewLoopCap,
		OwnershipReasonAdjudicatorHandedOff,
		OwnershipReasonAdjudicatorReescalated,
		OwnershipReasonAdjudicatorRecommendedClose:
		return true
	}
	return false
}

// transientWaitDecision applies the one rule to a your-turn decision: when
// the item's stage reason is a machine wait in flight, the decision keeps its
// reason code and reason text (so nothing is hidden) and stops being your
// turn. It then waits on that machine step, which is what the row's own stage
// and caption already say. A reason the rule classifies as a person's (a
// decision, a sentinel or needs-rebase confirmation, a refusal the hive cannot
// supersede) is never downgraded, whatever the decision code.
func transientWaitDecision(o Ownership, facts HumanNeedFacts) Ownership {
	if !o.YourTurn {
		return o
	}
	// Some decisions name a person from a fact the reason token cannot carry:
	// the CI reporting stall's token is check-pending, yet a person must
	// re-run the job; the fix-stalled and review-loop rules have already
	// decided nothing else will move the item.
	if ownershipNeedsPersonFirst(o.ReasonCode) {
		return o
	}
	if ClassifyHumanNeed(facts) != HumanNeedTransient {
		return o
	}
	o.YourTurn = false
	o.InboxRank = 0
	o.WaitingElsewhere = true
	return o
}

// humanNeedFactsForPR reads the facts the rule needs for a pull request.
func (e ownershipEnv) humanNeedFactsForPR(pr github.PullRequest) HumanNeedFacts {
	f := HumanNeedFacts{SelfAuthored: prAgentRole(pr) != "" || pr.HiveAttributed}
	if e.stageReason != nil {
		f.Reason = e.stageReason(pr)
	}
	if e.fixerLane != nil {
		f.FixerLane = e.fixerLane(pr.Repo)
	}
	// FallbackReady and CanSupersedePush stay false here. The PR's
	// MaintainerCanModify flag only says the branch is modifiable in
	// principle: it is the fork author's own checkbox, it does not cover a
	// diff under .github/workflows/ (the App cannot push that), and adoption
	// is itself an operator action. None of that is a fallback that has
	// fired, so a permission or push refusal stays the operator's until a
	// caller can read a recorded fallback.
	return f
}

// stageTrackerPersonWhyWins reports a needs_human_why source that names a
// concrete person's step rather than restating the row's state. Those win
// over the transient classification even when the row's reason token is a
// machine wait: a confirmed CI reporting stall's token is check-pending, but
// a person must re-run the job.
func stageTrackerPersonWhyWins(why *StageTrackerNeedsHumanWhy) bool {
	if why == nil {
		return false
	}
	switch why.Source {
	case needsHumanSourceCIReportingStalled,
		needsHumanSourceHiveFixStalled,
		needsHumanSourceBlockedOnOwner,
		needsHumanSourceFiledForHelp,
		needsHumanSourceLevelGate,
		needsHumanSourceHiveHold,
		needsHumanSourceApproval:
		return true
	}
	return false
}

// stageTrackerHumanNeed applies the same rule to one tracker row. A stored
// decision is authoritative for who can move the row, but a transient stage
// reason still withholds the Needs human flag: the row shows its own stage
// and caption and is moving, not waiting on a person. A row without a
// decision keeps the stage/modifier predicates (and never gains a human need
// from a bare reason).
func stageTrackerHumanNeed(it StageTrackerItem) HumanNeed {
	if it.Advisory != nil {
		return HumanNeedNone
	}
	if it.Stage == trackerNumberNeedsDecision && stageTrackerFixOwed(it) {
		// Still at the decision stage, and its review asked for changes: the
		// fix comes first and the next stage pass moves it.
		return HumanNeedTransient
	}
	reason := it.Reason
	if it.reasonOnOtherHead {
		// The stage store observed this reason on a commit the PR has since
		// replaced. The ownership pass reads such a record as no reason at
		// all (stageReasonFor), so the tracker must not let the stale token
		// downgrade a your-turn row the server keeps.
		reason = ""
	}
	if o := it.Ownership; o != nil {
		if !o.YourTurn {
			return HumanNeedNone
		}
		// A decision that names a person from a fact the reason cannot carry
		// (the CI reporting stall's check-pending token, the fix-stalled and
		// review-loop rules) is kept, exactly as the server keeps it
		// (transientWaitDecision's ownershipNeedsPersonFirst guard).
		if ownershipNeedsPersonFirst(o.ReasonCode) {
			return HumanNeedPerson
		}
		// The server never applies the transient downgrade to a held PR
		// (decideRepoOwnership's `if !held`): its stage reason is frozen from
		// before the hold, and reviewing it then releasing the hold is the
		// operator's ask. The tracker therefore keeps the row Needs human, so
		// it cannot drop out of both chips (OnHold is false for a your-turn
		// row).
		if stageTrackerOnHold(it) {
			return HumanNeedPerson
		}
		// A concrete instruction the row already names (a confirmed CI
		// reporting stall, a stalled 070 nothing will fix, a person's
		// blocker, a level gate or App-permission ask) is a person's,
		// whatever the reason token says.
		if stageTrackerPersonWhyWins(stageTrackerNeedsHumanWhyFor(it)) {
			return HumanNeedPerson
		}
		// Otherwise the reason alone decides: a machine wait in flight is
		// not Needs human even on a row wearing a needs-human label, which
		// stays on the row and returns when the wait ends.
		if ClassifyHumanNeed(HumanNeedFacts{Reason: reason}) == HumanNeedTransient {
			return HumanNeedTransient
		}
		return HumanNeedPerson
	}
	why := stageTrackerNeedsHumanWhyFor(it)
	if stageTrackerPersonWhyWins(why) {
		return HumanNeedPerson
	}
	if ClassifyHumanNeed(HumanNeedFacts{Reason: reason}) == HumanNeedTransient {
		return HumanNeedTransient
	}
	if why != nil || stageTrackerNeedsHuman(it) {
		return HumanNeedPerson
	}
	return HumanNeedNone
}
