package review

import (
	"testing"
	"time"
)

// hivecommons/hive#22430 (option A): a trusted maintainer's `/hive decision
// approve` recorded for the head (PullRequest.HumanApproval) overrides the
// swarm's changes_requested / reject on that head. The planner kicks no fix
// for it and raises no human hold, and clears one an earlier pass raised. A
// new head drops the override: the swarm's verdict on it is planned as usual.
func TestPlanDispatchHumanApprovalOverridesBlockingVerdictOnHead(t *testing.T) {
	now := time.Date(2026, 12, 8, 19, 0, 0, 0, time.UTC)
	approval := liveCaseRequest()
	approval.Body, approval.Kind = "approve", HumanChangeRequestKindApprove
	blocking := func(v Verdict) Aggregate {
		agg := liveCaseAggregate()
		agg.Verdict, agg.RequiresHuman = v, false
		agg.Perspectives = map[Perspective]Verdict{PerspectiveCorrectness: v}
		return agg
	}
	for _, tc := range []struct {
		name    string
		verdict Verdict
	}{
		{name: "changes_requested", verdict: VerdictChangesRequested},
		{name: "reject", verdict: VerdictReject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := humanRequestOpts()
			opts.Now = now
			agg := blocking(tc.verdict)
			state := DispatchState{Human: []HumanReviewHold{{Repo: liveCaseRepo, Number: liveCaseNumber, HeadSHA: liveCaseHead, Reason: "review verdict " + string(tc.verdict)}}}

			// Control: without the approval the verdict is planned as before.
			plain := PlanDispatch([]PullRequest{liveCasePR()}, Artifact{Items: []Aggregate{agg}}, DispatchState{}, opts)
			if tc.verdict == VerdictChangesRequested && len(plain.FixKicks) != 1 {
				t.Fatalf("no approval: fix kicks = %+v, want one", plain.FixKicks)
			}
			if tc.verdict == VerdictReject && len(plain.State.Human) != 1 {
				t.Fatalf("no approval: human holds = %+v, want one", plain.State.Human)
			}

			pr := liveCasePR()
			a := approval
			pr.HumanApproval = &a
			plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{agg}}, state, opts)
			if len(plan.FixKicks) != 0 {
				t.Fatalf("approved head: fix kicks = %+v, want none", plan.FixKicks)
			}
			if len(plan.State.Human) != 0 {
				t.Fatalf("approved head: human holds = %+v, want none", plan.State.Human)
			}
			if len(plan.ReviewKicks) != 0 {
				t.Fatalf("approved head: review kicks = %+v, want none", plan.ReviewKicks)
			}

			// A new head with the same verdict: the approval was for the
			// old head, so the verdict on the new one is planned again.
			moved := liveCasePR()
			moved.HeadSHA = "f00dfeed"
			stale := approval
			moved.HumanApproval = &stale
			newAgg := agg
			newAgg.HeadSHA = moved.HeadSHA
			next := PlanDispatch([]PullRequest{moved}, Artifact{Items: []Aggregate{newAgg}}, DispatchState{}, opts)
			if tc.verdict == VerdictChangesRequested && len(next.FixKicks) != 1 {
				t.Fatalf("new head: fix kicks = %+v, want one", next.FixKicks)
			}
			if tc.verdict == VerdictReject && len(next.State.Human) != 1 {
				t.Fatalf("new head: human holds = %+v, want one", next.State.Human)
			}
		})
	}
}
