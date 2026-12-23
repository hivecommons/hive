package dashboard

// Notification and chat delivery (#26056): a revoked bot token or a run of
// dropped sends must show in HealthSummary, /api/health/deep and /metrics,
// and the check must be omitted when no channel has recorded anything.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/deliveryhealth"
)

func stubDeliveryHealth(t *testing.T, snap []deliveryhealth.Backend) {
	t.Helper()
	deliveryHealthSnapshotFn = func() []deliveryhealth.Backend { return snap }
	t.Cleanup(func() {
		deliveryHealthSnapshotFn = func() []deliveryhealth.Backend { return nil }
	})
}

func TestHealthSummary_NotificationDeliveryAuthRejectedFails(t *testing.T) {
	stubDeliveryHealth(t, []deliveryhealth.Backend{
		{Path: deliveryhealth.PathChat, Backend: "discord", AuthRejectedSince: time.Now().Add(-time.Hour)},
	})
	deps := testDeps(t)
	s := NewServer(0, deps.Logger)
	s.RegisterAPI(deps)
	status, detail := healthCheckOf(t, s, healthCheckNotificationDelivery)
	if status != "fail" || !strings.Contains(detail, "chat/discord") || !strings.Contains(detail, "authorization rejected") {
		t.Fatalf("notification_delivery = %q %q, want fail naming chat/discord", status, detail)
	}
	summary := s.HealthSummary()
	if f, _ := summary["fails"].(int); f < 1 {
		t.Fatalf("fails = %v, want ≥1 while the bot token is rejected", summary["fails"])
	}
}

func TestHealthSummary_NotificationDeliveryDropStreakWarns(t *testing.T) {
	stubDeliveryHealth(t, []deliveryhealth.Backend{
		{Path: deliveryhealth.PathNotify, Backend: "ntfy", SendFailureStreak: deliveryhealth.SendFailureStreakWarn, LastError: "send failed"},
	})
	deps := testDeps(t)
	s := NewServer(0, deps.Logger)
	s.RegisterAPI(deps)
	status, _ := healthCheckOf(t, s, healthCheckNotificationDelivery)
	if status != "warn" {
		t.Fatalf("notification_delivery = %q, want warn", status)
	}
	summary := s.HealthSummary()
	if w, _ := summary["warns"].(int); w < 1 {
		t.Fatalf("warns = %v, want ≥1", summary["warns"])
	}
}

func TestHealthSummary_NotificationDeliveryOmittedWithoutChannels(t *testing.T) {
	stubDeliveryHealth(t, nil)
	deps := testDeps(t)
	s := NewServer(0, deps.Logger)
	s.RegisterAPI(deps)
	for _, c := range healthChecksOf(t, s) {
		if c.Name == healthCheckNotificationDelivery {
			t.Fatalf("notification_delivery reported %q with no channel recorded; want it omitted", c.Status)
		}
	}
}

func TestHandleHealthDeep_NotificationDeliveryDegrades(t *testing.T) {
	stubDeliveryHealth(t, []deliveryhealth.Backend{
		{Path: deliveryhealth.PathChat, Backend: "discord", AuthRejectedSince: time.Now()},
	})
	srv := newFullServer(t)
	srv.MarkReady()
	srv.UpdateStatus(minimalPayload())

	w := httptest.NewRecorder()
	srv.handleHealthDeep(w, httptest.NewRequest(http.MethodGet, "/api/health/deep", nil))
	var result struct {
		Status string `json:"status"`
		Checks map[string]struct {
			Status string `json:"status"`
		} `json:"checks"`
	}
	if err := json.NewDecoder(w.Body).Decode(&result); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if c, ok := result.Checks[healthCheckNotificationDelivery]; !ok || c.Status != "fail" {
		t.Fatalf("notification_delivery = %+v (present=%v), want fail", c, ok)
	}
	if result.Status == "ok" {
		t.Fatalf("overall = %q, want degraded while the bot token is rejected", result.Status)
	}
}

func TestWriteDeliveryHealthMetrics(t *testing.T) {
	var empty strings.Builder
	writeDeliveryHealthMetrics(&empty, "h", func(string, string, string) {}, nil)
	if empty.Len() != 0 {
		t.Fatalf("no channels should write nothing, got %q", empty.String())
	}

	var b strings.Builder
	header := func(name, help, typ string) { b.WriteString("# TYPE " + name + " " + typ + "\n") }
	writeDeliveryHealthMetrics(&b, "h1", header, []deliveryhealth.Backend{
		{
			Path: deliveryhealth.PathChat, Backend: "discord",
			Counts:            map[string]uint64{deliveryhealth.OutcomePollAuthRejected: 7},
			LastSent:          time.Unix(1700000000, 0),
			AuthRejectedSince: time.Unix(1700000100, 0),
		},
	})
	out := b.String()
	for _, want := range []string{
		`hive_notification_delivery_total{hive_id="h1",path="chat",backend="discord",outcome="poll_auth_rejected"} 7`,
		`hive_notification_delivery_total{hive_id="h1",path="chat",backend="discord",outcome="dropped"} 0`,
		`hive_notification_last_success_timestamp_seconds{hive_id="h1",path="chat",backend="discord",direction="send"} 1700000000`,
		`hive_notification_auth_rejected{hive_id="h1",path="chat",backend="discord"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, `direction="poll"`) {
		t.Errorf("poll timestamp written before any successful poll:\n%s", out)
	}
}
