package agent

import (
	"fmt"
	"time"
)

// ResetRestartCount and SeedRestartCount are the restart-count bookkeeping
// half of the restart domain, split out of manager_restart.go to stay under
// the crux file-size ratchet (hivecommons/hive#15193). Pure code motion.

func (m *Manager) ResetRestartCount(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	agent, ok := m.agents[name]
	if !ok {
		return fmt.Errorf("agent %s not found", name)
	}

	agent.RestartCount = 0
	agent.RestartEvents = nil
	agent.LastRestartReason = "operator"
	agent.restartStormBackoffUntil = time.Time{}
	agent.clearTokenRestartCap()
	// Resetting the counter is the operator saying "I have looked at this";
	// lift the restart/kick breaker with it (#7363) so a deliberate kick
	// need not wait out the hold.
	agent.kickHoldUntil = time.Time{}
	agent.kickHoldReason = ""
	return nil
}

func (m *Manager) SeedRestartCount(name string, count int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if agent, ok := m.agents[name]; ok {
		agent.RestartCount = count
	}
}
