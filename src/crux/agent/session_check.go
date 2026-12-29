package agent

import (
	"fmt"
	"sync"
	"time"
)

// sessionCheckGrace bounds how long an agent whose tmux session check keeps
// failing is left alone. Without a limit a check that can never run (a deleted
// user, a broken su-exec) would hide a dead agent forever (#28115).
const sessionCheckGrace = 10 * time.Minute

// sessionCheckFailures remembers, by agent name, since when every crash check
// pass has failed to check the agent's session.
type sessionCheckFailures struct {
	mu    sync.Mutex
	since map[string]time.Time
}

// overdue records failed, the agents whose session check could not run in the
// pass at now, and returns those that have been failing for sessionCheckGrace.
// An agent absent from failed starts over, and so does one that is returned,
// so recovery is tried at most once per grace period.
func (f *sessionCheckFailures) overdue(failed []string, now time.Time) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	since := make(map[string]time.Time, len(failed))
	var due []string
	for _, name := range failed {
		first, ok := f.since[name]
		if !ok {
			first = now
		}
		if now.Sub(first) >= sessionCheckGrace {
			due = append(due, name)
			first = now
		}
		since[name] = first
	}
	f.since = since
	return due
}

// requireTmuxSession returns nil when the agent's tmux session is there, and
// otherwise an error that says whether it is missing or could not be checked.
func (m *Manager) requireTmuxSession(agent *AgentProcess) error {
	exists, err := m.tmuxSessionExistsForAgent(agent)
	if err != nil {
		return fmt.Errorf("could not check tmux session %s: %w", agent.tmuxSession, err)
	}
	if !exists {
		return fmt.Errorf("tmux session %s not found", agent.tmuxSession)
	}
	return nil
}
