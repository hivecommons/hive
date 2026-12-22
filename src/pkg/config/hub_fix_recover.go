package config

import (
	"fmt"
	"time"
)

// hub.fix_recover_max_requeues, hub.fix_recover_interval_s and
// hub.rework_author_first_refusal_s — the settings that pace PR-rework
// hand-outs to contributor relays (hivecommons/hive#26249).
//
// A PR returned to its contributor (stage 072) reaches a relay through the
// fix queue, which is refilled by the stage entry nudge and by the recovery
// requeue at each task boundary (contribute_fix_recover.go). Those hand-outs
// used to be paced by compile-time constants only: once a head had spent its
// three requeues the queue stayed empty for it until the stage engine's
// re-nudge (72h by default) while the role-work lane kept offering the same
// row, so idle relay scanners sat beside unclaimed rework they were allowed
// to do. The limits are named settings now: the requeue budget and its
// spacing, and the window in which the author's own workers get sole refusal
// on returned work before another contributor's scanner may take it over.
const (
	// DefaultFixRecoverMaxRequeues is the requeue budget per PR head when
	// hub.fix_recover_max_requeues is unset: 3, the value the constant
	// carried before the setting existed.
	DefaultFixRecoverMaxRequeues = 3

	// MinFixRecoverIntervalS and MaxFixRecoverIntervalS are the accepted
	// bounds of hub.fix_recover_interval_s. Below a minute, every relay
	// ready would re-offer a refused head; above a day the pacing stops
	// being a dial and becomes the stage engine's re-nudge.
	MinFixRecoverIntervalS = 60
	MaxFixRecoverIntervalS = 24 * 60 * 60

	// DefaultFixRecoverInterval is the spacing when
	// hub.fix_recover_interval_s is unset: 15 minutes, the value the
	// constant carried before the setting existed.
	DefaultFixRecoverInterval = 15 * time.Minute

	// DefaultReworkAuthorFirstRefusal is the window when
	// hub.rework_author_first_refusal_s is unset: 30 minutes after a PR is
	// returned, its author's own relays get sole refusal before another
	// contributor's scanner may take the rework over.
	DefaultReworkAuthorFirstRefusal = 30 * time.Minute

	// MinReworkAuthorFirstRefusalS and MaxReworkAuthorFirstRefusalS are the
	// accepted bounds of a configured window (an explicit 0 turns it off).
	MinReworkAuthorFirstRefusalS = 60
	MaxReworkAuthorFirstRefusalS = 24 * 60 * 60
)

// EffectiveFixRecoverMaxRequeues resolves hub.fix_recover_max_requeues:
// 0 or negative means DefaultFixRecoverMaxRequeues, any other value is used
// as configured so an operator can keep a head flowing to relays for as
// long as the lane keeps offering it.
func (h HubConfig) EffectiveFixRecoverMaxRequeues() int {
	if h.FixRecoverMaxRequeues <= 0 {
		return DefaultFixRecoverMaxRequeues
	}
	return h.FixRecoverMaxRequeues
}

// EffectiveFixRecoverInterval resolves hub.fix_recover_interval_s: 0 means
// DefaultFixRecoverInterval and any other value is clamped into
// [MinFixRecoverIntervalS, MaxFixRecoverIntervalS] seconds so a hand-edited
// config can never produce an unusable spacing at runtime.
func (h HubConfig) EffectiveFixRecoverInterval() time.Duration {
	if h.FixRecoverIntervalS <= 0 {
		return DefaultFixRecoverInterval
	}
	d := time.Duration(h.FixRecoverIntervalS) * time.Second
	if d < MinFixRecoverIntervalS*time.Second {
		return MinFixRecoverIntervalS * time.Second
	}
	if d > MaxFixRecoverIntervalS*time.Second {
		return MaxFixRecoverIntervalS * time.Second
	}
	return d
}

// EffectiveReworkAuthorFirstRefusal resolves
// hub.rework_author_first_refusal_s: nil means
// DefaultReworkAuthorFirstRefusal, an explicit 0 turns the first-refusal
// window off (any relay may take returned work at once, the behaviour before
// the setting existed), and any other value is clamped into
// [MinReworkAuthorFirstRefusalS, MaxReworkAuthorFirstRefusalS] seconds.
func (h HubConfig) EffectiveReworkAuthorFirstRefusal() time.Duration {
	if h.ReworkAuthorFirstRefusalS == nil {
		return DefaultReworkAuthorFirstRefusal
	}
	if *h.ReworkAuthorFirstRefusalS == 0 {
		return 0
	}
	d := time.Duration(*h.ReworkAuthorFirstRefusalS) * time.Second
	if d < MinReworkAuthorFirstRefusalS*time.Second {
		return MinReworkAuthorFirstRefusalS * time.Second
	}
	if d > MaxReworkAuthorFirstRefusalS*time.Second {
		return MaxReworkAuthorFirstRefusalS * time.Second
	}
	return d
}

// ValidateFixRecoverSettings rejects a negative requeue budget, an interval
// outside the documented bounds, or a first-refusal window outside them (the
// explicit 0 opt-out is valid).
func (h HubConfig) ValidateFixRecoverSettings() error {
	if h.FixRecoverMaxRequeues < 0 {
		return fmt.Errorf("hub.fix_recover_max_requeues must not be negative (got %d)", h.FixRecoverMaxRequeues)
	}
	if h.FixRecoverIntervalS < 0 || h.FixRecoverIntervalS > MaxFixRecoverIntervalS {
		return fmt.Errorf("hub.fix_recover_interval_s must be between 0 and %d seconds (0 keeps the default)", MaxFixRecoverIntervalS)
	}
	if h.ReworkAuthorFirstRefusalS != nil {
		if v := *h.ReworkAuthorFirstRefusalS; v < 0 || v > MaxReworkAuthorFirstRefusalS {
			return fmt.Errorf("hub.rework_author_first_refusal_s must be between 0 and %d seconds (0 turns the window off)", MaxReworkAuthorFirstRefusalS)
		}
	}
	return nil
}
