package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// TestGitHubWebhookDropsOffListInstallation pins hivecommons/hive#22836: a
// validly signed delivery from an installation whose account is off
// github.allowed_installation_accounts reaches no handler, even for a repo
// this hive manages, and its own installation event is answered as rejected.
func TestGitHubWebhookDropsOffListInstallation(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(githubWebhookSecretEnvVar, secret)
	github.SetInstallationAllowlist([]config.AllowedInstallationAccount{{ID: 1, Login: "webhookorg"}}, false)
	t.Cleanup(func() { github.SetInstallationAllowlist(nil, false) })
	s := newGitHubWebhookTestServer(t)

	decode := func(body []byte) map[string]any {
		t.Helper()
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("response %s: %v", body, err)
		}
		return out
	}

	offList := []byte(`{"number":5,"pull_request":{"number":5},"installation":{"id":23},"repository":{"full_name":"webhookorg/webhookrepo","owner":{"id":2,"login":"stranger"}}}`)
	rec := postGitHubWebhook(s, "pull_request", signGitHubWebhookForTest(secret, offList), offList)
	if rec.Code != http.StatusOK {
		t.Fatalf("off-list delivery: status = %d, want 200", rec.Code)
	}
	if got := decode(rec.Body.Bytes()); got["status"] != "ignored" || got["invalidated"] != nil {
		t.Fatalf("off-list delivery response = %v, want ignored with nothing invalidated", got)
	}

	created := []byte(`{"action":"created","installation":{"id":24,"account":{"id":2,"login":"stranger"}}}`)
	rec = postGitHubWebhook(s, "installation", signGitHubWebhookForTest(secret, created), created)
	if got := decode(rec.Body.Bytes()); got["status"] != "ignored" || got["installation_rejected"] != float64(24) {
		t.Fatalf("off-list installation.created response = %v, want ignored + installation_rejected 24", got)
	}
	found := false
	for _, r := range github.InstallationAllowlistState().Rejected {
		if r.InstallationID == 24 && r.AccountID == 2 && r.Source == "webhook" {
			found = true
		}
	}
	if !found {
		t.Fatalf("installation 24 missing from rejected history: %+v", github.InstallationAllowlistState().Rejected)
	}

	listed := []byte(`{"number":5,"pull_request":{"number":5},"installation":{"id":10},"repository":{"full_name":"webhookorg/webhookrepo","owner":{"id":1,"login":"webhookorg"}}}`)
	rec = postGitHubWebhook(s, "pull_request", signGitHubWebhookForTest(secret, listed), listed)
	if got := decode(rec.Body.Bytes()); got["status"] != "ok" {
		t.Fatalf("listed delivery response = %v, want ok", got)
	}
}
