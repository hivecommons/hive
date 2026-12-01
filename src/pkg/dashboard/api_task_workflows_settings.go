package dashboard

import (
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Settings → Workflows → Task workflows (hivecommons/hive#20642, phase d).
// GET answers the saved workflow.tasks block, the effective values (after
// env overrides and bounds), which keys an env var currently overrides, and
// whether the runner is running. PUT (owner, audited) saves the block. It
// works while the feature is off: it is how an owner turns it on. Turning
// workflow.tasks.enabled on or off takes a restart; the other knobs apply
// at the runner's next tick.

// taskWorkflowSettingsEnv maps each knob to its env override.
var taskWorkflowSettingsEnv = map[string]string{
	"enabled":                config.EnvWorkflowTasksEnabled,
	"max_concurrent_steps":   config.EnvWorkflowTasksMaxConcurrentSteps,
	"default_step_timeout":   config.EnvWorkflowTasksDefaultStepTimeout,
	"report_grace":           config.EnvWorkflowTasksReportGrace,
	"schedules_enabled":      config.EnvWorkflowTasksSchedulesEnabled,
	"retention_runs":         config.EnvWorkflowTasksRetentionRuns,
	"retention_days":         config.EnvWorkflowTasksRetentionDays,
	"trigger_tokens_enabled": config.EnvWorkflowTasksTriggerTokensEnabled,
}

type taskWorkflowEffective struct {
	Enabled              bool   `json:"enabled"`
	MaxConcurrentSteps   int    `json:"max_concurrent_steps"`
	DefaultStepTimeout   string `json:"default_step_timeout"`
	ReportGrace          string `json:"report_grace"`
	SchedulesEnabled     bool   `json:"schedules_enabled"`
	RetentionRuns        int    `json:"retention_runs"`
	RetentionDays        int    `json:"retention_days"`
	TriggerTokensEnabled bool   `json:"trigger_tokens_enabled"`
}

func taskWorkflowEffectiveOf(c config.WorkflowTasksConfig) taskWorkflowEffective {
	return taskWorkflowEffective{
		Enabled:              c.IsEnabled(),
		MaxConcurrentSteps:   c.EffectiveMaxConcurrentSteps(),
		DefaultStepTimeout:   c.EffectiveDefaultStepTimeout().String(),
		ReportGrace:          c.EffectiveReportGrace().String(),
		SchedulesEnabled:     c.SchedulesOn(),
		RetentionRuns:        c.EffectiveRetentionRuns(),
		RetentionDays:        c.EffectiveRetentionDays(),
		TriggerTokensEnabled: c.TriggerTokensOn(),
	}
}

func taskWorkflowEnvOverrides() map[string]string {
	out := map[string]string{}
	for key, env := range taskWorkflowSettingsEnv {
		if strings.TrimSpace(os.Getenv(env)) != "" {
			out[key] = env
		}
	}
	return out
}

func (s *Server) taskWorkflowSettingsResponse() map[string]any {
	saved := s.deps.Config.Workflow.Tasks
	_, running := s.taskWorkflows()
	eff := taskWorkflowEffectiveOf(saved)
	return map[string]any{
		"saved":            saved,
		"effective":        eff,
		"env_overrides":    taskWorkflowEnvOverrides(),
		"running":          running,
		"restart_required": eff.Enabled != running,
	}
}

func (s *Server) handleTaskWorkflowSettingsGet(w http.ResponseWriter, r *http.Request) {
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, s.taskWorkflowSettingsResponse())
}

func (s *Server) handleTaskWorkflowSettingsPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body config.WorkflowTasksConfig
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if msg := validateTaskWorkflowSettings(body); msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	prev := s.deps.Config.Workflow.Tasks
	s.deps.Config.Workflow.Tasks = body
	if code, err := s.saveConfigStrict(); err != nil {
		s.deps.Config.Workflow.Tasks = prev
		jsonError(w, "save config: "+err.Error(), code)
		return
	}
	eff := taskWorkflowEffectiveOf(body)
	s.auditFromRequest(r, "task_workflow_settings_saved", auditDetail(
		"enabled", taskBoolStr(eff.Enabled), "max_concurrent_steps", itoaDashboard(eff.MaxConcurrentSteps),
		"default_step_timeout", eff.DefaultStepTimeout, "report_grace", eff.ReportGrace,
		"schedules_enabled", taskBoolStr(eff.SchedulesEnabled), "retention_runs", itoaDashboard(eff.RetentionRuns),
		"retention_days", itoaDashboard(eff.RetentionDays), "trigger_tokens_enabled", taskBoolStr(eff.TriggerTokensEnabled)), "")
	jsonResponse(w, s.taskWorkflowSettingsResponse())
}

func taskBoolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// validateTaskWorkflowSettings refuses values the effective accessors would
// silently replace, so the owner sees the mistake instead of a default.
func validateTaskWorkflowSettings(c config.WorkflowTasksConfig) string {
	switch {
	case c.MaxConcurrentSteps < 0 || c.MaxConcurrentSteps > config.MaxWorkflowTasksMaxConcurrentSteps:
		return "max_concurrent_steps must be between 1 and 64 (0 for the default)"
	case c.RetentionRuns < 0 || c.RetentionRuns > config.MaxWorkflowTasksRetentionRuns:
		return "retention_runs must be between 1 and 1000 (0 for the default)"
	case c.RetentionDays < 0 || c.RetentionDays > config.MaxWorkflowTasksRetentionDays:
		return "retention_days must be between 1 and 365 (0 for the default)"
	}
	for _, f := range [][2]string{{"default_step_timeout", c.DefaultStepTimeout}, {"report_grace", c.ReportGrace}} {
		name, v := f[0], f[1]
		if strings.TrimSpace(v) == "" {
			continue
		}
		if d, err := time.ParseDuration(strings.TrimSpace(v)); err != nil || d <= 0 {
			return name + " must be a positive duration such as 30s or 60m"
		}
	}
	return ""
}
