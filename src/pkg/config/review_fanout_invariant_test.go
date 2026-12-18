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

// TestEnforcingGateImpliesReviewDispatch is hivecommons/hive#23201: an
// enforcing self-merge gate with review off holds every green head for a
// verdict no planner will produce. With a reviewer configured, load turns the
// swarm on so the gate has a producer.
func TestEnforcingGateImpliesReviewDispatch(t *testing.T) {
	reviewer := func() map[string]AgentConfig {
		return map[string]AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}
	}
	tests := []struct {
		name        string
		mode        string
		agents      map[string]AgentConfig
		want        bool
		wantImplied bool
	}{
		{name: "enforcing gate with a reviewer turns review on", mode: ReviewGateModeEnforce, agents: reviewer(), want: true, wantImplied: true},
		{name: "enforcing gate without a reviewer leaves review off", mode: ReviewGateModeEnforce, want: false},
		{name: "shadow gate leaves review off", mode: ReviewGateModeShadow, agents: reviewer(), want: false},
		{name: "off gate leaves review off", mode: ReviewGateModeOff, agents: reviewer(), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: tt.agents}}
			c.Governor.ReviewGate.Mode = tt.mode
			changed := c.ImplyReviewDispatchForEnforcingGate()
			if changed != tt.wantImplied {
				t.Fatalf("ImplyReviewDispatchForEnforcingGate changed=%t, want %t", changed, tt.wantImplied)
			}
			if got := c.Review.ReviewDispatchEnabled(); got != tt.want {
				t.Fatalf("ReviewDispatchEnabled=%t, want %t", got, tt.want)
			}
			if c.Review.RequireApproval != tt.want || c.Review.FanOut != tt.want {
				t.Fatalf("resolved review = require %t fan_out %t, want both %t", c.Review.RequireApproval, c.Review.FanOut, tt.want)
			}
			if got := c.ReviewDispatchImplied(); got != tt.wantImplied {
				t.Fatalf("ReviewDispatchImplied=%t, want %t", got, tt.wantImplied)
			}
		})
	}
}

// TestApplyDefaultsImpliesReviewForEnforcingGate pins that the implication is
// part of every load path that runs defaults, not only the public helper.
func TestApplyDefaultsImpliesReviewForEnforcingGate(t *testing.T) {
	c := &Config{AgentRuntimeConfig: AgentRuntimeConfig{Agents: map[string]AgentConfig{
		"critic": {Enabled: true, Role: "reviewer"},
	}}}
	c.Governor.ReviewGate.Mode = ReviewGateModeEnforce
	c.applyDefaults()
	if !c.Review.ReviewDispatchEnabled() {
		t.Fatal("applyDefaults left an enforcing gate with no review dispatch")
	}
	if !c.ReviewDispatchImplied() {
		t.Fatal("applyDefaults did not record the implied review dispatch")
	}
}
