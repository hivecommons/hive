package config

import (
	"testing"
	"time"
)

func TestWorkflowTasksDefaultsAreOff(t *testing.T) {
	for _, env := range []string{EnvWorkflowTasksEnabled, EnvWorkflowTasksSchedulesEnabled, EnvWorkflowTasksTriggerTokensEnabled,
		EnvWorkflowTasksMaxConcurrentSteps, EnvWorkflowTasksDefaultStepTimeout, EnvWorkflowTasksReportGrace,
		EnvWorkflowTasksRetentionRuns, EnvWorkflowTasksRetentionDays, EnvWorkflowTasksMaxActiveRuns} {
		t.Setenv(env, "")
	}
	var c WorkflowTasksConfig
	if c.IsEnabled() {
		t.Fatal("task workflows must default off")
	}
	if !c.SchedulesOn() || !c.TriggerTokensOn() {
		t.Fatal("schedules and tokens default on once the feature is on")
	}
	if c.EffectiveMaxConcurrentSteps() != DefaultWorkflowTasksMaxConcurrentSteps ||
		c.EffectiveDefaultStepTimeout() != DefaultWorkflowTasksStepTimeout ||
		c.EffectiveReportGrace() != DefaultWorkflowTasksReportGrace ||
		c.EffectiveRetentionRuns() != DefaultWorkflowTasksRetentionRuns ||
		c.EffectiveRetentionDays() != DefaultWorkflowTasksRetentionDays ||
		c.EffectiveMaxActiveRuns() != DefaultWorkflowTasksMaxActiveRuns {
		t.Fatal("defaults wrong")
	}
}

func TestWorkflowTasksConfigAndEnv(t *testing.T) {
	on, off := true, false
	c := WorkflowTasksConfig{Enabled: &on, SchedulesEnabled: &off, MaxConcurrentSteps: 1000, DefaultStepTimeout: "5m", ReportGrace: "bogus", RetentionRuns: 7, RetentionDays: -1}
	t.Setenv(EnvWorkflowTasksEnabled, "")
	if !c.IsEnabled() || c.SchedulesOn() {
		t.Fatal("config values ignored")
	}
	if c.EffectiveMaxConcurrentSteps() != MaxWorkflowTasksMaxConcurrentSteps {
		t.Fatal("cap not applied")
	}
	if c.EffectiveDefaultStepTimeout() != 5*time.Minute || c.EffectiveReportGrace() != DefaultWorkflowTasksReportGrace {
		t.Fatal("durations wrong")
	}
	if c.EffectiveRetentionRuns() != 7 || c.EffectiveRetentionDays() != DefaultWorkflowTasksRetentionDays {
		t.Fatal("retention wrong")
	}
	t.Setenv(EnvWorkflowTasksEnabled, "false")
	t.Setenv(EnvWorkflowTasksSchedulesEnabled, "true")
	t.Setenv(EnvWorkflowTasksTriggerTokensEnabled, "off")
	t.Setenv(EnvWorkflowTasksMaxConcurrentSteps, "2")
	t.Setenv(EnvWorkflowTasksReportGrace, "45s")
	if c.IsEnabled() || !c.SchedulesOn() || c.TriggerTokensOn() {
		t.Fatal("env must win over config")
	}
	if c.EffectiveMaxConcurrentSteps() != 2 || c.EffectiveReportGrace() != 45*time.Second {
		t.Fatal("env numbers ignored")
	}
}

func TestWorkflowTasksMaxActiveRuns(t *testing.T) {
	t.Setenv(EnvWorkflowTasksMaxActiveRuns, "")
	if got := (WorkflowTasksConfig{MaxActiveRuns: 3}).EffectiveMaxActiveRuns(); got != 3 {
		t.Fatalf("configured cap = %d, want 3", got)
	}
	if got := (WorkflowTasksConfig{MaxActiveRuns: 100000}).EffectiveMaxActiveRuns(); got != MaxWorkflowTasksMaxActiveRuns {
		t.Fatalf("cap above ceiling = %d, want %d", got, MaxWorkflowTasksMaxActiveRuns)
	}
	t.Setenv(EnvWorkflowTasksMaxActiveRuns, "2")
	if got := (WorkflowTasksConfig{MaxActiveRuns: 3}).EffectiveMaxActiveRuns(); got != 2 {
		t.Fatalf("env must win: %d", got)
	}
}
