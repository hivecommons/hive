package review

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review/autoscale"
)

// hivecommons/hive#24919: the stretches in which the provider guard withheld
// a spare review of a head are recorded per head, so a reader can tell how
// much of a head's time in review was throttled — not only that it is being
// throttled now.

func throttleRecord(t *testing.T, state DispatchState, number int) ReviewThrottleRecord {
	t.Helper()
	for _, r := range state.Throttles {
		if r.Number == number {
			return r
		}
	}
	t.Fatalf("no throttle record for PR %d in %+v", number, state.Throttles)
	return ReviewThrottleRecord{}
}

func TestPlanDispatchRecordsProviderHeadroomThrottleIntervals(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	opts := providerFloorOpts(now)
	opts.ProviderHeadroomKnown, opts.ProviderHeadroomPct = true, 9 // below the floor
	prs := []PullRequest{ciPendingPR(1, "sha1")}

	// Cycle 1: the floor holds the head, so an interval opens.
	plan := PlanDispatch(prs, Artifact{}, DispatchState{}, opts)
	rec := throttleRecord(t, plan.State, 1)
	if !rec.StartedAt.Equal(now) || !rec.LastAt.Equal(now) || rec.Reason != autoscale.GuardProviderHeadroom || len(rec.Intervals) != 0 {
		t.Fatalf("first held cycle = %+v, want an open interval at %v held by %s", rec, now, autoscale.GuardProviderHeadroom)
	}
	if rec.Repo != "acme/hive" || rec.HeadSHA != "sha1" {
		t.Fatalf("record keyed by %+v, want acme/hive#1@sha1", rec)
	}

	// Cycle 2: still held — the interval extends, it does not multiply.
	opts.Now = now.Add(5 * time.Minute)
	plan = PlanDispatch(prs, Artifact{}, plan.State, opts)
	rec = throttleRecord(t, plan.State, 1)
	if !rec.StartedAt.Equal(now) || !rec.LastAt.Equal(opts.Now) || len(rec.Intervals) != 0 {
		t.Fatalf("second held cycle = %+v, want the open interval extended to %v", rec, opts.Now)
	}

	// Cycle 3: headroom recovers, the head is kicked — the interval closes
	// at the last cycle the hold stood, and the record keeps it.
	opts.Now = now.Add(10 * time.Minute)
	opts.ProviderHeadroomPct = 50
	plan = PlanDispatch(prs, Artifact{}, plan.State, opts)
	if got := kickNumbers(plan); len(got) != 1 || got[0] != 1 {
		t.Fatalf("kicks = %v, want PR 1 above the floor", got)
	}
	rec = throttleRecord(t, plan.State, 1)
	if !rec.StartedAt.IsZero() || len(rec.Intervals) != 1 {
		t.Fatalf("recovered cycle = %+v, want the interval closed", rec)
	}
	iv := rec.Intervals[0]
	if !iv.Start.Equal(now) || !iv.End.Equal(now.Add(5*time.Minute)) || iv.Reason != autoscale.GuardProviderHeadroom {
		t.Fatalf("closed interval = %+v, want %v..%v held by %s", iv, now, now.Add(5*time.Minute), autoscale.GuardProviderHeadroom)
	}

	// Cycle 4: the floor is down again after the review landed (the head owes
	// its perspectives once more) — a second interval opens beside the closed
	// one instead of reopening it.
	opts.Now = now.Add(15 * time.Minute)
	opts.ProviderHeadroomPct = 9
	state := plan.State
	state.Pending = removePendingForHead(state.Pending, PullRequest{Repo: "acme/hive", Number: 1, HeadSHA: "sha1"})
	plan = PlanDispatch(prs, Artifact{}, state, opts)
	rec = throttleRecord(t, plan.State, 1)
	if len(rec.Intervals) != 1 || rec.StartedAt.IsZero() || !rec.StartedAt.Equal(opts.Now) {
		t.Fatalf("re-held cycle = %+v, want one closed interval and a fresh open one at %v", rec, opts.Now)
	}
}

// The review.spare_ci_pending setting holds the same heads for a different
// reason: it is owner policy, not provider headroom, so it must not be
// recorded as throttling.
func TestPlanDispatchDoesNotRecordTheSettingHoldAsThrottling(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	opts := providerFloorOpts(now)
	opts.WithholdCIPendingSpare = true
	prs := []PullRequest{ciPendingPR(1, "sha1")}

	plan := PlanDispatch(prs, Artifact{}, DispatchState{}, opts)
	if len(plan.SpareCIPendingHeld) != 1 || plan.SpareCIPendingHeld[0].Reason != SpareCIPendingSettingHold {
		t.Fatalf("held = %+v, want the setting hold", plan.SpareCIPendingHeld)
	}
	if len(plan.State.Throttles) != 0 {
		t.Fatalf("throttles = %+v, want none for the setting hold", plan.State.Throttles)
	}
}

// A head that leaves the actionable list takes its throttle history with it,
// like every other per-head record in the state.
func TestPlanDispatchPrunesThrottlesForClosedHeads(t *testing.T) {
	now := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	opts := providerFloorOpts(now)
	opts.ProviderHeadroomKnown, opts.ProviderHeadroomPct = true, 9
	prs := []PullRequest{ciPendingPR(1, "sha1"), ciPendingPR(2, "sha2")}

	plan := PlanDispatch(prs, Artifact{}, DispatchState{}, opts)
	if len(plan.State.Throttles) != 2 {
		t.Fatalf("throttles = %+v, want one per held head", plan.State.Throttles)
	}

	// PR 1 closed; only PR 2 is still in the list.
	plan = PlanDispatch(prs[1:], Artifact{}, plan.State, opts)
	if len(plan.State.Throttles) != 1 || plan.State.Throttles[0].Number != 2 {
		t.Fatalf("throttles = %+v, want only PR 2's record", plan.State.Throttles)
	}
}

// The per-head interval list is bounded: a head that oscillates in and out
// of the hold keeps at most reviewThrottleMaxIntervals closed intervals,
// oldest first.
func TestAppendThrottleIntervalKeepsTheNewestIntervals(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	intervals := make([]ReviewThrottleInterval, reviewThrottleMaxIntervals)
	for i := range intervals {
		intervals[i] = ReviewThrottleInterval{Start: base.Add(time.Duration(i) * time.Minute), End: base.Add(time.Duration(i)*time.Minute + 30*time.Second)}
	}
	got := appendThrottleInterval(intervals, ReviewThrottleInterval{Start: base.Add(time.Hour), End: base.Add(time.Hour + 30*time.Second)})
	if len(got) != reviewThrottleMaxIntervals {
		t.Fatalf("len = %d, want the cap %d", len(got), reviewThrottleMaxIntervals)
	}
	if !got[0].Start.Equal(base.Add(time.Minute)) {
		t.Fatalf("oldest kept interval starts %v, want the second-oldest (the first drops)", got[0].Start)
	}
	if !got[len(got)-1].Start.Equal(base.Add(time.Hour)) {
		t.Fatalf("newest interval = %+v, want the one just appended", got[len(got)-1])
	}
}

// ThrottleIntervalsFor matches the head the same way the wait records do.
func TestThrottleIntervalsForMatchesByHead(t *testing.T) {
	state := DispatchState{Throttles: []ReviewThrottleRecord{{
		Repo: "acme/hive", Number: 7, HeadSHA: "sha7",
		Intervals: []ReviewThrottleInterval{{Start: time.Unix(1, 0), End: time.Unix(2, 0), Reason: autoscale.GuardProviderBudget}},
	}}}
	rec, ok := state.ThrottleIntervalsFor("acme/hive", 7, "sha7")
	if !ok || len(rec.Intervals) != 1 || rec.Intervals[0].Reason != autoscale.GuardProviderBudget {
		t.Fatalf("ThrottleIntervalsFor = %+v ok=%v, want the head's record", rec, ok)
	}
	if _, ok := state.ThrottleIntervalsFor("acme/hive", 7, "sha8"); ok {
		t.Fatal("a different head must not match the record")
	}
	if _, ok := state.ThrottleIntervalsFor("acme/other", 7, "sha7"); ok {
		t.Fatal("a different repo must not match the record")
	}
}
