package agent

import "github.com/hivecommons/hive/crux"

// agentTokenConditionClasses are the per-agent token delivery conditions,
// keyed by agent name.
var agentTokenConditionClasses = []string{crux.ClassGitHubAppNotInstalled, crux.ClassForgeUnreachable, crux.ClassGitHubAppTokenMintFailed}

// noteAgentTokenCondition records whether agent may hold an open token
// delivery condition, so clearStoppedAgentTokenConditions can retire it once
// the agent stops being refreshed.
func (m *Manager) noteAgentTokenCondition(agent string, open bool) {
	if open {
		m.tokenConditionAgents.Store(agent, struct{}{})
		return
	}
	m.tokenConditionAgents.Delete(agent)
}

// clearStoppedAgentTokenConditions clears the token delivery conditions of
// every agent that is no longer refreshed (stopped, scaled down or removed).
// Only running agents are re-minted, so without this a failed mint of an
// agent that then stopped — a surge reviewer, say — stays open with no
// refresh left to clear it, and is filed as a sustained forge outage hours
// after the last failure (hivecommons/hive#20473).
func (m *Manager) clearStoppedAgentTokenConditions(refreshed []*AgentProcess) {
	live := make(map[string]struct{}, len(refreshed))
	for _, a := range refreshed {
		live[a.Name] = struct{}{}
	}
	m.tokenConditionAgents.Range(func(k, _ any) bool {
		name, _ := k.(string)
		if _, ok := live[name]; ok {
			return true
		}
		for _, class := range agentTokenConditionClasses {
			m.clearCondition(class, name)
		}
		m.tokenConditionAgents.Delete(name)
		return true
	})
}
