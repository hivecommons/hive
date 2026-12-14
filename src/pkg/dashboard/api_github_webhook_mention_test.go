package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestGitHubWebhookFeedsMentionPipelineOnlyWhenVerified: the main App webhook
// hands deliveries to the mention pipeline (hivecommons/hive#21459), but only
// after signature verification and only for a managed repo. Unsigned,
// mis-signed and no-secret deliveries never reach it.
func TestGitHubWebhookFeedsMentionPipelineOnlyWhenVerified(t *testing.T) {
	const secret = "s3cr3t"
	s := newGitHubWebhookTestServer(t)
	type call struct {
		event string
		body  string
	}
	var calls []call
	s.deps.MentionEvent = func(event string, body []byte) bool {
		calls = append(calls, call{event, string(body)})
		return true
	}
	known := []byte(`{"number":5,"pull_request":{"number":5},"repository":{"full_name":"webhookorg/webhookrepo"}}`)
	unknown := []byte(`{"number":5,"repository":{"full_name":"someone/else"}}`)

	t.Setenv(githubWebhookSecretEnvVar, "")
	if rec := postGitHubWebhook(s, "pull_request", "", known); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no secret: status = %d, want 503", rec.Code)
	}
	if rec := postGitHubWebhook(s, "pull_request", signGitHubWebhookForTest("", known), known); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no secret, empty-key signature: status = %d, want 503", rec.Code)
	}

	t.Setenv(githubWebhookSecretEnvVar, secret)
	if rec := postGitHubWebhook(s, "pull_request", "", known); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned: status = %d, want 401", rec.Code)
	}
	if rec := postGitHubWebhook(s, "pull_request", signGitHubWebhookForTest("wrong", known), known); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature: status = %d, want 401", rec.Code)
	}
	if rec := postGitHubWebhook(s, "pull_request", signGitHubWebhookForTest(secret, unknown), unknown); rec.Code != http.StatusOK {
		t.Fatalf("unknown repo: status = %d, want 200", rec.Code)
	}
	if len(calls) != 0 {
		t.Fatalf("mention pipeline saw unverified or unmanaged deliveries: %+v", calls)
	}

	rec := postGitHubWebhook(s, "pull_request", signGitHubWebhookForTest(secret, known), known)
	if rec.Code != http.StatusOK {
		t.Fatalf("verified: status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if len(calls) != 1 || calls[0].event != "pull_request" || calls[0].body != string(known) {
		t.Fatalf("mention pipeline calls = %+v, want the one verified delivery", calls)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["mention_poll"] != true {
		t.Fatalf("response = %v, want mention_poll true", resp)
	}

	s.deps.MentionEvent = func(string, []byte) bool { return false }
	rec = postGitHubWebhook(s, "pull_request", signGitHubWebhookForTest(secret, known), known)
	resp = nil
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if _, ok := resp["mention_poll"]; ok {
		t.Fatalf("response = %v, want no mention_poll when nothing was scheduled", resp)
	}
}
