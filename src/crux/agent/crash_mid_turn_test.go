package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/internal/testutil"
)

// midTurnBarePane is a visible pane from a healthy turn whose output has
// scrolled every CLI marker out of the visible area (#26528): long tool
// output, no ready marker, no prompt caret, nothing CLIPaneMarkers matches.
func midTurnBarePane() string {
	var b strings.Builder
	b.WriteString("reading src/crux/agent/manager_restart.go\n")
	for i := 0; i < 40; i++ {
		b.WriteString("reviewing pane capture path, line by line\n")
	}
	return b.String()
}

// armMidTurnKick marks the agent as one kick in flight and not yet settled —
// the same in-flight test tearDownTurnLocked uses to call a restart
// destructive. Caller holds m.mu.
func armMidTurnKick(agent *AgentProcess, kickedAt time.Time) {
	agent.LastKick = &kickedAt
	agent.kickLogPending = true
	agent.KickOutcome = KickOutcome{}
}

// TestCheckAndRestartCrashedAgents_MidTurnProducingNotRestarted: a bare pane
// whose visible content changed moments ago is alive, whatever markers it
// currently shows, so the crash detector must not restart the agent
// mid-turn (#26528).
func TestCheckAndRestartCrashedAgents_MidTurnProducingNotRestarted(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{"cxm": {Backend: "claude"}}, discardLogger(), ProjectContext{})
	origExists := tmuxSessionExists
	tmuxSessionExists = func(*Manager, *AgentProcess) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxSessionExists = origExists })

	m.mu.RLock()
	agent := m.agents["cxm"]
	m.mu.RUnlock()
	termSeams(m).captureVisiblePane = func(*AgentProcess) string { return midTurnBarePane() }

	old := time.Now().Add(-2 * time.Minute) // past cliBootGraceSeconds
	m.mu.Lock()
	agent.State = StateRunning
	agent.StartedAt = &old
	armMidTurnKick(agent, time.Now().Add(-30*time.Second))
	agent.LastPaneChange = time.Now().Add(-2 * time.Second) // still producing
	m.mu.Unlock()

	if restarted := m.CheckAndRestartCrashedAgents(context.Background()); len(restarted) != 0 {
		t.Errorf("producing mid-turn agent should not restart, got %v", restarted)
	}
}

// TestCheckAndRestartCrashedAgents_MidTurnQuietForegroundNotRestarted: a
// kicked turn can run quietly (one long tool call, nothing rendered for
// minutes) while its CLI is still the pane's foreground process. The pane
// shows no marker and has not changed, but pane_current_command is not the
// shell, so the turn is alive and the restart is suppressed (#26528 step 2).
func TestCheckAndRestartCrashedAgents_MidTurnQuietForegroundNotRestarted(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{"cxq": {Backend: "claude"}}, discardLogger(), ProjectContext{})
	origExists := tmuxSessionExists
	tmuxSessionExists = func(*Manager, *AgentProcess) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxSessionExists = origExists })

	m.mu.RLock()
	agent := m.agents["cxq"]
	m.mu.RUnlock()
	seams := termSeams(m)
	seams.captureVisiblePane = func(*AgentProcess) string { return midTurnBarePane() }
	seams.paneForegroundCommand = func(*AgentProcess) string { return "hive" }

	old := time.Now().Add(-2 * time.Minute) // past cliBootGraceSeconds
	m.mu.Lock()
	agent.State = StateRunning
	agent.StartedAt = &old
	armMidTurnKick(agent, time.Now().Add(-10*time.Minute))
	agent.LastPaneChange = time.Now().Add(-5 * time.Minute) // quiet turn
	m.mu.Unlock()

	if restarted := m.CheckAndRestartCrashedAgents(context.Background()); len(restarted) != 0 {
		t.Errorf("quiet mid-turn agent with a non-shell foreground process should not restart, got %v", restarted)
	}
}

// TestCheckAndRestartCrashedAgents_MidTurnDeadCLIStillRestarts: the guard
// protects turns, not dead CLIs. A turn was kicked, the CLI died, the pane
// went bare and quiet, and the pane's foreground process is the shell again —
// the crash verdict stands and the agent restarts exactly as before (#26528).
func TestCheckAndRestartCrashedAgents_MidTurnDeadCLIStillRestarts(t *testing.T) {
	if !tmuxAvailable() {
		t.Skip("tmux not available")
	}
	t.Setenv("HIVE_WORK_DIR", t.TempDir())
	m := NewManager(map[string]config.AgentConfig{"cxd": {Backend: "claude"}}, discardLogger(), ProjectContext{})

	m.mu.RLock()
	agent := m.agents["cxd"]
	m.mu.RUnlock()

	// A real bare shell session: no CLI marker in the pane, and the pane's
	// foreground process really is the shell.
	if err := testTmuxCommand("new-session", "-d", "-s", agent.tmuxSession).Run(); err != nil {
		// tmuxAvailable() already passed above, so tmux is on PATH and
		// TMUX_TMPDIR points into TestMain's temp tree. A failure here is a
		// broken test (stale socket, uncleaned server, name collision), not
		// a missing capability (#5388).
		testutil.SkipfUnlessRequired(t, "cannot create tmux session: %v", err)
	}
	defer testTmuxCommand("kill-session", "-t", agent.tmuxSession).Run()

	old := time.Now().Add(-2 * time.Minute) // past cliBootGraceSeconds
	m.mu.Lock()
	agent.State = StateRunning
	agent.StartedAt = &old
	armMidTurnKick(agent, time.Now().Add(-10*time.Minute))
	// No poller runs in this test, so LastPaneChange stays zero: the pane is
	// neither producing nor settled, and only the foreground check can speak.
	m.mu.Unlock()

	restarted := m.CheckAndRestartCrashedAgents(context.Background())
	defer cleanupAgent(t, m, "cxd")
	if len(restarted) != 1 {
		t.Errorf("expected dead mid-turn CLI with a shell foreground to be restarted, got %v", restarted)
	}
}

// TestBarePaneStillRunning_ForegroundUnknownIsNoEvidence: a terminal that
// cannot name the foreground process must not suppress the restart — ""
// is unknown, never "the shell is not running" (#26528).
func TestBarePaneStillRunning_ForegroundUnknownIsNoEvidence(t *testing.T) {
	m := NewManager(map[string]config.AgentConfig{"cxu": {Backend: "claude"}}, discardLogger(), ProjectContext{})
	origExists := tmuxSessionExists
	tmuxSessionExists = func(*Manager, *AgentProcess) (bool, error) { return true, nil }
	t.Cleanup(func() { tmuxSessionExists = origExists })

	m.mu.RLock()
	agent := m.agents["cxu"]
	m.mu.RUnlock()
	// funcTerminal with no paneForegroundCommand hook answers "" (unknown).
	termSeams(m).captureVisiblePane = func(*AgentProcess) string { return midTurnBarePane() }

	now := time.Now()
	m.mu.Lock()
	agent.State = StateRunning
	armMidTurnKick(agent, now.Add(-10*time.Minute))
	agent.LastPaneChange = now.Add(-5 * time.Minute) // quiet
	m.mu.Unlock()

	if evidence := m.barePaneStillRunning(agent, now); evidence != "" {
		t.Errorf("unknown foreground command must be no evidence, got %q", evidence)
	}
}

// TestPaneForegroundIsShell pins the shell-name table: every entry names the
// pane's own shell, and a turn's CLI process names none of them.
func TestPaneForegroundIsShell(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "sh", "dash", "fish"} {
		if !paneForegroundIsShell(shell) {
			t.Errorf("paneForegroundIsShell(%q) = false, want true", shell)
		}
	}
	for _, cmd := range []string{"hive", "claude", "node", "python", ""} {
		if paneForegroundIsShell(cmd) {
			t.Errorf("paneForegroundIsShell(%q) = true, want false", cmd)
		}
	}
}
