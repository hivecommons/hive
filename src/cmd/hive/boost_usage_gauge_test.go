package main

import (
	"errors"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/rotation"
)

func TestUsageGaugeFromHeadroomReadsTightestProvider(t *testing.T) {
	now := time.Now()
	used, ok := usageGaugeFromHeadroom(rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "claude", Available: true, PctRemaining: 60, CapturedAt: now},
		{Provider: "codex", Available: true, PctRemaining: 15, CapturedAt: now},
	}})
	if !ok || used != 85 {
		t.Fatalf("gauge = %v, %v; want 85, true", used, ok)
	}
}

func TestUsageGaugeFromHeadroomIsUnknownWithoutReadings(t *testing.T) {
	if _, ok := usageGaugeFromHeadroom(rotation.HeadroomResponse{}); ok {
		t.Fatal("no providers must read as unknown, not 0% used")
	}
	if _, ok := usageGaugeFromHeadroom(rotation.HeadroomResponse{Providers: []rotation.Headroom{{Provider: "claude"}}}); ok {
		t.Fatal("a provider that never produced a reading must read as unknown")
	}
}

// A failed probe reports PctRemaining 0 meaning "could not measure"; read as
// 0% remaining it would hold the provider floor for good on any hive with an
// uninstalled backend (hivecommons/hive#21830). A stale last-good reading
// still counts.
func TestLowestProviderHeadroomIgnoresFailedProbes(t *testing.T) {
	now := time.Now()
	failed := []rotation.Headroom{
		{Provider: "codex", Available: true, ProbeErr: errors.New("no credentials")},
		{Provider: "openai", Available: true, CapturedAt: now, ProbeErr: errors.New("api key: no usage endpoint")},
	}
	if got := lowestProviderHeadroom(rotation.HeadroomResponse{Providers: failed}); got != unknownProviderHeadroom {
		t.Fatalf("failed probes only: headroom = %v, want unknown (%d)", got, unknownProviderHeadroom)
	}
	withReadings := append([]rotation.Headroom{
		{Provider: "github", Available: true, PctRemaining: 40, CapturedAt: now},
		{Provider: "claude", Available: true, PctRemaining: 9, CapturedAt: now, Stale: true, ProbeErr: errors.New("rate limited")},
	}, failed...)
	if got := lowestProviderHeadroom(rotation.HeadroomResponse{Providers: withReadings}); got != 9 {
		t.Fatalf("headroom = %v, want 9 from the stale claude reading", got)
	}
}
