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
// on. An owner's action is the owner's turn, with the exact action; a date,
// an outside event or a missing file is nobody's turn, and the hive looks
// again on its date or lifts its hold once the file is linked. It reports
// false for every other hold.
func heldWaitOwnership(in issueOwnershipInput) (Ownership, bool) {
	switch in.holdWaitKind {
	case github.BlockedKindOwnerAction:
		return yourTurn(OwnershipReasonBlockedOwnerAction, stageTrackerBlockedOwnerLine(in.holdWaitReason)), true
	case github.BlockedKindOutsideEvent:
		return waitingElsewhereFor(heldWaitLine("an outside event", in.holdWaitReason, in.holdWaitRecheck)), true
	case github.BlockedKindArtifact:
		line := heldWaitLine("an attached file", in.holdWaitReason, time.Time{})
		if r := strings.TrimSpace(in.holdWaitReason); r != "" {
			line += " (the hive lifts the hold once a comment links it)"
		}
		return waitingElsewhereFor(line), true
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

// The hold-source ownership rules, moved out of ownership.go so that file
// stays under its .go-file-size-ratchet.txt baseline. They are the held
// row side of this file's theme: what a held row says its turn is, by the
// source requiring its hold.

// holdSourcesHide reports whether a hold with these sources belongs to a
// person (their own parking) or to the dashboard's pause: never your turn.
func holdSourcesHide(sources []string) bool {
	for _, source := range sources {
		if source == github.HoldSourcePerson || source == github.HoldSourceDashboardPause {
			return true
		}
	}
	return false
}

// holdSourcesOwnership maps a held pull request's hold sources to ownership
// ("Hold sources" in #11507). No sources reads as `unknown`: the detection
// lists `unknown` for a hold label nothing explains, so an empty list means
// they were lost on the way, never a policy with no name ("Held by Hive
// policy ()").
func holdSourcesOwnership(sources []string) Ownership {
	if holdSourcesHide(sources) {
		return notYourTurn()
	}
	unique := uniqueLowerLabels(sources)
	if len(unique) == 0 {
		unique = []string{github.HoldSourceUnknown}
	}
	if len(unique) == 1 {
		switch unique[0] {
		case github.HoldSourceLevelGate:
			out := yourTurn(OwnershipReasonLevelGateHold, "Held by the ACMM level gate — review it, then release the hold")
			out.Action = OwnershipActionReleaseHold
			return out
		case github.HoldSourceOutreach:
			return yourTurn(OwnershipReasonOutreachHold, "Held by the outreach lane for human review")
		}
	}
	for _, source := range unique {
		if source == github.HoldSourceUnknown {
			return yourTurn(OwnershipReasonHoldSourceUnknown, "Held, and the hold's source is unknown — review it")
		}
	}
	return yourTurn(OwnershipReasonPolicyHold, "Held by Hive policy ("+strings.Join(unique, ", ")+") for human review")
}
