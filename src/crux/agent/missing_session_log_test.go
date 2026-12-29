package agent

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// A session that stays gone is probed on every eval tick. Each death must be
// one ERROR line, not one per tick (#28059), and a later death must still log.
func TestCheckAndRestartCrashedAgents_MissingSessionLogsErrorOncePerDeath(t *testing.T) {
	logs := &syncBuffer{}
	m := NewManager(map[string]config.AgentConfig{"guide": {Backend: "claude"}},
		slog.New(slog.NewTextHandler(logs, nil)), ProjectContext{})
	m.SetDeadSessionRecoveryOwner(true)

	sessionExists := false
	origExists := tmuxSessionExists
	tmuxSessionExists = func(*Manager, *AgentProcess) (bool, error) { return sessionExists, nil }
	t.Cleanup(func() { tmuxSessionExists = origExists })
	termSeams(m).captureVisiblePane = func(*AgentProcess) string { return "❯ " }

	m.mu.Lock()
	agent := m.agents["guide"]
	agent.State = StateRunning
	m.mu.Unlock()

	tick := func(wantErrors int, when string) {
		t.Helper()
		for range 3 {
			m.CheckAndRestartCrashedAgents(context.Background())
		}
		got := strings.Count(logs.String(), `level=ERROR msg="agent tmux session missing"`)
		if got != wantErrors {
			t.Fatalf("%s: got %d missing-session ERROR lines, want %d\n%s", when, got, wantErrors, logs.String())
		}
	}

	tick(1, "first death")

	m.mu.Lock()
	agent.launchGen++
	m.mu.Unlock()
	tick(2, "died again after a relaunch")

	sessionExists = true
	tick(2, "session back")
	sessionExists = false
	tick(3, "died again after the session was seen")
}
