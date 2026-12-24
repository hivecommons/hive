package commands

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
)

// relayLogsFailingDocker stands in for docker: the container runs, but reading
// its log fails.
const relayLogsFailingDocker = `#!/bin/sh
case "$1" in
  inspect) echo true ;;
  logs) echo "boom" >&2; exit 1 ;;
esac
`

// TestRelayLogsRejectsATailBelowZero covers the --tail usage error.
func TestRelayLogsRejectsATailBelowZero(t *testing.T) {
	h, _ := relayLogsHarness(t, map[string]string{"acme-opus": relayLogsRecord("acme-opus")})
	err := h.run(t, "", "relay", "logs", "acme-opus", "--tail=-1")
	var usage *usageError
	if !errors.As(err, &usage) || !strings.Contains(err.Error(), "--tail must be 0 or more, got -1") {
		t.Fatalf("relay logs --tail=-1: err = %v, want a usage error naming the tail", err)
	}
}

// TestRelayLogsRejectsAnInvalidOutput covers the relay-target error path.
func TestRelayLogsRejectsAnInvalidOutput(t *testing.T) {
	h, _ := relayLogsHarness(t, map[string]string{"acme-opus": relayLogsRecord("acme-opus")})
	err := h.run(t, "", "-o", "bogus", "relay", "logs", "acme-opus")
	var usage *usageError
	if !errors.As(err, &usage) || !strings.Contains(err.Error(), "invalid --output") {
		t.Fatalf("relay logs -o bogus: err = %v, want a usage error naming the output", err)
	}
}

// TestRelayLogsReportsADepsFailure covers the deps error path after the relay
// target resolves: the second hivesDeps call, the one runRelayLogs itself
// makes, fails.
func TestRelayLogsReportsADepsFailure(t *testing.T) {
	h, _ := relayLogsHarness(t, map[string]string{"acme-opus": relayLogsRecord("acme-opus")})
	prev := hivesDepsFor
	calls := 0
	hivesDepsFor = func(*commandEnv) (*hivesDeps, error) {
		calls++
		if calls >= 2 {
			return nil, errors.New("deps gone")
		}
		return prev(nil)
	}
	t.Cleanup(func() { hivesDepsFor = prev })
	err := h.run(t, "", "relay", "logs", "acme-opus")
	if err == nil || !strings.Contains(err.Error(), "deps gone") {
		t.Fatalf("relay logs with failing deps: err = %v, want the deps error", err)
	}
}

// TestRelayLogsReportsACopyListFailure covers the RelayCopyNumbers error path:
// a profile config dir whose instances entry is not a directory.
func TestRelayLogsReportsACopyListFailure(t *testing.T) {
	h, _ := relayLogsHarness(t, map[string]string{})
	if err := os.WriteFile(filepath.Join(h.dir, "instances"), []byte("not a dir"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := h.run(t, "", "relay", "logs", "acme-opus")
	if err == nil || !strings.Contains(err.Error(), "list relay copies") {
		t.Fatalf("relay logs with an unreadable instances dir: err = %v, want it to name the copy list", err)
	}
}

// TestRelayLogsReportsAnUnreadableRelayRecord covers the record-read error.
func TestRelayLogsReportsAnUnreadableRelayRecord(t *testing.T) {
	h, _ := relayLogsHarness(t, map[string]string{"acme-opus": "{"})
	err := h.run(t, "", "relay", "logs", "acme-opus")
	if err == nil || !strings.Contains(err.Error(), "read relay acme-opus") {
		t.Fatalf("relay logs of an unreadable record: err = %v, want it to name the relay", err)
	}
}

// TestRelayLogsReportsALogReadFailure covers the per-copy log error: a copy
// whose log read fails is reported, not swallowed.
func TestRelayLogsReportsALogReadFailure(t *testing.T) {
	h, calls := relayLogsHarness(t, map[string]string{"acme-opus": relayLogsRecord("acme-opus")})
	if err := os.WriteFile(filepath.Join(filepath.Dir(calls), "docker"), []byte(relayLogsFailingDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	err := h.run(t, "", "relay", "logs", "acme-opus", "--follow=false")
	if err == nil || !strings.Contains(err.Error(), "read the log of acme-opus") {
		t.Fatalf("relay logs of a failing log read: err = %v, want it to name the copy", err)
	}
}

// TestRelayLogsWorksWithoutACommandContext covers the nil-context fallback:
// runRelayLogs called on a command that was never executed.
func TestRelayLogsWorksWithoutACommandContext(t *testing.T) {
	h, _ := relayLogsHarness(t, map[string]string{"acme-opus": relayLogsRecord("acme-opus")})
	cmd := &cobra.Command{}
	cmd.SetOut(h.out)
	cmd.SetErr(h.errs)
	env := &commandEnv{options: &rootOptions{output: "table"}}
	if err := env.runRelayLogs(cmd, "acme-opus", 5, false); err != nil {
		t.Fatalf("relay logs without a command context: %v", err)
	}
	if !strings.Contains(h.out.String(), "[acme-opus] out of hive-contributor-acme-opus\n") {
		t.Fatalf("relay logs printed %q, want the copy's log lines", h.out.String())
	}
}

// failWriter fails every write.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

// TestRelayLogWriterReportsAWriteError covers the writer's error path.
func TestRelayLogWriterReportsAWriteError(t *testing.T) {
	w := &relayLogWriter{mu: &sync.Mutex{}, out: failWriter{}, prefix: "[x] "}
	if _, err := w.Write([]byte("line\n")); err == nil {
		t.Fatal("Write with a failing output: err = nil, want the write error")
	}
}
