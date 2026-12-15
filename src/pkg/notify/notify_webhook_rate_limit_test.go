package notify

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func expireWebhookCooldown(n *Notifier, provider string) {
	n.mu.Lock()
	n.webhookLimitLocked(provider).retryAt = time.Now().Add(-time.Second)
	n.mu.Unlock()
}

// A Discord 429 must start a cooldown that drops further sends and must warn
// once, not once per alert: 15 WARNs in 10m surfaced as an
// unclassified_error_repeated selfreport (hivecommons/hive#24081).
func TestDiscordWebhookRateLimitCooldownAndSingleWarn(t *testing.T) {
	var requests atomic.Int32
	var status atomic.Int32
	status.Store(http.StatusTooManyRequests)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "1.5")
		w.WriteHeader(int(status.Load()))
	}))
	defer srv.Close()

	var buf bytes.Buffer
	n := New(config.NotificationsConfig{
		Discord: &config.DiscordConfig{Webhook: srv.URL + "/api/webhooks/1/secret"},
	}, slog.New(slog.NewJSONHandler(&buf, nil)))

	before := time.Now()
	n.sendDiscordWebhook("first", "message")
	n.mu.Lock()
	retryAt := n.webhookLimitLocked("discord").retryAt
	n.mu.Unlock()
	if retryAt.Before(before.Add(2*time.Second)) || retryAt.After(time.Now().Add(2*time.Second)) {
		t.Fatalf("retry deadline = %v, want 2s (1.5 rounded up) after response", retryAt)
	}

	for range 15 {
		n.sendDiscordWebhook("burst", "message")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests during cooldown = %d, want 1", got)
	}

	// A second 429 after the cooldown, inside the dedupe window, must not warn again.
	expireWebhookCooldown(n, "discord")
	n.sendDiscordWebhook("still limited", "message")
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests after cooldown = %d, want 2", got)
	}
	if got := strings.Count(buf.String(), `"level":"WARN"`); got != 1 {
		t.Fatalf("WARN lines = %d, want 1: %s", got, buf.String())
	}
	if strings.Contains(buf.String(), "secret") {
		t.Fatalf("log included webhook path: %s", buf.String())
	}

	expireWebhookCooldown(n, "discord")
	status.Store(http.StatusNoContent)
	n.sendDiscordWebhook("recovered", "message")
	if !strings.Contains(buf.String(), `"suppressed_count":16`) {
		t.Fatalf("missing suppressed summary after recovery: %s", buf.String())
	}
}

func TestWebhookRateLimitFallbackBackoffAndPerProvider(t *testing.T) {
	limited := errorServer(http.StatusTooManyRequests)
	defer limited.Close()
	slackSrv, slackReqs, slackMu := mockServer(t)
	defer slackSrv.Close()
	n := New(config.NotificationsConfig{
		Slack:   &config.SlackConfig{Webhook: slackSrv.URL},
		Discord: &config.DiscordConfig{Webhook: limited.URL},
	}, silentLogger())

	for _, want := range []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute} {
		expireWebhookCooldown(n, "discord")
		before := time.Now()
		n.sendDiscordWebhook("title", "message")
		after := time.Now()
		n.mu.Lock()
		retryAt := n.webhookLimitLocked("discord").retryAt
		n.mu.Unlock()
		if retryAt.Before(before.Add(want)) || retryAt.After(after.Add(want)) {
			t.Fatalf("retry deadline = %v, want backoff %v", retryAt, want)
		}
	}

	// Discord's cooldown must not hold back Slack.
	n.sendSlack("slack", "message")
	if !waitForN(1, slackReqs, slackMu, asyncWaitTimeout) {
		t.Fatal("Slack delivery blocked during Discord cooldown")
	}
}

func TestWebhookOtherErrorsDoNotStartCooldown(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	n := New(config.NotificationsConfig{
		Discord: &config.DiscordConfig{Webhook: srv.URL},
	}, silentLogger())
	n.sendDiscordWebhook("first", "message")
	n.sendDiscordWebhook("second", "message")
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests = %d, want 2", got)
	}
}

func TestWebhookRetryAfter(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{"2", 2 * time.Second, true},
		{"0.2", time.Second, true},
		{"86400", ntfyRateLimitMaxFallback, true},
		{"0", 0, false},
		{"NaN", 0, false},
		{"Inf", 0, false},
		{"1e3", 0, false},
		{"soon", 0, false},
	} {
		got, ok := webhookRetryAfter(tc.value, now)
		if ok != tc.ok || (ok && !got.Equal(now.Add(tc.want))) {
			t.Errorf("webhookRetryAfter(%q) = %v, %v; want %v, %v", tc.value, got.Sub(now), ok, tc.want, tc.ok)
		}
	}
}
