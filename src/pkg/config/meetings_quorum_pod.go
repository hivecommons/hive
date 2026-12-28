package config

import "fmt"

// The Quorum pod mode's gate (#27251, design record docs/rfc-27251-quorum-pod.md
// "The gate").
//
// Hive starts the Quorum pod with a service-account token that can create
// Jobs. The spoke pod must mount that token, and every process in the hive
// pod can read it — including a model CLI an agent runs outside a sandbox.
// Anything that can run a model CLI in the hive pod could then create Jobs,
// so moving Quorum out of the pod would not make the spoke safer. The mode is
// therefore available only when nothing of that kind runs in the hive pod:
//
//   - every enabled agent resolves to sandbox.runtime: job (a paused agent
//     counts, and an agent is checked again when it is enabled — either can
//     start later without another change to meetings settings);
//   - dashboard sessions are off (interactive CLIs with tools);
//   - the Spektacular hub executor is off (a CLI working in a checkout).
//
// The reviewer, advisor, meetings-model and classifier CLI turns are allowed
// to stay: they are launched with no tools, which accepts a bug in those CLIs
// as a remaining risk the documentation names. The gate is checked wherever
// the whole config is validated — boot, config reload, every Config.Save —
// and per agent on the dashboard's agent-write paths, so a change that would
// break it is refused with a message naming the setting, never silently
// adopted. It protects the token only from now on: an agent that ran in the
// pod earlier could have copied it, so an operator should restart the hive
// pod after moving the last agent.

// QuorumPodModeActive reports whether the Quorum pod mode is on for this
// config: meetings are enabled and meetings.quorum.mode is pod. It is both
// the gate's trigger and the boot cleanup's stand-down condition, so the two
// can never disagree (a reap that raced the pod start's takeover would delete
// live Jobs, #27251).
func (c *Config) QuorumPodModeActive() bool {
	return c != nil && c.Meetings.IsEnabled() && c.Meetings.QuorumPodMode()
}

// ValidateQuorumPodAgent reports whether one agent, as it would be after a
// write, keeps the Quorum pod mode's gate (#27251): while the mode is on, no
// agent that would run in the hive pod may be configured, because every
// process in the hive pod can read the token that creates the Quorum Job.
// name is the agent's config name and next its config after the write (an
// agent that does not exist yet is checked the same way). A disabled agent
// passes: it runs nothing until it is enabled, and enabling it goes through
// this check. A removed (tombstoned) name gets no pass, because writing an
// agent under it is what brings it back. nil means the write may proceed,
// including whenever pod mode is off.
func (c *Config) ValidateQuorumPodAgent(name string, next AgentConfig) error {
	if !c.QuorumPodModeActive() || !AgentEnabledByConfigDefault(next) {
		return nil
	}
	if next.SandboxEnabled(c.AgentSandbox) && next.SandboxRuntime(c.AgentSandbox) == SandboxRuntimeJob {
		return nil
	}
	return fmt.Errorf("meetings.quorum.mode pod: agent %q would run in the hive pod, whose processes can all read the token that creates the Quorum Job — enable its sandbox with runtime job (agents.%s.sandbox, or the agent_sandbox defaults) or remove the agent before turning the mode on (#27251)", name, name)
}

// ValidateQuorumPodGate refuses a config that turns the Quorum pod mode on,
// or a change to a hive it is already on, while anything that can run a
// model CLI still runs in the hive pod (#27251). It returns nil when the
// mode is off (or meetings are), so it never rejects a hive that does not
// use it. Callers run it wherever the whole effective config is judged:
// config load and reload, and the save guard over every Config.Save.
func (c *Config) ValidateQuorumPodGate() error {
	if !c.QuorumPodModeActive() {
		return nil
	}
	for _, name := range sortedAgentNames(c.Agents) {
		if c.IsAgentRemoved(name) {
			continue
		}
		if err := c.ValidateQuorumPodAgent(name, c.Agents[name]); err != nil {
			return err
		}
	}
	// User sessions run interactive CLIs with tools in the hive pod; without
	// this check a session could read the token and create Jobs (#27251).
	if c.SessionsEnabled() {
		return fmt.Errorf("meetings.quorum.mode pod: dashboard.sessions.enabled is on — sessions run interactive CLIs with tools in the hive pod, which can read the token that creates the Quorum Job; set dashboard.sessions.enabled false (#27251)")
	}
	// The Spektacular hub executor runs an agent CLI working in a checkout
	// inside the hive pod.
	if c.Runs.Spektacular.HubExecutorEnabled() {
		return fmt.Errorf("meetings.quorum.mode pod: runs.spektacular.hub_executor.enabled is on — the hub executor runs an agent CLI in the hive pod; set runs.spektacular.hub_executor.enabled false (#27251)")
	}
	return nil
}
