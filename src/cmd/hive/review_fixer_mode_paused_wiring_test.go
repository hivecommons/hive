package main

import (
	"context"
	"testing"
)

// hivecommons/hive#26536: the mode-pause read the eval cycle hands the
// planner (governor.Governor.AgentPausedByMode) reaches fixer selection. The
// configured fixer here is paused in the current mode, so the fix is planned
// for the next candidate, scanner. Without the read the routing is unchanged.
func TestPlanReviewDispatchSkipsFixerPausedInCurrentMode(t *testing.T) {
	seedWorkflowsFixVerdict(t)
	lister := &fakeChangedFilesLister{files: []string{"docs/build.md"}, known: true}
	paused := func(agent string) bool { return agent == "guide" }
	plan := planReviewDispatchForCycle(context.Background(), workflowsFixConfig("guide"), workflowsFixActionable(), nil, nil, lister, nil, paused, restoreTestLogger())
	if len(plan.FixKicks) != 1 {
		t.Fatalf("mode-paused fixer: fix kicks = %d, want 1", len(plan.FixKicks))
	}
	if got := plan.FixKicks[0].Agent; got != "scanner" {
		t.Fatalf("mode-paused fixer: fix kick agent = %q, want %q", got, "scanner")
	}

	seedWorkflowsFixVerdict(t)
	lister = &fakeChangedFilesLister{files: []string{"docs/build.md"}, known: true}
	plan = planReviewDispatchWith(context.Background(), workflowsFixConfig("guide"), workflowsFixActionable(), nil, nil, lister, nil, restoreTestLogger())
	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Agent != "guide" {
		t.Fatalf("no mode-pause read: fix kicks = %d, want one for guide", len(plan.FixKicks))
	}
}
