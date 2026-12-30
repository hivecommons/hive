package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#28309: held by nothing but the hive's own ready-for-review
// label, the row read "On hold" with nothing to press.
func TestAGateLabelAsksInsteadOfHolding(t *testing.T) {
	row := func(review string, labels ...string) StageTrackerItem {
		return rowPR(review, func(it *StageTrackerItem) {
			it.Labels, it.Modifiers, it.Reason = labels, []string{modHold, modNeedsDecision}, "label:hold"
			it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonHold}, Actions: []string{decisionActionRelease}}
			if review == reviewStateHumanDecision {
				it.HumanGate.Reasons = []string{gateReasonReview, gateReasonHold}
				it.DecisionNeeded = &StageTrackerDecision{Question: "Is the lower floor accepted?", Options: []StageTrackerDecisionOption{{Action: decisionActionApprove, Enabled: true}}}
			}
		})
	}
	eachRuleMode(t, "the review asks a person", row(reviewStateHumanDecision, "ready-for-review"), func(s StageTrackerSimple) string {
		if !s.NeedsDecision || s.Marker != "" || s.Approve == "" && s.NoDelegate {
			return "want its question with a button"
		}
		return ""
	})
	for label, says := range map[string]string{"ready-for-review": gateAskReview, "decision-needed": gateAskQuestion} {
		eachRuleMode(t, "approved, "+label, row(reviewStateApproved, label), func(s StageTrackerSimple) string {
			if !s.NeedsDecision || s.Marker != "" || s.Answer != says || len(s.Actions) != 1 || s.Actions[0].ID != decisionActionRelease {
				return "want what it waits for and a Release button"
			}
			return ""
		})
	}
	eachRuleMode(t, "a person's hold beside it", row(reviewStateApproved, "ready-for-review", "hold"), func(s StageTrackerSimple) string {
		if s.NeedsDecision || s.Marker != simpleMarkerHold {
			return "a person's hold is left alone"
		}
		return ""
	})
}

// ready-for-review stops the merge, not the work a review asks for; the other
// gate and a person's hold stop both.
func TestReadyForReviewDoesNotKeepWorkersOff(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	for label, want := range map[string]bool{"ready-for-review": true, "decision-needed": false, "hold": false} {
		it := findingPR()
		it.Labels, it.Modifiers, it.OnHold = []string{label}, append(it.Modifiers, modHold), true
		if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); v.admitted != want {
			t.Errorf("%s: verdict = %+v, want offered = %v", label, v, want)
		}
	}
}

// A `/hive hold` comment is on the row's history with who and why.
func TestHoldCommandIsOnTheHistory(t *testing.T) {
	s := &Server{operatorActionStore: newOperatorActionStore("")}
	s.RecordHeldByCommand("acme/api", 7, "ann", "the counts are read first")
	entries, _ := stageTrackerActionHistory(7, delegatedecision.KindIssue, map[int][]OperatorAction{7: s.operatorActions().List("acme/api", 7)}, "h1")
	if len(entries) != 1 || entries[0].Action != "Put on hold" || entries[0].By != "ann" || !strings.Contains(entries[0].Note, "counts are read") || time.Since(entries[0].At) > time.Minute {
		t.Fatalf("history = %+v (stage %d)", entries, stagelabels.Fixing.Number())
	}
}
