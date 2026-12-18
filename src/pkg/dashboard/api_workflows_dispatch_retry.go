package dashboard

import (
	"fmt"
	"net/http"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// How often a workflow hand-off that was not started is made again
// (hivecommons/hive#20877): workflow.dispatch.handoff_retry, edited next to
// the workflow dispatch profiles on Settings → Repos. GET /api/workflows
// carries it as `handoff_retry`; PUT /api/workflows/dispatch/retry saves it.

// WorkflowHandoffRetryStatus is workflow.dispatch.handoff_retry as
// configured (zero means the default) and in effect, in seconds.
type WorkflowHandoffRetryStatus struct {
	config.WorkflowHandoffRetryConfig
	Effective WorkflowHandoffRetryEffective `json:"effective"`
	Defaults  WorkflowHandoffRetryEffective `json:"defaults"`
	// Limits are the largest values the fields accept.
	Limits WorkflowHandoffRetryEffective `json:"limits"`
}

// WorkflowHandoffRetryEffective is one set of retry values, durations in
// seconds.
type WorkflowHandoffRetryEffective struct {
	MaxAttempts  int `json:"max_attempts"`
	CooldownS    int `json:"cooldown_s"`
	MaxCooldownS int `json:"max_cooldown_s"`
}

func handoffRetrySeconds(d time.Duration) int { return int(d / time.Second) }

// workflowHandoffRetryStatusFor reads the live config (nil reads the
// defaults).
func workflowHandoffRetryStatusFor(cfg *config.Config) WorkflowHandoffRetryStatus {
	r := cfg.WorkflowHandoffRetry()
	return WorkflowHandoffRetryStatus{
		WorkflowHandoffRetryConfig: r,
		Effective:                  WorkflowHandoffRetryEffective{MaxAttempts: r.EffectiveMaxAttempts(), CooldownS: handoffRetrySeconds(r.EffectiveCooldown()), MaxCooldownS: handoffRetrySeconds(r.EffectiveMaxCooldown())},
		Defaults: WorkflowHandoffRetryEffective{MaxAttempts: config.DefaultWorkflowHandoffMaxAttempts,
			CooldownS: handoffRetrySeconds(config.DefaultWorkflowHandoffCooldown), MaxCooldownS: handoffRetrySeconds(config.DefaultWorkflowHandoffMaxCooldown)},
		Limits: WorkflowHandoffRetryEffective{MaxAttempts: config.MaxWorkflowHandoffMaxAttempts,
			CooldownS: handoffRetrySeconds(config.MaxWorkflowHandoffCooldown), MaxCooldownS: handoffRetrySeconds(config.MaxWorkflowHandoffCooldown)},
	}
}

// handleWorkflowHandoffRetryPut saves workflow.dispatch.handoff_retry. Body
// {max_attempts, cooldown_s, max_cooldown_s}; a zero (or missing) field
// means the default. Owner only, audited as workflow_handoff_retry; the next
// scheduler pass reads the live config, so no restart is needed.
func (s *Server) handleWorkflowHandoffRetryPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body config.WorkflowHandoffRetryConfig
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	previous := cfg.WorkflowHandoffRetry()
	changed, err := cfg.SetWorkflowHandoffRetry(body)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if changed {
		if err := s.saveConfig(); err != nil {
			_, _ = cfg.SetWorkflowHandoffRetry(previous)
			jsonError(w, "save config: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.auditFromRequest(r, "workflow_handoff_retry",
			fmt.Sprintf("max_attempts=%d cooldown_s=%d max_cooldown_s=%d", body.MaxAttempts, body.CooldownS, body.MaxCooldownS), "")
	}
	jsonResponse(w, map[string]interface{}{
		"changed":       changed,
		"handoff_retry": workflowHandoffRetryStatusFor(cfg),
		"dispatch":      s.workflowDispatchStatuses(),
	})
}
