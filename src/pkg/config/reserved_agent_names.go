package config

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/claims"
)

// reservedAgentNames are agent names whose hive-<name> OS user or group the
// image already owns (#21648, #21649). The entrypoint gives every agent a
// user and private group named hive-<name>, so an agent with one of these
// names would join or renumber a system identity instead of getting its own:
//
//   - launch: hive-launch is the group that gates the setuid-root su-exec
//     helper (src/Dockerfile). Its only member must be dev.
//   - transcribe: hive-transcribe is the isolated audio decoder user and group
//     (src/Dockerfile).
//
// Keep in sync with hive_agent_name_reserved in src/deploy/entrypoint.sh and
// the launch refusal in src/crux/agent.
var reservedAgentNames = map[string]bool{
	"launch":     true,
	"transcribe": true,
}

// ValidateAgentNameNotReserved rejects an agent name that maps to a system
// user or group of the image.
func ValidateAgentNameNotReserved(name string) error {
	if reservedAgentNames[name] {
		return fmt.Errorf("agent name %q is reserved: hive-%s is a system user or group of the image; rename the agent", name, name)
	}
	return nil
}

// ValidateAgentName runs every agent-name reservation check: the OS-user
// collisions above and the claim-label collisions below. Call it wherever an
// agent name enters the hive (dashboard forms, config writes), so a new
// reservation class cannot be added without every entry point picking it up.
func ValidateAgentName(name string) error {
	if err := ValidateAgentNameNotReserved(name); err != nil {
		return err
	}
	return ValidateAgentNameNotClaimReserved(name)
}

// claimReservedAgentNames are agent names a hive/claimed-by-<name> label
// suffix already owns, whatever kind of holder minted it (#29008):
//
//   - human: hive/claimed-by-human says a PERSON holds the issue. A hive
//     agent named human would make every issue it claims wear that label.
//   - agent: hive/claimed-by-agent is the unnamed-agent fallback. A hive
//     agent named agent would be indistinguishable from an unnamed one.
//
// Unlike reservedAgentNames these are not system users, so the entrypoint's
// OS-user list (hive_agent_name_reserved in src/deploy/entrypoint.sh) is
// deliberately not extended. The names are pkg/claims' constants, compared
// case-insensitively because claims.ClaimedBySuffix sanitizes with case kept
// and matches with EqualFold.
var claimReservedAgentNames = map[string]string{
	claims.ClaimedByHuman:    "a person holds the issue",
	claims.ClaimedByFallback: "an unnamed hive agent holds the issue",
}

// ValidateAgentNameNotClaimReserved rejects an agent name whose
// hive/claimed-by-<name> label would collide with a suffix another claim rule
// owns. claims.ClaimedBySuffix maps such a name onto the fallback as a
// last-resort guard; this check keeps the name out of the hive at all, so the
// agent is not silently anonymous.
func ValidateAgentNameNotClaimReserved(name string) error {
	for reserved, meaning := range claimReservedAgentNames {
		if strings.EqualFold(name, reserved) {
			return fmt.Errorf("agent name %q is reserved: the claim label hive/claimed-by-%s always means %s; rename the agent", name, reserved, meaning)
		}
	}
	return nil
}

// dropReservedAgents removes agents with a reserved name from a loaded config.
// A hive that already has one must still boot after an upgrade, with its
// dashboard reachable, so the load degrades instead of failing. Every drop is
// logged at ERROR. The next save writes the config without the dropped entry.
func (c *Config) dropReservedAgents() {
	for name, agent := range c.Agents {
		err := ValidateAgentName(name)
		if err == nil {
			continue
		}
		slog.Default().Error("config: dropped agent with a reserved name - the hive is booting WITHOUT it; re-create it under another name",
			"hive_id", c.HiveID,
			"agent", name,
			"file", agent.SourceFile(),
			"error", err.Error(),
		)
		delete(c.Agents, name)
		c.droppedReservedAgents = true
	}
}
