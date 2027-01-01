package config

import (
	"fmt"
	"strings"
	"time"
)

// Reviewer autoscale defaults (hivecommons/hive#14685). Every threshold the
// controller consults is either one of these or a config key below, so there
// is one place to read when asking "why did the lane grow?".
const (
	// DefaultReviewerAutoscaleMin is the floor of active reviewer replicas.
	DefaultReviewerAutoscaleMin = 1
	// DefaultReviewerAutoscaleMax is the ceiling of active reviewer replicas.
	// It is below the fleet replica cap (max_agent_replicas, default
	// DefaultMaxAgentReplicas) so a hive that opts in gets a safe band
	// without also raising the fleet-wide cap.
	DefaultReviewerAutoscaleMax = 4
	// DefaultReviewerAutoscaleTargetBacklog is how many PRs may wait per
	// active reviewer before the lane is considered behind.
	DefaultReviewerAutoscaleTargetBacklog = 2
	// DefaultReviewerAutoscaleScaleUpCycles is how many consecutive cycles
	// the lane must be behind before a reviewer is added. Small on purpose:
	// a backlog costs merge latency every cycle it persists.
	DefaultReviewerAutoscaleScaleUpCycles = 2
	// DefaultReviewerAutoscaleScaleDownCycles is how many consecutive idle
	// cycles precede retiring a reviewer. Larger than scale-up so a lull
	// between pushes does not thrash the lane.
	DefaultReviewerAutoscaleScaleDownCycles = 5
	// DefaultReviewerAutoscaleCooldown is the minimum gap between two
	// scaling actions in either direction.
	DefaultReviewerAutoscaleCooldown = 5 * time.Minute
	// DefaultReviewerAutoscaleCPUPerReviewer is the CPU (cores) one reviewer
	// is assumed to need; scale-up is refused when the cgroup cannot carry it.
	DefaultReviewerAutoscaleCPUPerReviewer = 1.0
	// DefaultReviewerAutoscaleMemPerReviewerMB is the memory one reviewer is
	// assumed to need, in MiB.
	DefaultReviewerAutoscaleMemPerReviewerMB = 2048
)

// ReviewersConfig groups settings about the reviewer agents themselves (as
// opposed to what they review). Lives under review.reviewers.
type ReviewersConfig struct {
	// Autoscale lets the reviewer lane grow and shrink with the review
	// backlog instead of running a fixed replica count.
	Autoscale ReviewerAutoscaleConfig `yaml:"autoscale,omitempty" json:"autoscale,omitzero"`
}

// IsZero reports whether the block carries no operator-visible setting, so a
// stamped-but-unconfigured autoscale band keeps the block off the wire
// (yaml/json omitempty consult this).
func (c ReviewersConfig) IsZero() bool { return c.Autoscale.IsZero() }

// ReviewerAutoscaleConfig is review.reviewers.autoscale
// (hivecommons/hive#14685). Opt-in: the zero value keeps the static
// agents.<reviewer>.replicas behaviour.
//
// When enabled, the lane's base agent (Agent, or the first agent the review
// swarm dispatches to; see ReviewerAutoscaleLane) is expanded to the
// controller's current target instead of its declared replicas; the declared
// value only seeds the initial count, clamped into [Min, Max]. Dynamic
// replicas are ordinary replicas — reviewer-3, reviewer-4 — with the same
// role, prompt, beads dir, scoped token and cadence key family as
// reviewer-2, so nothing downstream can tell them apart.
type ReviewerAutoscaleConfig struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Agent names the base reviewer agent that scales. It must be one the
	// review swarm dispatches to, because the swarm's backlog is what the
	// lane is sized against. Empty picks the first entry of
	// review.reviewer_agents that qualifies, else (with no list) the first
	// name-sorted agent the swarm's keyword rule admits; see
	// ReviewerAutoscaleLane.
	Agent string `yaml:"agent,omitempty" json:"agent,omitempty"`
	Min   int    `yaml:"min,omitempty" json:"min,omitempty"`
	Max   int    `yaml:"max,omitempty" json:"max,omitempty"`
	// TargetBacklogPerReviewer is the waiting-PRs-per-reviewer ratio above
	// which the lane is behind.
	TargetBacklogPerReviewer int `yaml:"target_backlog_per_reviewer,omitempty" json:"target_backlog_per_reviewer,omitempty"`
	// ScaleUpCycles / ScaleDownCycles are the sustained-signal lengths.
	ScaleUpCycles   int `yaml:"scale_up_cycles,omitempty" json:"scale_up_cycles,omitempty"`
	ScaleDownCycles int `yaml:"scale_down_cycles,omitempty" json:"scale_down_cycles,omitempty"`
	// Cooldown is a Go duration string; the minimum gap between actions.
	Cooldown string `yaml:"cooldown,omitempty" json:"cooldown,omitempty"`
	// CPUPerReviewer / MemPerReviewerMB are the per-reviewer resource cost
	// the cgroup guard reserves before adding one.
	CPUPerReviewer   float64 `yaml:"cpu_per_reviewer,omitempty" json:"cpu_per_reviewer,omitempty"`
	MemPerReviewerMB int     `yaml:"mem_per_reviewer_mb,omitempty" json:"mem_per_reviewer_mb,omitempty"`
	// FlowAdded is how many reviewers the Flow panel's Auto added above Max
	// (hivecommons/hive#28692, plan step 3, with
	// governor.flow_balance.bounds.reviewers on). The hive writes it, one at
	// a time, and takes them back one at a time when no change waits for a
	// review; the owner's own Max stays as set, and changing Max by hand
	// clears it. EffectiveMax counts it, still never above the fleet replica
	// cap.
	FlowAdded int `yaml:"flow_added,omitempty" json:"flow_added,omitempty"`
	// replicaCap is the resolved fleet replica cap (max_agent_replicas,
	// default DefaultMaxAgentReplicas) stamped by Config.stampReplicaCaps on
	// every load, validation and expansion pass, so the band methods below
	// enforce the configured ceiling. Unexported and off the wire.
	replicaCap int `yaml:"-" json:"-"`
}

// fleetReplicaCap is the ceiling this band clamps against: the stamped
// configured cap, or the default when this struct was built without one
// (a hand-built band in a test or preview).
func (a ReviewerAutoscaleConfig) fleetReplicaCap() int {
	if a.replicaCap > 0 {
		return a.replicaCap
	}
	return DefaultMaxAgentReplicas
}

// IsZero reports whether the band carries no operator-visible setting. The
// stamped replicaCap is deliberately excluded — yaml's and json's omitempty
// consult this, and a band that only carries the resolved fleet cap must
// stay off the wire exactly as it did before the cap became configurable.
func (a ReviewerAutoscaleConfig) IsZero() bool {
	var zero ReviewerAutoscaleConfig
	zero.replicaCap = a.replicaCap
	return a == zero
}

// EffectiveMin returns Min or its default, never above the fleet replica cap
// (max_agent_replicas): EffectiveMax lifts itself to the minimum, and the
// entrypoint provisions replica names only up to the cap.
func (a ReviewerAutoscaleConfig) EffectiveMin() int {
	min := DefaultReviewerAutoscaleMin
	if a.Min > 0 {
		min = a.Min
	}
	if cap := a.fleetReplicaCap(); min > cap {
		min = cap
	}
	return min
}

// EffectiveMax returns Max or its default, with the reviewers the Flow
// panel's Auto added (FlowAdded), never above the fleet replica cap
// (max_agent_replicas).
func (a ReviewerAutoscaleConfig) EffectiveMax() int {
	max := a.Max
	if max <= 0 {
		max = DefaultReviewerAutoscaleMax
	}
	if a.FlowAdded > 0 {
		max += a.FlowAdded
	}
	if cap := a.fleetReplicaCap(); max > cap {
		max = cap
	}
	if max < a.EffectiveMin() {
		max = a.EffectiveMin()
	}
	return max
}

// SetMaxByHand sets Max the way a save through the dashboard does
// (PUT /api/config/review): a value that differs from the running one is a
// person's decision and wins over the reviewers the Flow panel's Auto added
// above it (FlowAdded, hivecommons/hive#28692), so Auto starts from the
// owner's number again; saving the same maximum changes nothing.
func (a *ReviewerAutoscaleConfig) SetMaxByHand(max int) {
	if max != a.Max {
		a.FlowAdded = 0
	}
	a.Max = max
}

// EffectiveTargetBacklogPerReviewer returns the ratio or its default.
func (a ReviewerAutoscaleConfig) EffectiveTargetBacklogPerReviewer() int {
	if a.TargetBacklogPerReviewer > 0 {
		return a.TargetBacklogPerReviewer
	}
	return DefaultReviewerAutoscaleTargetBacklog
}

// EffectiveTargetBacklog is the lane-generic spelling of
// EffectiveTargetBacklogPerReviewer (pkg/review/autoscale.Band).
func (a ReviewerAutoscaleConfig) EffectiveTargetBacklog() int {
	return a.EffectiveTargetBacklogPerReviewer()
}

// EffectiveCPUPerReplica is the lane-generic spelling of
// EffectiveCPUPerReviewer.
func (a ReviewerAutoscaleConfig) EffectiveCPUPerReplica() float64 {
	return a.EffectiveCPUPerReviewer()
}

// EffectiveMemPerReplicaMB is the lane-generic spelling of
// EffectiveMemPerReviewerMB.
func (a ReviewerAutoscaleConfig) EffectiveMemPerReplicaMB() int {
	return a.EffectiveMemPerReviewerMB()
}

// EffectiveScaleUpCycles returns the sustained scale-up length or its default.
func (a ReviewerAutoscaleConfig) EffectiveScaleUpCycles() int {
	if a.ScaleUpCycles > 0 {
		return a.ScaleUpCycles
	}
	return DefaultReviewerAutoscaleScaleUpCycles
}

// EffectiveScaleDownCycles returns the sustained scale-down length or its default.
func (a ReviewerAutoscaleConfig) EffectiveScaleDownCycles() int {
	if a.ScaleDownCycles > 0 {
		return a.ScaleDownCycles
	}
	return DefaultReviewerAutoscaleScaleDownCycles
}

// EffectiveCooldown parses Cooldown, falling back to the default when unset
// or malformed (Validate rejects malformed values at load).
func (a ReviewerAutoscaleConfig) EffectiveCooldown() time.Duration {
	raw := strings.TrimSpace(a.Cooldown)
	if raw == "" {
		return DefaultReviewerAutoscaleCooldown
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultReviewerAutoscaleCooldown
	}
	return d
}

// EffectiveCPUPerReviewer returns the per-reviewer CPU reservation.
func (a ReviewerAutoscaleConfig) EffectiveCPUPerReviewer() float64 {
	if a.CPUPerReviewer > 0 {
		return a.CPUPerReviewer
	}
	return DefaultReviewerAutoscaleCPUPerReviewer
}

// EffectiveMemPerReviewerMB returns the per-reviewer memory reservation.
func (a ReviewerAutoscaleConfig) EffectiveMemPerReviewerMB() int {
	if a.MemPerReviewerMB > 0 {
		return a.MemPerReviewerMB
	}
	return DefaultReviewerAutoscaleMemPerReviewerMB
}

// Clamp bounds n into [EffectiveMin, EffectiveMax].
func (a ReviewerAutoscaleConfig) Clamp(n int) int {
	if n < a.EffectiveMin() {
		return a.EffectiveMin()
	}
	if n > a.EffectiveMax() {
		return a.EffectiveMax()
	}
	return n
}

// Validate rejects a band that cannot be honoured.
func (a ReviewerAutoscaleConfig) Validate() error {
	if !a.Enabled {
		return nil
	}
	if a.Min < 0 || a.Max < 0 {
		return fmt.Errorf("review.reviewers.autoscale: min and max must not be negative")
	}
	if cap := a.fleetReplicaCap(); a.Max > cap {
		return fmt.Errorf("review.reviewers.autoscale: max %d exceeds the replica cap %d", a.Max, cap)
	}
	if a.Min > 0 && a.Max > 0 && a.Min > a.Max {
		return fmt.Errorf("review.reviewers.autoscale: min %d is greater than max %d", a.Min, a.Max)
	}
	if a.FlowAdded < 0 {
		return fmt.Errorf("review.reviewers.autoscale: flow_added must not be negative")
	}
	if a.TargetBacklogPerReviewer < 0 || a.ScaleUpCycles < 0 || a.ScaleDownCycles < 0 || a.MemPerReviewerMB < 0 || a.CPUPerReviewer < 0 {
		return fmt.Errorf("review.reviewers.autoscale: thresholds must not be negative")
	}
	if raw := strings.TrimSpace(a.Cooldown); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return fmt.Errorf("review.reviewers.autoscale: cooldown %q is not a positive duration (e.g. 5m)", a.Cooldown)
		}
	}
	return nil
}

// ReviewerAutoscaleEnabled reports whether the lane is under autoscale
// control and resolves to a base agent the review swarm dispatches to.
func (c *Config) ReviewerAutoscaleEnabled() bool {
	return c != nil && c.Review.Reviewers.Autoscale.Enabled && c.ReviewerAutoscaleAgent() != ""
}

// reviewerAutoscaleReplicaCount is the replica count ExpandAgentReplicas
// materialises for the autoscaled lane: the controller's current target when
// it has set one for this lane, else the declared replicas clamped into the
// band. A target set for another agent is ignored: it counted that agent's
// reviewers, so a lane that has just become the autoscaled one starts from
// its own declared count.
func (c *Config) reviewerAutoscaleReplicaCount(lane string, declared int) int {
	a := c.Review.Reviewers.Autoscale
	if c.ReviewerAutoscaleActive > 0 && c.ReviewerAutoscaleActiveAgent == lane {
		return a.Clamp(c.ReviewerAutoscaleActive)
	}
	return a.Clamp(normalizeReplicaCount(declared))
}

// SetReviewerAutoscaleActive records the controller's target replica count
// for the lane that resolves now and re-expands agents so the lane
// materialises it.
func (c *Config) SetReviewerAutoscaleActive(n int) error {
	if c == nil {
		return nil
	}
	c.ReviewerAutoscaleActive = c.Review.Reviewers.Autoscale.Clamp(n)
	c.ReviewerAutoscaleActiveAgent = c.ReviewerAutoscaleAgent()
	return c.ExpandAgentReplicas()
}

// ResetReviewerAutoscaleActive forgets the controller's target and
// re-expands agents: every agent is back on its declared replicas, and the
// lane that resolves now (if any) on its declared replicas clamped into the
// band. The autoscaler calls it when the lane is turned on, turned off or
// moved to another agent, so no lane keeps a count that was set for another.
func (c *Config) ResetReviewerAutoscaleActive() error {
	if c == nil {
		return nil
	}
	c.ReviewerAutoscaleActive = 0
	c.ReviewerAutoscaleActiveAgent = ""
	return c.ExpandAgentReplicas()
}

// ReviewerAutoscaleReplicas lists the lane's current agent names in replica
// order (base first), or nil when autoscale is off.
func (c *Config) ReviewerAutoscaleReplicas() []string {
	if !c.ReviewerAutoscaleEnabled() {
		return nil
	}
	base := c.ReviewerAutoscaleAgent()
	out := []string{base}
	count := c.Agents[base].ReplicaCount
	for i := 2; i <= count; i++ {
		name := replicaAgentName(base, i)
		if _, ok := c.Agents[name]; ok {
			out = append(out, name)
		}
	}
	return out
}
