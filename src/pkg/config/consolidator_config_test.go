package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// The consolidator's inbound recognition (consolidator.stack_prs.enabled)
// defaults on: unset means on, the same idiom shared_ci_rerun uses.
func TestConsolidatorStackPRsEnabledDefaultsOn(t *testing.T) {
	var c Config
	if err := yaml.Unmarshal([]byte("consolidator:\n  stack_prs:\n    enabled: true\n"), &c); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !c.Consolidator.StackPRs.IsEnabled() {
		t.Fatal("explicit true must be on")
	}
	if err := yaml.Unmarshal([]byte("consolidator:\n  stack_prs:\n    enabled: false\n"), &c); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if c.Consolidator.StackPRs.IsEnabled() {
		t.Fatal("explicit false must be off")
	}
	if err := yaml.Unmarshal([]byte("consolidator: {}\n"), &c); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !c.Consolidator.StackPRs.IsEnabled() {
		t.Fatal("absent must mean on")
	}
	if err := yaml.Unmarshal([]byte(""), &c); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !c.ConsolidatorStackPRsEnabled() {
		t.Fatal("an empty config must recognize carried PRs")
	}
	var nilConfig *Config
	if !nilConfig.ConsolidatorStackPRsEnabled() {
		t.Fatal("a nil config must recognize carried PRs")
	}
}
