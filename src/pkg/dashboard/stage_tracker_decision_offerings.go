package dashboard

import "strings"

// The offerings invariant (owner request, hivecommons/hive#24344): every
// action the activity monitor offers on a row must be one the row's real
// state can honour. A row read "Needs human · sentinel" with "Ask author to
// fix CI" while every check was green, and a conflicting PR offered "Approve
// and let hive merge" that Tide could not take.
//
// decisionOfferRefusal is the one rule. It is applied to every option of
// every decision in decisionPruneUnsatisfiableOffers (the existing offer
// pipeline, after the builder and the CI gate), and the state matrix test
// evaluates every state against it. A new builder that offers an action its
// state cannot satisfy is pruned here and fails the test.

// decisionDelegateLabel is the plain "Let hive decide" the delegate verb
// reads unless the head's CI asks for the author nudge.
const decisionDelegateLabel = "Let hive decide"

// decisionSentinelDelegateConsequence is what a delegated decision does on a
// PR with an open sentinel alert: executeDelegatedDecision defers its approval,
// since only a person clears the sentinel label (hivecommons/hive#26485).
const decisionSentinelDelegateConsequence = "Records the hive's view only; a person must press Confirm safe"

// decisionSentinelDelegate words the delegate option of a sentinel-held row.
func decisionSentinelDelegate(o StageTrackerDecisionOption, sentinel bool) StageTrackerDecisionOption {
	if sentinel {
		o.Consequence = decisionSentinelDelegateConsequence
	}
	return o
}

// decisionWhyConflictingQueue is why the merge queue offer cannot stand on a
// branch that conflicts with its base: the queue takes a green, mergeable
// head, and the rebase-then-merge follow-through is the action that moves
// this one.
const decisionWhyConflictingQueue = "Its branch conflicts with the base, so the merge queue cannot take it until it is rebased; use Rebase, then merge as maintainer"

// decisionOfferRefusal says why action o cannot be honoured in the row's
// state, or "" when it stands. The reasons are the same words a disabled
// option carries, so an offer that survives never contradicts its row.
func decisionOfferRefusal(it StageTrackerItem, o StageTrackerDecisionOption) string {
	// A disabled option is not an offer to act: its own reason explains it.
	// The delegate label is the exception, since it is the row's word for
	// the ask even when the viewer cannot press it.
	if o.Action == decisionActionDelegate {
		if o.Label == decisionNudgeFixCILabel {
			// The author nudge is never the delegate verb on a needs-human
			// row: the invariant (hivecommons/hive#24311, #24406, #24389) is
			// that every needs-human row offers "Let hive decide". Repair it
			// via the prune step even when CI is red.
			if !decisionCINudgeWarranted(it) || stageTrackerNeedsHuman(it) {
				return "needs-human row offers Let hive decide"
			}
		}
		return ""
	}
	if !o.Enabled || it.Kind != "pr" {
		// On an issue row, Approve approves the hive's direction, not a PR
		// head: its linked PR's CI does not narrow it.
		return ""
	}
	state := stageTrackerHumanGateCIState(it)
	switch o.Action {
	case decisionActionApprove, decisionActionMergeNow, decisionActionQueueMerge:
		if state == gateCIRed || state == gateCIInconclusive {
			return decisionCINoVerdictBlocker(it, state)
		}
		if o.Action == decisionActionQueueMerge && stageTrackerNeedsRebase(it) {
			return decisionWhyConflictingQueue
		}
	}
	return ""
}

// decisionPruneUnsatisfiableOffers drops or repairs every offer the row's
// state cannot honour. An approval or a merge is removed (a greyed one still
// reads as a decision); a conflicting merge-queue offer is disabled
// with its reason; the delegate stays but loses the CI-failure words when no
// blocking check is failing. On a needs-human row the delegate is always
// "Let hive decide" with a generic consequence (hivecommons/hive#24311,
// #24406, #24389).
func decisionPruneUnsatisfiableOffers(it StageTrackerItem, d *StageTrackerDecision) *StageTrackerDecision {
	if d == nil || len(d.Options) == 0 {
		return d
	}
	out := make([]StageTrackerDecisionOption, 0, len(d.Options))
	for _, o := range d.Options {
		refusal := decisionOfferRefusal(it, o)
		switch {
		case refusal == "":
			out = append(out, o)
		case o.Action == decisionActionDelegate:
			o.Label = decisionDelegateLabel
			// For needs-human rows, use a generic delegate consequence
			// instead of the cleaned nudge text.
			if stageTrackerNeedsHuman(it) {
				o.Consequence = "Hive decides the next step"
			} else {
				o.Consequence = strings.TrimSpace(stageTrackerDropCIWords(o.Consequence))
			}
			out = append(out, o)
		case o.Action == decisionActionQueueMerge:
			out = append(out, decisionOption(o.Action, o.Label, false, refusal))
		}
	}
	d.Options = out
	return d
}

// stageTrackerDropCIWords removes the CI-failure clause and nudge sentence a
// no-verdict head can no longer back from a delegate consequence.
func stageTrackerDropCIWords(consequence string) string {
	c := strings.TrimSpace(consequence)
	for _, words := range []string{decisionCINudgeWhyRed, decisionCINudgeWhyInconclusive, decisionNudgeFixCIConsequence} {
		c = strings.TrimSpace(strings.Replace(c, words, "", 1))
	}
	return c
}
