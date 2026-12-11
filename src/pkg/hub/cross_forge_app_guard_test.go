package hub

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestCrossForgeAppMismatch pins the single predicate every refusal uses.
// Unknown App IDs and unknown forge evidence are NOT mismatches.
func TestCrossForgeAppMismatch(t *testing.T) {
	tests := []struct {
		name      string
		hiveForge string
		appID     int64
		want      bool
	}{
		{"public hive with enterprise app", "github.com", config.EnterpriseGitHubAppID, true},
		{"enterprise hive with public app", "github.ibm.com", config.PublicGitHubAppID, true},
		{"public hive with public app", "github.com", config.PublicGitHubAppID, false},
		{"enterprise hive with enterprise app", "github.ibm.com", config.EnterpriseGitHubAppID, false},
		{"unknown app is never a mismatch", "github.com", 4242, false},
		{"unknown hive forge is silence", "", config.EnterpriseGitHubAppID, false},
		{"zero app is not evidence", "github.com", 0, false},
		{"placeholder is not evidence", "github.com", config.PlaceholderAppID, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := crossForgeAppMismatch(tt.hiveForge, tt.appID) != ""
			if got != tt.want {
				t.Errorf("crossForgeAppMismatch(%q, %d) mismatch = %v, want %v", tt.hiveForge, tt.appID, got, tt.want)
			}
		})
	}
}

// TestClusterAppForForgeRejectsCrossForgeEntry: an entry that names the
// enterprise App under a public forge is refused, not normalized.
func TestClusterAppForForgeRejectsCrossForgeEntry(t *testing.T) {
	c := &ClusterConfig{
		ID:           "c",
		DefaultForge: "github.com",
		Forges: map[string]ClusterForgeIdentity{
			"github.com": {AppID: config.EnterpriseGitHubAppID, AppSlug: config.EnterpriseGitHubAppSlug},
		},
	}
	if got, ok := clusterAppForForge(c, "github.com"); ok {
		t.Fatalf("clusterAppForForge returned the enterprise App for a public forge: %+v", got)
	}
}

// TestNormalizePublicSlugCannotMintEnterpriseSlugOnPublicForge pins requirement
// 5: a public identity carrying the enterprise App ID must not have its slug
// normalized to the canonical enterprise slug.
func TestNormalizePublicSlugCannotMintEnterpriseSlugOnPublicForge(t *testing.T) {
	i := &clusterAppIdentity{
		AppID:      config.EnterpriseGitHubAppID,
		Forge:      "github.com",
		ForgeKnown: true,
		AppSlug:    config.LegacyEnterpriseGitHubAppSlug,
	}
	i.normalizePublicSlug()
	if i.AppSlug == config.EnterpriseGitHubAppSlug {
		t.Fatalf("normalizePublicSlug turned a public cluster's slug into %q", config.EnterpriseGitHubAppSlug)
	}
}

// TestResolveHiveIdentityDropsCrossForgeClusterApp: a positively-public cluster
// record that names the enterprise App loses the App (it is a registry
// mismatch), while an under-specified record keeps it (silence is not evidence).
func TestResolveHiveIdentityDropsCrossForgeClusterApp(t *testing.T) {
	stated := &ClusterConfig{
		ID:            "stated",
		DefaultForge:  "github.com",
		GitHubAppID:   config.EnterpriseGitHubAppID,
		GitHubAppSlug: config.EnterpriseGitHubAppSlug,
	}
	got := ResolveHiveIdentity(&SaaSHive{ID: "h", Status: "assigned", GitHubHost: "github.com"}, stated)
	if got.AppID != 0 || got.AppSlug != "" {
		t.Fatalf("a public cluster positively naming the enterprise App kept it: %+v", got)
	}

	silent := &ClusterConfig{
		ID:            "silent",
		GitHubAppID:   config.EnterpriseGitHubAppID,
		GitHubAppSlug: config.EnterpriseGitHubAppSlug,
	}
	got = ResolveHiveIdentity(nil, silent)
	if got.AppID != config.EnterpriseGitHubAppID {
		t.Fatalf("an under-specified (GHE-by-silence) record lost its App: %+v", got)
	}
}

// TestAssignTimeAppIdentityPublicHiveOnEnterpriseOnlyCluster is the live shape:
// the hub knows only the Enterprise App, but the hive serves github.com. Assign
// must deliver the PUBLIC App with explicit public URLs — never the enterprise
// App — so the spoke's install link points at the right registry.
func TestAssignTimeAppIdentityPublicHiveOnEnterpriseOnlyCluster(t *testing.T) {
	srv := newHubServerForTest(t)
	srv.clusters = map[string]ClusterConfig{
		"vllm-d": {
			ID:            "vllm-d",
			DefaultForge:  "github.ibm.com",
			GitHubAppID:   config.EnterpriseGitHubAppID,
			GitHubAppSlug: config.EnterpriseGitHubAppSlug,
			GitHubBaseURL: config.EnterpriseGitHubBaseURL,
			GitHubAPIURL:  config.EnterpriseGitHubAPIURL,
		},
	}
	h := &SaaSHive{
		ID:         "hosted-available-vllmd-1",
		Owner:      "rossoctl",
		Org:        "rossoctl",
		Status:     "assigned",
		ClusterID:  "vllm-d",
		GitHubHost: publicForgeHost,
	}
	cfg := srv.assignTimeAppIdentity(h)
	if cfg == nil {
		t.Fatal("assignTimeAppIdentity returned nil for a public hive")
	}
	if cfg.AppID != config.PublicGitHubAppID {
		t.Fatalf("AppID = %d, want the public App %d — the enterprise App was assigned to a github.com hive", cfg.AppID, config.PublicGitHubAppID)
	}
	if cfg.AppSlug == config.EnterpriseGitHubAppSlug {
		t.Fatalf("AppSlug = %q — the enterprise slug leaked onto a public hive", cfg.AppSlug)
	}
	if cfg.BaseURL != config.DefaultGitHubBaseURL || cfg.APIURL != config.DefaultGitHubAPIURL {
		t.Errorf("forge URLs = (%q, %q), want explicit public (%q, %q)",
			cfg.APIURL, cfg.BaseURL, config.DefaultGitHubAPIURL, config.DefaultGitHubBaseURL)
	}
}

// TestStorePendingGitHubAppConfigRefusesCrossForge proves the shared queue
// choke point rejects a cross-forge App for a known forge, and still queues a
// correct one.
func TestStorePendingGitHubAppConfigRefusesCrossForge(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()

	h := &SaaSHive{
		ID:         "ph-cross",
		Owner:      hubAdminUsername,
		Status:     "assigned",
		ClusterID:  "c1",
		GitHubHost: publicForgeHost,
	}
	if err := saveSaaSHive(h); err != nil {
		t.Fatal(err)
	}
	s := newHubServerForTest(t)

	s.storePendingGitHubAppConfig(h.ID, &HeartbeatGitHubAppConfig{AppID: config.EnterpriseGitHubAppID})
	if _, ok := s.pendingGitHubAppConfigs[h.ID]; ok {
		t.Fatal("a cross-forge App was queued for a github.com hive")
	}

	s.storePendingGitHubAppConfig(h.ID, &HeartbeatGitHubAppConfig{AppID: config.PublicGitHubAppID})
	if _, ok := s.pendingGitHubAppConfigs[h.ID]; !ok {
		t.Fatal("the correct-forge App was not queued")
	}

	// Reverse direction: an Enterprise hive must not be queued the public App.
	ghe := &SaaSHive{
		ID:         "ph-cross-ghe",
		Owner:      hubAdminUsername,
		Status:     "assigned",
		ClusterID:  "c1",
		GitHubHost: "github.ibm.com",
	}
	if err := saveSaaSHive(ghe); err != nil {
		t.Fatal(err)
	}
	s.storePendingGitHubAppConfig(ghe.ID, &HeartbeatGitHubAppConfig{AppID: config.PublicGitHubAppID})
	if _, ok := s.pendingGitHubAppConfigs[ghe.ID]; ok {
		t.Fatal("a public App was queued for a github.ibm.com hive")
	}
	s.storePendingGitHubAppConfig(ghe.ID, &HeartbeatGitHubAppConfig{AppID: config.EnterpriseGitHubAppID})
	if _, ok := s.pendingGitHubAppConfigs[ghe.ID]; !ok {
		t.Fatal("the correct-forge Enterprise App was not queued")
	}
}

// TestHandleAssignHiveRefusesCrossForgeAdminOverride: the admin override is the
// one assign path that carries a raw app_id; it must reject the other forge's
// App with a 400 and queue nothing.
func TestHandleAssignHiveRefusesCrossForgeAdminOverride(t *testing.T) {
	cleanup := helperSetupTempDirs(t)
	defer cleanup()
	mkUser(t, hubAdminUsername)
	s := newHandlerHub2()

	saveSaaSHive(&SaaSHive{
		ID:         "ph-cross",
		Owner:      hubAdminUsername,
		Status:     statusAvailable,
		ClusterID:  "hive-oke",
		GitHubHost: publicForgeHost,
	})
	body := `{"owner":"bob","org":"rossoctl","repos":"cortex","primary_repo":"cortex",` +
		`"app_id":"5686","installation_id":"123",` +
		`"app_private_key":"-----BEGIN RSA PRIVATE KEY-----\nx\n-----END RSA PRIVATE KEY-----"}`
	rec := httptest.NewRecorder()
	req := setPathValue(reqWithUser(http.MethodPost, "/assign", body, hubAdminUsername), "id", "ph-cross")
	s.handleAssignHive(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("assign with a cross-forge App status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
	if _, ok := s.pendingGitHubAppConfigs["ph-cross"]; ok {
		t.Fatal("the cross-forge App was queued despite the 400")
	}
}
