package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// TestDeliverStartupKick_CLINeverReadyLogsPaneEvidence pins #22178: the
// "CLI never became ready" drop feeds the agent_pane_timeout self-report, so
// its WARN line must carry the backend and a pane excerpt — otherwise the
// report says only name/session/trigger and nobody can tell why the CLI
// never started.
func TestDeliverStartupKick_CLINeverReadyLogsPaneEvidence(t *testing.T) {
	orig := cliReadyTimeout
	cliReadyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { cliReadyTimeout = orig })

	var buf bytes.Buffer
	m := &Manager{
		agents: map[string]*AgentProcess{},
		logger: slog.New(slog.NewTextHandler(&buf, nil)),
	}
	agent := &AgentProcess{
		Name:        "operations",
		Config:      config.AgentConfig{Backend: "vllm"},
		tmuxSession: "hive-operations",
		State:       StateRunning,
	}
	m.agents[agent.Name] = agent

	const failure = "error: model endpoint unreachable"
	pane := "$ launch-cli\n" + failure + "\n$ "
	ft := termSeams(m)
	ft.capturePane = func(*AgentProcess) string { return pane }
	ft.captureVisiblePane = func(*AgentProcess) string { return pane }

	m.deliverStartupKick(agent, "bootstrap", agent.launchGen)

	out := buf.String()
	if !strings.Contains(out, "startup kick dropped: CLI never became ready") {
		t.Fatalf("drop not logged; log:\n%s", out)
	}
	for _, want := range []string{"backend=vllm", "pane_tail=", failure} {
		if !strings.Contains(out, want) {
			t.Errorf("drop WARN missing %q; log:\n%s", want, out)
		}
	}
}
