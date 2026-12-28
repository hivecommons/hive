package notify

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// A topic or webhook cleared in Settings leaves its block in the config with
// an empty value. That is not a destination: Send must not attempt it and
// record a failed delivery every time (hivecommons/hive#27678).
func TestClearedDestinationIsNotConfigured(t *testing.T) {
	cases := []struct {
		name        string
		cfg         config.NotificationsConfig
		ntfy, slack bool
	}{
		{"nothing set", config.NotificationsConfig{}, false, false},
		{"cleared", config.NotificationsConfig{Ntfy: &config.NtfyConfig{Server: "https://ntfy.sh", Topic: " "}, Slack: &config.SlackConfig{Webhook: ""}}, false, false},
		{"set", config.NotificationsConfig{Ntfy: &config.NtfyConfig{Server: "https://ntfy.sh", Topic: "hive"}, Slack: &config.SlackConfig{Webhook: "https://hooks.slack.test/x"}}, true, true},
	}
	for _, tc := range cases {
		if got := ntfyConfigured(tc.cfg); got != tc.ntfy {
			t.Errorf("%s: ntfyConfigured = %v, want %v", tc.name, got, tc.ntfy)
		}
		if got := slackWebhookConfigured(tc.cfg); got != tc.slack {
			t.Errorf("%s: slackWebhookConfigured = %v, want %v", tc.name, got, tc.slack)
		}
	}
}
