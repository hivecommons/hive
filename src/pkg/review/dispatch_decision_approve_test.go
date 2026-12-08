package review

import (
	"testing"
)

// hivecommons/hive#22430, seen on projectbluefin/ps-printer-app#294: a
// hive-authored PR whose head the swarm rejected took a maintainer's
// `/hive decision approve` recorded for that head. The planner read the
// reject verdict alone: it held the PR for a person (reject) or kicked the
// fixer (changes_requested), so the recorded approval had no effect and the
// PR cycled back to the maintainer queue. The maintainer decision on the
// issue (option A): the approval standing on the head overrides the
// verdict, so the planner neither kicks a fix nor holds the PR, and a hold
// an earlier verdict placed on that head comes off.
func TestPlanDispatchDecisionApproveOverridesBlockingVerdict(t *testing.T) {
	reject := Aggregate{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictReject,
		Perspectives: map[Perspective]Verdict{PerspectiveIntentAlignment: VerdictReject, PerspectiveSecurity: VerdictApprove}}
	changes := Aggregate{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Verdict: VerdictChangesRequested,
		Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictChangesRequested}}
	for _, tc := range []struct {
		name string
		agg  Aggregate
	}{
		{name: "reject on the head", agg: reject},
		{name: "changes_requested on the head", agg: changes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := dispatchPR("sha1")
			pr.Repo = "acme/hive"
			pr.HumanApproval = &HumanChangeRequest{
				Repo: "acme/hive", Number: 7, HeadSHA: "sha1",
				Source: HumanChangeRequestSourceDecision, SourceID: 4242,
				Actor: "clubanderson", Kind: HumanChangeRequestKindApprove,
			}
			opts := DispatchOptions{RequireApproval: true, FanOut: true, ProjectOrg: "acme",
				Agents: []AgentCapability{reviewer("r1"), {Name: DefaultFixerAgent, Enabled: true, UsesKick: true}}}
			state := DispatchState{Human: []HumanReviewHold{{Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Reason: "review verdict reject"}}}

			plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{tc.agg}}, state, opts)
			if len(plan.FixKicks) != 0 {
				t.Fatalf("fix kicks = %+v, want none: the approval overrides the verdict", plan.FixKicks)
			}
			if len(plan.ReviewKicks) != 0 {
				t.Fatalf("review kicks = %+v, want none: the head is answered", plan.ReviewKicks)
			}
			if len(plan.State.Human) != 0 {
				t.Fatalf("human holds = %+v, want the earlier hold off the answered head", plan.State.Human)
			}
			if len(plan.NewHuman) != 0 {
				t.Fatalf("new human holds = %+v, want none", plan.NewHuman)
			}

			// A newer head drops the override: the approval is head-bound,
			// so the verdict on the new head acts again (a human hold for a
			// reject, a fix kick for a changes_requested).
			moved := dispatchPR("sha2")
			moved.Repo = "acme/hive"
			movedAgg := tc.agg
			movedAgg.HeadSHA = "sha2"
			plan = PlanDispatch([]PullRequest{moved}, Artifact{Items: []Aggregate{movedAgg}}, DispatchState{}, opts)
			if movedAgg.Verdict == VerdictReject && len(plan.State.Human) != 1 {
				t.Fatalf("human holds on the new head = %+v, want the reject to hold again", plan.State.Human)
			}
			if movedAgg.Verdict == VerdictChangesRequested && len(plan.FixKicks) != 1 {
				t.Fatalf("fix kicks on the new head = %+v, want the changes_requested to kick the fixer again", plan.FixKicks)
			}
		})
	}
}
