package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/github"
)

// A `blocked` issue whose blocker is a person's action (a permission to
// grant, an account to set up, work that lives in another repository) is not
// Actionable: no agent can move it. The blocked-on marker's kind=owner-action
// form says so, and the enumeration carries it as the filtered reason
// "blocked owner-action: <reason>". The row then reads Needs human with the
// reason as its caption line.

// needsHumanSourceBlockedOnOwner names this wait as a needs_human_why source.
// The reason line is stageTrackerBlockedOwnerLine.
const needsHumanSourceBlockedOnOwner = "blocked-on-owner"

// stageTrackerBlockedOwnerChip is the one phrase for a wait on a person.
const stageTrackerBlockedOwnerChip = "Needs human"

// stageTrackerBlockedOwnerPrefix opens the reason line.
const stageTrackerBlockedOwnerPrefix = "needs an owner action"

// stageTrackerBlockedOwnerLine is the one-line reason: "needs an owner
// action: <reason>", or the bare phrase when the marker carries no reason.
func stageTrackerBlockedOwnerLine(reason string) string {
	if r := strings.TrimSpace(reason); r != "" {
		return stageTrackerBlockedOwnerPrefix + ": " + r
	}
	return stageTrackerBlockedOwnerPrefix
}

// stageTrackerBlockedOwner fills the row's BlockedOwnerReason and caption
// from an owner-action blocked reason; it reports whether the reason was one.
// Like the PR variant it never adds the `blocked` modifier (the label does).
func stageTrackerBlockedOwner(it *StageTrackerItem, filterReason string) bool {
	reason, ok := github.ParseBlockedOwnerReason(filterReason)
	if !ok {
		return false
	}
	line := stageTrackerBlockedOwnerLine(reason)
	it.BlockedOwnerReason = line
	clause := stageTrackerBlockedOwnerChip + ": " + line
	if it.Stage == 0 {
		it.Caption = clause
		it.Actor = "owner"
		return true
	}
	it.Caption = joinClause(it.Caption, clause)
	return true
}

// decisionAskedByBlockedOn is who parked an owner-action block: the
// blocked-on marker in the parking agent's comment.
const decisionAskedByBlockedOn = "the blocked-on marker"

// decisionForBlockedOwner is the popover of an issue blocked on an owner
// action (hivecommons/hive#26500): the step is a person's alone, so "Let
// hive decide" is not offered — a delegated decision would un-park the issue
// and send it to an agent that cannot take the step, exactly the loop
// quorum-companion#247 walked on 2026-12-21 (approved 14:25Z, blocked again
// 17:28Z). The person takes the step on GitHub; the dashboard's moves are to
// re-read GitHub once it is done, close the issue, or hold it.
func decisionForBlockedOwner(it StageTrackerItem, held bool) *StageTrackerDecision {
	d := &StageTrackerDecision{Since: it.StageSince, AskedBy: decisionAskedByBlockedOn, BlockerReason: "blocked-owner-action"}
	d.Question = "This issue " + strings.TrimSpace(it.BlockedOwnerReason) + ". Take that step on GitHub, then re-evaluate so the hive picks it up; close the issue if the work is not wanted."
	d.Blocker = "Only a person can take this step; the hive keeps the issue blocked until the blocker clears."
	if held {
		d.Blocker += " " + decisionHeldBlocker(it.Hold)
	}
	retry := decisionOption(decisionActionRetry, "Refresh from GitHub", true, "")
	retry.Consequence = "Re-reads GitHub; the blocked sweep lifts the label once the step is done"
	d.Options = []StageTrackerDecisionOption{
		retry,
		decisionOption(decisionActionCloseWontfix, "Close as won't fix", true, ""),
		decisionOption(decisionActionDelegate, "Let hive decide", false, decisionWhyPersonOnly),
		decisionHoldOption(held),
	}
	return d
}
