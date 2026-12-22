package config

import "time"

// ProducerHoldConfig is governor.producer_hold, the persisted state behind
// Drain mode (hivecommons/hive#22459). While Engaged is true, every agent
// whose queue effect is "produces" is paused in every governor mode; Saved
// holds the cadence each of those (mode, agent) pairs had before the first
// engage, so release restores them exactly.
//
// This is runtime state written by the dashboard, not an operator setting:
// the Settings UI edits it only through the Drain toggle. The fields are
// tagged so a restart resumes an engaged hold rather than silently dropping
// it, which is why the values live in hive.yaml alongside the cadences they
// shadow.
type ProducerHoldConfig struct {
	// Engaged reports whether Drain mode is on.
	Engaged bool `yaml:"engaged,omitempty" json:"engaged"`
	// Until is when the hold expires and releases automatically. nil means
	// "until released" (no expiry).
	Until *time.Time `yaml:"until,omitempty" json:"until,omitempty"`
	// Reason is the operator's free-text note, shown in the banner.
	Reason string `yaml:"reason,omitempty" json:"reason,omitempty"`
	// SetBy is the identity that engaged or last updated Drain mode.
	SetBy string `yaml:"set_by,omitempty" json:"set_by,omitempty"`
	// SetAt is when Drain mode was engaged or last updated.
	SetAt *time.Time `yaml:"set_at,omitempty" json:"set_at,omitempty"`
	// Saved is mode -> agent -> the cadence that was in place before the first
	// engage. Empty when not engaged. A second engage must never overwrite it.
	Saved map[string]map[string]Cadence `yaml:"saved,omitempty" json:"saved,omitempty"`
}

// ProducerHoldEngaged reports whether Drain mode is on.
func (g GovernorConfig) ProducerHoldEngaged() bool {
	return g.ProducerHold.Engaged
}

// ProducerHoldExpired reports whether an engaged hold has passed its Until
// at the given time. A hold with no Until never expires.
func (g GovernorConfig) ProducerHoldExpired(now time.Time) bool {
	if !g.ProducerHold.Engaged || g.ProducerHold.Until == nil {
		return false
	}
	return !now.Before(*g.ProducerHold.Until)
}

// ProducerDrainActive reports whether Drain mode is holding producers at now:
// engaged and not past its Until. Every gate that refuses producer work reads
// this rather than Engaged, so a timed hold stops refusing the moment it
// lapses instead of waiting for the next status reconcile to release it
// (hivecommons/hive#26131).
func (g GovernorConfig) ProducerDrainActive(now time.Time) bool {
	return g.ProducerHold.Engaged && !g.ProducerHoldExpired(now)
}

// ProducerHoldSavedCount is the number of (mode, agent) cadences saved by an
// engaged hold, reported to the dashboard so the toggle can show its span.
func (g GovernorConfig) ProducerHoldSavedCount() int {
	n := 0
	for _, agents := range g.ProducerHold.Saved {
		n += len(agents)
	}
	return n
}
