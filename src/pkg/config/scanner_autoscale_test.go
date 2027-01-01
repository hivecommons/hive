package config

import (
	"strings"
	"testing"
	"time"
)

func scannerAutoscaleTestConfig(enabled bool, replicas int) *Config {
	return &Config{AgentRuntimeConfig: AgentRuntimeConfig{
		Agents: map[string]AgentConfig{
			"scanner":  {ID: "scanner", Enabled: true, Replicas: replicas},
			"reviewer": {ID: "reviewer", Enabled: true, Role: "reviewer"},
		},
	}, Scanner: ScannerConfig{Autoscale: ScannerAutoscaleConfig{Enabled: enabled, Min: 1, Max: 3}}}
}

func TestScannerAutoscaleDefaultsAndOff(t *testing.T) {
	var a ScannerAutoscaleConfig
	if a.Enabled {
		t.Fatal("scanner.autoscale must be off by default")
	}
	if a.EffectiveMin() != DefaultScannerAutoscaleMin || a.EffectiveMax() != DefaultScannerAutoscaleMax {
		t.Fatalf("band = %d..%d", a.EffectiveMin(), a.EffectiveMax())
	}
	if a.EffectiveCooldown() != DefaultScannerAutoscaleCooldown || a.EffectiveScaleUpCycles() != DefaultScannerAutoscaleScaleUpCycles || a.EffectiveScaleDownCycles() != DefaultScannerAutoscaleScaleDownCycles {
		t.Fatalf("cycle defaults wrong: %+v", a)
	}
	a.Max = DefaultMaxAgentReplicas + 3
	if a.EffectiveMax() != DefaultMaxAgentReplicas {
		t.Fatalf("max not capped: %d", a.EffectiveMax())
	}
	a.Cooldown = "90s"
	if a.EffectiveCooldown() != 90*time.Second {
		t.Fatalf("cooldown = %s", a.EffectiveCooldown())
	}
}

func TestScannerAutoscaleValidate(t *testing.T) {
	cases := []struct {
		name string
		cfg  ScannerAutoscaleConfig
		want string
	}{
		{"disabled anything goes", ScannerAutoscaleConfig{Min: 9, Max: 1}, ""},
		{"min above max", ScannerAutoscaleConfig{Enabled: true, Min: 3, Max: 2}, "min 3 is greater than max 2"},
		{"max above cap", ScannerAutoscaleConfig{Enabled: true, Max: DefaultMaxAgentReplicas + 1}, "exceeds the replica cap"},
		{"bad cooldown", ScannerAutoscaleConfig{Enabled: true, Cooldown: "soon"}, "cooldown"},
		{"ok", ScannerAutoscaleConfig{Enabled: true, Min: 1, Max: 4, Cooldown: "5m"}, ""},
	}
	for _, tc := range cases {
		err := tc.cfg.Validate()
		if tc.want == "" && err != nil {
			t.Fatalf("%s: unexpected %v", tc.name, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Fatalf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestScannerAutoscaleRejectsSharedLane(t *testing.T) {
	cfg := scannerAutoscaleTestConfig(true, 1)
	cfg.Review.Reviewers.Autoscale.Enabled = true
	cfg.Review.Reviewers.Autoscale.Agent = "scanner"
	if err := cfg.ValidateAutoscaleLanes(); err == nil || !strings.Contains(err.Error(), "reviewer autoscale lane") {
		t.Fatalf("shared lane must be rejected, got %v", err)
	}
}

func TestScannerAutoscaleAgentResolution(t *testing.T) {
	cfg := scannerAutoscaleTestConfig(true, 1)
	if got := cfg.ScannerAutoscaleAgent(); got != "scanner" {
		t.Fatalf("named scanner = %q", got)
	}
	delete(cfg.Agents, "scanner")
	cfg.Agents["triage"] = AgentConfig{ID: "triage", Enabled: true, Role: "scanner"}
	if got := cfg.ScannerAutoscaleAgent(); got != "triage" {
		t.Fatalf("role lookup = %q", got)
	}
	delete(cfg.Agents, "triage")
	if got := cfg.ScannerAutoscaleAgent(); got != "" {
		t.Fatalf("none = %q", got)
	}
	if cfg.ScannerAutoscaleEnabled() {
		t.Fatal("enabled must resolve a real base agent")
	}
}

func TestExpandAgentReplicasUsesScannerAutoscaleActiveCount(t *testing.T) {
	cfg := scannerAutoscaleTestConfig(true, 2)
	if err := cfg.ExpandAgentReplicas(); err != nil {
		t.Fatal(err)
	}
	if got := agentNames(cfg); strings.Join(got, " ") != "reviewer scanner scanner-2" {
		t.Fatalf("initial expansion = %v", got)
	}
	if err := cfg.SetScannerAutoscaleActive(3); err != nil {
		t.Fatal(err)
	}
	if got := agentNames(cfg); strings.Join(got, " ") != "reviewer scanner scanner-2 scanner-3" {
		t.Fatalf("scaled up = %v", got)
	}
	s3 := cfg.Agents["scanner-3"]
	if s3.ReplicaOf != "scanner" || s3.ReplicaIndex != 3 || s3.ReplicaCount != 3 || s3.BeadsDir != "/data/beads/scanner-3" {
		t.Fatalf("scanner-3 = %+v", s3)
	}
	if cfg.Agents["scanner"].Replicas != 2 {
		t.Fatalf("declared replicas changed: %d", cfg.Agents["scanner"].Replicas)
	}
	if got := cfg.ScannerAutoscaleReplicas(); strings.Join(got, " ") != "scanner scanner-2 scanner-3" {
		t.Fatalf("lane = %v", got)
	}
	// Out-of-band targets clamp into the band.
	if err := cfg.SetScannerAutoscaleActive(9); err != nil || cfg.ScannerAutoscaleActive != 3 {
		t.Fatalf("clamp: active=%d err=%v", cfg.ScannerAutoscaleActive, err)
	}
}

func TestExpandAgentReplicasScannerAutoscaleOffIgnoresActive(t *testing.T) {
	cfg := scannerAutoscaleTestConfig(false, 2)
	cfg.ScannerAutoscaleActive = 3
	if err := cfg.ExpandAgentReplicas(); err != nil {
		t.Fatal(err)
	}
	if got := agentNames(cfg); strings.Join(got, " ") != "reviewer scanner scanner-2" {
		t.Fatalf("autoscale off must use declared replicas: %v", got)
	}
	if cfg.ScannerAutoscaleReplicas() != nil {
		t.Fatal("ScannerAutoscaleReplicas must be nil when off")
	}
}
