package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/rotation"
)

type fixedHeadroomReporter struct{ resp rotation.HeadroomResponse }

func (f fixedHeadroomReporter) HeadroomResponse() rotation.HeadroomResponse { return f.resp }

func headroomAt(pct int) rotation.HeadroomReporter {
	return fixedHeadroomReporter{rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "claude", Available: true, PctRemaining: pct, CapturedAt: time.Now()},
	}}}
}

// hivecommons/hive#21829: review.spare_ci_pending, read with the provider
// headroom the reviewer autoscaler sees, decides whether a CI-pending head
// takes the free reviewer above the provider floor (#21830).
func TestPlanReviewDispatch_SpareCIPendingSetting(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setting    string
		reporter   rotation.HeadroomReporter
		wantReason string // "" means the head is kicked
	}{
		{"unset waits for the checks", "", headroomAt(90), review.SpareCIPendingSettingHold},
		{"always", "always", nil, ""},
		{"never", "never", headroomAt(90), review.SpareCIPendingSettingHold},
		{"headroom above the threshold", "when_headroom_above:20", headroomAt(50), ""},
		{"headroom at the threshold", "when_headroom_above:20", headroomAt(20), review.SpareCIPendingSettingHold},
		{"no headroom reading", "when_headroom_above:20", nil, review.SpareCIPendingSettingHold},
		{"provider floor wins over always", "always", headroomAt(5), autoscale.GuardProviderHeadroom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			redirectReviewPaths(t)
			t.Cleanup(func() { reviewerAutoscaler.SetHeadroomReporter(nil) })
			reviewerAutoscaler.SetHeadroomReporter(tc.reporter)
			cfg := reviewSwarmConfig()
			cfg.Review.SpareCIPending = config.SpareCIPending(tc.setting)
			actionable := actionableWithPR("hive-bot")
			actionable.PRs.Items[0].CIStatus = "pending"
			actionable.PRs.Items[0].CIChecksRunning = true

			plan := planReviewDispatchWith(context.Background(), cfg, actionable, nil, nil, &fakeChangedFilesLister{}, nil, restoreTestLogger())

			if tc.wantReason != "" {
				if len(plan.ReviewKicks) != 0 || len(plan.SpareCIPendingHeld) != 1 || plan.SpareCIPendingHeld[0].Reason != tc.wantReason {
					t.Fatalf("kicks=%+v held=%+v, want the CI-pending head held by %q", plan.ReviewKicks, plan.SpareCIPendingHeld, tc.wantReason)
				}
				return
			}
			if len(plan.ReviewKicks) != 1 || plan.ReviewKicks[0].Priority != review.ReviewPriorityCIPendingSpare || len(plan.SpareCIPendingHeld) != 0 {
				t.Fatalf("kicks=%+v held=%+v, want one ci-pending-spare kick", plan.ReviewKicks, plan.SpareCIPendingHeld)
			}
		})
	}
}
