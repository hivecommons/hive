package dashboard

import (
	"fmt"
	"time"

	"github.com/gorilla/websocket"
)

// Model-pending admission (hivecommons/hive#24113).
//
// With hub.contribute_reject_unknown_models on and a non-empty
// hub.contribute_allow_models, a relay that authenticated before it had
// worked out its own model used to be refused at connect. The relay exits on
// auth_failed, so it never reached the point where its model is detected: an
// omp contributor whose CLI had not yet written a session record could not
// start at all. Such a relay is now admitted as pending instead:
//
//   - it is handed no work of any kind while pending (modelPendingGate);
//   - the first ready or standby_declare that names a model settles it, and
//     that name goes through the same filter as a name sent at connect: an
//     accepted model clears the hold, an unlisted one is refused;
//   - a relay that names none within contributeModelPendingLimit is refused,
//     with a message saying no model was reported and how to set one.
//
// A relay that names a model at connect is filtered exactly as before.
const contributeModelPendingLimit = 5 * time.Minute

// taskUnavailableModelPending is the task_unavailable reason a pending relay
// receives in answer to a ready that names no model yet. Not a refusal: the
// relay asks again on its own retry, and that ready carries the model.
const taskUnavailableModelPending = "model_pending"

// modelPendingMessage is the plain-language line sent beside
// taskUnavailableModelPending; the relay prints it.
var modelPendingMessage = fmt.Sprintf(
	"This hive accepts only listed models and your relay has not reported one yet; no work is assigned until it does (refused after %s without one).",
	contributeModelPendingLimit)

// modelRefusalReason is the auth_failed reason for a model the hive does not
// accept. An empty name says no model was reported and how to report one.
func modelRefusalReason(model string) string {
	if model == "" {
		return "No model reported: this hive accepts only listed models. Set AGENT_MODEL=<provider/model> before starting the relay, or select a model in your agent CLI's own config so the relay can detect it"
	}
	return fmt.Sprintf("Model %q is not accepted by this hive", model)
}

// modelPendingLocked reports whether c is still waiting to report a model the
// hive accepts. The caller holds c.mu.
func (c *ContributorConnection) modelPendingLocked() bool {
	return !c.modelPendingSince.IsZero()
}

// modelPending is modelPendingLocked for a caller that does not hold c.mu.
func (c *ContributorConnection) modelPending() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.modelPendingLocked()
}

// modelPendingGate is the task_unavailable answer for a pending connection,
// or for one held on a model the hive refuses (#24191), or nil when c may be
// handed work.
func (h *ContributeWSHub) modelPendingGate(c *ContributorConnection) *WSMessage {
	if msg := h.modelHoldGate(c); msg != nil {
		return msg
	}
	if !c.modelPending() {
		return nil
	}
	msg := h.taskUnavailable(taskUnavailableModelPending)
	msg.Message = modelPendingMessage
	return msg
}

// settleModelPending applies a model reported on a ready or standby_declare
// to a pending connection. It clears the hold when the hive accepts the
// reported model (or no longer filters models at all), and refuses the relay
// when the model is unlisted or none arrived within
// contributeModelPendingLimit. stop=true means the socket was closed.
func (s *wsSession) settleModelPending(msg WSMessage, now time.Time) (stop bool) {
	c := s.contributor
	if c == nil {
		return false
	}
	c.mu.Lock()
	since, profile := c.modelPendingSince, c.profile
	c.mu.Unlock()
	if since.IsZero() {
		return false
	}
	h := s.h
	allowed, accepted := h.checkModelAllowedFor(profile, msg.Model)
	switch {
	case allowed:
		source := sanitizeModelSource(msg.ModelSource)
		resolved := sanitizeResolvedModel(source, msg.ResolvedModel)
		c.mu.Lock()
		c.modelPendingSince = time.Time{}
		if msg.Model != "" {
			c.model, c.modelSource, c.resolvedModel = msg.Model, source, resolved
			if c.profile != nil {
				c.profile.Model, c.profile.ModelSource, c.profile.ResolvedModel = msg.Model, source, resolved
			}
		}
		c.mu.Unlock()
		h.logger.Info("[contribute-ws] pending relay reported an accepted model",
			"username", contributorUsername(c), "model", msg.Model, "waited", now.Sub(since).Round(time.Second))
		return false
	case msg.Model == "" && now.Sub(since) < contributeModelPendingLimit:
		return false
	}
	reason := "model_not_accepted"
	if msg.Model == "" {
		reason = "model_not_reported"
	}
	_ = c.send(WSMessage{Type: "auth_failed", Reason: modelRefusalReason(msg.Model), AcceptedModels: accepted})
	h.logger.Info("[contribute-ws] model rejected after pending admission",
		"username", contributorUsername(c), "model", msg.Model, "waited", now.Sub(since).Round(time.Second))
	if profile != nil {
		c.mu.Lock()
		backend, session := c.cliBackend, c.session
		c.mu.Unlock()
		h.recordRelayRejected(relayRejection{user: profile.GitHubUsername, agent: identityOf(c), session: session, reason: reason, model: msg.Model, backend: backend})
	}
	closeWithReason(s.conn, websocket.ClosePolicyViolation, "model not accepted by this hive")
	return true
}
