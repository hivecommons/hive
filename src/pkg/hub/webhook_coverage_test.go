package hub

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// ============================================================
// webhook.go
// ============================================================

func newWebhookHub() *HubServer {
	return &HubServer{
		logger:                  slog.Default(),
		pendingWebhooks:         make(map[string]*pendingWebhookEntry),
		pendingGitHubAppConfigs: make(map[string]*HeartbeatGitHubAppConfig),
		clusters:                make(map[string]ClusterConfig),
	}
}

func signWebhook(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyWebhookSignature(t *testing.T) {
	payload := []byte(`{"hello":"world"}`)
	secret := "s3cr3t"
	good := signWebhook(secret, payload)

	if !verifyWebhookSignature(payload, good, secret) {
		t.Error("valid signature should verify")
	}
	if verifyWebhookSignature(payload, good, "wrong-secret") {
		t.Error("wrong secret should fail")
	}
	if verifyWebhookSignature(payload, "md5=abc", secret) {
		t.Error("non-sha256 prefix should fail")
	}
	if verifyWebhookSignature(payload, "sha256=zzznothex", secret) {
		t.Error("non-hex signature should fail")
	}
}

func TestLoadWebhookSecretEnv(t *testing.T) {
	t.Setenv(webhookSecretEnvVar, "env-secret")
	if got := loadWebhookSecret(); got != "env-secret" {
		t.Errorf("loadWebhookSecret = %q, want env-secret", got)
	}
}

func TestLoadWebhookSecretMissing(t *testing.T) {
	t.Setenv(webhookSecretEnvVar, "")
	// File path /data/saas/... doesn't exist in test env -> "".
	if got := loadWebhookSecret(); got != "" {
		t.Errorf("loadWebhookSecret = %q, want empty", got)
	}
}

func TestHandleGitHubWebhookMissingEvent(t *testing.T) {
	s := newWebhookHub()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/github/webhook", nil)
	s.handleGitHubWebhook(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}

func TestHandleGitHubWebhookBadSignature(t *testing.T) {
	t.Setenv(webhookSecretEnvVar, "s3cr3t")
	s := newWebhookHub()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/github/webhook", nil)
	req.Header.Set("X-GitHub-Event", "installation")
	req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	s.handleGitHubWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rec.Code)
	}
}

// TestHandleGitHubWebhookNoSecretRejected asserts F10 fail-closed: with no
// webhook secret configured, ANY webhook (even a validly-shaped one) is rejected
// rather than accepted unsigned. This prevents a forged installation.created
// from queuing an attacker-chosen installation ID for a victim hive.
func TestHandleGitHubWebhookNoSecretRejected(t *testing.T) {
	t.Setenv(webhookSecretEnvVar, "")
	s := newWebhookHub()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/github/webhook", nil)
	req.Header.Set("X-GitHub-Event", "installation")
	s.handleGitHubWebhook(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503 (webhooks disabled: no secret)", rec.Code)
	}
}

func TestHandleGitHubWebhookIgnoredEvent(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	s := newWebhookHub()
	rec := httptest.NewRecorder()
	body := []byte("{}")
	req := httptest.NewRequest(http.MethodPost, "/api/github/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
	s.handleGitHubWebhook(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}

func TestHandleGitHubWebhookInstallationNoMatch(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	s := newWebhookHub()
	evt := installationEvent{Action: "created"}
	evt.Installation.ID = 42
	evt.Installation.Account.Login = "acme"
	body, _ := json.Marshal(evt)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/github/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "installation")
	req.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
	s.handleGitHubWebhook(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
	// No matching hive -> webhook stored for deferred matching.
	s.pendingWebhooksMu.Lock()
	_, ok := s.pendingWebhooks["acme"]
	s.pendingWebhooksMu.Unlock()
	if !ok {
		t.Error("expected pending webhook stored for org acme")
	}
}

func TestHandleInstallationEventBadJSON(t *testing.T) {
	s := newWebhookHub()
	s.handleInstallationEvent([]byte(`{not json`)) // parse warn, no panic
}

func TestHandleInstallationEventIgnoredAction(t *testing.T) {
	s := newWebhookHub()
	evt := installationEvent{Action: "deleted"}
	body, _ := json.Marshal(evt)
	s.handleInstallationEvent(body) // ignored, no pending stored
	if len(s.pendingWebhooks) != 0 {
		t.Error("deleted action should not store a pending webhook")
	}
}

func TestFindHiveByOrgRepos(t *testing.T) {
	s := newWebhookHub()
	s.registry.Hives = []RegistryEntry{
		{ID: "h1", Org: "acme", PrimaryRepo: "widgets", Repos: []string{"widgets"}},
		{ID: "h2", Org: "acme", PrimaryRepo: "gadgets"},
	}

	// Exact repo match.
	if h := s.findHiveByOrgRepos("acme", []string{"widgets"}); h == nil || h.ID != "h1" {
		t.Errorf("expected h1 for widgets, got %+v", h)
	}
	// PrimaryRepo match.
	if h := s.findHiveByOrgRepos("acme", []string{"gadgets"}); h == nil || h.ID != "h2" {
		t.Errorf("expected h2 for gadgets, got %+v", h)
	}
	// Org-only fallback (empty repos).
	if h := s.findHiveByOrgRepos("acme", nil); h == nil {
		t.Error("expected org-only fallback match")
	}
	// No match at all (unknown repo, non-empty list).
	if h := s.findHiveByOrgRepos("acme", []string{"unknown"}); h != nil {
		t.Errorf("expected nil for unknown repo, got %+v", h)
	}
	// Unknown org.
	if h := s.findHiveByOrgRepos("nobody", []string{"x"}); h != nil {
		t.Errorf("expected nil for unknown org, got %+v", h)
	}
}

func TestFindHiveByPendingInstall(t *testing.T) {
	s := newWebhookHub()
	s.registry.Hives = []RegistryEntry{
		{ID: "h1", Org: "acme", PendingGitHubAppInstall: false},
		{ID: "h2", Org: "beta", PendingGitHubAppInstall: true},
	}
	if h := s.findHiveByPendingInstall("beta"); h == nil || h.ID != "h2" {
		t.Errorf("expected h2, got %+v", h)
	}
	if h := s.findHiveByPendingInstall("acme"); h != nil {
		t.Errorf("acme is not pending, expected nil, got %+v", h)
	}
	if h := s.findHiveByPendingInstall("nobody"); h != nil {
		t.Errorf("expected nil for unknown org")
	}
}

func TestStorePendingWebhook(t *testing.T) {
	s := newWebhookHub()
	s.storePendingWebhook("Acme", 100, 200)
	s.pendingWebhooksMu.Lock()
	pw := s.pendingWebhooks["acme"]
	s.pendingWebhooksMu.Unlock()
	if pw == nil || pw.AppID != 100 || pw.InstallationID != 200 {
		t.Errorf("unexpected pending webhook: %+v", pw)
	}
}

func TestCheckPendingWebhookMatch(t *testing.T) {
	s := newWebhookHub()
	// No pending webhook -> early return, no panic.
	s.checkPendingWebhookMatch("acme", "h1")

	// Store then match a real hive; loadAppPrivateKey hits fake kubectl (error)
	// and returns "" but the pending config is still stored.
	s.registry.Hives = []RegistryEntry{{ID: "h1", Org: "acme", ClusterID: "hive-oke"}}
	s.clusters["hive-oke"] = ClusterConfig{ID: "hive-oke"}
	s.storePendingWebhook("acme", 100, 200)
	s.checkPendingWebhookMatch("acme", "h1")

	// Pending webhook should be consumed.
	s.pendingWebhooksMu.Lock()
	_, ok := s.pendingWebhooks["acme"]
	s.pendingWebhooksMu.Unlock()
	if ok {
		t.Error("pending webhook should be consumed on match")
	}
}

func TestCheckPendingWebhookMatchExpired(t *testing.T) {
	s := newWebhookHub()
	s.pendingWebhooks["acme"] = &pendingWebhookEntry{
		Org:        "acme",
		ReceivedAt: time.Now().Add(-2 * pendingWebhookExpiry),
	}
	s.checkPendingWebhookMatch("acme", "h1") // expired -> return, entry left/removed
}

func TestCheckPendingWebhookMatchHiveNotFound(t *testing.T) {
	s := newWebhookHub()
	s.storePendingWebhook("acme", 1, 2)
	// Matching org but no such hive ID in registry.
	s.checkPendingWebhookMatch("acme", "does-not-exist")
}

func TestLoadAppPrivateKeyNoCluster(t *testing.T) {
	s := newWebhookHub()
	// ClusterID resolves to default "hive-oke" which isn't registered -> "".
	if got := s.loadAppPrivateKey(&RegistryEntry{ID: "h1"}); got != "" {
		t.Errorf("expected empty key without cluster, got %q", got)
	}
}

func TestLoadAppPrivateKeyKubectlFails(t *testing.T) {
	s := newWebhookHub()
	s.clusters["hive-oke"] = ClusterConfig{ID: "hive-oke"}
	// Fake kubectl (exit 1) -> both secret lookups fail -> "".
	if got := s.loadAppPrivateKey(&RegistryEntry{ID: "h1", ClusterID: "hive-oke"}); got != "" {
		t.Errorf("expected empty key on kubectl failure, got %q", got)
	}
}

func TestLoadSpokeAuthToken(t *testing.T) {
	s := newWebhookHub()
	// No cluster -> "".
	if got := s.loadSpokeAuthToken(&RegistryEntry{ID: "h1"}); got != "" {
		t.Errorf("expected empty token without cluster, got %q", got)
	}
	// Cluster present, kubectl fails -> "".
	s.clusters["hive-oke"] = ClusterConfig{ID: "hive-oke"}
	if got := s.loadSpokeAuthToken(&RegistryEntry{ID: "h1", ClusterID: "hive-oke"}); got != "" {
		t.Errorf("expected empty token on kubectl failure, got %q", got)
	}
}

func TestPushGitHubConfigToSpoke(t *testing.T) {
	// Spoke returns 200 on first attempt -> success path (single iteration).
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	s := newWebhookHub()
	s.clusters["hive-oke"] = ClusterConfig{ID: "hive-oke"}
	hive := &RegistryEntry{ID: "h1", ClusterID: "hive-oke", DashboardURL: srv.URL}
	s.pushGitHubConfigToSpoke(hive, 100, 200)
	if hits != 1 {
		t.Errorf("expected 1 spoke hit, got %d", hits)
	}
}

func TestPushGitHubConfigToSpokeRejected(t *testing.T) {
	// Spoke returns 400 -> "rejected" path, returns without retry.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	s := newWebhookHub()
	s.clusters["hive-oke"] = ClusterConfig{ID: "hive-oke"}
	hive := &RegistryEntry{ID: "h1", ClusterID: "hive-oke", DashboardURL: srv.URL}
	s.pushGitHubConfigToSpoke(hive, 100, 200)
}

// deliverInstallationWebhook posts body as an installation event with the
// given X-Hub-Signature-256 value and returns the response status.
func deliverInstallationWebhook(t *testing.T, s *HubServer, body []byte, sig string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/github/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", "installation")
	if sig != "" {
		req.Header.Set("X-Hub-Signature-256", sig)
	}
	s.handleGitHubWebhook(rec, req)
	return rec.Code
}

func installationPayload(action string, perms map[string]string) []byte {
	evt := installationEvent{Action: action}
	evt.Installation.ID = 42
	evt.Installation.AppID = 7
	evt.Installation.Account.Login = "acme"
	evt.Installation.Permissions = perms
	body, _ := json.Marshal(evt)
	return body
}

// TestInstallationWebhookRecordsGrant covers #22482: created stores the grant
// and new_permissions_accepted replaces it with the newly accepted set.
func TestInstallationWebhookRecordsGrant(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	s := newWebhookHub()

	body := installationPayload("created", map[string]string{"contents": "read"})
	if code := deliverInstallationWebhook(t, s, body, signWebhook(secret, body)); code != http.StatusOK {
		t.Fatalf("created status = %d, want 200", code)
	}
	g, ok := s.installationGrantFor(42)
	if !ok || g.Account != "acme" || g.AppID != 7 || g.Permissions["contents"] != "read" || g.UpdatedAt.IsZero() {
		t.Fatalf("grant after created = %+v (ok=%v)", g, ok)
	}

	body = installationPayload("new_permissions_accepted", map[string]string{"contents": "write", "issues": "write"})
	if code := deliverInstallationWebhook(t, s, body, signWebhook(secret, body)); code != http.StatusOK {
		t.Fatalf("new_permissions_accepted status = %d, want 200", code)
	}
	g, ok = s.installationGrantFor(42)
	if !ok || g.Permissions["contents"] != "write" || g.Permissions["issues"] != "write" || len(g.Permissions) != 2 {
		t.Fatalf("grant after new_permissions_accepted = %+v (ok=%v)", g, ok)
	}
}

// TestInstallationWebhookUnsignedStoresNoGrant asserts the fail-closed
// signature check still guards the new state: an unsigned or badly signed
// delivery records nothing.
func TestInstallationWebhookUnsignedStoresNoGrant(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	s := newWebhookHub()
	body := installationPayload("new_permissions_accepted", map[string]string{"administration": "write"})

	if code := deliverInstallationWebhook(t, s, body, ""); code != http.StatusUnauthorized {
		t.Errorf("unsigned status = %d, want 401", code)
	}
	if code := deliverInstallationWebhook(t, s, body, signWebhook("wrong-secret", body)); code != http.StatusUnauthorized {
		t.Errorf("bad signature status = %d, want 401", code)
	}
	if g, ok := s.installationGrantFor(42); ok {
		t.Errorf("unverified delivery stored a grant: %+v", g)
	}
}

// TestInstallationWebhookCreatedStillQueuesConfig asserts recording the grant
// does not change the existing created/added path: with no matching hive the
// delivery is still kept for deferred heartbeat matching, and with a matching
// hive the app config is still queued for the spoke.
func TestInstallationWebhookCreatedStillQueuesConfig(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)

	for _, action := range []string{"created", "added"} {
		s := newWebhookHub()
		body := installationPayload(action, map[string]string{"contents": "read"})
		if code := deliverInstallationWebhook(t, s, body, signWebhook(secret, body)); code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", action, code)
		}
		s.pendingWebhooksMu.Lock()
		pw := s.pendingWebhooks["acme"]
		s.pendingWebhooksMu.Unlock()
		if pw == nil || pw.InstallationID != 42 || pw.AppID != 7 {
			t.Errorf("%s: pending webhook = %+v, want installation 42 app 7", action, pw)
		}

		s = newWebhookHub()
		s.registry.Hives = []RegistryEntry{{ID: "h1", Org: "acme", ClusterID: "hive-oke"}}
		s.clusters["hive-oke"] = ClusterConfig{ID: "hive-oke"}
		if code := deliverInstallationWebhook(t, s, body, signWebhook(secret, body)); code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", action, code)
		}
		s.pendingGitHubAppConfigsMu.Lock()
		cfg := s.pendingGitHubAppConfigs["h1"]
		s.pendingGitHubAppConfigsMu.Unlock()
		if cfg == nil || cfg.InstallationID != 42 || cfg.AppID != 7 {
			t.Errorf("%s: queued app config = %+v, want installation 42 app 7", action, cfg)
		}
	}
}

// TestInstallationWebhookSuspendAndDelete covers the lifecycle: suspend marks
// the grant, unsuspend clears the mark, deleted drops the entry.
func TestInstallationWebhookSuspendAndDelete(t *testing.T) {
	const secret = "s3cr3t"
	t.Setenv(webhookSecretEnvVar, secret)
	s := newWebhookHub()
	perms := map[string]string{"contents": "read"}

	for _, step := range []struct {
		action        string
		wantStored    bool
		wantSuspended bool
	}{
		{"created", true, false},
		{"suspend", true, true},
		{"unsuspend", true, false},
		{"deleted", false, false},
	} {
		body := installationPayload(step.action, perms)
		if code := deliverInstallationWebhook(t, s, body, signWebhook(secret, body)); code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", step.action, code)
		}
		g, ok := s.installationGrantFor(42)
		if ok != step.wantStored || g.Suspended != step.wantSuspended {
			t.Errorf("after %s: grant=%+v ok=%v, want stored=%v suspended=%v", step.action, g, ok, step.wantStored, step.wantSuspended)
		}
	}
}
