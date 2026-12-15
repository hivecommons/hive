package github

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordReviewerAvailabilityAndPRDelay(t *testing.T) {
	path := filepath.Join(t.TempDir(), ReviewerPauseLogFile)
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	if err := RecordReviewerAvailability(path, false, "expired sign-in", t0); err != nil {
		t.Fatalf("open pause: %v", err)
	}
	// Idempotent repeat while paused keeps original Start.
	if err := RecordReviewerAvailability(path, false, "still paused", t0.Add(30*time.Minute)); err != nil {
		t.Fatalf("repeat pause: %v", err)
	}
	// Resume closes the window.
	if err := RecordReviewerAvailability(path, true, "", t0.Add(4*time.Hour)); err != nil {
		t.Fatalf("close pause: %v", err)
	}
	pauses, err := LoadReviewerPauses(path)
	if err != nil {
		t.Fatalf("LoadReviewerPauses: %v", err)
	}
	if len(pauses) != 1 || !pauses[0].Start.Equal(t0) || !pauses[0].End.Equal(t0.Add(4*time.Hour)) {
		t.Fatalf("pauses = %+v, want single 4h window", pauses)
	}

	// PR opened during the pause and merged after it is delayed.
	during := PullRequest{CreatedAt: t0.Add(time.Hour), MergedAt: t0.Add(5 * time.Hour)}
	if !PRDelayedByReviewerPause(during, pauses, t0.Add(6*time.Hour)) {
		t.Fatal("PR opened during reviewer pause must be marked delayed")
	}
	// PR already reviewed before the pause started is not delayed.
	reviewedBefore := PullRequest{
		CreatedAt: t0.Add(-2 * time.Hour),
		MergedAt:  t0.Add(2 * time.Hour),
		Rework:    PRReworkStats{FirstReviewAt: t0.Add(-time.Hour)},
	}
	if PRDelayedByReviewerPause(reviewedBefore, pauses, t0.Add(6*time.Hour)) {
		t.Fatal("PR already reviewed before pause must not be marked delayed")
	}
	// PR opened after the pause ended is not delayed.
	after := PullRequest{CreatedAt: t0.Add(5 * time.Hour), MergedAt: t0.Add(6 * time.Hour)}
	if PRDelayedByReviewerPause(after, pauses, t0.Add(7*time.Hour)) {
		t.Fatal("PR opened after pause ended must not be marked delayed")
	}
}

func TestRecordReviewerAvailabilityHandlesCorruptVsReadError(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	// Corrupt JSON resets cleanly and records the new pause window.
	corruptPath := filepath.Join(t.TempDir(), ReviewerPauseLogFile)
	if err := os.WriteFile(corruptPath, []byte("{not-json"), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	if err := RecordReviewerAvailability(corruptPath, false, "paused", t0); err != nil {
		t.Fatalf("corrupt file should recover, got err: %v", err)
	}
	pauses, err := LoadReviewerPauses(corruptPath)
	if err != nil || len(pauses) != 1 {
		t.Fatalf("after corrupt recovery: pauses=%+v err=%v, want 1 window", pauses, err)
	}

	// Non-corrupt read error (e.g. path is a directory) returns an error instead
	// of resetting the ledger.
	dirPath := t.TempDir()
	if err := RecordReviewerAvailability(dirPath, false, "paused", t0); err == nil {
		t.Fatal("expected read error when ledger path is a directory, got nil")
	}
}
