package config

import "github.com/hivecommons/hive/pkg/kickoutcome"

// KickNoProgressConfig is `governor.kick_no_progress` (hivecommons/hive#22337).
//
// The governor backs a continuous re-kick off to a cap, but nothing compared
// consecutive kicks: a model that answered the SAME prompt against the SAME
// head with the SAME no-op outcome was re-kicked at the cap forever. With this
// block on (the default), the governor keeps a bounded per-agent ring of
// (prompt hash, head SHA, outcome kind) and, after EscalateAfter identical
// non-progressing outcomes in a row, parks the agent's item needs-human with
// one comment and refuses to re-kick that key until it changes.
type KickNoProgressConfig struct {
	// Enabled turns the ledger on. Absent (nil) means ON; set false to
	// disable the escalation while keeping the rest of the governor
	// unchanged.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// EscalateAfter is how many identical non-progressing outcomes one key
	// may produce before the item is parked. 0 means
	// kickoutcome.DefaultEscalateAfter (3); a negative value disables the
	// ledger, the same as enabled: false.
	EscalateAfter int `yaml:"escalate_after,omitempty" json:"escalate_after,omitempty"`
}

// Effective returns whether the ledger is on and the threshold to use.
func (c KickNoProgressConfig) Effective() (enabled bool, escalateAfter int) {
	enabled = true
	if c.Enabled != nil {
		enabled = *c.Enabled
	}
	if !enabled {
		return false, 0
	}
	switch {
	case c.EscalateAfter < 0:
		enabled = false
		escalateAfter = 0
	case c.EscalateAfter == 0:
		escalateAfter = kickoutcome.DefaultEscalateAfter
	default:
		escalateAfter = c.EscalateAfter
	}
	return enabled, escalateAfter
}

// KickNoProgressEnabled reports the effective switch, for callers that only
// need the boolean.
func (c KickNoProgressConfig) KickNoProgressEnabled() bool {
	enabled, _ := c.Effective()
	return enabled
}
