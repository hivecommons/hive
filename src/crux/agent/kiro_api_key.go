package agent

import (
	"fmt"

	"github.com/hivecommons/hive/crux/config"
)

// usesKiroAPIKey reports whether agent, launched on backend, needs the Kiro
// API key: a pi agent on a kiro-api-key/* model (hivecommons/hive#22037). The
// model is the same one agentEnvPairs exports as HIVE_MODEL.
func usesKiroAPIKey(agent *AgentProcess, backend string) bool {
	model := agent.Config.Model
	if agent.ModelOverride != "" {
		model = agent.ModelOverride
	}
	return config.UsesKiroAPIKey(backend, model)
}

// kiroAPIKeyEnvPairs returns the KIRO_API_KEY pair for a pi agent on a Kiro
// model, read from the key file at call time so a rotated or newly mounted key
// reaches the next launch without a restart. Secret: true keeps the value off
// the shell command line; it reaches pi via tmux set-environment only. Every
// other agent gets nothing, and the file is not read for them.
func kiroAPIKeyEnvPairs(agent *AgentProcess, backend string) []agentEnvPair {
	if !usesKiroAPIKey(agent, backend) {
		return nil
	}
	key, _, err := config.ReadKiroAPIKey()
	if err != nil {
		return nil
	}
	return []agentEnvPair{{config.KiroAPIKeyEnvVar, key, true}}
}

// refuseKiroLaunchWithoutKeyLocked fails a pi agent on a Kiro model closed when
// its key file is missing, unreadable or empty: pi would otherwise start with
// no credential and fail on every request. Mirrors the bob missing-key branch —
// mark failed, log the PATH (never a value), announce in the pane — and reports
// true so launchInTmux returns nil and one agent never aborts the fleet.
func (m *Manager) refuseKiroLaunchWithoutKeyLocked(agent *AgentProcess, backend string) bool {
	if !usesKiroAPIKey(agent, backend) {
		return false
	}
	_, path, err := config.ReadKiroAPIKey()
	if err == nil {
		return false
	}
	agent.State = StateFailed
	m.recordStartFailureLocked(agent, backend, StartFailureCredentialMissing, config.KiroAPIKeyEnvVar)
	m.logger.Warn("pi on a Kiro model requires "+config.KiroAPIKeyEnvVar+"; refusing to launch without it",
		"name", agent.Name,
		"backend", backend,
		"error", err,
		"remedy", "mount the key at "+config.DefaultKiroAPIKeyFile+" or point "+config.KiroAPIKeyFileEnv+" at a file under /secrets or /data/secrets",
	)
	m.announceLaunchFailureInPane(agent, fmt.Sprintf(
		"backend pi did not launch: no Kiro API key (%s) could be read from %s. Mount the key there, or set %s to a key file under /secrets or /data/secrets.",
		config.KiroAPIKeyEnvVar, path, config.KiroAPIKeyFileEnv))
	return true
}
