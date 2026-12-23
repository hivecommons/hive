package main

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/review"
)

// hivecommons/hive#26253: the fixerHeld lookup the eval cycle hands the
// planner (dashboard Server.ReviewFixerHeld) is the one-fixer rule's read.
// A PR it names gets no fix kick and an exclusion naming the holder; the
// same cycle with nobody holding the PR plans the fix as before.
func TestPlanReviewDispatchYieldsToHeldPR(t *testing.T) {
	redirectReviewPaths(t)
	if err := review.WriteArtifact("", review.Artifact{Items: []review.Aggregate{{
		Repo: "hivecommons/hive", Number: 4321, HeadSHA: reviewTestSHA, Verdict: review.VerdictChangesRequested,
	}}}); err != nil {
		t.Fatal(err)
	}
	cfg, mgr := fallbackTestFleet()
	mgr.statuses["scanner"].KicksUndeliverable = 0
	held := func(repo string, number int) (string, bool) {
		if repo != "hivecommons/hive" || number != 4321 {
			t.Fatalf("fixerHeld asked for %s#%d, want hivecommons/hive#4321", repo, number)
		}
		return "alice#farm-w1", true
	}
	plan := planReviewDispatchWith(context.Background(), cfg, actionableWithPR("hive-bot[bot]"), mgr, nil, nil, held, discardLogger())
	if len(plan.FixKicks) != 0 {
		t.Fatalf("fix kicks = %+v, want none for a held PR", plan.FixKicks)
	}
	if len(plan.FixExclusions) != 1 ||
		plan.FixExclusions[0].Reason != review.FixDispatchExcludedHeldByWorker ||
		plan.FixExclusions[0].HeldBy != "alice#farm-w1" {
		t.Fatalf("exclusions = %+v, want the held-by-worker one naming the holder", plan.FixExclusions)
	}

	free := planReviewDispatchWith(context.Background(), cfg, actionableWithPR("hive-bot[bot]"), mgr, nil, nil, nil, discardLogger())
	if len(free.FixKicks) != 1 || free.FixKicks[0].Agent != "scanner" {
		t.Fatalf("fix kicks with no holder = %+v, want one for scanner", free.FixKicks)
	}
}
