package governor

import "github.com/hivecommons/hive/pkg/config"

// AgentPausedByMode reports whether the governor's current mode pauses
// agentName: the agent has a paused cadence entry for the mode (for an agent
// with per-repository cadences, for any repository). It is the cadence-pause
// part of AgentEligibleForCELKick on its own. The review-fix planner asks it
// so a fix is not planned for an agent the eval cycle's governor gate will
// not kick (hivecommons/hive#26536). It reads the cadences the last
// Evaluate computed.
func (g *Governor) AgentPausedByMode(agentName string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.agentPausedByModeLocked(agentName)
}

// agentPausedByModeLocked is AgentPausedByMode for a caller that already
// holds g.mu.
func (g *Governor) agentPausedByModeLocked(agentName string) bool {
	for key, cadence := range g.state.Cadences {
		cadenceAgent, _ := config.SplitCadenceTargetKey(key)
		if (cadence.Agent == agentName || cadenceAgent == agentName) && cadence.Paused {
			return true
		}
	}
	return false
}
