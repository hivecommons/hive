package rotation

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// captureSlog swaps slog's default for a WARN-level text handler on a buffer,
// so a test can assert what the publish-write path logged. Restored on cleanup.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	prev := slog.Default()
	buf := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

// blockReadingWrite makes the reading file's path a directory, so the atomic
// write's final rename fails with EISDIR while the marker path in the same
// pool directory stays writable. That makes a per-write failure deterministic
// without depending on the test running as a non-root user (chmod tricks do).
func blockReadingWrite(t *testing.T, dir, backend, account string) {
	t.Helper()
	if err := os.Mkdir(ContributorReadingPath(dir, backend, account), 0o700); err != nil {
		t.Fatalf("block reading path: %v", err)
	}
}

// A failed publish write must not stay silent (hivecommons/hive#26033): the
// failure is counted in the publisher's self-health, logged at WARN, and —
// while the marker path is still writable — carried in the marker body an
// operator reads from the pool directory.
func TestPublishContributorReading_RecordsAndLogsWriteFailure(t *testing.T) {
	dir := t.TempDir()
	m := NewContributorReadingPublisher(dir, "")
	blockReadingWrite(t, dir, "codex", "")
	buf := captureSlog(t)

	m.SetHeadroom(Headroom{Provider: "openai", Available: true, Limits: []LimitWindow{{Kind: "weekly", PctRemaining: 50}}})

	if !strings.Contains(buf.String(), "contributor quota publish write failed") {
		t.Errorf("no WARN for a failed publish write; log = %q", buf.String())
	}
	h := m.contributorHealth()
	if h.Errors == 0 {
		t.Errorf("health = %+v, want the reading failure counted", h)
	}
	// The marker write itself succeeded (its path is writable), so it must
	// carry this cycle's failure for the operator.
	var marker contributorPublisherMarker
	readJSONFile(t, ContributorPublisherMarkerPath(dir, "codex", ""), &marker)
	if marker.Errors == 0 || marker.LastError == "" {
		t.Errorf("marker = %+v, want the write failure visible in the presence marker body", marker)
	}
}

// The log-gap throttle: a repeat failure inside the gap is suppressed, and a
// sustained fault logs again once the gap has passed — the crux/relaystats
// pattern, so a hot external feed cannot flood the log (hivecommons/hive#26033).
func TestPublishContributorReading_LogGapThrottlesRepeatedFailures(t *testing.T) {
	dir := t.TempDir()
	m := NewContributorReadingPublisher(dir, "")
	blockReadingWrite(t, dir, "codex", "")
	buf := captureSlog(t)

	base := time.Now()
	m.now = func() time.Time { return base }
	h := Headroom{Provider: "openai", Available: true, Limits: []LimitWindow{{Kind: "weekly", PctRemaining: 50}}}
	m.SetHeadroom(h)
	m.SetHeadroom(h) // inside the gap: suppressed
	if n := strings.Count(buf.String(), "contributor quota publish write failed"); n != 1 {
		t.Fatalf("logged %d WARN lines for a repeat failure inside the gap, want 1 (log = %q)", n, buf.String())
	}

	m.now = func() time.Time { return base.Add(contributorPublishLogGap) }
	m.SetHeadroom(h) // the gap has passed: a sustained fault logs again
	if n := strings.Count(buf.String(), "contributor quota publish write failed"); n != 2 {
		t.Fatalf("logged %d WARN lines after the gap, want 2 (log = %q)", n, buf.String())
	}
}

// A healthy publish cycle lands the self-health in the marker body: counts
// advance, no error is recorded, and last_success_at is set, so an operator
// can tell "alive and landing writes" from "running but writing nothing".
func TestPublishContributorReading_MarkerCarriesHealth(t *testing.T) {
	dir := t.TempDir()
	m := NewContributorReadingPublisher(dir, "")
	m.SetHeadroom(Headroom{Provider: "openai", Available: true, Limits: []LimitWindow{{Kind: "weekly", PctRemaining: 50}}})

	var marker contributorPublisherMarker
	readJSONFile(t, ContributorPublisherMarkerPath(dir, "codex", ""), &marker)
	if marker.Errors != 0 || marker.LastError != "" {
		t.Errorf("marker = %+v, want no recorded failures on a healthy pool", marker)
	}
	if marker.Writes < 2 { // the reading and the marker itself
		t.Errorf("marker writes = %d, want the reading and marker writes counted", marker.Writes)
	}
	if marker.LastSuccessAt == "" {
		t.Errorf("marker = %+v, want last_success_at set on a healthy pool", marker)
	}
	if _, err := time.Parse(time.RFC3339, marker.LastSuccessAt); err != nil {
		t.Errorf("last_success_at %q is not RFC3339: %v", marker.LastSuccessAt, err)
	}
}

// When nothing can land at all — here the pool directory path is a regular
// file, so even its MkdirAll fails — the announce-time marker writes are
// counted and logged too, not discarded: the startup banner must not be the
// last thing an operator hears from a publisher that writes nothing.
func TestAnnounceContributorPublisher_RecordsAndLogsWriteFailure(t *testing.T) {
	parent := t.TempDir()
	poolDir := filepath.Join(parent, "pool")
	if err := os.WriteFile(poolDir, []byte("occupied"), 0o600); err != nil {
		t.Fatalf("occupy pool dir path: %v", err)
	}
	m := NewContributorReadingPublisher(poolDir, "")
	buf := captureSlog(t)

	m.announceContributorPublisher()

	if !strings.Contains(buf.String(), "contributor quota publish write failed") {
		t.Errorf("no WARN for failed announce-time marker writes; log = %q", buf.String())
	}
	if h := m.contributorHealth(); h.Errors == 0 {
		t.Errorf("health = %+v, want the announce-time failures counted", h)
	}
}
