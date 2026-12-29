package dashboard

import (
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// An ask of the one rule is a whole ask (hivecommons/hive#27810).
//
// The rule asked the owner about hivecommons/hive#27832, an outside
// contributor's pull request that was ready to merge, and no earlier signal
// did: the row stood in "Merge queue" with the rule's sentence and nothing to
// press, in every mode. Such a row is now made to ask before anything else
// reads it, so its pill, its buttons, its menu, the issue it closes and the
// "your turn" counts all come from the same answer.

// stageTrackerDrawRuleAsk makes a resolved row ask when the rule asks and no
// earlier signal did. A row that cannot be answered yet is left alone: one
// that is held, being checked, or whose head is still being tested or reviewed
// (the decision endpoints refuse it), and one whose answer is on its way.
// Allowing a contributor's CI to run has a control of its own and is not
// drawn here.
func stageTrackerDrawRuleAsk(it StageTrackerItem, out *StageTrackerSimple, settings askpolicy.Settings) {
	if out.NeedsDecision || out.Marker != "" || out.Checking || out.Answer != "" || out.nextStep != nil || it.MidFlight != nil || stageTrackerDecisionTaken(it) {
		return
	}
	probe := *out
	it.Simple = &probe
	facts := stageTrackerAskFacts(it)
	o := settings.Resolve(facts, stageTrackerAskTried(it))
	if !o.Asks() || o.Ask.RunApproval {
		return
	}
	if it.Kind != "pr" && (o.Ask.Kind != askpolicy.AskIssueTriage || !stageTrackerWaitsOnTriage(&it)) {
		return
	}
	var reasons []string
	if it.HumanGate != nil {
		reasons = it.HumanGate.Reasons
	}
	out.NeedsDecision, out.Why, out.ruleAsk = true, o.Ask.Reason, o.Ask.Reason
	out.Approve = simpleApproveAction(it, reasons)
	if it.Kind != "pr" {
		return
	}
	out.Stage, out.Fact = simpleStageReview, ""
	if facts.CI == askpolicy.CIGreen && facts.ReviewFinished {
		out.Fact = simpleFactPassed
	}
	review := StageTrackerActivity{}
	if stageTrackerHumanGateOnHead(it.ReviewActivity, it.Head) {
		review = *it.ReviewActivity
	}
	stageTrackerReviewVocabulary(it, review, out)
	stageTrackerAskOnlyWhereAllowed(it, out)
}

// stageTrackerDecisionTaken reports a decision that is being carried out, or
// was, with nothing owed by a person since.
func stageTrackerDecisionTaken(it StageTrackerItem) bool {
	d := it.Decided
	return d != nil && !d.HumanMerges && (d.Effect == decidedEffectPending || d.Effect == decidedEffectDeferred || (d.Effect == decidedEffectLanded && !it.WaitingOnYou))
}

// stageTrackerOwnerApproved reports a pull request a person already approved
// at this head: a standing admission, their approving review, or an approval
// from the dashboard, one still being carried out included. A breaking change stays a person's own merge.
func stageTrackerOwnerApproved(it StageTrackerItem) bool {
	if it.Kind != "pr" || strings.TrimSpace(it.HumanMergeReason) == stageengineprstage.HumanMergeReasonBreakingChange {
		return false
	}
	by, via := stageTrackerHumanGateAnswerer(it)
	return stagelabels.AdmissionLogin(it.AdmittedBy) != "" || by != "" || via != "" || stageTrackerDecisionTaken(it)
}

// stageTrackerNoEarlyApproval takes "Approve and merge" off a pull request that
// asks before its review passed: "Let hive decide" and the menu answer it. The
// button stays where nothing else could be pressed.
func stageTrackerNoEarlyApproval(it StageTrackerItem, out *StageTrackerSimple) {
	if it.Kind == "pr" && out.NeedsDecision && out.Fact == simpleFactStuck && !out.NoDelegate {
		out.Approve = ""
	}
}
