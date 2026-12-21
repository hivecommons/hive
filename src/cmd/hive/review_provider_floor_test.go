package main

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/rotation"
)

// hivecommons/hive#25260: the lane floor reads only the provider the lane
// runs on, so an exhausted provider no agent uses cannot pin the lane at one
// replica; with no provider it still reads every provider.
func TestProviderGuardInputsFromReadsOnlyTheLaneProvider(t *testing.T) {
	now := time.Now()
	rep := fixedHeadroomReporter{rotation.HeadroomResponse{Providers: []rotation.Headroom{
		{Provider: "anthropic", Available: true, PctRemaining: 41, CapturedAt: now},
		{Provider: "google", Available: false, PctRemaining: 0, CapturedAt: now},
	}}}
	if _, pct := providerGuardInputsFrom(rep, "anthropic"); pct != 41 {
		t.Fatalf("anthropic lane headroom = %v, want 41", pct)
	}
	if _, pct := providerGuardInputsFrom(rep, ""); pct != 0 {
		t.Fatalf("all-provider headroom = %v, want 0", pct)
	}
	if _, pct := providerGuardInputsFrom(rep, "openai"); pct != unknownProviderHeadroom {
		t.Fatalf("openai lane headroom = %v, want unknown (%v)", pct, unknownProviderHeadroom)
	}
}

func TestLaneProviderMapsBackend(t *testing.T) {
	cfg := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{
		Agents: map[string]config.AgentConfig{"scanner": {Enabled: true, Backend: "claude"}},
	}}
	if got := laneProvider(cfg, "scanner"); got != "anthropic" {
		t.Fatalf("laneProvider(scanner) = %q, want anthropic", got)
	}
	if got := laneProvider(cfg, "missing"); got != "" {
		t.Fatalf("laneProvider(missing) = %q, want empty", got)
	}
	if got := laneProvider(nil, "scanner"); got != "" {
		t.Fatalf("laneProvider(nil) = %q, want empty", got)
	}
}
