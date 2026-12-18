package config

import (
	"errors"
	"fmt"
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
	// DefaultPaceOffloadMinElapsedPct is how much of the window (percent)
	// must pass before there is a pace at all.
	DefaultPaceOffloadMinElapsedPct = 5
	// DefaultPaceOffloadMinElapsedFraction is the same as a fraction.
	DefaultPaceOffloadMinElapsedFraction = DefaultPaceOffloadMinElapsedPct / 100.0
	// DefaultPaceOffloadRoleCooldownSteps is how many step cool-downs a
	// handed-back role waits before it is offloaded again automatically.
	DefaultPaceOffloadRoleCooldownSteps = 4
)

// ErrPaceOffloadRatiosInverted rejects a pace_offload_policy whose
// lower_ratio is at or above its upper_ratio when both are set.
var ErrPaceOffloadRatiosInverted = errors.New("governor.budget.pace_offload_policy: lower_ratio must be below upper_ratio")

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
	// MinElapsedPct is how much of the window (percent, 1-99) must pass
	// before there is a pace; earlier the ratio is noise.
	MinElapsedPct int `yaml:"min_elapsed_pct,omitempty" json:"min_elapsed_pct,omitempty"`
	// RoleCooldownSteps is how many step cool-downs a handed-back role waits
	// before it is offloaded again automatically.
	RoleCooldownSteps int `yaml:"role_cooldown_steps,omitempty" json:"role_cooldown_steps,omitempty"`
}

// EffectivePaceOffloadMode returns off, recommend or on. Unset and unknown
// values read as recommend, which shows the recommendation without acting.
func (b BudgetConfig) EffectivePaceOffloadMode() string {
	return NormalizePaceOffloadMode(b.PaceOffload)
}

// NormalizePaceOffloadMode returns off, recommend or on for a configured
// mode; unset and unknown values read as recommend.
func NormalizePaceOffloadMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case PaceOffloadOff:
		return PaceOffloadOff
	case PaceOffloadOn:
		return PaceOffloadOn
	default:
		return PaceOffloadRecommend
	}
}

// Effective returns the policy with defaults filled in. When only one ratio
// is set and the default for the other would put the band out of order, the
// unset side moves to keep the default band's proportion around the one the
// operator set, which is kept. Both set and inverted is rejected by Validate;
// should it reach here anyway, both fall back to the defaults.
func (p PaceOffloadPolicy) Effective() PaceOffloadPolicy {
	out := p
	out.NeverOffload = append([]string(nil), p.NeverOffload...)
	upperSet, lowerSet := p.UpperRatio > 0, p.LowerRatio > 0
	if !upperSet {
		out.UpperRatio = DefaultPaceOffloadUpperRatio
	}
	if !lowerSet {
		out.LowerRatio = DefaultPaceOffloadLowerRatio
	}
	if out.LowerRatio >= out.UpperRatio {
		const band = DefaultPaceOffloadLowerRatio / DefaultPaceOffloadUpperRatio
		switch {
		case upperSet && !lowerSet:
			out.LowerRatio = out.UpperRatio * band
		case lowerSet && !upperSet:
			out.UpperRatio = out.LowerRatio / band
		default:
			out.UpperRatio = DefaultPaceOffloadUpperRatio
			out.LowerRatio = DefaultPaceOffloadLowerRatio
		}
	}
	if out.MinElapsedPct <= 0 || out.MinElapsedPct >= 100 {
		out.MinElapsedPct = DefaultPaceOffloadMinElapsedPct
	}
	if out.RoleCooldownSteps <= 0 {
		out.RoleCooldownSteps = DefaultPaceOffloadRoleCooldownSteps
	}
	if out.MaxRoles <= 0 {
		out.MaxRoles = DefaultPaceOffloadMaxRoles
	}
	if out.MinStepMinutes <= 0 {
		out.MinStepMinutes = int(DefaultPaceOffloadMinStep / time.Minute)
	}
	return out
}

// Validate rejects a policy that cannot mean what the operator wrote.
func (p PaceOffloadPolicy) Validate() error {
	if p.UpperRatio < 0 || p.LowerRatio < 0 {
		return fmt.Errorf("governor.budget.pace_offload_policy: upper_ratio and lower_ratio must be 0 (default) or positive")
	}
	if p.UpperRatio > 0 && p.LowerRatio > 0 && p.LowerRatio >= p.UpperRatio {
		return fmt.Errorf("%w (lower_ratio %g, upper_ratio %g)", ErrPaceOffloadRatiosInverted, p.LowerRatio, p.UpperRatio)
	}
	if p.MinElapsedPct < 0 || p.MinElapsedPct >= 100 {
		return fmt.Errorf("governor.budget.pace_offload_policy.min_elapsed_pct must be 0 (default %d) to 99, got %d", DefaultPaceOffloadMinElapsedPct, p.MinElapsedPct)
	}
	if p.RoleCooldownSteps < 0 {
		return fmt.Errorf("governor.budget.pace_offload_policy.role_cooldown_steps must be 0 (default %d) or greater, got %d", DefaultPaceOffloadRoleCooldownSteps, p.RoleCooldownSteps)
	}
	return nil
}

// MinElapsedFraction is MinElapsedPct as a fraction of the window.
func (p PaceOffloadPolicy) MinElapsedFraction() float64 {
	return float64(p.Effective().MinElapsedPct) / 100
}

// MinStep is the effective MinStepMinutes as a duration, so an unset
// value reads as the default, like MinElapsedFraction.
func (p PaceOffloadPolicy) MinStep() time.Duration {
	return time.Duration(p.Effective().MinStepMinutes) * time.Minute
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
