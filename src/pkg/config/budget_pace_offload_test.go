package config

import (
	"errors"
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

// Only the unset side of the band moves; an inverted pair the operator set
// is rejected by name, never silently reset (#24947 review, finding 2).
func TestPaceOffloadRatiosKeepOperatorValue(t *testing.T) {
	if p := (PaceOffloadPolicy{UpperRatio: 0.9}).Effective(); p.UpperRatio != 0.9 || p.LowerRatio >= 0.9 || p.LowerRatio <= 0 {
		t.Fatalf("upper only 0.9 = %+v, want upper kept and lower below it", p)
	}
	if p := (PaceOffloadPolicy{LowerRatio: 1.5}).Effective(); p.LowerRatio != 1.5 || p.UpperRatio <= 1.5 {
		t.Fatalf("lower only 1.5 = %+v, want lower kept and upper above it", p)
	}
	if p := (PaceOffloadPolicy{UpperRatio: 1.5}).Effective(); p.UpperRatio != 1.5 || p.LowerRatio != DefaultPaceOffloadLowerRatio {
		t.Fatalf("upper only 1.5 = %+v, want default lower", p)
	}
	for _, p := range []PaceOffloadPolicy{{UpperRatio: 0.9}, {LowerRatio: 1.5}, {}} {
		if err := p.Validate(); err != nil {
			t.Fatalf("%+v: %v", p, err)
		}
	}
	err := (PaceOffloadPolicy{UpperRatio: 1.1, LowerRatio: 1.3}).Validate()
	if !errors.Is(err, ErrPaceOffloadRatiosInverted) {
		t.Fatalf("inverted pair: err = %v, want ErrPaceOffloadRatiosInverted", err)
	}
	var cfg Config
	cfg.Governor.Budget.PaceOffloadPolicy = PaceOffloadPolicy{UpperRatio: 1.1, LowerRatio: 1.1}
	if err := cfg.Governor.Budget.PaceOffloadPolicy.Validate(); !errors.Is(err, ErrPaceOffloadRatiosInverted) {
		t.Fatalf("equal pair: err = %v", err)
	}
	for _, p := range []PaceOffloadPolicy{{MinElapsedPct: 100}, {MinElapsedPct: -1}, {RoleCooldownSteps: -1}, {UpperRatio: -1}} {
		if err := p.Validate(); err == nil {
			t.Fatalf("%+v: want an error", p)
		}
	}
}
