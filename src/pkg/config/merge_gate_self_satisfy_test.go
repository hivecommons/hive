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

// governor.merge_gate_self_satisfy_stage_050 is an opt-in: absent or false
// keeps the pass at 080/095/100 (hivecommons/hive#24363).
func TestMergeGateSelfSatisfyStage050DefaultsOff(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want bool
	}{
		{name: "absent is off", yaml: "governor: {}", want: false},
		{name: "explicit false", yaml: "governor: {merge_gate_self_satisfy_stage_050: false}", want: false},
		{name: "explicit true", yaml: "governor: {merge_gate_self_satisfy_stage_050: true}", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
				t.Fatal(err)
			}
			if got := cfg.MergeGateSelfSatisfyStage050(); got != tc.want {
				t.Fatalf("MergeGateSelfSatisfyStage050() = %v, want %v", got, tc.want)
			}
		})
	}
	var nilCfg *Config
	if nilCfg.MergeGateSelfSatisfyStage050() {
		t.Fatal("a nil config must not enable the stage 050 opt-in")
	}
}

// The dashboard setters (PATCH /api/config/governor,
// hivecommons/hive#24363) record the operator's explicit values so a
// save-and-reload round-trips them verbatim.
func TestSetMergeGateSelfSatisfyKnobs(t *testing.T) {
	var cfg Config
	cfg.SetMergeGateSelfSatisfyEnabled(false)
	cfg.SetMergeGateSelfSatisfyStage050(true)
	cfg.SetMergeGateSelfSatisfySoak(45 * time.Minute)
	cfg.SetMergeGateSelfSatisfyMaxPerPass(6)

	if cfg.Governor.MergeGateSelfSatisfyEnabled == nil || *cfg.Governor.MergeGateSelfSatisfyEnabled {
		t.Fatal("SetMergeGateSelfSatisfyEnabled(false) must record an explicit false")
	}
	if !cfg.MergeGateSelfSatisfyStage050() {
		t.Fatal("SetMergeGateSelfSatisfyStage050(true) must record the opt-in")
	}
	enabled, soak, maxPerPass := cfg.MergeGateSelfSatisfy()
	if enabled || soak != 45*time.Minute || maxPerPass != 6 {
		t.Fatalf("MergeGateSelfSatisfy() = (%v, %s, %d), want (false, 45m, 6)", enabled, soak, maxPerPass)
	}

	// Explicit zeros: a zero soak disables the pass; a zero cap restores the
	// default (3).
	cfg.SetMergeGateSelfSatisfySoak(0)
	cfg.SetMergeGateSelfSatisfyMaxPerPass(0)
	cfg.SetMergeGateSelfSatisfyEnabled(true)
	cfg.SetMergeGateSelfSatisfyStage050(false)
	enabled, soak, maxPerPass = cfg.MergeGateSelfSatisfy()
	if enabled || soak != 0 || maxPerPass != DefaultMergeGateSelfSatisfyMaxPerPass {
		t.Fatalf("MergeGateSelfSatisfy() = (%v, %s, %d), want (false, 0s, %d)", enabled, soak, maxPerPass, DefaultMergeGateSelfSatisfyMaxPerPass)
	}
	if cfg.MergeGateSelfSatisfyStage050() {
		t.Fatal("SetMergeGateSelfSatisfyStage050(false) must clear the opt-in")
	}
}
