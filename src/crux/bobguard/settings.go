package bobguard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hivecommons/hive/crux/cmdguard"
)

const (
	// GuardBinaryName is the helper that serves as the PreToolUse hook for
	// every backend whose settings can carry one (Bob since #24445, Claude
	// Code since #27900). The name is historical: it says "bob" because Bob
	// was the first wired backend.
	GuardBinaryName = "hive-bob-guard"
	// HostStateBypassEnv is the opt-out for the host-state denials, shared by
	// the hub and local paths.
	HostStateBypassEnv = "HIVE_BOB_DANGEROUSLY_ALLOW_HOST_STATE" // #nosec G101 -- env var name, not a secret value

	// BlockExitCode is the PreToolUse exit code that blocks the tool call.
	BlockExitCode = cmdguard.BlockExitCode

	workspaceDirName    = ".bob"
	settingsFileName    = "settings.json"
	settingsFileMode    = 0o644
	workspaceDirMode    = 0o755
	executeCommandTool  = "execute_command"
	approvalKey         = "approval"
	allowedExecutorsKey = "allowedExecutors"
	preToolUseEvent     = "PreToolUse"
	hookTimeoutSeconds  = 10
)

// HostStateCommands are denied for every Bob agent unless the operator opts
// out. They mirror claudeHostStateDenyTools in src/crux/agent; a test keeps
// the two lists identical.
var HostStateCommands = []string{
	"sudo", "pkexec", "doas", "su",
	"rpm-ostree", "bootc", "ostree", "grubby", "bootctl", "efibootmgr",
}

// DefaultApprovedCommands mirrors bobshell's built-in read-only auto-approve
// list. It is written only when Hive has to create the execute_command entry,
// so adding a deny list does not change what is auto-approved.
var DefaultApprovedCommands = []string{
	"cat", "git diff", "git log", "git rev-parse", "git show", "git status",
	"grep", "head", "tail", "ls", "sort", "wc", "which", "du", "df",
}

// HostStateBypassed reports whether the operator opted out of the host-state
// denials.
func HostStateBypassed() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(HostStateBypassEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// AppendUnique appends v when it is not already in list.
func AppendUnique(list []string, v string) []string {
	for _, e := range list {
		if e == v {
			return list
		}
	}
	return append(list, v)
}

// MergeDeniedCommands returns settings with denied merged into the
// execute_command executor, preserving every other key and approved command.
func MergeDeniedCommands(settings map[string]any, denied []string) map[string]any {
	if settings == nil {
		settings = map[string]any{}
	}
	approval, ok := settings[approvalKey].(map[string]any)
	if !ok {
		approval = map[string]any{}
		settings[approvalKey] = approval
	}
	executors, _ := approval[allowedExecutorsKey].([]any)
	for _, e := range executors {
		entry, ok := e.(map[string]any)
		if !ok || entry["toolId"] != executeCommandTool {
			continue
		}
		var merged []string
		existing, _ := entry["deniedCommands"].([]any)
		for _, d := range existing {
			if s, ok := d.(string); ok {
				merged = AppendUnique(merged, s)
			}
		}
		for _, d := range denied {
			merged = AppendUnique(merged, d)
		}
		entry["deniedCommands"] = merged
		return settings
	}
	approval[allowedExecutorsKey] = append(executors, map[string]any{
		"toolId":           executeCommandTool,
		"approvedCommands": DefaultApprovedCommands,
		"deniedCommands":   denied,
	})
	return settings
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// HookCommand is the shell command Bob runs for every tool call. The trailing
// `|| exit 2` matters: Bob ignores every non-zero exit except 2, so a missing
// or crashing guard binary must still block rather than allow.
func HookCommand(binary string, denied []string) string {
	parts := []string{shellQuote(binary), "check"}
	for _, d := range denied {
		parts = append(parts, "--deny", shellQuote(d))
	}
	return strings.Join(parts, " ") + fmt.Sprintf(" || exit %d", BlockExitCode)
}

// EnvHookCommand is the fleet-wide form of HookCommand, for backends whose
// settings file is shared by every agent (Claude Code's user settings): the
// per-agent deny rules cannot ride the command line, so they travel in the
// named environment variable and the guard reads them at hook runtime. Like
// HookCommand it fails closed. The caller can also protect the settings
// files that carry the hook, independently of the agent's deny rules.
func EnvHookCommand(binary, denyEnv string, protected ...string) string {
	parts := []string{shellQuote(binary), "check", "--deny-env", denyEnv}
	for _, marker := range protected {
		parts = append(parts, "--protect", shellQuote(marker))
	}
	return strings.Join(parts, " ") + fmt.Sprintf(" || exit %d", BlockExitCode)
}

func isGuardHook(h any) bool {
	m, ok := h.(map[string]any)
	if !ok {
		return false
	}
	cmd, _ := m["command"].(string)
	return strings.Contains(cmd, GuardBinaryName+"' check")
}

// hasGuardHook reports whether settings already carry Hive's PreToolUse hook.
func hasGuardHook(settings map[string]any) bool {
	hooks, _ := settings["hooks"].(map[string]any)
	groups, _ := hooks[preToolUseEvent].([]any)
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		inner, _ := gm["hooks"].([]any)
		for _, h := range inner {
			if isGuardHook(h) {
				return true
			}
		}
	}
	return false
}

// WithGuardHook adds Hive's PreToolUse hook, replacing any earlier Hive hook
// and keeping every hook the operator or repository defined.
func WithGuardHook(settings map[string]any, hookCommand string) map[string]any {
	if settings == nil {
		settings = map[string]any{}
	}
	hooks, ok := settings["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		settings["hooks"] = hooks
	}
	var kept []any
	groups, _ := hooks[preToolUseEvent].([]any)
	for _, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			kept = append(kept, g)
			continue
		}
		inner, _ := gm["hooks"].([]any)
		var rest []any
		for _, h := range inner {
			if !isGuardHook(h) {
				rest = append(rest, h)
			}
		}
		if len(rest) > 0 {
			gm["hooks"] = rest
			kept = append(kept, gm)
		}
	}
	// No matcher: the hook sees every tool call, so a differently named shell
	// tool is still checked.
	kept = append(kept, map[string]any{
		"hooks": []any{map[string]any{
			"type":    "command",
			"command": hookCommand,
			"timeout": hookTimeoutSeconds,
		}},
	})
	hooks[preToolUseEvent] = kept
	return settings
}

// WithoutGuardHook removes Hive's guard hook from settings, keeping every
// other hook. It is the inverse of WithGuardHook, for launch paths that must
// retire the entry (for example when the guard binary is no longer
// installed, so a left-behind entry would fail every tool call closed).
func WithoutGuardHook(settings map[string]any) map[string]any {
	hooks, ok := settings["hooks"].(map[string]any)
	if !ok {
		return settings
	}
	groups, _ := hooks[preToolUseEvent].([]any)
	var kept []any
	for _, g := range groups {
		gm, ok := g.(map[string]any)
		if !ok {
			kept = append(kept, g)
			continue
		}
		inner, _ := gm["hooks"].([]any)
		var rest []any
		for _, h := range inner {
			if !isGuardHook(h) {
				rest = append(rest, h)
			}
		}
		if len(rest) > 0 {
			gm["hooks"] = rest
			kept = append(kept, gm)
		}
	}
	if len(kept) > 0 {
		hooks[preToolUseEvent] = kept
	} else {
		delete(hooks, preToolUseEvent)
	}
	if len(hooks) == 0 {
		delete(settings, "hooks")
	}
	return settings
}

// DeniedFor returns the command rules for an agent: its own rules plus the
// host-state family unless the operator opted out.
func DeniedFor(own []string) []string {
	var out []string
	if !HostStateBypassed() {
		out = append(out, HostStateCommands...)
	}
	for _, d := range own {
		if d = strings.TrimSpace(d); d != "" {
			out = AppendUnique(out, d)
		}
	}
	return out
}

// InstallWorkspace writes `<dir>/.bob/settings.json` with the approval deny
// list and the guard hook. It fails closed: a guard binary that is not an
// absolute path to an existing file, an unreadable or malformed existing
// settings file, or a failed write all return an error and leave nothing
// half-applied.
func InstallWorkspace(dir, binary string, denied []string) error {
	if len(denied) == 0 {
		return fmt.Errorf("no deny rules to apply")
	}
	if !filepath.IsAbs(binary) {
		return fmt.Errorf("guard binary %q is not an absolute path", binary)
	}
	if filepath.Base(binary) != GuardBinaryName {
		return fmt.Errorf("guard binary %q must be named %s", binary, GuardBinaryName)
	}
	if info, err := os.Stat(binary); err != nil || info.IsDir() {
		return fmt.Errorf("guard binary %q is not available", binary)
	}
	target := filepath.Join(dir, workspaceDirName, settingsFileName)
	settings := map[string]any{}
	data, err := os.ReadFile(target)
	switch {
	case err == nil:
		if jerr := json.Unmarshal(data, &settings); jerr != nil {
			return fmt.Errorf("existing %s is not a JSON object: %w", target, jerr)
		}
	case !os.IsNotExist(err):
		return fmt.Errorf("reading %s: %w", target, err)
	}
	if hasGuardHook(settings) {
		dropDenied(settings)
	}
	settings = MergeDeniedCommands(settings, denied)
	settings = WithGuardHook(settings, HookCommand(binary, denied))
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), workspaceDirMode); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".settings-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(out, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), settingsFileMode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// dropDenied clears the execute_command deny list written by an earlier
// install so a rule removed from the config does not linger.
func dropDenied(settings map[string]any) {
	approval, _ := settings[approvalKey].(map[string]any)
	executors, _ := approval[allowedExecutorsKey].([]any)
	for _, e := range executors {
		if entry, ok := e.(map[string]any); ok && entry["toolId"] == executeCommandTool {
			delete(entry, "deniedCommands")
		}
	}
}
