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

func inspectCavemanHooks(home, workdir, userSpec string) (cavemanHookProbeResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if userSpec == "" {
		cmd = exec.CommandContext(ctx, "node", "-e", cavemanHookProbe)
	} else {
		cmd = agentUserCommandContext(ctx, "su-exec", userSpec, "node", "-e", cavemanHookProbe)
	}
	// su-exec can reset HOME to the account's passwd entry.
	cmd.Env = agentSubprocessEnv("HOME="+home, "CAVEMAN_HOME="+home, "CAVEMAN_WORKDIR="+workdir)
	var out cavemanProbeOutput
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return cavemanHookProbeResult{}, fmt.Errorf("inspect caveman plugin: %w", ctx.Err())
	}
	if err != nil {
		return cavemanHookProbeResult{}, fmt.Errorf("inspect caveman plugin: %w: %s", err, out.String())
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
