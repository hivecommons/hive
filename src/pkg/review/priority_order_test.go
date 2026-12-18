package review

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// hivecommons/hive#15823: reviewer slots go to merge-ready PRs first, then
// starved heads, then the caller's order; pending-CI heads only take a slot
// that would otherwise go unused.

func kickNumbers(plan DispatchPlan) []int {
	out := make([]int, 0, len(plan.ReviewKicks))
	for _, k := range plan.ReviewKicks {
		out = append(out, k.Number)
	}
	return out
}

func TestOrderByReviewPriorityBandsMergeReadyStarvedAgeThenPendingCI(t *testing.T) {
	pending := dispatchPRNum(1, "sha1")
	pending.CIPending = true
	plain := dispatchPRNum(2, "sha2")
	starvedPR := dispatchPRNum(3, "sha3")
	ready := dispatchPRNum(4, "sha4")
	ready.MergeReady = true
	promoted := []ReviewWaitRecord{{Repo: "acme/hive", Number: 3, HeadSHA: "sha3"}}

	got := orderByReviewPriority([]PullRequest{pending, plain, starvedPR, ready}, promoted, "acme")

	wantOrder := []int{4, 3, 2, 1}
	wantPriority := []string{ReviewPriorityMergeReady, ReviewPriorityStarved, ReviewPriorityAge, ReviewPriorityCIPendingSpare}
	if len(got) != len(wantOrder) {
		t.Fatalf("len = %d, want %d", len(got), len(wantOrder))
	}
	for i, pr := range got {
		if pr.Number != wantOrder[i] || pr.Priority != wantPriority[i] {
			t.Fatalf("pos %d = #%d %q, want #%d %q", i, pr.Number, pr.Priority, wantOrder[i], wantPriority[i])
		}
	}
}

func TestOrderByReviewPriorityKeepsIncomingOrderWithinBand(t *testing.T) {
	a, b, c := dispatchPRNum(7, "sha7"), dispatchPRNum(5, "sha5"), dispatchPRNum(6, "sha6")
	got := orderByReviewPriority([]PullRequest{a, b, c}, nil, "acme")
	if got[0].Number != 7 || got[1].Number != 5 || got[2].Number != 6 {
		t.Fatalf("order changed within band: %+v", kickOrder(got))
	}
}

func kickOrder(prs []PullRequest) []int {
	out := make([]int, 0, len(prs))
	for _, pr := range prs {
		out = append(out, pr.Number)
	}
	return out
}

func TestPlanDispatchMergeReadyPRTakesTheSlotAheadOfOlderAndStarved(t *testing.T) {
	now := time.Date(2026, 10, 30, 15, 0, 0, 0, time.UTC)
	opts := DispatchOptions{
		RequireApproval:      true,
		FanOut:               true,
		CombinedPerspectives: true,
		MaxParallelReviews:   10,
		ProjectOrg:           "acme",
		Agents:               []AgentCapability{reviewer("r1")},
		Now:                  now,
	}
	ready := dispatchPRNum(4, "sha4")
	ready.MergeReady = true
	// PR 2 is starved, PR 9 is the caller's first pick; the merge-ready PR 4
	// still wins the single reviewer.
	prs := []PullRequest{dispatchPRNum(9, "sha9"), dispatchPRNum(2, "sha2"), ready}
	state := DispatchState{Waits: []ReviewWaitRecord{{Repo: "acme/hive", Number: 2, HeadSHA: "sha2", Reason: ReviewWaitNoFreeReviewer, Cycles: ReviewWaitStarvationCycles, FirstAt: now.Add(-10 * time.Minute)}}}

	plan := PlanDispatch(prs, Artifact{}, state, opts)

	if got := kickNumbers(plan); len(got) != 1 || got[0] != 4 {
		t.Fatalf("kicks = %v, want merge-ready PR 4 only", got)
	}
	if plan.ReviewKicks[0].Priority != ReviewPriorityMergeReady {
		t.Fatalf("priority = %q, want %q", plan.ReviewKicks[0].Priority, ReviewPriorityMergeReady)
	}
}

func TestPlanDispatchPendingCIPROnlyReviewedWithSpareCapacity(t *testing.T) {
	opts := DispatchOptions{
		RequireApproval:      true,
		FanOut:               true,
		CombinedPerspectives: true,
		MaxParallelReviews:   10,
		ProjectOrg:           "acme",
		Agents:               []AgentCapability{reviewer("r1")},
	}
	pending := dispatchPRNum(1, "sha1")
	pending.CIPending = true
	prs := []PullRequest{pending, dispatchPRNum(2, "sha2")}

	// One reviewer: the green PR 2 gets it, the pending-CI PR 1 waits.
	plan := PlanDispatch(prs, Artifact{}, DispatchState{}, opts)
	if got := kickNumbers(plan); len(got) != 1 || got[0] != 2 {
		t.Fatalf("kicks = %v, want PR 2 (pending CI PR 1 must wait)", got)
	}
	if got := waitingNumbers(plan); got[1] == "" {
		t.Fatalf("pending-CI PR 1 not reported waiting: %+v", plan.Waiting)
	}

	// Two reviewers: the spare slot goes to the pending-CI PR.
	opts.Agents = []AgentCapability{reviewer("r1"), reviewer("r2")}
	plan = PlanDispatch(prs, Artifact{}, DispatchState{}, opts)
	if got := kickNumbers(plan); len(got) != 2 || got[0] != 2 || got[1] != 1 {
		t.Fatalf("kicks = %v, want [2 1]", got)
	}
	if plan.ReviewKicks[1].Priority != ReviewPriorityCIPendingSpare {
		t.Fatalf("priority = %q, want %q", plan.ReviewKicks[1].Priority, ReviewPriorityCIPendingSpare)
	}
}

// hivecommons/hive#21830: below the provider floor the reviewer autoscaler
// refuses to add a reviewer, so the planner must not spend the reviewers it
// already has on pending-CI heads either. Only the ci-pending-spare band is
// held; every other band is dispatched as before.

func providerFloorOpts(now time.Time) DispatchOptions {
	return DispatchOptions{
		RequireApproval:      true,
		FanOut:               true,
		CombinedPerspectives: true,
		MaxParallelReviews:   10,
		ProjectOrg:           "acme",
		Agents:               []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3"), reviewer("r4")},
		Now:                  now,
	}
}

func ciPendingPR(n int, sha string) PullRequest {
	pr := dispatchPRNum(n, sha)
	pr.CIPending = true
	return pr
}

func spareHeldNumbers(plan DispatchPlan) map[int]string {
	out := map[int]string{}
	for _, w := range plan.SpareCIPendingHeld {
		out[w.Number] = w.Reason
	}
	return out
}

func TestPlanDispatchHoldsCIPendingSpareBelowProviderFloor(t *testing.T) {
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		floor func(*DispatchOptions)
		guard string
	}{
		{"headroom under the floor", func(o *DispatchOptions) { o.ProviderHeadroomKnown, o.ProviderHeadroomPct = true, 9 }, autoscale.GuardProviderHeadroom},
		{"headroom exhausted", func(o *DispatchOptions) { o.ProviderHeadroomKnown, o.ProviderHeadroomPct = true, 0 }, autoscale.GuardProviderHeadroom},
		{"inference budget latch", func(o *DispatchOptions) { o.ProviderBudgetExceeded = true }, autoscale.GuardProviderBudget},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := providerFloorOpts(now)
			tc.floor(&opts)
			// PR 3's review is already in flight on r1: it owes no
			// perspective, so the floor has nothing to hold for it.
			var inFlight []PendingReview
			for _, p := range DefaultPerspectives {
				inFlight = append(inFlight, PendingReview{Repo: "acme/hive", Number: 3, HeadSHA: "sha3", Perspective: p, Agent: "r1", Dispatched: now})
			}
			prs := []PullRequest{ciPendingPR(1, "sha1"), ciPendingPR(2, "sha2"), ciPendingPR(3, "sha3")}

			plan := PlanDispatch(prs, Artifact{}, DispatchState{Pending: inFlight}, opts)

			if got := kickNumbers(plan); len(got) != 0 {
				t.Fatalf("kicks = %v, want none: free reviewers must not go to pending-CI heads below the floor", got)
			}
			if held := spareHeldNumbers(plan); len(held) != 2 || held[1] != tc.guard || held[2] != tc.guard {
				t.Fatalf("held = %v, want PRs 1 and 2 held by %q", held, tc.guard)
			}
			// A held head is policy, not a reviewer shortage: it must not
			// feed the autoscaler's demand or the starvation promotion.
			if len(plan.Waiting) != 0 {
				t.Fatalf("waiting = %+v, want none", plan.Waiting)
			}
		})
	}
}

func TestPlanDispatchSpendsSpareSlotsOnCIPendingAtOrAboveProviderFloor(t *testing.T) {
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		floor func(*DispatchOptions)
	}{
		{"headroom above the floor", func(o *DispatchOptions) { o.ProviderHeadroomKnown, o.ProviderHeadroomPct = true, 50 }},
		{"headroom at the floor", func(o *DispatchOptions) {
			o.ProviderHeadroomKnown, o.ProviderHeadroomPct = true, autoscale.MinProviderHeadroomPct
		}},
		// The autoscalers never fire on a missing reading; neither does the
		// planner, so the zero value keeps today's behaviour.
		{"no headroom reading", func(o *DispatchOptions) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := providerFloorOpts(now)
			tc.floor(&opts)

			plan := PlanDispatch([]PullRequest{ciPendingPR(1, "sha1"), ciPendingPR(2, "sha2")}, Artifact{}, DispatchState{}, opts)

			if got := kickNumbers(plan); len(got) != 2 || got[0] != 1 || got[1] != 2 {
				t.Fatalf("kicks = %v, want [1 2]", got)
			}
			for _, k := range plan.ReviewKicks {
				if k.Priority != ReviewPriorityCIPendingSpare {
					t.Fatalf("PR %d priority = %q, want %q", k.Number, k.Priority, ReviewPriorityCIPendingSpare)
				}
			}
			if len(plan.SpareCIPendingHeld) != 0 {
				t.Fatalf("held = %+v, want none", plan.SpareCIPendingHeld)
			}
		})
	}
}

func TestPlanDispatchBelowProviderFloorStillReviewsMergeReadyStarvedAndAgeHeads(t *testing.T) {
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	opts := providerFloorOpts(now)
	opts.ProviderHeadroomKnown, opts.ProviderHeadroomPct = true, 9
	ready := dispatchPRNum(4, "sha4")
	ready.MergeReady = true
	// Four reviewers for four heads: the pending-CI PR 1 is left with a free
	// reviewer, so only the floor can keep it out.
	prs := []PullRequest{ciPendingPR(1, "sha1"), dispatchPRNum(2, "sha2"), dispatchPRNum(3, "sha3"), ready}
	state := DispatchState{Waits: []ReviewWaitRecord{{Repo: "acme/hive", Number: 3, HeadSHA: "sha3", Reason: ReviewWaitNoFreeReviewer, Cycles: ReviewWaitStarvationCycles, FirstAt: now.Add(-10 * time.Minute)}}}

	plan := PlanDispatch(prs, Artifact{}, state, opts)

	wantOrder := []int{4, 3, 2}
	wantPriority := []string{ReviewPriorityMergeReady, ReviewPriorityStarved, ReviewPriorityAge}
	if got := kickNumbers(plan); len(got) != len(wantOrder) {
		t.Fatalf("kicks = %v, want %v", got, wantOrder)
	}
	for i, k := range plan.ReviewKicks {
		if k.Number != wantOrder[i] || k.Priority != wantPriority[i] {
			t.Fatalf("kick %d = #%d %q, want #%d %q", i, k.Number, k.Priority, wantOrder[i], wantPriority[i])
		}
	}
	if held := spareHeldNumbers(plan); len(held) != 1 || held[1] != autoscale.GuardProviderHeadroom {
		t.Fatalf("held = %v, want only pending-CI PR 1 held by %q", held, autoscale.GuardProviderHeadroom)
	}
}

// hivecommons/hive#21829: with review.spare_ci_pending withholding spare
// slots, a pending-CI head gets no kick even though a reviewer is free; it is
// reported apart from Waiting, since it waits on CI and not on a reviewer.
func TestPlanDispatchWithholdCIPendingSpareLeavesTheFreeSlotIdle(t *testing.T) {
	now := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	opts := DispatchOptions{
		RequireApproval:        true,
		FanOut:                 true,
		CombinedPerspectives:   true,
		MaxParallelReviews:     10,
		ProjectOrg:             "acme",
		Agents:                 []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3")},
		WithholdCIPendingSpare: true,
		Now:                    now,
	}
	pending := dispatchPRNum(1, "sha1")
	pending.CIPending = true
	// PR 3 is also CI-pending, but every perspective is already in flight:
	// nothing is owed, so it is not reported as withheld.
	inFlight := dispatchPRNum(3, "sha3")
	inFlight.CIPending = true
	var state DispatchState
	for _, p := range DefaultPerspectives {
		state.Pending = append(state.Pending, PendingReview{Repo: "acme/hive", Number: 3, HeadSHA: "sha3", Perspective: p, Agent: "r3", Dispatched: now.Add(-time.Minute)})
	}
	prs := []PullRequest{pending, dispatchPRNum(2, "sha2"), inFlight}

	plan := PlanDispatch(prs, Artifact{}, state, opts)

	if got := kickNumbers(plan); len(got) != 1 || got[0] != 2 {
		t.Fatalf("kicks = %v, want PR 2 only (pending-CI PR 1 withheld though r1 or r2 is free)", got)
	}
	if len(plan.SpareCIPendingHeld) != 1 || plan.SpareCIPendingHeld[0].Number != 1 || plan.SpareCIPendingHeld[0].HeadSHA != "sha1" || plan.SpareCIPendingHeld[0].Reason != SpareCIPendingSettingHold {
		t.Fatalf("held = %+v, want PR 1 at sha1 only, held by the setting", plan.SpareCIPendingHeld)
	}
	if got := waitingNumbers(plan); len(got) != 0 {
		t.Fatalf("waiting = %+v, want none: a withheld head is not waiting for a reviewer", plan.Waiting)
	}

	// Off (the default), the same cycle spends the spare slot on PR 1.
	opts.WithholdCIPendingSpare = false
	plan = PlanDispatch(prs, Artifact{}, state, opts)
	if got := kickNumbers(plan); len(got) != 2 || got[0] != 2 || got[1] != 1 {
		t.Fatalf("kicks = %v, want [2 1]", got)
	}
	if len(plan.SpareCIPendingHeld) != 0 {
		t.Fatalf("held = %+v with the setting off", plan.SpareCIPendingHeld)
	}
}
