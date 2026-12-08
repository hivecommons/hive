package config

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Queue-effect categories (hivecommons/hive#22460, part of #22459). Every
// agent either PRODUCES work for the queue (opens issues and PRs), RESOLVES
// it (drains, merges, closes, deduplicates), or GATES it (reviews or checks
// what others produced). The category is what an operator actually reasons
// about when the queue is deep — "in surge, pause the producers and keep the
// drainers" — so it is first-class config rather than policy prose.
const (
	QueueEffectProduces = "produces"
	QueueEffectResolves = "resolves"
	QueueEffectGates    = "gates"
)

// ValidQueueEffects lists the accepted queue_effect values, in display order.
var ValidQueueEffects = []string{QueueEffectProduces, QueueEffectResolves, QueueEffectGates}

// defaultQueueEffectByRole is the built-in category of each well-known role.
// A role not listed here has no default; an agent of that role is
// uncategorised until it sets queue_effect itself, so a mode policy never
// touches it.
var defaultQueueEffectByRole = map[string]string{
	"strategist": QueueEffectProduces,
	"outreach":   QueueEffectProduces,
	"architect":  QueueEffectProduces,
	"quality":    QueueEffectProduces,
	"sec-check":  QueueEffectProduces,
	"redteam":    QueueEffectProduces,
	"scanner":    QueueEffectProduces,
	"telemetry":  QueueEffectProduces,

	"adjudicator":   QueueEffectResolves,
	"dedupe":        QueueEffectResolves,
	"ci-maintainer": QueueEffectResolves,
	"operations":    QueueEffectResolves,

	"reviewer":     QueueEffectGates,
	"final-review": QueueEffectGates,
	"supervisor":   QueueEffectGates,
}

// DefaultQueueEffectForRole returns the built-in queue_effect for role, or ""
// when the role has none.
func DefaultQueueEffectForRole(role string) string {
	return defaultQueueEffectByRole[strings.ToLower(strings.TrimSpace(role))]
}

// NormalizeQueueEffect lower-cases and trims v. It does not validate.
func NormalizeQueueEffect(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

// ValidateQueueEffect reports whether v is empty (inherit the role default)
// or one of ValidQueueEffects.
func ValidateQueueEffect(v string) bool {
	v = NormalizeQueueEffect(v)
	if v == "" {
		return true
	}
	for _, e := range ValidQueueEffects {
		if v == e {
			return true
		}
	}
	return false
}

// AgentQueueEffect resolves the effective queue_effect of the named agent:
// the agent's own queue_effect, else its base agent's (replicas and review
// heads), else the built-in default for its base agent name, else the
// built-in default for its role, else "".
//
// The name is consulted before the role because pack agents are categorised
// by what they do, not by the prompt lane they reuse: the L5/L6 packs'
// adjudicator runs with role reviewer, yet it drains the escalated queue
// rather than gating new work.
func (c *Config) AgentQueueEffect(name string) string {
	if c == nil {
		return DefaultQueueEffectForRole(name)
	}
	ac, ok := c.Agents[name]
	if !ok {
		return DefaultQueueEffectForRole(name)
	}
	if v := NormalizeQueueEffect(ac.QueueEffect); v != "" {
		return v
	}
	base := c.BaseAgentName(name)
	if base != name {
		if bc, ok := c.Agents[base]; ok {
			if v := NormalizeQueueEffect(bc.QueueEffect); v != "" {
				return v
			}
		}
	}
	if v := DefaultQueueEffectForRole(base); v != "" {
		return v
	}
	return DefaultQueueEffectForRole(ac.Role)
}

// ModePolicyKeep is the mode-policy value that leaves a category's cadences
// exactly as configured.
const ModePolicyKeep = "keep"

// validateModePolicies checks one mode's policies block: keys must be queue
// effects and values must be "keep", a pause value, "continuous" or a
// positive interval ("30m").
func validateModePolicies(modeName string, policies map[string]string) error {
	keys := make([]string, 0, len(policies))
	for k := range policies {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		effect := NormalizeQueueEffect(k)
		if effect == "" || !ValidateQueueEffect(effect) {
			return fmt.Errorf("governor mode %s policies: unknown category %q (must be %s)", modeName, k, strings.Join(ValidQueueEffects, ", "))
		}
		v := strings.TrimSpace(policies[k])
		if v == "" {
			return fmt.Errorf("governor mode %s policies.%s: value is required (keep, pause, or a cadence)", modeName, k)
		}
		if strings.EqualFold(v, ModePolicyKeep) {
			continue
		}
		c := Cadence(v)
		if c.IsPaused() || c.Mode() == CadenceModeContinuous {
			continue
		}
		if d, err := time.ParseDuration(v); err != nil || d <= 0 {
			return fmt.Errorf("governor mode %s policies.%s: invalid value %q (must be keep, pause, continuous, or a positive interval such as 30m)", modeName, k, v)
		}
	}
	return nil
}

// modePolicyFor returns the policy value of effect in policies and whether it
// changes anything (it is set and is not "keep").
func modePolicyFor(policies map[string]string, effect string) (Cadence, bool) {
	if effect == "" {
		return "", false
	}
	for k, v := range policies {
		if NormalizeQueueEffect(k) != effect {
			continue
		}
		v = strings.TrimSpace(v)
		if v == "" || strings.EqualFold(v, ModePolicyKeep) {
			return "", false
		}
		return Cadence(v), true
	}
	return "", false
}

// CompileModePolicies expands each governor mode's policies shorthand
// (governor.modes.<mode>.policies: {produces: pause, resolves: keep, …}) into
// per-agent cadences for that mode.
//
// An explicit per-agent cadence in the same mode — for the agent or for its
// base agent — wins over the shorthand, so hand-tuned configs keep their
// behaviour. Entries the shorthand produced are remembered on the mode and
// are not written back on save, so the config file keeps the one-line rule
// rather than the expansion. The pass is idempotent: it first drops what an
// earlier pass compiled, so a reload or a changed agent set recompiles
// cleanly. A mode without policies is untouched.
func (c *Config) CompileModePolicies() {
	if c == nil {
		return
	}
	for modeName, mode := range c.Governor.Modes {
		// Drop the previous expansion, keeping any entry changed since.
		for agentName, compiled := range mode.compiled {
			if cur, ok := mode.Cadences[agentName]; ok && cur == compiled {
				delete(mode.Cadences, agentName)
			}
		}
		mode.compiled = nil
		if len(mode.Policies) == 0 {
			c.Governor.Modes[modeName] = mode
			continue
		}
		names := make([]string, 0, len(c.Agents))
		for name := range c.Agents {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			cadence, ok := modePolicyFor(mode.Policies, c.AgentQueueEffect(name))
			if !ok {
				continue
			}
			if _, explicit := mode.Cadences[name]; explicit {
				continue
			}
			if base := c.BaseAgentName(name); base != name {
				if _, explicit := mode.Cadences[base]; explicit && mode.compiled[base] == "" {
					continue
				}
			}
			if mode.Cadences == nil {
				mode.Cadences = make(map[string]Cadence)
			}
			if mode.compiled == nil {
				mode.compiled = make(map[string]Cadence)
			}
			mode.Cadences[name] = cadence
			mode.compiled[name] = cadence
		}
		c.Governor.Modes[modeName] = mode
	}
}

// CompiledFromPolicy reports whether the cadence of agentName in this mode
// was produced by the mode's policies shorthand rather than set explicitly.
func (m ModeConfig) CompiledFromPolicy(agentName string) bool {
	compiled, ok := m.compiled[agentName]
	if !ok {
		return false
	}
	cur, ok := m.Cadences[agentName]
	return ok && cur == compiled
}
