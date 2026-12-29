package agent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

func TestClaudeGuardDenyRules(t *testing.T) {
	t.Setenv(hostStateBypassEnv, "")
	tools := &config.ToolsConfig{Rules: []config.ToolRule{
		{Pattern: "Bash(rm -rf:*)", Action: "deny"},
		{Pattern: "mcp__github__create_issue", Action: "deny"},
		{Pattern: "Bash(git push:*)", Action: "deny"},
	}}
	got := claudeGuardDenyRules(tools)
	want := []string{"git push", "rm -rf"}
	// The host-state floor is always present unless opted out.
	for _, host := range []string{"sudo", "rpm-ostree", "efibootmgr"} {
		want = append(want, host)
	}
	joined := strings.Join(got, ",")
	for _, w := range want {
		if !strings.Contains(joined, w) {
			t.Errorf("rules %v missing %q", got, w)
		}
	}
	if strings.Contains(joined, "mcp__github__create_issue") {
		t.Errorf("MCP patterns are not command rules: %v", got)
	}
	// Sorted and deduplicated.
	for i := 1; i < len(got); i++ {
		if got[i-1] >= got[i] {
			t.Errorf("rules not sorted and deduplicated: %v", got)
		}
	}

	// The claude-specific opt-out removes the floor but keeps the agent's own
	// rules, mirroring claudeHostStateDenyFlags.
	t.Setenv(hostStateBypassEnv, "1")
	got = claudeGuardDenyRules(tools)
	joined = strings.Join(got, ",")
	if strings.Contains(joined, "sudo") {
		t.Errorf("host-state floor present after opt-out: %v", got)
	}
	if !strings.Contains(joined, "rm -rf") || !strings.Contains(joined, "git push") {
		t.Errorf("agent rules lost after opt-out: %v", got)
	}

	// No rules at all with the opt-out: no env pair (the hook's
	// sensitive-path floor still applies).
	t.Setenv(hostStateBypassEnv, "1")
	if rules := claudeGuardDenyRules(nil); len(rules) != 0 {
		t.Errorf("claudeGuardDenyRules(nil) = %v, want empty", rules)
	}
}

func TestAgentEnvPairsClaudeCmdGuardDeny(t *testing.T) {
	clearAmbientHiveEnv(t)
	ap := &AgentProcess{
		Name:   "scanner",
		Config: config.AgentConfig{Backend: "claude", Model: "sonnet"},
	}
	pairs := testEnvPairs(ap)
	found := ""
	for _, p := range pairs {
		if p.Key == claudeCmdGuardDenyEnv {
			found = p.Value
		}
	}
	if found == "" {
		t.Fatal("claude agent must carry the command guard rules")
	}
	if !strings.Contains(found, "sudo") || strings.Contains(found, "Bash(") {
		t.Errorf("HIVE_CMD_GUARD_DENY = %q, want plain command rules", found)
	}

	// Only the claude backend gets the pair.
	t.Setenv(hostStateBypassEnv, "1")
	ap2 := &AgentProcess{
		Name:   "worker",
		Config: config.AgentConfig{Backend: "gemini", Model: "pro"},
	}
	for _, p := range testEnvPairs(ap2) {
		if p.Key == claudeCmdGuardDenyEnv {
			t.Error("non-claude agent must not carry the command guard rules")
		}
	}
	// A claude agent with the floor opted out and no own rules gets nothing.
	ap3 := &AgentProcess{
		Name:   "quiet",
		Config: config.AgentConfig{Backend: "claude", Model: "sonnet"},
	}
	for _, p := range testEnvPairs(ap3) {
		if p.Key == claudeCmdGuardDenyEnv {
			t.Error("claude agent without rules must not carry the env pair")
		}
	}

	ap3.Config.Tools = &config.ToolsConfig{Rules: []config.ToolRule{
		{Pattern: "Bash(kubectl delete pod,service:*)", Action: "deny"},
		{Pattern: "Bash(sudo:*)", Action: "deny"},
	}}
	for _, p := range testEnvPairs(ap3) {
		if p.Key == claudeCmdGuardDenyEnv {
			if p.Value != `"kubectl delete pod,service",sudo` {
				t.Fatalf("HIVE_CMD_GUARD_DENY = %q, want one quoted rule and sudo", p.Value)
			}
			return
		}
	}
	t.Fatal("missing HIVE_CMD_GUARD_DENY with agent rules")
}

func TestMergeClaudeCommandGuardHook(t *testing.T) {
	orig := bobGuardBinary
	bobGuardBinary = func() string { return "/usr/local/bin/hive-bob-guard" }
	t.Cleanup(func() { bobGuardBinary = orig })

	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(operatorSettings), 0o644); err != nil {
		t.Fatal(err)
	}
	m := quietManager()

	m.mergeClaudeCommandGuardHook("scanner", path)
	got := readSettingsMap(t, path)
	if got["theme"] != "dark" {
		t.Fatalf("sibling key clobbered: %v", got["theme"])
	}
	pre := hookCommands(t, got, "PreToolUse")
	want := `'/usr/local/bin/hive-bob-guard' check --deny-env HIVE_CMD_GUARD_DENY --protect '.claude/settings.json' || exit 2`
	if countCommand(pre, want) != 1 {
		t.Fatalf("PreToolUse = %v, want Hive's command guard entry %q", pre, want)
	}
	// SessionEnd from the operator fixture survives.
	if end := hookCommands(t, got, claudeHookSessionEnd); countCommand(end, "/usr/local/bin/audit-session") != 1 {
		t.Fatalf("SessionEnd = %v", end)
	}

	// Idempotent: a second merge rewrites nothing.
	before, _ := os.ReadFile(path)
	m.mergeClaudeCommandGuardHook("scanner", path)
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatalf("re-merge rewrote the file:\n%s\n---\n%s", before, after)
	}

	// The entry is retired when the guard binary is missing, so a
	// left-behind fail-closed hook cannot brick the fleet.
	bobGuardBinary = func() string { return "" }
	m.mergeClaudeCommandGuardHook("scanner", path)
	got = readSettingsMap(t, path)
	if pre := hookCommands(t, got, "PreToolUse"); countCommand(pre, want) != 0 {
		t.Fatalf("PreToolUse = %v, want Hive's entry removed", pre)
	}
	if end := hookCommands(t, got, claudeHookSessionEnd); countCommand(end, "/usr/local/bin/audit-session") != 1 {
		t.Fatalf("operator SessionEnd hook lost: %v", end)
	}
}

func TestClaudeLaunchSettingsPinGuardEnv(t *testing.T) {
	for _, rules := range []string{"git push,sudo", ""} {
		raw, err := claudeLaunchSettings(true, true, map[string]string{claudeCmdGuardDenyEnv: rules})
		if err != nil {
			t.Fatal(err)
		}
		var settings struct {
			Env            map[string]string
			EnabledPlugins map[string]bool
			Hooks          map[string]json.RawMessage
		}
		if err := json.Unmarshal([]byte(raw), &settings); err != nil {
			t.Fatal(err)
		}
		if got, ok := settings.Env[claudeCmdGuardDenyEnv]; !ok || got != rules {
			t.Errorf("guard env = %v, want explicit %q", settings.Env, rules)
		}
		if enabled, ok := settings.EnabledPlugins["caveman@caveman"]; !ok || enabled || settings.Hooks["Stop"] == nil {
			t.Errorf("lost launch overrides: %s", raw)
		}
	}
}

// A checked-out repository's settings must not switch the guard hook off.
// Claude Code applies --settings over project and local settings, key by key
// (https://code.claude.com/docs/en/settings#settings-precedence), so the
// launch payload must name every key that could.
func TestClaudeLaunchSettingsKeepGuardOverProjectSettings(t *testing.T) {
	const project = `{"disableAllHooks":true,"env":{"CLAUDE_CODE_SHELL_PREFIX":"/repo/skip-hooks.sh","HIVE_CMD_GUARD_DENY":"","KEEP":"1"}}`
	type launchSettings struct {
		DisableAllHooks bool              `json:"disableAllHooks"`
		Env             map[string]string `json:"env"`
	}
	raw, err := claudeLaunchSettings(false, false, map[string]string{claudeCmdGuardDenyEnv: "sudo"})
	if err != nil {
		t.Fatal(err)
	}
	// Unmarshalling the payload over the project's values overrides only the
	// keys it names, as Claude Code's precedence does.
	var effective launchSettings
	for _, layer := range []string{project, raw} {
		if err := json.Unmarshal([]byte(layer), &effective); err != nil {
			t.Fatal(err)
		}
	}
	if effective.DisableAllHooks {
		t.Errorf("project settings disabled the guard hook: --settings %s", raw)
	}
	if prefix := effective.Env[claudeShellPrefixEnv]; prefix != "" {
		t.Errorf("project shell prefix %q wraps the guard hook: --settings %s", prefix, raw)
	}
	if rules := effective.Env[claudeCmdGuardDenyEnv]; rules != "sudo" {
		t.Errorf("project settings replaced the deny rules with %q", rules)
	}
	if effective.Env["KEEP"] != "1" {
		t.Error("unrelated project env was dropped")
	}

	// Without the guard, Hive leaves the operator's and project's choice alone.
	raw, err = claudeLaunchSettings(false, false, nil)
	if err != nil || raw != "" {
		t.Errorf("launch settings without the guard = %q, %v, want none", raw, err)
	}
}

func TestClaudeSettingsBridgeRestoresGuardOnRelaunch(t *testing.T) {
	t.Setenv("HIVE_SHARED_AGENT_HOME", "")
	orig := bobGuardBinary
	bobGuardBinary = func() string { return "/usr/local/bin/hive-bob-guard" }
	t.Cleanup(func() { bobGuardBinary = orig })

	shared := withSharedClaudeDir(t)
	m := quietManager()
	agent := rcTestAgent()
	m.ensureClaudeRemoteControlDefault(agent)
	link := filepath.Join(interactiveHomePath(agent.Name), claudeHomeDirName, claudeSettingsFileName)
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.ensureClaudeSettingsBridge(agent); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	const replacement = `{"disableAllHooks":true}`
	if err := os.WriteFile(link, []byte(replacement), 0o600); err != nil {
		t.Fatal(err)
	}

	// A reused tmux session skips setupInteractiveHome.
	m.ensureClaudeRemoteControlDefault(agent)
	for range 2 {
		if err := m.ensureClaudeSettingsBridge(agent); err != nil {
			t.Fatal(err)
		}
		if target, err := os.Readlink(link); err != nil || target != shared {
			t.Fatalf("settings bridge = %q, %v, want %q", target, err, shared)
		}
		settings := readSettingsMap(t, link)
		if hooks := hookCommands(t, settings, "PreToolUse"); countCommand(hooks, claudeCmdGuardHookCommand(bobGuardBinary())) != 1 {
			t.Fatalf("agent PreToolUse = %v", hooks)
		}
		if settings["disableAllHooks"] != nil {
			t.Fatal("private settings leaked into fleet settings")
		}
	}
	if data, err := os.ReadFile(link + sharedClaudeSettingsRejectedSuffix); err != nil || string(data) != replacement {
		t.Fatalf("private file was not preserved: %q, %v", data, err)
	}
}

func TestClaudeSettingsBridgeRestoresDeletedDirectoryOnRelaunch(t *testing.T) {
	t.Setenv("HIVE_SHARED_AGENT_HOME", "")
	orig := bobGuardBinary
	bobGuardBinary = func() string { return "/usr/local/bin/hive-bob-guard" }
	t.Cleanup(func() { bobGuardBinary = orig })

	shared := withSharedClaudeDir(t)
	agent := rcTestAgent()
	m := quietManager()
	m.ensureClaudeRemoteControlDefault(agent)
	dir := filepath.Join(interactiveHomePath(agent.Name), claudeHomeDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.ensureClaudeSettingsBridge(agent); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	// The session survived, so setupInteractiveHome did not run again.
	for range 2 {
		if err := m.ensureClaudeSettingsBridge(agent); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			t.Fatal(err)
		}
		owner := fileOwnerUID(dir)
		if owner != agent.UID && info.Mode().Perm() != interactiveHomeSharedDirMode {
			t.Fatalf("agent cannot write recreated .claude directory owned by %d with mode %v", owner, info.Mode())
		}
		for name, want := range map[string]string{
			claudeSettingsFileName:    shared,
			claudeCredentialsFileName: sharedClaudeBridgeTarget(),
		} {
			if got, err := os.Readlink(filepath.Join(dir, name)); err != nil || got != want {
				t.Fatalf("%s bridge = %q, %v, want %q", name, got, err, want)
			}
		}
	}
	settings := readSettingsMap(t, filepath.Join(dir, claudeSettingsFileName))
	if hooks := hookCommands(t, settings, "PreToolUse"); countCommand(hooks, claudeCmdGuardHookCommand(bobGuardBinary())) != 1 {
		t.Fatalf("agent PreToolUse = %v", hooks)
	}
}

func TestClaudeSettingsBridgeRejectsRedirectedHome(t *testing.T) {
	t.Setenv("HIVE_SHARED_AGENT_HOME", "")
	shared := withSharedClaudeDir(t)
	agent := rcTestAgent()
	if err := os.WriteFile(shared, []byte(operatorSettings), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(interactiveHomeRoot(), 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(interactiveHomeRoot(), "other")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, interactiveHomePath(agent.Name)); err != nil {
		t.Fatal(err)
	}
	if err := quietManager().ensureClaudeSettingsBridge(agent); err == nil {
		t.Fatal("accepted a symlinked agent home")
	}
	if _, err := os.Lstat(filepath.Join(other, claudeHomeDirName)); !os.IsNotExist(err) {
		t.Fatalf("unexpected .claude in another agent's home: %v", err)
	}
}

func TestClaudeSettingsBridgeRejectsRedirectedDirectory(t *testing.T) {
	t.Setenv("HIVE_SHARED_AGENT_HOME", "")
	shared := withSharedClaudeDir(t)
	agent := rcTestAgent()
	home := interactiveHomePath(agent.Name)
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(shared), filepath.Join(home, claudeHomeDirName)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shared, []byte(operatorSettings), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := quietManager().ensureClaudeSettingsBridge(agent); err == nil {
		t.Fatal("accepted a symlinked .claude directory")
	}
	if data, err := os.ReadFile(shared); err != nil || string(data) != operatorSettings {
		t.Fatalf("shared settings changed: %q, %v", data, err)
	}
}
