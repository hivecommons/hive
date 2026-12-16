package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// installCavemanForAgent runs the backend-specific caveman installer before
// the agent CLI starts. Auto-activating backends (claude, copilot, gemini)
// get caveman wired in so it's active from message one. Per-session backends
// (goose, codex, aider) get the skill pre-installed; activation happens via
// /caveman command sent after launch.
func (m *Manager) installCavemanForAgent(agent *AgentProcess, backend string) {
	m.runCavemanInstall(agent, backend, false)
}

// runCavemanInstall runs the installer; force makes it reinstall even when it
// believes caveman is already installed (see repairCavemanForAgent).
func (m *Manager) runCavemanInstall(agent *AgentProcess, backend string, force bool) {
	mode := agent.Config.CavemanMode
	if mode == "" {
		return
	}

	// AgentHome so caveman's ~/.claude / ~/.copilot writes land in the same
	// HOME the agent's CLI runs with (per-agent layout, bridged to shared).
	home := AgentHome(agent.Name, agent.UID, backend)
	if agent.UID == 0 {
		home = os.Getenv("HOME")
		if home == "" {
			home = "/root"
		}
	}

	m.logger.Info("installing caveman", "agent", agent.Name, "backend", backend, "mode", mode, "force", force)

	// The installer must run AS THE AGENT USER, not as the hive user. Caveman
	// spawns the backend's own CLI (`claude plugin list` / `plugin install`,
	// caveman bin/install.js), and Claude Code rewrites $HOME/.claude.json
	// wholesale on every invocation. Run as the hive user with the agent's
	// HOME, that CLI cannot read the agent-owned 0600 session file, treats
	// the home as a fresh install, and replaces the signed-in session with a
	// blank skeleton — the agent drops to the login menu on its next start.
	// This is the #4596 wholesale-rewrite clobber reintroduced from inside
	// the manager, through the per-agent home layout that #4619 built to end
	// it. su-exec here matches every other command that touches the per-agent
	// HOME (tmuxCmd, setupCodexHome).
	userSpec := ""
	if agent.UID > 0 {
		userSpec = m.agentExecUserSpec(agent)
	}
	argv := cavemanInstallArgvForce(backend, mode, userSpec, force)
	if argv == nil {
		m.logger.Info("caveman not supported for backend", "backend", backend)
		return
	}

	agentDir := filepath.Join("/data/agents", agent.Name)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = agentDir
	npmCache := cavemanNpmCachePath(agentDir, agent.UID)
	// Under su-exec the installer is an agent-UID process: give it the minimal
	// helper environment, not the manager's (which holds hub-only secrets).
	// Without su-exec (UID 0, shared-home setups) it runs as hive itself and
	// keeps the full environment as before.
	if userSpec != "" {
		cmd.Env = agentSubprocessEnv("HOME="+home, "npm_config_cache="+npmCache)
	} else {
		cmd.Env = append(os.Environ(), "HOME="+home, "npm_config_cache="+npmCache)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		m.logger.Warn("caveman install failed", "agent", agent.Name, "error", err, "output", string(out))
	}
}

// cavemanInstallArgv builds the argv for a backend's caveman installer, or
// nil for backends caveman does not support. A non-empty userSpec prefixes
// the command with su-exec so the whole install — including the backend CLIs
// caveman spawns — runs as the agent user (see installCavemanForAgent for
// why that is load-bearing).
func cavemanInstallArgv(backend, mode, userSpec string) []string {
	return cavemanInstallArgvForce(backend, mode, userSpec, false)
}

// cavemanInstallArgvForce is cavemanInstallArgv with the installer's --force
// flag when force is set. Only the npx caveman installer (claude, copilot,
// gemini) takes it; `skills add` backends ignore force.
func cavemanInstallArgvForce(backend, mode, userSpec string, force bool) []string {
	// Use a commit archive so npm does not need git ls-remote or its SSH
	// fallback to fetch the installer on hosted agents. This is v1.9.1;
	// bump deliberately after checking --help (upstream removed --mode).
	// Keep the skills ref on the matching tag: `skills add` uses
	// `git clone --branch <ref>`, which cannot clone a bare commit SHA.
	// Bump both pins together so every backend installs the same release.

	const cavemanRef = "https://codeload.github.com/JuliusBrussee/caveman/tar.gz/0d95a81d35a9f2d123a5e9430d1cfc43d55f1bb0"
	const skillsRef = "JuliusBrussee/caveman#v1.9.1"
	// Upstream replaced `--mode full|minimal` with `--all` / `--minimal`
	// (--all = hooks + init).
	modeFlag := "--all"
	if mode == "minimal" {
		modeFlag = "--minimal"
	}

	var argv []string
	switch backend {
	case "claude":
		argv = []string{"npx", "-y", cavemanRef, "--", "--only", "claude", modeFlag}
	case "copilot":
		argv = []string{"npx", "-y", cavemanRef, "--", "--only", "copilot", "--with-init", modeFlag}
	case "gemini":
		argv = []string{"npx", "-y", cavemanRef, "--", "--only", "gemini", modeFlag}
	case "goose":
		argv = []string{"npx", "-y", "skills", "add", skillsRef, "-a", "goose", "-y"}
	case "codex":
		argv = []string{"npx", "-y", "skills", "add", skillsRef, "-a", "codex", "-y"}
	case "aider":
		argv = []string{"npx", "-y", "skills", "add", skillsRef, "-a", "aider-desk", "-y"}
	default:
		return nil
	}
	if force && argv[2] == cavemanRef {
		argv = append(argv, "--force")
	}
	if userSpec != "" {
		argv = append([]string{"su-exec", userSpec}, argv...)
	}
	return argv
}

// cavemanNpmCachePath returns the npm cache dir for an agent's caveman
// install. The shared npm cache under /data/home accumulates
// content-addressed entries owned by whichever UID wrote them first; npx
// then fails with EACCES on those shards and the agent launches without its
// proxy. A per-agent cache can never collide across UIDs.
//
// Caches written before the install ran as the agent user are owned by the
// hive user, and npm EACCESes on them the same way — so a cache owned by
// another UID is removed (best-effort; the hive user owns the old one and
// can), and one that cannot be removed is sidestepped with a per-UID path
// rather than allowed to fail the install.
func cavemanNpmCachePath(agentDir string, uid int) string {
	cache := filepath.Join(agentDir, ".npm-caveman-cache")
	if uid <= 0 {
		return cache
	}
	info, err := os.Stat(cache)
	if err != nil {
		return cache
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) == uid {
		return cache
	}
	if err := os.RemoveAll(cache); err == nil {
		return cache
	}
	return fmt.Sprintf("%s-u%d", cache, uid)
}

// repairCavemanForAgent drops a caveman plugin registration whose hook file
// is missing and reinstalls it, so the launch self-heals instead of only
// disabling the plugin. The drop edits only the agent's own plugin registry
// and cache, never the hive-owned shared settings.json (#24169).
//
// The reinstall is forced. Without --force the installer decides "already
// installed" from `claude plugin list` output matching /caveman/i, which the
// shared settings' enabledPlugins entry still produces after the drop; it
// then skipped `claude plugin install`, the second probe saw no registration
// and counted it as clean, and the next launch found the hook missing again
// (#24347).
func (m *Manager) repairCavemanForAgent(agent *AgentProcess, backend string) {
	home, workdir, userSpec := m.cavemanAgentPaths(agent)
	if err := dropBrokenCavemanRegistration(home, workdir, userSpec); err != nil {
		m.logger.Warn("caveman uninstall failed", "agent", agent.Name, "error", err)
	}
	m.runCavemanInstall(agent, backend, true)
	if agent.Config.CavemanMode != "" {
		m.logCavemanRegistry(agent, "after-repair")
	}
}

// probeAndRepairCaveman inspects the caveman hooks and, when one is missing
// and repair is allowed, repairs once and inspects again, so the plugin is
// only disabled when the repair did not restore the hook. repaired reports
// whether a repair ran.
func probeAndRepairCaveman(probe func() (missing, healthy bool), repair func(), allowRepair bool) (missing, healthy, repaired bool) {
	missing, healthy = probe()
	if !missing || !allowRepair {
		return missing, healthy, false
	}
	repair()
	missing, healthy = probe()
	return missing, healthy, true
}
