package dashboard

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

func TestBuildReviewCapacity(t *testing.T) {
	reading := func(pct int) rotation.Headroom {
		return rotation.Headroom{Provider: "claude", Available: true, PctRemaining: pct, CapturedAt: time.Now()}
	}
	failedProbe := rotation.Headroom{Provider: "copilot", PctRemaining: 0}
	pending := func(n int, head string) review.PendingReview {
		return review.PendingReview{Repo: "o/r", Number: n, HeadSHA: head, Perspective: review.PerspectiveCorrectness}
	}
	tests := []struct {
		name         string
		in           reviewCapacityInput
		wantPct      *float64
		wantThrottle bool
		wantReason   string
		wantTotal    int
		wantFree     int
		wantPersp    int
		wantBand     bool
	}{
		{name: "no reading is unknown and not throttled", in: reviewCapacityInput{}, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "failed probe is no reading", in: reviewCapacityInput{Headroom: rotation.HeadroomResponse{Providers: []rotation.Headroom{failedProbe}}}, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "at the floor is not throttled", in: reviewCapacityInput{Headroom: rotation.HeadroomResponse{Providers: []rotation.Headroom{reading(10)}}}, wantPct: ptr(10.0), wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "below the floor throttles on the lowest provider", in: reviewCapacityInput{Headroom: rotation.HeadroomResponse{Providers: []rotation.Headroom{reading(80), reading(7)}}}, wantPct: ptr(7.0), wantThrottle: true, wantReason: autoscale.GuardProviderHeadroom, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "budget latch throttles without a reading", in: reviewCapacityInput{BudgetExceeded: true}, wantThrottle: true, wantReason: autoscale.GuardProviderBudget, wantTotal: 5, wantFree: 5, wantPersp: 5},
		{name: "slots count distinct heads, not perspectives", in: reviewCapacityInput{MaxParallelReviews: 3, Pending: []review.PendingReview{pending(1, "a"), pending(1, "a"), pending(2, "b")}}, wantTotal: 3, wantFree: 1, wantPersp: 5},
		{name: "free slots never go negative", in: reviewCapacityInput{MaxParallelReviews: 1, Pending: []review.PendingReview{pending(1, "a"), pending(2, "b")}}, wantTotal: 1, wantFree: 0, wantPersp: 5},
		{name: "a new head of the same PR is another review", in: reviewCapacityInput{Pending: []review.PendingReview{pending(1, "a"), pending(1, "b")}}, wantTotal: 5, wantFree: 3, wantPersp: 5},
		{name: "configured perspectives and enabled autoscale band", in: reviewCapacityInput{PerspectivesPerHead: 3, Autoscale: &autoscale.Status{Enabled: true, Min: 1, Max: 5, Current: 2}}, wantTotal: 5, wantFree: 5, wantPersp: 3, wantBand: true},
		{name: "disabled autoscale is omitted", in: reviewCapacityInput{Autoscale: &autoscale.Status{Min: 1, Max: 5}}, wantTotal: 5, wantFree: 5, wantPersp: 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildReviewCapacity(tt.in)
			if (got.HeadroomPct == nil) != (tt.wantPct == nil) || (tt.wantPct != nil && *got.HeadroomPct != *tt.wantPct) {
				t.Errorf("HeadroomPct = %v, want %v", got.HeadroomPct, tt.wantPct)
			}
			if got.HeadroomFloorPct != autoscale.MinProviderHeadroomPct {
				t.Errorf("HeadroomFloorPct = %v", got.HeadroomFloorPct)
			}
			if got.Throttled != tt.wantThrottle || got.ThrottleReason != tt.wantReason {
				t.Errorf("throttle = %v %q, want %v %q", got.Throttled, got.ThrottleReason, tt.wantThrottle, tt.wantReason)
			}
			if got.TotalReviewerSlots != tt.wantTotal || got.FreeReviewerSlots != tt.wantFree || got.PerspectivesPerHead != tt.wantPersp {
				t.Errorf("slots = %d/%d perspectives %d, want %d/%d %d", got.FreeReviewerSlots, got.TotalReviewerSlots, got.PerspectivesPerHead, tt.wantFree, tt.wantTotal, tt.wantPersp)
			}
			if (got.ReviewerAutoscale != nil) != tt.wantBand {
				t.Errorf("ReviewerAutoscale = %+v, want present=%v", got.ReviewerAutoscale, tt.wantBand)
			}
		})
	}
}

func ptr[T any](v T) *T { return &v }

func TestReviewCapacityEndpointsAndQueueFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "review-verdicts.json")
	if err := review.WriteArtifact(path, review.Artifact{Items: []review.Aggregate{{
		Repo: "myorg/repo1", Number: 1, HeadSHA: "h1", Verdict: review.VerdictApprove,
		Confidence: review.Confidence{Score: review.ConfidenceMax},
	}}}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	s := reviewQueueTestServer(t, path)

	q := decodeReviewQueue(t, doOwnerGet(s, "/api/review/queue"))
	if q.Capacity.TotalReviewerSlots < 1 || q.Capacity.HeadroomFloorPct != autoscale.MinProviderHeadroomPct {
		t.Fatalf("queue capacity = %+v", q.Capacity)
	}
	for _, it := range q.Items {
		if want := it.Number == 1; it.RequiredReviewsSatisfied != want || it.RestackBound {
			t.Errorf("#%d satisfied=%v restack=%v, want satisfied=%v restack=false", it.Number, it.RequiredReviewsSatisfied, it.RestackBound, want)
		}
	}

	rec := doOwnerGet(s, "/api/review/capacity")
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"headroom_pct", "headroom_floor_pct", "throttled", "throttle_reason", "free_reviewer_slots", "total_reviewer_slots", "perspectives_per_head"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("missing %q in %s", key, rec.Body.String())
		}
	}
	if string(raw["headroom_pct"]) != "null" {
		t.Errorf("headroom_pct = %s, want null without a reading", raw["headroom_pct"])
	}
}
