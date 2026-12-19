package review

import (
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#25168, #25422: a head whose gating CI is definitely red
// is rework, not review. The planner leaves it out of the review queue, so
// no reviewer slot, kick or perspective admission is spent on it, and it
// re-enters the queue by itself once a green head exists.

func redCIPR(n int, sha string, checks ...string) PullRequest {
	pr := dispatchPRNum(n, sha)
	pr.CIFailing = true
	pr.CIFailingChecks = checks
	return pr
}

func redCISkippedNumbers(plan DispatchPlan) map[int]string {
	out := map[int]string{}
	for _, w := range plan.RedCISkipped {
		out[w.Number] = w.Reason
	}
	return out
}

func reviewKicksFor(plan DispatchPlan, number int) []DispatchKick {
	var out []DispatchKick
	for _, k := range plan.ReviewKicks {
		if k.Number == number {
			out = append(out, k)
		}
	}
	return out
}

func redCISkipOpts() DispatchOptions {
	return DispatchOptions{
		RequireApproval:      true,
		FanOut:               true,
		CombinedPerspectives: true,
		MaxParallelReviews:   DefaultMaxParallelReviews,
		ProjectOrg:           "acme",
		Agents:               []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3")},
	}
}

// A red head must not consume a reviewer slot: the green PR behind it is
// reviewed, the red one is reported as rework-required with the failing
// checks named, and no kick is recorded for it.
func TestPlanDispatchSkipsRedHeadAsRework(t *testing.T) {
	red := redCIPR(1, "sha-red", "unit", "lint")
	green := dispatchPRNum(2, "sha-green")

	plan := PlanDispatch([]PullRequest{red, green}, Artifact{}, DispatchState{}, redCISkipOpts())

	if got := reviewKicksFor(plan, 1); len(got) != 0 {
		t.Fatalf("reviewer kicks for the red head = %+v, want none", got)
	}
	if got := kickNumbers(plan); len(got) != 1 || got[0] != 2 {
		t.Fatalf("kicks = %v, want the green PR 2 only", got)
	}
	skipped := redCISkippedNumbers(plan)
	reason, ok := skipped[1]
	if !ok {
		t.Fatalf("red head not reported skipped: %+v", plan.RedCISkipped)
	}
	if want := ReviewReworkRequired + ": unit, lint"; reason != want {
		t.Fatalf("reason = %q, want %q", reason, want)
	}
	if len(plan.Waiting) != 0 {
		t.Fatalf("waiting = %+v, want none: a red head is not reviewer demand", plan.Waiting)
	}
}

// The spare band is untouched: a head whose CI is still RUNNING (nothing
// failed) keeps the ci-pending-spare slot above the provider floor, and is
// not reported as rework.
func TestPlanDispatchPendingHeadStillUsesSpareSlotsAboveProviderFloor(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	opts := redCISkipOpts()
	opts.Now = now
	opts.ProviderHeadroomKnown, opts.ProviderHeadroomPct = true, 50
	pending := ciPendingPR(1, "sha-pending")
	green := dispatchPRNum(2, "sha-green")
	red := redCIPR(3, "sha-red", "unit")

	plan := PlanDispatch([]PullRequest{pending, green, red}, Artifact{}, DispatchState{}, opts)

	// The two reviewers take the green head and the spare pending head; the
	// red head is excluded rather than competing for the spare slot.
	if got := kickNumbers(plan); len(got) != 2 || got[0] != 2 || got[1] != 1 {
		t.Fatalf("kicks = %v, want [2 1]", got)
	}
	if plan.ReviewKicks[1].Priority != ReviewPriorityCIPendingSpare {
		t.Fatalf("pending priority = %q, want %q", plan.ReviewKicks[1].Priority, ReviewPriorityCIPendingSpare)
	}
	if _, skipped := redCISkippedNumbers(plan)[1]; skipped {
		t.Fatal("pending head reported as rework; only a definite failure excludes")
	}
	if _, skipped := redCISkippedNumbers(plan)[3]; !skipped {
		t.Fatal("red head not reported skipped")
	}
}

// A red changes_requested head still belongs to the rework lane: the fix
// kick is planned as before, and only the review kick is suppressed. The
// verdict already recorded at that head stays where it is, so the merge path
// is not lost when a green head arrives.
func TestPlanDispatchRedChangesRequestedHeadStillGetsTheFixKick(t *testing.T) {
	pr := unlanedPR("sha-red")
	pr.CIFailing, pr.CIFailingChecks = true, []string{"unit"}
	prs := []PullRequest{pr}
	artifact := Artifact{Items: []Aggregate{changesRequestedFor(pr)}}

	plan := PlanDispatch(prs, artifact, DispatchState{}, fixGateOpts(false))

	if len(plan.FixKicks) != 1 || plan.FixKicks[0].Number != pr.Number {
		t.Fatalf("fix kicks = %+v, want the rework kick for the red head", plan.FixKicks)
	}
	if got := reviewKicksFor(plan, pr.Number); len(got) != 0 {
		t.Fatalf("review kicks = %+v, want none on a red head", got)
	}
	if len(plan.DeltaRestamps) != 0 {
		t.Fatalf("delta restamps = %+v, want none: a restamp would record a verdict at the red head", plan.DeltaRestamps)
	}
}

// A head with a verdict recorded at an EARLIER head is reviewed normally
// once the current head is green: nothing about the red exclusion touches
// the verdict artifact, and the earlier verdict stays bound to its head.
func TestPlanDispatchGreenHeadWithEarlierVerdictReentersNormally(t *testing.T) {
	pr := dispatchPRNum(1, "sha-green")
	artifact := Artifact{Items: []Aggregate{{
		Repo: "acme/hive", Number: 1, HeadSHA: "sha-old", Verdict: VerdictChangesRequested,
		RecordedAt: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	}}}

	plan := PlanDispatch([]PullRequest{pr}, artifact, DispatchState{}, redCISkipOpts())

	if got := kickNumbers(plan); len(got) != 1 || got[0] != 1 {
		t.Fatalf("kicks = %v, want the green head reviewed", got)
	}
	if len(plan.RedCISkipped) != 0 {
		t.Fatalf("skipped = %+v, want none", plan.RedCISkipped)
	}
	if len(artifact.Items) != 1 || artifact.Items[0].HeadSHA != "sha-old" {
		t.Fatalf("earlier verdict changed: %+v", artifact.Items)
	}
}

// The same PR that was skipped while red is reviewed at its next green head
// with no extra bookkeeping: the skip is per head, not per PR.
func TestPlanDispatchRedHeadReentersOnItsGreenHead(t *testing.T) {
	opts := redCISkipOpts()
	red := redCIPR(1, "sha-red", "unit")
	plan := PlanDispatch([]PullRequest{red}, Artifact{}, DispatchState{}, opts)
	if got := kickNumbers(plan); len(got) != 0 {
		t.Fatalf("kicks = %v, want none while red", got)
	}

	green := dispatchPRNum(1, "sha-green")
	plan = PlanDispatch([]PullRequest{green}, Artifact{}, plan.State, opts)
	if got := kickNumbers(plan); len(got) != 1 || got[0] != 1 {
		t.Fatalf("kicks = %v, want the green head reviewed", got)
	}
	if !strings.EqualFold(plan.ReviewKicks[0].HeadSHA, "sha-green") {
		t.Fatalf("kick head = %q, want sha-green", plan.ReviewKicks[0].HeadSHA)
	}
}

// A red head is not promoted as a starved waiter: its cycle is explained by
// the red-CI line, not by a promotion line for a reviewer it will not get.
func TestPlanDispatchDoesNotPromoteRedStarvedHead(t *testing.T) {
	now := time.Date(2026, 12, 19, 14, 0, 0, 0, time.UTC)
	opts := redCISkipOpts()
	opts.Now = now
	red := redCIPR(1, "sha-red", "unit")
	green := dispatchPRNum(2, "sha-green")
	state := DispatchState{Waits: []ReviewWaitRecord{{
		Repo: "acme/hive", Number: 1, HeadSHA: "sha-red",
		Reason: ReviewWaitNoFreeReviewer, Cycles: ReviewWaitStarvationCycles, FirstAt: now.Add(-10 * time.Minute),
	}}}

	plan := PlanDispatch([]PullRequest{red, green}, Artifact{}, state, opts)

	for _, w := range plan.Promoted {
		if w.Number == 1 {
			t.Fatalf("red head promoted: %+v", plan.Promoted)
		}
	}
	if _, skipped := redCISkippedNumbers(plan)[1]; !skipped {
		t.Fatal("red head not reported skipped")
	}
}

// A red head that already carries a verdict AT that head keeps it: the
// exclusion never touches the artifact, so the merge path survives until a
// green head arrives and is reviewed normally.
func TestPlanDispatchRedHeadWithVerdictAtHeadKeepsItsVerdict(t *testing.T) {
	pr := redCIPR(1, "sha-red", "unit")
	artifact := Artifact{Items: []Aggregate{{
		Repo: "acme/hive", Number: 1, HeadSHA: "sha-red", Verdict: VerdictApprove, MergeEligible: true,
		RecordedAt: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	}}}

	plan := PlanDispatch([]PullRequest{pr}, artifact, DispatchState{}, redCISkipOpts())

	if got := kickNumbers(plan); len(got) != 0 {
		t.Fatalf("kicks = %v, want none at a judged head", got)
	}
	if len(artifact.Items) != 1 || artifact.Items[0].Verdict != VerdictApprove || artifact.Items[0].HeadSHA != "sha-red" {
		t.Fatalf("verdict at the red head changed: %+v", artifact.Items)
	}
	if len(plan.RedCISkipped) != 0 {
		t.Fatalf("skipped = %+v, want none: a judged head is settled, not rework", plan.RedCISkipped)
	}
}
