package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// Reviewer capacity under the Flow panel's Auto (hivecommons/hive#28692,
// plan step 3): its bound is off by default and loads from hive.yaml, and the
// reviewers Auto added count in the lane's maximum without touching the
// owner's own, never above the replica cap.

func TestFlowReviewersBound(t *testing.T) {
	if (GovernorConfig{}).FlowAutoBounds().Reviewers {
		t.Fatal("reviewer capacity may move with nothing set, want off by default")
	}
	var cfg Config
	in := `
governor:
  flow_balance:
    bounds:
      reviewers: true
review:
  reviewers:
    autoscale:
      enabled: true
      max: 3
      flow_added: 1
`
	if err := yaml.Unmarshal([]byte(in), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Governor.FlowAutoBounds().Reviewers {
		t.Error("bounds.reviewers did not load")
	}
	// A bad cadence bound elsewhere in the block does not drop this one.
	g := GovernorConfig{FlowBalance: FlowBalanceConfig{Bounds: FlowAutoBoundsConfig{Reviewers: true, CadenceMinS: 5}}}
	if !g.FlowAutoBounds().Reviewers {
		t.Error("a sanitised bound dropped reviewers")
	}
	a := cfg.Review.Reviewers.Autoscale
	if a.Max != 3 || a.EffectiveMax() != 4 {
		t.Errorf("max = %d, effective = %d, want the owner's 3 and 4 with Auto's one", a.Max, a.EffectiveMax())
	}
}

func TestReviewerAutoscaleFlowAdded(t *testing.T) {
	a := ReviewerAutoscaleConfig{Enabled: true}
	if a.EffectiveMax() != DefaultReviewerAutoscaleMax {
		t.Fatalf("effective max = %d", a.EffectiveMax())
	}
	// Added on the default maximum too, and never above the replica cap.
	a.FlowAdded = 1
	if a.EffectiveMax() != DefaultReviewerAutoscaleMax+1 {
		t.Errorf("effective max with one added = %d", a.EffectiveMax())
	}
	a.FlowAdded = MaxAgentReplicas
	if a.EffectiveMax() != MaxAgentReplicas {
		t.Errorf("effective max = %d, want the cap %d", a.EffectiveMax(), MaxAgentReplicas)
	}
	// A negative count is refused, and reads as nothing added.
	a.FlowAdded = -2
	if a.Validate() == nil {
		t.Error("a negative flow_added was accepted")
	}
	if a.EffectiveMax() != DefaultReviewerAutoscaleMax {
		t.Errorf("effective max with a negative count = %d", a.EffectiveMax())
	}
}
