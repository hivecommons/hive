package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// workflow.dispatch.handoff_retry (hivecommons/hive#20877): zero takes the
// default, values are bounded, the setter validates and copies on write.
func TestWorkflowHandoffRetryConfig(t *testing.T) {
	var zero WorkflowHandoffRetryConfig
	if zero.EffectiveMaxAttempts() != DefaultWorkflowHandoffMaxAttempts || zero.EffectiveCooldown() != DefaultWorkflowHandoffCooldown || zero.EffectiveMaxCooldown() != DefaultWorkflowHandoffMaxCooldown {
		t.Fatalf("defaults = %d %s %s", zero.EffectiveMaxAttempts(), zero.EffectiveCooldown(), zero.EffectiveMaxCooldown())
	}
	big := WorkflowHandoffRetryConfig{MaxAttempts: 99, CooldownS: 1 << 30, MaxCooldownS: 60}
	if big.EffectiveMaxAttempts() != MaxWorkflowHandoffMaxAttempts || big.EffectiveCooldown() != MaxWorkflowHandoffCooldown || big.EffectiveMaxCooldown() != MaxWorkflowHandoffCooldown {
		t.Fatalf("bounded = %d %s %s", big.EffectiveMaxAttempts(), big.EffectiveCooldown(), big.EffectiveMaxCooldown())
	}
	set := WorkflowHandoffRetryConfig{MaxAttempts: 5, CooldownS: 600, MaxCooldownS: 3600}
	if set.EffectiveMaxAttempts() != 5 || set.EffectiveCooldown() != 10*time.Minute || set.EffectiveMaxCooldown() != time.Hour {
		t.Fatalf("set = %d %s %s", set.EffectiveMaxAttempts(), set.EffectiveCooldown(), set.EffectiveMaxCooldown())
	}
	for _, bad := range []WorkflowHandoffRetryConfig{{MaxAttempts: -1}, {MaxAttempts: MaxWorkflowHandoffMaxAttempts + 1}, {CooldownS: -5}, {MaxCooldownS: int(MaxWorkflowHandoffCooldown/time.Second) + 1}} {
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "workflow.dispatch.handoff_retry.") {
			t.Errorf("Validate(%+v) = %v", bad, err)
		}
	}

	cfg := &Config{}
	if got := cfg.WorkflowHandoffRetry(); got != (WorkflowHandoffRetryConfig{}) {
		t.Fatalf("unset = %+v", got)
	}
	if changed, err := cfg.SetWorkflowHandoffRetry(WorkflowHandoffRetryConfig{MaxAttempts: 11}); err == nil || changed {
		t.Fatalf("out of bounds accepted: %v %v", changed, err)
	}
	if changed, err := cfg.SetWorkflowHandoffRetry(set); err != nil || !changed || cfg.WorkflowHandoffRetry() != set {
		t.Fatalf("set = %v %v %+v", changed, err, cfg.WorkflowHandoffRetry())
	}
	held := cfg.Workflow.Dispatch.HandoffRetry
	if changed, _ := cfg.SetWorkflowHandoffRetry(set); changed {
		t.Fatal("the same values changed something")
	}
	if changed, _ := cfg.SetWorkflowHandoffRetry(WorkflowHandoffRetryConfig{MaxAttempts: 4}); !changed || held.MaxAttempts != 5 {
		t.Fatalf("not copied on write: %+v", held)
	}
	b, err := yaml.Marshal(cfg.Workflow.Dispatch)
	if err != nil || !strings.Contains(string(b), "handoff_retry:\n    max_attempts: 4\n") {
		t.Fatalf("yaml = %s %v", b, err)
	}
	if changed, _ := cfg.SetWorkflowHandoffRetry(WorkflowHandoffRetryConfig{}); !changed || cfg.Workflow.Dispatch.HandoffRetry != nil {
		t.Fatalf("all-zero did not clear the block: %+v", cfg.Workflow.Dispatch.HandoffRetry)
	}
	var nilCfg *Config
	if nilCfg.WorkflowHandoffRetry() != (WorkflowHandoffRetryConfig{}) {
		t.Fatal("nil config has a retry block")
	}
	if _, err := nilCfg.SetWorkflowHandoffRetry(set); err == nil {
		t.Fatal("nil config accepted a retry block")
	}
}
