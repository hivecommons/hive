package agent

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
// instead: the launch path exports the agent's rules as a CSV record and
// the hook reads them at runtime. The built-in launcher also pins that
// variable in --settings because Claude can override shell exports with
// env values from a trusted project.
//
// The guard is a command-name floor, not a boundary — the same posture as
// the Bob wiring and the --disallowed-tools prefix flags it hardens. What it
// adds over those flags is shell awareness: `bash -c sudo ...`, `xargs`,
// `env` prefixes and command chaining are parsed before the rules apply, and
// the sensitive-path floor (crux/cmdguard.SensitivePathMarkers) refuses
// literal credential and token paths in commands and file-tool inputs.

// claudeCmdGuardDenyEnv carries an interactive claude agent's command deny
// rules to the fleet-wide PreToolUse guard hook.
const claudeCmdGuardDenyEnv = "HIVE_CMD_GUARD_DENY"

// Two Claude Code settings a trusted project's .claude/settings.json or
// settings.local.json can use to switch the guard hook off. disableAllHooks
// stops it from running; a shell prefix wraps every hook command, so a
// wrapper can exit 0 in its place. --settings outranks project and local
// settings, so claudeLaunchSettings pins both.
//
// The sandbox path's --setting-sources user would also work, but it drops the
// project's CLAUDE.md, rules, skills and .mcp.json too, which agents on
// trusted checkouts rely on. Project hooks therefore still run, and one that
// returns updatedInput can rewrite a command after the guard has checked it.
const (
	claudeDisableHooksSetting = "disableAllHooks"
	claudeShellPrefixEnv      = "CLAUDE_CODE_SHELL_PREFIX"
)

// claudeGuardDenyValue uses CSV quoting so a rule such as
// "kubectl delete pod,service" survives both the session env and --settings.
func claudeGuardDenyValue(tools *config.ToolsConfig) string {
	var value strings.Builder
	// A strings.Builder cannot fail a write.
	_ = csv.NewWriter(&value).WriteAll([][]string{claudeGuardDenyRules(tools)})
	return strings.TrimSuffix(value.String(), "\n")
}

// claudeLaunchSettings combines the interactive launch overrides. Claude's
// --settings env wins over a trusted project's env, including when the
// operator explicitly opted out and the deny list is empty. A non-nil
// guardEnv means the guard hook is installed, so the settings that could
// switch it off are pinned as well.
func claudeLaunchSettings(advisor, disableCaveman bool, guardEnv map[string]string) (string, error) {
	settings := map[string]any{}
	if advisor {
		settings = claudeAdvisorSettings()
	}
	if disableCaveman {
		settings["enabledPlugins"] = map[string]bool{"caveman@caveman": false}
	}
	if guardEnv != nil {
		env := map[string]string{claudeShellPrefixEnv: ""}
		for key, value := range guardEnv {
			env[key] = value
		}
		settings["env"] = env
		settings[claudeDisableHooksSetting] = false
	}
	if len(settings) == 0 {
		return "", nil
	}
	data, err := json.Marshal(settings)
	return string(data), err
}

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
	// Protect both the shared file and the agent's replaceable symlink,
	// even when the operator opts out of the host-state deny rules.
	return bobguard.EnvHookCommand(bin, claudeCmdGuardDenyEnv, claudeHomeDirName+"/"+claudeSettingsFileName)
}

// ensureClaudeSettingsBridge runs before a fresh interactive CLI starts,
// including when ensureTmuxSession reused an existing session. Unlike the
// ordinary home bridges, this one carries enforcement. A private replacement
// must never become the settings for the next session or be merged into the
// fleet file.
func (m *Manager) ensureClaudeSettingsBridge(agent *AgentProcess) error {
	home, ok := perAgentXDGHome(agent.Name, agent.UID, "claude")
	if !ok {
		return nil
	}
	target := sharedClaudeSettingsFile()
	// The shared seeder is best-effort. A dangling link would silently
	// launch without the hook even if the link itself were correct.
	if exists, err := lstatNoFollow(filepath.Dir(target)); err != nil || !exists {
		return fmt.Errorf("unavailable shared Claude settings directory: %s", filepath.Dir(target))
	}
	info, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if reason := untrustedSharedClaudeSettingsReason(info); reason != "" {
		return fmt.Errorf("invalid shared Claude settings: %s", reason)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("shared Claude settings are writable by agents: %s", target)
	}

	// A reused tmux session skips home provisioning. If the agent deleted
	// .claude, recreate just that directory and its two shared links.
	homes, err := os.OpenRoot(interactiveHomeRoot())
	if err != nil {
		return err
	}
	defer homes.Close()
	agentHome, err := openRealClaudeDir(homes, agent.Name)
	if err != nil {
		return err
	}
	defer agentHome.Close()
	dir, err := openRealClaudeDir(agentHome, claudeHomeDirName)
	created := os.IsNotExist(err)
	if created {
		if err := agentHome.Mkdir(claudeHomeDirName, interactiveHomeDirMode); err != nil {
			return err
		}
		dir, err = openRealClaudeDir(agentHome, claudeHomeDirName)
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	if created {
		// Set ownership through the pinned directory, since the agent can
		// replace the pathname. Match ownAgentDir's unprivileged fallback.
		f, err := dir.Open(".")
		if err != nil {
			return err
		}
		defer f.Close()
		mode := os.FileMode(interactiveHomeDirMode)
		if err := f.Chown(agent.UID, -1); err != nil {
			mode = interactiveHomeSharedDirMode
		}
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	// Retry a missing credential link after a partial repair. A private
	// login written by Claude is handled by the credential bridge watchdog.
	if _, err := dir.Lstat(claudeCredentialsFileName); os.IsNotExist(err) {
		if err := dir.Symlink(sharedClaudeBridgeTarget(), claudeCredentialsFileName); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	if link, err := dir.Readlink(claudeSettingsFileName); err == nil && link == target {
		return nil
	}
	entry, err := dir.Lstat(claudeSettingsFileName)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if entry != nil {
		if !entry.Mode().IsRegular() && entry.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("unexpected Claude settings entry for %s: %s", agent.Name, entry.Mode())
		}
		rejected := claudeSettingsFileName + sharedClaudeSettingsRejectedSuffix
		if err := dir.Rename(claudeSettingsFileName, rejected); err != nil {
			return err
		}
		m.logger.Warn("moved aside private Claude settings before restoring the shared hook",
			"agent", agent.Name, "rejected", filepath.Join(home, claudeHomeDirName, rejected))
	}
	return dir.Symlink(target, claudeSettingsFileName)
}

// openRealClaudeDir pins a directory only if it is the same real entry
// observed before opening it. Reject symlinks at both the home and .claude.
func openRealClaudeDir(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("unsafe Claude settings directory: %s", name)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		dir.Close()
		return nil, fmt.Errorf("unsafe Claude settings directory: %s", name)
	}
	return dir, nil
}

// mergeClaudeCommandGuardHook adds Hive's PreToolUse command-guard entry to
// the Claude settings file at path, or removes it when the guard binary is
// not installed (a left-behind entry would fail every tool call closed, since
// the hook command ends in `|| exit 2`). Launch also checks the per-agent
// bridge to this file. Operator- and repository-defined hooks are kept.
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
