package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// Webhook-health banners (hivecommons/hive#22448).
func TestWebhookAlertFor(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) *time.Time { ts := now.Add(-d); return &ts }
	polling := func(verification, code string, last *time.Time) github.WebhookHealth {
		return github.WebhookHealth{
			LastEventAt:       last,
			Verification:      verification,
			WebhookModeStatus: github.WebhookModeStatus{Mode: github.WebhookModePolling, ReasonCode: code},
		}
	}
	tests := []struct {
		name   string
		snap   github.WebhookHealth
		uptime time.Duration
		wantID string
	}{
		{"configured, no delivery for 31 min", polling(github.WebhookVerificationGitHub, github.WebhookReasonNoDeliveries, ago(31*time.Minute)), 2 * time.Hour, webhookNotDeliveringAlertID},
		{"configured, no delivery for 29 min", polling(github.WebhookVerificationGitHub, github.WebhookReasonNoDeliveries, ago(29*time.Minute)), 2 * time.Hour, ""},
		{"configured, never delivered, up 31 min", polling(github.WebhookVerificationGitHub, github.WebhookReasonNoDeliveries, nil), 31 * time.Minute, webhookNotDeliveringAlertID},
		{"configured, never delivered, up 29 min", polling(github.WebhookVerificationGitHub, github.WebhookReasonNoDeliveries, nil), 29 * time.Minute, ""},
		{"relay, no delivery for 31 min", polling(github.WebhookVerificationRelay, github.WebhookReasonNoDeliveries, ago(31*time.Minute)), 2 * time.Hour, webhookNotDeliveringAlertID},
		{"first accepted delivery clears", polling(github.WebhookVerificationGitHub, "", ago(time.Minute)), 2 * time.Hour, ""},
		{"webhook mode clears", github.WebhookHealth{Verification: github.WebhookVerificationGitHub, LastEventAt: ago(31 * time.Minute), WebhookModeStatus: github.WebhookModeStatus{Mode: github.WebhookModeWebhook}}, 2 * time.Hour, ""},
		{"relay, healthy webhook mode", github.WebhookHealth{Verification: github.WebhookVerificationRelay, LastEventAt: ago(time.Minute), WebhookModeStatus: github.WebhookModeStatus{Mode: github.WebhookModeWebhook}}, 2 * time.Hour, ""},
		{"signature failures keep the health warn only", polling(github.WebhookVerificationGitHub, github.WebhookReasonSignatureFailed, ago(2*time.Hour)), 3 * time.Hour, ""},
		{"relay signature failures keep the health warn only", polling(github.WebhookVerificationRelay, github.WebhookReasonRelaySignatureFailed, nil), 3 * time.Hour, ""},
		{"nothing configured", polling(github.WebhookVerificationNone, github.WebhookReasonNoSecret, nil), 31 * time.Minute, webhookNotConfiguredAlertID},
		{"nothing configured, just booted", polling(github.WebhookVerificationNone, github.WebhookReasonNoSecret, nil), time.Minute, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := webhookAlertFor(webhookAlertInput{Snap: tc.snap, Now: now, StartedAt: now.Add(-tc.uptime), EvalIntervalWebhookS: 900})
			gotID := ""
			if got != nil {
				gotID = got.ID
			}
			if gotID != tc.wantID {
				t.Fatalf("alert = %q, want %q (%+v)", gotID, tc.wantID, got)
			}
			if got == nil {
				return
			}
			if got.Severity != webhookAlertSeverity || !strings.Contains(got.Message, "the hive is polling") || !strings.Contains(got.Message, "every 15 min") {
				t.Errorf("message = %q", got.Message)
			}
		})
	}
}

func TestWebhookAlertForNoSecretWithRejectionsKeepsHealthWarn(t *testing.T) {
	now := time.Now()
	snap := github.WebhookHealth{
		Verification:      github.WebhookVerificationNone,
		Rejected1h:        3,
		WebhookModeStatus: github.WebhookModeStatus{Mode: github.WebhookModePolling, ReasonCode: github.WebhookReasonNoSecret},
	}
	if got := webhookAlertFor(webhookAlertInput{Snap: snap, Now: now, StartedAt: now.Add(-time.Hour)}); got != nil {
		t.Fatalf("rejected deliveries without a secret must not add a banner, got %+v", got)
	}
	if status, _ := webhookHealth(snap); status != "warn" {
		t.Fatalf("health status = %q, want warn", status)
	}
}

func TestWebhookNotConfiguredSteps(t *testing.T) {
	now := time.Now()
	snap := github.WebhookHealth{
		Verification:      github.WebhookVerificationNone,
		WebhookModeStatus: github.WebhookModeStatus{Mode: github.WebhookModePolling, ReasonCode: github.WebhookReasonNoSecret},
	}
	got := webhookAlertFor(webhookAlertInput{Snap: snap, Now: now, StartedAt: now.Add(-time.Hour), PayloadURL: "https://hive.example/api/webhook/github"})
	if got == nil || got.ID != webhookNotConfiguredAlertID {
		t.Fatalf("alert = %+v", got)
	}
	all := strings.Join(got.Steps, "\n")
	for _, want := range append([]string{
		"Settings → GitHub → Webhooks",
		"https://hive.example/api/webhook/github",
		"application/json",
		"secret",
		"never a fleet-shared",
		github.WebhookVerificationRelay,
		github.WebhookVerificationGitHub,
	}, github.WebhookEvents...) {
		if !strings.Contains(all, want) {
			t.Errorf("steps lack %q:\n%s", want, all)
		}
	}
}

func TestApplyWebhookAlertRaisesAndClears(t *testing.T) {
	s := newTestServer()
	ids := func() map[string]SystemAlert {
		out := map[string]SystemAlert{}
		for _, a := range systemAlertsOf(s) {
			out[a.ID] = a
		}
		return out
	}
	s.applyWebhookAlert(&webhookAlert{ID: webhookNotConfiguredAlertID, Severity: "warning", Message: "m", Steps: []string{"a", "b"}})
	if a, ok := ids()[webhookNotConfiguredAlertID]; !ok || len(a.Steps) != 2 {
		t.Fatalf("not-configured alert = %+v", ids())
	}
	s.applyWebhookAlert(&webhookAlert{ID: webhookNotDeliveringAlertID, Severity: "warning", Message: "m"})
	got := ids()
	if _, ok := got[webhookNotConfiguredAlertID]; ok {
		t.Fatalf("switching cases must clear the other banner: %+v", got)
	}
	if _, ok := got[webhookNotDeliveringAlertID]; !ok {
		t.Fatalf("not-delivering alert missing: %+v", got)
	}
	s.applyWebhookAlert(nil)
	got = ids()
	if _, ok := got[webhookNotDeliveringAlertID]; ok {
		t.Fatalf("first accepted delivery must clear the banner: %+v", got)
	}
}

func TestAddSystemAlertUpdateDropsSteps(t *testing.T) {
	s := newTestServer()
	s.AddSystemAlertSteps("x", "warning", "m", []string{"one"})
	s.AddSystemAlert("x", "warning", "m2")
	for _, a := range systemAlertsOf(s) {
		if a.ID == "x" && len(a.Steps) != 0 {
			t.Fatalf("steps survived a plain update: %+v", a)
		}
	}
}
