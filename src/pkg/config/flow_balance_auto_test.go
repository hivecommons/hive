package config

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

// The Flow panel's Auto switch and its bounds (hivecommons/hive#28692, plan
// step 3): what the keys store, what they refuse and what they default to.

func TestFlowMode(t *testing.T) {
	for name, c := range map[string]struct{ set, want string }{
		"unset is advise":        {"", FlowModeAdvise},
		"advise is advise":       {FlowModeAdvise, FlowModeAdvise},
		"auto is auto":           {FlowModeAuto, FlowModeAuto},
		"a typo reads as advise": {"tuesday", FlowModeAdvise},
	} {
		g := GovernorConfig{FlowBalance: FlowBalanceConfig{Mode: c.set}}
		if got := g.FlowMode(); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestFlowAutoBounds(t *testing.T) {
	def := FlowAutoBoundsConfig{CadenceMinS: DefaultFlowAutoCadenceMinS, CadenceMaxS: DefaultFlowAutoCadenceMaxS, WaitAfterChangeS: DefaultFlowAutoWaitS}
	for name, c := range map[string]struct{ set, want FlowAutoBoundsConfig }{
		"none set are the ladder's ends and the hour": {FlowAutoBoundsConfig{}, def},
		"a set one wins, the rest are defaults":       {FlowAutoBoundsConfig{CadenceMinS: 600}, FlowAutoBoundsConfig{CadenceMinS: 600, CadenceMaxS: DefaultFlowAutoCadenceMaxS, WaitAfterChangeS: DefaultFlowAutoWaitS}},
		"a value that cannot be is the default":       {FlowAutoBoundsConfig{CadenceMinS: 30, WaitAfterChangeS: 10}, def},
		"an upside-down range loses its top":          {FlowAutoBoundsConfig{CadenceMinS: 7200, CadenceMaxS: 600}, FlowAutoBoundsConfig{CadenceMinS: 7200, CadenceMaxS: DefaultFlowAutoCadenceMaxS, WaitAfterChangeS: DefaultFlowAutoWaitS}},
	} {
		g := GovernorConfig{FlowBalance: FlowBalanceConfig{Bounds: c.set}}
		if got := g.FlowAutoBounds(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	for _, bad := range []FlowAutoBoundsConfig{
		{CadenceMinS: 30},
		{CadenceMaxS: FlowAutoCadenceBoundS + 1},
		{WaitAfterChangeS: 30},
		{CadenceMinS: 7200, CadenceMaxS: 600},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	if err := (FlowAutoBoundsConfig{CadenceMinS: 600, CadenceMaxS: 7200, WaitAfterChangeS: 120}).Validate(); err != nil {
		t.Errorf("a good range was refused: %v", err)
	}
}

// The keys a hand-edited hive.yaml carries load as the shapes above.
func TestFlowAutoYAML(t *testing.T) {
	var cfg Config
	in := `
governor:
  flow_balance:
    mode: auto
    bounds:
      producers: [strategist, scanner]
      cadence_min_s: 600
      cadence_max_s: 7200
      wait_after_change_s: 3600
`
	if err := yaml.Unmarshal([]byte(in), &cfg); err != nil {
		t.Fatal(err)
	}
	g := cfg.Governor
	if g.FlowMode() != FlowModeAuto {
		t.Errorf("mode = %q", g.FlowMode())
	}
	if got := g.FlowAutoBounds(); got.CadenceMinS != 600 || got.CadenceMaxS != 7200 || got.WaitAfterChangeS != 3600 || len(got.Producers) != 2 {
		t.Errorf("bounds = %+v", got)
	}
}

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
