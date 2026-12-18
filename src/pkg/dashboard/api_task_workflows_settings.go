package dashboard

import (
	"fmt"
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
	"max_active_runs":        config.EnvWorkflowTasksMaxActiveRuns,
	"default_step_timeout":   config.EnvWorkflowTasksDefaultStepTimeout,
	"report_grace":           config.EnvWorkflowTasksReportGrace,
	"schedules_enabled":      config.EnvWorkflowTasksSchedulesEnabled,
	"retention_runs":         config.EnvWorkflowTasksRetentionRuns,
	"retention_days":         config.EnvWorkflowTasksRetentionDays,
	"trigger_tokens_enabled": config.EnvWorkflowTasksTriggerTokensEnabled,
	"notify.enabled":         config.EnvWorkflowTasksNotifyEnabled,
}

// Bounds on workflow.tasks.notify.allowed_private_hosts.
const (
	maxTaskNotifyAllowedHosts = 32
	maxTaskNotifyHostLen      = 253
)

type taskWorkflowEffective struct {
	Enabled              bool   `json:"enabled"`
	MaxConcurrentSteps   int    `json:"max_concurrent_steps"`
	MaxActiveRuns        int    `json:"max_active_runs"`
	DefaultStepTimeout   string `json:"default_step_timeout"`
	ReportGrace          string `json:"report_grace"`
	SchedulesEnabled     bool   `json:"schedules_enabled"`
	RetentionRuns        int    `json:"retention_runs"`
	RetentionDays        int    `json:"retention_days"`
	TriggerTokensEnabled bool   `json:"trigger_tokens_enabled"`
	NotifyEnabled        bool   `json:"notify_enabled"`
}

func taskWorkflowEffectiveOf(c config.WorkflowTasksConfig) taskWorkflowEffective {
	return taskWorkflowEffective{
		Enabled:              c.IsEnabled(),
		MaxConcurrentSteps:   c.EffectiveMaxConcurrentSteps(),
		MaxActiveRuns:        c.EffectiveMaxActiveRuns(),
		DefaultStepTimeout:   c.EffectiveDefaultStepTimeout().String(),
		ReportGrace:          c.EffectiveReportGrace().String(),
		SchedulesEnabled:     c.SchedulesOn(),
		RetentionRuns:        c.EffectiveRetentionRuns(),
		RetentionDays:        c.EffectiveRetentionDays(),
		TriggerTokensEnabled: c.TriggerTokensOn(),
		NotifyEnabled:        c.NotifyOn(),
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
		"enabled", taskBoolStr(eff.Enabled), "max_concurrent_steps", itoaDashboard(eff.MaxConcurrentSteps), "max_active_runs", itoaDashboard(eff.MaxActiveRuns),
		"default_step_timeout", eff.DefaultStepTimeout, "report_grace", eff.ReportGrace,
		"schedules_enabled", taskBoolStr(eff.SchedulesEnabled), "retention_runs", itoaDashboard(eff.RetentionRuns),
		"retention_days", itoaDashboard(eff.RetentionDays), "trigger_tokens_enabled", taskBoolStr(eff.TriggerTokensEnabled),
		"notify_enabled", taskBoolStr(eff.NotifyEnabled), "notify_allowed_private_hosts", itoaDashboard(len(body.NotifyAllowedPrivateHosts()))), "")
	jsonResponse(w, s.taskWorkflowSettingsResponse())
}

func taskBoolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// validateTaskWorkflowSettings refuses values the effective accessors would
// silently replace or clamp, so the owner sees the mistake instead of a
// different value taking effect.
func validateTaskWorkflowSettings(c config.WorkflowTasksConfig) string {
	for _, n := range []struct {
		key     string
		v, ceil int
	}{
		{"max_concurrent_steps", c.MaxConcurrentSteps, config.MaxWorkflowTasksMaxConcurrentSteps},
		{"max_active_runs", c.MaxActiveRuns, config.MaxWorkflowTasksMaxActiveRuns},
		{"retention_runs", c.RetentionRuns, config.MaxWorkflowTasksRetentionRuns},
		{"retention_days", c.RetentionDays, config.MaxWorkflowTasksRetentionDays},
	} {
		if n.v < 0 || n.v > n.ceil {
			return fmt.Sprintf("%s must be between 1 and %d (0 for the default)", n.key, n.ceil)
		}
	}
	if len(c.Notify.AllowedPrivateHosts) > maxTaskNotifyAllowedHosts {
		return "notify.allowed_private_hosts takes at most 32 hosts"
	}
	for _, h := range c.Notify.AllowedPrivateHosts {
		h = strings.TrimSpace(h)
		if h == "" || len(h) > maxTaskNotifyHostLen || strings.ContainsAny(h, " /@?#") {
			return "notify.allowed_private_hosts entries must be host names or IP addresses, not URLs"
		}
	}
	for _, f := range []struct {
		key  string
		v    string
		ceil time.Duration
	}{
		{"default_step_timeout", c.DefaultStepTimeout, config.MaxWorkflowTasksStepTimeout},
		{"report_grace", c.ReportGrace, config.MaxWorkflowTasksReportGrace},
	} {
		v := strings.TrimSpace(f.v)
		if v == "" {
			continue
		}
		if d, err := time.ParseDuration(v); err != nil || d <= 0 || d > f.ceil {
			return fmt.Sprintf("%s must be a positive duration such as 30s or 60m, at most %s", f.key, f.ceil)
		}
	}
	return ""
}
