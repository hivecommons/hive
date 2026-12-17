package hub

// Self-service (byo-) hive registration API (#18060, step 3 of the RFC; the
// store it writes to is selfservice_registry.go, the bearer check is in
// hub_keys.go, and the credential fence is heartbeat_selfservice_fence.go).
//
// A signed-in hub user registers a hive they run on their own infrastructure,
// proves they administer every repo it will work on with THEIR OWN stored
// GitHub token (or, where that token cannot see the role, through a hub GitHub
// App installed on the repo, selfservice_app_proof.go), and receives a random
// heartbeat key exactly once. They can list
// their own entries, rotate a key, and revoke a hive; a hub admin can revoke
// anyone's. The whole family sits behind HIVE_HUB_SELFSERVICE_REGISTRATION
// (default off) and answers 404 when the flag is off so a hub that does not
// offer self-service does not advertise the routes. GET /status is the one
// exception: it always answers so the dashboard can decide whether the
// Register button opens the form or the self-hosting guide.
//
// Invariants:
//   - Every ID this file produces starts with SelfServiceHiveIDPrefix and is
//     built as byo-<github login>--<name>; nothing a caller sends can escape it,
//     and no two (login, name) pairs produce the same ID (#18166).
//   - The raw key is in the 201 and the rotate body and nowhere else: not in
//     the list route, not in a log line, not on disk (only its hash is).
//   - HIVE_HUB_SECRET is never consulted here and never appears in a response.
//   - A caller learns nothing about another user's hive: wrong owner is 404,
//     the same answer as a hive that does not exist.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

const (
	// selfServiceRegistrationEnv turns the registration API on. Off by default:
	// a hub that does not want to list owner-run hives never exposes it.
	selfServiceRegistrationEnv = "HIVE_HUB_SELFSERVICE_REGISTRATION"
	// selfServiceMaxPerUserEnv caps how many byo- hives one user may register.
	selfServiceMaxPerUserEnv     = "HIVE_HUB_SELFSERVICE_MAX_PER_USER"
	selfServiceMaxPerUserDefault = 5
	// selfServiceExpiryEnv is how long a registered hive may go without an
	// accepted heartbeat before the expiry sweep (selfservice_expiry.go)
	// removes it. Read here so the status route can tell the form the window.
	selfServiceExpiryEnv     = "HIVE_HUB_SELFSERVICE_EXPIRY"
	selfServiceExpiryDefault = 24 * time.Hour

	// selfServiceMaxRequestBody is the floor for a registration body; the
	// largest legal body at the default repo cap is far under this.
	// selfServiceRequestBodyLimit raises it when the cap is configured higher.
	selfServiceMaxRequestBody = 64 << 10
	// selfServiceRequestBodyPerRepo is the body budget allowed per repo ref
	// above the floor (an owner/name ref is at most ~140 bytes, plus JSON).
	selfServiceRequestBodyPerRepo = 256
	// selfServiceMaxReposEnv sets how many repos one registration may list
	// (#18642). Each repo is one GitHub ownership call, so the value is also a
	// bound on the calls one request can trigger.
	selfServiceMaxReposEnv = "HIVE_HUB_SELFSERVICE_MAX_REPOS"
	// selfServiceMaxReposDefault is the cap when the env is unset; it is the
	// previous fixed cap, so behaviour does not change until an operator
	// raises it.
	selfServiceMaxReposDefault = 20
	// selfServiceMaxReposCeiling clamps a configured cap so a typo cannot turn
	// one request into thousands of GitHub calls.
	selfServiceMaxReposCeiling = 500
	// selfServiceGitHubAPIBase is the production API the ownership proof
	// calls; tests point selfServiceOwnershipChecker.apiBase at a stub.
	selfServiceGitHubAPIBase = "https://api.github.com"
	// selfServiceOwnershipErrorBodyLimit bounds how much of a GitHub error body
	// is read before it is discarded. The body is never logged or returned.
	selfServiceOwnershipErrorBodyLimit = 512

	// selfServiceDashboardURLScheme is the only scheme a dashboard_url may use.
	selfServiceDashboardURLScheme = "https"

	// selfServiceIDSeparator joins the GitHub login and the hive name in a
	// byo- ID. A single '-' was ambiguous because logins contain hyphens
	// (login a-b + name c and login a + name b-c both gave byo-a-b-c, #18166).
	// GitHub logins never contain "--" and never end in '-', so the first "--"
	// after the prefix is always the boundary; selfServiceBuildID refuses a
	// login that breaks either rule rather than mint an ambiguous ID.
	selfServiceIDSeparator = "--"
)

// selfServiceReservedNamePrefixes are hive ID namespaces a self-service name
// may not borrow. The final ID is always byo-<login>--<name>, so none of these
// could become the ID's prefix; refusing them in the NAME keeps a registration
// from reading like a hosted hive in the dashboard (byo-alice--hosted-prod).
var selfServiceReservedNamePrefixes = []string{"hosted-", "saas-", SelfServiceHiveIDPrefix}

// selfServiceRefusalReasons are the audit-log reason values for
// selfservice_hive_refused.
const (
	selfServiceRefusedInvalidName    = "invalid_name"
	selfServiceRefusedInvalidLogin   = "invalid_login"
	selfServiceRefusedReservedPrefix = "reserved_prefix"
	selfServiceRefusedDuplicateID    = "duplicate_id"
	selfServiceRefusedInvalidRepos   = "invalid_repos"
	selfServiceRefusedInvalidURL     = "invalid_dashboard_url"
	selfServiceRefusedInvalidUpdate  = "invalid_update"
	selfServiceRefusedCap            = "per_user_cap"
	selfServiceRefusedNoToken        = "no_github_token"
	selfServiceRefusedNotAdmin       = "not_repo_admin"
	selfServiceRefusedUnverifiable   = "admin_unverifiable"
	selfServiceRefusedNoGitHubLogin  = "no_github_login"
	selfServiceRefusedOwnershipError = "ownership_check_error"
)

// selfServiceRegistrationEnabled reads the feature flag on every call so an
// operator can flip it without a restart of their test harness; the hub is
// env-configured and reads it at request time like the other hub toggles.
func selfServiceRegistrationEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(selfServiceRegistrationEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func selfServiceMaxPerUser() int {
	return positiveIntEnv(selfServiceMaxPerUserEnv, selfServiceMaxPerUserDefault)
}

func selfServiceExpiry() time.Duration {
	return durationEnv(selfServiceExpiryEnv, selfServiceExpiryDefault)
}

// selfServiceMaxRepos is how many repos one registration may list. Read per
// request like the other self-service limits; advertised by GET /api/hub/v1.
func selfServiceMaxRepos() int {
	return min(positiveIntEnv(selfServiceMaxReposEnv, selfServiceMaxReposDefault), selfServiceMaxReposCeiling)
}

// selfServiceRequestBodyLimit bounds a registration body so the largest legal
// body at the configured repo cap still fits.
func selfServiceRequestBodyLimit() int64 {
	floor := int64(selfServiceMaxRequestBody)
	perRepo := int64(selfServiceRequestBodyPerRepo)
	maxRepos := int64(selfServiceMaxRepos())
	limit := maxRepos*perRepo + floor
	if limit < floor {
		limit = floor
	}
	return limit
}

// selfServiceOwnershipChecker asks GitHub whether a token's user administers
// a repo. It is a struct rather than a function so the production instance can
// own its SSRF-guarded client while a test substitutes an httptest server.
type selfServiceOwnershipChecker struct {
	apiBase string
	client  *http.Client
}

func defaultSelfServiceOwnershipChecker() *selfServiceOwnershipChecker {
	return &selfServiceOwnershipChecker{apiBase: selfServiceGitHubAPIBase, client: liteRepoAccessHTTPClient()}
}

// ownershipChecker returns the injected checker or the production default.
func (s *HubServer) ownershipChecker() *selfServiceOwnershipChecker {
	if s != nil && s.selfServiceOwnership != nil {
		return s.selfServiceOwnership
	}
	return defaultSelfServiceOwnershipChecker()
}

// selfServiceRepoAdminResult is what one read-only ownership call learned.
// repoAdmin uses only admin; the github-user-token proof
// (selfservice_v1_proof.go) uses the rest to say why a proof failed.
type selfServiceRepoAdminResult struct {
	// status is GitHub's HTTP status for GET /repos/{owner}/{repo}.
	status int
	admin  bool
	// permissionsReported is false when GitHub answered 200 without a
	// permissions object, which is how an org restricting the token's access
	// shows up: the repo is visible, the caller's role is not.
	permissionsReported bool
	// ssoRequired is set when GitHub answered 403 with an X-GitHub-SSO
	// header: the token is not authorized for the org's SAML single sign-on.
	ssoRequired bool
	// scopes are the classic OAuth scopes GitHub reported for the token;
	// scopesKnown is false when GitHub sent no X-OAuth-Scopes header (a
	// fine-grained token or a GitHub App token).
	scopes      []string
	scopesKnown bool
}

// repoAdminDetail is repoAdmin with the detail a clear refusal needs. A 401,
// 403 or 404 is a result, not an error; any other non-2xx is an error.
func (c *selfServiceOwnershipChecker) repoAdminDetail(ctx context.Context, token, owner, repo string) (selfServiceRepoAdminResult, error) {
	var res selfServiceRepoAdminResult
	u, err := url.JoinPath(c.apiBase, "repos", owner, repo)
	if err != nil {
		return res, fmt.Errorf("build GitHub repo URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return res, fmt.Errorf("build GitHub ownership check: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.client.Do(req)
	if err != nil {
		return res, fmt.Errorf("GitHub ownership check failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	res.status = resp.StatusCode
	res.scopes, res.scopesKnown = selfServiceTokenScopes(resp.Header)
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		res.ssoRequired = resp.StatusCode == http.StatusForbidden && strings.TrimSpace(resp.Header.Get("X-GitHub-SSO")) != ""
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, selfServiceOwnershipErrorBodyLimit))
		return res, nil
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, selfServiceOwnershipErrorBodyLimit))
		return res, fmt.Errorf("GitHub ownership check returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		Permissions *struct {
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return res, fmt.Errorf("decode GitHub ownership check: %w", err)
	}
	if payload.Permissions != nil {
		res.permissionsReported = true
		res.admin = payload.Permissions.Admin
	}
	return res, nil
}

// selfServiceTokenScopes reads GitHub's X-OAuth-Scopes header. known is false
// when the header is absent (fine-grained and App tokens carry no scopes).
func selfServiceTokenScopes(h http.Header) (scopes []string, known bool) {
	values, known := h[http.CanonicalHeaderKey("X-OAuth-Scopes")]
	if !known {
		return nil, false
	}
	scopes = []string{}
	for _, v := range values {
		for _, scope := range strings.Split(v, ",") {
			if scope = strings.TrimSpace(scope); scope != "" {
				scopes = append(scopes, scope)
			}
		}
	}
	return scopes, true
}

// selfServiceRegisterRequest is the body of POST /api/hub/selfservice/hives.
type selfServiceRegisterRequest struct {
	Name         string   `json:"name"`
	Org          string   `json:"org"`
	Repos        []string `json:"repos"`
	DashboardURL string   `json:"dashboard_url"`
	// IsPublic is the public-directory choice. Nil (omitted) means public,
	// matching hosted registration; an explicit false registers private
	// (#23411).
	IsPublic *bool `json:"is_public,omitempty"`
}

// selfServiceHiveView is what the API shows about a registration. It is built
// from SelfServiceHive by hand so a future field on the stored record (a hash,
// a key) can never leak by default.
type selfServiceHiveView struct {
	ID                      string    `json:"id"`
	Owner                   string    `json:"owner"`
	Org                     string    `json:"org,omitempty"`
	Repos                   []string  `json:"repos,omitempty"`
	DashboardURL            string    `json:"dashboard_url,omitempty"`
	IsPublic                *bool     `json:"is_public,omitempty"`
	CreatedAt               time.Time `json:"created_at"`
	OwnershipCheckedAt      time.Time `json:"ownership_checked_at,omitempty"`
	LastAcceptedHeartbeatAt time.Time `json:"last_accepted_heartbeat_at,omitempty"`
	// Online mirrors the registry entry the hive's heartbeats create; false
	// until the first accepted heartbeat.
	Online bool `json:"online"`
	// PendingActions summarizes the owner-queued management actions (#24791)
	// so My Hives can show what is waiting for the next heartbeat and what
	// has already been delivered. Oldest first.
	PendingActions []selfServiceOwnerActionView `json:"pending_actions,omitempty"`
	// Build is what the hive's latest heartbeat says about the build it runs
	// and its upgrade state (#24914); nil until the first heartbeat.
	Build *selfServiceBuildView `json:"build,omitempty"`
}

// selfServiceOwnerActionView is what the API shows about one owner-queued
// management action. Built by hand like the rest of the view, so a future
// field on the stored record can never leak by default.
type selfServiceOwnerActionView struct {
	ID          string          `json:"id"`
	Kind        OwnerActionKind `json:"kind"`
	RequestedBy string          `json:"requested_by"`
	RequestedAt string          `json:"requested_at"`
	// Acknowledged flips when the spoke's heartbeat has taken the action
	// (delivery is at most once); it stays false while the action is queued
	// and waiting.
	Acknowledged bool `json:"acknowledged"`
	// Result is the spoke's reported outcome: "ok", "rejected" or
	// "failed: <reason>"; empty until the spoke reports.
	Result      string `json:"result,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
}

// selfServiceKeySnippets are copy-paste deployment stubs for a self-hosted
// spoke. The heartbeat bearer and hub verification key are returned only in
// the response; the templates themselves carry only the variable names.
type selfServiceKeySnippets struct {
	DockerCompose string `json:"docker_compose"`
	Podman        string `json:"podman"`
	Kubernetes    string `json:"kubernetes"`
}

// selfServiceSpokeImage is the image the snippets reference.
const selfServiceSpokeImage = "ghcr.io/hivecommons/hive:stable"

func (s *HubServer) selfServiceSnippets(hubURL, hiveID, rawKey string) selfServiceKeySnippets {
	publicKey := ssoPublicKeyFromSeed(s.ssoSigningSeedForHive(hiveID, time.Now()))
	compose := fmt.Sprintf(`services:
  hive:
    image: %s
    environment:
      HIVE_HUB_URL: %q
      HIVE_ID: %q
      HIVE_HEARTBEAT_KEY: %q
      HIVE_SSO_PUBLIC_KEY: %q
`, selfServiceSpokeImage, hubURL, hiveID, rawKey, publicKey)
	podman := fmt.Sprintf("podman run -d --name hive \\\n  -e HIVE_HUB_URL=%q \\\n  -e HIVE_ID=%q \\\n  -e HIVE_HEARTBEAT_KEY=%q \\\n  -e HIVE_SSO_PUBLIC_KEY=%q \\\n  %s\n", hubURL, hiveID, rawKey, publicKey, selfServiceSpokeImage)
	k8s := fmt.Sprintf(`apiVersion: v1
kind: Secret
metadata:
  name: hive-hub-credentials
type: Opaque
stringData:
  HIVE_HUB_URL: %q
  HIVE_ID: %q
  HIVE_HEARTBEAT_KEY: %q
  HIVE_SSO_PUBLIC_KEY: %q
`, hubURL, hiveID, rawKey, publicKey)
	return selfServiceKeySnippets{DockerCompose: compose, Podman: podman, Kubernetes: k8s}
}

func selfServiceView(h SelfServiceHive, online bool) selfServiceHiveView {
	return selfServiceHiveView{
		ID: h.ID, Owner: h.Owner, Org: h.Org, Repos: h.Repos, DashboardURL: h.DashboardURL, IsPublic: h.IsPublic,
		CreatedAt: h.CreatedAt, OwnershipCheckedAt: h.OwnershipCheckedAt,
		LastAcceptedHeartbeatAt: h.LastAcceptedHeartbeatAt, Online: online,
		PendingActions: selfServiceOwnerActionViews(h.PendingOwnerActions),
	}
}

// selfServiceOwnerActionViews projects the stored action map into the API
// view, oldest first, so the UI can name the action the next heartbeat will
// deliver. RequestedAt is RFC3339 UTC, which sorts chronologically as text;
// a malformed stamp sorts last rather than blocking the projection.
func selfServiceOwnerActionViews(m map[string]*PendingOwnerAction) []selfServiceOwnerActionView {
	if len(m) == 0 {
		return nil
	}
	out := make([]selfServiceOwnerActionView, 0, len(m))
	for _, a := range m {
		if a == nil {
			continue
		}
		out = append(out, selfServiceOwnerActionView{
			ID: a.ID, Kind: a.Kind, RequestedBy: a.RequestedBy, RequestedAt: a.RequestedAt, Acknowledged: a.Acknowledged,
			Result: a.Result, CompletedAt: a.CompletedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RequestedAt < out[j].RequestedAt })
	return out
}

// selfServiceOwns reports whether login is the owner of h. Both sides are
// canonicalized so a bare login and its github: form compare equal.
func selfServiceOwns(h SelfServiceHive, login string) bool {
	return login != "" && canonicalizeLegacy(h.Owner) == canonicalizeLegacy(login)
}

// toggleSelfServiceVisibility persists a self-service hive owner's
// public-directory choice and applies it to the live registry entry, the
// self-service counterpart of handleToggleVisibility for hosted hives
// (#23411). The stored choice is authoritative at heartbeat ingest; the
// push to the spoke is best-effort, as there.
func (s *HubServer) toggleSelfServiceVisibility(w http.ResponseWriter, r *http.Request, id, username string) {
	if s.selfService == nil {
		http.Error(w, `{"error":"hive not found"}`, http.StatusNotFound)
		return
	}
	rec, ok := s.selfService.get(id)
	if !ok {
		http.Error(w, `{"error":"hive not found"}`, http.StatusNotFound)
		return
	}
	if !selfServiceOwns(rec, username) {
		http.Error(w, `{"error":"only the owner can change visibility"}`, http.StatusForbidden)
		return
	}
	var body struct {
		IsPublic bool `json:"is_public"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `{"error":"invalid request body"}`, http.StatusBadRequest)
		return
	}
	if _, err := s.selfService.update(id, "", func(n *SelfServiceHive) error {
		v := body.IsPublic
		n.IsPublic = &v
		return nil
	}); err != nil {
		s.logger.Error("self-service visibility toggle failed", "hive_id", id, "error", err)
		http.Error(w, `{"error":"failed to save"}`, http.StatusInternalServerError)
		return
	}
	s.mu.Lock()
	for i := range s.registry.Hives {
		if s.registry.Hives[i].ID == id {
			s.registry.Hives[i].IsPublic = body.IsPublic
			break
		}
	}
	s.mu.Unlock()
	s.publicActivity.invalidate()
	s.logger.Info("audit: visibility toggled", "hive_id", id, "is_public", body.IsPublic, "by", username)
	go s.pushVisibilityToSpoke(id, body.IsPublic)
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"ok":true,"is_public":%t}`, body.IsPublic)
}

// selfServiceCount is how many hives login has registered.
func (s *HubServer) selfServiceCount(login string) int {
	n := 0
	for _, h := range s.selfService.list() {
		if selfServiceOwns(h, login) {
			n++
		}
	}
	return n
}

// selfServiceRegistryHas reports whether id is in the general registry.
func (s *HubServer) selfServiceRegistryHas(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.registry.Hives {
		if strings.EqualFold(h.ID, id) {
			return true
		}
	}
	return false
}

func (s *HubServer) selfServiceOnline(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, h := range s.registry.Hives {
		if h.ID == id {
			return h.Online
		}
	}
	return false
}

// requireSelfServiceEnabled answers 404 when the flag is off so the route
// family is not discoverable on a hub that does not offer it.
func (s *HubServer) requireSelfServiceEnabled(w http.ResponseWriter) bool {
	if selfServiceRegistrationEnabled() {
		return true
	}
	writeJSONError(w, http.StatusNotFound, "not found")
	return false
}

func (s *HubServer) auditSelfServiceRefused(login, hiveID, reason string, extra ...any) {
	args := append([]any{"user", login, "hive", hiveID, "reason", reason}, extra...)
	s.logger.Info("audit: selfservice_hive_refused", args...)
}

// handleSelfServiceStatus is GET /api/hub/selfservice/status.
func (s *HubServer) handleSelfServiceStatus(w http.ResponseWriter, r *http.Request) {
	login := s.getAuthUser(r)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"enabled":      selfServiceRegistrationEnabled(),
		"max_per_user": selfServiceMaxPerUser(),
		"count":        s.selfServiceCount(login),
		"expiry":       selfServiceExpiry().String(),
	})
}

// handleSelfServiceList is GET /api/hub/selfservice/hives: the caller's own
// registrations, never a hash or a key.
func (s *HubServer) handleSelfServiceList(w http.ResponseWriter, r *http.Request) {
	if !s.requireSelfServiceEnabled(w) {
		return
	}
	login := s.getAuthUser(r)
	views := make([]selfServiceHiveView, 0)
	for _, h := range s.selfService.list() {
		if selfServiceOwns(h, login) {
			v := selfServiceView(h, s.selfServiceOnline(h.ID))
			v.Build = s.selfServiceBuild(h.ID)
			views = append(views, v)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"hives": views})
}

// selfServiceValidateRepos checks every repo ref is owner/name and that there
// is at least one: ownership proof is the whole point, and it needs a repo.
func selfServiceValidateRepos(repos []string) ([]string, error) {
	if len(repos) == 0 {
		return nil, errors.New("at least one owner/name repo is required")
	}
	if maxRepos := selfServiceMaxRepos(); len(repos) > maxRepos {
		return nil, fmt.Errorf("at most %d repos per registration", maxRepos)
	}
	out := make([]string, 0, len(repos))
	seen := make(map[string]struct{}, len(repos))
	for _, raw := range repos {
		repo := strings.TrimSpace(raw)
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || !isValidRepoRef(repo) || owner == "" || name == "" {
			return nil, fmt.Errorf("repo %q must be owner/name", repo)
		}
		key := strings.ToLower(repo)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, repo)
	}
	return out, nil
}

// selfServiceValidateDashboardURL accepts an empty URL or an https URL to a
// public address, the same guard the hive config proxy applies.
func selfServiceValidateDashboardURL(ctx context.Context, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("dashboard_url must be an absolute https URL")
	}
	if !strings.EqualFold(u.Scheme, selfServiceDashboardURLScheme) {
		return "", errors.New("dashboard_url must use https")
	}
	if u.User != nil {
		return "", errors.New("dashboard_url must not carry credentials")
	}
	if isPrivateURL(ctx, raw) {
		return "", errors.New("dashboard_url resolves to a private or internal address")
	}
	return u.String(), nil
}

// selfServiceBuildID derives byo-<login>--<name> from the GitHub login and the
// caller's name, refusing names that cannot become a valid hive ID or that
// borrow a reserved namespace, and logins that would make the ID ambiguous.
func selfServiceBuildID(githubLogin, name string) (string, string, error) {
	login := strings.ToLower(strings.TrimSpace(githubLogin))
	if login == "" || !isValidName(login) || strings.Contains(login, selfServiceIDSeparator) ||
		strings.HasPrefix(login, "-") || strings.HasSuffix(login, "-") {
		return "", selfServiceRefusedInvalidLogin, errors.New("your GitHub login cannot form an unambiguous self-hosted hive ID")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return "", selfServiceRefusedInvalidName, errors.New("name is required")
	}
	if strings.Contains(name, "/") || !isValidName(name) {
		return "", selfServiceRefusedInvalidName, errors.New("name may contain only letters, digits, '.', '_' and '-'")
	}
	// A leading '-' would merge into the separator (a + -b gives byo-a---b,
	// whose first "--" no longer marks the boundary).
	if strings.HasPrefix(name, "-") {
		return "", selfServiceRefusedInvalidName, errors.New("name may not start with '-'")
	}
	for _, p := range selfServiceReservedNamePrefixes {
		if strings.HasPrefix(name, p) {
			return "", selfServiceRefusedReservedPrefix, fmt.Errorf("name may not start with the reserved prefix %q", p)
		}
	}
	id := SelfServiceHiveIDPrefix + login + selfServiceIDSeparator + name
	if !isValidName(id) || !IsSelfServiceHiveID(id) {
		return "", selfServiceRefusedInvalidName, errors.New("name is too long for a hive ID")
	}
	return id, "", nil
}

// handleSelfServiceRegister is POST /api/hub/selfservice/hives.
func (s *HubServer) handleSelfServiceRegister(w http.ResponseWriter, r *http.Request) {
	if !s.requireSelfServiceEnabled(w) {
		return
	}
	stored, rawKey, ok := s.selfServiceRegisterCore(w, r, false)
	if !ok {
		return
	}
	hubURL := hubPublicURL()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"hive":     selfServiceView(stored, false),
		"key":      rawKey,
		"hub_url":  hubURL,
		"snippets": s.selfServiceSnippets(hubURL, stored.ID, rawKey),
	})
}

// selfServiceRegisterCore validates a registration body, runs the ownership
// proof and stores the record. It writes every refusal itself and returns
// ok=false; on success it writes nothing, so the v6 route and the v1 resource
// route (selfservice_v1_api.go) can each shape their own 201 body. v1 selects
// the v1 over-cap answer (413 naming the limit); the v6 route keeps its 400.
func (s *HubServer) selfServiceRegisterCore(w http.ResponseWriter, r *http.Request, v1 bool) (SelfServiceHive, string, bool) {
	login := s.getAuthUser(r)
	user := loadSaaSUser(login)
	if user == nil {
		writeJSONError(w, http.StatusUnauthorized, "not authenticated")
		return SelfServiceHive{}, "", false
	}
	// Only the v1 route reads a proof method; the v6 route always proves with
	// the stored sign-in token, as before.
	var proof hubV1Proof
	if v1 {
		var ok bool
		if proof, ok = hubV1ReadProof(w, r); !ok {
			return SelfServiceHive{}, "", false
		}
	}
	var body selfServiceRegisterRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, selfServiceRequestBodyLimit())).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return SelfServiceHive{}, "", false
	}

	githubLogin := topRepoProfileLogin(user)
	if githubLogin == "" {
		s.auditSelfServiceRefused(login, "", selfServiceRefusedNoGitHubLogin)
		writeJSONError(w, http.StatusBadRequest, "a GitHub identity is required to register a self-hosted hive")
		return SelfServiceHive{}, "", false
	}
	id, reason, err := selfServiceBuildID(githubLogin, body.Name)
	if err != nil {
		s.auditSelfServiceRefused(login, "", reason)
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return SelfServiceHive{}, "", false
	}
	if s.selfServiceRegistryHas(id) {
		s.auditSelfServiceRefused(login, id, selfServiceRefusedDuplicateID)
		writeJSONError(w, http.StatusConflict, "a hive with this ID is already registered")
		return SelfServiceHive{}, "", false
	}
	if _, exists := s.selfService.get(id); exists {
		s.auditSelfServiceRefused(login, id, selfServiceRefusedDuplicateID)
		writeJSONError(w, http.StatusConflict, "a hive with this ID is already registered")
		return SelfServiceHive{}, "", false
	}
	org := strings.TrimSpace(body.Org)
	if org != "" && !isValidName(org) {
		s.auditSelfServiceRefused(login, id, selfServiceRefusedInvalidName)
		writeJSONError(w, http.StatusBadRequest, "org may contain only letters, digits, '.', '_' and '-'")
		return SelfServiceHive{}, "", false
	}
	repos, err := selfServiceValidateRepos(body.Repos)
	if err != nil {
		s.auditSelfServiceRefused(login, id, selfServiceRefusedInvalidRepos)
		if maxRepos := selfServiceMaxRepos(); v1 && len(body.Repos) > maxRepos {
			writeHubV1RepoCapError(w, err, maxRepos)
			return SelfServiceHive{}, "", false
		}
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return SelfServiceHive{}, "", false
	}
	dashboardURL, err := selfServiceValidateDashboardURL(r.Context(), body.DashboardURL)
	if err != nil {
		s.auditSelfServiceRefused(login, id, selfServiceRefusedInvalidURL)
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return SelfServiceHive{}, "", false
	}
	if maxPerUser := selfServiceMaxPerUser(); s.selfServiceCount(login) >= maxPerUser {
		s.auditSelfServiceRefused(login, id, selfServiceRefusedCap, "max_per_user", maxPerUser)
		writeJSONError(w, http.StatusTooManyRequests, fmt.Sprintf("you already have %d self-hosted hives registered; remove one first", maxPerUser))
		return SelfServiceHive{}, "", false
	}

	if !s.hubV1ProveOwnership(w, r, login, id, user, repos, proof) {
		return SelfServiceHive{}, "", false
	}

	now := time.Now().UTC()
	// The cap is enforced again inside the store, under the lock that inserts
	// the record: the count above ran before up to selfServiceMaxRepos() GitHub
	// calls, so concurrent POSTs from one user could all have passed it.
	maxPerUser := selfServiceMaxPerUser()
	isPublic := body.IsPublic == nil || *body.IsPublic
	rawKey, err := s.selfService.registerCapped(SelfServiceHive{
		ID: id, Owner: login, Org: org, Repos: repos, DashboardURL: dashboardURL, IsPublic: &isPublic, OwnershipCheckedAt: now,
		RepoProofs: selfServiceProofTimes(nil, repos, time.Time{}, now, repos),
	}, maxPerUser)
	if err != nil {
		if errors.Is(err, errSelfServiceExists) {
			s.auditSelfServiceRefused(login, id, selfServiceRefusedDuplicateID)
			writeJSONError(w, http.StatusConflict, "a hive with this ID is already registered")
			return SelfServiceHive{}, "", false
		}
		if errors.Is(err, errSelfServiceCapReached) {
			s.auditSelfServiceRefused(login, id, selfServiceRefusedCap, "max_per_user", maxPerUser)
			writeJSONError(w, http.StatusTooManyRequests, fmt.Sprintf("you already have %d self-hosted hives registered; remove one first", maxPerUser))
			return SelfServiceHive{}, "", false
		}
		s.logger.Error("self-service registration: store write failed", "user", login, "hive", id, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not persist the registration")
		return SelfServiceHive{}, "", false
	}
	s.logger.Info("audit: selfservice_hive_registered", "user", login, "hive", id, "repos", len(repos), "org", org)

	stored, _ := s.selfService.get(id)
	return stored, rawKey, true
}

// selfServiceProveOwnership checks that user administers every repo in repos,
// with the user's OWN stored GitHub token. When that token cannot see the role
// (private or org-restricted repo), the account it belongs to is checked
// through a hub GitHub App installed on the repo (selfservice_app_proof.go).
// If GitHub rejects the token itself, the user must sign in again.
// Every call is a read and nothing else. It writes the refusal and returns
// false when any repo fails; true means every repo passed.
func (s *HubServer) selfServiceProveOwnership(w http.ResponseWriter, r *http.Request, login, id string, user *SaaSUser, repos []string) bool {
	// The question is what this person administers, not what the hub can see:
	// the stored token names the person, and the App is asked only about them.
	if strings.TrimSpace(user.EncryptedToken) == "" {
		s.auditSelfServiceRefused(login, id, selfServiceRefusedNoToken)
		writeJSONError(w, http.StatusForbidden, "no GitHub token is stored for your account; sign out and back in with GitHub, then retry")
		return false
	}
	token, err := decryptToken(user.EncryptedToken)
	if err != nil {
		s.logger.Warn("self-service registration: stored token could not be decrypted", "user", login, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "stored GitHub token could not be read")
		return false
	}
	checker := s.ownershipChecker()
	var appProof *selfServiceAppProof
	appProofTried := false
	for _, repo := range repos {
		owner, name, _ := strings.Cut(repo, "/")
		res, err := checker.repoAdminDetail(r.Context(), token, owner, name)
		if err != nil {
			s.auditSelfServiceRefused(login, id, selfServiceRefusedOwnershipError, "repo", repo)
			s.logger.Warn("self-service registration: ownership check failed", "user", login, "hive", id, "repo", repo, "error", err)
			writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("could not verify your permission on %s; try again", repo))
			return false
		}
		if res.admin {
			continue
		}
		if res.status != http.StatusUnauthorized && !appProofTried {
			appProof, appProofTried = s.newSelfServiceAppProof(checker, token), true
		}
		// Installing the App only helps when this hub holds an App key to check
		// the role through; otherwise the message must not send users to it.
		installURL := ""
		if appProof != nil {
			installURL = s.selfServiceAppInstallURL(appProof.keys)
		}
		reason, msg := selfServiceStoredTokenRefusalFor(repo, res, installURL, appProof != nil)
		if reason != selfServiceReasonUnverifiable {
			installURL = ""
		}
		if reason == selfServiceReasonUnverifiable {
			if appProof != nil {
				verdict, appID, err := appProof.repoAdmin(r.Context(), owner, name)
				switch {
				case err != nil:
					s.logger.Warn("self-service registration: GitHub App role check failed", "user", login, "hive", id, "repo", repo, "app_id", appID, "error", err)
				case verdict == selfServiceAppAdmin:
					s.logger.Info("self-service registration: admin role verified through the hub GitHub App", "user", login, "hive", id, "repo", repo, "app_id", appID)
					continue
				case verdict == selfServiceAppNotAdmin:
					reason, msg, installURL = selfServiceReasonNotAdmin, fmt.Sprintf("your GitHub account is not an admin of %s", repo), ""
				}
			}
		}
		auditReason := selfServiceRefusedNotAdmin
		switch reason {
		case selfServiceReasonUnverifiable:
			auditReason = selfServiceRefusedUnverifiable
		case selfServiceReasonSignInRejected:
			auditReason = selfServiceReasonSignInRejected
		}
		s.auditSelfServiceRefused(login, id, auditReason, "repo", repo, "github_status", res.status)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		body := map[string]string{"error": msg, "reason": reason}
		if reason != selfServiceReasonSignInRejected {
			body["repo"] = repo
		}
		if installURL != "" {
			body["install_url"] = installURL
		}
		_ = json.NewEncoder(w).Encode(body)
		return false
	}
	return true
}

const (
	selfServiceReasonNotAdmin       = "not_admin"
	selfServiceReasonUnverifiable   = "admin_unverifiable"
	selfServiceReasonSignInRejected = "github_sign_in_rejected"
)

// selfServiceAppInstallURL is the install page of the hub's own github.com App:
// the slug of the first App key the hub holds, else the public default.
func (s *HubServer) selfServiceAppInstallURL(keys []fleetAppKey) string {
	slug := config.DefaultGitHubAppSlug
	if len(keys) > 0 {
		if k := normalizeFleetAppSlug(keys[0].AppID, keys[0].AppSlug); k != "" {
			slug = k
		}
	}
	return config.DefaultGitHubBaseURL + "/apps/" + url.PathEscape(slug) + "/installations/new"
}

// selfServiceStoredTokenRefusalFor distinguishes a rejected sign-in, a
// negative admin verdict, and a role GitHub won't show. It only suggests
// installing the App when the hub can use it to check the role.
func selfServiceStoredTokenRefusalFor(repo string, res selfServiceRepoAdminResult, installURL string, appCheck bool) (reason, msg string) {
	if res.status == http.StatusUnauthorized {
		return selfServiceReasonSignInRejected, "Your GitHub sign-in on this hub has expired or was revoked. Sign out and sign in again, then retry."
	}
	if res.status == http.StatusOK && res.permissionsReported {
		return selfServiceReasonNotAdmin, fmt.Sprintf("your GitHub account is not an admin of %s", repo)
	}
	install := "install the Hive GitHub App on the repo"
	if installURL != "" {
		install = fmt.Sprintf("install the Hive GitHub App on the repo (open %s and select %s)", installURL, repo)
	}
	oauth := "for an org that restricts OAuth apps, approve the Hive OAuth app for that org at github.com/settings/applications, then sign out and back in and retry"
	var fix string
	if appCheck {
		fix = "This does not mean you are not an admin. Check the owner/name spelling, then " + install + " so the hub can check your role through it and retry; for an org that restricts OAuth apps you can instead approve the Hive OAuth app for that org at github.com/settings/applications, then sign out and back in and retry"
	} else {
		fix = "This does not mean you are not an admin. Check the owner/name spelling and retry; " + oauth
	}
	switch {
	case res.status == http.StatusForbidden && res.ssoRequired:
		if appCheck {
			msg = fmt.Sprintf("could not verify your admin role on %s: the org requires SAML single sign-on for your sign-in token. Authorize it for the org, or %s, then retry", repo, install)
		} else {
			msg = fmt.Sprintf("could not verify your admin role on %s: the org requires SAML single sign-on for your sign-in token. Authorize it for the org, then retry", repo)
		}
	case res.status == http.StatusOK:
		msg = fmt.Sprintf("could not verify your admin role on %s: GitHub did not report your permissions (the org restricts third-party app access). %s", repo, fix)
	default:
		msg = fmt.Sprintf("could not verify your admin role on %s: GitHub did not show this repo to your sign-in token (HTTP %d; a private repo looks missing to it). %s", repo, res.status, fix)
	}
	return selfServiceReasonUnverifiable, msg
}

// selfServiceOwnedHive loads the hive named in the path and checks login owns
// it (or, when allowAdmin, that login is a hub admin). A missing hive and
// someone else's hive both answer 404 so the route reveals nothing.
func (s *HubServer) selfServiceOwnedHive(w http.ResponseWriter, r *http.Request, login string, allowAdmin bool) (SelfServiceHive, bool) {
	id := strings.ToLower(strings.TrimSpace(r.PathValue("id")))
	h, ok := s.selfService.get(id)
	if !ok || !(selfServiceOwns(h, login) || (allowAdmin && isHubAdmin(login))) {
		writeJSONError(w, http.StatusNotFound, "self-hosted hive not found")
		return SelfServiceHive{}, false
	}
	return h, true
}

// handleSelfServiceRotate is POST /api/hub/selfservice/hives/{id}/rotate.
func (s *HubServer) handleSelfServiceRotate(w http.ResponseWriter, r *http.Request) {
	if !s.requireSelfServiceEnabled(w) {
		return
	}
	login := s.getAuthUser(r)
	h, ok := s.selfServiceOwnedHive(w, r, login, false)
	if !ok {
		return
	}
	policy := currentSelfServiceKeyRotationPolicy()
	rawKey, rotation, err := s.selfService.rotateWithPolicy(h.ID, "", policy)
	if err != nil {
		if errors.Is(err, errSelfServiceNotFound) {
			writeJSONError(w, http.StatusNotFound, "self-hosted hive not found")
			return
		}
		s.logger.Error("self-service rotation: store write failed", "user", login, "hive", h.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not persist the new key")
		return
	}
	s.auditSelfServiceRotated(login, h.ID, policy, rotation)
	hubURL := hubPublicURL()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id":       h.ID,
		"key":      rawKey,
		"hub_url":  hubURL,
		"overlap":  policy.window.String(),
		"snippets": s.selfServiceSnippets(hubURL, h.ID, rawKey),
	})
}

// handleSelfServiceDelete is DELETE /api/hub/selfservice/hives/{id}: the
// owner or a hub admin revokes the key and removes the registry entry.
func (s *HubServer) handleSelfServiceDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireSelfServiceEnabled(w) {
		return
	}
	login := s.getAuthUser(r)
	h, ok := s.selfServiceOwnedHive(w, r, login, true)
	if !ok {
		return
	}
	removed, err := s.selfService.revoke(h.ID)
	if err != nil {
		s.logger.Error("self-service revocation: store write failed", "user", login, "hive", h.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not persist the revocation")
		return
	}
	s.removeRegistryEntry(h.ID, login)
	s.logger.Info("audit: selfservice_hive_revoked", "user", login, "hive", h.ID, "owner", h.Owner, "by_admin", !selfServiceOwns(h, login))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"removed": removed, "id": h.ID})
}

var errOwnerActionIDExists = errors.New("owner action ID already exists")

// handleSelfServiceOwnerAction is POST /api/hub/selfservice/hives/{id}/action.
// It queues a management action for a self-service hive the caller owns.
func (s *HubServer) handleSelfServiceOwnerAction(w http.ResponseWriter, r *http.Request) {
	if !s.requireSelfServiceEnabled(w) {
		return
	}
	login := s.getAuthUser(r)
	h, ok := s.selfServiceOwnedHive(w, r, login, false)
	if !ok {
		return
	}
	var body OwnerActionRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if err := dec.Decode(&body); err != nil || dec.Decode(new(json.RawMessage)) != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// Validate kind
	validKinds := map[OwnerActionKind]bool{
		OwnerActionUpgrade:            true,
		OwnerActionSwitchChannel:      true,
		OwnerActionRestart:            true,
		OwnerActionBreaker:            true,
		OwnerActionResetAgentRestarts: true,
	}
	if !validKinds[body.Kind] {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid action kind: %s", body.Kind))
		return
	}
	// Validate args based on kind
	switch body.Kind {
	case OwnerActionUpgrade:
		// Args: "target" (SHA) or "channel" (channel name)
		if body.Args == nil || (body.Args["target"] == "" && body.Args["channel"] == "") {
			writeJSONError(w, http.StatusBadRequest, "upgrade action requires 'target' or 'channel' arg")
			return
		}
	case OwnerActionSwitchChannel:
		// Args: "channel" (channel name: stable, candidate, edge)
		if body.Args == nil || body.Args["channel"] == "" {
			writeJSONError(w, http.StatusBadRequest, "switch_channel action requires 'channel' arg")
			return
		}
		if body.Args["channel"] != "stable" && body.Args["channel"] != "candidate" && body.Args["channel"] != "edge" {
			writeJSONError(w, http.StatusBadRequest, "channel must be one of: stable, candidate, edge")
			return
		}
	case OwnerActionBreaker:
		// Args: "state" (engage/release)
		if body.Args == nil || body.Args["state"] == "" {
			writeJSONError(w, http.StatusBadRequest, "breaker action requires 'state' arg (engage/release)")
			return
		}
		if body.Args["state"] != "engage" && body.Args["state"] != "release" {
			writeJSONError(w, http.StatusBadRequest, "breaker state must be 'engage' or 'release'")
			return
		}
	case OwnerActionRestart:
		// No args required
	case OwnerActionResetAgentRestarts:
		// Args: "agents" (comma-separated list) or empty for all
	}
	now := time.Now()
	actionID := body.ID
	if body.Approval != nil {
		if strings.TrimSpace(actionID) == "" || len(actionID) > 128 || !body.Approval.ValidAt(now) {
			writeJSONError(w, http.StatusBadRequest, "owner approval requires a unique action ID and a valid signature and expiry envelope")
			return
		}
	} else if actionID != "" {
		writeJSONError(w, http.StatusBadRequest, "a caller-supplied action ID requires an owner approval")
		return
	} else {
		actionID = fmt.Sprintf("oa-%d", now.UnixNano())
	}
	// Store the pending action on the self-service hive record
	if _, err := s.selfService.update(h.ID, "", func(n *SelfServiceHive) error {
		if _, exists := n.PendingOwnerActions[actionID]; exists {
			return errOwnerActionIDExists
		}
		n.PendingOwnerActions = maps.Clone(n.PendingOwnerActions)
		if n.PendingOwnerActions == nil {
			n.PendingOwnerActions = make(map[string]*PendingOwnerAction)
		}
		n.PendingOwnerActions[actionID] = &PendingOwnerAction{
			ID:          actionID,
			Kind:        body.Kind,
			Args:        body.Args,
			RequestedBy: h.Owner,
			RequestedAt: now.UTC().Format(time.RFC3339),
			Approval:    body.Approval,
		}
		return nil
	}); err != nil {
		if errors.Is(err, errOwnerActionIDExists) {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
		s.logger.Error("self-service owner action: store write failed", "user", login, "hive", h.ID, "error", err)
		writeJSONError(w, http.StatusInternalServerError, "could not persist the action")
		return
	}
	s.logger.Info("audit: selfservice_owner_action_queued", "user", login, "hive", h.ID, "action_id", actionID, "kind", body.Kind)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "action_id": actionID, "status": "queued"})
}

// pendingOwnerActionForHeartbeat returns the oldest pending owner action for
// this hive and marks it acknowledged, so it is delivered at most once.
// Returns nil if no pending action exists or the hive is not a self-service hive.
func (s *HubServer) pendingOwnerActionForHeartbeat(hiveID string) *OwnerAction {
	if s.selfService == nil {
		return nil
	}
	h, ok := s.selfService.get(hiveID)
	if !ok || h.PendingOwnerActions == nil {
		return nil
	}
	// Find the oldest unacknowledged action
	var oldest *PendingOwnerAction
	for _, a := range h.PendingOwnerActions {
		if !a.Acknowledged {
			if oldest == nil || a.RequestedAt < oldest.RequestedAt {
				oldest = a
			}
		}
	}
	if oldest == nil {
		return nil
	}
	// Mark as acknowledged
	oldest.Acknowledged = true
	if _, err := s.selfService.update(hiveID, "", func(n *SelfServiceHive) error {
		n.PendingOwnerActions[oldest.ID] = oldest
		return nil
	}); err != nil {
		s.logger.Warn("owner action: failed to mark acknowledged; not delivering", "hive_id", hiveID, "action_id", oldest.ID, "error", err)
		return nil
	}
	s.logger.Info("heartbeat: delivering owner action", "hive_id", hiveID, "action_id", oldest.ID, "kind", oldest.Kind, "requested_by", oldest.RequestedBy)
	return &OwnerAction{
		ID:          oldest.ID,
		Kind:        string(oldest.Kind),
		Args:        oldest.Args,
		RequestedBy: oldest.RequestedBy,
		RequestedAt: oldest.RequestedAt,
		Approval:    oldest.Approval,
	}
}

// recordOwnerActionResult stores the first result for a delivered owner action,
// so a later acknowledgment cannot hide its original outcome in My Hives.
func (s *HubServer) recordOwnerActionResult(hiveID, actionID, result string) {
	if s.selfService == nil {
		return
	}
	if len(result) > 200 {
		result = result[:200]
	}
	result = strings.ToValidUTF8(result, "")
	if result == "" {
		result = "acknowledged"
	}
	if _, err := s.selfService.update(hiveID, "", func(n *SelfServiceHive) error {
		action, ok := n.PendingOwnerActions[actionID]
		if !ok || action == nil || !action.Acknowledged || action.Result != "" {
			return nil
		}
		// Copy so the stored map value is never mutated in place.
		updated := *action
		updated.Result = result
		updated.CompletedAt = time.Now().UTC().Format(time.RFC3339)
		n.PendingOwnerActions = maps.Clone(n.PendingOwnerActions)
		n.PendingOwnerActions[actionID] = &updated
		s.logger.Info("audit: owner action reported by spoke", "hive_id", hiveID, "action_id", actionID, "kind", action.Kind, "requested_by", action.RequestedBy, "result", result)
		return nil
	}); err != nil {
		s.logger.Warn("owner action: failed to process acknowledgment", "hive_id", hiveID, "action_id", actionID, "error", err)
	}
}
