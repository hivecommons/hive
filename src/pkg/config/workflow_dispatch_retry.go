package config

import (
	"fmt"
	"time"
)

// How often a workflow hand-off that was not started is made again
// (hivecommons/hive#18749, hivecommons/hive#20877).
//
//	workflow:
//	  dispatch:
//	    handoff_retry:
//	      max_attempts: 3        # hand-offs of one item and state in all, the first included
//	      cooldown_s: 1800       # wait before handing it back to the same agent; doubles per attempt
//	      max_cooldown_s: 14400  # the doubling stops here
//
// A hand-off that was not started goes at once to a different agent that
// qualifies. When no other agent qualifies it goes back to the same agent
// once the cooldown has passed, never while the agent is paused or the item
// carries a hold or needs-human label. When max_attempts hand-offs were not
// started, the item is labeled needs-human with one comment and waits for
// the owner's "Send to <profile>", which starts the count over.

// Defaults and bounds of workflow.dispatch.handoff_retry.
const (
	// DefaultWorkflowHandoffMaxAttempts is max_attempts when unset: the
	// first hand-off and two retries.
	DefaultWorkflowHandoffMaxAttempts = 3
	// MaxWorkflowHandoffMaxAttempts bounds max_attempts, so a typo cannot
	// keep an item cycling through an agent that never acts.
	MaxWorkflowHandoffMaxAttempts = 10
	// DefaultWorkflowHandoffCooldown is cooldown_s when unset.
	DefaultWorkflowHandoffCooldown = 30 * time.Minute
	// DefaultWorkflowHandoffMaxCooldown is max_cooldown_s when unset.
	DefaultWorkflowHandoffMaxCooldown = 4 * time.Hour
	// MaxWorkflowHandoffCooldown bounds both cooldown settings.
	MaxWorkflowHandoffCooldown = 7 * 24 * time.Hour
)

// WorkflowHandoffRetryConfig is the `workflow.dispatch.handoff_retry:` block.
// A zero or negative field takes its default.
type WorkflowHandoffRetryConfig struct {
	// MaxAttempts bounds the hand-offs of one item and state, the first
	// included (default DefaultWorkflowHandoffMaxAttempts).
	MaxAttempts int `yaml:"max_attempts,omitempty" json:"max_attempts,omitempty"`
	// CooldownS is how long, in seconds, after a hand-off was found not
	// started the item goes back to the same agent when no other agent
	// qualifies. It doubles with every attempt already made (default
	// DefaultWorkflowHandoffCooldown).
	CooldownS int `yaml:"cooldown_s,omitempty" json:"cooldown_s,omitempty"`
	// MaxCooldownS caps the doubled cooldown, in seconds (default
	// DefaultWorkflowHandoffMaxCooldown).
	MaxCooldownS int `yaml:"max_cooldown_s,omitempty" json:"max_cooldown_s,omitempty"`
}

// EffectiveMaxAttempts is MaxAttempts with its default and bound applied.
func (r WorkflowHandoffRetryConfig) EffectiveMaxAttempts() int {
	switch {
	case r.MaxAttempts <= 0:
		return DefaultWorkflowHandoffMaxAttempts
	case r.MaxAttempts > MaxWorkflowHandoffMaxAttempts:
		return MaxWorkflowHandoffMaxAttempts
	}
	return r.MaxAttempts
}

// EffectiveCooldown is CooldownS with its default and bound applied.
func (r WorkflowHandoffRetryConfig) EffectiveCooldown() time.Duration {
	return boundedHandoffCooldown(r.CooldownS, DefaultWorkflowHandoffCooldown)
}

// EffectiveMaxCooldown is MaxCooldownS with its default and bound applied,
// never below the cooldown itself.
func (r WorkflowHandoffRetryConfig) EffectiveMaxCooldown() time.Duration {
	m := boundedHandoffCooldown(r.MaxCooldownS, DefaultWorkflowHandoffMaxCooldown)
	if c := r.EffectiveCooldown(); m < c {
		return c
	}
	return m
}

func boundedHandoffCooldown(seconds int, def time.Duration) time.Duration {
	if seconds <= 0 {
		return def
	}
	d := time.Duration(seconds) * time.Second
	if d > MaxWorkflowHandoffCooldown {
		return MaxWorkflowHandoffCooldown
	}
	return d
}

// Validate refuses values outside the bounds; zero means "the default".
func (r WorkflowHandoffRetryConfig) Validate() error {
	maxCooldownS := int(MaxWorkflowHandoffCooldown / time.Second)
	switch {
	case r.MaxAttempts < 0 || r.MaxAttempts > MaxWorkflowHandoffMaxAttempts:
		return fmt.Errorf("workflow.dispatch.handoff_retry.max_attempts must be 0 (default %d) to %d", DefaultWorkflowHandoffMaxAttempts, MaxWorkflowHandoffMaxAttempts)
	case r.CooldownS < 0 || r.CooldownS > maxCooldownS:
		return fmt.Errorf("workflow.dispatch.handoff_retry.cooldown_s must be 0 (default %d) to %d", int(DefaultWorkflowHandoffCooldown/time.Second), maxCooldownS)
	case r.MaxCooldownS < 0 || r.MaxCooldownS > maxCooldownS:
		return fmt.Errorf("workflow.dispatch.handoff_retry.max_cooldown_s must be 0 (default %d) to %d", int(DefaultWorkflowHandoffMaxCooldown/time.Second), maxCooldownS)
	}
	return nil
}

// WorkflowHandoffRetry returns workflow.dispatch.handoff_retry as configured
// (zero fields mean the defaults; read the Effective* methods).
func (c *Config) WorkflowHandoffRetry() WorkflowHandoffRetryConfig {
	if c == nil {
		return WorkflowHandoffRetryConfig{}
	}
	workflowDispatchMu.RLock()
	defer workflowDispatchMu.RUnlock()
	if c.Workflow.Dispatch.HandoffRetry == nil {
		return WorkflowHandoffRetryConfig{}
	}
	return *c.Workflow.Dispatch.HandoffRetry
}

// WorkflowHandoffRetryFor is handoff_retry for the hand-offs of workflow (a
// bare name or name@version): each field its workflow.per_workflow entry
// sets, the hive's value for every other one (hivecommons/hive#28680). Like
// the hive's block, a value out of bounds is clamped by the Effective*
// methods rather than failing the config.
func (c *Config) WorkflowHandoffRetryFor(workflow string) WorkflowHandoffRetryConfig {
	r := c.WorkflowHandoffRetry()
	if c == nil {
		return r
	}
	o := c.Workflow.override(workflow).HandoffRetry
	if o == nil {
		return r
	}
	if o.MaxAttempts > 0 {
		r.MaxAttempts = o.MaxAttempts
	}
	if o.CooldownS > 0 {
		r.CooldownS = o.CooldownS
	}
	if o.MaxCooldownS > 0 {
		r.MaxCooldownS = o.MaxCooldownS
	}
	return r
}

// SetWorkflowHandoffRetry replaces workflow.dispatch.handoff_retry after
// validating it; all-zero clears the block back to the defaults. It reports
// whether anything changed; the caller saves the config.
func (c *Config) SetWorkflowHandoffRetry(r WorkflowHandoffRetryConfig) (bool, error) {
	if c == nil {
		return false, fmt.Errorf("nil config")
	}
	if err := r.Validate(); err != nil {
		return false, err
	}
	workflowDispatchMu.Lock()
	defer workflowDispatchMu.Unlock()
	var cur WorkflowHandoffRetryConfig
	if c.Workflow.Dispatch.HandoffRetry != nil {
		cur = *c.Workflow.Dispatch.HandoffRetry
	}
	if cur == r {
		return false, nil
	}
	// Copy on write, like the profiles map: a config save marshals the
	// block without this lock.
	if r == (WorkflowHandoffRetryConfig{}) {
		c.Workflow.Dispatch.HandoffRetry = nil
		return true, nil
	}
	next := r
	c.Workflow.Dispatch.HandoffRetry = &next
	return true, nil
}
