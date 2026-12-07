package hub

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Forgejo in the get-started flow (#22076, phase 1 of the forge-parity epic
// #22066). These tests pin the three halves of the feature: the request
// endpoint accepts and records a Forgejo instance, approve writes the forge
// onto the assigned hive, and the heartbeat claim push carries the forge to
// the spoke - plus the latch that closes delivery once the spoke reports the
// forge it runs. The GitHub path is asserted unchanged alongside each piece,
// because "a GitHub request behaves exactly as before" is half the contract.

// TestRequestProvisionAcceptsForgejo is the core of the feature: a request
// naming a Forgejo instance is accepted, and BOTH the family and the instance
// host survive to the stored record - the host is what approve and the claim
// push read, so dropping either half would break the flow silently.
func TestRequestProvisionAcceptsForgejo(t *testing.T) {
	dir := t.TempDir()
	origDir := provisionRequestsDir
	provisionRequestsDir = dir
	t.Cleanup(func() { provisionRequestsDir = origDir })

	srv := newHubServerForTest(t)
	authAsForgeTester(t, "ghp_forgejo_ok", "forgejo-request-user")

	// The org field carries the pasted instance URL, the same paste a GitHub
	// requester makes; normalizeOrgRef splits it into host + org.
	w := postProvisionRequest(t, srv, "ghp_forgejo_ok",
		`{"org":"https://codeberg.org/my-org","repos":"repo1","primary_repo":"repo1","acmm_level":3,"full_name":"Ada Lovelace","forge":"forgejo"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("forgejo request: expected 200, got %d (body %s)", w.Code, w.Body.String())
	}

	pr := loadProvisionRequest("forgejo-request-user")
	if pr == nil {
		t.Fatal("forgejo request was not persisted")
	}
	if pr.Forge != string(ForgeForgejo) {
		t.Errorf("stored Forge = %q, want %q", pr.Forge, ForgeForgejo)
	}
	if pr.GitHubHost != "codeberg.org" {
		t.Errorf("stored GitHubHost = %q, want the Forgejo instance host %q", pr.GitHubHost, "codeberg.org")
	}
	if pr.Org != "my-org" {
		t.Errorf("stored Org = %q, want the bare org split off the pasted URL", pr.Org)
	}
}

// TestRequestProvisionGitHubPathUnchangedWithoutForgeField: a caller that
// never heard of Forgejo (the wizard before #22076, a curl, an API client)
// must file exactly the request it did before - no forge recorded, same
// acceptance.
func TestRequestProvisionGitHubPathUnchangedWithoutForgeField(t *testing.T) {
	dir := t.TempDir()
	origDir := provisionRequestsDir
	provisionRequestsDir = dir
	t.Cleanup(func() { provisionRequestsDir = origDir })

	srv := newHubServerForTest(t)
	authAsForgeTester(t, "ghp_forgejo_absent", "forgejo-absent-user")

	w := postProvisionRequest(t, srv, "ghp_forgejo_absent",
		`{"org":"z-innersource","repos":"repo1","github_host":"github.ibm.com","acmm_level":3,"full_name":"Ada Lovelace"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy GitHub request: expected 200, got %d (body %s)", w.Code, w.Body.String())
	}
	pr := loadProvisionRequest("forgejo-absent-user")
	if pr == nil {
		t.Fatal("request was not persisted")
	}
	if pr.Forge != "" {
		t.Errorf("a request with no forge field stored Forge = %q, want empty", pr.Forge)
	}
	if pr.GitHubHost != "github.ibm.com" {
		t.Errorf("stored GitHubHost = %q, want github.ibm.com", pr.GitHubHost)
	}
}

// TestRequestProvisionRejectsUnknownForge: "gitlab" (or any typo) must be
// refused with the supported list, never silently treated as GitHub - a
// mis-filed family would provision a GitHub hive against a GitLab host.
func TestRequestProvisionRejectsUnknownForge(t *testing.T) {
	srv := newHubServerForTest(t)
	authAsForgeTester(t, "ghp_forgejo_gitlab", "forgejo-gitlab-user")

	w := postProvisionRequest(t, srv, "ghp_forgejo_gitlab",
		`{"org":"my-org","repos":"repo1","github_host":"gitlab.com","full_name":"Ada Lovelace","forge":"gitlab"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("unknown forge: expected 400, got %d (body %s)", w.Code, w.Body.String())
	}
	if !containsAll(w.Body.String(), "unsupported forge", "gitlab") {
		t.Errorf("rejection should name the unsupported forge, got %s", w.Body.String())
	}
}

// TestRequestProvisionRejectsForgejoWithGitHubHost: a GitHub host is not a
// Forgejo instance; recording it would point a Forgejo hive at github.com.
func TestRequestProvisionRejectsForgejoWithGitHubHost(t *testing.T) {
	srv := newHubServerForTest(t)
	authAsForgeTester(t, "ghp_forgejo_ghhost", "forgejo-ghhost-user")

	w := postProvisionRequest(t, srv, "ghp_forgejo_ghhost",
		`{"org":"my-org","repos":"repo1","github_host":"github.com","full_name":"Ada Lovelace","forge":"forgejo"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("forgejo with a GitHub host: expected 400, got %d (body %s)", w.Code, w.Body.String())
	}
	if !containsAll(w.Body.String(), "GitHub forge", "not a Forgejo instance") {
		t.Errorf("rejection should say the host is a GitHub forge, got %s", w.Body.String())
	}
}

// TestRequestProvisionRejectsForgejoWithoutHost: a bare org name names no
// Forgejo instance - there is no public default the way github.com is the
// default GitHub - so the request is refused rather than guessed at.
func TestRequestProvisionRejectsForgejoWithoutHost(t *testing.T) {
	srv := newHubServerForTest(t)
	authAsForgeTester(t, "ghp_forgejo_nohost", "forgejo-nohost-user")

	w := postProvisionRequest(t, srv, "ghp_forgejo_nohost",
		`{"org":"my-org","repos":"repo1","full_name":"Ada Lovelace","forge":"forgejo"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("forgejo with no instance host: expected 400, got %d (body %s)", w.Code, w.Body.String())
	}
	if !containsAll(w.Body.String(), "Forgejo instance host is required") {
		t.Errorf("rejection should name the missing Forgejo instance host, got %s", w.Body.String())
	}
}

// TestApproveProvisionRecordsForgejoForge traces the captured forge onto the
// hive an approved request assigns, in the same shape the operator forge
// switch writes: family, host, base URL, and the armed delivery handshake.
func TestApproveProvisionRecordsForgejoForge(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	mkUser(t, hubAdminUsername)
	s := &HubServer{logger: slog.Default(), hubSecret: testHubSecret, saveCh: make(chan struct{}, 1), clusters: map[string]ClusterConfig{"hive-oke": *dynamicCluster()}}

	saveProvisionRequest(&ProvisionRequest{
		Username: "forgejo-approve-user", Org: "my-org", Repos: "repo1", PrimaryRepo: "repo1",
		ACMMLevel: 2, AuthMethod: "public", GitHubHost: "codeberg.org", Forge: "forgejo",
		RequestedAt: time.Now().UTC().Format(time.RFC3339), Status: provisionStatusPending,
	})
	saveSaaSHive(&SaaSHive{ID: "forgejo-approve-ph", Owner: hubAdminUsername, Status: statusAvailable, ClusterID: "hive-oke"})

	rec := httptest.NewRecorder()
	req := setPathValue(reqWithUser(http.MethodPost, "/approve-prov", `{"hive_id":"forgejo-approve-ph"}`, hubAdminUsername), "username", "forgejo-approve-user")
	s.handleApproveProvision(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("forgejo approve: expected 200, got %d (body %s)", rec.Code, rec.Body.String())
	}

	h := loadSaaSHive("forgejo-approve-ph")
	if h == nil {
		t.Fatal("assigned hive record missing after approve")
	}
	if h.Forge != string(ForgeForgejo) {
		t.Errorf("hive Forge = %q, want %q", h.Forge, ForgeForgejo)
	}
	if h.GitHubHost != "codeberg.org" {
		t.Errorf("hive GitHubHost = %q, want the Forgejo instance host", h.GitHubHost)
	}
	if h.GitHubBaseURL != "https://codeberg.org" {
		t.Errorf("hive GitHubBaseURL = %q, want https://codeberg.org", h.GitHubBaseURL)
	}
	if h.RequestedGitHubHost != "codeberg.org" || h.ForgeDelivered {
		t.Errorf("delivery handshake not armed: RequestedGitHubHost = %q ForgeDelivered = %v", h.RequestedGitHubHost, h.ForgeDelivered)
	}
}

// TestForgejoClaimPushesForge: the heartbeat claim push carries the forge
// family and the instance root for a Forgejo hive, and carries NEITHER for a
// GitHub hive - the spoke reads empty as "leave mine alone", which is what
// keeps the GitHub path byte-for-byte unchanged.
func TestForgejoClaimPushesForge(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	saveSaaSHive(&SaaSHive{
		ID: "forgejo-claim", Status: statusAssigned, Org: "my-org",
		Repos: []string{"repo1"}, PrimaryRepo: "repo1", ACMMLevel: 2,
		Forge: "forgejo", GitHubHost: "codeberg.org", GitHubBaseURL: "https://codeberg.org",
		ClaimDelivered: false,
	})
	got := projectConfigForHiveID("forgejo-claim", "placeholder-org", nil, "", 0, "", "")
	if got == nil {
		t.Fatal("no claim push for an undelivered Forgejo claim")
	}
	if got.Forge != string(ForgeForgejo) {
		t.Errorf("pushed Forge = %q, want %q", got.Forge, ForgeForgejo)
	}
	if got.ForgejoURL != "https://codeberg.org" {
		t.Errorf("pushed ForgejoURL = %q, want https://codeberg.org", got.ForgejoURL)
	}
	if got.GitHubAPIURL != "" {
		t.Errorf("a Forgejo hive must not be pushed a GitHub API URL, got %q", got.GitHubAPIURL)
	}

	// The same push for a GitHub hive carries no forge fields.
	saveSaaSHive(&SaaSHive{
		ID: "github-claim", Status: statusAssigned, Org: "my-org",
		Repos: []string{"repo1"}, PrimaryRepo: "repo1", ACMMLevel: 2,
		ClaimDelivered: false,
	})
	got = projectConfigForHiveID("github-claim", "placeholder-org", nil, "", 0, "", "")
	if got == nil {
		t.Fatal("no claim push for an undelivered GitHub claim")
	}
	if got.Forge != "" || got.ForgejoURL != "" {
		t.Errorf("GitHub claim push carries forge fields: Forge = %q ForgejoURL = %q", got.Forge, got.ForgejoURL)
	}
}

// TestAdoptSpokeForgeFromHeartbeatForgejo closes the loop: a Forgejo spoke
// never changes its github block, so its github_host report stays the
// github.com default forever - the handshake must close on the forge the
// spoke reports RUNNING (forge_kind + forge_base_url) instead.
func TestAdoptSpokeForgeFromHeartbeatForgejo(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	s := &HubServer{logger: slog.Default()}
	saveSaaSHive(&SaaSHive{
		ID: "forgejo-beat", Status: "running", Org: "my-org",
		Repos: []string{"repo1"}, PrimaryRepo: "repo1", ACMMLevel: 2,
		Forge: "forgejo", GitHubHost: "codeberg.org", GitHubBaseURL: "https://codeberg.org",
		RequestedGitHubHost: "codeberg.org", ForgeDelivered: false,
	})

	// Beat 1: the spoke has not adopted the forge yet - it reports a GitHub
	// kind and the github.com github_host a forgejo spoke keeps forever. No
	// latch: unknown is not a match.
	if s.adoptSpokeForgeFromHeartbeat(&HeartbeatPayload{HiveID: "forgejo-beat", GitHubHost: "github.com", ForgeKind: "github"}) {
		t.Error("latched delivery from a spoke still reporting GitHub")
	}
	// A spoke reporting the right KIND but the wrong INSTANCE is not
	// delivery evidence either.
	if s.adoptSpokeForgeFromHeartbeat(&HeartbeatPayload{HiveID: "forgejo-beat", GitHubHost: "github.com", ForgeKind: "forgejo", ForgeBaseURL: "https://other.example.org"}) {
		t.Error("latched delivery from a spoke on a different Forgejo instance")
	}
	// Beat 2: the spoke reports the forge it now runs. The github_host is
	// STILL the github.com default - the kind plus instance root is what
	// closes the handshake.
	if !s.adoptSpokeForgeFromHeartbeat(&HeartbeatPayload{HiveID: "forgejo-beat", GitHubHost: "github.com", ForgeKind: "forgejo", ForgeBaseURL: "https://codeberg.org"}) {
		t.Fatal("spoke reported the requested forge but delivery did not complete")
	}
	h := loadSaaSHive("forgejo-beat")
	if h == nil || !h.ForgeDelivered {
		t.Fatalf("after delivery meta = %+v, want ForgeDelivered=true", h)
	}
	// IDEMPOTENCE: re-adopting a delivered forge is a no-op.
	if s.adoptSpokeForgeFromHeartbeat(&HeartbeatPayload{HiveID: "forgejo-beat", GitHubHost: "github.com", ForgeKind: "forgejo", ForgeBaseURL: "https://codeberg.org"}) {
		t.Error("re-adopting a delivered forge must be a no-op")
	}
}

// TestAdoptSpokeForgeFromHeartbeatDelegatesForGitHub: a GitHub hive (no forge
// family recorded) keeps the original host-based handshake, routed through
// the same wrapper the heartbeat handler now calls.
func TestAdoptSpokeForgeFromHeartbeatDelegatesForGitHub(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	s := &HubServer{logger: slog.Default()}
	saveSaaSHive(&SaaSHive{
		ID: "github-beat", Status: "running", Org: "my-org",
		Repos: []string{"repo1"}, PrimaryRepo: "repo1", ACMMLevel: 2,
		GitHubHost: "github.ibm.com", RequestedGitHubHost: "github.ibm.com",
		ForgeDelivered: false,
	})

	if s.adoptSpokeForgeFromHeartbeat(&HeartbeatPayload{HiveID: "github-beat", GitHubHost: "github.com"}) {
		t.Error("latched a GitHub switch from a spoke still on the old host")
	}
	if !s.adoptSpokeForgeFromHeartbeat(&HeartbeatPayload{HiveID: "github-beat", GitHubHost: "github.ibm.com"}) {
		t.Fatal("GitHub hive delivery did not complete through the wrapper")
	}
}
