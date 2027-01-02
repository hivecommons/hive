package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// A `blocked` issue whose blocked-on marker says kind=owner-action
// (hivecommons/hive#26500) is a step only a person can take: a permission to
// grant, an account to set up, work that lives in another repository. The
// enumeration records it as the filtered reason "blocked owner-action:
// <reason>" (github.blockedOwnerFilterReason) and the tracker row reads
// "Needs human" with that reason as its caption line
// (stage_tracker_blocked_owner.go). The your-turn decision had no rule for
// it, so the row fell through to "not your turn" while the decision ladder
// still answered it: the row read "Open · blocked" with no control and never
// reached the Your turn list, although the owner is exactly who it waits on
// (#19025 asked for these to read as Needs human).

// OwnershipReasonBlockedOwnerAction: a blocked issue whose blocker is a
// person's step. The owner's turn.
const OwnershipReasonBlockedOwnerAction = "blocked_owner_action"

func init() {
	ownershipReasonVerbs[OwnershipReasonBlockedOwnerAction] = OwnershipVerbReview
}

// blockedOwnerActionOwnership is the your-turn rule for an owner-action
// block: the row carries the `blocked` label and the enumeration's
// owner-action filtered reason. It reports false for every other blocked
// shape — a block on an open PR or issue is someone else's move, and an
// unexplained block keeps blockedIssueOwnership's stale rule
// (ownership_gates.go).
func blockedOwnerActionOwnership(in issueOwnershipInput) (Ownership, bool) {
	if !labelSet(in.labels)[blockedWorkflowLabel] {
		return Ownership{}, false
	}
	reason, ok := github.ParseBlockedOwnerReason(in.bucketReason)
	if !ok {
		return Ownership{}, false
	}
	return yourTurn(OwnershipReasonBlockedOwnerAction, stageTrackerBlockedOwnerLine(reason)), true
}

// heldWaitOwnership is the your-turn rule for a held issue whose hold is the
// hive's record of a wait a blocked report named (hivecommons/hive#29179):
// the blocked sweep moved the block onto the hold label with what it waits
// on. An owner's action is the owner's turn, with the exact action; a date or
// an outside event is nobody's turn, and the hive looks again on its date.
// It reports false for every other hold.
func heldWaitOwnership(in issueOwnershipInput) (Ownership, bool) {
	switch in.holdWaitKind {
	case github.BlockedKindOwnerAction:
		return yourTurn(OwnershipReasonBlockedOwnerAction, stageTrackerBlockedOwnerLine(in.holdWaitReason)), true
	case github.BlockedKindOutsideEvent:
		return waitingElsewhereFor(heldWaitLine("an outside event", in.holdWaitReason, in.holdWaitRecheck)), true
	case github.BlockedWaitKindDate:
		return waitingElsewhereFor(heldWaitLine("a date", in.holdWaitReason, in.holdWaitRecheck)), true
	}
	return Ownership{}, false
}

// heldWaitLine words what a held wait rests on: the kind of wait, its reason
// when the report gave one, and when the hive looks again.
func heldWaitLine(kind, reason string, recheck time.Time) string {
	line := "On hold, waiting on " + kind
	if r := strings.TrimSpace(reason); r != "" {
		line += ": " + r
	}
	if !recheck.IsZero() {
		line += " (the hive looks again on " + recheck.UTC().Format("Jan 2, 2006") + ")"
	}
	return line
}
