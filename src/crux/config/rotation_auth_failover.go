package config

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	defaultAuthFailoverGraceS            = 600
	defaultAuthFailoverRecoveryCooldownS = 1800
)

// EffectiveGrace returns how long a confirmed login-required state must
// persist before failover, defaulting to 10 minutes.
func (a AuthFailoverConfig) EffectiveGrace() time.Duration {
	if a.GraceS > 0 {
		return time.Duration(a.GraceS) * time.Second
	}
	return defaultAuthFailoverGraceS * time.Second
}

// EffectiveRecoveryCooldown returns the anti-flap cooldown between switches,
// defaulting to 30 minutes.
func (a AuthFailoverConfig) EffectiveRecoveryCooldown() time.Duration {
	if a.RecoveryCooldownS > 0 {
		return time.Duration(a.RecoveryCooldownS) * time.Second
	}
	return defaultAuthFailoverRecoveryCooldownS * time.Second
}

// ApprovedRoutes returns the operator-approved fallback routes for agent, in
// preference order, excluding any route on configuredBackend (a backend that
// needs a login cannot stand in for itself). It returns nil when failover is
// disabled or the agent has no approved routes, so callers never pick an
// arbitrary provider.
func (a AuthFailoverConfig) ApprovedRoutes(agent, configuredBackend string) []AuthFailoverRoute {
	if !a.Enabled {
		return nil
	}
	configured := strings.TrimSpace(configuredBackend)
	var out []AuthFailoverRoute
	for _, r := range a.Agents[agent] {
		backend := strings.TrimSpace(r.Backend)
		if backend == "" || (configured != "" && backend == configured) {
			continue
		}
		out = append(out, AuthFailoverRoute{Backend: backend, Model: strings.TrimSpace(r.Model)})
	}
	return out
}

// Validate checks the auth-failover policy against the configured agents.
// A disabled policy is only checked for negative durations so that a parked
// draft never blocks boot.
func (a AuthFailoverConfig) Validate(agents map[string]AgentConfig) error {
	if a.GraceS < 0 {
		return fmt.Errorf("governor.rotation.auth_failover.grace_s: %d is negative", a.GraceS)
	}
	if a.RecoveryCooldownS < 0 {
		return fmt.Errorf("governor.rotation.auth_failover.recovery_cooldown_s: %d is negative", a.RecoveryCooldownS)
	}
	if !a.Enabled {
		return nil
	}
	if len(a.Agents) == 0 {
		return fmt.Errorf("governor.rotation.auth_failover.enabled is true but no agents have approved fallback routes")
	}
	names := make([]string, 0, len(a.Agents))
	for name := range a.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		agent, ok := agents[name]
		if !ok {
			return fmt.Errorf("governor.rotation.auth_failover.agents.%s: no such agent", name)
		}
		routes := a.Agents[name]
		if len(routes) == 0 {
			return fmt.Errorf("governor.rotation.auth_failover.agents.%s: no fallback routes listed", name)
		}
		configured := strings.TrimSpace(agent.Backend)
		for i, r := range routes {
			backend := strings.TrimSpace(r.Backend)
			if backend == "" {
				return fmt.Errorf("governor.rotation.auth_failover.agents.%s[%d]: backend is required", name, i)
			}
			if configured != "" && backend == configured {
				return fmt.Errorf("governor.rotation.auth_failover.agents.%s[%d]: backend %q is the agent's configured backend, not a fallback", name, i, backend)
			}
		}
	}
	return nil
}
