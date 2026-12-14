package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/config"
)

// TestLogCLIRestartBeforeKick_LogsPaneEvidence pins #22238: the kick-time
// CLI recovery WARN feeds the agent_cli_restart_loop self-report, so it must
// carry the backend and the pane the check saw — otherwise the report says
// only consent_screen=false and nobody can tell why the CLI keeps dying.
func TestLogCLIRestartBeforeKick_LogsPaneEvidence(t *testing.T) {
	var buf bytes.Buffer
	m := &Manager{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	agent := &AgentProcess{Name: "architect", Config: config.AgentConfig{Backend: "vllm"}}

	const failure = "panic: runtime error: invalid memory address"
	m.logCLIRestartBeforeKick(agent.Name, effectiveBackend(agent), "$ launch-cli\n"+failure+"\n$ ", false)

	out := buf.String()
	for _, want := range []string{
		"agent CLI crashed or stuck on consent screen, restarting before kick",
		"name=architect", "consent_screen=false", "backend=vllm", "pane_tail=", failure,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("WARN missing %q; log:\n%s", want, out)
		}
	}
}

// TestLogCLIRestartBeforeKick_WidePaneKeepsNewestLines pins that the excerpt
// is bounded from its end, so the bottom of a wide TUI pane survives the slog
// feed's 4096-byte diagnostics cap.
func TestLogCLIRestartBeforeKick_WidePaneKeepsNewestLines(t *testing.T) {
	var buf bytes.Buffer
	m := &Manager{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	const oldest = "OLDEST-LINE"
	const failure = "error: unrecognised prompt"
	border := strings.Repeat("─", 200)
	lines := []string{oldest + border}
	for i := 0; i < startupKickDropPaneTailLines-2; i++ {
		lines = append(lines, border)
	}
	lines = append(lines, failure)
	m.logCLIRestartBeforeKick("architect", "claude", strings.Join(lines, "\n"), true)

	out := buf.String()
	if !strings.Contains(out, failure) {
		t.Errorf("newest pane line dropped; log:\n%s", out)
	}
	if strings.Contains(out, oldest) {
		t.Errorf("oldest pane line kept past the excerpt bound; log:\n%s", out)
	}
}
