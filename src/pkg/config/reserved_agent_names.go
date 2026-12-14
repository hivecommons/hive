package config

import (
	"fmt"
	"log/slog"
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

// dropReservedAgents removes agents with a reserved name from a loaded config.
// A hive that already has one must still boot after an upgrade, with its
// dashboard reachable, so the load degrades instead of failing. Every drop is
// logged at ERROR. The next save writes the config without the dropped entry.
func (c *Config) dropReservedAgents() {
	for name, agent := range c.Agents {
		err := ValidateAgentNameNotReserved(name)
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
