package review

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func finalReviewAggregate(t *testing.T, set PerspectiveSet, now time.Time, approved ...Perspective) Aggregate {
	t.Helper()
	var reports []PerspectiveReport
	for _, p := range approved {
		r := approveReport(p)
		r.Repo, r.Number, r.HeadSHA = "acme/hive", 7, "sha1"
		reports = append(reports, r)
	}
	agg := AggregateReports(reports, AggregateOptions{Perspectives: set})
	for p := range agg.Perspectives {
		agg.ReportReceipts = append(agg.ReportReceipts, ReportReceipt{Perspective: p, Agent: "r1", ReceivedAt: now.Add(-time.Minute)})
	}
	return agg
}

func kickedPerspectives(plan DispatchPlan) []Perspective {
	var out []Perspective
	for _, k := range plan.ReviewKicks {
		if len(k.Perspectives) > 0 {
			out = append(out, k.Perspectives...)
			continue
		}
		out = append(out, k.Perspective)
	}
	return out
}

// final_review runs only on a head every other perspective approved, with
// the pinned model and effort, and once it is in flight it is not re-asked.
func TestPlanDispatchHoldsFinalReviewUntilOthersApprove(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	set := PerspectiveSet{}.WithFinalReview()
	pr := dispatchPR("sha1")
	opts := DispatchOptions{RequireApproval: true, FanOut: true, ProjectOrg: "acme", Now: now, MaxParallelReviews: 10,
		Perspectives: set,
		PerspectiveModels: map[string]config.ReviewModelPoolEntry{
			string(PerspectiveFinalReview): {Backend: "copilot", Model: "gpt-6.2-astra", Effort: "high"},
		},
		Agents: []AgentCapability{reviewer("r1"), reviewer("r2"), reviewer("r3"), reviewer("r4"), reviewer("r5"), reviewer("r6")}}

	for _, combined := range []bool{false, true} {
		o := opts
		o.CombinedPerspectives = combined
		plan := PlanDispatch([]PullRequest{pr}, Artifact{}, DispatchState{}, o)
		got := kickedPerspectives(plan)
		if len(got) != len(DefaultPerspectives) {
			t.Fatalf("combined=%v fresh head kicked %v, want the %d regular perspectives", combined, got, len(DefaultPerspectives))
		}
		for _, p := range got {
			if p == PerspectiveFinalReview {
				t.Fatalf("combined=%v final_review dispatched on an unreviewed head: %v", combined, got)
			}
		}
	}

	partial := finalReviewAggregate(t, set, now, PerspectiveCorrectness, PerspectiveSecurity, PerspectiveIntentAlignment, PerspectiveStyle)
	plan := PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{partial}}, DispatchState{}, opts)
	if got := kickedPerspectives(plan); len(got) != 1 || got[0] != PerspectiveDocsCurrency {
		t.Fatalf("four of five approved kicked %v, want only docs-currency", got)
	}
	pending := []PendingReview{{Repo: "acme/hive", Number: 7, HeadSHA: "sha1", Perspective: PerspectiveDocsCurrency, Agent: "r1", Dispatched: now.Add(-time.Minute)}}
	plan = PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{partial}}, DispatchState{Pending: pending}, opts)
	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("final_review ran while docs-currency was in flight: kicks=%+v", plan.ReviewKicks)
	}

	approved := finalReviewAggregate(t, set, now, DefaultPerspectives...)
	if approved.Verdict != VerdictIncomplete {
		t.Fatalf("regular approval without final_review = %s, want incomplete", approved.Verdict)
	}
	plan = PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{approved}}, DispatchState{}, opts)
	if len(plan.ReviewKicks) != 1 || plan.ReviewKicks[0].Perspective != PerspectiveFinalReview {
		t.Fatalf("approved head kicked %+v, want only final_review", plan.ReviewKicks)
	}
	k := plan.ReviewKicks[0]
	if k.ReviewModel != "gpt-6.2-astra" || !strings.Contains(k.Message, "Run this review with `copilot/gpt-6.2-astra` at reasoning effort `high`") {
		t.Fatalf("final_review kick lost its model/effort pin: model=%q\n%s", k.ReviewModel, k.Message)
	}
	plan = PlanDispatch([]PullRequest{pr}, Artifact{Items: []Aggregate{approved}}, plan.State, opts)
	if len(plan.ReviewKicks) != 0 {
		t.Fatalf("in-flight final_review re-asked: %+v", plan.ReviewKicks)
	}
}

// The merge gate: the regular set approving is not enough while the set
// carries final_review.
func TestAggregateRequiresFinalReviewApproval(t *testing.T) {
	base, err := NewPerspectiveSet([]string{"correctness", "security"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	set := base.WithFinalReview()
	regular := []PerspectiveReport{approveReport(PerspectiveCorrectness), approveReport(PerspectiveSecurity)}
	if got := AggregateReports(regular, AggregateOptions{Perspectives: set}); got.Verdict != VerdictIncomplete || got.MergeEligible {
		t.Fatalf("regular approval alone = %+v, want incomplete and not merge-eligible", got)
	}
	if got := AggregateReports(append(regular, approveReport(PerspectiveFinalReview)), AggregateOptions{Perspectives: set}); got.Verdict != VerdictApprove || !got.MergeEligible {
		t.Fatalf("final_review approved = %+v, want approve", got)
	}
	if got := AggregateReports(regular, AggregateOptions{Perspectives: base}); got.Verdict != VerdictApprove {
		t.Fatalf("set without final_review changed: %+v", got)
	}
}
