package config

import (
	"strings"
	"time"
)

// Budget pace offload (#24945): when the hive is on pace to run out of its
// inference budget before the period ends, the governor hands hive agent
// roles to eligible contributors, one role per step, and hands them back once
// the pace recovers.

const (
	PaceOffloadOff       = "off"
	PaceOffloadRecommend = "recommend"
	PaceOffloadOn        = "on"

	DefaultPaceOffloadUpperRatio = 1.2
	DefaultPaceOffloadLowerRatio = 1.0
	DefaultPaceOffloadMaxRoles   = 2
	DefaultPaceOffloadMinStep    = 30 * time.Minute
)

// PaceOffloadPolicy is governor.budget.pace_offload_policy. Zero values fall
// back to the defaults above, so an empty block keeps today's behaviour.
type PaceOffloadPolicy struct {
	// UpperRatio: offload a role while actual / expected spend is above it.
	UpperRatio float64 `yaml:"upper_ratio,omitempty" json:"upper_ratio,omitempty"`
	// LowerRatio: hand roles back once the pace is below it. Kept below
	// UpperRatio so the governor does not flap between the two.
	LowerRatio float64 `yaml:"lower_ratio,omitempty" json:"lower_ratio,omitempty"`
	// MaxRoles caps how many roles are offloaded at once.
	MaxRoles int `yaml:"max_roles,omitempty" json:"max_roles,omitempty"`
	// MinStepMinutes is the minimum time between two automatic steps.
	MinStepMinutes int `yaml:"min_step_minutes,omitempty" json:"min_step_minutes,omitempty"`
	// NeverOffload lists roles the owner keeps on the hive.
	NeverOffload []string `yaml:"never_offload,omitempty" json:"never_offload,omitempty"`
	// Stopped is the kill switch: no further automatic steps while true.
	// Offload now / Hand back now still act.
	Stopped bool `yaml:"stopped,omitempty" json:"stopped,omitempty"`
}

// EffectivePaceOffloadMode returns off, recommend or on. Unset and unknown
// values read as recommend, which shows the recommendation without acting.
func (b BudgetConfig) EffectivePaceOffloadMode() string {
	switch strings.ToLower(strings.TrimSpace(b.PaceOffload)) {
	case PaceOffloadOff:
		return PaceOffloadOff
	case PaceOffloadOn:
		return PaceOffloadOn
	default:
		return PaceOffloadRecommend
	}
}

// Effective returns the policy with defaults filled in. A lower ratio at or
// above the upper one falls back to both defaults.
func (p PaceOffloadPolicy) Effective() PaceOffloadPolicy {
	out := p
	out.NeverOffload = append([]string(nil), p.NeverOffload...)
	if out.UpperRatio <= 0 {
		out.UpperRatio = DefaultPaceOffloadUpperRatio
	}
	if out.LowerRatio <= 0 {
		out.LowerRatio = DefaultPaceOffloadLowerRatio
	}
	if out.LowerRatio >= out.UpperRatio {
		out.UpperRatio = DefaultPaceOffloadUpperRatio
		out.LowerRatio = DefaultPaceOffloadLowerRatio
	}
	if out.MaxRoles <= 0 {
		out.MaxRoles = DefaultPaceOffloadMaxRoles
	}
	if out.MinStepMinutes <= 0 {
		out.MinStepMinutes = int(DefaultPaceOffloadMinStep / time.Minute)
	}
	return out
}

// MinStep is MinStepMinutes as a duration.
func (p PaceOffloadPolicy) MinStep() time.Duration {
	return time.Duration(p.MinStepMinutes) * time.Minute
}

// IsNeverOffload reports whether the owner kept role on the hive.
func (p PaceOffloadPolicy) IsNeverOffload(role string) bool {
	for _, r := range p.NeverOffload {
		if strings.EqualFold(strings.TrimSpace(r), strings.TrimSpace(role)) {
			return true
		}
	}
	return false
}
