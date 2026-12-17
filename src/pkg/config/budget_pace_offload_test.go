package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPaceOffloadDefaultsAndRoundTrip(t *testing.T) {
	var b BudgetConfig
	if got := b.EffectivePaceOffloadMode(); got != PaceOffloadRecommend {
		t.Fatalf("unset mode = %q, want recommend", got)
	}
	p := b.PaceOffloadPolicy.Effective()
	if p.UpperRatio != 1.2 || p.LowerRatio != 1.0 || p.MaxRoles != DefaultPaceOffloadMaxRoles || p.MinStep() != DefaultPaceOffloadMinStep {
		t.Fatalf("defaults = %+v", p)
	}
	if p := (PaceOffloadPolicy{UpperRatio: 1.1, LowerRatio: 1.3}).Effective(); p.UpperRatio != 1.2 || p.LowerRatio != 1.0 {
		t.Fatalf("inverted thresholds = %+v, want defaults", p)
	}

	var cfg Config
	src := "governor: {budget: {pace_offload: \"on\", pace_offload_policy: {upper_ratio: 1.5, never_offload: [Reviewer], stopped: true}}}"
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	bc := cfg.Governor.Budget
	if bc.EffectivePaceOffloadMode() != PaceOffloadOn || !bc.PaceOffloadPolicy.Stopped || !bc.PaceOffloadPolicy.IsNeverOffload("reviewer") {
		t.Fatalf("loaded %+v", bc)
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "pace_offload: ") || !strings.Contains(string(data), "upper_ratio: 1.5") {
		t.Fatalf("pace offload keys dropped on save:\n%s", data)
	}
}
