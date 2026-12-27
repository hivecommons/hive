package agent

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// cavemanInstallerRef is the caveman installer the npx backends run. Use a
// commit archive so npm does not need git ls-remote or its SSH fallback to
// fetch the installer on hosted agents. This is v1.9.1; bump deliberately
// after checking --help (upstream removed --mode). Keep cavemanSkillsRef on
// the matching tag: `skills add` uses `git clone --branch <ref>`, which
// cannot clone a bare commit SHA. Bump both pins together so every backend
// installs the same release.
const cavemanInstallerRef = "https://codeload.github.com/JuliusBrussee/caveman/tar.gz/0d95a81d35a9f2d123a5e9430d1cfc43d55f1bb0"

const cavemanSkillsRef = "JuliusBrussee/caveman#v1.9.1"

// cavemanLaunchState is the Manager's caveman launch state, kept here so the
// Manager struct carries one field for it.
type cavemanLaunchState struct {
	// installExec runs a caveman installer command; nil runs it with
	// CombinedOutput. Tests stub it to drive the launch's install, probe and
	// repair without npx (#24347).
	installExec func(*exec.Cmd) ([]byte, error)
}

// installCavemanForAgent runs the backend-specific caveman installer before
// the agent CLI starts. Auto-activating backends (claude, copilot, gemini)
// get caveman wired in so it's active from message one. Per-session backends
// (goose, codex, aider) get the skill pre-installed; activation happens via
// /caveman command sent after launch.
func (m *Manager) installCavemanForAgent(agent *AgentProcess, backend string) {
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

	m.logger.Info("installing caveman", "agent", agent.Name, "backend", backend, "mode", mode)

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
	argv := cavemanInstallArgv(backend, mode, userSpec)
	if argv == nil {
		m.logger.Info("caveman not supported for backend", "backend", backend)
		return
	}
	m.runCavemanInstaller(agent, home, userSpec, filepath.Join("/data/agents", agent.Name), argv)
}

// runCavemanInstaller runs one caveman installer argv for the agent in dir,
// with the agent's HOME and a per-agent npm cache, and logs a failure.
func (m *Manager) runCavemanInstaller(agent *AgentProcess, home, userSpec, dir string, argv []string) {
	agentDir := filepath.Join("/data/agents", agent.Name)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	npmCache := cavemanNpmCachePath(agentDir, agent.UID)
	env := []string{"HOME=" + home, "npm_config_cache=" + npmCache}
	// Under su-exec the installer is an agent-UID process: give it the minimal
	// helper environment, not the manager's (which holds hub-only secrets).
	// Without su-exec (UID 0, shared-home setups) it runs as hive itself and
	// keeps the full environment as before.
	if userSpec != "" {
		// The install clones from GitHub as the agent UID, whose egress goes
		// through the hive proxy. Git ignores SSL_CERT_FILE, so without
		// GIT_SSL_CAINFO the clone fails TLS verification wherever the proxy
		// CA is not in the system store, and no plugin is registered
		// (#27485). Use the manager's bundle (public roots plus proxy CA)
		// rather than the proxy CA alone: it also verifies direct egress.
		if bundle := os.Getenv("SSL_CERT_FILE"); bundle != "" {
			env = append(env, "GIT_SSL_CAINFO="+bundle)
		}
		cmd.Env = agentSubprocessEnv(env...)
	} else {
		cmd.Env = append(os.Environ(), env...)
	}
	run := m.caveman.installExec
	if run == nil {
		run = (*exec.Cmd).CombinedOutput
	}
	if out, err := run(cmd); err != nil {
		m.logger.Warn("caveman install failed", "agent", agent.Name, "error", err, "output", string(out))
	}
}

// cavemanInstallArgv builds the argv for a backend's caveman installer, or
// nil for backends caveman does not support. A non-empty userSpec prefixes
// the command with su-exec so the whole install — including the backend CLIs
// caveman spawns — runs as the agent user (see installCavemanForAgent for
// why that is load-bearing).
func cavemanInstallArgv(backend, mode, userSpec string) []string {
	// Upstream replaced `--mode full|minimal` with `--all` / `--minimal`
	// (--all = hooks + init).
	modeFlag := "--all"
	if mode == "minimal" {
		modeFlag = "--minimal"
	}

	var argv []string
	switch backend {
	case "claude":
		argv = []string{"npx", "-y", cavemanInstallerRef, "--", "--only", "claude", modeFlag}
	case "copilot":
		argv = []string{"npx", "-y", cavemanInstallerRef, "--", "--only", "copilot", "--with-init", modeFlag}
	case "gemini":
		argv = []string{"npx", "-y", cavemanInstallerRef, "--", "--only", "gemini", modeFlag}
	case "goose":
		argv = []string{"npx", "-y", "skills", "add", cavemanSkillsRef, "-a", "goose", "-y"}
	case "codex":
		argv = []string{"npx", "-y", "skills", "add", cavemanSkillsRef, "-a", "codex", "-y"}
	case "aider":
		argv = []string{"npx", "-y", "skills", "add", cavemanSkillsRef, "-a", "aider-desk", "-y"}
	default:
		return nil
	}
	return withAgentUser(argv, userSpec)
}

// cavemanLocalInstallScript registers the caveman plugin at Claude Code's
// local scope for the directory it runs in. TMPDIR is created first: it points
// inside the agent's ~/.claude, the same workaround the caveman installer uses
// for the CLI's cross-filesystem rename (EXDEV) out of the plugin cache.
const cavemanLocalInstallScript = `export TMPDIR="$1" && mkdir -p "$TMPDIR" && ` +
	`claude plugin marketplace add --scope local ` + cavemanMarketplaceRepo + ` && ` +
	`claude plugin install caveman@caveman --scope local`

// cavemanMarketplaceRepo is the marketplace the caveman installer adds. It is
// unpinned there too: the pinned installer (cavemanInstallerRef, bin/install.js)
// runs `claude plugin marketplace add JuliusBrussee/caveman` with no ref, so
// the Claude plugin always tracks upstream's default branch and the pins above
// govern only the installer and the skills backends.
const cavemanMarketplaceRepo = "JuliusBrussee/caveman"

// cavemanRepairArgv builds the argv for the repair reinstall of the Claude
// Code plugin (the probe and repair are claude-only). It runs `claude plugin
// install` directly at local scope instead of the caveman installer, whose
// install is always user scope.
//
// A user-scope install must write enabledPlugins into the user settings. For
// per-UID agents that is the hive-owned shared settings.json (#17059), which
// the agent cannot replace, so the CLI fails with EPERM before it writes the
// registry: the forced reinstall of #24347 registered nothing at any launch
// (#24554). The local scope writes only <workdir>/.claude/settings.local.json,
// which the agent owns, and registers the plugin for the workdir the agent's
// CLI runs in, which the probe accepts. Being a fresh install, it needs no
// --force.
func cavemanRepairArgv(userSpec, home string) []string {
	// The glibc loader strips TMPDIR when starting setuid su-exec. Pass
	// the path as an argument and export it after the UID switch.
	return withAgentUser([]string{"sh", "-c", cavemanLocalInstallScript, "hive-caveman-repair",
		filepath.Join(home, ".claude", "tmp")}, userSpec)
}

// withAgentUser prefixes argv with su-exec when userSpec names an agent user.
func withAgentUser(argv []string, userSpec string) []string {
	if userSpec == "" {
		return argv
	}
	return append([]string{"su-exec", userSpec}, argv...)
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
// is missing and force-reinstalls the plugin, so the launch self-heals
// instead of only disabling it. The drop edits only the agent's own plugin
// registry and cache, never the hive-owned shared settings.json (#24169).
// Claude-only, like the probe. An agent with no caveman mode gets the drop
// only: that cleans up a broken shared or manual registration (#23846).
//
// The reinstall bypasses the caveman installer and registers the plugin at
// local scope for the agent's workdir (see cavemanRepairArgv): the installer
// skips the plugin install while `claude plugin list` mentions caveman
// (#24347), and its user-scope install cannot write the shared settings
// (#24554).
func (m *Manager) repairCavemanForAgent(agent *AgentProcess) {
	home, workdir, userSpec := m.cavemanAgentPaths(agent)
	if err := dropBrokenCavemanRegistration(home, workdir, userSpec); err != nil {
		m.logger.Warn("caveman uninstall failed", "agent", agent.Name, "error", err)
	}
	if agent.Config.CavemanMode == "" {
		return
	}
	m.logger.Info("reinstalling caveman plugin", "agent", agent.Name, "mode", agent.Config.CavemanMode, "scope", "local", "workdir", workdir)
	m.runCavemanInstaller(agent, home, userSpec, workdir, cavemanRepairArgv(userSpec, home))
	m.logCavemanRegistry(agent, "after-repair")
}

// installCavemanForLaunch is the launch's pre-CLI caveman step: the normal
// install, preceded for claude by a registry log that, with the probe after
// the install, shows whether the install itself breaks a registration that
// was healthy (#24347).
func (m *Manager) installCavemanForLaunch(agent *AgentProcess, backend string, isInference bool) {
	if agent.Config.CavemanMode == "" {
		return
	}
	if backend == "claude" && !isInference {
		m.logCavemanRegistry(agent, "before-install")
	}
	m.installCavemanForAgent(agent, backend)
}

// checkCavemanForLaunch probes a claude agent's caveman hooks after the
// install and repairs once when the hook is missing or the wanted plugin is
// unregistered. The caller disables the plugin on cavemanVerdictMissing and
// clears caveman_plugin_missing on cavemanVerdictHealthy once a fresh CLI is
// started.
//
// Repair is allowed even when CavemanMode is empty: the repair then only
// drops the broken registration. Without it, a missing hook in a
// shared/manual install re-probes, re-disables and re-observes on every
// launch forever (#23846); with it, the second probe finds no registration
// and stops.
func (m *Manager) checkCavemanForLaunch(agent *AgentProcess) (verdict cavemanVerdict, repaired bool) {
	repairPending := true
	return probeAndRepairCaveman(
		func() cavemanVerdict { return m.probeCaveman(agent, repairPending) },
		func() {
			m.repairCavemanForAgent(agent)
			repairPending = false
		},
		true,
	)
}

// probeAndRepairCaveman inspects the caveman hooks and, when the hook is
// missing or the wanted plugin is not registered and repair is allowed,
// repairs once and inspects again, so the plugin is only disabled when the
// repair did not restore the hook. repaired reports whether a repair ran.
func probeAndRepairCaveman(probe func() cavemanVerdict, repair func(), allowRepair bool) (verdict cavemanVerdict, repaired bool) {
	verdict = probe()
	if !verdict.needsRepair() || !allowRepair {
		return verdict, false
	}
	repair()
	return probe(), true
}
