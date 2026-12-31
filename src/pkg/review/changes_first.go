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
// Every perspective's change request counts, whatever its findings are rated.
// On its own a request with only low findings on a pull request the hive did
// not write is notes and does not hold the head (NonBlockingChangeRequest).
// Beside a question for a person it does: the head stops either way, so it is
// changed before anybody is asked. A question the reviewer marked high risk, or
// one the operator escalates (SelfAuthoredDecisionPolicy=escalate), waits the
// same way and stays a person's once the new head has passed review.
//
// It leaves alone a head somebody rejected, and one whose fix cycle is spent:
// the hive has no further fix to ask for, so the person is asked.
//
// AggregateReports ends with it and Normalize starts with it, so a stored
// verdict reads the same as a fresh one. One stored before NotedChangeRequests
// existed gains its low-rated requests when its reports are next collected.
func changesFirst(a Aggregate) Aggregate {
	if a.Verdict != VerdictRequiresHuman || FixCycleCapReached(a) {
		return a
	}
	asked := len(a.NotedChangeRequests) > 0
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
	for _, p := range a.NotedChangeRequests {
		a.Perspectives[p] = VerdictChangesRequested
	}
	markRequiresHumanPerspectivesAsChangesRequested(&a)
	a.Reasons = append(slices.Clone(a.Reasons), ChangesFirstReason)
	sortReasons(a.Reasons)
	return a
}
