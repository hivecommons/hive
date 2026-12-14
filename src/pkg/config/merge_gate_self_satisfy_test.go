package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestMergeGateSelfSatisfyConfig(t *testing.T) {
	for _, tc := range []struct {
		name        string
		yaml        string
		wantEnabled bool
		wantSoak    time.Duration
		wantMax     int
	}{
		{name: "absent is on with defaults", yaml: "governor: {}", wantEnabled: true, wantSoak: 15 * time.Minute, wantMax: 3},
		{name: "explicit kill switch", yaml: "governor: {merge_gate_self_satisfy_enabled: false}", wantEnabled: false, wantSoak: 15 * time.Minute, wantMax: 3},
		{name: "custom soak", yaml: "governor: {merge_gate_self_satisfy_soak: 30m}", wantEnabled: true, wantSoak: 30 * time.Minute, wantMax: 3},
		{name: "zero soak disables", yaml: "governor: {merge_gate_self_satisfy_soak: 0s}", wantEnabled: false, wantSoak: 0, wantMax: 3},
		{name: "custom cap", yaml: "governor: {merge_gate_self_satisfy_max_per_pass: 7}", wantEnabled: true, wantSoak: 15 * time.Minute, wantMax: 7},
		{name: "zero cap falls back", yaml: "governor: {merge_gate_self_satisfy_max_per_pass: 0}", wantEnabled: true, wantSoak: 15 * time.Minute, wantMax: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
				t.Fatal(err)
			}
			enabled, soak, maxPerPass := cfg.MergeGateSelfSatisfy()
			if enabled != tc.wantEnabled || soak != tc.wantSoak || maxPerPass != tc.wantMax {
				t.Fatalf("MergeGateSelfSatisfy() = (%v, %s, %d), want (%v, %s, %d)",
					enabled, soak, maxPerPass, tc.wantEnabled, tc.wantSoak, tc.wantMax)
			}
		})
	}
}

func TestMergeGateSelfSatisfyNilConfigIsOff(t *testing.T) {
	var cfg *Config
	if enabled, _, _ := cfg.MergeGateSelfSatisfy(); enabled {
		t.Fatal("a nil config must not enable the pass")
	}
}

func TestMergeGateSelfSatisfyRejectsNegativeValues(t *testing.T) {
	for _, raw := range []string{
		"governor: {merge_gate_self_satisfy_soak: -1s}",
		"governor: {merge_gate_self_satisfy_max_per_pass: -1}",
	} {
		var cfg Config
		if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: expected a validation error", raw)
		}
	}
}
