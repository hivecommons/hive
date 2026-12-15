package github

import (
	"encoding/json"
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
	if _, err := LoadReviewerPauses(dirPath); err == nil {
		t.Fatal("LoadReviewerPauses on directory: expected error, got nil")
	}
}

func TestReviewerPausesDefaultPathRetentionCapAndEdgeCases(t *testing.T) {
	origPath := ReviewerPauseLogPath
	defaultPath := filepath.Join(t.TempDir(), ReviewerPauseLogFile)
	ReviewerPauseLogPath = defaultPath
	t.Cleanup(func() { ReviewerPauseLogPath = origPath })

	// Missing file returns empty slice without error.
	if got, err := LoadReviewerPauses(""); err != nil || len(got) != 0 {
		t.Fatalf("missing default ledger: got=%+v err=%v, want empty nil", got, err)
	}
	// Closing when no pause is open is a no-op.
	if err := RecordReviewerAvailability("", true, "", time.Time{}); err != nil {
		t.Fatalf("close without open pause: %v", err)
	}
	// Open with zero timestamp defaults to now, then close with earlier timestamp clamps End to Start.
	if err := RecordReviewerAvailability("", false, "  rate-limit  ", time.Time{}); err != nil {
		t.Fatalf("open pause with zero time: %v", err)
	}
	opened, err := LoadReviewerPauses("")
	if err != nil || len(opened) != 1 || opened[0].Start.IsZero() || opened[0].Reason != "rate-limit" {
		t.Fatalf("opened = %+v err=%v", opened, err)
	}
	earlier := opened[0].Start.Add(-time.Hour)
	if err := RecordReviewerAvailability("", true, "", earlier); err != nil {
		t.Fatalf("close pause with earlier time: %v", err)
	}
	closed, err := LoadReviewerPauses("")
	if err != nil || len(closed) != 1 || !closed[0].End.Equal(closed[0].Start) {
		t.Fatalf("clamped close = %+v err=%v, want End == Start", closed, err)
	}

	// Retention pruning drops expired windows and cap trims to reviewerPauseMaxWindows.
	tNow := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	seed := make([]ReviewerPauseWindow, 0, reviewerPauseMaxWindows+2)
	seed = append(seed, ReviewerPauseWindow{
		Start: tNow.Add(-reviewerPauseLogRetention - 48*time.Hour),
		End:   tNow.Add(-reviewerPauseLogRetention - 24*time.Hour),
	})
	for i := 0; i < reviewerPauseMaxWindows+1; i++ {
		s := tNow.Add(-time.Duration(reviewerPauseMaxWindows+2-i) * time.Minute)
		seed = append(seed, ReviewerPauseWindow{Start: s, End: s.Add(30 * time.Second)})
	}
	raw, err := json.Marshal(reviewerPauseLedger{GeneratedAt: tNow, Windows: seed})
	if err != nil {
		t.Fatalf("marshal seed: %v", err)
	}
	capPath := filepath.Join(t.TempDir(), ReviewerPauseLogFile)
	if err := os.WriteFile(capPath, raw, 0o644); err != nil {
		t.Fatalf("write seed: %v", err)
	}
	if err := RecordReviewerAvailability(capPath, false, "newest", tNow); err != nil {
		t.Fatalf("record on full ledger: %v", err)
	}
	got, err := LoadReviewerPauses(capPath)
	if err != nil || len(got) != reviewerPauseMaxWindows {
		t.Fatalf("capped windows = %d err=%v, want %d", len(got), err, reviewerPauseMaxWindows)
	}
	if got[len(got)-1].Reason != "newest" {
		t.Fatalf("last window reason = %q, want newest", got[len(got)-1].Reason)
	}
}

func TestPRDelayedByReviewerPauseEdgeCases(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	openPause := []ReviewerPauseWindow{
		{},                                     // zero Start skipped
		{Start: t0, End: t0.Add(-time.Minute)}, // End before Start skipped
		{Start: t0.Add(time.Hour)},             // active pause (End zero)
	}

	if !PRDelayedByReviewerPause(PullRequest{Rework: PRReworkStats{ReviewerPauseDelayed: true}}, nil, t0) {
		t.Fatal("explicit ReviewerPauseDelayed flag must return true")
	}
	if PRDelayedByReviewerPause(PullRequest{CreatedAt: t0}, nil, t0) {
		t.Fatal("empty pauses must return false")
	}
	if PRDelayedByReviewerPause(PullRequest{}, openPause, t0.Add(2*time.Hour)) {
		t.Fatal("zero CreatedAt must return false")
	}
	// ClosedAt fallback when MergedAt is zero.
	closedPR := PullRequest{CreatedAt: t0, ClosedAt: t0.Add(2 * time.Hour)}
	if !PRDelayedByReviewerPause(closedPR, openPause, t0.Add(3*time.Hour)) {
		t.Fatal("PR closed during active pause must be marked delayed")
	}
	// Open PR uses now fallback; zero now returns false.
	openPR := PullRequest{CreatedAt: t0}
	if PRDelayedByReviewerPause(openPR, openPause, time.Time{}) {
		t.Fatal("open PR with zero now must return false")
	}
	if !PRDelayedByReviewerPause(openPR, openPause, t0.Add(2*time.Hour)) {
		t.Fatal("open PR overlapping active pause must return true")
	}
	// MergedAt before CreatedAt returns false.
	badSpan := PullRequest{CreatedAt: t0.Add(time.Hour), MergedAt: t0}
	if PRDelayedByReviewerPause(badSpan, openPause, t0.Add(2*time.Hour)) {
		t.Fatal("PR with end before CreatedAt must return false")
	}
}
