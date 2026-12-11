package config

import (
	"log"
	"sync"
)

// EffectiveFanOut resolves review fan-out: review.fan_out, or
// review.require_approval.
//
// The enforcing merge gate classifies a head as no-review-bundle whenever the
// verdict artifact has no aggregate for the current head SHA. That reason is
// only meaningful while something is dispatching reviewers for that head. An
// operator who sets require_approval: true and leaves fan_out unset turns the
// gate on and the producer off: planReviewDispatchWith returns an empty plan,
// no artifact can ever be written, and every green head is held forever
// (hivecommons/hive#22933, ADR-0029 on v6). Requiring an approval therefore
// implies fan-out.
func (r ReviewConfig) EffectiveFanOut() bool {
	return r.FanOut || r.RequireApproval
}

// ReviewDispatchEnabled reports whether the eval cycle should plan review
// kicks. It mirrors the planner's own gate with EffectiveFanOut folded in, so
// the planner and the merge gate cannot disagree about whether reviews run.
func (r ReviewConfig) ReviewDispatchEnabled() bool {
	return r.RequireApproval && r.EffectiveFanOut()
}

// reviewFanOutImpliedLogOnce keeps the warning to one line per process across
// boot and every reload.
var reviewFanOutImpliedLogOnce sync.Once

// ImplyReviewFanOut turns fan-out on for a config that enforces review without
// it and logs one prominent warning naming the keys. It returns true when it
// changed the resolved config. The literal YAML is untouched; every consumer
// of the resolved config sees FanOut=true for this process.
func (c *Config) ImplyReviewFanOut() bool {
	if c == nil || !c.Review.RequireApproval || c.Review.FanOut {
		return false
	}
	c.Review.FanOut = true
	reviewFanOutImpliedLogOnce.Do(func() {
		log.Printf("[config] review.require_approval is on but review.fan_out is off: the merge gate would enforce a verdict that nothing is dispatching reviewers to produce, so the swarm would hold every green head as no-review-bundle forever. Fan-out is implied for this process. Set review.fan_out: true in hive.yaml to make the intent explicit (or turn require_approval off to disable review).")
	})
	return true
}
