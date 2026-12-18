package review

import (
	"testing"
	"time"
)

// hivecommons/hive#23273: an owner's `/hive decision <text>` that meant
// "keep it as it is" was recorded as changes requested; the fixer ran for it,
// pushed nothing, and the PR sat at 070 waiting for a head that never came.
// A delivered fix run for a decision that ends with the head unchanged hands
// the head back to the person: no re-kick on the same head, a hold the stage
// pass reads as DecisionNoChange, and a newer decision is planned again.
func TestPlanDispatchDecisionFixThatPushedNothingReturnsToOwner(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	opts := humanRequestOpts()
	opts.Now = t0
	pr := liveCasePR()
	req := liveCaseRequest()
	pr.HumanChangeRequest = &req

	first := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, opts)
	if len(first.FixKicks) != 1 {
		t.Fatalf("first fix kicks = %+v, want one for the decision", first.FixKicks)
	}
	state := ConfirmDelivered(first.State, first.FixKicks, first.FixKicks)
	if st := FixDispatchStatusFor(state, pr.Repo, pr.Number, pr.HeadSHA); !st.Active || st.DecisionNoChange() {
		t.Fatalf("while the fix runs: status = %+v, want active", st)
	}

	// The fix run's time is up and the head never moved.
	opts.Now = t0.Add(DefaultPendingFixTTL + time.Minute)
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, state, opts)
	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kicks after a run that pushed nothing = %+v, want none", plan.FixKicks)
	}
	st := FixDispatchStatusFor(plan.State, pr.Repo, pr.Number, pr.HeadSHA)
	if !st.DecisionNoChange() {
		t.Fatalf("status = %+v, want %q so the PR leaves the fixing stage", st, FixDispatchExcludedDecisionNoChange)
	}
	if FixDispatchExclusionText(st) == "" {
		t.Fatalf("no exclusion text for %+v", st)
	}

	// Later passes keep it with the person.
	opts.Now = t0.Add(5 * time.Hour)
	again := PlanDispatch([]PullRequest{pr}, Artifact{}, plan.State, opts)
	if len(again.FixKicks) != 0 {
		t.Fatalf("later fix kicks = %+v, want none", again.FixKicks)
	}
	if st := FixDispatchStatusFor(again.State, pr.Repo, pr.Number, pr.HeadSHA); !st.DecisionNoChange() {
		t.Fatalf("later status = %+v, want the hold kept", st)
	}

	// A newer decision on the same head is a new instruction: kicked again.
	newer := req
	newer.SourceID = 4300
	pr.HumanChangeRequest = &newer
	if next := PlanDispatch([]PullRequest{pr}, Artifact{}, again.State, opts); len(next.FixKicks) != 1 {
		t.Fatalf("newer decision fix kicks = %+v, want one", next.FixKicks)
	}
}

// A changes-requested review (not a decision) keeps the ordinary re-kick.
func TestPlanDispatchReviewFixThatPushedNothingIsRekicked(t *testing.T) {
	t0 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	opts := humanRequestOpts()
	opts.Now = t0
	pr := liveCasePR()
	req := liveCaseRequest()
	req.Source, req.SourceID = HumanChangeRequestSourceReview, 77
	pr.HumanChangeRequest = &req

	first := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, opts)
	state := ConfirmDelivered(first.State, first.FixKicks, first.FixKicks)
	opts.Now = t0.Add(DefaultPendingFixTTL + time.Minute)
	plan := PlanDispatch([]PullRequest{pr}, Artifact{}, state, opts)
	if len(plan.FixKicks) != 1 {
		t.Fatalf("review fix kicks = %+v, want the ordinary re-kick", plan.FixKicks)
	}
}
