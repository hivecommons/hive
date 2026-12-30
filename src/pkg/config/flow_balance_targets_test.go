package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestFlowTargets(t *testing.T) {
	const surge = 60
	for name, c := range map[string]struct{ set, want FlowTargetsConfig }{
		"none set stays none":             {FlowTargetsConfig{}, FlowTargetsConfig{}},
		"open items default to surge":     {FlowTargetsConfig{MergesPerHourMin: 20}, FlowTargetsConfig{MergesPerHourMin: 20, OpenItemsMax: surge}},
		"a set open target wins":          {FlowTargetsConfig{OpenItemsMax: 110}, FlowTargetsConfig{OpenItemsMax: 110}},
		"an upside-down range loses top":  {FlowTargetsConfig{MergesPerHourMin: 20, MergesPerHourMax: 5, OpenItemsMax: 9}, FlowTargetsConfig{MergesPerHourMin: 20, OpenItemsMax: 9}},
		"a value that cannot be is unset": {FlowTargetsConfig{OpenItemsMax: -4, WaitingForPersonMax: FlowTargetMax + 1}, FlowTargetsConfig{}},
	} {
		g := GovernorConfig{FlowBalance: FlowBalanceConfig{Targets: c.set}}
		if got := g.FlowTargets(surge); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	for _, bad := range []FlowTargetsConfig{{OpenItemsMax: -1}, {MergesPerHourMin: FlowTargetMax + 1}, {MergesPerHourMin: 5, MergesPerHourMax: 4}} {
		if bad.Validate() == nil {
			t.Errorf("%+v was accepted", bad)
		}
	}
	if err := (FlowTargetsConfig{MergesPerHourMin: 5}).Validate(); err != nil {
		t.Errorf("a range with no top was refused: %v", err)
	}
}

func TestFlowAverageStart(t *testing.T) {
	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := now.Add(d); return &v }
	for _, c := range []struct {
		set  *time.Time
		want time.Time
	}{
		{nil, now.Add(-FlowAverageDefaultWindow)}, {at(-3 * time.Hour), now.Add(-3 * time.Hour)},
		{at(time.Hour), now.Add(-FlowAverageDefaultWindow)}, {at(-FlowAverageMaxAge - time.Hour), now.Add(-FlowAverageDefaultWindow)},
	} {
		if got := (GovernorConfig{FlowBalance: FlowBalanceConfig{AverageSince: c.set}}).FlowAverageStart(now); !got.Equal(c.want) {
			t.Errorf("start for %v = %v, want %v", c.set, got, c.want)
		}
	}
}

// The documented keys load, and a hive that sets none writes none.
func TestFlowTargetsYAML(t *testing.T) {
	var fb FlowBalanceConfig
	if err := yaml.Unmarshal([]byte("targets: {merges_per_hour_min: 20, merges_per_hour_max: 30, open_items_max: 110, waiting_for_person_max: 10}\naverage_since: 2026-12-30T14:00:00Z\n"), &fb); err != nil {
		t.Fatal(err)
	}
	if fb.Targets != (FlowTargetsConfig{20, 30, 110, 10}) || fb.AverageSince == nil {
		t.Fatalf("loaded %+v", fb)
	}
	if out, err := yaml.Marshal(FlowBalanceConfig{}); err != nil || string(out) != "{}\n" {
		t.Fatalf("an unset block writes %q (%v)", out, err)
	}
}
