package config

import "strings"

// AgentPushBlocked reports whether the agent's interaction mode is KNOWN not
// to push contents to a pull-request branch (hivecommons/hive#20677).
//
// PR-branch rework (the red-PR fix loop, CHANGES_REQUESTED rework, base
// repair) must only go to an agent that can push: an ISSUES_ONLY or ADVISORY
// agent's per-agent token is minted without contents: write, so every push it
// makes is refused with 403 (bin/git-credential-hive.sh). Routing rework to
// it burns the re-dispatch budget on work that cannot land.
//
// The mode is the one the agent manager writes to the session's mode file
// (AgentInteractionMode): the configured `mode:` or the ACMM default for the
// name. A replica with no `mode:` of its own takes its base agent's. When
// neither a configured mode nor an ACMM level says anything, the answer is
// unknown and this returns false, so a hive without an ACMM level keeps
// routing exactly as before.
func (c *Config) AgentPushBlocked(name string) bool {
	name = strings.TrimSpace(name)
	if c == nil || name == "" {
		return false
	}
	lookup := name
	if c.Agents[lookup].Mode == "" {
		if base := c.BaseAgentName(name); base != name && c.Agents[base].Mode != "" {
			lookup = base
		}
	}
	if c.Agents[lookup].Mode == "" && c.ACMMLevelOrZero() <= 0 {
		return false
	}
	return !c.AgentInteractionMode(lookup).CanPush()
}
