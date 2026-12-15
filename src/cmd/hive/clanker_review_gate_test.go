package main

import "testing"

// Tests that review dispatch skips a PR the clanker-requested close policy is
// still deciding on (hivecommons/hive#23935). The predicate is swapped, the
// way the other review planner seams are in tests.

func TestPlanReviewDispatch_SkipsClankerHeldPR(t *testing.T) {
	redirectReviewPaths(t)
	old := reviewClankerBlocked
	t.Cleanup(func() { reviewClankerBlocked = old })
	reviewClankerBlocked = func(repo string, number int, _ []string) bool {
		return repo == "hivecommons/hive" && number == 4321
	}
	plan := planReviewDispatch(reviewSwarmConfig(), actionableWithPR("stranger"), nil, nil, restoreTestLogger())
	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("dispatched %d reviews for a clanker-held PR, want 0", len(plan.ReviewKicks))
	}
}

func TestPlanReviewDispatch_ReleasesNonHeldPR(t *testing.T) {
	redirectReviewPaths(t)
	old := reviewClankerBlocked
	t.Cleanup(func() { reviewClankerBlocked = old })
	reviewClankerBlocked = func(string, int, []string) bool { return false }
	plan := planReviewDispatch(reviewSwarmConfig(), actionableWithPR("stranger"), nil, nil, restoreTestLogger())
	if len(plan.ReviewKicks) != 1 {
		t.Fatalf("dispatched %d reviews for a released PR, want 1", len(plan.ReviewKicks))
	}
}
