package dashboard

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/agentaudit"
)

// Model Filter re-check on a connected relay (hivecommons/hive#24191).
//
// The Model Filter used to run once, at connect. A relay that connected on an
// accepted model and then changed model on the same connection (an
// AGENT_MODEL_ROTATION entry, a /model inside the CLI) was handed work on a
// model the hive does not accept. Every ready and standby_declare that names
// a model now goes through the same check as auth, contributor exception
// (#24114) included:
//
//   - a refused model sets a hold: no work of any kind is handed out while it
//     is set, and each ready is answered task_unavailable with reason
//     model_not_accepted, the models the hive accepts and a plain-language
//     message. The socket stays open, so a relay can move to another model
//     instead of reconnecting into a refusal loop (#24183);
//   - a later report the hive accepts clears the hold, without reconnecting;
//   - a frame that names no model keeps the hold, but the held model is
//     checked again, so a filter the owner has since widened or turned off
//     lets the relay back in;
//   - an effort sent on the same frame is checked against the effort floor
//     the same way;
//   - a frame that names no model on a connection with no hold checks the
//     model and effort the connection has on record, so a filter tightened
//     while the relay is connected holds it too (#24278).
//
// With Reject Unknown Models off the filter accepts every model, so nothing
// changes.

// taskUnavailableModelNotAccepted answers a ready from a relay whose reported
// model the hive does not accept.
const taskUnavailableModelNotAccepted = "model_not_accepted"

// taskUnavailableEffortBelowFloor answers a ready whose reported reasoning
// effort is below the hive's floor.
const taskUnavailableEffortBelowFloor = "effort_below_floor"

// modelHold records why a connected relay is withheld work.
type modelHold struct {
	Model  string
	Effort string
	Reason string
	Floor  string
}

// modelHeldLocked reports whether c may not be handed work because of its
// model: still pending one (#24113) or held on a refused one (#24191). The
// caller holds c.mu.
func (c *ContributorConnection) modelHeldLocked() bool {
	return c.modelPendingLocked() || c.modelHold != nil
}

// modelHoldGate is the task_unavailable answer for a connection held on a
// model or effort the hive refuses, or nil when there is no hold.
func (h *ContributeWSHub) modelHoldGate(c *ContributorConnection) *WSMessage {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	hold := c.modelHold
	c.mu.Unlock()
	if hold == nil {
		return nil
	}
	msg := h.taskUnavailable(hold.Reason)
	if hold.Reason == taskUnavailableEffortBelowFloor {
		msg.MinReasoningEffort = hold.Floor
		msg.Message = fmt.Sprintf("Reasoning effort %q is below this hive's floor (%s); no work is assigned until your relay reports an accepted effort.", hold.Effort, hold.Floor)
		return msg
	}
	notice := h.server.contributeModelNotice()
	msg.AcceptedModels = notice.Models
	msg.AcceptedModelsArePatterns = notice.ModelsArePatterns
	msg.ModelGuidance = notice.ModelGuidance
	msg.ModelRequestURL = notice.RequestURL
	msg.Message = modelRefusalReason(hold.Model)
	if len(notice.Models) > 0 {
		label := " (accepted: "
		if notice.ModelGuidance != "" {
			label = " (examples of accepted model patterns: "
		}
		msg.Message += label + strings.Join(notice.Models, ", ") + ")"
	}
	msg.Message += "; no work is assigned until your relay reports an accepted model."
	if notice.ModelGuidance != "" {
		msg.Message += " " + notice.ModelGuidance
		if notice.RequestURL != "" {
			msg.Message += " Model requests: " + notice.RequestURL
		}
	}
	return msg
}

// recheckReportedModel applies the Model Filter and effort floor to the model
// and effort a connected relay names on a ready or standby_declare, setting
// or clearing the connection's hold. A relay still pending its model is left
// to settleModelPending.
func (s *wsSession) recheckReportedModel(msg WSMessage) {
	c := s.contributor
	if c == nil {
		return
	}
	c.mu.Lock()
	pending := c.modelPendingLocked()
	model, effort := msg.Model, msg.ReasoningEffort
	if model == "" && effort == "" {
		if c.modelHold != nil {
			// No new report: check what the hold was set on against the
			// filter as it stands now.
			model, effort = c.modelHold.Model, c.modelHold.Effort
		} else {
			// #24278: no new report and no hold: check the model and effort
			// on record for this connection, so a filter the owner has since
			// tightened (Reject Unknown Models turned on, an allowlist
			// narrowed, an effort floor raised, a model exception removed)
			// holds a relay that never names its model on ready.
			model, effort = c.model, c.reasoningEffort
		}
	}
	c.mu.Unlock()
	if pending || (model == "" && effort == "") {
		return
	}
	s.h.applyModelHold(c, model, effort)
}

// applyModelHold checks the named model and effort against the Model Filter
// and effort floor as they stand, with the connection's current profile, and
// sets or clears its hold. A hold re-set to the same model and reason as
// before is neither re-logged nor re-audited.
func (h *ContributeWSHub) applyModelHold(c *ContributorConnection, model, effort string) {
	c.mu.Lock()
	profile, backend, tier, prev := c.profile, c.cliBackend, c.fusionTier, c.modelHold
	c.mu.Unlock()
	var hold *modelHold
	if model != "" {
		if ok, _ := h.checkRelayModelAllowed(profile, backend, model, tier); !ok {
			hold = &modelHold{Model: model, Effort: effort, Reason: taskUnavailableModelNotAccepted}
		}
	}
	if hold == nil && effort != "" {
		if ok, floor := h.checkEffortAllowedFor(profile, backend, effort); !ok {
			hold = &modelHold{Model: model, Effort: effort, Reason: taskUnavailableEffortBelowFloor, Floor: floor}
		}
	}
	c.mu.Lock()
	c.modelHold = hold
	c.mu.Unlock()
	user := contributorUsername(c)
	switch {
	case hold != nil && (prev == nil || prev.Model != hold.Model || prev.Reason != hold.Reason):
		h.logger.Info("[contribute-ws] connected relay reported a model the hive refuses; withholding work",
			"username", user, "model", hold.Model, "effort", hold.Effort, "reason", hold.Reason)
		h.auditRelay(c, agentaudit.AuditRelayRejected, nil, "reason", hold.Reason, "model", auditRelayText(hold.Model))
	case hold == nil && prev != nil:
		h.logger.Info("[contribute-ws] held relay reported an accepted model; work resumes",
			"username", user, "model", model)
	}
}

// recheckConnectionModel re-runs the Model Filter and effort floor against
// what a connected relay has on record — the hold's model and effort when one
// is set, else the ones from connect — without waiting for its next report.
// It is the empty-report case of recheckReportedModel, used when an owner
// changes the contributor's model exception so a hold lifts or applies at
// once (#24654) instead of when the relay happens to reconnect.
func (h *ContributeWSHub) recheckConnectionModel(c *ContributorConnection) {
	if h == nil || c == nil {
		return
	}
	c.mu.Lock()
	pending := c.modelPendingLocked()
	model, effort := c.model, c.reasoningEffort
	if c.modelHold != nil {
		model, effort = c.modelHold.Model, c.modelHold.Effort
	}
	c.mu.Unlock()
	if pending || (model == "" && effort == "") {
		return
	}
	h.applyModelHold(c, model, effort)
}
