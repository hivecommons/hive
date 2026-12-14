package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// The planner and the merge lanes share one switch (hivecommons/hive#21694):
// since is the first read that found the setting on, it holds while the
// setting stays on, a read that finds it off clears it, and turning it on
// again starts a new since. Off, the lanes read no since at all, so no
// approval counts for the fixed-blocking rule.
func TestOwnBlockingNotesSwitchSince(t *testing.T) {
	var s ownBlockingNotesSwitch
	cfg := &config.Config{}
	t0 := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	if on, since := s.observe(cfg, t0); on || !since.IsZero() {
		t.Fatalf("off: on=%v since=%v, want off and no since", on, since)
	}
	if on, since := s.observe(nil, t0); on || !since.IsZero() {
		t.Fatalf("nil config: on=%v since=%v, want off and no since", on, since)
	}

	cfg.Review.OwnThreads.ResolveFixedBlocking = true
	if on, since := s.observe(cfg, t0); !on || !since.Equal(t0) {
		t.Fatalf("first on read: on=%v since=%v, want on since %v", on, since, t0)
	}
	if on, since := s.observe(cfg, t0.Add(time.Hour)); !on || !since.Equal(t0) {
		t.Fatalf("still on: on=%v since=%v, want since kept at %v", on, since, t0)
	}

	cfg.Review.OwnThreads.ResolveFixedBlocking = false
	if on, since := s.observe(cfg, t0.Add(2*time.Hour)); on || !since.IsZero() {
		t.Fatalf("turned off: on=%v since=%v, want off and no since", on, since)
	}

	cfg.Review.OwnThreads.ResolveFixedBlocking = true
	t3 := t0.Add(3 * time.Hour)
	if on, since := s.observe(cfg, t3); !on || !since.Equal(t3) {
		t.Fatalf("on again: on=%v since=%v, want a new since %v", on, since, t3)
	}

	// The lane readers see the same state.
	if !s.laneSwitch(cfg)("acme/widget") {
		t.Fatal("lane switch reads off while the setting is on")
	}
	if got := s.laneVerifiedSince(cfg)("acme/widget"); !got.Equal(t3) {
		t.Fatalf("lane verified-since = %v, want %v", got, t3)
	}
	cfg.Review.OwnThreads.ResolveFixedBlocking = false
	if s.laneSwitch(cfg)("acme/widget") || !s.laneVerifiedSince(cfg)("acme/widget").IsZero() {
		t.Fatal("lane readers must read off and no since once the setting is off")
	}
}

// The stage drivers install both lane readers from the shared switch, so
// the governor's sweep and the engine loop read the setting the same way.
func TestStageDriverOptionsInstallFixedBlockingReaders(t *testing.T) {
	helper, _ := optionsFieldsSet(t, "stage_driver_options.go", "applyStageDriverOptions", "opts")
	for _, want := range []string{"ResolveFixedBlockingOwnThreads", "FixedBlockingOwnThreadsVerifiedSince"} {
		if !helper[want] {
			t.Errorf("applyStageDriverOptions does not set %s", want)
		}
	}
}
