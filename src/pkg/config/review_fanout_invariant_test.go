package config

import "testing"

// TestEnforcingReviewImpliesFanOut is the invariant behind
// hivecommons/hive#22933: an enforcing review gate with no producer is a
// deadlock, so requiring approval must make dispatch run.
func TestEnforcingReviewImpliesFanOut(t *testing.T) {
	tests := []struct {
		name           string
		require, fan   bool
		wantDispatch   bool
		wantEffective  bool
		wantFanChanged bool
	}{
		{name: "both on", require: true, fan: true, wantDispatch: true, wantEffective: true},
		{name: "enforcing without fan-out is implied on", require: true, fan: false, wantDispatch: true, wantEffective: true, wantFanChanged: true},
		{name: "review off stays off", require: false, fan: false, wantDispatch: false, wantEffective: false},
		{name: "fan-out alone does not enforce", require: false, fan: true, wantDispatch: false, wantEffective: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{Review: ReviewConfig{RequireApproval: tt.require, FanOut: tt.fan}}
			changed := c.ImplyReviewFanOut()
			if changed != tt.wantFanChanged {
				t.Fatalf("ImplyReviewFanOut changed=%t, want %t", changed, tt.wantFanChanged)
			}
			if got := c.Review.EffectiveFanOut(); got != tt.wantEffective {
				t.Fatalf("EffectiveFanOut=%t, want %t", got, tt.wantEffective)
			}
			if got := c.Review.ReviewDispatchEnabled(); got != tt.wantDispatch {
				t.Fatalf("ReviewDispatchEnabled=%t, want %t", got, tt.wantDispatch)
			}
			if tt.wantFanChanged && !c.Review.FanOut {
				t.Fatal("implied fan-out did not land on the resolved config")
			}
			if !tt.wantFanChanged && c.Review.FanOut != tt.fan {
				t.Fatalf("FanOut mutated from %t to %t without an implication", tt.fan, c.Review.FanOut)
			}
		})
	}
}

// TestEnforcingWithoutDispatchIsUnreachable asserts the combinations an
// operator can configure can never produce "the gate holds on a verdict and
// nothing dispatches": whenever RequireApproval is true, dispatch is enabled.
func TestEnforcingWithoutDispatchIsUnreachable(t *testing.T) {
	for _, require := range []bool{false, true} {
		for _, fan := range []bool{false, true} {
			c := &Config{Review: ReviewConfig{RequireApproval: require, FanOut: fan}}
			c.ImplyReviewFanOut()
			if c.Review.RequireApproval && !c.Review.ReviewDispatchEnabled() {
				t.Fatalf("require_approval=%t fan_out=%t left the gate enforcing with dispatch off", require, fan)
			}
		}
	}
}
