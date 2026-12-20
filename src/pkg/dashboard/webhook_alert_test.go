package dashboard

import (
	"log/slog"
	"os"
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
		Project:   config.ProjectConfig{Org: "acme", Repos: []string{"widget"}},
		Dashboard: config.DashboardConfig{PublicURL: "https://hive.example.org"},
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
	restoreMarker := setWebhookDeliveredMarkerPathForTest(dir + "/github-webhook-delivered")
	t.Cleanup(restoreMarker)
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

// A hive that cannot receive webhooks declares polling-only
// (github.webhooks.polling_only, #23188): with no secret configured the
// not-configured banner must not rise, and setting the opt-out after it
// rose must clear it.
func TestWebhookAlertPollingOnlySilencesNotConfigured(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	isolateWebhookStateForDashboard(t, func() time.Time { return now })
	s := webhookTestServer(t)
	s.deps.Config.GitHub.Webhooks.PollingOnly = true

	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNotConfiguredAlertID) != nil || systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("polling-only hive raised a webhook banner with no secret configured")
	}

	// Without the opt-out the banner rises; setting it clears the banner.
	s.deps.Config.GitHub.Webhooks.PollingOnly = false
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNotConfiguredAlertID) == nil {
		t.Fatal("expected the not-configured banner without the polling-only opt-out")
	}
	s.deps.Config.GitHub.Webhooks.PollingOnly = true
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNotConfiguredAlertID) != nil || systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("webhook banners must clear once the owner chooses polling")
	}
}

// With a secret configured but no deliveries ever arriving, a polling-only
// hive must not raise the no-deliveries banner past the threshold (#23188);
// unsetting the opt-out restores the banner.
func TestWebhookAlertPollingOnlySilencesNoDeliveries(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	isolateWebhookStateForDashboard(t, func() time.Time { return now })
	if _, err := github.GenerateWebhookSecret(); err != nil {
		t.Fatalf("generate webhook secret: %v", err)
	}
	s := webhookTestServer(t)
	s.deps.Config.GitHub.Webhooks.PollingOnly = true

	s.reconcileWebhookAlerts()
	now = now.Add(webhookNoDeliveriesAfter + time.Minute)
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNotConfiguredAlertID) != nil || systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
		t.Fatal("polling-only hive raised a webhook banner past the no-deliveries threshold")
	}

	// Unsetting the opt-out restores the banner once the silent stretch is
	// past the threshold.
	s.deps.Config.GitHub.Webhooks.PollingOnly = false
	s.reconcileWebhookAlerts()
	s.reconcileWebhookAlerts()
	now = now.Add(webhookNoDeliveriesAfter + time.Minute)
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNoDeliveriesAlertID) == nil {
		t.Fatal("no-deliveries banner not raised after the polling-only opt-out was unset")
	}
}

// tailnetPayloadHost is a payload URL GitHub cannot reach: the hive's public
// URL is its Tailscale tailnet address (CGNAT), the #23269 evidence case.
const tailnetPayloadHost = "http://100.101.102.103:8080"

// tailnetNamePayloadHost is the #23269 evidence case itself: the hive's
// public URL is a Tailscale tailnet name.
const tailnetNamePayloadHost = "https://hive.tail1234.ts.net"

// A GitHub hive with repos, a private payload host, no delivery ever and
// polling_only unset raises no webhook banner, with or without a secret,
// and its status names the reason (#23269).
func TestWebhookAlertUnreachablePayloadHostNeverDelivered(t *testing.T) {
	for _, host := range []struct{ url, name string }{
		{tailnetPayloadHost, "100.101.102.103"},
		{tailnetNamePayloadHost, "hive.tail1234.ts.net"},
	} {
		for _, withSecret := range []bool{false, true} {
			t.Run(host.name+"/"+map[bool]string{false: "no secret", true: "secret"}[withSecret], func(t *testing.T) {
				now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
				isolateWebhookStateForDashboard(t, func() time.Time { return now })
				if withSecret {
					if _, err := github.GenerateWebhookSecret(); err != nil {
						t.Fatalf("generate webhook secret: %v", err)
					}
				}
				s := webhookTestServer(t)
				s.deps.Config.Dashboard.PublicURL = host.url

				s.reconcileWebhookAlerts()
				now = now.Add(webhookNoDeliveriesAfter + time.Minute)
				s.reconcileWebhookAlerts()
				if systemAlertByID(s, webhookNotConfiguredAlertID) != nil || systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
					t.Fatal("a hive GitHub cannot reach raised a webhook banner")
				}
				snap := s.webhookHealthSnapshot()
				if snap.ReasonCode != github.WebhookReasonNotReachable {
					t.Fatalf("mode_reason_code = %q, want %q", snap.ReasonCode, github.WebhookReasonNotReachable)
				}
				for _, want := range []string{"polling (webhooks not reachable from GitHub: ", host.name, "Tailscale"} {
					if !strings.Contains(snap.Reason, want) {
						t.Errorf("mode_reason %q does not contain %q", snap.Reason, want)
					}
				}
				if st, d := webhookHealth(snap); st != "pass" || d != snap.Reason {
					t.Fatalf("webhookHealth = %s %q, want pass with the reason", st, d)
				}

				// A public payload URL brings the #22441 banners back.
				s.deps.Config.Dashboard.PublicURL = "https://hive.example.org"
				s.reconcileWebhookAlerts()
				if systemAlertByID(s, webhookNotConfiguredAlertID) == nil && systemAlertByID(s, webhookNoDeliveriesAlertID) == nil {
					t.Fatal("no banner once the payload URL is public")
				}
			})
		}
	}
}

// A hive whose last accepted delivery is older than 30 minutes keeps the
// no-deliveries banner even with a private payload host: it was reachable,
// so the outage is the fixable #22441 one.
func TestWebhookAlertUnreachablePayloadHostAfterDeliveryStillRaises(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	isolateWebhookStateForDashboard(t, func() time.Time { return now })
	if _, err := github.GenerateWebhookSecret(); err != nil {
		t.Fatalf("generate webhook secret: %v", err)
	}
	s := webhookTestServer(t)
	s.deps.Config.Dashboard.PublicURL = tailnetPayloadHost

	s.reconcileWebhookAlerts()
	github.RecordWebhookEventForTest("acme/widget")
	s.reconcileWebhookAlerts()
	now = now.Add(webhookNoDeliveriesAfter + time.Minute)
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNoDeliveriesAlertID) == nil {
		t.Fatal("no-deliveries banner not raised for a hive whose deliveries stopped")
	}
	if code := s.webhookHealthSnapshot().ReasonCode; code != github.WebhookReasonNoDeliveries {
		t.Fatalf("mode_reason_code = %q, want %q", code, github.WebhookReasonNoDeliveries)
	}
}

// The first accepted delivery is remembered across a restart: the next
// process, with no delivery of its own, still raises the banner.
func TestWebhookAlertDeliveredMarkerSurvivesRestart(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	isolateWebhookStateForDashboard(t, clock)
	if _, err := github.GenerateWebhookSecret(); err != nil {
		t.Fatalf("generate webhook secret: %v", err)
	}
	s := webhookTestServer(t)
	s.deps.Config.Dashboard.PublicURL = tailnetPayloadHost
	github.RecordWebhookEventForTest("acme/widget")
	s.reconcileWebhookAlerts()
	marker := webhookDeliveredState.path
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("first delivery did not write the marker: %v", err)
	}

	// Restart: a fresh tracker and a fresh in-memory view of the marker.
	t.Cleanup(github.ResetWebhookTrackerForTestWithClock(clock))
	t.Cleanup(setWebhookDeliveredMarkerPathForTest(marker))
	s2 := webhookTestServer(t)
	s2.deps.Config.Dashboard.PublicURL = tailnetPayloadHost
	s2.reconcileWebhookAlerts()
	now = now.Add(webhookNoDeliveriesAfter + time.Minute)
	s2.reconcileWebhookAlerts()
	if systemAlertByID(s2, webhookNoDeliveriesAlertID) == nil {
		t.Fatal("no-deliveries banner not raised after a restart of a hive that once had deliveries")
	}
}

// A rejected delivery proves GitHub reaches the hive, so the banner stays.
func TestWebhookAlertUnreachablePayloadHostWithRejectedDeliveryRaises(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	isolateWebhookStateForDashboard(t, func() time.Time { return now })
	if _, err := github.GenerateWebhookSecret(); err != nil {
		t.Fatalf("generate webhook secret: %v", err)
	}
	s := webhookTestServer(t)
	s.deps.Config.Dashboard.PublicURL = tailnetPayloadHost

	s.reconcileWebhookAlerts()
	github.RecordWebhookDeliveryFailure(github.WebhookReasonSignatureFailed)
	now = now.Add(webhookNoDeliveriesAfter + time.Minute)
	s.reconcileWebhookAlerts()
	if systemAlertByID(s, webhookNoDeliveriesAlertID) == nil {
		t.Fatal("no-deliveries banner not raised although deliveries reach the hive")
	}
}

func TestWebhookPayloadUnreachableReason(t *testing.T) {
	for _, tc := range []struct {
		url, want string
	}{
		{"", ""},
		{"https://hive.example.org/api/webhook/github", ""},
		{"https://8.8.8.8/api/webhook/github", ""},
		{"https://100.128.0.1/", ""},
		{"https://hive.tail1234.ts.net./api/webhook/github", "Tailscale tailnet name"},
		{"http://10.1.2.3:8080/api/webhook/github", "private address"},
		{"http://192.168.1.20/", "private address"},
		{"http://172.16.0.9/", "private address"},
		{"http://[fd7a:115c:a1e0::1]:8080/", "private address"},
		{"http://100.101.102.103/", "CGNAT"},
		{"http://169.254.10.1/", "link-local address"},
		{"http://127.0.0.1:8080/", "loopback address"},
		{"http://[::1]/", "loopback address"},
		{"http://localhost:8080/", "loopback name"},
		{"http://hive.localhost/", "loopback name"},
		{"http://hive.local/", "multicast DNS name"},
		{"http://hive.home.arpa/", "private-network name"},
		{"http://hive.corp.internal/", "private-network name"},
		{"http://hive:8080/", "single-label name"},
	} {
		got := webhookPayloadUnreachableReason(tc.url)
		if tc.want == "" {
			if got != "" {
				t.Errorf("%q: got %q, want reachable", tc.url, got)
			}
			continue
		}
		if !strings.Contains(got, tc.want) {
			t.Errorf("%q: got %q, want it to contain %q", tc.url, got, tc.want)
		}
	}
}

// A hive with no public URL at all has given GitHub nowhere to deliver to: no
// webhook banner until a delivery is rejected.
func TestWebhookAlertNoPublicURLNeverDelivered(t *testing.T) {
	for _, withSecret := range []bool{false, true} {
		t.Run(map[bool]string{false: "no secret", true: "secret"}[withSecret], func(t *testing.T) {
			now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
			isolateWebhookStateForDashboard(t, func() time.Time { return now })
			if withSecret {
				if _, err := github.GenerateWebhookSecret(); err != nil {
					t.Fatalf("generate webhook secret: %v", err)
				}
			}
			s := webhookTestServer(t)
			s.deps.Config.Dashboard.PublicURL = ""

			s.reconcileWebhookAlerts()
			now = now.Add(webhookNoDeliveriesAfter + time.Minute)
			s.reconcileWebhookAlerts()
			if systemAlertByID(s, webhookNotConfiguredAlertID) != nil || systemAlertByID(s, webhookNoDeliveriesAlertID) != nil {
				t.Fatal("a hive with no public URL raised a webhook banner")
			}
			snap := s.webhookHealthSnapshot()
			if snap.ReasonCode != github.WebhookReasonNotReachable || !strings.Contains(snap.Reason, "no public URL configured") {
				t.Fatalf("reason = %q %q, want %q naming the missing URL", snap.ReasonCode, snap.Reason, github.WebhookReasonNotReachable)
			}
			rejected := now
			snap = github.WebhookHealthSnapshot()
			snap.LastRejectedAt = &rejected
			if got := s.webhookNotReachableReason(snap, ""); got != "" {
				t.Fatalf("reason after a rejected delivery = %q, want none", got)
			}
		})
	}
}
