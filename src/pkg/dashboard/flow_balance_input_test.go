package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestFlowBalanceInputUsesActionableDepthAndMatchedUnits pins the quantity the
// governor thresholds are compared to and the units of the decision count:
// the depth is actionable issues + PRs, and your-turn items are counted over
// the same issues + PRs open-item set, never over issues alone.
func TestFlowBalanceInputUsesActionableDepthAndMatchedUnits(t *testing.T) {
	s := &Server{deps: &Dependencies{Config: &config.Config{}}}
	st := &StatusPayload{
		Governor: FrontendGovernor{Issues: 12, PRs: 9},
		OpenItems: FrontendOpenItems{
			Issues: 30,
			PRs:    11,
			Total:  999, // broader than issues + PRs: must not be the depth
			Buckets: FrontendOpenItemBuckets{
				Actionable: FrontendOpenItemKinds{PRs: 9},
				Blocked:    FrontendOpenItemKinds{PRs: 3},
			},
		},
		YourTurn: &FrontendYourTurn{Issues: 4, PRs: 2},
	}

	in := s.flowBalanceInput(st)
	if in.Depth != 21 {
		t.Errorf("Depth = %d, want the actionable issues + PRs (21), not OpenItems.Total", in.Depth)
	}
	if in.OpenItems != 41 {
		t.Errorf("OpenItems = %d, want open issues + PRs (41)", in.OpenItems)
	}
	if in.NeedsHuman != 6 {
		t.Errorf("NeedsHuman = %d, want your-turn issues + PRs (6)", in.NeedsHuman)
	}
	if in.ActionablePRs != 9 || in.BlockedPRs != 3 {
		t.Errorf("PR backlog = %d actionable / %d blocked, want 9 / 3", in.ActionablePRs, in.BlockedPRs)
	}
}

// TestFlowBalanceInputFallbacks covers a snapshot that only carries bucket
// counts: depth falls back to actionable buckets, the open-item denominator to
// the total, and actionable PRs to the bucket count.
func TestFlowBalanceInputFallbacks(t *testing.T) {
	s := &Server{deps: &Dependencies{Config: &config.Config{}}}
	st := &StatusPayload{
		OpenItems: FrontendOpenItems{
			Total: 50,
			Buckets: FrontendOpenItemBuckets{
				Actionable: FrontendOpenItemKinds{Issues: 5, PRs: 7},
			},
		},
	}

	in := s.flowBalanceInput(st)
	if in.Depth != 12 {
		t.Errorf("Depth = %d, want the actionable bucket total (12)", in.Depth)
	}
	if in.OpenItems != 50 {
		t.Errorf("OpenItems = %d, want the Total fallback (50)", in.OpenItems)
	}
	if in.ActionablePRs != 7 {
		t.Errorf("ActionablePRs = %d, want the actionable bucket count (7)", in.ActionablePRs)
	}
}
