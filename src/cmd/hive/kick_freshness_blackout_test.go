package main

import (
	"io"
	"log/slog"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
)

// The blackout alert must stay quiet for a single withheld cycle, raise at the
// threshold, and clear (and reset the counter) once a cycle delivers.
func TestObserveKickFreshnessBlackout_ThresholdAndClear(t *testing.T) {
	kickFreshnessBlackoutCycles.Store(0)
	t.Cleanup(func() { kickFreshnessBlackoutCycles.Store(0) })
	srv := dashboard.NewServer(0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	snap := &github.ActionableResult{StaleRepos: []string{"o/a"}}

	for i := 1; i < kickFreshnessBlackoutThreshold; i++ {
		observeKickFreshnessBlackout(srv, snap, true)
		if _, ok := alertByID(publishedAlerts(t, srv), "kick-freshness-blackout"); ok {
			t.Fatalf("alert raised after %d withheld cycle(s), want none below the threshold", i)
		}
	}
	observeKickFreshnessBlackout(srv, snap, true)
	if _, ok := alertByID(publishedAlerts(t, srv), "kick-freshness-blackout"); !ok {
		t.Fatalf("no alert after %d consecutive withheld cycles", kickFreshnessBlackoutThreshold)
	}
	observeKickFreshnessBlackout(srv, snap, false)
	if _, ok := alertByID(publishedAlerts(t, srv), "kick-freshness-blackout"); ok {
		t.Fatal("alert still present after a cycle delivered kicks")
	}
	if got := kickFreshnessBlackoutCycles.Load(); got != 0 {
		t.Fatalf("counter = %d after a delivering cycle, want 0", got)
	}
}

// A nil dashboard must not panic on either path.
func TestObserveKickFreshnessBlackout_NilDashboard(t *testing.T) {
	kickFreshnessBlackoutCycles.Store(0)
	t.Cleanup(func() { kickFreshnessBlackoutCycles.Store(0) })
	for i := 0; i < 3; i++ {
		observeKickFreshnessBlackout(nil, nil, true)
	}
	observeKickFreshnessBlackout(nil, nil, false)
}
