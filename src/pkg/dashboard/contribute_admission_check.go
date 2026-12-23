package dashboard

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// contributeAdmission is the model and effort decision for one relay. The
// handshake and the launcher's preview (hivecommons/hive#24112) both take it
// from checkAdmission, so they cannot disagree or word a refusal differently.
type contributeAdmission struct {
	// refusal is the auth_failed message to send, nil when admitted.
	refusal *WSMessage
	// modelRefused says the model was refused, rather than the effort.
	modelRefused bool
	// modelPending is an admitted relay that has reported no model yet (#24113).
	modelPending bool
}

// checkAdmission applies the model filter, then the effort floor, with the
// contributor's exception (#24114) when profile has one. profile may be nil.
func (h *ContributeWSHub) checkAdmission(profile *ContributorProfile, backend, model, effort, fusionTier string) contributeAdmission {
	modelAllowed, _ := h.checkRelayModelAllowed(profile, backend, model, fusionTier)
	if !modelAllowed && model != "" {
		msg := h.modelRejection(contributeFilterModel(backend, model, fusionTier))
		return contributeAdmission{refusal: &msg, modelRefused: true}
	}
	if allowed, floor := h.checkEffortAllowedFor(profile, backend, effort); !allowed {
		msg := effortRejection(backend, effort, floor)
		return contributeAdmission{refusal: &msg}
	}
	return contributeAdmission{modelPending: !modelAllowed}
}

// effortRejection is the auth_failed message for an effort below the floor. It
// carries no accepted models: the relay reads those as a model refusal.
func effortRejection(backend, effort, floor string) WSMessage {
	reason := fmt.Sprintf("Reasoning effort %q is below this hive's floor (%s)", effort, floor)
	// "default" is the relay saying no effort was set and the backend runs at
	// its own default (#21723): for the floor that is a missing effort, not an
	// unrecognised level.
	if effort == "" || strings.EqualFold(strings.TrimSpace(effort), "default") {
		reason = fmt.Sprintf("No reasoning effort specified — this hive requires at least %q", floor)
	} else if _, known := config.ReasoningEffortMeetsFloor(backend, effort, floor); !known {
		reason = fmt.Sprintf("Reasoning effort %q is not recognised for backend %q — this hive requires at least %q", effort, backend, floor)
	}
	return WSMessage{Type: "auth_failed", Reason: reason, MinReasoningEffort: floor}
}

// contributeCheckResponse is the body of GET /api/contribute/check. The
// guidance fields have the same names as on an auth_failed message.
type contributeCheckResponse struct {
	Allowed bool `json:"allowed"`
	// Reason says why the relay would be refused.
	Reason string `json:"reason,omitempty"`
	// Note is advice for a relay that may start, such as a missing model.
	Note                      string   `json:"note,omitempty"`
	AcceptedModels            []string `json:"accepted_models,omitempty"`
	AcceptedModelsArePatterns bool     `json:"accepted_models_are_patterns,omitempty"`
	ModelGuidance             string   `json:"model_guidance,omitempty"`
	ModelRequestURL           string   `json:"model_request_url,omitempty"`
	MinReasoningEffort        string   `json:"min_reasoning_effort,omitempty"`
}

// handleContributeCheck previews only the model and effort gates, so a
// launcher can stop before it starts anything. It needs no login. A relay that
// is already registered may send its registration token, so that its model
// exception applies; a token that is not valid gets the hive-wide answer, as
// if none was sent. The handshake still verifies identity and stays the real
// enforcement.
func (s *Server) handleContributeCheck(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	h := s.contributeHub
	admission := h.checkAdmission(s.contributorProfileFromAuthorization(r), q.Get("backend"), q.Get("model"), q.Get("effort"), q.Get("fusion_tier"))

	resp := contributeCheckResponse{Allowed: admission.refusal == nil}
	guidance := admission.refusal
	if guidance != nil {
		resp.Reason = guidance.Reason
	} else if admission.modelPending {
		msg := h.modelRejection("")
		guidance, resp.Note = &msg, msg.Reason
	}
	if guidance != nil {
		resp.AcceptedModels = guidance.AcceptedModels
		resp.AcceptedModelsArePatterns = guidance.AcceptedModelsArePatterns
		resp.ModelGuidance = guidance.ModelGuidance
		resp.ModelRequestURL = guidance.ModelRequestURL
		resp.MinReasoningEffort = guidance.MinReasoningEffort
	}
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, resp)
}
