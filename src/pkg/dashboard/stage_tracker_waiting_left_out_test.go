package dashboard

import "testing"

// hivecommons/hive#27602: Danathar/sensi#814 (2026-12-27). A worker opened
// a draft, then parked the issue for a person. The issue took the draft's state
// and left "Waiting on you", though the question was for a person.
func loneParkedIssue(pr int) StageTrackerItem {
	return StageTrackerItem{Repo: "acme/api", Number: 814, Kind: "issue", Stage: trackerNumberIssueDecision,
		NeedsHuman: true, WaitingOnYou: true, WaitKind: waitKindNeedsDecision,
		HumanGate: &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}},
		DecisionNeeded: &StageTrackerDecision{Question: "Review the workflow edit, or make it yourself?",
			Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve direction", true, "")}},
		LinkedPRs: []StageTrackerLinkedPR{{Number: pr, DrawnUnder: 814}}}
}

func TestStageTrackerLoneParkedIssueAsksWhenItsDraftDoesNot(t *testing.T) {
	draft := consistencyPR(0, "passing", "not_requested")
	draft.Number, draft.NestedUnder, draft.Modifiers = 815, 814, []string{modDraft}
	resp := consistencyApply(loneParkedIssue(815), draft)
	issue := resp.Items[0]
	if !issue.Simple.NeedsDecision || !issue.WaitingOnYou {
		t.Fatalf("parked issue: needs_decision=%v waiting_on_you=%v, want true and true", issue.Simple.NeedsDecision, issue.WaitingOnYou)
	}
	if s := issue.Simple; s.PR != 0 || s.Stage != simpleStageActionable || s.Why != simpleWhyIssueParked || s.WhyFull != "Review the workflow edit, or make it yourself?" {
		t.Errorf("parked issue = %+v, want its own state and question", *s)
	}
	if w := resp.WaitingOnHuman; w.Count != 1 || w.Items[0].Number != 814 {
		t.Errorf("your turn = %+v, want #814 alone", w)
	}
	consistencyInvariants(t, "parked issue with a draft", issue)
}

// When the pull request asks too, there is one row and one question: its own.
func TestStageTrackerLoneParkedIssueShowsItsPullRequestsQuestion(t *testing.T) {
	ask := consistencyPR(85, "passing", "human_decision")
	ask.Number, ask.NestedUnder, ask.HumanGate = 815, 814, &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
	resp := consistencyApply(loneParkedIssue(815), ask)
	if s := resp.Items[0].Simple; s.PR != 815 || !s.NeedsDecision || s.Stage != simpleStageReview {
		t.Fatalf("parked issue = %+v, want the question of pull request 815", *s)
	}
}

// Danathar/exult#625 (2026-12-26): the adjudicator handed the pull request to a
// person, then an optional check turned red and moved it to 070.
func handedOffPR() StageTrackerItem {
	it := consistencyPR(trackerNumberFixing, "passing", reviewStateApproved)
	it.Reason, it.NeedsHuman = "check-failing:ci-ios", true
	it.CodeActivity = consistencyActivity(codeStateUnassigned)
	it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
	it.Ownership = &Ownership{YourTurn: true, ReasonCode: OwnershipReasonAdjudicatorHandedOff, Reason: adjudicatorHandoffReason}
	return it
}

func TestStageTrackerHandedOffPRAtFixingAsksAPerson(t *testing.T) {
	resp := consistencyApply(handedOffPR())
	pr := resp.Items[0]
	if !pr.Simple.NeedsDecision || !pr.WaitingOnYou {
		t.Fatalf("handed-off pull request: needs_decision=%v waiting_on_you=%v, want true and true", pr.Simple.NeedsDecision, pr.WaitingOnYou)
	}
	if s := pr.Simple; s.Stage != simpleStageReview || s.Why != simpleWhyCut(adjudicatorHandoffReason) || s.WhyFull != adjudicatorHandoffReason {
		t.Errorf("handed-off pull request = %+v, want Review with the hand-off reason", *s)
	}
	if w := resp.WaitingOnHuman; w.Count != 1 || w.Items[0].Number != 7 {
		t.Errorf("your turn = %+v, want #7 alone", w)
	}
	consistencyInvariants(t, "handed-off pull request", pr)
}

// A worker on the head, or any other reason code, keeps the fix with a worker.
func TestStageTrackerFixingPRWithoutAHandOffStaysAWorkers(t *testing.T) {
	worked := handedOffPR()
	worked.LiveHolder = &StageTrackerLiveHolder{Login: "worker"}
	other := handedOffPR()
	other.Ownership = &Ownership{YourTurn: true, ReasonCode: "verified_done"}
	for name, it := range map[string]StageTrackerItem{"a worker has it": worked, "another reason": other} {
		resp := consistencyApply(it)
		if s := resp.Items[0].Simple; s.NeedsDecision || s.Stage != simpleStagePR || s.Fact != simpleFactFixOwed {
			t.Errorf("%s: %+v, want PR in progress with a fix owed", name, *s)
		}
	}
}
