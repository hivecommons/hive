package config

import (
	"fmt"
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

// HasClankerAgentGrant reports whether login holds an explicit grant for
// role. The match is exact on both: a grant for scanner never admits
// reviewer, and one login's grant never admits another's.
func (h HubConfig) HasClankerAgentGrant(login, role string) bool {
	login = normalizeClankerLogin(login)
	role = normalizeClankerRole(role)
	if login == "" || role == "" {
		return false
	}
	for _, grant := range h.ClankerAgentGrants {
		if normalizeClankerLogin(grant.Login) == login && normalizeClankerRole(grant.Role) == role {
			return true
		}
	}
	return false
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

// validateClankerAgents checks the two Clanker agent settings against each
// other and against the configured agents, so a load never accepts a grant
// that can never take effect.
func (c *Config) validateClankerAgents() error {
	for _, raw := range c.Hub.ClankerAgentRoles {
		role := normalizeClankerRole(raw)
		if role == "" {
			return fmt.Errorf("hub.clanker_agent_roles contains an empty role")
		}
		if role != raw {
			return fmt.Errorf("hub.clanker_agent_roles: %q must be lower case (relays claim roles in lower case)", raw)
		}
		if role == ClankerRoleSupervisor {
			return fmt.Errorf("hub.clanker_agent_roles: supervisor is never runnable by a Clanker; remove it")
		}
		if _, ok := c.Agents[role]; !ok {
			return fmt.Errorf("hub.clanker_agent_roles: %q is not a configured agent role", role)
		}
	}
	for _, grant := range c.Hub.ClankerAgentGrants {
		role := normalizeClankerRole(grant.Role)
		if normalizeClankerLogin(grant.Login) == "" {
			return fmt.Errorf("hub.clanker_agent_grants: every grant needs a login")
		}
		if role == "" {
			return fmt.Errorf("hub.clanker_agent_grants: the grant for %q needs a role", grant.Login)
		}
		if !c.Hub.ClankerAgentRoleSet()[role] {
			return fmt.Errorf("hub.clanker_agent_grants: %q grants role %q, which hub.clanker_agent_roles does not permit; add the role there first", grant.Login, role)
		}
	}
	return nil
}
