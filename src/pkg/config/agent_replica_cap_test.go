package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestMaxAgentReplicasCapDefault pins the zero value: an unset (or
// non-positive) max_agent_replicas means DefaultMaxAgentReplicas, and a nil
// config keeps the default too, so an existing hive.yaml that says nothing
// is unaffected.
func TestMaxAgentReplicasCapDefault(t *testing.T) {
	var cfg Config
	if got := cfg.MaxAgentReplicasCap(); got != DefaultMaxAgentReplicas {
		t.Fatalf("unset cap = %d, want %d", got, DefaultMaxAgentReplicas)
	}
	cfg.MaxAgentReplicas = -1
	if got := cfg.MaxAgentReplicasCap(); got != DefaultMaxAgentReplicas {
		t.Fatalf("negative cap = %d, want the default %d", got, DefaultMaxAgentReplicas)
	}
	var nilCfg *Config
	if got := nilCfg.MaxAgentReplicasCap(); got != DefaultMaxAgentReplicas {
		t.Fatalf("nil config cap = %d, want the default %d", got, DefaultMaxAgentReplicas)
	}
}

// TestMaxAgentReplicasCapHonored pins that a configured cap widens the
// agents-pass validation: replicas up to the cap expand, one above it is
// rejected naming the configured ceiling.
func TestMaxAgentReplicasCapHonored(t *testing.T) {
	cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{
		MaxAgentReplicas: 8,
		Agents: map[string]AgentConfig{
			"scanner": {Replicas: 8},
		},
	}}
	if err := cfg.ExpandAgentReplicas(); err != nil {
		t.Fatalf("ExpandAgentReplicas() at the configured cap = %v", err)
	}
	for _, name := range []string{"scanner", "scanner-8"} {
		if _, ok := cfg.Agents[name]; !ok {
			t.Fatalf("missing materialized agent %s", name)
		}
	}

	cfg = &Config{AgentRuntimeConfig: AgentRuntimeConfig{
		MaxAgentReplicas: 8,
		Agents: map[string]AgentConfig{
			"scanner": {Replicas: 9},
		},
	}}
	err := cfg.ExpandAgentReplicas()
	if err == nil || !strings.Contains(err.Error(), "replicas must be between 1 and 8") {
		t.Fatalf("above-cap error = %v, want the configured ceiling named", err)
	}

	// The default cap is unchanged when the knob is unset.
	cfg = &Config{AgentRuntimeConfig: AgentRuntimeConfig{
		Agents: map[string]AgentConfig{"scanner": {Replicas: DefaultMaxAgentReplicas + 1}},
	}}
	err = cfg.ExpandAgentReplicas()
	if err == nil || !strings.Contains(err.Error(), "replicas must be between 1 and 5") {
		t.Fatalf("default-cap error = %v, want the default ceiling named", err)
	}
}

// TestMaxAgentReplicasCapReviewHeads pins that review-head replicas are
// bounded by the configured cap too.
func TestMaxAgentReplicasCapReviewHeads(t *testing.T) {
	cfg := &Config{AgentRuntimeConfig: AgentRuntimeConfig{
		MaxAgentReplicas: 6,
		Agents: map[string]AgentConfig{
			"reviewer": {ReviewHeads: []ReviewHead{{Backend: "codex", Model: "m", Replicas: 6}}},
		},
	}}
	if err := cfg.ExpandAgentReplicas(); err != nil {
		t.Fatalf("review head at the configured cap = %v", err)
	}

	cfg = &Config{AgentRuntimeConfig: AgentRuntimeConfig{
		MaxAgentReplicas: 6,
		Agents: map[string]AgentConfig{
			"reviewer": {ReviewHeads: []ReviewHead{{Backend: "codex", Model: "m", Replicas: 7}}},
		},
	}}
	err := cfg.ExpandAgentReplicas()
	if err == nil || !strings.Contains(err.Error(), "review_heads[0]: replicas must be between 1 and 6") {
		t.Fatalf("above-cap review head error = %v, want the configured ceiling named", err)
	}
}

// TestMaxAgentReplicasCapAutoscaleBands pins that both autoscale bands clamp
// and validate against the configured cap once the config is stamped (a load
// or an ExpandAgentReplicas stamps it), while a hand-built band keeps the
// default cap.
func TestMaxAgentReplicasCapAutoscaleBands(t *testing.T) {
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{MaxAgentReplicas: 8},
	}
	cfg.StampReplicaCaps()

	scanner := ScannerAutoscaleConfig{Enabled: true, Min: 2, Max: 7}
	scanner.replicaCap = cfg.Scanner.Autoscale.replicaCap
	if got := scanner.EffectiveMax(); got != 7 {
		t.Fatalf("scanner EffectiveMax = %d, want 7 (below the configured cap 8)", got)
	}
	if err := scanner.Validate(); err != nil {
		t.Fatalf("scanner Validate at the configured cap = %v", err)
	}
	scanner.Max = 9
	if got := scanner.EffectiveMax(); got != 8 {
		t.Fatalf("scanner EffectiveMax above the cap = %d, want the clamp at 8", got)
	}
	if err := scanner.Validate(); err == nil || !strings.Contains(err.Error(), "exceeds the replica cap 8") {
		t.Fatalf("scanner Validate above the cap = %v, want the configured ceiling named", err)
	}

	reviewer := ReviewerAutoscaleConfig{Enabled: true, Min: 2, Max: 7}
	reviewer.replicaCap = cfg.Review.Reviewers.Autoscale.replicaCap
	if got := reviewer.EffectiveMax(); got != 7 {
		t.Fatalf("reviewer EffectiveMax = %d, want 7 (below the configured cap 8)", got)
	}
	reviewer.FlowAdded = 4
	if got := reviewer.EffectiveMax(); got != 8 {
		t.Fatalf("reviewer EffectiveMax with FlowAdded = %d, want the clamp at 8", got)
	}

	// A hand-built band (no stamp) keeps the default cap.
	bare := ReviewerAutoscaleConfig{Enabled: true, Max: DefaultMaxAgentReplicas + 3}
	if got := bare.EffectiveMax(); got != DefaultMaxAgentReplicas {
		t.Fatalf("hand-built band EffectiveMax = %d, want the default cap %d", got, DefaultMaxAgentReplicas)
	}
}

// TestMaxAgentReplicasCapValidate pins the load-time guard: a negative
// max_agent_replicas is a typo, not a choice, and is refused like the
// autoscale bands' own negative min/max.
func TestMaxAgentReplicasCapValidate(t *testing.T) {
	cfg := &Config{
		AgentRuntimeConfig: AgentRuntimeConfig{
			MaxAgentReplicas: -2,
			Agents:           map[string]AgentConfig{"scanner": {ID: "scanner", Backend: "claude", Enabled: true}},
		},
		Project: ProjectConfig{Org: "hivecommons", PrimaryRepo: "hive"},
	}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "max_agent_replicas must not be negative") {
		t.Fatalf("negative cap Validate = %v, want the refusal", err)
	}
}

// TestMaxAgentReplicasCapRoundTrip pins the YAML surface: the knob decodes
// from the top level, and an unset knob stays unset on a save so existing
// hive.yaml files round-trip byte-identically.
func TestMaxAgentReplicasCapRoundTrip(t *testing.T) {
	var cfg Config
	raw := "max_agent_replicas: 8\nproject:\n  org: o\n"
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cfg.MaxAgentReplicas != 8 {
		t.Fatalf("max_agent_replicas = %d, want 8", cfg.MaxAgentReplicas)
	}
	if got := cfg.MaxAgentReplicasCap(); got != 8 {
		t.Fatalf("cap = %d, want 8", got)
	}
	cfg.applyDefaults()
	if got := cfg.MaxAgentReplicasCap(); got != 8 {
		t.Fatalf("cap after applyDefaults = %d, want 8 (not materialized, just resolved)", got)
	}

	var unset Config
	if err := yaml.Unmarshal([]byte("project:\n  org: o\n"), &unset); err != nil {
		t.Fatalf("parse: %v", err)
	}
	unset.applyDefaults()
	if unset.MaxAgentReplicas != 0 {
		t.Fatalf("unset max_agent_replicas = %d, want 0 (the default resolves, never materializes)", unset.MaxAgentReplicas)
	}
	if got := unset.MaxAgentReplicasCap(); got != DefaultMaxAgentReplicas {
		t.Fatalf("unset cap = %d, want the default %d", got, DefaultMaxAgentReplicas)
	}
	out, err := yaml.Marshal(&unset)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(out), "max_agent_replicas") {
		t.Fatalf("unset knob must not appear in a save, got:\n%s", out)
	}
}
