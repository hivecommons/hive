package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// Every lane reason that derives a person's stage, or rides a stage as a held
// gate, must be a reason the one rule for asking a person knows
// (hivecommons/hive#27691): a new reason added here without a meaning in
// pkg/askpolicy would park a pull request on a person for something the rule
// never heard of.
func TestPersonStageReasonsAreKnownToTheOneRule(t *testing.T) {
	for reason := range stageNeedsHumanReasons {
		if !askpolicy.ReasonKnown(reason) {
			t.Errorf("stageNeedsHumanReasons has %q, which pkg/askpolicy does not know: add its meaning to reasonMeanings", reason)
		}
	}
	for reason := range stageHeldGateReasons {
		if !askpolicy.ReasonKnown(reason) {
			t.Errorf("stageHeldGateReasons has %q, which pkg/askpolicy does not know: add its meaning to reasonMeanings", reason)
		}
	}
}

// The reasons the rule says are the hive's own work, though the stage engine
// still derives the decision stage for them, are listed here so the number is
// seen and can only go down: the tracker row does not ask for them
// (stageTrackerApplyAskPolicy), and each is to move to a fix or progress
// stage in the engine.
func TestPersonStageReasonsTheOneRuleDoesNotPark(t *testing.T) {
	want := map[string]bool{
		"native-merge-queue-rejected-repeatedly": true,
	}
	got := map[string]bool{}
	for reason := range stageNeedsHumanReasons {
		if !askpolicy.ReasonParksPR(reason) {
			got[reason] = true
		}
	}
	for reason := range got {
		if !want[reason] {
			t.Errorf("%q derives a person's stage and the one rule does not park for it: classify it in pkg/askpolicy, or stop deriving the stage", reason)
		}
	}
	for reason := range want {
		if !got[reason] {
			t.Errorf("%q no longer derives a person's stage against the rule: remove it from this list", reason)
		}
	}
}

// Under enforce the engine stops deriving the decision stage for a reason
// the rule does not park for, and keeps it for every reason the rule does.
func TestStageParkReasonFollowsTheRuleWhenEnforced(t *testing.T) {
	defer SetOneRuleEnforced(OneRuleEnforced())
	const hiveOwn = "native-merge-queue-rejected-repeatedly"

	SetOneRuleEnforced(false)
	if !stageParkReason(hiveOwn) || !stageParkReason(contributorLaneReasonWorkflowPath) {
		t.Fatal("with the rule not enforced every listed reason derives the decision stage")
	}
	if stageParkReason("something nobody listed") {
		t.Fatal("a reason outside the list never derives the decision stage here")
	}

	SetOneRuleEnforced(true)
	if stageParkReason(hiveOwn) {
		t.Fatalf("%q is the hive's own work: under enforce it must not derive the decision stage", hiveOwn)
	}
	for reason := range stageNeedsHumanReasons {
		if reason == hiveOwn {
			continue
		}
		if !stageParkReason(reason) {
			t.Errorf("%q is a reason the rule parks for and lost its stage under enforce", reason)
		}
	}
}

// A pull request whose issue waits on a person is not parked itself once the
// rule is enforced: the ask is the issue's. One whose issue is on hold is
// held with it.
func TestLinkedIssueReasonFollowsTheRuleWhenEnforced(t *testing.T) {
	defer SetOneRuleEnforced(OneRuleEnforced())
	const hold, decision = "linked-issue:hold:#12:hold", "linked-issue:needs-decision:#12:needs-human"

	SetOneRuleEnforced(false)
	if !linkedIssueParks(hold) || !linkedIssueParks(decision) {
		t.Fatal("with the rule not enforced a linked issue's reason derives the decision stage as before")
	}
	SetOneRuleEnforced(true)
	if !linkedIssueParks(hold) {
		t.Fatal("an issue on hold holds its pull request")
	}
	if linkedIssueParks(decision) {
		t.Fatal("an issue that waits on a person asks on its own row: its pull request is not parked")
	}
	if !linkedIssueParks("a reason the rule never heard of") {
		t.Fatal("an unknown reason fails towards the stage it had")
	}
}
