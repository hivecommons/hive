package config

import (
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/autobalance"
)

// Queue-effect categories (hivecommons/hive#22460, part of #22459). Every
// agent either PRODUCES work for the queue (opens issues and PRs), RESOLVES
// it (drains, merges, closes, deduplicates), or GATES it (reviews or checks
// what others produced). The category is what an operator actually reasons
// about when the queue is deep — "in surge, pause the producers and keep the
// drainers" — so it is first-class config rather than policy prose.
// The values are autobalance's Effect names, so the two packages cannot drift.
const (
	QueueEffectProduces = string(autobalance.Produces)
	QueueEffectResolves = string(autobalance.Resolves)
	QueueEffectGates    = string(autobalance.Gates)
)

// ValidQueueEffects lists the accepted queue_effect values, in display order.
var ValidQueueEffects = []string{QueueEffectProduces, QueueEffectResolves, QueueEffectGates}

// DefaultQueueEffect returns the built-in queue_effect for key (a base agent
// name or a role) or "" when it has none. The built-in table is
// autobalance's role classification (hivecommons/hive#22459), so the
// balancer, Drain mode and the mode policies share one set of defaults. A key
// is looked up both as an agent's (base) name and as its role, because pack
// agents are named after what they do (see AgentQueueEffect). A name or role
// with no default is uncategorised until it sets queue_effect itself, so a
// mode policy never touches it.
func DefaultQueueEffect(key string) string {
	if e, ok := autobalance.RoleEffect(key); ok {
		return string(e)
	}
	return ""
}

// NormalizeQueueEffect lower-cases and trims v. It does not validate.
func NormalizeQueueEffect(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}

// ValidateQueueEffect reports whether v is empty (inherit the default, see
// Config.AgentQueueEffect) or one of ValidQueueEffects.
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
		return DefaultQueueEffect(name)
	}
	ac, ok := c.Agents[name]
	if !ok {
		return DefaultQueueEffect(name)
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
	if v := DefaultQueueEffect(base); v != "" {
		return v
	}
	return DefaultQueueEffect(ac.Role)
}

// adjudicatorAgent is the name the packs ship the adjudicator under, and
// reviewerRole the role that routes an agent to its lane.
const (
	adjudicatorAgent = "adjudicator"
	reviewerRole     = "reviewer"
)

// AgentAdjudicates reports whether the agent works the adjudication lane: the
// shipped adjudicator or a replica of it, or an agent whose role is reviewer
// and whose queue effect is `resolves`. The role is `reviewer` only because
// that routes it to its contract; it is no reviewer of the review swarm
// (hivecommons/hive#28781).
//
// It mirrors the dashboard's agentAdjudicates
// (src/pkg/dashboard/clanker_adjudication_lane.go), which admits the same
// agents to the Clanker adjudication lane (hivecommons/hive#26216); keep the
// two in step.
func AgentAdjudicates(name string, a AgentConfig) bool {
	base := name
	if a.ReplicaOf != "" {
		base = a.ReplicaOf
	}
	if NormalizeRole(base) == adjudicatorAgent {
		return true
	}
	if NormalizeRole(a.Role) != reviewerRole {
		return false
	}
	effect := NormalizeQueueEffect(a.QueueEffect)
	if effect == "" {
		effect = DefaultQueueEffect(base)
	}
	return effect == QueueEffectResolves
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
// An explicit cadence in the same mode — for the agent or for its base agent —
// wins over the shorthand, so hand-tuned configs keep their behaviour
// (hivecommons/hive#22460). A cadence is explicit when an operator claimed it
// (Governor.CadenceIsOperatorOwned) or when it differs from the value the
// active level pack seeds for that mode and agent, which covers cadences
// written by hand in hive.yaml without an ownership marker. Only a cadence
// equal to the active pack's seed is replaced: otherwise every level pack,
// which seeds per-agent cadences in each mode, would turn the shorthand into a
// silent no-op. The value the shorthand replaced is remembered and is what a
// save writes back, so the config file keeps the pack's cadence plus the
// one-line rule rather than the expansion. The pass is idempotent: it first
// undoes what an earlier pass compiled, restoring any replaced value, so a
// reload or a changed agent set recompiles cleanly. A mode without policies
// is untouched.
func (c *Config) CompileModePolicies() {
	if c == nil {
		return
	}
	packSeeds := c.activePackCadences()
	for modeName, mode := range c.Governor.Modes {
		c.undoCompiledPolicies(modeName, &mode)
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
			if c.modeCadenceExplicit(modeName, mode, name, packSeeds[modeName]) {
				continue
			}
			if base := c.BaseAgentName(name); base != name && c.modeCadenceExplicit(modeName, mode, base, packSeeds[modeName]) {
				continue
			}
			if mode.Cadences == nil {
				mode.Cadences = make(map[string]Cadence)
			}
			if mode.compiled == nil {
				mode.compiled = make(map[string]Cadence)
			}
			if prev, exists := mode.Cadences[name]; exists {
				if mode.shadowed == nil {
					mode.shadowed = make(map[string]Cadence)
				}
				mode.shadowed[name] = prev
			}
			mode.Cadences[name] = cadence
			mode.compiled[name] = cadence
		}
		c.Governor.Modes[modeName] = mode
	}
}

// undoCompiledPolicies reverts what an earlier CompileModePolicies pass
// expanded in mode, keeping any entry changed since. An operator-claimed
// cadence is kept even when it equals the compiled value: equality does not
// make it the shorthand's, and restoring the shadowed pack seed would silently
// revert the operator.
func (c *Config) undoCompiledPolicies(modeName string, mode *ModeConfig) {
	for agentName, compiled := range mode.compiled {
		if c.Governor.CadenceIsOperatorOwned(modeName, agentName) {
			continue
		}
		cur, ok := mode.Cadences[agentName]
		if !ok || cur != compiled {
			continue
		}
		if prev, shadowed := mode.shadowed[agentName]; shadowed {
			mode.Cadences[agentName] = prev
		} else {
			delete(mode.Cadences, agentName)
		}
	}
	mode.compiled = nil
	mode.shadowed = nil
}

// modeCadenceExplicit reports whether agent has a cadence in mode that the
// policies shorthand must leave alone: one an operator claimed, or one that is
// not the active level pack's seed for that mode and agent (packSeeds). A
// cadence this pass already compiled is not explicit, and a dangling
// ownership marker with no cadence does not count.
func (c *Config) modeCadenceExplicit(modeName string, mode ModeConfig, agent string, packSeeds map[string]string) bool {
	cur, ok := mode.Cadences[agent]
	if !ok {
		return false
	}
	if c.Governor.CadenceIsOperatorOwned(modeName, agent) {
		return true
	}
	if _, compiled := mode.compiled[agent]; compiled {
		return false
	}
	seed, seeded := packSeeds[agent]
	return !seeded || !strings.EqualFold(strings.TrimSpace(string(cur)), strings.TrimSpace(seed))
}

// activePackCadences returns the per-mode, per-agent cadences the level pack
// for the hive's ACMM level seeds, or nil when no level (or an unknown one)
// is set — then every cadence already in a mode counts as explicit.
func (c *Config) activePackCadences() map[string]map[string]string {
	level := c.ACMMLevelOrZero()
	if level <= 0 {
		return nil
	}
	pack, err := ACMMPackByLevel(level)
	if err != nil {
		return nil
	}
	return pack.Governor.Cadences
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

// persistedCadence returns the cadence of agentName that a save writes: the
// value the shorthand replaced when the current cadence was compiled from the
// mode's policies, otherwise the current cadence. ok is false when nothing
// should be written (a compiled cadence that replaced nothing).
func (m ModeConfig) persistedCadence(agentName string) (Cadence, bool) {
	if m.CompiledFromPolicy(agentName) {
		prev, ok := m.shadowed[agentName]
		return prev, ok
	}
	cur, ok := m.Cadences[agentName]
	return cur, ok
}

// ReleaseCompiledCadence forgets that agentName's cadence in this mode came
// from the policies shorthand, and the pack value it replaced. Call it when an
// operator sets the cadence: otherwise a value equal to the compiled one would
// still be saved as the replaced pack value. The maps are copied, not edited,
// so a ModeConfig saved earlier for rollback keeps its own record.
func (m *ModeConfig) ReleaseCompiledCadence(agentName string) {
	if _, ok := m.compiled[agentName]; ok {
		m.compiled = maps.Clone(m.compiled)
		delete(m.compiled, agentName)
	}
	if _, ok := m.shadowed[agentName]; ok {
		m.shadowed = maps.Clone(m.shadowed)
		delete(m.shadowed, agentName)
	}
}
