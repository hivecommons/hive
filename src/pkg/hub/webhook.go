package hub

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/github/replaycache"
)

const (
	webhookSecretEnvVar = "GITHUB_WEBHOOK_SECRET"
	webhookSecretPath   = "/data/saas/webhook-secret.key"
	webhookMaxBodyBytes = 256 * 1024
	webhookPushRetries  = 3
)

// Hub-side replay memory for GitHub deliveries (hivecommons/hive#29272).
//
// The hub mints a fresh relay signature (and so a fresh relay timestamp) on
// every relay, so the spoke's skew window and replay memory cannot bound a
// GitHub delivery replayed to the hub: once the spoke forgets the delivery
// ID, the next replay arrives freshly signed and is accepted again. The hub
// therefore remembers each delivery it has dispatched and drops a second
// arrival of it.
//
// The key is the SHA-256 of the raw body, not X-GitHub-Delivery: GitHub's
// X-Hub-Signature-256 covers only the body, so a replay with a rewritten
// delivery ID (or event name, or a re-cased signature hex) still verifies,
// and keying on any header would let that replay through. Distinct GitHub
// deliveries carry distinct bodies (each names its own object state), so two
// deliveries with different IDs still both process; a missing delivery
// header changes nothing.
//
// Trade-off with GitHub's redeliver flow and hub restarts: the memory is
// in-memory only and records a delivery only once its signature verifies and
// the hub dispatches it. A redelivery of something the hub never accepted
// (hub down, 5xx, signature secret mid-rotation) always processes, and a hub
// restart clears the memory, so recovery after an outage is unaffected. A
// redelivery of a delivery the hub DID accept is dropped for
// hubWebhookReplayTTL — one hour, long enough to turn an unbounded replay into
// at most one re-dispatch per captured delivery per hour, short enough that
// an operator re-sending a delivery a spoke missed only waits out the hour
// (the drop is logged with its delivery ID). When a burst exceeds
// hubWebhookReplayMax the oldest entry is evicted, which can only let a
// replay through, never reject a fresh delivery.
const (
	hubWebhookReplayTTL = time.Hour
	hubWebhookReplayMax = 16384
)

// hubWebhookReplayCache is the hub's GitHub-delivery memory, the shared
// replaycache.Cache (pkg/github/replaycache) the spoke also uses. The zero
// value is ready.
type hubWebhookReplayCache struct {
	seen replaycache.Cache
}

// firstDispatch records body as dispatched at now and reports whether it was
// new.
func (c *hubWebhookReplayCache) firstDispatch(body []byte, now time.Time) bool {
	sum := sha256.Sum256(body)
	return c.seen.FirstSeen(hex.EncodeToString(sum[:]), now, hubWebhookReplayTTL, hubWebhookReplayMax)
}

// hubDispatchedWebhookEvent reports whether handleGitHubWebhook acts on event,
// so only deliveries with an effect take a slot in the replay memory.
func hubDispatchedWebhookEvent(event string) bool {
	switch event {
	case "installation", "installation_repositories",
		"pull_request", "pull_request_review", "pull_request_review_comment", "check_suite", "check_run", "workflow_run", "workflow_job", "status", "issue_comment", "issues", "push":
		return true
	}
	return false
}

// webhookRetryDelay is the backoff between spoke config-push retries, and
// webhookPushTimeout bounds each push attempt. Both are vars (not consts) so
// tests can shorten them — a test that forces a connection-level failure would
// otherwise wait the full 30s timeout per retry (minutes total). Production
// keeps the defaults.
var (
	webhookRetryDelay  = 5 * time.Second
	webhookPushTimeout = 30 * time.Second
)

type installationEvent struct {
	Action       string `json:"action"`
	Installation struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
		AppID int64 `json:"app_id"`
		// Permissions maps a permission name to the access level the
		// installation granted ("read", "write" or "admin").
		Permissions map[string]string `json:"permissions"`
	} `json:"installation"`
	Repositories []struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
	} `json:"repositories"`
	RepositoriesAdded []struct {
		Name     string `json:"name"`
		FullName string `json:"full_name"`
	} `json:"repositories_added"`
}

func (s *HubServer) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	event := r.Header.Get("X-GitHub-Event")
	if event == "" {
		http.Error(w, `{"error":"missing X-GitHub-Event header"}`, http.StatusBadRequest)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, webhookMaxBodyBytes))
	if err != nil {
		http.Error(w, `{"error":"failed to read body"}`, http.StatusBadRequest)
		return
	}

	// SECURITY (F10, CWE-345): webhook signature verification FAILS CLOSED. A
	// forged installation.created event can queue an attacker-chosen GitHub
	// installation ID for a victim hive (adopted by the spoke via
	// nextInstallationID), silently breaking repo auth. Verification is therefore
	// unconditional: a missing/empty secret means we cannot authenticate the
	// sender, so the webhook is REJECTED rather than accepted unsigned. Operators
	// enable the webhook path by configuring GITHUB_WEBHOOK_SECRET (or
	// /data/saas/webhook-secret.key) with the same secret set on the GitHub App.
	secret := loadWebhookSecret()
	if secret == "" {
		const msg = "webhook rejected: no webhook secret configured (set GITHUB_WEBHOOK_SECRET to enable signed webhooks)"
		warned := false
		s.webhookNoSecretOnce.Do(func() {
			warned = true
			s.logger.Warn(msg)
		})
		if !warned {
			s.logger.Debug(msg)
		}
		http.Error(w, `{"error":"webhooks disabled: no secret configured"}`, http.StatusServiceUnavailable)
		return
	}
	sig := r.Header.Get("X-Hub-Signature-256")
	if !verifyWebhookSignature(body, sig, secret) {
		s.logger.Warn("webhook signature verification failed")
		http.Error(w, `{"error":"invalid signature"}`, http.StatusUnauthorized)
		return
	}

	// Recorded only after the signature verifies, so unsigned traffic cannot
	// fill or evict the memory (#29272).
	if hubDispatchedWebhookEvent(event) && !s.webhookDeliveriesSeen.firstDispatch(body, time.Now()) {
		s.logger.Info("dropping replayed webhook delivery", "event", event, "delivery", r.Header.Get("X-GitHub-Delivery"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"duplicate"}`))
		return
	}

	switch event {
	case "installation", "installation_repositories":
		s.handleInstallationEvent(body)
	case "pull_request", "pull_request_review", "pull_request_review_comment", "check_suite", "check_run", "workflow_run", "workflow_job", "status", "issue_comment", "issues", "push":
		s.relayWebhookToSpoke(event, r.Header, body)
	default:
		s.logger.Debug("ignoring webhook event", "event", event)
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// spokeWebhookPath is the spoke dashboard's GitHub webhook receiver. It is the
// same constant the hub's auth-check waves through (spokeWebhookRelayPath in
// saas_auth.go); keep them one value so a relay can never target a path the
// hosted Ingress gate turns into a login redirect (#13231).
const spokeWebhookPath = spokeWebhookRelayPath

// spokeWebhookRelayGuard refuses relay targets whose host is or resolves to a
// private/internal address. DashboardURL is self-reported by the spoke over
// the heartbeat, so without this any enrolled spoke could point the hub at a
// cluster-internal service or the cloud metadata endpoint and have the hub
// POST to it on every delivery for that spoke's repos. Same guard and same
// test seam as the hive config proxy (hiveConfigSSRFGuard).
var spokeWebhookRelayGuard = isPrivateURL

// spokeWebhookRelayClient never follows redirects: a public DashboardURL that
// answers 30x to an internal host would otherwise re-open the SSRF the guard
// above closes. The spoke receiver is a fixed path, so a redirect is never
// legitimate here.
//
// Its transport dials only an address spokeWebhookRelayGuard passed, so a
// DashboardURL whose name rebinds between the guard and the dial is refused
// instead of reached (#18992).
var spokeWebhookRelayClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: pinnedFetchTransport(func(ctx context.Context, rawURL string) bool {
		return spokeWebhookRelayGuard(ctx, rawURL)
	}),
}

// relayWebhookToSpoke forwards a verified PR-shaped delivery, byte for byte
// and with its original signature, to the hive that manages the repository so
// the spoke can invalidate its cached PR state (hivecommons/hive#11177). A
// self-hosted spoke re-verifies X-Hub-Signature-256 with its own copy of the
// App webhook secret; a hosted spoke never holds that secret, so the hub also
// signs each relay with the target hive's own relay key
// (signWebhookRelayHeaders) and the spoke verifies that instead.
// Best effort and asynchronous: GitHub's delivery must not wait on a spoke.
func (s *HubServer) relayWebhookToSpoke(event string, header http.Header, body []byte) {
	var evt struct {
		Repository struct {
			Name     string `json:"name"`
			FullName string `json:"full_name"`
			Owner    struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &evt); err != nil || evt.Repository.FullName == "" {
		s.logger.Debug("ignoring webhook without repository", "event", event)
		return
	}
	org := evt.Repository.Owner.Login
	if org == "" {
		org, _, _ = strings.Cut(evt.Repository.FullName, "/")
	}
	repos := []string{evt.Repository.FullName}
	if evt.Repository.Name != "" {
		repos = append(repos, evt.Repository.Name)
	}
	hives := s.findHivesByOrgRepos(org, repos)
	if len(hives) == 0 {
		s.logger.Debug("ignoring webhook for unmanaged repository", "event", event, "repo", evt.Repository.FullName)
		return
	}
	type relayTarget struct {
		hiveID, dashboardURL string
		eventBound           bool
	}
	targets := make([]relayTarget, 0, len(hives))
	skipped := 0
	s.mu.RLock()
	for _, h := range hives {
		if h.DashboardURL == "" {
			skipped++
			continue
		}
		targets = append(targets, relayTarget{h.ID, h.DashboardURL, h.WebhookRelayEventBound})
	}
	s.mu.RUnlock()
	if skipped > 0 {
		s.logger.Debug("skipping webhook relay to hives without a dashboard URL", "event", event, "skipped", skipped)
	}
	forward := http.Header{}
	for _, h := range []string{"X-GitHub-Event", "X-GitHub-Delivery", "X-GitHub-Hook-ID", "X-Hub-Signature-256", "Content-Type"} {
		if v := header.Get(h); v != "" {
			forward.Set(h, v)
		}
	}
	delivery := header.Get("X-GitHub-Delivery")
	for _, t := range targets {
		hiveID, dashboardURL := t.hiveID, t.dashboardURL
		spokeURL := strings.TrimRight(dashboardURL, "/") + spokeWebhookPath
		relayKey := webhookRelayKeyForHive(hiveID)
		s.logger.Info("relaying webhook to spoke", "hive_id", hiveID, "spoke_url", spokeURL, "event", event, "delivery", delivery, "relay_signed", relayKey != "")
		payload := append([]byte(nil), body...)
		hdr := forward.Clone()
		if relayKey != "" {
			signWebhookRelayHeaders(hdr, relayKey, time.Now(), delivery, relayEventForMAC(event, t.eventBound), payload)
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), webhookPushTimeout)
			defer cancel()
			if spokeWebhookRelayGuard(ctx, dashboardURL) {
				s.logger.Warn("refusing webhook relay: spoke dashboard URL is private or unresolvable", "hive_id", hiveID, "event", event)
				return
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, spokeURL, bytes.NewReader(payload))
			if err != nil {
				s.logger.Warn("failed to build spoke webhook relay request", "hive_id", hiveID, "error", err)
				return
			}
			req.Header = hdr
			resp, err := spokeWebhookRelayClient.Do(req)
			if err != nil {
				s.logger.Warn("spoke webhook relay failed", "hive_id", hiveID, "event", event, "error", err)
				return
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode >= http.StatusBadRequest {
				s.logger.Warn("spoke rejected webhook relay", "hive_id", hiveID, "event", event, "status", resp.StatusCode)
			}
		}()
	}
}

func (s *HubServer) handleInstallationEvent(body []byte) {
	var evt installationEvent
	if err := json.Unmarshal(body, &evt); err != nil {
		s.logger.Warn("failed to parse installation event", "error", err)
		return
	}

	s.recordInstallationGrant(&evt)

	if evt.Action != "created" && evt.Action != "added" {
		s.logger.Debug("ignoring installation event", "action", evt.Action)
		return
	}

	org := evt.Installation.Account.Login
	installationID := evt.Installation.ID
	appID := evt.Installation.AppID

	repos := make([]string, 0, len(evt.Repositories)+len(evt.RepositoriesAdded))
	for _, r := range evt.Repositories {
		repos = append(repos, r.Name)
	}
	for _, r := range evt.RepositoriesAdded {
		repos = append(repos, r.Name)
	}

	s.logger.Info("github app installation detected",
		"action", evt.Action,
		"org", org,
		"installation_id", installationID,
		"app_id", appID,
		"repos", repos,
	)

	// 1. Check for a spoke that recently signaled it's waiting for a GitHub App install.
	hive := s.findHiveByPendingInstall(org)

	// 2. Fall back to repo-name matching for hives that were already registered.
	if hive == nil {
		hive = s.findHiveByOrgRepos(org, repos)
	}

	// 3. No match yet — store the webhook for deferred heartbeat matching.
	if hive == nil {
		s.storePendingWebhook(org, appID, installationID)
		s.logger.Info("no matching hive found, storing webhook for deferred heartbeat matching",
			"org", org,
			"installation_id", installationID,
		)
		return
	}

	privateKey := s.loadAppPrivateKey(hive)

	s.logger.Info("storing github app config for heartbeat delivery",
		"hive_id", hive.ID,
		"installation_id", installationID,
		"match_method", func() string {
			if hive.PendingGitHubAppInstall {
				return "pending-install-heartbeat"
			}
			return "org-repo-match"
		}(),
	)

	s.storePendingGitHubAppConfig(hive.ID, &HeartbeatGitHubAppConfig{
		AppID:          appID,
		InstallationID: installationID,
		PrivateKey:     privateKey,
	})
}

func (s *HubServer) findHiveByOrgRepos(org string, repos []string) *RegistryEntry {
	if hives := s.findHivesByOrgRepos(org, repos); len(hives) > 0 {
		return hives[0]
	}
	return nil
}

// findHivesByOrgRepos returns every hive in org tracking one of repos, in
// registry order. When repos is empty it falls back to every hive in the org.
func (s *HubServer) findHivesByOrgRepos(org string, repos []string) []*RegistryEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()

	repoSet := make(map[string]bool, len(repos))
	for _, r := range repos {
		repoSet[strings.ToLower(r)] = true
	}

	var matches, orgMatches []*RegistryEntry
	for i := range s.registry.Hives {
		h := &s.registry.Hives[i]
		if !strings.EqualFold(h.Org, org) {
			continue
		}
		orgMatches = append(orgMatches, h)
		if repoSet[strings.ToLower(h.PrimaryRepo)] {
			matches = append(matches, h)
			continue
		}
		for _, hiveRepo := range h.Repos {
			if repoSet[strings.ToLower(hiveRepo)] {
				matches = append(matches, h)
				break
			}
		}
	}
	if len(repos) == 0 {
		return orgMatches
	}
	return matches
}

func (s *HubServer) pushGitHubConfigToSpoke(hive *RegistryEntry, appID, installationID int64) {
	privateKey := s.loadAppPrivateKey(hive)
	if privateKey == "" {
		s.logger.Warn("could not load app private key for spoke push", "hive_id", hive.ID)
	}

	payload := map[string]interface{}{
		"app_id":          appID,
		"installation_id": installationID,
	}
	if privateKey != "" {
		payload["private_key"] = privateKey
	}

	body, err := json.Marshal(payload)
	if err != nil {
		s.logger.Error("failed to marshal config payload", "error", err)
		return
	}

	spokeURL := strings.TrimRight(hive.DashboardURL, "/") + "/api/config/github"
	authToken := s.loadSpokeAuthToken(hive)

	var lastErr error
	for attempt := 1; attempt <= webhookPushRetries; attempt++ {
		if attempt > 1 {
			s.logger.Info("retrying spoke config push", "hive_id", hive.ID, "attempt", attempt)
			time.Sleep(webhookRetryDelay)
		}

		ctx, cancel := context.WithTimeout(context.Background(), webhookPushTimeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, spokeURL, bytes.NewReader(body))
		if err != nil {
			cancel()
			s.logger.Error("failed to create spoke request", "error", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if authToken != "" {
			req.Header.Set("Authorization", "Bearer "+authToken)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			lastErr = err
			s.logger.Warn("spoke config push failed", "hive_id", hive.ID, "attempt", attempt, "error", err)
			continue
		}

		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		cancel()

		if resp.StatusCode >= http.StatusBadRequest {
			s.logger.Error("spoke rejected config push",
				"hive_id", hive.ID,
				"status", resp.StatusCode,
				"body", string(respBody),
			)
			return
		}

		s.logger.Info("github app config pushed to spoke",
			"hive_id", hive.ID,
			"status", resp.StatusCode,
			"response", string(respBody),
		)
		return
	}

	s.logger.Error("spoke config push failed after retries",
		"hive_id", hive.ID,
		"attempts", webhookPushRetries,
		"last_error", lastErr,
	)
}

const sharedKeyNamespace = "hive-shared"

const sharedKeySecretName = "hive-app-key"

func (s *HubServer) loadAppPrivateKey(hive *RegistryEntry) string {
	clusterID := hive.ClusterID
	if clusterID == "" {
		clusterID = "hive-oke"
	}

	cluster, ok := s.clusters[clusterID]
	if !ok {
		s.logger.Warn("cluster not found for key lookup", "cluster_id", clusterID)
		return ""
	}

	// HONOUR THE HIVE'S OWN ELECTED FORGE, not just its cluster.
	//
	// This function used to resolve identity from cluster config alone: it
	// received the hive and never read its recorded host. That made a hive's own
	// intent structurally unreachable from the decision, and on 2026-07-31 it
	// overwrote a correctly-repaired torch-spyre six seconds after boot with the
	// cluster's GHE App key.
	//
	// When the hive has elected a forge its cluster does not default to, the
	// cluster's key is the WRONG key by construction — it belongs to an App
	// registered on the other GitHub. Prefer the key of the App this hive should
	// actually authenticate as, looked up by app_id across the fleet's keys.
	if identity := ResolveHiveIdentityInFleet(loadSaaSHive(hive.ID), &cluster, s.forgeAppsAcrossFleet()); identity.FromHiveIntent && identity.AppID != 0 {
		if k, found := s.appKeysByAppID()[identity.AppID]; found && k.PrivateKey != "" {
			s.logger.Info("app key follows the hive's elected forge, not the cluster default",
				"hive_id", hive.ID, "cluster_id", clusterID,
				"forge", identity.Forge, "app_id", identity.AppID)
			return k.PrivateKey
		}
		// No key for the elected App. Deliberately fall through to the cluster
		// key rather than returning "": an empty key is treated as "leave the
		// spoke's key alone" downstream, and that is strictly safer than
		// silently handing over a key from the wrong forge — but it is also not
		// a repair, so say so.
		s.logger.Warn("hive elected a forge whose app key the hub does not hold",
			"hive_id", hive.ID, "forge", identity.Forge, "app_id", identity.AppID)
		return ""
	}

	// First: check the hive's own secret (already configured hives).
	ns := "hive-hosted-" + hive.ID
	out, err := kubectlForCluster(&cluster, "get", "secret", "hive-secrets", "-n", ns,
		"-o", "jsonpath={.data.gh-app-key\\.pem}").Output()
	if err == nil && len(out) > 0 {
		if decoded, decErr := base64Decode(string(out)); decErr == nil && strings.HasPrefix(strings.TrimSpace(decoded), "-----BEGIN") {
			return decoded
		}
	}

	// Fallback: read from the shared namespace (cluster-scoped, independent of any hive).
	out, err = kubectlForCluster(&cluster, "get", "secret", sharedKeySecretName, "-n", sharedKeyNamespace,
		"-o", "jsonpath={.data.gh-app-key\\.pem}").Output()
	if err != nil || len(out) == 0 {
		s.logger.Warn("app key not found in shared namespace", "cluster_id", clusterID, "namespace", sharedKeyNamespace)
		return ""
	}

	decoded, err := base64Decode(string(out))
	if err != nil {
		s.logger.Warn("failed to decode app key from shared secret", "error", err)
		return ""
	}
	return decoded
}

// spokeAuthTokenLoadTimeout bounds the kubectl secret read on the auth-check
// request path, so a hung kubectl can never hold a signed-in request until
// nginx gives up with a 504.
const spokeAuthTokenLoadTimeout = 5 * time.Second

func (s *HubServer) loadSpokeAuthToken(hive *RegistryEntry) string {
	ns := "hive-hosted-" + hive.ID
	clusterID := hive.ClusterID
	if clusterID == "" {
		clusterID = "hive-oke"
	}

	cluster, ok := s.clusters[clusterID]
	if !ok {
		return ""
	}

	ctx, cancel := context.WithTimeout(context.Background(), spokeAuthTokenLoadTimeout)
	defer cancel()
	out, err := kubectlForClusterContext(ctx, &cluster, "get", "secret", "hive-secrets", "-n", ns,
		"-o", "jsonpath={.data.dashboard-token}").Output()
	if err != nil {
		s.logger.Warn("spoke auth token load failed", "hive", hive.ID, "cluster_id", clusterID, "error", err)
		return ""
	}
	if len(out) == 0 {
		return ""
	}

	decoded, err := base64Decode(string(out))
	if err != nil {
		return ""
	}
	return decoded
}

func loadWebhookSecret() string {
	if s := os.Getenv(webhookSecretEnvVar); s != "" {
		return s
	}
	if data, err := os.ReadFile(webhookSecretPath); err == nil {
		return strings.TrimSpace(string(data))
	}
	return ""
}

func verifyWebhookSignature(payload []byte, signature, secret string) bool {
	if !strings.HasPrefix(signature, "sha256=") {
		return false
	}
	sig, err := hex.DecodeString(strings.TrimPrefix(signature, "sha256="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expected := mac.Sum(nil)
	return hmac.Equal(sig, expected)
}

const pendingWebhookExpiry = 5 * time.Minute

type pendingWebhookEntry struct {
	Org            string
	AppID          int64
	InstallationID int64
	ReceivedAt     time.Time
}

func (s *HubServer) storePendingWebhook(org string, appID, installationID int64) {
	s.pendingWebhooksMu.Lock()
	defer s.pendingWebhooksMu.Unlock()
	s.pendingWebhooks[strings.ToLower(org)] = &pendingWebhookEntry{
		Org:            org,
		AppID:          appID,
		InstallationID: installationID,
		ReceivedAt:     time.Now(),
	}
}

func (s *HubServer) findHiveByPendingInstall(org string) *RegistryEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.registry.Hives {
		h := &s.registry.Hives[i]
		if !h.PendingGitHubAppInstall {
			continue
		}
		if strings.EqualFold(h.Org, org) {
			return h
		}
	}
	return nil
}

func (s *HubServer) checkPendingWebhookMatch(org, hiveID string) {
	s.pendingWebhooksMu.Lock()
	key := strings.ToLower(org)
	pw, ok := s.pendingWebhooks[key]
	if !ok {
		s.pendingWebhooksMu.Unlock()
		return
	}
	delete(s.pendingWebhooks, key)
	s.pendingWebhooksMu.Unlock()

	if age := time.Since(pw.ReceivedAt); age > pendingWebhookExpiry {
		s.logger.Warn("dropping expired pending webhook",
			"hive_id", hiveID,
			"org", pw.Org,
			"installation_id", pw.InstallationID,
			"age", age.Round(time.Second),
		)
		globalHubRequestMetrics().recordPendingWebhookDrop(context.Background(), hubPendingDropExpired)
		return
	}

	s.mu.RLock()
	var hive *RegistryEntry
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == hiveID {
			hive = &s.registry.Hives[i]
			break
		}
	}
	s.mu.RUnlock()

	if hive == nil {
		s.logger.Warn("pending webhook matched but hive not found",
			"hive_id", hiveID, "org", pw.Org, "installation_id", pw.InstallationID)
		globalHubRequestMetrics().recordPendingWebhookDrop(context.Background(), hubPendingDropNoHive)
		return
	}

	privateKey := s.loadAppPrivateKey(hive)

	s.logger.Info("pending webhook matched via heartbeat, storing for heartbeat delivery",
		"hive_id", hiveID,
		"org", org,
		"installation_id", pw.InstallationID,
	)

	s.storePendingGitHubAppConfig(hiveID, &HeartbeatGitHubAppConfig{
		AppID:          pw.AppID,
		InstallationID: pw.InstallationID,
		PrivateKey:     privateKey,
	})
}

// installationGrant is what one GitHub App installation has granted, as last
// reported by a verified installation webhook. Later fleet steps (#22480)
// compare it with the permissions the App asks for.
type installationGrant struct {
	InstallationID int64             `json:"installation_id"`
	Account        string            `json:"account"`
	AppID          int64             `json:"app_id"`
	Permissions    map[string]string `json:"permissions"`
	Suspended      bool              `json:"suspended,omitempty"`
	UpdatedAt      time.Time         `json:"updated_at"`
}

// recordInstallationGrant updates installationGrants from a verified
// installation event. created, unsuspend and new_permissions_accepted store
// the installation's current grant; suspend stores it marked suspended;
// deleted drops it. Other actions (including installation_repositories added/removed) leave
// the record alone.
func (s *HubServer) recordInstallationGrant(evt *installationEvent) {
	id := evt.Installation.ID
	if id == 0 {
		return
	}
	s.installationGrantsMu.Lock()
	defer s.installationGrantsMu.Unlock()
	switch evt.Action {
	case "created", "unsuspend", "new_permissions_accepted", "suspend":
		if s.installationGrants == nil {
			s.installationGrants = make(map[int64]*installationGrant)
		}
		perms := make(map[string]string, len(evt.Installation.Permissions))
		for k, v := range evt.Installation.Permissions {
			perms[k] = v
		}
		s.installationGrants[id] = &installationGrant{
			InstallationID: id,
			Account:        evt.Installation.Account.Login,
			AppID:          evt.Installation.AppID,
			Permissions:    perms,
			Suspended:      evt.Action == "suspend",
			UpdatedAt:      time.Now(),
		}
		s.logger.Info("recorded github app installation grant",
			"action", evt.Action,
			"installation_id", id,
			"account", evt.Installation.Account.Login,
			"app_id", evt.Installation.AppID,
			"permissions", len(perms),
		)
	case "deleted":
		delete(s.installationGrants, id)
	}
}

// installationGrantFor returns a copy of the recorded grant for an
// installation, or false when none is recorded.
func (s *HubServer) installationGrantFor(id int64) (installationGrant, bool) {
	s.installationGrantsMu.Lock()
	defer s.installationGrantsMu.Unlock()
	g, ok := s.installationGrants[id]
	if !ok {
		return installationGrant{}, false
	}
	out := *g
	out.Permissions = make(map[string]string, len(g.Permissions))
	for k, v := range g.Permissions {
		out.Permissions[k] = v
	}
	return out, true
}
