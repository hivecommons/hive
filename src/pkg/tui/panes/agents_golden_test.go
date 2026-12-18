package panes_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/tui/client"
	"github.com/hivecommons/hive/pkg/tui/panes"
)

// TestAgentsGolden pins the complete 72x12 content-only pane: every column,
// the running, disabled and error glyphs with their state words, and the
// selected row's detail line.
func TestAgentsGolden(t *testing.T) {
	observedAt := time.Date(2026, time.August, 29, 12, 0, 0, 0, time.UTC)
	msg := panes.AgentsMsg{
		Agents: []client.Agent{
			{Name: "scanner", DisplayName: "Scanner", Enabled: true, Backend: "claude", Model: "claude-opus-4-5"},
			{Name: "quality", Enabled: false, Backend: "copilot", Model: "gpt-5"},
			{Name: "reviewer", DisplayName: "Reviewer", Enabled: true, Backend: "codex", Model: "gpt-5.1-codex-max"},
		},
		States: map[string]panes.AgentState{
			"scanner": {
				Status: panes.AgentStatusRunning, Label: "working",
				LastActivity: observedAt.Add(-35 * time.Second), NextKick: observedAt.Add(4 * time.Minute),
				Detail: "on hivecommons/hive#4907",
			},
			"quality":  {Status: panes.AgentStatusPaused, Label: "disabled", LastActivity: observedAt.Add(-7 * time.Minute)},
			"reviewer": {Status: panes.AgentStatusError, Label: "needs login", LastActivity: observedAt.Add(-26 * time.Hour)},
		},
		ObservedAt: observedAt,
	}

	pane, _ := panes.NewAgents().Update(msg)
	requireGolden(t, []byte(pane.View(72, 12)), filepath.Join("testdata", "agents.golden"))
}
