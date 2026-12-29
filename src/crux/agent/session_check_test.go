package agent

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/crux/config"
)

// sessionCheckManager returns a manager with one running agent, its log, and
// a counter of how often the agent's pane monitors were cancelled.
func sessionCheckManager(t *testing.T) (*Manager, *AgentProcess, *syncBuffer, *int) {
	t.Helper()
	t.Setenv("HIVE_WORK_DIR", t.TempDir())
	stubUIDMapPath(t)
	logs := &syncBuffer{}
	m := NewManager(map[string]config.AgentConfig{"guide": {Backend: "claude"}},
		slog.New(slog.NewTextHandler(logs, nil)), ProjectContext{})
	started := time.Now().Add(-time.Hour)
	cancelled := 0
	m.mu.Lock()
	defer m.mu.Unlock()
	agent := m.agents["guide"]
	agent.State = StateRunning
	agent.StartedAt = &started
	agent.tmuxSession = "hive-guide"
	agent.cancel = func() { cancelled++ }
	return m, agent, logs, &cancelled
}

// A has-session process that cannot be started says nothing about the session:
// no missing-session error, no restart, nothing counted toward the breaker.
func TestCrashCheckThatCannotStartLeavesAgentAlone(t *testing.T) {
	// The interpreter does not exist, so exec itself fails, like a host that
	// is out of processes.
	writeFakeTmux(t, "#!/nonexistent/hive-test-interpreter\n")
	m, agent, logs, cancelled := sessionCheckManager(t)

	for range 3 {
		if restarted := m.CheckAndRestartCrashedAgents(context.Background()); len(restarted) != 0 {
			t.Fatalf("restarted %v on a check that could not run", restarted)
		}
	}

	out := logs.String()
	for _, unwanted := range []string{"level=ERROR", "agent tmux session missing", "restarting crashed agent"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("log contains %q:\n%s", unwanted, out)
		}
	}
	if !strings.Contains(out, "tmux has-session failed") {
		t.Errorf("the failed check is not visible in the log:\n%s", out)
	}
	if agent.RestartCount != 0 || len(agent.RestartEvents) != 0 || !agent.restartStormBackoffUntil.IsZero() {
		t.Errorf("restart accounting changed: count=%d events=%d backoff=%v",
			agent.RestartCount, len(agent.RestartEvents), agent.restartStormBackoffUntil)
	}
	if agent.State != StateRunning || *cancelled != 0 {
		t.Errorf("agent was disturbed: state=%s monitor cancels=%d", agent.State, *cancelled)
	}
}

// When tmux itself says the session is gone, the first pass still acts.
func TestCrashCheckReportsSessionTmuxSaysIsGone(t *testing.T) {
	writeFakeTmux(t, `#!/bin/sh
case "$*" in
  *has-session*) echo "can't find session: hive-guide" >&2; exit 1 ;;
  *new-session*) echo "fork failed" >&2; exit 1 ;;
esac
exit 0
`)
	m, _, logs, _ := sessionCheckManager(t)
	m.CheckAndRestartCrashedAgents(context.Background())
	out := logs.String()
	for _, want := range []string{"agent tmux session missing", "restarting crashed agent"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

// A check that keeps failing must not hide a dead agent forever: past the
// grace recovery is tried, even when the watchdog owns restarts, because it
// cannot observe the agent either.
func TestCrashCheckFailingPastGraceTriesRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, newSession string
		wantLog          string
		wantCancelled    int
	}{
		{
			name:          "live session is adopted, not replaced",
			newSession:    "duplicate session: hive-guide",
			wantLog:       "missing-session recovery found an existing tmux session",
			wantCancelled: 1, // replaced by a new monitor
		},
		{
			name:       "failed recovery keeps the pane monitors",
			newSession: "fork failed",
			wantLog:    "failed to restart crashed agent",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFakeTmux(t, `#!/bin/sh
case "$*" in
  *has-session*) echo "permission denied" >&2; exit 1 ;;
  *new-session*) echo "`+tc.newSession+`" >&2; exit 1 ;;
esac
exit 0
`)
			m, agent, logs, cancelled := sessionCheckManager(t)
			m.SetDeadSessionRecoveryOwner(true)
			m.sessionChecks.since = map[string]time.Time{"guide": time.Now().Add(-sessionCheckGrace)}

			if restarted := m.CheckAndRestartCrashedAgents(context.Background()); len(restarted) != 0 {
				t.Fatalf("restarted %v, want none", restarted)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			defer agent.cancel()
			if out := logs.String(); !strings.Contains(out, tc.wantLog) {
				t.Errorf("log lacks %q:\n%s", tc.wantLog, out)
			}
			if *cancelled != tc.wantCancelled {
				t.Errorf("monitor cancels = %d, want %d", *cancelled, tc.wantCancelled)
			}
			if agent.RestartCount != 0 {
				t.Errorf("RestartCount = %d, want 0", agent.RestartCount)
			}
		})
	}
}

func TestSessionCheckFailuresOverdue(t *testing.T) {
	var f sessionCheckFailures
	start := time.Now()
	step := func(after time.Duration, failed, want []string) {
		t.Helper()
		if got := f.overdue(failed, start.Add(after)); !slices.Equal(got, want) {
			t.Fatalf("after %v: overdue(%v) = %v, want %v", after, failed, got, want)
		}
	}
	step(0, []string{"a", "b"}, nil)
	step(sessionCheckGrace/2, []string{"a"}, nil) // b answered
	step(sessionCheckGrace, []string{"a", "b"}, []string{"a"})
	step(sessionCheckGrace+time.Minute, []string{"a", "b"}, nil) // a was just tried
	step(2*sessionCheckGrace, []string{"a", "b"}, []string{"a", "b"})
}

// The watchdog, the hub heartbeat and a kick must not read a check that could
// not run as a missing session either.
func TestSessionCheckThatCannotRunIsNotMissingForOtherCallers(t *testing.T) {
	m, _ := newWatchdogTestManager(t, map[string]string{"a1": "claude"})
	noFork := errors.New("fork/exec su-exec: resource temporarily unavailable")
	tmuxSessionExists = func(*Manager, *AgentProcess) (bool, error) { return false, noFork }

	if _, err := (WatchdogFleet{M: m}).Observe("a1"); !errors.Is(err, noFork) {
		t.Errorf("Observe error = %v, want %v", err, noFork)
	}
	if m.SessionMissing("a1") {
		t.Error("SessionMissing = true for a check that could not run")
	}
	m.mu.Lock()
	err := m.requireTmuxSession(m.agents["a1"])
	m.mu.Unlock()
	if !errors.Is(err, noFork) || strings.Contains(err.Error(), "not found") {
		t.Errorf("requireTmuxSession = %v, want the check failure and no claim that the session is missing", err)
	}
}
