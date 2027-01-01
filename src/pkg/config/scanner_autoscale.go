package config

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Scanner autoscale defaults (hivecommons/hive#21236). The scanner lane is
// the scanner agent's queue-bound replicas: unclaimed stage/010-actionable
// issues are its demand signal, the analogue of the reviewer lane's waiting
// PRs. Every threshold is a config key below with one default here.
const (
	// DefaultScannerAutoscaleMin is the floor of active scanner replicas.
	DefaultScannerAutoscaleMin = 1
	// DefaultScannerAutoscaleMax is the ceiling of active scanner replicas,
	// below the fleet replica cap (max_agent_replicas, default
	// DefaultMaxAgentReplicas) so an opt-in hive does not also raise it.
	DefaultScannerAutoscaleMax = 4
	// DefaultScannerAutoscaleTargetBacklog is how many unclaimed actionable
	// issues may wait per active scanner before the lane is behind.
	DefaultScannerAutoscaleTargetBacklog = 2
	// DefaultScannerAutoscaleScaleUpCycles is how many consecutive behind
	// cycles precede adding a scanner.
	DefaultScannerAutoscaleScaleUpCycles = 2
	// DefaultScannerAutoscaleScaleDownCycles is how many consecutive idle
	// cycles precede draining a scanner; larger than scale-up so a lull does
	// not thrash the lane.
	DefaultScannerAutoscaleScaleDownCycles = 5
	// DefaultScannerAutoscaleCooldown is the minimum gap between scaling
	// actions in either direction.
	DefaultScannerAutoscaleCooldown = 5 * time.Minute
	// DefaultScannerAutoscaleCPUPerScanner is the CPU (cores) one scanner is
	// assumed to need; scale-up is refused when the cgroup cannot carry it.
	DefaultScannerAutoscaleCPUPerScanner = 1.0
	// DefaultScannerAutoscaleMemPerScannerMB is the memory one scanner is
	// assumed to need, in MiB.
	DefaultScannerAutoscaleMemPerScannerMB = 2048
)

// ScannerAutoscaleConfig is scanner.autoscale (hivecommons/hive#21236).
// Opt-in: the zero value keeps the static agents.scanner.replicas behaviour.
//
// When enabled, the scanner lane's base agent is expanded to the
// controller's current target instead of its declared replicas; the declared
// value only seeds the initial count, clamped into [Min, Max]. Dynamic
// replicas are ordinary replicas (scanner-2, scanner-3, …) with the same
// role, prompt, beads dir, scoped token and cadence key family as scanner-2,
// so nothing downstream can tell them apart. Max is capped at the fleet
// replica cap (max_agent_replicas).
type ScannerAutoscaleConfig struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Min     int  `yaml:"min,omitempty" json:"min,omitempty"`
	Max     int  `yaml:"max,omitempty" json:"max,omitempty"`
	// TargetBacklogPerScanner is the unclaimed-issue-per-scanner ratio above
	// which the lane is behind.
	TargetBacklogPerScanner int `yaml:"target_backlog_per_scanner,omitempty" json:"target_backlog_per_scanner,omitempty"`
	// ScaleUpCycles / ScaleDownCycles are the sustained-signal lengths.
	ScaleUpCycles   int `yaml:"scale_up_cycles,omitempty" json:"scale_up_cycles,omitempty"`
	ScaleDownCycles int `yaml:"scale_down_cycles,omitempty" json:"scale_down_cycles,omitempty"`
	// Cooldown is a Go duration string; the minimum gap between actions.
	Cooldown string `yaml:"cooldown,omitempty" json:"cooldown,omitempty"`
	// CPUPerScanner / MemPerScannerMB are the per-scanner resource cost the
	// cgroup guard reserves before adding one.
	CPUPerScanner   float64 `yaml:"cpu_per_scanner,omitempty" json:"cpu_per_scanner,omitempty"`
	MemPerScannerMB int     `yaml:"mem_per_scanner_mb,omitempty" json:"mem_per_scanner_mb,omitempty"`
	// replicaCap is the resolved fleet replica cap (max_agent_replicas,
	// default DefaultMaxAgentReplicas) stamped by Config.stampReplicaCaps on
	// every load, validation and expansion pass, so the band methods below
	// enforce the configured ceiling. Unexported and off the wire.
	replicaCap int `yaml:"-" json:"-"`
}

// fleetReplicaCap is the ceiling this band clamps against: the stamped
// configured cap, or the default when this struct was built without one
// (a hand-built band in a test or preview).
func (a ScannerAutoscaleConfig) fleetReplicaCap() int {
	if a.replicaCap > 0 {
		return a.replicaCap
	}
	return DefaultMaxAgentReplicas
}

// IsZero reports whether the band carries no operator-visible setting. The
// stamped replicaCap is deliberately excluded — yaml's and json's omitempty
// consult this, and a band that only carries the resolved fleet cap must
// stay off the wire exactly as it did before the cap became configurable.
func (a ScannerAutoscaleConfig) IsZero() bool {
	var zero ScannerAutoscaleConfig
	zero.replicaCap = a.replicaCap
	return a == zero
}

// EffectiveMin returns Min or its default.
func (a ScannerAutoscaleConfig) EffectiveMin() int {
	if a.Min > 0 {
		return a.Min
	}
	return DefaultScannerAutoscaleMin
}

// EffectiveMax returns Max or its default, never above the fleet replica cap
// (max_agent_replicas).
func (a ScannerAutoscaleConfig) EffectiveMax() int {
	max := a.Max
	if max <= 0 {
		max = DefaultScannerAutoscaleMax
	}
	if cap := a.fleetReplicaCap(); max > cap {
		max = cap
	}
	if max < a.EffectiveMin() {
		max = a.EffectiveMin()
	}
	return max
}

// EffectiveTargetBacklog returns the per-scanner ratio or its default.
func (a ScannerAutoscaleConfig) EffectiveTargetBacklog() int {
	if a.TargetBacklogPerScanner > 0 {
		return a.TargetBacklogPerScanner
	}
	return DefaultScannerAutoscaleTargetBacklog
}

// EffectiveScaleUpCycles returns the sustained scale-up length or its default.
func (a ScannerAutoscaleConfig) EffectiveScaleUpCycles() int {
	if a.ScaleUpCycles > 0 {
		return a.ScaleUpCycles
	}
	return DefaultScannerAutoscaleScaleUpCycles
}

// EffectiveScaleDownCycles returns the sustained scale-down length or its default.
func (a ScannerAutoscaleConfig) EffectiveScaleDownCycles() int {
	if a.ScaleDownCycles > 0 {
		return a.ScaleDownCycles
	}
	return DefaultScannerAutoscaleScaleDownCycles
}

// EffectiveCooldown parses Cooldown, falling back to the default when unset
// or malformed (Validate rejects malformed values at load).
func (a ScannerAutoscaleConfig) EffectiveCooldown() time.Duration {
	raw := strings.TrimSpace(a.Cooldown)
	if raw == "" {
		return DefaultScannerAutoscaleCooldown
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultScannerAutoscaleCooldown
	}
	return d
}

// EffectiveCPUPerReplica returns the per-scanner CPU reservation.
func (a ScannerAutoscaleConfig) EffectiveCPUPerReplica() float64 {
	if a.CPUPerScanner > 0 {
		return a.CPUPerScanner
	}
	return DefaultScannerAutoscaleCPUPerScanner
}

// EffectiveMemPerReplicaMB returns the per-scanner memory reservation.
func (a ScannerAutoscaleConfig) EffectiveMemPerReplicaMB() int {
	if a.MemPerScannerMB > 0 {
		return a.MemPerScannerMB
	}
	return DefaultScannerAutoscaleMemPerScannerMB
}

// Clamp bounds n into [EffectiveMin, EffectiveMax].
func (a ScannerAutoscaleConfig) Clamp(n int) int {
	if n < a.EffectiveMin() {
		return a.EffectiveMin()
	}
	if n > a.EffectiveMax() {
		return a.EffectiveMax()
	}
	return n
}

// Validate rejects a band that cannot be honoured.
func (a ScannerAutoscaleConfig) Validate() error {
	if !a.Enabled {
		return nil
	}
	if a.Min < 0 || a.Max < 0 {
		return fmt.Errorf("scanner.autoscale: min and max must not be negative")
	}
	if cap := a.fleetReplicaCap(); a.Max > cap {
		return fmt.Errorf("scanner.autoscale: max %d exceeds the replica cap %d", a.Max, cap)
	}
	if a.Min > 0 && a.Max > 0 && a.Min > a.Max {
		return fmt.Errorf("scanner.autoscale: min %d is greater than max %d", a.Min, a.Max)
	}
	if a.TargetBacklogPerScanner < 0 || a.ScaleUpCycles < 0 || a.ScaleDownCycles < 0 || a.MemPerScannerMB < 0 || a.CPUPerScanner < 0 {
		return fmt.Errorf("scanner.autoscale: thresholds must not be negative")
	}
	if raw := strings.TrimSpace(a.Cooldown); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return fmt.Errorf("scanner.autoscale: cooldown %q is not a positive duration (e.g. 5m)", a.Cooldown)
		}
	}
	return nil
}

// ValidateAutoscaleLanes rejects a configuration where both autoscale lanes
// resolve to the same base agent. ExpandAgentReplicas would otherwise let
// the reviewer lane win silently and the scanner lane would never scale.
func (c *Config) ValidateAutoscaleLanes() error {
	if c == nil || !c.Review.Reviewers.Autoscale.Enabled || !c.Scanner.Autoscale.Enabled {
		return nil
	}
	if rl, sl := c.ReviewerAutoscaleAgent(), c.ScannerAutoscaleAgent(); sl != "" && (rl == sl || c.Review.Reviewers.Autoscale.Agent == sl) {
		return fmt.Errorf("scanner.autoscale: lane agent %q is already the reviewer autoscale lane; the two lanes must scale different agents", sl)
	}
	return nil
}

// ScannerAutoscaleAgent resolves the base agent the scanner lane scales: the
// agent named "scanner" when it is declared, else the first name-sorted
// enabled base agent with role "scanner". Empty when nothing qualifies.
func (c *Config) ScannerAutoscaleAgent() string {
	if c == nil {
		return ""
	}
	if agent, ok := c.Agents["scanner"]; ok && agent.ReplicaOf == "" {
		return "scanner"
	}
	names := make([]string, 0, len(c.Agents))
	for name, agent := range c.Agents {
		if agent.ReplicaOf != "" || !agent.Enabled {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(agent.Role), "scanner") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

// ScannerAutoscaleEnabled reports whether the lane is under autoscale
// control and resolves to a real base agent.
func (c *Config) ScannerAutoscaleEnabled() bool {
	return c != nil && c.Scanner.Autoscale.Enabled && c.ScannerAutoscaleAgent() != ""
}

// scannerAutoscaleReplicaCount is the replica count ExpandAgentReplicas
// materialises for the scanner lane: the controller's current target when it
// has set one, else the declared replicas clamped into the band.
func (c *Config) scannerAutoscaleReplicaCount(declared int) int {
	a := c.Scanner.Autoscale
	if c.ScannerAutoscaleActive > 0 {
		return a.Clamp(c.ScannerAutoscaleActive)
	}
	return a.Clamp(normalizeReplicaCount(declared))
}

// SetScannerAutoscaleActive records the controller's target replica count
// and re-expands agents so the lane materialises it. It is the single write
// path for ScannerAutoscaleActive.
func (c *Config) SetScannerAutoscaleActive(n int) error {
	if c == nil {
		return nil
	}
	c.ScannerAutoscaleActive = c.Scanner.Autoscale.Clamp(n)
	return c.ExpandAgentReplicas()
}

// ScannerAutoscaleReplicas lists the lane's current agent names in replica
// order (base first), or nil when autoscale is off.
func (c *Config) ScannerAutoscaleReplicas() []string {
	if !c.ScannerAutoscaleEnabled() {
		return nil
	}
	base := c.ScannerAutoscaleAgent()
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
