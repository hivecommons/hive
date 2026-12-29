package agent

import "sync"

// missingSessionLog remembers, by agent name, which launch was last reported
// as having no tmux session. The crash loop probes on every eval tick and the
// session can stay gone for many of them (the restart-storm breaker is holding
// the relaunch, or the watchdog owns it). An ERROR per tick read as a repeating
// failure to the fleet self-report, which counts lines by message (#28059).
type missingSessionLog struct{ reported sync.Map }

// missingSessionMark changes whenever the agent is launched or restarted
// again, so a session that dies after a relaunch is reported as a new death.
type missingSessionMark struct {
	agent        *AgentProcess
	launchGen    int
	restartCount int
}

// firstReport records the agent's current launch as reported and returns true
// unless it already was.
func (l *missingSessionLog) firstReport(name string, agent *AgentProcess) bool {
	mark := missingSessionMark{agent: agent, launchGen: agent.launchGen, restartCount: agent.RestartCount}
	previous, ok := l.reported.Swap(name, mark)
	return !ok || previous != mark
}

// sessionSeen forgets the report, so the next disappearance is news again.
func (l *missingSessionLog) sessionSeen(name string) {
	l.reported.Delete(name)
}
