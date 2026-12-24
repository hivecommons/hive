package dashboard

import (
	"slices"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// stageTrackerApplyRecordedDecision is the board's one rule for an issue a
// person already decided: while the decision stands and nothing newer raised
// the question again, the row does not ask. It reports whether it applied.
//
// The stage record is the evidence, not the row's labels and ownership: both
// come from the last enumeration, which can be many minutes older than the
// decision, so a row whose park had just been lifted read "Needs decision"
// until the next one. The record knows at once. Its direction is spent by a
// pull request opened, or a verdict recorded, after the decision
// (Record.StandingDirectionAt), and a park, a hold or a block that came later
// moves its stage off 010. Pull requests opened after the decision that churn
// again are read here, as the offer ladder does (IssueChurn.Since).
func (s *Server) stageTrackerApplyRecordedDecision(it *StageTrackerItem, rec stagelabels.Record, hasRec bool, repoFull string) bool {
	at := rec.StandingDirectionAt()
	actionable := stagelabels.Actionable
	if !hasRec || at.IsZero() || rec.Stage != actionable || it.Kind != "issue" || it.Stage != actionable.Number() ||
		stageTrackerOnHold(*it) || it.BlockedOwnerReason != "" {
		return false
	}
	if s != nil && s.deps != nil && s.deps.IssueChurn != nil {
		if churn, ok := s.deps.IssueChurn(repoFull, it.Number); ok {
			churn = churn.Since(at)
			if s.simpleWorkflow() {
				churn = churn.WithoutPartialMerges(it.Labels)
			}
			if churn.NeedsHumanTriage() {
				return false
			}
		}
	}
	it.Modifiers = slices.DeleteFunc(slices.Clone(it.Modifiers), func(m string) bool { return m == modNeedsDecision || m == modNeedsHuman })
	it.likelyDone, it.decisionRecorded = false, true
	it.Caption, it.Actor = stageTrackerOwnerDirectionCaption, "scanner"
	if it.Ownership != nil && it.Ownership.YourTurn {
		answered := notYourTurn()
		it.Ownership = &answered
		it.Finisher, it.FinisherVerb, it.FinisherReason = stageTrackerFinisher(it.Ownership)
	}
	return true
}

// The lit column's words on an issue a person just acted on, so the row
// changes with the click whatever came of it.
const (
	simpleFactReleased     = "released to agents"
	simpleFactStillHeld    = "decided, still held: " // followed by what holds it
	simpleFactDeciding     = "hive is deciding"
	simpleFactNotApplied   = "decision not applied"
	simpleFactOwnerDecides = "owner must decide"
	simpleFactOwnerChooses = "owner must choose an option"
)

// stageTrackerDecisionFact is what came of the newest decision on an issue
// row, and the longer reason when the row still waits; "" for a row nobody
// acted on.
func stageTrackerDecisionFact(it StageTrackerItem, needsDecision bool) (fact, why string) {
	if it.Kind != "issue" {
		return "", ""
	}
	if it.decisionRecorded && !needsDecision {
		if w := it.Withheld; w != nil {
			return simpleFactStillHeld + w.Short, w.Detail
		}
		return simpleFactReleased, ""
	}
	a := it.LastOperatorAction
	if !needsDecision || a == nil || (a.Action != operatorActionLetHiveDecide && a.Action != operatorActionApprove) {
		return "", ""
	}
	switch a.Outcome {
	case operatorActionOutcomePending:
		return simpleFactDeciding, ""
	case operatorActionOutcomeFailed, operatorActionOutcomeNoEffect, operatorActionOutcomeBlocked:
		return simpleFactNotApplied, a.Detail
	}
	switch delegatedecision.Verdict(a.Verdict) {
	case delegatedecision.VerdictRefused, delegatedecision.VerdictRecommendOnly, delegatedecision.VerdictOwnerOnly:
		if a.Rule == delegatedecision.RuleCompetingOptions {
			return simpleFactOwnerChooses, delegatedecision.RulePlain(a.Rule)
		}
		return simpleFactOwnerDecides, delegatedecision.RulePlain(a.Rule)
	}
	return "", ""
}
