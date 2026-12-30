package notify

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

func TestLogNtfyErrorDedupe(t *testing.T) {
	n := &Notifier{
		logger: slog.Default(),
		client: &http.Client{},
	}

	n.logNtfyError("first error", "details1")
	n.logNtfyError("first error", "details1")
	n.logNtfyError("first error", "details1")

	if n.ntfyErrCount != 2 {
		t.Errorf("suppressed count = %d, want 2", n.ntfyErrCount)
	}

	n.logNtfyError("different error", "details2")
	if n.ntfyErrCount != 0 {
		t.Errorf("count after flush = %d, want 0", n.ntfyErrCount)
	}
}

func TestSendSlackSuccess(t *testing.T) {
	srv, reqs, mu := mockServer(t)
	defer srv.Close()

	n := &Notifier{
		cfg:    config.NotificationsConfig{Slack: &config.SlackConfig{Webhook: srv.URL}},
		logger: slog.Default(),
		client: srv.Client(),
	}
	if got := n.sendSlack("test title", "test message"); got != OutcomeSent {
		t.Fatalf("sendSlack outcome = %q, want %q", got, OutcomeSent)
	}
	if got := requestCount(reqs, mu); got != 1 {
		t.Fatalf("slack requests = %d, want 1", got)
	}
}

func TestSendDiscordWebhookSuccess(t *testing.T) {
	var called atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Store(true)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	n := &Notifier{
		cfg:    config.NotificationsConfig{Discord: &config.DiscordConfig{Webhook: srv.URL}},
		logger: slog.Default(),
		client: srv.Client(),
	}
	if got := n.sendDiscordWebhook("test title", "test message"); got != OutcomeSent {
		t.Fatalf("sendDiscordWebhook outcome = %q, want %q", got, OutcomeSent)
	}
	if !called.Load() {
		t.Fatal("discord webhook server received no request")
	}
}

func TestSendAllChannelsWithHiveID(t *testing.T) {
	srv, reqs, mu := mockServer(t)
	defer srv.Close()

	n := New(config.NotificationsConfig{
		Ntfy:    &config.NtfyConfig{Server: srv.URL, Topic: "topic"},
		Slack:   &config.SlackConfig{Webhook: srv.URL},
		Discord: &config.DiscordConfig{Webhook: srv.URL},
	}, slog.Default())
	n.SetHiveID("my-hive")
	n.Send("title", "body", PriorityDefault)
	// Send is fire-and-forget: wait for all three channel goroutines.
	if !waitForN(3, reqs, mu, 5*time.Second) {
		t.Fatalf("Send delivered %d requests, want 3 (ntfy, slack, discord)", requestCount(reqs, mu))
	}
}

func TestSendSlackInvalidScheme(t *testing.T) {
	n := &Notifier{
		cfg:    config.NotificationsConfig{Slack: &config.SlackConfig{Webhook: "ftp://invalid"}},
		logger: slog.Default(),
		client: &http.Client{},
	}
	if got := n.sendSlack("test", "test"); got != OutcomeFailed {
		t.Fatalf("sendSlack(ftp://) outcome = %q, want %q", got, OutcomeFailed)
	}
}

func TestSendDiscordInvalidScheme(t *testing.T) {
	n := &Notifier{
		cfg:    config.NotificationsConfig{Discord: &config.DiscordConfig{Webhook: "ftp://invalid"}},
		logger: slog.Default(),
		client: &http.Client{},
	}
	if got := n.sendDiscordWebhook("test", "test"); got != OutcomeFailed {
		t.Fatalf("sendDiscordWebhook(ftp://) outcome = %q, want %q", got, OutcomeFailed)
	}
}
