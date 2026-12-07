package agent

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/crux/agentlimits"
)

// newAgentLimitsController builds the Manager's per-agent cgroup controller
// (#22206). It is a function variable solely as a TEST SEAM: TestMain makes
// it return nil so no test moves the CI runner's real processes between
// cgroups; tests that exercise confinement point it at a fake cgroupfs.
var newAgentLimitsController = func() *agentlimits.Controller { return &agentlimits.Controller{} }

// tmuxPanePIDs lists the pid of every pane in the agent's session. A
// function variable as a TEST SEAM, like tmuxSessionExists.
var tmuxPanePIDs = func(m *Manager, agent *AgentProcess) ([]int, error) {
	out, err := m.tmuxCmd(agent, "list-panes", "-s", "-t", agent.tmuxSession, "-F", "#{pane_pid}").Output()
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, f := range strings.Fields(string(out)) {
		if n, err := strconv.Atoi(f); err == nil && n > 0 {
			pids = append(pids, n)
		}
	}
	return pids, nil
}

func (m *Manager) agentLimitsController() *agentlimits.Controller {
	m.resourceLimitsOnce.Do(func() { m.resourceLimits = newAgentLimitsController() })
	return m.resourceLimits
}

// agentCountForLimits is the fleet size per-agent limits are derived from.
// Callers of ensureTmuxSession may already hold m.mu (the restart paths
// do), so it never blocks: when the lock is busy it returns the count
// recorded by the last change to m.agents (noteAgentCountLocked).
func (m *Manager) agentCountForLimits() int {
	if m.mu.TryRLock() {
		n := len(m.agents)
		m.mu.RUnlock()
		m.resourceLimitsAgents.Store(int64(n))
		return n
	}
	return int(m.resourceLimitsAgents.Load())
}

// noteAgentCountLocked records len(m.agents) for agentCountForLimits.
// Every add or remove of an agent calls it with m.mu held.
func (m *Manager) noteAgentCountLocked() {
	m.resourceLimitsAgents.Store(int64(len(m.agents)))
}

// applyResourceLimits moves the agent's tmux panes, and everything already
// running in them, into the agent's own cgroup with a memory and CPU limit,
// so a heavy test run hits the agent's limit instead of the host's (#22206).
// Everything the CLI forks later inherits the cgroup. Best-effort: when the
// cgroup cannot be written (cgroup v1, a read-only /sys/fs/cgroup) it warns
// once and the agent runs as before.
func (m *Manager) applyResourceLimits(agent *AgentProcess) {
	ctl := m.agentLimitsController()
	if ctl == nil {
		return
	}
	lim, ok, err := agentlimits.Resolve(os.Getenv, ctl.Probe(), m.agentCountForLimits())
	if err != nil {
		m.logger.Warn("ignoring malformed agent resource limit override", "error", err)
	}
	if !ok || !lim.Enabled() {
		return
	}
	pids, err := tmuxPanePIDs(m, agent)
	if err != nil || len(pids) == 0 {
		m.logger.Warn("agent resource limits not applied: cannot list the session's pane pids",
			"name", agent.Name, "session", agent.tmuxSession, "error", err)
		return
	}
	dir, err := ctl.Confine(agent.Name, pids, lim)
	if errors.Is(err, agentlimits.ErrUnavailable) {
		m.resourceLimitsWarn.Do(func() {
			m.logger.Warn("agent tool processes run without a memory or CPU limit: per-agent cgroups are unavailable; give the hive container a writable cgroup v2 (/sys/fs/cgroup) or set "+agentlimits.EnvEnabled+"=off to silence this",
				"error", err)
		})
		return
	}
	if err != nil {
		m.logger.Warn("agent resource limits not applied", "name", agent.Name, "error", err)
		return
	}
	m.logger.Info("agent resource limits applied",
		"name", agent.Name, "cgroup", dir,
		"memory_max", lim.MemoryMax, "memory_high", lim.MemoryHigh, "swap_max", lim.SwapMax, "cpus", lim.CPUs)
}

// sandboxMemorySwap is podman's --memory-swap (memory plus swap) for lim.
func sandboxMemorySwap(lim agentlimits.Limits) int64 {
	if lim.MemoryMax <= 0 {
		return 0
	}
	return lim.MemoryMax + lim.SwapMax
}

// sandboxResourceLimits are the per-agent limits passed to a Podman sandbox
// run as --memory/--memory-swap/--cpus; the zero value when turned off.
// agents is the fleet size: the caller holds m.mu, so it passes
// len(m.agents) rather than relying on agentCountForLimits.
func (m *Manager) sandboxResourceLimits(agents int) agentlimits.Limits {
	ctl := m.agentLimitsController()
	if ctl == nil {
		return agentlimits.Limits{}
	}
	lim, ok, _ := agentlimits.Resolve(os.Getenv, ctl.Probe(), agents)
	if !ok {
		return agentlimits.Limits{}
	}
	return lim
}
