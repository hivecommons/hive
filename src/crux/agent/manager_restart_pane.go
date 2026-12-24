package agent

import "time"

// paneForegroundShellNames are the process names a pane reports via
// pane_current_command when its own shell is the foreground process — i.e. the
// pane is sitting at a shell prompt with no child running. tmux forks the
// user's default shell as the pane's root process, so a crashed CLI leaves one
// of these in the foreground. Anything else is a process running IN the pane.
// The set is deliberately broad: a shell name missing here would make the
// crash detector read a bare prompt as a running turn, so when in doubt a
// name belongs here (an unrecognized NON-shell name only delays a restart,
// while an unrecognized shell name would suppress it forever).
var paneForegroundShellNames = map[string]bool{
	"bash": true, "zsh": true, "sh": true, "dash": true, "ash": true,
	"ksh": true, "mksh": true, "fish": true, "csh": true, "tcsh": true,
}

// paneForegroundIsShell reports whether a pane_current_command value names
// the pane's shell itself rather than a child process running in it.
func paneForegroundIsShell(command string) bool {
	return paneForegroundShellNames[command]
}

// barePaneStillRunning reports evidence that a pane showing no CLI marker is
// not a dead CLI, so CheckAndRestartCrashedAgents must not restart it
// (#26528). The detector reads only the VISIBLE pane, and while a turn runs
// the turn's own output can scroll every marker out of it; on the reporter's
// spoke that read 33 healthy mid-turn panes as bare shells in 26 hours.
//
// Two independent signs of life, either of which vetoes the restart:
//
//   - "pane-output": the visible pane changed within the producing grace (the
//     same window agentIsProducing gives the fatal-network detector). A dead
//     CLI renders nothing, so a pane that just moved is alive no matter what
//     markers it currently shows.
//   - "pane-foreground:<cmd>": a kicked turn is still in flight (kickLogPending
//     and not yet settled — the same in-flight test tearDownTurnLocked uses to
//     call a restart destructive) and the pane's foreground process is not the
//     shell, so the turn's CLI is running even though it is quiet and its
//     markers are off screen.
//
// "" means the pane offers no such evidence and the bare-shell verdict
// stands. Caller holds m.mu (read or write).
func (m *Manager) barePaneStillRunning(agent *AgentProcess, now time.Time) string {
	agent.paneMu.RLock()
	lastPaneChange := agent.LastPaneChange
	agent.paneMu.RUnlock()
	if agentIsProducing(lastPaneChange, now) {
		return "pane-output"
	}
	if agent.kickLogPending && !agent.KickOutcome.Settled(agent.LastKick) {
		if fg := m.paneForegroundCommandForAgent(agent); fg != "" && !paneForegroundIsShell(fg) {
			return "pane-foreground:" + fg
		}
	}
	return ""
}
