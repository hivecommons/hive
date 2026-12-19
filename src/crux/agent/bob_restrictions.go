package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/hivecommons/hive/crux/bobguard"
	"github.com/hivecommons/hive/crux/config"
)

// Bob (bobshell 2.x) per-agent MCP and command restrictions (#24450, #24456).
//
// MCP: Bob reads `<workspace>/.bob/mcp.json`, so each agent gets its own file
// in its work dir, derived from `connections: type: mcp`. Secrets are never
// written: an `auth.type: env` token becomes `${env:VAR}`, which Bob expands
// from its process environment (the same variable hive already exports into
// the agent session, see agentEnvPairs).
//
// Commands: Bob only honours `approval.allowedExecutors[].deniedCommands`
// from the GLOBAL settings file, which the per-agent `.bob/settings` bridge
// shares fleet-wide. An agent with deny rules therefore gets a real per-agent
// settings dir (a copy of the shared file plus its own deny list), marked so
// it can be retired when the rules go away. Denied commands hold under
// auto-approve (Bob documents them as always denied).

const (
	bobWorkspaceDirName   = ".bob"
	bobMCPFileName        = "mcp.json"
	bobSettingsDirName    = "settings"
	bobSettingsFileName   = "settings.json"
	bobRestrictedMarker   = ".hive-restricted"
	bobExecuteCommandTool = "execute_command"
	bobApprovalKey        = "approval"
	bobAllowedExecutorKey = "allowedExecutors"
	bobMCPFileMode        = 0o644
	bobWorkspaceDirMode   = 0o755

	// BobHostStateBypassEnv is the opt-out for the host-state command denials
	// hive applies to every bob agent, named like hostStateBypassEnv.
	BobHostStateBypassEnv = bobguard.HostStateBypassEnv

	bobMCPPatternPrefix = "mcp__"
)

var bobBashDenyRe = regexp.MustCompile(`^Bash\(([^()]+?)(?::\*|\s\*)?\)$`)

// bobRestrictions is the Bob-native form of an agent's tool rules.
type bobRestrictions struct {
	// DeniedCommands are command prefixes (Bob matches whole words).
	DeniedCommands []string
	// DisabledServers are MCP servers denied as a whole.
	DisabledServers map[string]bool
	// DisabledTools maps server name to denied tool names.
	DisabledTools map[string][]string
	// AlwaysAllow maps server name to auto-approved tool names.
	AlwaysAllow map[string][]string
}

func bobHostStateBypassed() bool {
	return bobguard.HostStateBypassed()
}

// bobRestrictionsFor translates claude-style tool rules (`Bash(rm:*)`,
// `mcp__server__tool`, `mcp__server`) plus the host-state floor.
func bobRestrictionsFor(tools *config.ToolsConfig) bobRestrictions {
	r := bobRestrictions{
		DisabledServers: map[string]bool{},
		DisabledTools:   map[string][]string{},
		AlwaysAllow:     map[string][]string{},
	}
	var patterns []string
	if !bobHostStateBypassed() {
		patterns = append(patterns, strings.Split(claudeHostStateDenyTools, ",")...)
	}
	for _, rule := range tools.EffectiveRules() {
		switch rule.Action {
		case "deny":
			patterns = append(patterns, rule.Pattern)
		case "allow":
			if server, tool, ok := splitMCPPattern(rule.Pattern); ok && tool != "" && tool != "*" {
				r.AlwaysAllow[server] = appendUnique(r.AlwaysAllow[server], tool)
			}
		}
	}
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if m := bobBashDenyRe.FindStringSubmatch(p); m != nil {
			if cmd := strings.TrimSpace(m[1]); cmd != "" {
				r.DeniedCommands = appendUnique(r.DeniedCommands, cmd)
			}
			continue
		}
		if server, tool, ok := splitMCPPattern(p); ok {
			if tool == "" || tool == "*" {
				r.DisabledServers[server] = true
			} else {
				r.DisabledTools[server] = appendUnique(r.DisabledTools[server], tool)
			}
		}
	}
	sort.Strings(r.DeniedCommands)
	return r
}

// splitMCPPattern splits `mcp__<server>__<tool>`; the tool is empty for
// `mcp__<server>`.
func splitMCPPattern(p string) (server, tool string, ok bool) {
	if !strings.HasPrefix(p, bobMCPPatternPrefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(p, bobMCPPatternPrefix)
	server, tool, _ = strings.Cut(rest, "__")
	if server == "" {
		return "", "", false
	}
	return server, tool, true
}

func appendUnique(list []string, v string) []string {
	for _, e := range list {
		if e == v {
			return list
		}
	}
	return append(list, v)
}

// bobMCPServer maps one connection to a Bob mcp.json entry, or nil when the
// connection cannot be expressed without writing a secret.
func bobMCPServer(conn config.ConnectionConfig) map[string]any {
	uri := strings.TrimSpace(conn.URI)
	envAuth := conn.Auth != nil && conn.Auth.Type == "env" && mcpEnvVarRe.MatchString(conn.Auth.EnvVar)
	switch {
	case strings.HasPrefix(uri, "http://"), strings.HasPrefix(uri, "https://"):
		u, err := url.Parse(uri)
		if err != nil || u.User != nil {
			return nil
		}
		server := map[string]any{"url": uri}
		if envAuth {
			server["headers"] = map[string]string{"Authorization": "Bearer ${env:" + conn.Auth.EnvVar + "}"}
		}
		return server
	case strings.HasPrefix(uri, "stdio://"):
		fields := strings.Fields(strings.TrimPrefix(uri, "stdio://"))
		if len(fields) == 0 {
			return nil
		}
		server := map[string]any{"command": fields[0]}
		if len(fields) > 1 {
			server["args"] = fields[1:]
		}
		if envAuth {
			server["env"] = map[string]string{conn.Auth.EnvVar: "${env:" + conn.Auth.EnvVar + "}"}
		}
		return server
	}
	return nil
}

// bobMCPConfig renders `.bob/mcp.json`, or nil when there is nothing to write.
func bobMCPConfig(conns []config.ConnectionConfig, r bobRestrictions) ([]byte, error) {
	servers := map[string]map[string]any{}
	for i, conn := range conns {
		if conn.Type != "mcp" || conn.URI == "" {
			continue
		}
		server := bobMCPServer(conn)
		if server == nil {
			continue
		}
		name := conn.Name
		if name == "" {
			name = fmt.Sprintf("mcp-%d", i)
		}
		if r.DisabledServers[name] {
			server["disabled"] = true
		}
		if tools := r.DisabledTools[name]; len(tools) > 0 {
			sort.Strings(tools)
			server["disabledTools"] = tools
		}
		if tools := r.AlwaysAllow[name]; len(tools) > 0 {
			sort.Strings(tools)
			server["alwaysAllow"] = tools
		}
		servers[name] = server
	}
	if len(servers) == 0 {
		return nil, nil
	}
	return json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
}

// applyBobMCPConfig writes or removes the agent's `.bob/mcp.json`.
func (m *Manager) applyBobMCPConfig(agentName, agentDir string, conns []config.ConnectionConfig, r bobRestrictions) {
	data, err := bobMCPConfig(conns, r)
	path := filepath.Join(agentDir, bobWorkspaceDirName, bobMCPFileName)
	if err != nil {
		m.logger.Warn("bob mcp config: marshal failed", "agent", agentName, "error", err)
		return
	}
	if data == nil {
		if rerr := os.Remove(path); rerr != nil && !os.IsNotExist(rerr) {
			m.logger.Warn("bob mcp config: remove failed", "agent", agentName, "path", path, "error", rerr)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), bobWorkspaceDirMode); err != nil {
		m.logger.Warn("bob mcp config: mkdir failed", "agent", agentName, "error", err)
		return
	}
	if err := os.WriteFile(path, data, bobMCPFileMode); err != nil {
		m.logger.Warn("bob mcp config: write failed", "agent", agentName, "path", path, "error", err)
		return
	}
	m.logger.Info("bob mcp config written", "agent", agentName, "path", path)
}

// withBobDeniedCommands returns settings with deniedCommands merged into the
// execute_command executor, preserving every other key and approved command.
func withBobDeniedCommands(settings map[string]any, denied []string) map[string]any {
	return bobguard.MergeDeniedCommands(settings, denied)
}

// bobGuardBinary locates the hook helper. It is a variable so tests can point
// it at a fake.
var bobGuardBinary = func() string {
	p, err := exec.LookPath(bobguard.GuardBinaryName)
	if err != nil {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return ""
}

// applyBobCommandDenials gives a restricted agent its own settings dir, or
// retires a previously made one once the rules are gone so the shared bridge
// returns. home is the per-agent HOME.
func (m *Manager) applyBobCommandDenials(agentName, home string, uid int, r bobRestrictions) {
	dir := filepath.Join(home, bobWorkspaceDirName, bobSettingsDirName)
	shared := filepath.Join(sharedAgentHome, bobWorkspaceDirName, bobSettingsDirName)
	marker := filepath.Join(dir, bobRestrictedMarker)
	_, markerErr := os.Stat(marker)
	restricted := markerErr == nil

	if len(r.DeniedCommands) == 0 {
		if restricted {
			if err := os.RemoveAll(dir); err != nil {
				m.logger.Warn("bob restrictions: retire failed", "agent", agentName, "dir", dir, "error", err)
				return
			}
			m.bridgeHomeEntry(agentName, dir, shared)
		}
		return
	}

	settings := map[string]any{}
	if data, err := os.ReadFile(filepath.Join(shared, bobSettingsFileName)); err == nil {
		if uerr := json.Unmarshal(data, &settings); uerr != nil {
			settings = map[string]any{}
		}
	}
	// Replace the shared-settings bridge with a real directory. A real
	// directory that is not ours is left alone.
	if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if rerr := os.Remove(dir); rerr != nil {
			m.logger.Warn("bob restrictions: cannot replace settings bridge; deny rules NOT applied",
				"agent", agentName, "dir", dir, "error", rerr)
			return
		}
	} else if err == nil && !restricted {
		m.logger.Warn("bob restrictions: per-agent settings dir is not hive-managed; deny rules NOT applied",
			"agent", agentName, "dir", dir)
		return
	}
	if err := os.MkdirAll(dir, config.BobSettingsDirMode); err != nil {
		m.logger.Warn("bob restrictions: mkdir failed", "agent", agentName, "dir", dir, "error", err)
		return
	}
	settings = withBobDeniedCommands(settings, r.DeniedCommands)
	// Global hooks run in every folder, so the guard hook lives here for the
	// hub path. Without the helper binary Bob's own prefix matching is all
	// that applies, which the log says.
	hookCmd := ""
	if bin := bobGuardBinary(); bin != "" {
		hookCmd = bobguard.HookCommand(bin, r.DeniedCommands)
		settings = bobguard.WithGuardHook(settings, hookCmd)
	} else {
		m.logger.Warn("bob restrictions: hive-bob-guard not found; only Bob's prefix matching applies",
			"agent", agentName)
	}
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		m.logger.Warn("bob restrictions: marshal failed", "agent", agentName, "error", err)
		return
	}
	// An ordered slice, not a map: a tolerated file must not end the launch
	// before the other file is written and the directory is owned.
	files := []struct {
		path string
		body []byte
	}{
		{filepath.Join(dir, bobSettingsFileName), out},
		{marker, []byte("managed by hive; remove the agent's tool deny rules to restore the shared settings\n")},
	}
	for _, f := range files {
		path, body := f.path, f.body
		if err := writeBobRestrictionFile(path, body); err != nil {
			if errors.Is(err, fs.ErrPermission) && bobRestrictionFileCurrent(path, body, r.DeniedCommands, hookCmd) {
				// The agent UID owns the file and directory from the previous
				// launch and the hive cannot replace them, but the file on
				// disk already carries the deny rules (and the guard hook
				// when the helper exists), so nothing needs repair (#24925).
				m.logger.Info("bob restrictions: file owned by agent already carries the deny rules", "agent", agentName, "path", path)
				continue
			}
			m.logger.Warn("bob restrictions: write failed", "agent", agentName, "path", path, "error", err)
			return
		}
		// Bob rewrites settings.json at startup as the agent UID. The hive runs
		// as dev and cannot chown on unprivileged deployments, and WriteFile's
		// mode is umask-reduced (0644), so without this chmod the file stays
		// dev:node read-only to the agent: Bob exits with EACCES on every
		// launch and the agent never becomes ready (#24563). 0664 is the
		// shared file's mode, reached through group node.
		if err := ensureBobRestrictionFileMode(path); err != nil {
			m.logger.Warn("bob restrictions: chmod failed", "agent", agentName, "path", path, "error", err)
		}
		if uid > 0 {
			_ = os.Chown(path, uid, -1)
		}
	}
	m.ownAgentDir(agentName, dir, uid)
	m.logger.Info("bob command denials applied", "agent", agentName, "denied", r.DeniedCommands)
}

// bobChmod is os.Chmod; a variable so tests can simulate a file the hive
// does not own.
var bobChmod = os.Chmod

// ensureBobRestrictionFileMode sets path to config.BobSettingsFileMode. Once
// a launch has chowned the file to the agent UID, the hive can still rewrite
// it through group node, but chmod needs ownership and fails with EPERM on
// every relaunch (#25524). That is only a failure when the file lacks the
// mode bits: a file that already grants them needs no repair.
func ensureBobRestrictionFileMode(path string) error {
	err := bobChmod(path, config.BobSettingsFileMode)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if info, serr := os.Stat(path); serr == nil &&
		info.Mode().Perm()&config.BobSettingsFileMode == config.BobSettingsFileMode {
		return nil
	}
	return err
}

// writeBobRestrictionFile writes body to path. When the existing file is not
// writable (left owned by the agent UID by a previous launch), it removes the
// file and writes again, which only needs write access to the directory. When
// the agent UID also owns the directory (ownAgentDir ran on the previous
// launch) the remove fails too and the original error is returned.
func writeBobRestrictionFile(path string, body []byte) error {
	err := os.WriteFile(path, body, config.BobSettingsFileMode)
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if rerr := os.Remove(path); rerr != nil {
		return err
	}
	return os.WriteFile(path, body, config.BobSettingsFileMode)
}

// bobRestrictionFileCurrent reports whether the file at path, which the hive
// could not overwrite, already enforces what the hive would have written. The
// agent UID owns the file and can edit it, so this reads it instead of
// assuming. The marker is compared byte for byte; settings.json is current
// when merging the deny list and guard hook into its own content changes
// nothing.
func bobRestrictionFileCurrent(path string, want []byte, denied []string, hookCmd string) bool {
	have, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	if filepath.Base(path) != bobSettingsFileName {
		return bytes.Equal(have, want)
	}
	var cur, merged map[string]any
	if json.Unmarshal(have, &cur) != nil || json.Unmarshal(have, &merged) != nil {
		return false
	}
	merged = withBobDeniedCommands(merged, denied)
	if hookCmd != "" {
		merged = bobguard.WithGuardHook(merged, hookCmd)
	}
	// The merge may add typed slices; round-trip through JSON so both sides
	// hold the generic types json.Unmarshal produces before comparing.
	raw, err := json.Marshal(merged)
	if err != nil {
		return false
	}
	var norm map[string]any
	if json.Unmarshal(raw, &norm) != nil {
		return false
	}
	return reflect.DeepEqual(cur, norm)
}

// applyBobAgentConfig is the launch hook for MCP connections and restrictions.
// The per-launch hive-task MCP connection is deliberately not used: its URI
// carries a launch token, which must not reach disk.
func (m *Manager) applyBobAgentConfig(agent *AgentProcess, backend, agentDir string) {
	if backend != bobBackend {
		return
	}
	r := bobRestrictionsFor(agent.Config.Tools)
	m.applyBobMCPConfig(agent.Name, agentDir, agent.Config.Connections, r)
	m.applyBobCommandDenials(agent.Name, bobStateHome(agent.Name, agent.UID, backend), agent.UID, r)
	m.applyBobWorkspaceGuard(agent.Name, agentDir, r)
}

// applyBobWorkspaceGuard writes the same settings and hook the contributor
// local path uses into the agent's work dir (#24445), through the code shared
// in bobguard. Failure is logged loudly; the per-agent global settings above
// remain the hub path's primary control.
func (m *Manager) applyBobWorkspaceGuard(agentName, agentDir string, r bobRestrictions) {
	if len(r.DeniedCommands) == 0 {
		return
	}
	bin := bobGuardBinary()
	if bin == "" {
		return
	}
	if err := bobguard.InstallWorkspace(agentDir, bin, r.DeniedCommands); err != nil {
		m.logger.Warn("bob restrictions: workspace guard NOT applied", "agent", agentName, "error", err)
	}
}
