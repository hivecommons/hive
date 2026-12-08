package dashboard

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

func webhookTestServer(t *testing.T) *Server {
	t.Helper()
	s := NewServer(0, slog.Default())
	s.deps = &Dependencies{Config: &config.Config{
		Project: config.ProjectConfig{Org: "acme", Repos: []string{"widget"}},
	}}
	return s
}

func systemAlertByID(s *Server, id string) *SystemAlert {
	s.systemAlertsMu.RLock()
	defer s.systemAlertsMu.RUnlock()
	for i := range s.systemAlerts {
		if s.systemAlerts[i].ID == id {
			a := s.systemAlerts[i]
			return &a
		}
	}
	return nil
}

func countSystemAlertsWithPrefix(s *Server, prefix string) int {
	s.systemAlertsMu.RLock()
	defer s.systemAlertsMu.RUnlock()
	n := 0
	for _, a := range s.systemAlerts {
		if strings.HasPrefix(a.ID, prefix) {
			n++
		}
	}
	return n
}

// isolateWebhookStateForDashboard clears the process-wide webhook secret and
// relay key, and installs a webhook tracker on the test clock.
func isolateWebhookStateForDashboard(t *testing.T, clock func() time.Time) {
	t.Helper()
	t.Setenv(github.WebhookSecretEnvVar, "")
	dir := t.TempDir()
	restoreSecret := github.SetWebhookSecretPathForTest(dir + "/webhook-secret.key")
	t.Cleanup(restoreSecret)
	restoreRelay := github.SetWebhookRelayKeyPathForTest(dir + "/webhook-relay.key")
	t.Cleanup(restoreRelay)
	restoreTracker := github.ResetWebhookTrackerForTestWithClock(clock)
	t.Cleanup(restoreTracker)
	prevNow := webhookAlertNow
	webhookAlertNow = clock
	t.Cleanup(func() { webhookAlertNow = prevNow })
}

func TestWebhookAlertNotConfigured(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	isolateWebhookStateForDashboard(t, func() time.Time { return now })
	s := webhookTestServer(t)

	s.reconcileWebhookAlerts()
	a := systemAlertByID(s, webhookNotConfiguredAlertID)
	if a == nil || a.Severity != webhookAlertSeverity {
		t.Fatalf("not-configured banner = %+v", a)
	}
	for _, want := range []string{"per-hive", "/data/github-webhook-secret.key", "Send me everything", "application/json"} {
		if !strings.Contains(a.Message, want) {
			t.Errorf("not-configured message missing %q: %s", want, a.Message)
		}
	}
	if systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("no-deliveries banner raised on an unconfigured hive")
	}

	// Repeated cycles must not duplicate the banner.
	s.reconcileWebhookAlerts()
	s.reconcileWebhookAlerts()
	if n := countSystemAlertsWithPrefix(s, webhookNotConfiguredAlertID); n != 1 {
		t.Fatalf("not-configured banners = %d, want 1", n)
	}
}

func TestWebhookAlertNoDeliveriesThenRecovers(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	isolateWebhookStateForDashboard(t, clock)
	if _, err := github.GenerateWebhookSecret(); err != nil {
		t.Fatalf("generate webhook secret: %v", err)
	}
	s := webhookTestServer(t)

	// First snapshot establishes "polling since now".
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("no-deliveries banner raised before the threshold")
	}

	// Just under the threshold: still silent.
	now = now.Add(webhookNoDeliveriesAfter - time.Minute)
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("no-deliveries banner raised before the threshold")
	}

	// Past the threshold: raised, and the "not configured" banner is gone.
	now = now.Add(2 * time.Minute)
	s.reconcileWebhookAlerts()
	s.reconcileWebhookAlerts() // no duplicate per cycle
	a := systemAlertByID(s, webhookNoDeliveriesAlertID)
	if a == nil {
		t.Fatal("no-deliveries banner not raised past the threshold")
	}
	if !strings.Contains(a.Message, "30 minutes") {
		t.Errorf("message does not state the window: %s", a.Message)
	}
	if systemAlertByID(s, webhookNotConfiguredAlertID) != nil {
		t.Fatal("not-configured banner still present on a configured hive")
	}
	if n := countSystemAlertsWithPrefix(s, webhookNoDeliveriesAlertID); n != 1 {
		t.Fatalf("no-deliveries banners = %d, want 1", n)
	}

	// First accepted delivery clears it.
	github.RecordWebhookEventForTest("acme/widget")
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("no-deliveries banner not cleared on the first delivery")
	}
}

func TestWebhookAlertClearedWhenNotApplicable(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	isolateWebhookStateForDashboard(t, func() time.Time { return now })
	s := webhookTestServer(t)
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNotConfiguredAlertID) == nil {
		t.Fatal("expected the not-configured banner on a repo-backed hive")
	}

	// A hive with no managed repos has nothing to receive deliveries about.
	s.deps.Config.Project.Repos = nil
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNotConfiguredAlertID) != nil || systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("webhook banners must clear when the hive manages no repos")
	}
}
