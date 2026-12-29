package stageengine

import (
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/stagelabels"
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
// still derives the decision stage for them without one_rule enforce, are
// listed here so the number is seen and can only go down. Under enforce each
// must be lifted to a fix or progress stage (oneRuleLiftedParkStage).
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
		o := stageObservation{Lane: stageLaneSelf, Reason: reason, HeadSHA: "abc1234", OneRuleEnforced: true}
		if v := ClassifyStage(o); v.Stage == stagelabels.NeedsDecision {
			t.Errorf("%q still derives the decision stage under one_rule enforce", reason)
		}
	}
}
