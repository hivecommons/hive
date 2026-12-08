package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Webhook-health banners (hivecommons/hive#22448). A hive whose webhooks are
// dead or were never set up silently falls back to polling, which enumerates
// every managed repository each eval cycle. The /api/health "webhooks" check
// already warns for deliveries that arrive and are rejected (signature,
// relay, payload); these banners cover the two cases it reads as "pass":
//
//   - webhook_not_delivering: a secret or hub relay key is configured, the
//     hive is polling with mode_reason_code no_deliveries, and no accepted
//     delivery arrived for webhookNoDeliveryAlertAfter.
//   - webhook_not_configured: neither a secret nor a relay key exists, the
//     process has been up for webhookNoDeliveryAlertAfter, and no delivery
//     was rejected for it (a rejected one keeps the existing warn).
//
// Both clear on the first accepted delivery, without a restart.

// webhookNoDeliveryAlertAfter is how long a configured hive may go without
// an accepted delivery before the banner appears. A constant, not a knob.
const webhookNoDeliveryAlertAfter = 30 * time.Minute

const (
	webhookNotDeliveringAlertID = "webhook_not_delivering"
	webhookNotConfiguredAlertID = "webhook_not_configured"
	webhookAlertSeverity        = "warning"
)

// webhookAlert is one banner the webhook producer wants raised.
type webhookAlert struct {
	ID       string
	Severity string
	Message  string
	Steps    []string
}

// webhookAlertInput is what webhookAlertFor grades.
type webhookAlertInput struct {
	Snap      github.WebhookHealth
	Now       time.Time
	StartedAt time.Time
	// PayloadURL is where GitHub should deliver; empty when the hive does
	// not know its public URL.
	PayloadURL string
	// EvalIntervalWebhookS is governor.eval_interval_webhook_s.
	EvalIntervalWebhookS int
}

// webhookAlertFor returns the banner a webhook snapshot calls for, or nil.
func webhookAlertFor(in webhookAlertInput) *webhookAlert {
	snap := in.Snap
	if snap.Mode != github.WebhookModePolling {
		return nil
	}
	// Silent since the last accepted delivery, or since boot when there was
	// none: a hive gets webhookNoDeliveryAlertAfter to receive one first.
	silentFor := in.Now.Sub(in.StartedAt)
	if snap.LastEventAt != nil {
		silentFor = in.Now.Sub(*snap.LastEventAt)
	}
	if silentFor < webhookNoDeliveryAlertAfter {
		return nil
	}
	switch snap.Verification {
	case github.WebhookVerificationNone, "":
		// Rejected deliveries with no secret keep the /api/health warn.
		if snap.ReasonCode != github.WebhookReasonNoSecret || snap.Rejected1h > 0 {
			return nil
		}
		return &webhookAlert{
			ID:       webhookNotConfiguredAlertID,
			Severity: webhookAlertSeverity,
			Message:  "GitHub webhooks are not set up, the hive is polling. " + webhookPayoffCopy(in.EvalIntervalWebhookS),
			Steps:    webhookSetupSteps(in.PayloadURL),
		}
	}
	if snap.ReasonCode != github.WebhookReasonNoDeliveries {
		return nil
	}
	since := "since this process started"
	if snap.LastEventAt != nil {
		since = "since " + snap.LastEventAt.UTC().Format(time.RFC3339)
	}
	return &webhookAlert{
		ID:       webhookNotDeliveringAlertID,
		Severity: webhookAlertSeverity,
		Message: fmt.Sprintf("GitHub webhooks not delivering, the hive is polling: no accepted delivery %s (%s verification). Check the webhook's Recent Deliveries on GitHub or the hub relay. %s",
			since, snap.Verification, webhookPayoffCopy(in.EvalIntervalWebhookS)),
	}
}

// webhookPayoffCopy is the API-cost line both banners carry.
func webhookPayoffCopy(evalIntervalWebhookS int) string {
	if evalIntervalWebhookS <= 0 {
		evalIntervalWebhookS = config.DefaultEvalIntervalWebhookS
	}
	every := fmt.Sprintf("%d s", evalIntervalWebhookS)
	if evalIntervalWebhookS%60 == 0 {
		every = fmt.Sprintf("%d min", evalIntervalWebhookS/60)
	}
	return "Polling lists every managed repo each eval cycle and spends GitHub API quota on it; with deliveries the hive is event-driven and only re-evaluates every " + every + " (governor.eval_interval_webhook_s)."
}

// webhookSetupSteps are the inline steps of webhook_not_configured.
func webhookSetupSteps(payloadURL string) []string {
	url := "the payload URL shown on that card"
	if payloadURL != "" {
		url = payloadURL
	}
	return []string{
		"Open Settings → GitHub → Webhooks.",
		"Payload URL: " + url + "; content type: application/json.",
		"Generate this hive's secret there (shown once). Use one secret per hive, never a fleet-shared one.",
		"Events: " + strings.Join(github.WebhookEvents, ", ") + " (\"Send me everything\" also works).",
		"Hub-relayed hives verify with the hub relay key (relay (hub-signed)) and need no local secret; direct deliveries are github-signed.",
	}
}

// reconcileWebhookAlerts raises or clears the webhook-health banners from the
// live tracker. Level-triggered: called on every status build.
func (s *Server) reconcileWebhookAlerts() {
	in := webhookAlertInput{
		Snap:      github.WebhookHealthSnapshot(),
		Now:       time.Now(),
		StartedAt: s.startedAt,
	}
	if s.deps != nil && s.deps.Config != nil {
		in.EvalIntervalWebhookS = s.deps.Config.Governor.EvalIntervalWebhookS
	}
	in.PayloadURL, _ = s.webhookPayloadURL(nil)
	s.applyWebhookAlert(webhookAlertFor(in))
}

// applyWebhookAlert raises a (nil clears both) and clears the other ID.
func (s *Server) applyWebhookAlert(a *webhookAlert) {
	for _, id := range []string{webhookNotDeliveringAlertID, webhookNotConfiguredAlertID} {
		if a == nil || a.ID != id {
			s.ClearSystemAlert(id)
		}
	}
	if a != nil {
		s.AddSystemAlertSteps(a.ID, a.Severity, a.Message, a.Steps)
	}
}
