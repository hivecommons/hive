package config

import (
	"fmt"
	"sort"
	"strings"
)

// Clanker-run hive agents.
//
// A contributor relay can already claim a contributor task as one of the
// roles in hub.contribute_delegatable_roles. This file describes a different,
// stricter path: a Clanker taking over a hive agent ROLE, so the hive reports
// that agent as running in the Clanker rather than in the hive. Both
// dimensions ship EMPTY, so the path is denied for every contributor and
// every role until an operator writes it down explicitly:
//
//   - hub.clanker_agent_roles says which roles may be run by a Clanker at all;
//   - hub.clanker_agent_grants names the identity allowed to run one role.
//
// A role being allowed is necessary but not sufficient; a grant is required
// as well. Neither list inherits from contribute_delegatable_roles, and
// removing either entry takes effect on the next resolution because both are
// read from the live config rather than cached at startup.

// ClankerAgentGrant is one explicit permission for a named contributor
// identity (its GitHub login) to run one hive agent role in its Clanker.
type ClankerAgentGrant struct {
	Login string `yaml:"login" json:"login"`
	Role  string `yaml:"role" json:"role"`
	// MaxRunners caps how many Clanker runners this login may have running
	// this role at the same time. Zero (or absent) means no cap, which is
	// what every existing grant has, so the count is opt-in per grant. A cap
	// is per (login, role) rather than per role because the grant itself is
	// per (login, role): an operator answering "how many may THIS contributor
	// run" must not have to reason about other contributors sharing a limit.
	MaxRunners int `yaml:"max_runners,omitempty" json:"max_runners,omitempty"`
}

// ClankerAgentRoleFloor is the trust tier a role's Clanker runner must hold.
// It mirrors the admission table in pkg/dashboard (roleClaimMinTier): the
// three contributor-tier roles are claimable by a contributor, everything
// else (reviewer and the privileged roles) needs trusted, and an unknown role
// falls back to trusted so a new role is never admitted below the floor.
func ClankerAgentRoleFloor(role string) string {
	switch normalizeClankerRole(role) {
	case "scanner", "quality", "outreach":
		return "contributor"
	default:
		return "trusted"
	}
}

// ClankerRoleSupervisor is the one role a Clanker may never run: the
// supervisor manages the fleet.
const ClankerRoleSupervisor = "supervisor"

func normalizeClankerLogin(login string) string {
	return strings.ToLower(strings.TrimSpace(login))
}

func normalizeClankerRole(role string) string {
	return strings.ToLower(strings.TrimSpace(role))
}

// ClankerAgentRoleSet resolves hub.clanker_agent_roles into a set. It does
// NOT add any default and it drops supervisor wherever an operator put it:
// the empty config is the safe answer, "no role may be run by a Clanker".
func (h HubConfig) ClankerAgentRoleSet() map[string]bool {
	out := make(map[string]bool, len(h.ClankerAgentRoles))
	for _, role := range h.ClankerAgentRoles {
		role = normalizeClankerRole(role)
		if role == "" || role == ClankerRoleSupervisor {
			continue
		}
		out[role] = true
	}
	return out
}

// clankerAgentGrant finds login's grant for role. The match is exact on
// both: a grant for scanner never matches reviewer, and one login's grant
// never matches another's.
func (h HubConfig) clankerAgentGrant(login, role string) (ClankerAgentGrant, bool) {
	login = normalizeClankerLogin(login)
	role = normalizeClankerRole(role)
	if login == "" || role == "" {
		return ClankerAgentGrant{}, false
	}
	for _, grant := range h.ClankerAgentGrants {
		if normalizeClankerLogin(grant.Login) == login && normalizeClankerRole(grant.Role) == role {
			return grant, true
		}
	}
	return ClankerAgentGrant{}, false
}

// HasClankerAgentGrant reports whether login holds an explicit grant for
// role.
func (h HubConfig) HasClankerAgentGrant(login, role string) bool {
	_, ok := h.clankerAgentGrant(login, role)
	return ok
}

// ClankerAgentGrantMaxRunners returns the runner cap on login's grant for
// role, or 0 when the grant sets none. A login with no grant for the role has
// no cap either: it is not admitted at all, and admission says so before the
// cap is consulted.
func (h HubConfig) ClankerAgentGrantMaxRunners(login, role string) int {
	grant, ok := h.clankerAgentGrant(login, role)
	if !ok || grant.MaxRunners <= 0 {
		return 0
	}
	return grant.MaxRunners
}

// ClankerAgentAllowed is the single resolution for "may this identity run
// this role in a Clanker". It answers only the role/identity question from
// this file's two lists; the caller still applies the hive's ordinary
// identity, trust-tier and agent-enabled checks, which this does not bypass.
// The refusal reasons name the setting an operator must change.
func (h HubConfig) ClankerAgentAllowed(login, role string) (bool, string) {
	role = normalizeClankerRole(role)
	if role == "" {
		return false, "a Clanker-run hive agent must name a role"
	}
	if role == ClankerRoleSupervisor {
		return false, fmt.Sprintf("agent role %q is never runnable by a Clanker", role)
	}
	if !h.ClankerAgentRoleSet()[role] {
		return false, fmt.Sprintf("agent role %q is not permitted to be run by a Clanker; add it to hub.clanker_agent_roles", role)
	}
	if !h.HasClankerAgentGrant(login, role) {
		return false, fmt.Sprintf("contributor %q has no grant to run agent role %q in a Clanker; add one to hub.clanker_agent_grants", login, role)
	}
	return true, ""
}

// AgentEnabledByConfigDefault reports whether an agent is enabled once the
// load-time default is applied: an entry that never set `enabled` is enabled
// (agent_overlay.go ApplyAgentDefaults), and only an explicit `enabled: false`
// turns it off. It is the CHOICE-list rule for the Clanker settings: reading
// the raw bool calls an untouched agent disabled on a Config that skipped
// defaulting, which emptied the list on a hive full of running agents.
// Admission stays strict on AgentConfig.Enabled, so the list can only ever be
// looser than the gate, never a way past it.
func AgentEnabledByConfigDefault(agent AgentConfig) bool {
	return agent.Enabled || !agent.EnabledExplicitlySet()
}

// AgentForRole resolves a Clanker role name to the configured agent that runs
// it. Role is the authority (see AgentConfig.Role), and an agent with no
// explicit role answers to its name, which is what the rest of the config
// does. Replica overlays and review-head derivatives are skipped: their base
// agent is the one role. The empty role and supervisor never resolve.
func (c *Config) AgentForRole(role string) (string, AgentConfig, bool) {
	role = normalizeClankerRole(role)
	if c == nil || role == "" || role == ClankerRoleSupervisor {
		return "", AgentConfig{}, false
	}
	// The agent's own key wins, so an existing name-keyed role keeps resolving
	// exactly as it did before Role-based resolution was added.
	if agent, ok := c.Agents[role]; ok && agent.ReplicaOf == "" && agent.ReviewHead == "" {
		return role, agent, true
	}
	names := make([]string, 0, len(c.Agents))
	for name := range c.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		agent := c.Agents[name]
		if agent.ReplicaOf != "" || agent.ReviewHead != "" || normalizeClankerRole(name) == ClankerRoleSupervisor {
			continue
		}
		effective := normalizeClankerRole(agent.Role)
		if effective == "" {
			effective = normalizeClankerRole(name)
		}
		if effective == role {
			return name, agent, true
		}
	}
	return "", AgentConfig{}, false
}

// AgentRoleConfigured reports whether role names a configured agent (by its
// Role, else its name). It is the check both config load and the dashboard
// write path use, so a role the settings panel offers is never one a save
// would refuse.
func (c *Config) AgentRoleConfigured(role string) bool {
	_, _, ok := c.AgentForRole(role)
	return ok
}

// ClankerAgentRoleCandidates is every role a Clanker may be offered: each
// configured, enabled agent's effective role, excluding supervisor, replica
// and review-head overlays, deduplicated and sorted. Disabled here means an
// explicit `enabled: false` (AgentEnabledByConfigDefault), so a loaded config
// that never wrote the key still lists its running agents; admission is the
// stricter gate and refuses a disabled agent outright.
func (c *Config) ClankerAgentRoleCandidates() []string {
	if c == nil {
		return nil
	}
	seen := map[string]bool{}
	for name, agent := range c.Agents {
		if agent.ReplicaOf != "" || agent.ReviewHead != "" {
			continue
		}
		role := normalizeClankerRole(agent.Role)
		if role == "" {
			role = normalizeClankerRole(name)
		}
		if role == "" || role == ClankerRoleSupervisor || !AgentEnabledByConfigDefault(agent) {
			continue
		}
		seen[role] = true
	}
	out := make([]string, 0, len(seen))
	for role := range seen {
		out = append(out, role)
	}
	sort.Strings(out)
	return out
}

// NormalizeClankerAgentSettings trims and lower-cases the two persisted lists
// in place. The load path calls it before validating, because a hand-edited
// "Scanner" or a space-padded login is cosmetic, not a reason to abort loading
// the whole config on upgrade. It removes nothing: an empty role, an empty
// login and supervisor all survive to be refused by validation.
func (h *HubConfig) NormalizeClankerAgentSettings() {
	for i, raw := range h.ClankerAgentRoles {
		h.ClankerAgentRoles[i] = normalizeClankerRole(raw)
	}
	for i := range h.ClankerAgentGrants {
		h.ClankerAgentGrants[i].Login = normalizeClankerLogin(h.ClankerAgentGrants[i].Login)
		h.ClankerAgentGrants[i].Role = normalizeClankerRole(h.ClankerAgentGrants[i].Role)
	}
}

// ValidateClankerAgentSettings is the WRITE-path check for a candidate pair of
// lists: the dashboard PUT calls it BEFORE applying a body, so a bad write is
// a 400 naming the offending value instead of a save that silently drops it.
// It is strict about spelling because an operator is present to fix the input;
// config load normalizes the same values instead (validateClankerAgents).
func (c *Config) ValidateClankerAgentSettings(roles []string, grants []ClankerAgentGrant) error {
	return c.validateClankerAgentSettings(roles, grants, true)
}

// validateClankerAgentSettings applies the rules both paths share. strict adds
// the lower-case and stripping refusal that belongs only to an operator write:
// on load the values are normalized first, so the same input a PUT refuses
// still loads.
func (c *Config) validateClankerAgentSettings(roles []string, grants []ClankerAgentGrant, strict bool) error {
	for _, raw := range roles {
		role := normalizeClankerRole(raw)
		if role == "" {
			return fmt.Errorf("hub.clanker_agent_roles contains an empty role")
		}
		if strict && role != raw {
			return fmt.Errorf("hub.clanker_agent_roles: %q must be lower case with no surrounding spaces (relays claim roles in lower case)", raw)
		}
		if role == ClankerRoleSupervisor {
			return fmt.Errorf("hub.clanker_agent_roles: supervisor is never runnable by a Clanker; remove it")
		}
		// hive-doctor is an external diagnostic role that needs no resident agent.
		if !c.AgentRoleConfigured(role) && role != "hive-doctor" {
			return fmt.Errorf("hub.clanker_agent_roles: %q is not a configured agent role", role)
		}
	}
	permitted := HubConfig{ClankerAgentRoles: roles}.ClankerAgentRoleSet()
	for _, grant := range grants {
		role := normalizeClankerRole(grant.Role)
		if normalizeClankerLogin(grant.Login) == "" {
			return fmt.Errorf("hub.clanker_agent_grants: every grant needs a login")
		}
		if role == "" {
			return fmt.Errorf("hub.clanker_agent_grants: the grant for %q needs a role", grant.Login)
		}
		if role == ClankerRoleSupervisor {
			return fmt.Errorf("hub.clanker_agent_grants: %q grants supervisor, which is never runnable by a Clanker", grant.Login)
		}
		if !permitted[role] {
			return fmt.Errorf("hub.clanker_agent_grants: %q grants role %q, which hub.clanker_agent_roles does not permit; add the role there first", grant.Login, role)
		}
		// 0 is the documented "no cap" value, so only a negative is invalid.
		// It is refused on load as well as on write: silently reading -1 as
		// "no cap" would widen a limit an operator meant to tighten.
		if grant.MaxRunners < 0 {
			return fmt.Errorf("hub.clanker_agent_grants: the grant for %q role %q has max_runners %d; use 0 for no cap or a positive number", grant.Login, role, grant.MaxRunners)
		}
	}
	return nil
}

// validateClankerAgents is the LOAD path: it normalizes the persisted spelling
// first, then applies the shared rules without the write-only case refusal, so
// an existing hive with a hand-edited "Scanner" keeps loading and admits
// exactly what the lower-case form admits. supervisor and an unconfigured role
// are still refused, because those are genuinely invalid rather than cosmetic.
func (c *Config) validateClankerAgents() error {
	c.Hub.NormalizeClankerAgentSettings()
	return c.validateClankerAgentSettings(c.Hub.ClankerAgentRoles, c.Hub.ClankerAgentGrants, false)
}
