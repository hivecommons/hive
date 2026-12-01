package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// WorkflowTasksConfig is the `workflow.tasks:` block: executable task
// workflows (hivecommons/hive#20642, src/docs/design/task-workflows.md).
// Every field is optional; the zero value is today's behaviour (the feature
// off). Each field has an environment override, which wins when it holds a
// recognised value.
//
//	workflow:
//	  tasks:
//	    enabled: false               # HIVE_WORKFLOW_TASKS_ENABLED
//	    max_concurrent_steps: 4      # hive-wide cap on running steps
//	    default_step_timeout: 60m    # a step's timeout when it sets none
//	    report_grace: 30s            # wait after a turn ends for its report
//	    schedules_enabled: true      # cron schedules in specs fire
//	    retention_runs: 50           # finished runs kept per workflow
//	    retention_days: 30           # finished runs older than this are pruned
//	    trigger_tokens_enabled: true # run-trigger tokens are accepted
//	    max_active_runs: 8           # hive-wide cap on active runs
//	    notify:
//	      enabled: false             # HIVE_WORKFLOW_TASKS_NOTIFY_ENABLED
//	      allowed_private_hosts: []  # notify targets allowed on private addresses
type WorkflowTasksConfig struct {
	Enabled              *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	MaxConcurrentSteps   int    `yaml:"max_concurrent_steps,omitempty" json:"max_concurrent_steps,omitempty"`
	DefaultStepTimeout   string `yaml:"default_step_timeout,omitempty" json:"default_step_timeout,omitempty"`
	ReportGrace          string `yaml:"report_grace,omitempty" json:"report_grace,omitempty"`
	SchedulesEnabled     *bool  `yaml:"schedules_enabled,omitempty" json:"schedules_enabled,omitempty"`
	RetentionRuns        int    `yaml:"retention_runs,omitempty" json:"retention_runs,omitempty"`
	RetentionDays        int    `yaml:"retention_days,omitempty" json:"retention_days,omitempty"`
	TriggerTokensEnabled *bool  `yaml:"trigger_tokens_enabled,omitempty" json:"trigger_tokens_enabled,omitempty"`
	MaxActiveRuns        int    `yaml:"max_active_runs,omitempty" json:"max_active_runs,omitempty"`
	// Notify is the hive-wide switch for outbound run and step
	// notifications (hivecommons/hive#20647). A workflow sends only when
	// this is on and its spec.notify.url is set.
	Notify WorkflowTasksNotifyConfig `yaml:"notify,omitempty" json:"notify,omitzero"`
}

// WorkflowTasksNotifyConfig is `workflow.tasks.notify:`.
type WorkflowTasksNotifyConfig struct {
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// AllowedPrivateHosts lists host names (or IP literals) a notification
	// may reach although they resolve to private or internal addresses.
	// Link-local and cloud metadata addresses stay refused.
	AllowedPrivateHosts []string `yaml:"allowed_private_hosts,omitempty" json:"allowed_private_hosts,omitempty"`
}

// Environment overrides for workflow.tasks.
const (
	EnvWorkflowTasksEnabled              = "HIVE_WORKFLOW_TASKS_ENABLED"
	EnvWorkflowTasksMaxConcurrentSteps   = "HIVE_WORKFLOW_TASKS_MAX_CONCURRENT_STEPS"
	EnvWorkflowTasksDefaultStepTimeout   = "HIVE_WORKFLOW_TASKS_DEFAULT_STEP_TIMEOUT"
	EnvWorkflowTasksReportGrace          = "HIVE_WORKFLOW_TASKS_REPORT_GRACE"
	EnvWorkflowTasksSchedulesEnabled     = "HIVE_WORKFLOW_TASKS_SCHEDULES_ENABLED"
	EnvWorkflowTasksRetentionRuns        = "HIVE_WORKFLOW_TASKS_RETENTION_RUNS"
	EnvWorkflowTasksRetentionDays        = "HIVE_WORKFLOW_TASKS_RETENTION_DAYS"
	EnvWorkflowTasksTriggerTokensEnabled = "HIVE_WORKFLOW_TASKS_TRIGGER_TOKENS_ENABLED" // #nosec G101 -- the name of an on/off switch, not a credential
	EnvWorkflowTasksMaxActiveRuns        = "HIVE_WORKFLOW_TASKS_MAX_ACTIVE_RUNS"
	EnvWorkflowTasksNotifyEnabled        = "HIVE_WORKFLOW_TASKS_NOTIFY_ENABLED"
)

// Defaults and bounds for workflow.tasks.
const (
	DefaultWorkflowTasksMaxConcurrentSteps = 4
	MaxWorkflowTasksMaxConcurrentSteps     = 64
	DefaultWorkflowTasksStepTimeout        = 60 * time.Minute
	MaxWorkflowTasksStepTimeout            = 24 * time.Hour
	DefaultWorkflowTasksReportGrace        = 30 * time.Second
	MaxWorkflowTasksReportGrace            = 10 * time.Minute
	DefaultWorkflowTasksRetentionRuns      = 50
	MaxWorkflowTasksRetentionRuns          = 1000
	DefaultWorkflowTasksRetentionDays      = 30
	MaxWorkflowTasksRetentionDays          = 365
	DefaultWorkflowTasksMaxActiveRuns      = 8
	MaxWorkflowTasksMaxActiveRuns          = 256
)

// IsEnabled reports whether task workflows are on (default false).
func (c WorkflowTasksConfig) IsEnabled() bool {
	if v, ok := parseBoolEnv(EnvWorkflowTasksEnabled); ok {
		return v
	}
	return c.Enabled != nil && *c.Enabled
}

// SchedulesOn reports whether spec schedules fire (default true).
func (c WorkflowTasksConfig) SchedulesOn() bool {
	if v, ok := parseBoolEnv(EnvWorkflowTasksSchedulesEnabled); ok {
		return v
	}
	return c.SchedulesEnabled == nil || *c.SchedulesEnabled
}

// TriggerTokensOn reports whether run-trigger tokens are accepted (default
// true once the feature is on).
func (c WorkflowTasksConfig) TriggerTokensOn() bool {
	if v, ok := parseBoolEnv(EnvWorkflowTasksTriggerTokensEnabled); ok {
		return v
	}
	return c.TriggerTokensEnabled == nil || *c.TriggerTokensEnabled
}

// NotifyOn reports whether outbound notifications may be sent (default
// false).
func (c WorkflowTasksConfig) NotifyOn() bool {
	if v, ok := parseBoolEnv(EnvWorkflowTasksNotifyEnabled); ok {
		return v
	}
	return c.Notify.Enabled != nil && *c.Notify.Enabled
}

// NotifyAllowedPrivateHosts is the trimmed, non-empty allowlist.
func (c WorkflowTasksConfig) NotifyAllowedPrivateHosts() []string {
	var out []string
	for _, h := range c.Notify.AllowedPrivateHosts {
		if h = strings.TrimSpace(h); h != "" {
			out = append(out, h)
		}
	}
	return out
}

// EffectiveMaxConcurrentSteps is the hive-wide cap on running steps.
func (c WorkflowTasksConfig) EffectiveMaxConcurrentSteps() int {
	return boundedInt(envIntOr(EnvWorkflowTasksMaxConcurrentSteps, c.MaxConcurrentSteps), DefaultWorkflowTasksMaxConcurrentSteps, MaxWorkflowTasksMaxConcurrentSteps)
}

// EffectiveDefaultStepTimeout is the timeout of a step that sets none.
func (c WorkflowTasksConfig) EffectiveDefaultStepTimeout() time.Duration {
	return durationOr(envStringOr(EnvWorkflowTasksDefaultStepTimeout, c.DefaultStepTimeout), DefaultWorkflowTasksStepTimeout, MaxWorkflowTasksStepTimeout)
}

// EffectiveReportGrace is how long after a turn ends the runner waits for
// its report before failing the attempt.
func (c WorkflowTasksConfig) EffectiveReportGrace() time.Duration {
	return durationOr(envStringOr(EnvWorkflowTasksReportGrace, c.ReportGrace), DefaultWorkflowTasksReportGrace, MaxWorkflowTasksReportGrace)
}

// EffectiveRetentionRuns is how many finished runs are kept per workflow.
func (c WorkflowTasksConfig) EffectiveRetentionRuns() int {
	return boundedInt(envIntOr(EnvWorkflowTasksRetentionRuns, c.RetentionRuns), DefaultWorkflowTasksRetentionRuns, MaxWorkflowTasksRetentionRuns)
}

// EffectiveRetentionDays is the age after which finished runs are pruned.
func (c WorkflowTasksConfig) EffectiveRetentionDays() int {
	return boundedInt(envIntOr(EnvWorkflowTasksRetentionDays, c.RetentionDays), DefaultWorkflowTasksRetentionDays, MaxWorkflowTasksRetentionDays)
}

// EffectiveMaxActiveRuns is the hive-wide cap on active runs. A workflow
// never has more than one active run whatever this is.
func (c WorkflowTasksConfig) EffectiveMaxActiveRuns() int {
	return boundedInt(envIntOr(EnvWorkflowTasksMaxActiveRuns, c.MaxActiveRuns), DefaultWorkflowTasksMaxActiveRuns, MaxWorkflowTasksMaxActiveRuns)
}

// envIntOr returns the env var as an int when it parses, else fallback.
func envIntOr(name string, fallback int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil {
		return v
	}
	return fallback
}

// envStringOr returns the trimmed env var when set, else fallback.
func envStringOr(name, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		return v
	}
	return fallback
}

// boundedInt is v when 1 <= v <= ceiling, def when v is unset or invalid,
// and ceiling when v is above it.
func boundedInt(v, def, ceiling int) int {
	switch {
	case v <= 0:
		return def
	case v > ceiling:
		return ceiling
	}
	return v
}

// durationOr parses s as a positive Go duration capped at ceiling, def when
// unset or invalid.
func durationOr(s string, def, ceiling time.Duration) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(s))
	switch {
	case err != nil || d <= 0:
		return def
	case d > ceiling:
		return ceiling
	}
	return d
}
