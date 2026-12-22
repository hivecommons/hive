package config

import (
	"strings"
	"time"
)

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

// DefaultDrainExemptRoles are the roles Drain mode never holds when
// governor.drain_exempt_roles is not set (hivecommons/hive#26131). brainstorm
// is exempt by the owner's decision: it is advisory, runs on demand, and is
// left available while the backlog drains.
var DefaultDrainExemptRoles = []string{"brainstorm"}

// EffectiveDrainExemptRoles is the Drain mode exempt list in force: the
// configured governor.drain_exempt_roles, lower-cased and trimmed, or
// DefaultDrainExemptRoles when the key is absent. A configured list REPLACES
// the default, so an explicit empty list exempts nothing.
func (g GovernorConfig) EffectiveDrainExemptRoles() []string {
	if g.DrainExemptRoles == nil {
		return append([]string(nil), DefaultDrainExemptRoles...)
	}
	out := make([]string, 0, len(*g.DrainExemptRoles))
	for _, r := range *g.DrainExemptRoles {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// DrainExempt reports whether Drain mode never holds name. name is matched as
// given, as its base agent (a replica inherits its base's exemption) and as
// the agent's configured role, so `brainstorm`, `brainstorm-2` and an agent
// whose role is brainstorm are all exempt. The exemption is explicit: it wins
// over the queue-effect class, including a queue_effect override that calls
// the agent a producer.
func (c *Config) DrainExempt(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	keys := []string{name}
	var gov GovernorConfig
	if c != nil {
		gov = c.Governor
		if base := strings.ToLower(c.BaseAgentName(name)); base != "" && base != name {
			keys = append(keys, base)
		}
		if ac, ok := c.Agents[name]; ok {
			if role := strings.ToLower(strings.TrimSpace(ac.Role)); role != "" {
				keys = append(keys, role)
			}
		}
	}
	for _, exempt := range gov.EffectiveDrainExemptRoles() {
		for _, k := range keys {
			if k == exempt {
				return true
			}
		}
	}
	return false
}

// DrainHoldsAgent reports whether Drain mode holds name while it is active:
// its queue effect is `produces` and it is not exempt. It says nothing about
// whether Drain mode is active; pair it with ProducerDrainActive.
func (c *Config) DrainHoldsAgent(name string) bool {
	return !c.DrainExempt(name) && c.AgentQueueEffect(name) == QueueEffectProduces
}
