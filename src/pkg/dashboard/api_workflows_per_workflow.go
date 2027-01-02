package dashboard

import (
	"sort"
	"strings"
)

// WorkflowSettingsStatus is the settings one workflow runs with
// (hivecommons/hive#28680): label_gc, sticky_label_removal,
// follow_up_actions and handoff_retry in effect for it, and which of them
// its workflow.per_workflow entry sets (the others take the hive's value).
// GET /api/workflows carries one per bound workflow and per
// workflow.per_workflow entry, as `per_workflow`.
type WorkflowSettingsStatus struct {
	Workflow           string                        `json:"workflow"`
	LabelGC            bool                          `json:"label_gc"`
	StickyLabelRemoval bool                          `json:"sticky_label_removal"`
	FollowUpActions    bool                          `json:"follow_up_actions"`
	HandoffRetry       WorkflowHandoffRetryEffective `json:"handoff_retry"`
	// Overrides names the settings the workflow sets for itself.
	Overrides []string `json:"overrides"`
}

// workflowPerWorkflowStatuses lists WorkflowSettingsStatus by workflow name.
func (s *Server) workflowPerWorkflowStatuses() []WorkflowSettingsStatus {
	out := []WorkflowSettingsStatus{}
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return out
	}
	cfg := s.deps.Config
	names := map[string]bool{}
	for _, b := range s.workflowBindings() {
		if n := strings.TrimSpace(b.Name); n != "" {
			names[n] = true
		}
	}
	for n := range cfg.Workflow.PerWorkflow {
		names[n] = true
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, n := range sorted {
		r := cfg.WorkflowHandoffRetryFor(n)
		st := WorkflowSettingsStatus{
			Workflow:           n,
			LabelGC:            cfg.Workflow.LabelGCEnabledFor(n),
			StickyLabelRemoval: cfg.Workflow.StickyLabelRemovalEnabledFor(n),
			FollowUpActions:    cfg.Workflow.FollowUpActionsEnabledFor(n),
			HandoffRetry:       WorkflowHandoffRetryEffective{MaxAttempts: r.EffectiveMaxAttempts(), CooldownS: handoffRetrySeconds(r.EffectiveCooldown()), MaxCooldownS: handoffRetrySeconds(r.EffectiveMaxCooldown())},
			Overrides:          []string{},
		}
		o := cfg.Workflow.PerWorkflow[n]
		if o.LabelGC != nil {
			st.Overrides = append(st.Overrides, "label_gc")
		}
		if o.StickyLabelRemoval != nil {
			st.Overrides = append(st.Overrides, "sticky_label_removal")
		}
		if o.FollowUpActions != nil {
			st.Overrides = append(st.Overrides, "follow_up_actions")
		}
		if o.HandoffRetry != nil {
			st.Overrides = append(st.Overrides, "handoff_retry")
		}
		out = append(out, st)
	}
	return out
}
