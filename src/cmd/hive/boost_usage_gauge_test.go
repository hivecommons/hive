package main

import (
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
