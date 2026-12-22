package config

import (
	"testing"
	"time"
)

// hivecommons/hive#26249: the limits that pace PR-rework hand-outs to
// relays are named settings with defaults, not constants.
func TestFixRecoverSettingsResolution(t *testing.T) {
	i := func(v int) *int { return &v }
	cases := []struct {
		name     string
		cfg      HubConfig
		max      int
		interval time.Duration
		window   time.Duration
	}{
		{name: "unset keeps the defaults", cfg: HubConfig{},
			max: 3, interval: 15 * time.Minute, window: 30 * time.Minute},
		{name: "zero keeps the defaults", cfg: HubConfig{FixRecoverMaxRequeues: 0, FixRecoverIntervalS: 0},
			max: 3, interval: 15 * time.Minute, window: 30 * time.Minute},
		{name: "negative keeps the defaults", cfg: HubConfig{FixRecoverMaxRequeues: -2, FixRecoverIntervalS: -5},
			max: 3, interval: 15 * time.Minute, window: 30 * time.Minute},
		{name: "configured values are used", cfg: HubConfig{FixRecoverMaxRequeues: 10, FixRecoverIntervalS: 300, ReworkAuthorFirstRefusalS: i(120)},
			max: 10, interval: 5 * time.Minute, window: 2 * time.Minute},
		{name: "an out-of-range interval is clamped", cfg: HubConfig{FixRecoverIntervalS: 5},
			interval: time.Minute, window: 30 * time.Minute, max: 3},
		{name: "an out-of-range window is clamped", cfg: HubConfig{ReworkAuthorFirstRefusalS: i(10)},
			max: 3, interval: 15 * time.Minute, window: time.Minute},
		{name: "an explicit zero window is off", cfg: HubConfig{ReworkAuthorFirstRefusalS: i(0)},
			max: 3, interval: 15 * time.Minute, window: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.EffectiveFixRecoverMaxRequeues(); got != tc.max {
				t.Errorf("max requeues = %d, want %d", got, tc.max)
			}
			if got := tc.cfg.EffectiveFixRecoverInterval(); got != tc.interval {
				t.Errorf("interval = %s, want %s", got, tc.interval)
			}
			if got := tc.cfg.EffectiveReworkAuthorFirstRefusal(); got != tc.window {
				t.Errorf("first refusal = %s, want %s", got, tc.window)
			}
		})
	}
}

func TestFixRecoverSettingsValidation(t *testing.T) {
	i := func(v int) *int { return &v }
	if err := (HubConfig{}).ValidateFixRecoverSettings(); err != nil {
		t.Fatalf("empty config: %v", err)
	}
	if err := (HubConfig{ReworkAuthorFirstRefusalS: i(0)}).ValidateFixRecoverSettings(); err != nil {
		t.Fatalf("explicit zero window: %v", err)
	}
	if err := (HubConfig{FixRecoverMaxRequeues: -1}).ValidateFixRecoverSettings(); err == nil {
		t.Fatal("a negative budget was accepted")
	}
	if err := (HubConfig{FixRecoverIntervalS: -60}).ValidateFixRecoverSettings(); err == nil {
		t.Fatal("a negative interval was accepted")
	}
	if err := (HubConfig{FixRecoverIntervalS: MaxFixRecoverIntervalS + 1}).ValidateFixRecoverSettings(); err == nil {
		t.Fatal("an interval above the ceiling was accepted")
	}
	if err := (HubConfig{ReworkAuthorFirstRefusalS: i(-1)}).ValidateFixRecoverSettings(); err == nil {
		t.Fatal("a negative window was accepted")
	}
	if err := (HubConfig{ReworkAuthorFirstRefusalS: i(MaxReworkAuthorFirstRefusalS + 1)}).ValidateFixRecoverSettings(); err == nil {
		t.Fatal("a window above the ceiling was accepted")
	}
}
