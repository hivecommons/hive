package dashboard

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func signGiteaWebhookForTest(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func newForgeWebhookTestServer(t *testing.T, cfg *config.Config) (*Server, *[]string) {
	t.Helper()
	s := newTestServer()
	var wakes []string
	s.deps = &Dependencies{
		Config:      cfg,
		Logger:      s.logger,
		WebhookWake: func(reason string) { wakes = append(wakes, reason) },
	}
	return s, &wakes
}

func forgeWebhookConfig() *config.Config {
	cfg := &config.Config{}
	cfg.Project.Org = "team"
	cfg.Project.Repos = []string{"app"}
	return cfg
}

func postForgeWebhook(s *Server, path string, headers map[string]string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	switch path {
	case gitlabWebhookPath:
		s.handleGitLabWebhook(rec, req)
	case giteaWebhookPath:
		s.handleGiteaWebhook(rec, req)
	}
	return rec
}

// Without a configured secret the receiver refuses every delivery, so an
// unverified forge can never wake the governor.
func TestGitLabWebhookReceiverFailsClosed(t *testing.T) {
	s, wakes := newForgeWebhookTestServer(t, forgeWebhookConfig())
	body := []byte(`{"object_kind":"push","project":{"path_with_namespace":"team/app"}}`)

	t.Setenv(config.DefaultGitLabWebhookSecretEnv, "")
	if rec := postForgeWebhook(s, gitlabWebhookPath, map[string]string{gitlabTokenHeader: "s3cr3t"}, body); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no secret: status = %d, want 503", rec.Code)
	}

	t.Setenv(config.DefaultGitLabWebhookSecretEnv, "s3cr3t")
	if rec := postForgeWebhook(s, gitlabWebhookPath, nil, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing token: status = %d, want 401", rec.Code)
	}
	if rec := postForgeWebhook(s, gitlabWebhookPath, map[string]string{gitlabTokenHeader: "wrong"}, body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token: status = %d, want 401", rec.Code)
	}
	if rec := postForgeWebhook(s, gitlabWebhookPath, map[string]string{gitlabTokenHeader: "s3cr3t"}, []byte("not json")); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad payload: status = %d, want 400", rec.Code)
	}
	if len(*wakes) != 0 {
		t.Fatalf("a refused delivery woke the governor: %v", *wakes)
	}
}

// A verified delivery for a managed repo wakes the governor cycle with a
// reason naming the forge, the kind and the item.
func TestGitLabWebhookWakesGovernor(t *testing.T) {
	t.Setenv(config.DefaultGitLabWebhookSecretEnv, "s3cr3t")
	s, wakes := newForgeWebhookTestServer(t, forgeWebhookConfig())
	body := []byte(`{"object_kind":"merge_request","project":{"path_with_namespace":"team/app"},"object_attributes":{"iid":42,"action":"open"}}`)
	rec := postForgeWebhook(s, gitlabWebhookPath, map[string]string{gitlabTokenHeader: "s3cr3t", gitlabEventHeader: "Merge Request Hook"}, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(*wakes) != 1 || (*wakes)[0] != "gitlab merge_request team/app !42" {
		t.Fatalf("wakes = %v, want one gitlab merge_request wake", *wakes)
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
	if resp["wake"] != "gitlab merge_request team/app !42" || resp["status"] != "ok" {
		t.Fatalf("response = %v", resp)
	}
}

// A note delivery names the item it was posted on; a delivery for a repo the
// hive does not manage, or of a kind that never changes work state, does not
// wake.
func TestGitLabWebhookWakeSelection(t *testing.T) {
	t.Setenv(config.DefaultGitLabWebhookSecretEnv, "s3cr3t")
	s, wakes := newForgeWebhookTestServer(t, forgeWebhookConfig())
	hdr := map[string]string{gitlabTokenHeader: "s3cr3t"}

	note := []byte(`{"object_kind":"note","project":{"path_with_namespace":"team/app"},"issue":{"iid":7}}`)
	if rec := postForgeWebhook(s, gitlabWebhookPath, hdr, note); rec.Code != http.StatusOK {
		t.Fatalf("note: status = %d", rec.Code)
	}
	if len(*wakes) != 1 || (*wakes)[0] != "gitlab note team/app #7" {
		t.Fatalf("wakes = %v, want the note wake", *wakes)
	}

	*wakes = nil
	foreign := []byte(`{"object_kind":"push","project":{"path_with_namespace":"other/thing"}}`)
	foreignRec := postForgeWebhook(s, gitlabWebhookPath, hdr, foreign)
	if foreignRec.Code != http.StatusOK {
		t.Fatalf("foreign repo: status = %d", foreignRec.Code)
	}
	if !strings.Contains(foreignRec.Body.String(), "unknown repository") {
		t.Fatalf("foreign repo response = %s", foreignRec.Body.String())
	}

	member := []byte(`{"object_kind":"member","project":{"path_with_namespace":"team/app"}}`)
	if rec := postForgeWebhook(s, gitlabWebhookPath, hdr, member); rec.Code != http.StatusOK {
		t.Fatalf("member hook: status = %d", rec.Code)
	}
	if len(*wakes) != 0 {
		t.Fatalf("a non-work delivery woke the governor: %v", *wakes)
	}
}

// The Gitea receiver verifies the HMAC signature over the raw body and wakes
// on the same terms.
func TestGiteaWebhookReceiver(t *testing.T) {
	t.Setenv(config.DefaultGiteaWebhookSecretEnv, "s3cr3t")
	s, wakes := newForgeWebhookTestServer(t, forgeWebhookConfig())
	body := []byte(`{"action":"opened","repository":{"full_name":"team/app"},"pull_request":{"number":7}}`)
	hdr := func(sig string) map[string]string {
		return map[string]string{giteaEventHeader: "pull_request", giteaSignatureHeader: sig}
	}

	if rec := postForgeWebhook(s, giteaWebhookPath, hdr("deadbeef"), body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature: status = %d, want 401", rec.Code)
	}
	if rec := postForgeWebhook(s, giteaWebhookPath, hdr(""), body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing signature: status = %d, want 401", rec.Code)
	}
	if len(*wakes) != 0 {
		t.Fatalf("an unverified delivery woke the governor: %v", *wakes)
	}

	rec := postForgeWebhook(s, giteaWebhookPath, hdr(signGiteaWebhookForTest("s3cr3t", body)), body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if len(*wakes) != 1 || (*wakes)[0] != "gitea pull_request team/app #7" {
		t.Fatalf("wakes = %v, want one gitea pull_request wake", *wakes)
	}

	// The signature covers the raw body: a valid signature over different
	// bytes must not pass.
	*wakes = nil
	other := []byte(`{"action":"opened","repository":{"full_name":"team/app"},"pull_request":{"number":8}}`)
	if rec := postForgeWebhook(s, giteaWebhookPath, hdr(signGiteaWebhookForTest("s3cr3t", body)), other); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signature over other bytes: status = %d, want 401", rec.Code)
	}
}

func TestForgeWebhookRepoManaged(t *testing.T) {
	cfg := forgeWebhookConfig()
	cfg.Project.Repos = []string{"app", "group/nested"}
	cfg.Project.RepoPolicies = []config.RepoPolicy{{Repo: "extra"}}
	cfg.Project.Org = "team"
	cases := []struct {
		repo string
		want bool
	}{
		{"team/app", true},
		{"Team/App", true},
		{"group/nested", true},
		{"team/extra", true},
		{"app", false},  // bare name with an org configured needs the org prefix
		{"team/other", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := forgeWebhookRepoManaged(cfg, tc.repo); got != tc.want {
			t.Errorf("forgeWebhookRepoManaged(%q) = %v, want %v", tc.repo, got, tc.want)
		}
	}
	if forgeWebhookRepoManaged(nil, "team/app") {
		t.Error("a nil config manages a repo")
	}
	bare := &config.Config{}
	bare.Project.Repos = []string{"solo"}
	if !forgeWebhookRepoManaged(bare, "solo") {
		t.Error("a bare repo name with no org should match itself")
	}
	if forgeWebhookRepoManaged(&config.Config{}, "team/app") {
		t.Error("an empty config manages a repo")
	}
}
