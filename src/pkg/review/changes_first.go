package review

import (
	"maps"
	"slices"
)

// ChangesFirstReason is the reason a verdict carries when one perspective
// asked for changes while another wanted a person.
const ChangesFirstReason = "a reviewer asked for changes, so the question for a person waits until a new head has passed review (hivecommons/hive#28794)"

// changesFirst applies the owner's rule for a head whose review both asked for
// changes and wants a person: the changes are owed first, by the author or the
// hive's fixer, and nobody is asked to decide about a commit that is going to
// be replaced (hivecommons/hive#28794). The question is not dropped: the next
// head is reviewed by every perspective again, and PersonQuestionWaits keeps
// the self-merge hold the question placed until a review approves
// (BlocksSelfMerge).
//
// It leaves alone a head somebody rejected, and one whose fix cycle is spent:
// the hive has no further fix to ask for, so the person is asked. So does a
// question the operator escalated (SelfAuthoredDecisionPolicy=escalate,
// Aggregate.DecisionEscalated) or the reviewer marked high risk
// (Aggregate.DecisionRiskHigh): those are a person's by an explicit ruling,
// ahead of any change a sibling perspective wants.
//
// AggregateReports ends with it and Normalize starts with it, so a verdict
// recorded before the rule existed reads the same as a fresh one.
func changesFirst(a Aggregate) Aggregate {
	if a.Verdict != VerdictRequiresHuman || FixCycleCapReached(a) || a.DecisionEscalated || a.DecisionRiskHigh {
		return a
	}
	asked := false
	for _, v := range a.Perspectives {
		switch v {
		case VerdictReject:
			return a
		case VerdictChangesRequested:
			asked = true
		}
	}
	if !asked {
		return a
	}
	a.Verdict = VerdictChangesRequested
	a.FixCycle = true
	a.PersonQuestionWaits = true
	a.RequiresHuman = false
	a.DecisionRequested = false
	a.DecisionQuestion = ""
	a.Perspectives = maps.Clone(a.Perspectives)
	markRequiresHumanPerspectivesAsChangesRequested(&a)
	a.Reasons = append(slices.Clone(a.Reasons), ChangesFirstReason)
	sortReasons(a.Reasons)
	return a
}
