package delegatedecision

import (
	"slices"
	"strings"
)

// What the hive may do without asking.
//
// Before the hive asks a person about a pull request it works out the plan it
// would make if that person pressed "Let hive decide" (Run). AutoAction says
// whether that plan is one the hive may carry out by itself, so that it does
// not ask for a step only it was going to take anyway.
//
// The list is closed and every entry can be undone and approves nothing:
//
//   - ask the author or a worker to rebase onto the base (AutoActionRebase);
//   - ask the author or a worker to make CI green (AutoActionCIGreen);
//   - hand the hive's own pull request, or one it adopted in place, back to
//     its fix lane with the rest of its fix list (AutoActionFixLane).
//
// The fourth step the rule knows, re-running CI that ended without a verdict,
// is not a plan of this package: the stage pass takes it
// (pkg/github/ci_head_rerun.go).
//
// Never on the list: an approval, a merge, a close, an adoption, a label
// change, a recommendation that keeps the park, anything the plan marks as a
// person's (RuleHumanOnly, owner-only, a sentinel or security finding, a
// reviewer's requires_human or open question), and anything on a pull request
// a person holds (AutoActionHeld).

// AutoActionKind names one step of the closed list.
type AutoActionKind string

// The steps the hive may take on a pull request without asking a person.
const (
	AutoActionRebase  AutoActionKind = "rebase"
	AutoActionCIGreen AutoActionKind = "ci-green"
	AutoActionFixLane AutoActionKind = "fix-lane"
)

// AutoActionKinds is the closed list, in a fixed order.
var AutoActionKinds = []AutoActionKind{AutoActionRebase, AutoActionCIGreen, AutoActionFixLane}

// autoActionRules are the rules whose direction only hands a fix list to the
// author, a worker or the hive's fixer.
var autoActionRules = []string{ruleFixThenMerge, RuleReturnToAuthor, RuleReturnToContributor, RuleAdoptedFixer}

// Labels a person puts on a pull request to keep everybody off it, beside
// LabelHold and LabelDecisionNeeded.
const (
	labelNeedsHuman       = "needs-human"
	labelHumanOnly        = "human-only"
	labelDoNotMergePrefix = "do-not-merge"
	// labelNeedsDecisionSuffix ends the stage labels that park an item for a
	// person's decision (LabelNeedsDecision, LabelIssueNeedsDecision).
	labelNeedsDecisionSuffix = "-needs-decision"
)

// AutoActionHeld reports a pull request a person holds or was already asked
// about: hold, decision-needed, needs-human, needs-owner, human-only, a
// needs-decision stage label, or any do-not-merge label. The hive takes no step by itself on such a pull request.
func AutoActionHeld(labels []string) bool {
	for _, l := range labels {
		l = strings.ToLower(strings.TrimSpace(l))
		switch l {
		case LabelHold, LabelDecisionNeeded, labelNeedsHuman, LabelNeedsOwner, labelHumanOnly:
			return true
		}
		// A needs-decision stage label is a park for a person too, and
		// recording a direction would take it off.
		if strings.HasPrefix(l, labelDoNotMergePrefix) || strings.HasSuffix(l, labelNeedsDecisionSuffix) {
			return true
		}
	}
	return false
}

// AutoAction reports whether d, the plan Run made for in, is a step of the
// closed list, and which. Anything else is false: the hive asks, as before.
func AutoAction(in Input, d Decision) (AutoActionKind, bool) {
	if in.Kind != KindPR || d.Verdict != VerdictDirection || d.KeepsPark || len(d.Refusals) > 0 || len(d.Actions) == 0 {
		return "", false
	}
	for _, a := range d.Actions {
		if a.Kind != ActionCommentDecision {
			return "", false
		}
	}
	if !slices.Contains(autoActionRules, d.Rule) || AutoActionHeld(in.Labels) {
		return "", false
	}
	if personsPart(in) {
		return "", false
	}
	// The hive's own branch: its fix lane takes the whole fix list. Somebody
	// else's is only ever asked for a rebase or a green CI.
	hiveOwned := (d.Rule == ruleFixThenMerge && in.HiveAuthored) || d.Rule == RuleAdoptedFixer
	other := in.DCOMissing || in.changeRequestOwed() != ""
	switch {
	case other && hiveOwned:
		return AutoActionFixLane, true
	case other:
		return "", false
	case in.CIRedOwed():
		return AutoActionCIGreen, true
	case in.Conflicting:
		return AutoActionRebase, true
	}
	return "", false
}

// personsPart reports a pull request part of which is a person's, whatever
// step a plan carries beside it.
func personsPart(in Input) bool {
	return in.SentinelAlert || strings.TrimSpace(in.HumanOnly) != "" || in.SecurityRequiresPerson || in.SecurityFinding ||
		in.ReviewerRequiresHuman || in.HeadNeedsPerson() || in.Irreversible || in.RepoPaused || strings.TrimSpace(in.Question) != ""
}

// OwnStep reports whether d, the plan Run made for in, only sends the item back
// to be worked on, or takes a pull request over in the hive's own copy. The
// hive then carries it out where "Let hive decide" would be all its owner could
// press (hivecommons/hive#28269). A plan that approves, merges, closes, lifts a
// label or leaves the step to a person is not one.
func OwnStep(in Input, d Decision) bool {
	if d.Verdict != VerdictDirection && d.Verdict != VerdictAdoptSupersede || d.KeepsPark || len(d.Refusals) > 0 || len(d.Actions) == 0 || personsPart(in) {
		return false
	}
	return !slices.ContainsFunc(d.Actions, func(a Action) bool { return a.Kind != ActionCommentDecision && a.Kind != ActionAdoptSupersede })
}
