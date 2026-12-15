package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/hivecommons/hive/crux"
)

// Inspect as the agent, whose home and plugin registry may not be readable by
// the manager. Do not edit the registry: Claude can update it concurrently.
const cavemanHookProbe = `
const fs = require('fs');
const path = require('path');
const home = process.env.CAVEMAN_HOME;
const workdir = path.resolve(process.env.CAVEMAN_WORKDIR);
const registry = path.join(home, '.claude', 'plugins', 'installed_plugins.json');
function readJSON(file, nofollow) {
  let fd;
  try {
    fd = fs.openSync(file, fs.constants.O_RDONLY | fs.constants.O_NONBLOCK |
      (nofollow ? fs.constants.O_NOFOLLOW : 0));
  } catch (err) {
    if (err.code === 'ENOENT') return null;
    throw err;
  }
  try {
    const stat = fs.fstatSync(fd);
    const maxBytes = 1024 * 1024;
    if (!stat.isFile() || stat.size > maxBytes) throw new Error('settings or plugin registry is not a regular file or is too large');
    const buf = Buffer.alloc(maxBytes + 1);
    let length = 0;
    while (length < buf.length) {
      const n = fs.readSync(fd, buf, length, buf.length - length, null);
      if (!n) break;
      length += n;
    }
    if (length > maxBytes) throw new Error('settings or plugin registry is too large');
    return JSON.parse(buf.toString('utf8', 0, length));
  } finally { fs.closeSync(fd); }
}
let enabled;
for (const file of [
  path.join(home, '.claude', 'settings.json'),
  path.join(workdir, '.claude', 'settings.json'),
  path.join(workdir, '.claude', 'settings.local.json'),
]) {
  const settings = readJSON(file, false);
  const value = settings && settings.enabledPlugins && settings.enabledPlugins['caveman@caveman'];
  if (typeof value === 'boolean') enabled = value;
}
if (enabled === false) {
  console.log('{"missing":[],"healthy":false}');
  process.exit(0);
}
const data = readJSON(registry, true);
const plugins = (data && data.plugins) || {};
const item = plugins['caveman@caveman'];
const entries = item ? (Array.isArray(item) ? item : [item]) : [];
const missing = [];
let healthy = false;
for (const entry of entries) {
  if (!entry || typeof entry.installPath !== 'string') continue;
  if (entry.scope === 'project' || entry.scope === 'local') {
    if (typeof entry.projectPath !== 'string' || path.resolve(entry.projectPath) !== workdir) continue;
  } else if (entry.scope !== 'user') {
    continue;
  }
  const tracker = path.join(entry.installPath, 'src', 'hooks', 'caveman-mode-tracker.js');
  try { fs.statSync(tracker); healthy = true; }
  catch (err) { if (err.code === 'ENOENT') missing.push(tracker); else throw err; }
}
console.log(JSON.stringify({ missing, healthy }));
`

const cavemanProbeOutputLimit = 64 * 1024

type cavemanProbeOutput struct {
	bytes.Buffer
	truncated bool
}

func (out *cavemanProbeOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := cavemanProbeOutputLimit - out.Len()
	if remaining < n {
		out.truncated = true
		p = p[:remaining]
	}
	_, _ = out.Buffer.Write(p)
	return n, nil
}

type cavemanHookProbeResult struct {
	Missing []string `json:"missing"`
	Healthy bool     `json:"healthy"`
}

// cavemanRegistrationDrop removes caveman registrations whose hook file is
// missing from the agent's own plugin registry, and deletes their install
// directories under the agent's plugin cache, so the reinstall starts clean.
// It replaces `claude plugin uninstall`, which also rewrites the user
// settings.json: for per-UID agents that file is the hive-owned shared
// settings (#17059), so the CLI failed with EPERM and refused to uninstall
// (#24169). Settings are never touched here; enabledPlugins stays as hive and
// the operator set it. Runs before the CLI starts, so no writer races it.
const cavemanRegistrationDrop = `
const fs = require('fs');
const path = require('path');
const home = process.env.CAVEMAN_HOME;
const dir = path.join(home, '.claude', 'plugins');
const registry = path.join(dir, 'installed_plugins.json');
let fd;
try {
  fd = fs.openSync(registry, fs.constants.O_RDONLY | fs.constants.O_NONBLOCK | fs.constants.O_NOFOLLOW);
} catch (err) {
  if (err.code === 'ENOENT') process.exit(0);
  throw err;
}
let data;
try {
  const stat = fs.fstatSync(fd);
  if (!stat.isFile() || stat.size > 1024 * 1024) throw new Error('plugin registry is not a regular file or is too large');
  data = JSON.parse(fs.readFileSync(fd, 'utf8'));
} finally { fs.closeSync(fd); }
const plugins = (data && data.plugins) || {};
const item = plugins['caveman@caveman'];
if (!item) process.exit(0);
const entries = Array.isArray(item) ? item : [item];
let cacheRoot = null;
try { cacheRoot = fs.realpathSync(path.join(dir, 'cache')); } catch (err) { if (err.code !== 'ENOENT') throw err; }
const kept = [];
const broken = [];
for (const entry of entries) {
  if (!entry || typeof entry.installPath !== 'string') { kept.push(entry); continue; }
  try { fs.statSync(path.join(entry.installPath, 'src', 'hooks', 'caveman-mode-tracker.js')); kept.push(entry); }
  catch (err) { if (err.code === 'ENOENT') broken.push(entry.installPath); else throw err; }
}
if (!broken.length) process.exit(0);
if (kept.length) plugins['caveman@caveman'] = Array.isArray(item) ? kept : kept[0];
else delete plugins['caveman@caveman'];
const tmp = registry + '.hive-repair.' + process.pid;
fs.writeFileSync(tmp, JSON.stringify(data, null, 2), { mode: 0o600, flag: 'wx' });
fs.renameSync(tmp, registry);
for (const installPath of broken) {
  let resolved;
  try { resolved = fs.realpathSync(installPath); } catch (err) { if (err.code === 'ENOENT') continue; throw err; }
  if (!cacheRoot || !resolved.startsWith(cacheRoot + path.sep)) continue;
  if (kept.some((e) => e && typeof e.installPath === 'string' && path.resolve(e.installPath) === path.resolve(installPath))) continue;
  fs.rmSync(resolved, { recursive: true, force: true });
}
`

// runCavemanScript runs a node script as the agent (userSpec non-empty) or as
// the current user, with the agent's home and workdir in its environment.
func runCavemanScript(script, home, workdir, userSpec string) (*cavemanProbeOutput, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if userSpec == "" {
		cmd = exec.CommandContext(ctx, "node", "-e", script)
	} else {
		cmd = agentUserCommandContext(ctx, "su-exec", userSpec, "node", "-e", script)
	}
	// su-exec can reset HOME to the account's passwd entry.
	cmd.Env = agentSubprocessEnv("HOME="+home, "CAVEMAN_HOME="+home, "CAVEMAN_WORKDIR="+workdir)
	var out cavemanProbeOutput
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, out.String())
	}
	return &out, nil
}

// dropBrokenCavemanRegistration runs cavemanRegistrationDrop for the agent.
func dropBrokenCavemanRegistration(home, workdir, userSpec string) error {
	if _, err := runCavemanScript(cavemanRegistrationDrop, home, workdir, userSpec); err != nil {
		return fmt.Errorf("drop broken caveman registration: %w", err)
	}
	return nil
}

func inspectCavemanHooks(home, workdir, userSpec string) (cavemanHookProbeResult, error) {
	out, err := runCavemanScript(cavemanHookProbe, home, workdir, userSpec)
	if err != nil {
		return cavemanHookProbeResult{}, fmt.Errorf("inspect caveman plugin: %w", err)
	}
	if out.truncated {
		return cavemanHookProbeResult{}, fmt.Errorf("inspect caveman plugin: output exceeds %d bytes", cavemanProbeOutputLimit)
	}
	var result cavemanHookProbeResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		return cavemanHookProbeResult{}, fmt.Errorf("parse caveman inspection: %w", err)
	}
	return result, nil
}

// cavemanHookSettings disables only the broken plugin for this launch, without
// changing shared user settings or racing a registry writer. Any advisor hook
// is retained in the same flag settings object.
func cavemanHookSettings(advisor bool) (string, error) {
	settings := map[string]any{}
	if advisor {
		if err := json.Unmarshal([]byte(claudeAdvisorSettings()), &settings); err != nil {
			return "", err
		}
	}
	settings["enabledPlugins"] = map[string]bool{"caveman@caveman": false}
	data, err := json.Marshal(settings)
	return string(data), err
}

func (m *Manager) cavemanHooksMissing(agent *AgentProcess) (bool, bool) {
	home := AgentHome(agent.Name, agent.UID, "claude")
	userSpec := ""
	if agent.UID == 0 {
		home = os.Getenv("HOME")
		if home == "" {
			home = "/root"
		}
	} else {
		userSpec = m.agentExecUserSpec(agent)
	}
	result, err := inspectCavemanHooks(home, filepath.Join(m.workDir, agent.Name), userSpec)
	if err != nil {
		m.logger.Warn("failed to inspect caveman plugin hooks", "agent", agent.Name, "path", filepath.Join(home, ".claude", "plugins", "installed_plugins.json"), "error", err)
		return false, false
	}
	if len(result.Missing) > 0 {
		if result.Healthy {
			m.logger.Warn("caveman has both healthy and missing installations; active plugin is ambiguous", "agent", agent.Name, "path", result.Missing[0])
			m.observeCondition(crux.ClassCavemanPluginMissing, agent.Name, "Caveman has both healthy and missing installations; inspect plugin scopes and reinstall the broken copy.", result.Missing[0])
			return false, false
		}
		for _, path := range result.Missing {
			m.logger.Warn("caveman hook missing; disabling plugin for this launch", "agent", agent.Name, "path", path)
		}
		m.observeCondition(crux.ClassCavemanPluginMissing, agent.Name, "Caveman plugin hook is missing; plugin disabled for this launch. Reinstall the plugin for this agent.", result.Missing[0])
		return true, false
	}
	// A surviving pane may still have the plugin disabled. The caller only
	// clears the condition after it actually starts a fresh CLI.
	return false, true
}
