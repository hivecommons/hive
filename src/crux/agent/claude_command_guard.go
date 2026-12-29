package agent

import (
	"encoding/json"
	"os"
	"sort"
	"strings"

	"github.com/hivecommons/hive/crux/bobguard"
	"github.com/hivecommons/hive/crux/config"
)

// The backend-neutral command guard (crux/cmdguard, hivecommons/hive#27900)
// wired for interactive Claude Code agents. Claude Code runs PreToolUse
// command hooks with the same payload, exit-code and settings shape Bob uses
// (Bob modelled its hooks on Claude Code's), so the same guard binary serves
// both. Claude is the one non-Bob backend on the hub path with such a hook;
// the backends without one keep their sandbox-only posture.
//
// The entry lives in the SHARED user settings file (the same fleet-wide file
// ensureClaudeRemoteControlDefault seeds, bridged into every interactive
// claude agent's ~/.claude/settings.json), so per-agent deny rules cannot
// ride the hook command line the way Bob's do. They ride the session env
// instead: the launch path exports the agent's rules as a comma-separated
// list (the same one-argv-word spelling claudeHostStateDenyTools uses) and
// the hook reads them at runtime. An agent cannot tamper with the variable:
// it is inherited from the tmux session environment, not read from any
// agent-owned file.
//
// The guard is a command-name floor, not a boundary — the same posture as
// the Bob wiring and the --disallowed-tools prefix flags it hardens. What it
// adds over those flags is shell awareness: `bash -c sudo ...`, `xargs`,
// `env` prefixes and command chaining are parsed before the rules apply, and
// the sensitive-path floor (crux/cmdguard.SensitivePathMarkers) refuses
// credential files and token stores by any route.

// claudeCmdGuardDenyEnv carries an interactive claude agent's command deny
// rules to the fleet-wide PreToolUse guard hook. Comma-separated in one
// value, like claudeHostStateDenyTools.
const claudeCmdGuardDenyEnv = "HIVE_CMD_GUARD_DENY"

// claudeGuardDenyRules returns the command rules the guard hook enforces for
// a claude agent: the host-state floor (unless the operator opted out with
// the claude-specific env, the same one claudeHostStateDenyFlags honors) plus
// the Bash(...) deny patterns from the agent's tool rules. Non-Bash patterns
// (MCP tool denies) are enforced by --disallowed-tools and are not command
// rules.
func claudeGuardDenyRules(tools *config.ToolsConfig) []string {
	var patterns []string
	if !hostStateBypassRequested(os.Getenv(hostStateBypassEnv)) {
		patterns = append(patterns, strings.Split(claudeHostStateDenyTools, ",")...)
	}
	if tools != nil {
		for _, rule := range tools.EffectiveRules() {
			if rule.Action == "deny" {
				patterns = append(patterns, rule.Pattern)
			}
		}
	}
	var cmds []string
	for _, p := range patterns {
		if m := bobBashDenyRe.FindStringSubmatch(strings.TrimSpace(p)); m != nil {
			if cmd := strings.TrimSpace(m[1]); cmd != "" {
				cmds = appendUnique(cmds, cmd)
			}
		}
	}
	sort.Strings(cmds)
	return cmds
}

// claudeCmdGuardHookCommand is the fleet-wide PreToolUse entry's command.
func claudeCmdGuardHookCommand(bin string) string {
	return bobguard.EnvHookCommand(bin, claudeCmdGuardDenyEnv)
}

// mergeClaudeCommandGuardHook adds Hive's PreToolUse command-guard entry to
// the Claude settings file at path, or removes it when the guard binary is
// not installed (a left-behind entry would fail every tool call closed, since
// the hook command ends in `|| exit 2`). The shared file is seeded on every
// claude launch, so this self-heals both directions. Operator- and
// repository-defined hooks are always kept.
func (m *Manager) mergeClaudeCommandGuardHook(agentName, path string) {
	data, err := readInferenceConfigFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			m.logger.Warn("failed to read claude settings for command guard", "agent", agentName, "path", path, "error", err)
		}
		return
	}
	settings := map[string]any{}
	if json.Unmarshal(data, &settings) != nil {
		return
	}
	var updated map[string]any
	if bin := bobGuardBinary(); bin != "" {
		updated = bobguard.WithGuardHook(settings, claudeCmdGuardHookCommand(bin))
	} else {
		updated = bobguard.WithoutGuardHook(settings)
	}
	out, err := json.Marshal(updated)
	if err != nil {
		m.logger.Warn("failed to marshal claude settings", "agent", agentName, "path", path, "error", err)
		return
	}
	if string(out) == string(data) {
		return
	}
	if err := writeInferenceConfigFile(path, out); err != nil {
		m.logger.Warn("failed to write claude command guard hook", "agent", agentName, "path", path, "error", err)
		return
	}
	m.logger.Info("claude command guard hook updated", "agent", agentName, "path", path)
}
