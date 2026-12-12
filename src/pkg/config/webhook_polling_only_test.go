package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

// github.webhooks.polling_only is the owner's explicit declaration that this
// hive cannot receive webhooks (#23188): polling is then by design, and the
// dashboard silences both webhook banners. Absent means false, preserving
// the #22441 banners.
func TestGitHubWebhooksPollingOnlyConfigKey(t *testing.T) {
	var unset Config
	if err := yaml.Unmarshal([]byte("github:\n  app_id: 1\n"), &unset); err != nil {
		t.Fatalf("unmarshal unset: %v", err)
	}
	if unset.GitHub.WebhookPollingOnly() {
		t.Fatal("polling_only must default to false when the key is absent")
	}

	var set Config
	if err := yaml.Unmarshal([]byte("github:\n  app_id: 1\n  webhooks:\n    polling_only: true\n"), &set); err != nil {
		t.Fatalf("unmarshal set: %v", err)
	}
	if !set.GitHub.WebhookPollingOnly() || !set.GitHub.Webhooks.PollingOnly {
		t.Fatalf("github.webhooks.polling_only not decoded: %+v", set.GitHub.Webhooks)
	}

	// The key round-trips through marshal so a saved hive.yaml keeps it.
	out, err := yaml.Marshal(set.GitHub.Webhooks)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var again GitHubWebhooksConfig
	if err := yaml.Unmarshal(out, &again); err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	if !again.PollingOnly {
		t.Fatalf("polling_only lost on round trip: %s", out)
	}
}
