package rotation

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// healthTestPublisher returns a publisher with a captured log and a settable
// clock.
func healthTestPublisher(dir string) (*Manager, *bytes.Buffer, *time.Time) {
	m := NewContributorReadingPublisher(dir, "")
	logs := &bytes.Buffer{}
	clock := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	m.contributorPublish.logger = slog.New(slog.NewJSONHandler(logs, nil))
	m.contributorPublish.now = func() time.Time { return clock }
	return m, logs, &clock
}

func codexTestHeadroom() Headroom {
	return Headroom{Provider: "openai", Available: true, Limits: []LimitWindow{{Kind: "weekly", PctRemaining: 50}}}
}

func readPublisherHealth(t *testing.T, dir string) contributorPublisherHealth {
	t.Helper()
	var health contributorPublisherHealth
	readJSONFile(t, ContributorPublisherHealthPath(dir, "codex", ""), &health)
	return health
}

func publishLogLines(t *testing.T, logs *bytes.Buffer, op string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		if rec["operation"] == op {
			out = append(out, rec)
		}
	}
	return out
}

func TestPublishHealth_SuccessIsRecordedWithoutWarnings(t *testing.T) {
	dir := t.TempDir()
	m, logs, _ := healthTestPublisher(dir)
	m.announceContributorPublisher()
	m.SetHeadroom(codexTestHeadroom())

	health := readPublisherHealth(t, dir)
	if health.SuccessCount != 1 || health.ErrorCount != 0 || health.LastSuccessAt != "2026-12-22T12:00:00Z" ||
		health.Backend != "codex" || health.PID != os.Getpid() || health.IntervalMS != pollInterval.Milliseconds() {
		t.Errorf("health = %+v, want one success for codex from this process", health)
	}
	if logs.Len() != 0 {
		t.Errorf("a landed publish must not warn, got %s", logs)
	}
}

// A reading that cannot land while the rest of the directory works is a failed
// publish: the last success must not advance, and recovery must show.
func TestPublishHealth_ReadingFailureKeepsLastSuccess(t *testing.T) {
	dir := t.TempDir()
	m, logs, clock := healthTestPublisher(dir)
	m.SetHeadroom(codexTestHeadroom())

	// A directory at the target makes the rename fail, for root as well.
	reading := ContributorReadingPath(dir, "codex", "")
	if err := os.Remove(reading); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(reading, 0o700); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(5 * time.Minute)
	m.SetHeadroom(codexTestHeadroom())

	health := readPublisherHealth(t, dir)
	if health.SuccessCount != 1 || health.ErrorCount != 1 || health.LastError == "" ||
		health.LastSuccessAt != "2026-12-22T12:00:00Z" ||
		health.LastErrorAt != "2026-12-22T12:05:00Z" || health.UpdatedAt != "2026-12-22T12:05:00Z" {
		t.Errorf("health = %+v, want the old success kept and one error", health)
	}
	lines := publishLogLines(t, logs, "write_reading")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["backend"] != "codex" || lines[0]["path"] != reading {
		t.Errorf("write_reading log lines = %v, want one WARN naming codex and %s", lines, reading)
	}

	if err := os.Remove(reading); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(5 * time.Minute)
	m.SetHeadroom(codexTestHeadroom())
	health = readPublisherHealth(t, dir)
	if health.SuccessCount != 2 || health.LastSuccessAt != "2026-12-22T12:10:00Z" {
		t.Errorf("health = %+v, want the recovery recorded", health)
	}
}

// An unusable pool directory is the reported fault: nothing lands, health file
// included, so the log has to carry it on every poll without flooding.
func TestPublishHealth_UnusableDirWarnsThrottledAndKeepsWarning(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "pool")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	m, logs, clock := healthTestPublisher(notADir)

	m.announceContributorPublisher()
	if got := publishLogLines(t, logs, "write_marker"); len(got) == 0 {
		t.Fatal("a failed announce-time marker must warn")
	}
	logs.Reset()

	*clock = clock.Add(pollInterval)
	for range 3 {
		m.SetHeadroom(codexTestHeadroom())
	}
	for _, op := range []string{"write_reading", "write_marker", "write_health"} {
		if got := publishLogLines(t, logs, op); len(got) != 1 {
			t.Errorf("%s logged %d times in one burst, want 1", op, len(got))
		}
	}
	logs.Reset()

	*clock = clock.Add(pollInterval)
	m.SetHeadroom(codexTestHeadroom())
	got := publishLogLines(t, logs, "write_reading")
	if len(got) != 1 || got[0]["suppressed"] != float64(2) {
		t.Errorf("next poll logged %v, want one line reporting 2 suppressed", got)
	}
}

// A pool whose CLI is not installed has no publisher, so no health file may
// claim one.
func TestPublishHealth_NotInstalledRemovesHealthFile(t *testing.T) {
	dir := t.TempDir()
	m, logs, _ := healthTestPublisher(dir)
	m.SetHeadroom(codexTestHeadroom())

	h := failOpen("openai", errors.New("codex: command not found"))
	h.ProbeErrCause = ProbeCauseNotInstalled
	m.SetHeadroom(h)
	m.SetHeadroom(h) // already gone: not a failure
	if _, err := os.Stat(ContributorPublisherHealthPath(dir, "codex", "")); !os.IsNotExist(err) {
		t.Errorf("health file survived a not_installed probe: %v", err)
	}
	if logs.Len() != 0 {
		t.Errorf("removing absent files must not warn, got %s", logs)
	}
}

func TestBoundContributorPublishErr_KeepsTheCause(t *testing.T) {
	got := boundContributorPublishErr(errors.New(strings.Repeat("/long", 200) + ": permission denied"))
	if len(got) > maxContributorPublishErrLen+len("...") || !strings.HasSuffix(got, ": permission denied") {
		t.Errorf("bounded error = %q (%d bytes)", got, len(got))
	}
}
