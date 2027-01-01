package config

import "testing"

// The effective hub.adjudicator_self_tuning (hivecommons/hive#28824): only
// the three shipped values pass through; an unset, padded, cased or
// misspelled switch observes, so the first deploy lists what the bounds
// would propose instead of proposing it. Mirrors the dashboard-level mode
// reader test in pkg/dashboard/standing_rules_test.go at the package that
// owns the constant, so mutation testing of pkg/config sees it too.
func TestAdjudicatorSelfTuningMode(t *testing.T) {
	tests := []struct {
		name string
		set  string
		want string
	}{
		{"unset observes", "", AdjudicatorSelfTuningObserve},
		{"off passes through", AdjudicatorSelfTuningOff, AdjudicatorSelfTuningOff},
		{"on passes through", AdjudicatorSelfTuningOn, AdjudicatorSelfTuningOn},
		{"observe passes through", AdjudicatorSelfTuningObserve, AdjudicatorSelfTuningObserve},
		{"padded and cased on", " On ", AdjudicatorSelfTuningOn},
		{"misspelled observes", "nonsense", AdjudicatorSelfTuningObserve},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := HubConfig{AdjudicatorSelfTuning: tt.set}
			if got := c.AdjudicatorSelfTuningMode(); got != tt.want {
				t.Fatalf("AdjudicatorSelfTuningMode() for %q = %q, want %q", tt.set, got, tt.want)
			}
		})
	}
}

// AdjudicatorShadow is on unless a person turns it off: an unset switch
// (nil) shadows, only an explicit false does not.
func TestAdjudicatorShadow(t *testing.T) {
	if !(HubConfig{}).AdjudicatorShadow() {
		t.Fatal("an unset adjudicator_shadow_mode must shadow")
	}
	off := false
	if (HubConfig{AdjudicatorShadowMode: &off}).AdjudicatorShadow() {
		t.Fatal("an explicit false must not shadow")
	}
	on := true
	if !(HubConfig{AdjudicatorShadowMode: &on}).AdjudicatorShadow() {
		t.Fatal("an explicit true must shadow")
	}
}
