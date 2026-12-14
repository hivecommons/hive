package main

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

func emptyDispatchPlan(p review.DispatchPlan) bool {
	return len(p.ReviewKicks) == 0 && len(p.FixKicks) == 0 && p.State.GeneratedAt.IsZero()
}

// planReviewDispatch is the review-swarm entry gate: without require_approval
// and a producer it must plan nothing at all. require_approval now implies
// fan_out (hivecommons/hive#22933), so the enforcing+no-producer combination
// can no longer occur: a hive that requires approval dispatches reviewers.
func TestPlanReviewDispatchRequiresBothToggles(t *testing.T) {
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Repo: "hive", Number: 1, Title: "feat: thing", Author: "hive-bee", HeadSHA: "aaa"},
	}}}
	off := []struct {
		name            string
		requireApproval bool
		fanOut          bool
	}{
		{"neither toggle", false, false},
		{"fan_out without require_approval", false, true},
	}
	for _, tc := range off {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Review: config.ReviewConfig{RequireApproval: tc.requireApproval, FanOut: tc.fanOut},
			}
			plan := planReviewDispatch(cfg, actionable, nil, nil, restoreTestLogger())
			if !emptyDispatchPlan(plan) {
				t.Errorf("plan = %+v, want empty (gate must hold with require_approval=%v fan_out=%v)",
					plan, tc.requireApproval, tc.fanOut)
			}
		})
	}
	// require_approval without an explicit fan_out is NOT review-off: the
	// enforcing gate needs a producer, so fan-out is implied and a reviewer is
	// dispatched for the green head.
	t.Run("require_approval without fan_out dispatches", func(t *testing.T) {
		cfg := reviewSwarmConfig()
		cfg.Review.FanOut = false
		if !cfg.Review.ReviewDispatchEnabled() {
			t.Fatal("require_approval did not imply fan-out")
		}
		plan := planReviewDispatch(cfg, actionable, nil, nil, restoreTestLogger())
		if len(plan.ReviewKicks) == 0 {
			t.Fatalf("plan = %+v, want a review kick for the new head", plan)
		}
	})
}

// A nil config or nil enumeration must yield an empty plan, never a panic —
// the eval cycle calls this before the first successful GitHub pass.
func TestPlanReviewDispatchNilInputs(t *testing.T) {
	if plan := planReviewDispatch(nil, &github.ActionableResult{}, nil, nil, restoreTestLogger()); !emptyDispatchPlan(plan) {
		t.Errorf("nil config produced a non-empty plan: %+v", plan)
	}
	cfg := &config.Config{Review: config.ReviewConfig{RequireApproval: true, FanOut: true}}
	if plan := planReviewDispatch(cfg, nil, nil, nil, restoreTestLogger()); !emptyDispatchPlan(plan) {
		t.Errorf("nil actionable produced a non-empty plan: %+v", plan)
	}
}
