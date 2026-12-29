package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// One finished review, one chevron: what the row waits for changes the shield
// and the face, never the word. Each case is a row the owner saw read
// differently on 2026-12-29.
func TestAReviewThatPassedReadsPassed(t *testing.T) {
	const signOff = reviewVerdictRequiresHuman
	names := []string{"correctness", reviewPerspectiveSecurity, "intent-alignment", "style", "docs-currency"}
	row := func(state string, verdicts []string, change func(*StageTrackerItem)) StageTrackerItem {
		return rowPR(state, func(it *StageTrackerItem) {
			a := it.ReviewActivity
			a.PerspectivesDone, a.PerspectivesTotal, a.Perspectives = len(verdicts), len(names), nil
			for i, v := range verdicts {
				a.Perspectives = append(a.Perspectives, StageTrackerPerspective{Name: names[i], Verdict: v})
			}
			if change != nil {
				change(it)
			}
		})
	}
	all := []string{"approve", "approve", "approve", "approve", "approve"}
	security := []string{"approve", signOff, "approve", "approve", "approve"}
	parked := func(reason string) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) {
			it.Reason, it.NeedsHuman, it.Stage = reason, true, trackerNumberNeedsDecision
			it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		}
	}
	asked := func(it *StageTrackerItem) {
		it.NeedsHuman, it.HumanGate = true, &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
	}
	for name, tc := range map[string]struct {
		it     StageTrackerItem
		fact   string
		shield bool
		actor  string
	}{
		"a security sign-off is owed":            {row(reviewStateHumanDecision, security, asked), simpleFactPassed, true, actorYou},
		"every reviewer asks a person":           {row(reviewStateHumanDecision, []string{signOff, signOff, signOff, signOff, signOff}, asked), simpleFactPassed, true, actorYou},
		"parked on its author's permission":      {row(reviewStateApproved, all, parked("author-permission-missing")), simpleFactPassed, false, actorYou},
		"parked on a sensitive path":             {row(reviewStateApproved, all, parked("sensitive-path-decision")), simpleFactPassed, true, actorYou},
		"the last verdict is in, not folded yet": {row("adjudicating", security, func(it *StageTrackerItem) { it.Stage = 50 }), simpleFactPassed, true, actorViaAgent},
		"a reviewer wants changes":               {row("unverified", []string{"approve", "approve", "approve", "changes_requested", "approve"}, func(it *StageTrackerItem) { it.Stage = 50 }), "5/5", false, ""},
		"two reviewers have answered":            {row("reviewing", all[:2], func(it *StageTrackerItem) { it.Stage = 50 }), "2/5", false, actorViaAgent},
	} {
		eachRuleMode(t, name, tc.it, func(s StageTrackerSimple) string {
			switch {
			case s.Stage != simpleStageReview:
				return "want it at Review"
			case s.Fact != tc.fact:
				return "want the word " + tc.fact
			case s.Security != tc.shield:
				return "the shield is wrong"
			case tc.actor != "" && (s.Actor == nil || s.Actor.Kind != tc.actor):
				return "want the face of " + tc.actor
			}
			return ""
		})
	}
	// Answered: the shield goes, the word stays.
	answered := row(reviewStateHumanDecision, security, func(it *StageTrackerItem) { it.AdmittedBy = "operator-approval:ann" })
	s := StageTrackerSimple{Stage: simpleStageReview, Outcome: &StageTrackerOutcome{State: string(askpolicy.StateMoving)}}
	stageTrackerSettleReview(&s, answered)
	if s.Fact != simpleFactPassed || s.Security {
		t.Fatalf("answered: %+v", s)
	}
	// The rule's own stuck state is not a word about the review: the payload
	// keeps it, so it says what the chevron renders.
	stuck := StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactStuckHive,
		Outcome: &StageTrackerOutcome{State: string(askpolicy.StateStuck)}}
	stageTrackerSettleReview(&stuck, row(reviewStateHumanDecision, security, asked))
	if stuck.Fact != simpleFactStuckHive {
		t.Fatalf("stuck: %+v", stuck)
	}
}
