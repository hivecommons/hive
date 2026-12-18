package notify

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// requestCount reads a mock server's captured-request count under its lock.
func requestCount(reqs *[]capturedRequest, mu *sync.Mutex) int {
	mu.Lock()
	defer mu.Unlock()
	return len(*reqs)
}

func TestSendToTargetsOneChannel(t *testing.T) {
	ntfySrv, ntfyReqs, ntfyMu := mockServer(t)
	defer ntfySrv.Close()
	slackSrv, slackReqs, slackMu := mockServer(t)
	defer slackSrv.Close()
	discordSrv, discordReqs, discordMu := mockServer(t)
	defer discordSrv.Close()

	n := New(config.NotificationsConfig{
		Ntfy:    &config.NtfyConfig{Server: ntfySrv.URL, Topic: "hive"},
		Slack:   &config.SlackConfig{Webhook: slackSrv.URL + "/hook"},
		Discord: &config.DiscordConfig{Webhook: discordSrv.URL + "/hook"},
	}, silentLogger())

	if got := n.SendTo(config.NotifyChannelSlack, "slack", "Targeted", "message", PriorityDefault); got != OutcomeSent {
		t.Fatalf("SendTo(slack) outcome = %q, want %q", got, OutcomeSent)
	}
	if got := requestCount(slackReqs, slackMu); got != 1 {
		t.Fatalf("slack requests = %d, want 1", got)
	}
	if got := requestCount(ntfyReqs, ntfyMu); got != 0 {
		t.Fatalf("ntfy requests = %d, want 0: a targeted send must not fan out", got)
	}
	if got := requestCount(discordReqs, discordMu); got != 0 {
		t.Fatalf("discord requests = %d, want 0: a targeted send must not fan out", got)
	}
}

func TestSendStillFansOut(t *testing.T) {
	ntfySrv, ntfyReqs, ntfyMu := mockServer(t)
	defer ntfySrv.Close()
	slackSrv, slackReqs, slackMu := mockServer(t)
	defer slackSrv.Close()
	discordSrv, discordReqs, discordMu := mockServer(t)
	defer discordSrv.Close()

	n := New(config.NotificationsConfig{
		Ntfy:    &config.NtfyConfig{Server: ntfySrv.URL, Topic: "hive"},
		Slack:   &config.SlackConfig{Webhook: slackSrv.URL + "/hook"},
		Discord: &config.DiscordConfig{Webhook: discordSrv.URL + "/hook"},
	}, silentLogger())

	n.Send("Broadcast", "message", PriorityDefault)

	// Send is fire-and-forget: wait for each channel's goroutine.
	if !waitForN(1, ntfyReqs, ntfyMu, asyncWaitTimeout) ||
		!waitForN(1, slackReqs, slackMu, asyncWaitTimeout) ||
		!waitForN(1, discordReqs, discordMu, asyncWaitTimeout) {
		t.Fatal("Send must keep fanning out to every configured channel")
	}
}

func TestSendToUnconfiguredOrUnknownChannelFails(t *testing.T) {
	n := New(config.NotificationsConfig{}, silentLogger())
	for _, kind := range []string{config.NotifyChannelNtfy, config.NotifyChannelSlack, config.NotifyChannelDiscord, "carrier-pigeon"} {
		if got := n.SendTo(kind, "", "Title", "message", PriorityDefault); got != OutcomeFailed {
			t.Fatalf("SendTo(%q) outcome = %q, want %q", kind, got, OutcomeFailed)
		}
	}
}

func TestSendToReportsRateLimited(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	n := New(config.NotificationsConfig{
		Discord: &config.DiscordConfig{Webhook: srv.URL + "/hook"},
		Ntfy:    &config.NtfyConfig{Server: srv.URL, Topic: "hive"},
	}, silentLogger())

	if got := n.SendTo(config.NotifyChannelDiscord, "discord", "Title", "message", PriorityDefault); got != OutcomeRateLimited {
		t.Fatalf("first discord SendTo outcome = %q, want %q", got, OutcomeRateLimited)
	}
	if got := n.SendTo(config.NotifyChannelDiscord, "discord", "Title", "message", PriorityDefault); got != OutcomeRateLimited {
		t.Fatalf("discord SendTo during cooldown = %q, want %q", got, OutcomeRateLimited)
	}
	if got := n.SendTo(config.NotifyChannelNtfy, "ntfy", "Title", "message", PriorityDefault); got != OutcomeRateLimited {
		t.Fatalf("ntfy SendTo outcome = %q, want %q", got, OutcomeRateLimited)
	}
	if got := n.SendTo(config.NotifyChannelNtfy, "ntfy", "Title", "message", PriorityDefault); got != OutcomeRateLimited {
		t.Fatalf("ntfy SendTo during cooldown = %q, want %q", got, OutcomeRateLimited)
	}
	// The cooldown must drop the second send of each channel, not resend it.
	if got := requests.Load(); got != 2 {
		t.Fatalf("requests = %d, want 2 (one 429 per channel, then cooldown)", got)
	}
}

func TestSendNtfyReturnsOutcome(t *testing.T) {
	okSrv, _, _ := mockServer(t)
	defer okSrv.Close()
	n := New(config.NotificationsConfig{Ntfy: &config.NtfyConfig{Server: okSrv.URL, Topic: "hive"}}, silentLogger())
	if got := n.sendNtfy("Title", "message", PriorityHigh); got != OutcomeSent {
		t.Fatalf("sendNtfy outcome = %q, want %q", got, OutcomeSent)
	}

	errSrv := errorServer(http.StatusInternalServerError)
	defer errSrv.Close()
	n = New(config.NotificationsConfig{Ntfy: &config.NtfyConfig{Server: errSrv.URL, Topic: "hive"}}, silentLogger())
	if got := n.sendNtfy("Title", "message", PriorityHigh); got != OutcomeFailed {
		t.Fatalf("sendNtfy(500) outcome = %q, want %q", got, OutcomeFailed)
	}
}

func TestSendToPreservesHivePrefix(t *testing.T) {
	srv, reqs, mu := mockServer(t)
	defer srv.Close()
	n := New(config.NotificationsConfig{Slack: &config.SlackConfig{Webhook: srv.URL + "/hook"}}, silentLogger())
	n.SetHiveID("h1")

	if got := n.SendTo(config.NotifyChannelSlack, "slack", "Title", "message", PriorityDefault); got != OutcomeSent {
		t.Fatalf("SendTo outcome = %q, want %q", got, OutcomeSent)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(*reqs))
	}
	if body := string((*reqs)[0].body); !strings.Contains(body, "[h1]") {
		t.Fatalf("body %q missing hive prefix", body)
	}
}
