package delegatedecision

import (
	"fmt"
	"strings"
)

// The answers "Let hive decide" gives on an issue that is Open, Actionable or
// Claimed and that nobody is moving. There are two: the hive moved it, or it
// cannot, and then one sentence says what the owner must do. The rule carries
// which wait was answered, so a row tells an answer that still stands from one
// a changed item has outrun.

// Rules of the decisions that moved an early-stage issue.
const (
	RuleBlockerResolved  = "blocker-resolved"
	RuleStaleClaim       = "stale-claim-released"
	RuleClaimAlreadyDone = "claim-already-done"
	RuleProposalAccepted = "open-proposal-accepted"
)

// ruleOwnerMustChoose prefixes the rule of a decision the hive cannot make;
// the kind of wait follows ("owner-must-choose-blocked").
const ruleOwnerMustChoose = "owner-must-choose-"

// CannotDecidePrefix opens every answer that hands the choice to the owner.
const CannotDecidePrefix = "the hive cannot decide this: "

// CannotDecideRule is the rule of a CannotDecide answer about kind.
func CannotDecideRule(kind string) string { return ruleOwnerMustChoose + kind }

// IsCannotDecide reports a rule CannotDecide wrote.
func IsCannotDecide(rule string) bool { return strings.HasPrefix(rule, ruleOwnerMustChoose) }

// IsEarlyStageRule reports a rule of this file.
func IsEarlyStageRule(rule string) bool {
	switch rule {
	case RuleBlockerResolved, RuleStaleClaim, RuleClaimAlreadyDone, RuleProposalAccepted:
		return true
	}
	return IsCannotDecide(rule)
}

// CannotDecide says what the owner must do about an issue the hive cannot
// move, in one sentence. It posts that sentence and changes nothing else.
func CannotDecide(kind, ask string) Decision {
	text := CannotDecidePrefix + strings.TrimSuffix(strings.TrimSpace(ask), ".")
	return Decision{Verdict: VerdictRecommendOnly, Rule: CannotDecideRule(kind), Text: text, Rationale: "nothing the hive may do moves it", KeepsPark: true,
		Actions: []Action{{Kind: ActionRecommendOnly, Text: text}}}
}

// MoveForward is a decision that moved the issue: text says what changed.
// Its comment is posted once actions ran.
func MoveForward(rule, text, rationale string, actions ...Action) Decision {
	return Decision{Verdict: VerdictApprove, Rule: rule, Text: text, Rationale: rationale,
		Actions: append(actions, Action{Kind: ActionRecommendOnly, Text: text})}
}

// CloseVerified closes an issue the hive already verified as done.
func CloseVerified(text, rationale string) Decision {
	return Decision{Verdict: VerdictClose, Rule: RuleClaimAlreadyDone, Text: text, Rationale: rationale,
		Actions: []Action{{Kind: ActionCloseCompleted, Text: text}}}
}

// earlyStageComment is the one comment such a decision posts. It carries no
// `/hive decision` line (nothing for the un-park sweep to act on) and no
// @mention.
func earlyStageComment(d Decision, hiveID, requester string) string {
	by := ""
	if r := strings.TrimPrefix(strings.TrimSpace(requester), "@"); r != "" {
		by = ", asked by " + r
	}
	return fmt.Sprintf("%s.\n\n_Let hive decide%s (rule `%s`)._\n%s", CapitalizeFirst(strings.TrimSuffix(d.Text, ".")), by, d.Rule, Marker(hiveID))
}
