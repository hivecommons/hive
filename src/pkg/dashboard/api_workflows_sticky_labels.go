package dashboard

import (
	"net/http"
)

// handleWorkflowStickyLabelRemovalPut saves workflow.sticky_label_removal
// (hivecommons/hive#20979): whether a whose-turn label a person removes stays
// off until the item's state changes or a new commit lands, whichever comes
// first (a boolean with no mode). Body
// {"enabled": true|false}. Owner only, audited as
// workflow_sticky_label_removal; the stage engine reads the live config on
// every pass, so no restart is needed.
func (s *Server) handleWorkflowStickyLabelRemovalPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.Enabled == nil {
		jsonError(w, "body must be {\"enabled\": true|false}", http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	previous := cfg.Workflow.StickyLabelRemoval
	changed := cfg.Workflow.StickyLabelRemovalEnabled() != *body.Enabled
	if changed {
		enabled := *body.Enabled
		cfg.Workflow.StickyLabelRemoval = &enabled
		if err := s.saveConfig(); err != nil {
			cfg.Workflow.StickyLabelRemoval = previous
			jsonError(w, "save config: "+err.Error(), http.StatusInternalServerError)
			return
		}
		detail := "off"
		if enabled {
			detail = "on"
		}
		s.auditFromRequest(r, "workflow_sticky_label_removal", detail, "")
	}
	jsonResponse(w, map[string]interface{}{
		"changed":              changed,
		"sticky_label_removal": cfg.Workflow.StickyLabelRemovalEnabled(),
	})
}
