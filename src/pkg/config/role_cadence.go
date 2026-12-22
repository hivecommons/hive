package config

import (
	"fmt"
	"strings"
)

// The governor's cadence for a ROLE, whoever runs it (hivecommons/hive#26195).
//
// The governor paces the hive's own agents by cadence per mode. A hive agent
// role run outside the pod (a Clanker relay, a scheduled one-shot turn) is
// paced by the same answer: ResolveModeCadence is the resolution chain the
// governor's timer uses, and RoleCadenceForMode applies it to a role, adding
// only what config load cannot do for a role with no agents entry (the mode's
// policies line for its class). Nothing here is specific to producers; which
// classes the cadence is ENFORCED on for Clanker-run roles is
// governor.clanker_cadence_classes.

// IdleModeKey is the governor mode whose cadence entries are the fallback for
// a mode that names no cadence for an agent.
const IdleModeKey = "idle"

// Where a role's effective cadence came from.
const (
	// RoleCadenceSourceMode is a cadence entry for the role in the current
	// mode (governor.modes.<mode>.<role>).
	RoleCadenceSourceMode = "mode_cadence"
	// RoleCadenceSourcePolicy is the current mode's policies line for the
	// role's class (governor.modes.<mode>.policies.<class>).
	RoleCadenceSourcePolicy = "mode_policy"
	// RoleCadenceSourceIdle is the idle mode's cadence entry, used because
	// the current mode names none.
	RoleCadenceSourceIdle = "idle_cadence"
	// RoleCadenceSourceIdlePolicy is the idle mode's policies line for the
	// role's class, used because the current mode names none.
	RoleCadenceSourceIdlePolicy = "idle_policy"
	// RoleCadenceSourceUnset means no mode names a cadence for the role.
	RoleCadenceSourceUnset = "unset"
)

// cadenceValueOff is the cadence literal that removes an agent from the
// governor's timer. It is a pause for every reader.
const cadenceValueOff = "off"

// ResolveModeCadence is the governor's cadence resolution chain for one agent
// in one mode: the mode's entry for the agent, else for its base agent
// (replicas share a base), else the same lookup in the idle mode. ok is false
// when neither mode names one, which the governor treats as "no timer kicks".
// The governor's own timer calls this, so a role paced through
// RoleCadenceForMode can never be resolved differently from the in-pod agent.
func ResolveModeCadence(modes map[string]ModeConfig, modeName, agentName, baseName string) (Cadence, bool) {
	if c, ok := modeCadenceEntry(modes, modeName, agentName, baseName); ok {
		return c, true
	}
	if modeName == IdleModeKey {
		return "", false
	}
	return modeCadenceEntry(modes, IdleModeKey, agentName, baseName)
}

// modeCadenceEntry is one mode's entry for agentName, else for baseName.
func modeCadenceEntry(modes map[string]ModeConfig, modeName, agentName, baseName string) (Cadence, bool) {
	mode, ok := modes[modeName]
	if !ok {
		return "", false
	}
	if c, ok := mode.Cadences[agentName]; ok {
		return c, true
	}
	if baseName != "" && baseName != agentName {
		if c, ok := mode.Cadences[baseName]; ok {
			return c, true
		}
	}
	return "", false
}

// RoleCadence is the effective cadence of a role in a governor mode.
type RoleCadence struct {
	// Cadence is the resolved value; "" when Source is unset.
	Cadence Cadence
	// Source is one of the RoleCadenceSource values.
	Source string
}

// Set reports whether any mode names a cadence for the role.
func (r RoleCadence) Set() bool { return r.Source != "" && r.Source != RoleCadenceSourceUnset }

// Paused reports whether the cadence holds the role: a pause value or "off".
func (r RoleCadence) Paused() bool {
	if !r.Set() {
		return false
	}
	return r.Cadence.IsPaused() || strings.EqualFold(strings.TrimSpace(r.Cadence.Interval()), cadenceValueOff)
}

// RoleCadenceForMode resolves the cadence the governor gives role in
// modeName. It is ResolveModeCadence with one addition. Config load compiles a
// mode's policies line into a cadence entry for every CONFIGURED agent of
// that class (CompileModePolicies), so for a role with an agents entry the
// chain already sees it. A role with no agents entry (one that only Clankers
// run) has nothing compiled for it, so each mode's policies line for the
// role's class is consulted right after that mode's own entry:
//
//	current mode entry, current mode policy, idle mode entry, idle mode policy
//
// An entry always wins over a policy in the same mode, as it does for an
// in-pod agent.
func (c *Config) RoleCadenceForMode(role, modeName string) RoleCadence {
	role = strings.ToLower(strings.TrimSpace(role))
	modeName = strings.ToLower(strings.TrimSpace(modeName))
	if c == nil || role == "" {
		return RoleCadence{Source: RoleCadenceSourceUnset}
	}
	if modeName == "" {
		modeName = IdleModeKey
	}
	base := c.BaseAgentName(role)
	_, configured := c.Agents[role]
	effect := c.AgentQueueEffect(role)
	lookup := func(mode, entrySource, policySource string) (RoleCadence, bool) {
		if cad, ok := modeCadenceEntry(c.Governor.Modes, mode, role, base); ok {
			source := entrySource
			if m := c.Governor.Modes[mode]; m.CompiledFromPolicy(role) || m.CompiledFromPolicy(base) {
				source = policySource
			}
			return RoleCadence{Cadence: cad, Source: source}, true
		}
		if configured {
			return RoleCadence{}, false
		}
		if cad, ok := modePolicyFor(c.Governor.Modes[mode].Policies, effect); ok {
			return RoleCadence{Cadence: cad, Source: policySource}, true
		}
		return RoleCadence{}, false
	}
	if rc, ok := lookup(modeName, RoleCadenceSourceMode, RoleCadenceSourcePolicy); ok {
		return rc
	}
	if modeName != IdleModeKey {
		if rc, ok := lookup(IdleModeKey, RoleCadenceSourceIdle, RoleCadenceSourceIdlePolicy); ok {
			return rc
		}
	}
	return RoleCadence{Source: RoleCadenceSourceUnset}
}

// DefaultClankerCadenceClasses are the queue-effect classes whose Clanker-run
// roles follow the governor's cadence when governor.clanker_cadence_classes
// is not set: producers only. Drainers and checkers are not paced, because
// their work is bounded by the queue rather than by a timer.
var DefaultClankerCadenceClasses = []string{QueueEffectProduces}

// EffectiveClankerCadenceClasses is the class list in force: the configured
// governor.clanker_cadence_classes, normalised, or
// DefaultClankerCadenceClasses when the key is absent. A configured list
// REPLACES the default, so an explicit empty list turns the gate off.
func (g GovernorConfig) EffectiveClankerCadenceClasses() []string {
	if g.ClankerCadenceClasses == nil {
		return append([]string(nil), DefaultClankerCadenceClasses...)
	}
	out := make([]string, 0, len(*g.ClankerCadenceClasses))
	for _, class := range *g.ClankerCadenceClasses {
		if class = NormalizeQueueEffect(class); class != "" {
			out = append(out, class)
		}
	}
	return out
}

// ClankerCadenceApplies reports whether a Clanker-run role is held to the
// governor's cadence: its queue-effect class is on
// governor.clanker_cadence_classes. A role with no class is never held.
func (c *Config) ClankerCadenceApplies(role string) bool {
	var gov GovernorConfig
	if c != nil {
		gov = c.Governor
	}
	effect := c.AgentQueueEffect(strings.ToLower(strings.TrimSpace(role)))
	if effect == "" {
		return false
	}
	for _, class := range gov.EffectiveClankerCadenceClasses() {
		if class == effect {
			return true
		}
	}
	return false
}

// validateClankerCadenceClasses rejects a class that is not a queue effect.
func validateClankerCadenceClasses(classes *[]string) error {
	if classes == nil {
		return nil
	}
	for _, class := range *classes {
		if v := NormalizeQueueEffect(class); v == "" || !ValidateQueueEffect(v) {
			return fmt.Errorf("governor.clanker_cadence_classes: unknown class %q (must be %s)", class, strings.Join(ValidQueueEffects, ", "))
		}
	}
	return nil
}
