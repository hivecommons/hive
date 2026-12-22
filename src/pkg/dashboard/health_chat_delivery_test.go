package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// deliveryTestServer returns a server whose delivery deps are under the
// test's control.
func deliveryTestServer(t *testing.T, chat []ChatDeliveryStatus, notify []NotifyChannelStatus) *Server {
	t.Helper()
	s := covApiServer(t)
	s.deps.ChatDeliveryStatus = func() []ChatDeliveryStatus { return chat }
	s.deps.NotifyChannelStatus = func() []NotifyChannelStatus { return notify }
	return s
}

func TestChatBackendCheckVerdicts(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		st   ChatDeliveryStatus
		want string
	}{
		{
			name: "healthy backend passes",
			st:   ChatDeliveryStatus{Backend: "discord", SentTotal: 10, LastSendSuccess: now},
			want: "pass",
		},
		{
			name: "poll authorization rejected fails",
			st:   ChatDeliveryStatus{Backend: "discord", PollAuthRejected: true, ConsecutivePollFailures: 7},
			want: "fail",
		},
		{
			name: "send-failure streak warns",
			st:   ChatDeliveryStatus{Backend: "discord", ConsecutiveSendFailures: deliveryStreakWarn},
			want: "warn",
		},
		{
			name: "poll-failure streak warns",
			st:   ChatDeliveryStatus{Backend: "discord", ConsecutivePollFailures: deliveryStreakWarn},
			want: "warn",
		},
		{
			name: "a single dropped send stays pass",
			st:   ChatDeliveryStatus{Backend: "discord", DroppedTotal: 1, ConsecutiveSendFailures: 1},
			want: "pass",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := chatBackendCheck(tc.st, now)
			if got["status"] != tc.want {
				t.Errorf("status = %#v, want %q (check: %#v)", got["status"], tc.want, got)
			}
		})
	}
}

func TestNotifyChannelCheckVerdicts(t *testing.T) {
	now := time.Now()
	if got := notifyChannelCheck(NotifyChannelStatus{Channel: "slack", Sent: 5, LastSent: now}, now); got["status"] != "pass" {
		t.Errorf("healthy channel = %#v, want pass", got["status"])
	}
	streak := NotifyChannelStatus{Channel: "slack", ConsecutiveFailed: deliveryStreakWarn}
	if got := notifyChannelCheck(streak, now); got["status"] != "warn" {
		t.Errorf("failing channel = %#v, want warn", got["status"])
	}
	// A single failed send is a blip, not a streak.
	if got := notifyChannelCheck(NotifyChannelStatus{Channel: "slack", ConsecutiveFailed: 1}, now); got["status"] != "pass" {
		t.Errorf("single failure = %#v, want pass", got["status"])
	}
}

func TestDeliveryHealthSummary(t *testing.T) {
	// Nothing wired: no summary worth a check row.
	st, detail := deliveryHealthSummary(nil, nil)
	if st != "pass" || !strings.Contains(detail, "0 chat backends") {
		t.Errorf("empty summary = %q / %q", st, detail)
	}

	// The dead-bot case outranks streaks: one auth-rejected backend fails
	// even when another only warns.
	st, detail = deliveryHealthSummary(
		[]ChatDeliveryStatus{
			{Backend: "slack", ConsecutiveSendFailures: deliveryStreakWarn},
			{Backend: "discord", PollAuthRejected: true},
		},
		[]NotifyChannelStatus{{Channel: "ntfy", ConsecutiveFailed: deliveryStreakWarn}},
	)
	if st != "fail" {
		t.Errorf("status = %q, want fail", st)
	}
	for _, want := range []string{"discord: poll authorization rejected", "slack: 3 consecutive chat sends dropped", "ntfy: 3 consecutive failed notification sends"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail %q missing %q", detail, want)
		}
	}

	// Streaks without an auth rejection only warn.
	st, _ = deliveryHealthSummary([]ChatDeliveryStatus{{Backend: "slack", ConsecutiveSendFailures: deliveryStreakWarn}}, nil)
	if st != "warn" {
		t.Errorf("status = %q, want warn", st)
	}
}

// TestHealthDeepChatDelivery pins the /api/health/deep wiring: a backend
// whose poll authorization was rejected must fail the check and degrade the
// overall verdict, and a healthy backend must not (hivecommons/hive#26056).
func TestHealthDeepChatDelivery(t *testing.T) {
	s := deliveryTestServer(t,
		[]ChatDeliveryStatus{{Backend: "discord", PollAuthRejected: true, PollAuthFailureTotal: 9, ConsecutivePollFailures: 9}},
		[]NotifyChannelStatus{{Channel: "ntfy", Sent: 4}})
	rec := doGet(s, "/api/health/deep")
	if rec.Code != http.StatusOK {
		t.Fatalf("health deep: unexpected %d", rec.Code)
	}
	var body struct {
		Status string         `json:"status"`
		Fails  int            `json:"fails"`
		Checks map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	chatChecks, ok := body.Checks["chat_delivery"].(map[string]any)
	if !ok {
		t.Fatalf("no chat_delivery check in body: %s", rec.Body.String())
	}
	discord, ok := chatChecks["discord"].(map[string]any)
	if !ok {
		t.Fatalf("no discord row in chat_delivery: %#v", chatChecks)
	}
	if discord["status"] != "fail" {
		t.Errorf("discord status = %#v, want fail", discord["status"])
	}
	if got, _ := discord["poll_auth_failure_total"].(float64); got != 9 {
		t.Errorf("poll_auth_failure_total = %#v, want 9", discord["poll_auth_failure_total"])
	}
	if body.Status == "ok" {
		t.Error("overall status stayed ok with a dead chat backend")
	}
	notifyChecks, ok := body.Checks["notify_delivery"].(map[string]any)
	if !ok {
		t.Fatalf("no notify_delivery check in body: %s", rec.Body.String())
	}
	if ntfy, ok := notifyChecks["ntfy"].(map[string]any); !ok || ntfy["status"] != "pass" {
		t.Errorf("ntfy row = %#v, want pass", notifyChecks["ntfy"])
	}

	// A healthy delivery surface keeps the check green.
	s = deliveryTestServer(t,
		[]ChatDeliveryStatus{{Backend: "discord", SentTotal: 12}},
		nil)
	rec = doGet(s, "/api/health/deep")
	body = struct {
		Status string         `json:"status"`
		Fails  int            `json:"fails"`
		Checks map[string]any `json:"checks"`
	}{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	chatChecks, ok = body.Checks["chat_delivery"].(map[string]any)
	if !ok {
		t.Fatalf("no chat_delivery check in body: %s", rec.Body.String())
	}
	if discord, ok := chatChecks["discord"].(map[string]any); !ok || discord["status"] != "pass" {
		t.Errorf("healthy discord row = %#v, want pass", chatChecks["discord"])
	}
}

// TestMetricsChatDeliveryExposition pins the /metrics series names and label
// vocabularies a scraper depends on.
func TestMetricsChatDeliveryExposition(t *testing.T) {
	s := deliveryTestServer(t,
		[]ChatDeliveryStatus{{Backend: "discord", SentTotal: 5, DroppedTotal: 2, QueueDroppedTotal: 1, RetriedTotal: 3, PollFailureTotal: 4, PollAuthFailureTotal: 4, PollAuthRejected: true, LastSendSuccess: time.Now(), LastPollSuccess: time.Now()}},
		[]NotifyChannelStatus{{Channel: "ntfy", Sent: 7, Failed: 1, RateLimited: 2, LastSent: time.Now()}})
	s.deps.Config.HiveID = "test-hive"
	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE hive_chat_delivery_sent_total counter",
		"hive_chat_delivery_sent_total{hive_id=\"test-hive\",backend=\"discord\"} 5",
		"hive_chat_delivery_dropped_total{hive_id=\"test-hive\",backend=\"discord\",reason=\"send_failed\"} 2",
		"hive_chat_delivery_dropped_total{hive_id=\"test-hive\",backend=\"discord\",reason=\"queue_full\"} 1",
		"hive_chat_poll_failures_total{hive_id=\"test-hive\",backend=\"discord\",reason=\"auth_rejected\"} 4",
		"hive_chat_delivery_last_success_timestamp_seconds{hive_id=\"test-hive\",backend=\"discord\",kind=\"send\"}",
		"hive_notify_delivery_total{hive_id=\"test-hive\",channel=\"ntfy\",outcome=\"sent\"} 7",
		"hive_notify_delivery_total{hive_id=\"test-hive\",channel=\"ntfy\",outcome=\"rate_limited\"} 2",
		"hive_notify_delivery_last_success_timestamp_seconds{hive_id=\"test-hive\",channel=\"ntfy\"}",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition missing %q\n---\n%s", want, body)
		}
	}

	// A never-successful backend omits the last-success rows rather than
	// reporting a zero that reads as the epoch.
	s = deliveryTestServer(t,
		[]ChatDeliveryStatus{{Backend: "discord", DroppedTotal: 1}},
		nil)
	s.deps.Config.HiveID = "test-hive"
	req = httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec = httptest.NewRecorder()
	s.handleMetrics(rec, req)
	if strings.Contains(rec.Body.String(), "hive_chat_delivery_last_success_timestamp_seconds") {
		t.Errorf("exposition has a last-success row for a backend that never succeeded:\n%s", rec.Body.String())
	}
}
