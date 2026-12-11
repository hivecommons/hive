package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// Repeated dismissal timeouts for one wedged agent were self-reported as
// unclassified_error_repeated (hivecommons/hive#22991): 377 WARNs in 10m.

func newTimeoutHarness(t *testing.T, pane string) (*Manager, *AgentProcess, *scriptedPromptPane, *bytes.Buffer) {
	t.Helper()
	m, agent, script := newDismissPromptHarness(t, "quality", pane, 1<<30)
	var buf bytes.Buffer
	m.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return m, agent, script, &buf
}

func countTimeoutLines(out, level string) int {
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "level="+level) && strings.Contains(line, "inference prompt dismissal timed out") {
			n++
		}
	}
	return n
}

func TestDismissInferencePrompts_TimeoutWarnsOncePerWedge(t *testing.T) {
	m, agent, _, buf := newTimeoutHarness(t, "Pick one\n❯ 1. Maybe\n  2. Later\nEnter to confirm")
	for i := 0; i < 3; i++ {
		m.dismissInferencePrompts(agent)
	}
	if got := countTimeoutLines(buf.String(), "WARN"); got != 1 {
		t.Fatalf("WARN timeouts = %d, want 1\n%s", got, buf.String())
	}
	if got := countTimeoutLines(buf.String(), "DEBUG"); got != 2 {
		t.Fatalf("DEBUG timeouts = %d, want 2", got)
	}
}

func TestDismissInferencePrompts_TimeoutWithoutMenuIsDebug(t *testing.T) {
	m, agent, _, buf := newTimeoutHarness(t, "some unrecognised prompt >")
	m.dismissInferencePrompts(agent)
	if got := countTimeoutLines(buf.String(), "WARN"); got != 0 {
		t.Fatalf("WARN timeouts = %d, want 0 when no menu is showing\n%s", got, buf.String())
	}
}

func (s *scriptedPromptPane) setPane(pane string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.initialPane = pane
}

func TestDismissInferencePrompts_ReadyReArmsWarn(t *testing.T) {
	const menu = "Pick one\n❯ 1. Maybe\nEnter to confirm"
	m, agent, script, buf := newTimeoutHarness(t, menu)
	agent.promptDismissTimeoutWarned.Store(true)

	m.dismissInferencePrompts(agent)
	if got := countTimeoutLines(buf.String(), "WARN"); got != 0 {
		t.Fatalf("already-warned wedge logged WARN again\n%s", buf.String())
	}

	script.setPane(readyPromptPane)
	m.dismissInferencePrompts(agent)
	if agent.promptDismissTimeoutWarned.Load() {
		t.Fatal("ready pane should clear promptDismissTimeoutWarned")
	}

	script.setPane(menu)
	m.dismissInferencePrompts(agent)
	if got := countTimeoutLines(buf.String(), "WARN"); got != 1 {
		t.Fatalf("WARN timeouts after re-arm = %d, want 1\n%s", got, buf.String())
	}
}

func TestDismissInferencePrompts_SingleFlight(t *testing.T) {
	m, agent, script, buf := newTimeoutHarness(t, "Pick one\n❯ 1. Maybe\nEnter to confirm")
	agent.promptDismissRunning.Store(true)
	m.dismissInferencePrompts(agent)
	if keys := script.keySnapshot(); len(keys) != 0 {
		t.Fatalf("overlapping dismissal sent keys %v", keys)
	}
	if countTimeoutLines(buf.String(), "WARN")+countTimeoutLines(buf.String(), "DEBUG") != 0 {
		t.Fatal("overlapping dismissal should not log a timeout")
	}
	if !agent.promptDismissRunning.Load() {
		t.Fatal("skipped call must not clear the running flag it does not own")
	}
}
