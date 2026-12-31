package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestFlowTargets(t *testing.T) {
	all := FlowTargetsConfig{DefaultFlowMergesPerHourMin, DefaultFlowMergesPerHourMax, FlowInWorkHours * DefaultFlowMergesPerHourMax, DefaultFlowWaitingForPersonMax}
	for name, c := range map[string]struct{ set, want FlowTargetsConfig }{
		"none set are the defaults":             {FlowTargetsConfig{}, all},
		"a set one wins, the rest are defaults": {FlowTargetsConfig{InWorkMax: 40}, FlowTargetsConfig{20, 30, 40, 10}},
		"a small hive's top drops the bottom":   {FlowTargetsConfig{MergesPerHourMax: 5}, FlowTargetsConfig{0, 5, 15, 10}},
		"a busy hive's bottom drops the top":    {FlowTargetsConfig{MergesPerHourMin: 50}, FlowTargetsConfig{50, 0, 150, 10}},
		"an upside-down range loses its top":    {FlowTargetsConfig{MergesPerHourMin: 25, MergesPerHourMax: 5}, FlowTargetsConfig{25, 30, 90, 10}},
		"a value that cannot be is the default": {FlowTargetsConfig{InWorkMax: -4, WaitingForPersonMax: FlowTargetMax + 1}, all},
	} {
		g := GovernorConfig{FlowBalance: FlowBalanceConfig{Targets: c.set}}
		if got := g.FlowTargets(); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	for _, bad := range []FlowTargetsConfig{{InWorkMax: -1}, {MergesPerHourMin: FlowTargetMax + 1}, {MergesPerHourMin: 5, MergesPerHourMax: 4}} {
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
	if err := yaml.Unmarshal([]byte("targets: {merges_per_hour_min: 20, merges_per_hour_max: 30, in_work_max: 90, waiting_for_person_max: 10}\naverage_since: 2026-12-30T14:00:00Z\n"), &fb); err != nil {
		t.Fatal(err)
	}
	if fb.Targets != (FlowTargetsConfig{20, 30, 90, 10}) || fb.AverageSince == nil {
		t.Fatalf("loaded %+v", fb)
	}
	// The key of the first day, which bounded what was open, no longer counts.
	var old FlowBalanceConfig
	if err := yaml.Unmarshal([]byte("targets: {open_items_max: 110}\n"), &old); err != nil || old.Targets.Any() {
		t.Fatalf("open_items_max: %+v, %v; want it to load and mean nothing", old, err)
	}
	if out, err := yaml.Marshal(FlowBalanceConfig{}); err != nil || string(out) != "{}\n" {
		t.Fatalf("an unset block writes %q (%v)", out, err)
	}
}

func TestFlowStages(t *testing.T) {
	all := FlowStagesConfig{DefaultFlowSlowMinItems, DefaultFlowOldTimesUsual, DefaultFlowOldMinMinutes, DefaultFlowUsualMinDays}
	var fb FlowBalanceConfig
	if err := yaml.Unmarshal([]byte("stages: {slow_min_items: 5, old_times_usual: 4, old_min_minutes: 30, usual_min_days: 14}\n"), &fb); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ set, want FlowStagesConfig }{
		"none set are the defaults":             {FlowStagesConfig{}, all},
		"the documented keys load":              {fb.Stages, FlowStagesConfig{5, 4, 30, 14}},
		"a value that cannot be is the default": {FlowStagesConfig{-1, 0, FlowTargetMax + 1, 7}, all},
	} {
		if got := (GovernorConfig{FlowBalance: FlowBalanceConfig{Stages: c.set}}).FlowStages(); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
