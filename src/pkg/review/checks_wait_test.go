package review

import (
	"testing"
	"time"
)

// hivecommons/hive#27819: with the default setting the planner reviews green
// heads only, and a push during a review frees the reviewer for a green head.
func TestPlanDispatchReviewsOnlyGreenHeadsByDefault(t *testing.T) {
	opts := redCISkipOpts()
	opts.Now = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	opts.WithholdCIPendingSpare = true

	running, green, red := ciPendingPR(1, "sha-running"), dispatchPRNum(2, "sha-green"), redCIPR(3, "sha-red", "unit")
	running.MergeReady = true // the reported checks passed, a required one is still missing
	plan := PlanDispatch([]PullRequest{running, green, red}, Artifact{}, DispatchState{}, opts)
	if got := kickNumbers(plan); len(got) != 1 || got[0] != 2 {
		t.Fatalf("kicks = %v, want the green head 2 only", got)
	}
	if len(plan.SpareCIPendingHeld) != 1 || plan.SpareCIPendingHeld[0].Number != 1 {
		t.Fatalf("held = %+v, want the running head 1", plan.SpareCIPendingHeld)
	}
	if len(plan.Waiting) != 0 {
		t.Fatalf("waiting = %+v; a head that waits for its checks is not reviewer demand", plan.Waiting)
	}
}

func TestPlanDispatchPushMidReviewReleasesTheReviewer(t *testing.T) {
	opts := redCISkipOpts()
	opts.Now = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	opts.WithholdCIPendingSpare = true
	first := PlanDispatch([]PullRequest{dispatchPRNum(1, "sha-old")}, Artifact{}, DispatchState{}, opts)
	if len(first.ReviewKicks) == 0 {
		t.Fatal("the green head was not dispatched")
	}
	state := first.State
	if len(state.Pending) == 0 {
		t.Fatal("no pending review recorded for the dispatched head")
	}

	opts.Now = opts.Now.Add(time.Minute)
	next := PlanDispatch([]PullRequest{ciPendingPR(1, "sha-new"), dispatchPRNum(2, "sha-green")}, Artifact{}, state, opts)
	for _, p := range next.State.Pending {
		if p.HeadSHA == "sha-old" {
			t.Fatalf("the review of the replaced head still holds %s", p.Agent)
		}
	}
	for _, n := range kickNumbers(next) {
		if n == 1 {
			t.Fatal("the new head was dispatched while its checks run")
		}
	}
	if got := kickNumbers(next); len(got) == 0 {
		t.Fatal("the released reviewer did not take the waiting green head")
	}
}
