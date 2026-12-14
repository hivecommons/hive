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

// TestDeliverStartupKick_WidePaneKeepsNewestLines pins that an oversized
// excerpt is bounded from its end: the slog feed keeps only the first 4096
// bytes of diagnostics, so a wide TUI pane must lose its oldest lines, not
// the bottom of the pane where the error is.
func TestDeliverStartupKick_WidePaneKeepsNewestLines(t *testing.T) {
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

	const oldest = "OLDEST-LINE"
	const failure = "error: unrecognised prompt"
	border := strings.Repeat("─", 200)
	lines := []string{oldest + border}
	for i := 0; i < startupKickDropPaneTailLines-2; i++ {
		lines = append(lines, border)
	}
	lines = append(lines, failure)
	pane := strings.Join(lines, "\n")
	ft := termSeams(m)
	ft.capturePane = func(*AgentProcess) string { return pane }
	ft.captureVisiblePane = func(*AgentProcess) string { return pane }

	m.deliverStartupKick(agent, "bootstrap", agent.launchGen)

	out := buf.String()
	if !strings.Contains(out, failure) {
		t.Errorf("newest pane line dropped; log:\n%s", out)
	}
	if strings.Contains(out, oldest) {
		t.Errorf("oldest pane line kept past the excerpt bound; log:\n%s", out)
	}
}
