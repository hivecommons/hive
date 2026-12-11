package config

import "testing"

// TestEnforcingReviewImpliesFanOut pins hivecommons/hive#22933 on v5: an
// enforcing review gate with no producer is a deadlock, so require_approval
// must make dispatch run.
func TestEnforcingReviewImpliesFanOut(t *testing.T) {
	tests := []struct {
		name          string
		require, fan  bool
		wantDispatch  bool
		wantEffective bool
		wantChanged   bool
	}{
		{name: "both on", require: true, fan: true, wantDispatch: true, wantEffective: true},
		{name: "enforcing without fan-out is implied on", require: true, fan: false, wantDispatch: true, wantEffective: true, wantChanged: true},
		{name: "review off stays off", require: false, fan: false, wantDispatch: false, wantEffective: false},
		{name: "fan-out alone does not enforce", require: false, fan: true, wantDispatch: false, wantEffective: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{Review: ReviewConfig{RequireApproval: tt.require, FanOut: tt.fan}}
			if got := c.ImplyReviewFanOut(); got != tt.wantChanged {
				t.Fatalf("ImplyReviewFanOut=%t, want %t", got, tt.wantChanged)
			}
			if got := c.Review.EffectiveFanOut(); got != tt.wantEffective {
				t.Fatalf("EffectiveFanOut=%t, want %t", got, tt.wantEffective)
			}
			if got := c.Review.ReviewDispatchEnabled(); got != tt.wantDispatch {
				t.Fatalf("ReviewDispatchEnabled=%t, want %t", got, tt.wantDispatch)
			}
		})
	}
}

// TestEnforcingWithoutDispatchIsUnreachable asserts the planner's gate
// (planReviewDispatchWith) can never see require_approval true with dispatch
// off after defaults are applied.
func TestEnforcingWithoutDispatchIsUnreachable(t *testing.T) {
	for _, require := range []bool{false, true} {
		for _, fan := range []bool{false, true} {
			c := &Config{Review: ReviewConfig{RequireApproval: require, FanOut: fan}}
			c.applyDefaults()
			if c.Review.RequireApproval && !c.Review.ReviewDispatchEnabled() {
				t.Fatalf("require_approval=%t fan_out=%t left the gate enforcing with dispatch off", require, fan)
			}
		}
	}
}
