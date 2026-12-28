package dashboard

import (
	"testing"
	"time"
)

// A pull request the adjudicator still has is nobody's to answer yet: the
// Simple row, waiting_on_you and Your turn say what the row's own ownership
// says. Every other row that is not "your turn" keeps asking.
func TestStageTrackerAdjudicatorWaitAsksNobody(t *testing.T) {
	escalated := time.Date(2026, 12, 26, 19, 49, 0, 0, time.UTC)
	wait := waitingElsewhereFor(adjudicatorWaitReason(escalated))
	untimed := waitingElsewhereFor(adjudicatorWaitReason(time.Time{}))
	named := waitingElsewhereFor(reviewDeciderWaitReason("sam", escalated, escalated))
	other := waitingElsewhere()
	elapsed := yourTurn(OwnershipReasonAdjudicatorWaitElapsed, "Escalated over 4 hours ago")
	parked := func(number int, review string, o *Ownership, finding string) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "unknown", review)
		it.Number, it.Ownership, it.workerFinding = number, o, finding
		it.Reason, it.WaitingOnYou, it.WaitKind = "label:needs-human", true, waitKindNeedsDecision
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		it.DecisionNeeded = &StageTrackerDecision{Question: "A person must decide", Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, "")}}
		return it
	}
	for i, tc := range []struct {
		name      string
		review    string
		ownership *Ownership
		finding   string
		asks      bool
		fact      string
	}{
		{name: "the adjudicator has it", review: reviewStateApproved, ownership: &wait, fact: simpleFactPassed},
		{name: "the adjudicator has it, escalation time unknown", review: reviewStateApproved, ownership: &untimed, fact: simpleFactPassed},
		{name: "the adjudicator has it before a verdict", review: "unverified", ownership: &wait},
		{name: "the adjudicator's time is up", review: reviewStateApproved, ownership: &elapsed, asks: true, fact: simpleFactPassed},
		{name: "no ownership recorded", review: reviewStateApproved, asks: true, fact: simpleFactPassed},
		{name: "a named person has the question", review: reviewStateApproved, ownership: &named, asks: true, fact: simpleFactPassed},
		{name: "another wait elsewhere", review: reviewStateApproved, ownership: &other, asks: true, fact: simpleFactPassed},
		{name: "a worker's finding is a person's", review: reviewStateApproved, ownership: &wait, finding: "Nothing to change here. Close it?", asks: true, fact: simpleFactPassed},
	} {
		number := 100 + i
		issue := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 40, Mirrored: true, LinkedPRs: []StageTrackerLinkedPR{{Number: number, Stage: trackerNumberNeedsDecision}}}
		resp := consistencyApply(parked(number, tc.review, tc.ownership, tc.finding), issue)
		pr, rider := resp.Items[0], resp.Items[1]
		listed := 0
		for _, w := range resp.WaitingOnHuman.Items {
			if w.Number == number {
				listed++
			}
		}
		if pr.Simple.NeedsDecision != tc.asks || rider.Simple.NeedsDecision != tc.asks || pr.WaitingOnYou != tc.asks || (listed == 1) != tc.asks {
			t.Errorf("%s: needs_decision=%v on its issue=%v waiting_on_you=%v listed=%d, want all %v", tc.name, pr.Simple.NeedsDecision, rider.Simple.NeedsDecision, pr.WaitingOnYou, listed, tc.asks)
			continue
		}
		if pr.Simple.Stage != simpleStageReview || pr.Simple.Fact != tc.fact {
			t.Errorf("%s: stage %q fact %q, want %q %q", tc.name, pr.Simple.Stage, pr.Simple.Fact, simpleStageReview, tc.fact)
		}
		if !tc.asks && (pr.Simple.Why != tc.ownership.Reason || pr.Simple.Approve != "" || pr.Simple.Marker != "") {
			t.Errorf("%s: why %q approve %q marker %q, want the ownership's reason and nothing to press", tc.name, pr.Simple.Why, pr.Simple.Approve, pr.Simple.Marker)
		}
	}
	question := parked(200, reviewStateHumanDecision, &wait, "")
	question.ReviewActivity.Blocker = "Is this route wanted?"
	if s := consistencyApply(question).Items[0].Simple; !s.NeedsDecision || s.wholeWhy() != "Is this route wanted?" {
		t.Errorf("the review's own question: needs_decision=%v why %q, want it asked", s.NeedsDecision, s.wholeWhy())
	}
	mixed := parked(201, reviewStateHumanDecision, &wait, "")
	mixed.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: "correctness", Verdict: reviewStateChangesRequested}}
	if s := consistencyApply(mixed).Items[0].Simple; s.NeedsDecision || s.Fact != "" {
		t.Errorf("the adjudicator has a verdict that also asks for changes: needs_decision=%v fact %q, want nobody asked and no fact", s.NeedsDecision, s.Fact)
	}
}
