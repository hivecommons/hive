package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// reparkedAfterApproval is an issue a person approved, a worker then took,
// and the worker parked again with a new question: stage 045 began after the
// approval, and no claim is live.
func reparkedAfterApproval(approvedAgo, parkedAgo time.Duration) StageTrackerItem {
	it := nextStepIssue(func(it *StageTrackerItem) {
		it.Stage, it.StageSince = stagelabels.IssueNeedsDecision.Number(), nextStepAgo(parkedAgo)
		it.Labels = []string{stagelabels.IssueNeedsDecision.Label(), "approved-direction"}
		it.Reason = "parked on a person: " + stagelabels.IssueNeedsDecision.Label()
	})
	it.LastOperatorAction = &StageTrackerOperatorAction{Action: operatorActionApprove, Outcome: operatorActionOutcomeApplied, At: time.Now().Add(-approvedAgo)}
	return it
}

// An approval a worker answered with a new question does not keep the row at
// "Actionable, approved": the dispatcher offers a parked issue to nobody, so
// the row asks again. The new park is not the approval failing, so it is not
// counted as one.
func TestApprovalOutrunByANewParkAsksAgain(t *testing.T) {
	resp := consistencyApply(reparkedAfterApproval(31*time.Minute, 17*time.Minute))
	if s := resp.Items[0].Simple; !s.NeedsDecision || s.Fact == "approved" {
		t.Fatalf("simple = %+v, want the row to ask again", s)
	}
	if n := resp.Consistency.ByRule[conflictRuleApprovedStillParked]; n != 0 {
		t.Fatalf("by_rule[%s] = %d, want 0", conflictRuleApprovedStillParked, n)
	}
}

// An approval that left the park it answered in place stops reading
// "Actionable, approved" after nextStepApprovalSettle: the row asks again and
// the count names it.
func TestApprovalThatLeftTheParkAsksAgainAndIsCounted(t *testing.T) {
	resp := consistencyApply(reparkedAfterApproval(2*nextStepApprovalSettle, 3*time.Hour))
	if s := resp.Items[0].Simple; !s.NeedsDecision || s.Fact == "approved" {
		t.Fatalf("simple = %+v, want the row to ask again", s)
	}
	if n := resp.Consistency.ByRule[conflictRuleApprovedStillParked]; n != 1 {
		t.Fatalf("by_rule[%s] = %d, want 1 (%v)", conflictRuleApprovedStillParked, n, resp.Consistency.ByRule)
	}
}

// The approval's own label writes land within nextStepActionSettle: until the
// build reads them, the row shows where the approval moved the issue.
func TestApprovalStillSettlingShowsTheMove(t *testing.T) {
	s := consistencyApply(reparkedAfterApproval(30*time.Second, 10*time.Minute)).Items[0].Simple
	if s.NeedsDecision || s.Stage != simpleStageActionable || s.Fact != "approved" {
		t.Fatalf("simple = %+v, want Actionable, approved", s)
	}
}

func TestNextStepStageOutranAction(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		since *time.Time
		want  bool
	}{
		{"no stage time", nil, false},
		{"stage older than the action", nextStepAgo(2 * time.Hour), false},
		{"the action's own write", nextStepAgo(time.Hour - nextStepActionSettle/2), false},
		{"a later stage", nextStepAgo(30 * time.Minute), true},
	} {
		if got := nextStepStageOutranAction(StageTrackerItem{StageSince: tc.since}, at); got != tc.want {
			t.Errorf("%s: outran = %v, want %v", tc.name, got, tc.want)
		}
	}
}
