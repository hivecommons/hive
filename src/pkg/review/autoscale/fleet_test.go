package autoscale

import (
	"strings"
	"testing"
	"time"
)

func fleetTestBand() FleetBand {
	return FleetBand{TargetBacklog: 2, ScaleUpCycles: 2, ScaleDownCycles: 3, Cooldown: 5 * time.Minute, CheckEvery: time.Minute, MinScanners: 1, MaxSharePercent: 50}
}

// fleetRun feeds the same observation for n cycles and returns the target.
func fleetRun(f *Fleet, band FleetBand, now *time.Time, n int, obs FleetObservation) int {
	for i := 0; i < n; i++ {
		*now = now.Add(band.CheckEvery)
		obs.Now = *now
		f.Observe(band, obs)
	}
	return f.Target()
}

func TestFleetFollowsTheReviewBacklog(t *testing.T) {
	f, band, now := &Fleet{}, fleetTestBand(), time.Unix(1_800_000_000, 0)
	busy := FleetObservation{Waiting: 5, Scanners: 20, Room: -1}
	if got := fleetRun(f, band, &now, 1, busy); got != 0 {
		t.Fatalf("target after one cycle = %d, want 0 until scale_up_cycles", got)
	}
	if got := fleetRun(f, band, &now, 1, busy); got != 3 {
		t.Fatalf("target = %d, want 3 for 5 waiting at 2 each", got)
	}
	// The three are reviewing and nothing waits: they are still needed.
	if got := fleetRun(f, band, &now, 10, FleetObservation{Reviewing: 3, Scanners: 20, Room: -1}); got != 3 {
		t.Fatalf("target = %d while three review, want 3", got)
	}
	// All cleared.
	if got := fleetRun(f, band, &now, 3, FleetObservation{Scanners: 20, Room: -1}); got != 0 {
		t.Fatalf("target = %d with no reviews left, want 0", got)
	}
}

func TestFleetHoldsADecreaseForTheCooldown(t *testing.T) {
	f, band, now := &Fleet{}, fleetTestBand(), time.Unix(1_800_000_000, 0)
	fleetRun(f, band, &now, 2, FleetObservation{Waiting: 2, Scanners: 4, Room: -1})
	quiet := FleetObservation{Scanners: 4, Room: -1}
	if got := fleetRun(f, band, &now, 4, quiet); got != 1 || !strings.HasPrefix(f.LastDecision().Reason, "cooldown") {
		t.Fatalf("target = %d reason %q, want 1 held by the cooldown", got, f.LastDecision().Reason)
	}
	if got := fleetRun(f, band, &now, 1, quiet); got != 0 {
		t.Fatalf("target = %d after the cooldown, want 0", got)
	}
}

func TestFleetDoesNotFlap(t *testing.T) {
	f, band, now := &Fleet{}, fleetTestBand(), time.Unix(1_800_000_000, 0)
	changes, last := 0, 0
	for i := 0; i < 60; i++ {
		waiting := 0
		if i%2 == 0 {
			waiting = 4
		}
		if got := fleetRun(f, band, &now, 1, FleetObservation{Waiting: waiting, Scanners: 10, Room: -1}); got != last {
			changes, last = changes+1, got
		}
	}
	if changes != 0 {
		t.Fatalf("a backlog that comes and goes every cycle changed the target %d times", changes)
	}
}

func TestFleetBounds(t *testing.T) {
	for _, tc := range []struct {
		name string
		obs  FleetObservation
		want int
		by   string
	}{
		{"share", FleetObservation{Waiting: 100, Scanners: 10, Room: -1}, 5, "max_share_percent"},
		{"small fleet lends its spare worker", FleetObservation{Waiting: 100, Scanners: 2, Room: -1}, 1, ""},
		{"minimum", FleetObservation{Waiting: 100, Scanners: 1, Room: -1}, 0, "min_scanners"},
		{"grant", FleetObservation{Waiting: 100, Scanners: 10, Room: 2}, 2, "max_runners"},
		{"free reviewers first", FleetObservation{Waiting: 4, IdleReviewers: 2, Scanners: 10, Room: -1}, 0, ""},
	} {
		f, band, now := &Fleet{}, fleetTestBand(), time.Unix(1_800_000_000, 0)
		if got := fleetRun(f, band, &now, 3, tc.obs); got != tc.want {
			t.Errorf("%s: target = %d, want %d", tc.name, got, tc.want)
		}
		if tc.by != "" && !strings.Contains(f.LastDecision().Reason, tc.by) {
			t.Errorf("%s: reason %q does not name %s", tc.name, f.LastDecision().Reason, tc.by)
		}
	}
	// A bound that drops applies at once.
	f, band, now := &Fleet{}, fleetTestBand(), time.Unix(1_800_000_000, 0)
	fleetRun(f, band, &now, 2, FleetObservation{Waiting: 100, Scanners: 10, Room: -1})
	if got := fleetRun(f, band, &now, 1, FleetObservation{Waiting: 100, Scanners: 4, Room: -1}); got != 2 {
		t.Fatalf("target = %d after the fleet shrank to 4, want 2", got)
	}
}
