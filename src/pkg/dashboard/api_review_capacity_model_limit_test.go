package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/rotation"
)

// hivecommons/hive#26668: review capacity reads the same figure as the reviewer
// lane's guard, so a used-up limit for the lane's own model still throttles it.
func TestReviewCapacityHonoursOneModelLimit(t *testing.T) {
	reading := rotation.Headroom{Provider: "anthropic", Available: true, PctRemaining: 29, CapturedAt: time.Now(), Limits: []rotation.LimitWindow{
		{ID: "weekly_all", Kind: "weekly", PercentUsed: 71, PctRemaining: 29},
		{ID: "weekly_scoped", Kind: "weekly_scoped", PercentUsed: 100, Scope: map[string]string{"model": "Fable"}},
	}}
	for _, tc := range []struct {
		model     string
		wantPct   float64
		throttled bool
	}{
		{"claude-fable-5", 0, true},
		{"claude-opus-4-6", 29, false},
	} {
		s := reviewCapacityServerWithHeadroom(t, rotation.HeadroomResponse{Providers: []rotation.Headroom{reading}})
		s.deps.Config.Agents["reviewer"] = config.AgentConfig{Backend: "claude", Model: tc.model, Enabled: true}
		got := s.reviewCapacityNow(review.DispatchState{})
		if got.HeadroomPct == nil {
			t.Fatalf("reviewer model %q: no headroom figure", tc.model)
		}
		if *got.HeadroomPct != tc.wantPct || got.Throttled != tc.throttled {
			t.Errorf("reviewer model %q: headroom %v%%, throttled %v; want %v%%, %v", tc.model, *got.HeadroomPct, got.Throttled, tc.wantPct, tc.throttled)
		}
	}
}
