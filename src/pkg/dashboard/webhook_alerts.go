package dashboard

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Webhook-health banners (hivecommons/hive#22441).
//
// A hive whose webhooks are unconfigured, or configured but not delivering,
// silently falls back to polling: it re-enumerates every managed repository on
// each eval cycle, which is a large API-budget multiplier (the live hive that
// surfaced this exhausted its 300/h cap with zero deliveries). /api/status
// already carries the evidence (webhooks.mode=polling, mode_reason_code,
// events_1h); these banners promote it to the existing system-alert machinery
// so it cannot stay invisible.

const (
	// webhookNoDeliveriesAfter is how long a configured hive may sit in
	// polling mode with no accepted delivery before the banner is raised.
	webhookNoDeliveriesAfter = 30 * time.Minute

	// webhookNotConfiguredAlertID is raised when the hive has neither a
	// per-hive secret nor a hub relay key, so every delivery is rejected.
	webhookNotConfiguredAlertID = "webhook-not-configured"
	// webhookNoDeliveriesAlertID is raised when the hive IS configured to
	// verify deliveries but none have been accepted for webhookNoDeliveriesAfter.
	webhookNoDeliveriesAlertID = "webhook-no-deliveries"

	// webhookAlertSeverity is a warning, not critical: the hive still works on
	// the polling cadence, it just costs far more API budget.
	webhookAlertSeverity = "warning"
)

// webhookAlertNow is the clock the webhook banners reconcile against; a var so
// tests can step time in step with github.ResetWebhookTrackerForTestWithClock.
var webhookAlertNow = time.Now

// reconcileWebhookAlerts raises the not-configured or no-deliveries banner and
// clears the other, following the same level-triggered pattern as
// reconcileDataJanitorAlert.
func (s *Server) reconcileWebhookAlerts() {
	s.reconcileWebhookAlertsAt(webhookAlertNow())
}

func (s *Server) reconcileWebhookAlertsAt(now time.Time) {
	// A hive that cannot receive webhooks at all declares polling-only
	// (github.webhooks.polling_only, #23188): polling is then the intended
	// mode, so neither banner is raised — and a banner raised before the
	// opt-out was set clears on the next cycle. Polling stays visible via
	// the owner_chose_polling reason on /api/status and the API-budget views.
	if s.webhookPollingOnly() {
		s.ClearSystemAlert(webhookNotConfiguredAlertID)
		s.ClearSystemAlert(webhookNoDeliveriesAlertID)
		return
	}
	if !s.webhookAlertsApplicable() {
		s.ClearSystemAlert(webhookNotConfiguredAlertID)
		s.ClearSystemAlert(webhookNoDeliveriesAlertID)
		return
	}
	snap := github.WebhookHealthSnapshot()
	payloadURL, _ := s.webhookPayloadURL(nil)

	// A hive that has never accepted a delivery and whose payload URL GitHub
	// cannot reach polls by design (#23269): no banner either, the setup
	// steps would ask for something it cannot do. The status names the cause.
	if s.webhookNotReachableReason(snap, payloadURL) != "" {
		s.ClearSystemAlert(webhookNotConfiguredAlertID)
		s.ClearSystemAlert(webhookNoDeliveriesAlertID)
		return
	}

	// No per-hive secret and no hub relay key: nothing can be verified.
	if snap.Verification == "" || snap.Verification == github.WebhookVerificationNone {
		s.AddSystemAlert(webhookNotConfiguredAlertID, webhookAlertSeverity, webhookNotConfiguredMessage(payloadURL))
		s.ClearSystemAlert(webhookNoDeliveriesAlertID)
		return
	}
	s.ClearSystemAlert(webhookNotConfiguredAlertID)

	// A delivery inside the health window, or webhook mode, is recovery.
	if snap.Mode == github.WebhookModeWebhook || snap.Healthy {
		s.ClearSystemAlert(webhookNoDeliveriesAlertID)
		return
	}
	// Polling with a working configuration: raise once the silent stretch
	// reaches the threshold. The window starts at the later of when polling
	// began and the last accepted delivery.
	var silentSince time.Time
	if snap.Since != nil {
		silentSince = snap.Since.UTC()
	}
	if snap.LastEventAt != nil && snap.LastEventAt.After(silentSince) {
		silentSince = snap.LastEventAt.UTC()
	}
	if silentSince.IsZero() {
		silentSince = now
	}
	if now.Sub(silentSince) < webhookNoDeliveriesAfter {
		s.ClearSystemAlert(webhookNoDeliveriesAlertID)
		return
	}
	s.AddSystemAlert(webhookNoDeliveriesAlertID, webhookAlertSeverity, webhookNoDeliveriesMessage(payloadURL, snap.Events1h))
}

// webhookOwnerChosePollingReason is the plain-words mode_reason stamped on
// the snapshot of a polling-only hive: visible, but not a warning the owner
// is told to fix.
const webhookOwnerChosePollingReason = "polling (owner chose polling) — this hive cannot receive webhooks, so polling is by design"

// webhookPollingOnly reports whether the owner declared this hive
// polling-only (github.webhooks.polling_only, #23188).
func (s *Server) webhookPollingOnly() bool {
	return s.deps != nil && s.deps.Config != nil && s.deps.Config.GitHub.WebhookPollingOnly()
}

// webhookHealthSnapshot returns the live webhook health block, stamped with
// the owner_chose_polling cause while a polling-only hive is polling, or the
// not_reachable cause while a hive GitHub cannot reach is polling (#23269). A
// delivery that somehow arrives still reports webhook mode: the opt-out
// silences banners, it does not hide real deliveries.
func (s *Server) webhookHealthSnapshot() github.WebhookHealth {
	snap := github.WebhookHealthSnapshot()
	if snap.Mode != github.WebhookModePolling {
		return snap
	}
	if s.webhookPollingOnly() {
		snap.ReasonCode = github.WebhookReasonOwnerChosePolling
		snap.Reason = webhookOwnerChosePollingReason
		return snap
	}
	payloadURL, _ := s.webhookPayloadURL(nil)
	if reason := s.webhookNotReachableReason(snap, payloadURL); reason != "" {
		snap.ReasonCode = github.WebhookReasonNotReachable
		snap.Reason = webhookNotReachablePrefix + reason + ")"
	}
	return snap
}

// webhookAlertsApplicable reports whether this hive should be told about its
// webhook state at all: a hive with no managed GitHub repositories has nothing
// to receive deliveries about.
func (s *Server) webhookAlertsApplicable() bool {
	if s.deps == nil || s.deps.Config == nil {
		return false
	}
	p := s.deps.Config.Project
	return p.ForgeKind() == config.ForgeGitHub && strings.TrimSpace(p.Org) != "" && len(p.Repos) > 0
}

// webhookNotConfiguredMessage is the distinct "no webhook at all" banner. It
// carries the setup steps inline because this is the one state the owner can
// fix entirely from the dashboard.
func webhookNotConfiguredMessage(payloadURL string) string {
	return "GitHub webhooks are not configured for this hive, so it polls every managed repository on each eval cycle " +
		"instead of reacting to events. That is a large GitHub API-budget cost. Set one up:" +
		webhookSetupSteps(payloadURL)
}

// webhookNoDeliveriesMessage is the "configured but dead" banner. It states the
// observed zero-delivery window and the cost of staying in polling.
func webhookNoDeliveriesMessage(payloadURL string, events1h int) string {
	return fmt.Sprintf("GitHub webhooks have delivered nothing for over %d minutes, so this hive has fallen back to "+
		"polling every managed repository each eval cycle (a large GitHub API-budget cost; %d events in the last "+
		"hour). Check the webhook and its secret:", int(webhookNoDeliveriesAfter.Minutes()), events1h) +
		webhookSetupSteps(payloadURL)
}

// webhookSetupSteps renders the numbered setup steps shared by both banners.
// The secret paragraph states plainly that it is PER-HIVE: generated by this
// hive, stored only on its own data volume, never a fleet-shared value. It also
// says "send everything" is acceptable, because the receiver ignores unknown
// event types.
func webhookSetupSteps(payloadURL string) string {
	payload := strings.TrimSpace(payloadURL)
	if payload == "" {
		payload = "the payload URL shown in Settings → GitHub → Webhooks"
	}
	return "\n" +
		"1. Open Settings → GitHub → Webhooks in this dashboard and copy the payload URL: " + payload + " (content type application/json).\n" +
		"2. Secrets are per-hive: generate this hive's secret with POST /api/config/github/webhooks/secret (the Generate secret button). It is written only to this hive's own /data/github-webhook-secret.key and is never a fleet-shared value. Paste it once into the GitHub webhook's Secret field.\n" +
		"3. Select the events issues, issue_comment, pull_request, pull_request_review, pull_request_review_comment, push, status, check_run, check_suite and workflow_run, or choose \"Send me everything\" (unknown event types are ignored, so sending everything is fine).\n" +
		"4. Verify: a direct GitHub delivery is verified as github-signed with this hive's secret; a hive that receives hub-relayed deliveries uses relay (hub-signed) and needs no local secret."
}
