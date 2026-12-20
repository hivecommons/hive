package dashboard

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/apphealth"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestAppPermissionAlertsSingleBannerListsEveryGap(t *testing.T) {
	s := NewServer(0, slog.Default())
	missing := []apphealth.PermissionRequirement{
		{Permission: apphealth.PermissionChecks, Level: apphealth.PermissionLevelRead, Feature: "reading CI check runs"},
		{Permission: apphealth.PermissionWorkflows, Level: apphealth.PermissionLevelWrite, Feature: "merging workflow-file changes"},
	}
	ctx := apphealth.PermissionGapContext{
		AppSlug:       "hive-app",
		AppOwner:      "app-owner-org",
		AppOwnerType:  "Organization",
		SourceAppSlug: "hive-source",
	}
	s.reconcileAppPermissionAlerts(missing, ctx)

	if n := countSystemAlertsWithPrefix(s, appPermissionAlertPrefix); n != 1 {
		t.Fatalf("permission banners = %d, want 1 consolidated banner", n)
	}
	alert := systemAlertByID(s, appPermissionAlertAllID)
	if alert == nil || alert.Severity != appPermissionAlertSeverity {
		t.Fatalf("permission banner = %+v", alert)
	}
	for _, want := range []string{
		"`checks: read`", "`workflows: write`",
		"the source App `hive-source` declares",
		"https://github.com/organizations/app-owner-org/settings/apps/hive-app/permissions",
	} {
		if !strings.Contains(alert.Message, want) {
			t.Errorf("banner missing %q: %s", want, alert.Message)
		}
	}

	// Repeated reconciliation must not duplicate.
	s.reconcileAppPermissionAlerts(missing, ctx)
	if n := countSystemAlertsWithPrefix(s, appPermissionAlertPrefix); n != 1 {
		t.Fatalf("permission banners after repeat = %d, want 1", n)
	}

	// Granting one permission leaves the single banner, now naming the rest.
	s.reconcileAppPermissionAlerts(missing[1:], ctx)
	alert = systemAlertByID(s, appPermissionAlertAllID)
	if alert == nil {
		t.Fatal("banner cleared while workflows was still missing")
	}
	if strings.Contains(alert.Message, "`checks: read`") {
		t.Errorf("cleared grant still listed: %s", alert.Message)
	}
	if !strings.Contains(alert.Message, "`workflows: write`") {
		t.Errorf("remaining gap not listed: %s", alert.Message)
	}

	// Healthy installation clears everything.
	s.reconcileAppPermissionAlerts(nil, ctx)
	if n := countSystemAlertsWithPrefix(s, appPermissionAlertPrefix); n != 0 {
		t.Fatalf("permission banners after recovery = %d, want 0", n)
	}
}

// TestAppPermissionAlertsClearsLegacyPerPermissionIDs pins the migration: a
// banner raised by the old per-permission scheme is removed once the
// consolidated alert reconciles.
func TestAppPermissionAlertsClearsLegacyPerPermissionIDs(t *testing.T) {
	s := NewServer(0, slog.Default())
	s.AddSystemAlert(appPermissionAlertPrefix+"checks", appPermissionAlertSeverity, "old per-permission banner")
	s.reconcileAppPermissionAlerts([]apphealth.PermissionRequirement{{Permission: apphealth.PermissionChecks, Level: apphealth.PermissionLevelRead}}, apphealth.PermissionGapContext{AppSlug: "hive-app"})
	if systemAlertByID(s, appPermissionAlertPrefix+"checks") != nil {
		t.Fatal("legacy per-permission banner survived the consolidated reconcile")
	}
	if systemAlertByID(s, appPermissionAlertAllID) == nil {
		t.Fatal("consolidated banner not raised")
	}
}

// fullAppGrants satisfies every compiled requirement.
func fullAppGrants() map[string]string {
	return map[string]string{
		"issues": "write", "pull_requests": "write", "contents": "write",
		"checks": "read", "workflows": "write", "organization_hooks": "write",
	}
}

// stubPreflightProbe answers the installation probe from *grants and counts
// calls on probed.
func stubPreflightProbe(t *testing.T, grants *map[string]string, probed chan<- struct{}) {
	t.Helper()
	prev := installationPermissionProbe
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		if probed != nil {
			probed <- struct{}{}
		}
		return &ghpkg.InstallationInfo{Account: "testorg", AppSlug: "hive-app", Permissions: *grants}, nil
	}
	t.Cleanup(func() { installationPermissionProbe = prev })
}

func TestAppPermissionHubSignalWakesOncePerChange(t *testing.T) {
	s := NewServer(0, slog.Default())
	ch := s.appPermissionRecheckChan()
	drained := func() bool {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}

	// The first manifest version after start is only recorded.
	s.HandleHubPermissionSignal(3, nil)
	if drained() {
		t.Fatal("first manifest announcement woke the preflight")
	}
	s.HandleHubPermissionSignal(3, nil)
	if drained() {
		t.Fatal("unchanged manifest version woke the preflight")
	}
	s.HandleHubPermissionSignal(4, nil)
	if !drained() {
		t.Fatal("new manifest version did not wake the preflight")
	}

	gap := &spoke.PermissionRecheck{ManifestVersion: 4, InstallationID: 9, Missing: []spoke.PermissionGap{{Name: "workflows", Required: "write", Granted: "read"}}}
	s.HandleHubPermissionSignal(4, gap)
	if !drained() {
		t.Fatal("permission_recheck did not wake the preflight")
	}
	// The hub repeats the recheck every beat while the grant is short.
	s.HandleHubPermissionSignal(4, gap)
	if drained() {
		t.Fatal("a repeated permission_recheck woke the preflight again")
	}
	s.HandleHubPermissionSignal(4, nil)
	s.HandleHubPermissionSignal(4, gap)
	if !drained() {
		t.Fatal("a recheck after the gap had cleared did not wake the preflight")
	}
}

func TestAppPermissionPreflightRunsOnHubSignalWithoutTick(t *testing.T) {
	grants := fullAppGrants()
	grants["workflows"] = "read"
	probed := make(chan struct{}, 4)
	stubPreflightProbe(t, &grants, probed)
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv.StartAppPermissionPreflight(ctx)

	srv.HandleHubPermissionSignal(2, &spoke.PermissionRecheck{ManifestVersion: 2, Missing: []spoke.PermissionGap{{Name: "workflows", Required: "write", Granted: "read"}}})
	select {
	case <-probed:
	case <-time.After(5 * time.Second):
		t.Fatalf("preflight did not run on the hub signal (the tick is %v away)", appPermissionPreflightInterval)
	}
	testutil.Eventually(t, 5*time.Second, func() bool {
		return systemAlertByID(srv, appPermissionAlertAllID) != nil
	}, "workflows banner not raised by the signalled preflight")
}

func TestAppPermissionPreflightPollCatchesRevocationWithoutHub(t *testing.T) {
	grants := fullAppGrants()
	stubPreflightProbe(t, &grants, nil)
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	srv.deps.Config.Hub.Enabled = false
	srv.deps.Config.Hub.URL = ""

	srv.runAppPermissionPreflight(context.Background())
	if n := countSystemAlertsWithPrefix(srv, appPermissionAlertPrefix); n != 0 {
		t.Fatalf("banners with every grant = %d, want 0", n)
	}
	// The owner revokes checks; no hub, no webhook: the next poll sees it.
	delete(grants, "checks")
	srv.runAppPermissionPreflight(context.Background())
	if systemAlertByID(srv, appPermissionAlertAllID) == nil {
		t.Fatal("poll did not catch the revoked checks grant")
	}
}

func TestAppPermissionPreflightMergesHubManifest(t *testing.T) {
	t.Setenv(spoke.EnvHeartbeatKey, "hb-key")
	var hits atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != appPermissionManifestPath || r.Header.Get("Authorization") != "Bearer hb-key" || r.Header.Get("X-Hive-ID") != "hive-1" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("ETag", `"2"`)
		_ = json.NewEncoder(w).Encode(apphealth.PermissionManifest{AppSlug: "hive-app", Version: 2, Permissions: []apphealth.PermissionManifestEntry{
			{Name: "actions", Level: "read", Feature: "reading workflow runs"},
		}})
	}))
	grants := fullAppGrants()
	stubPreflightProbe(t, &grants, nil)
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	srv.deps.Config.HiveID = "hive-1"
	srv.deps.Config.Hub.Enabled = true
	srv.deps.Config.Hub.URL = hub.URL

	srv.runAppPermissionPreflight(context.Background())
	if hits.Load() == 0 {
		t.Fatal("preflight did not fetch the hub manifest")
	}
	if systemAlertByID(srv, appPermissionAlertAllID) == nil {
		t.Fatal("permission only the hub manifest requires was not bannered")
	}

	// Hub unreachable: fall back to the compiled table, which this
	// installation fully grants.
	hub.Close()
	srv.runAppPermissionPreflight(context.Background())
	if n := countSystemAlertsWithPrefix(srv, appPermissionAlertPrefix); n != 0 {
		t.Fatalf("banners with the hub unreachable = %d, want 0 (compiled table only)", n)
	}
}

// TestAppPermissionPreflightComparesAppToSourceManifest pins the operator's
// requirement: the banner must diff the hive's installed App against the
// SOURCE App's declared permissions (the hub manifest), name every gap, and
// link the App owner resolved from GET /app — not a guessed installation org.
func TestAppPermissionPreflightComparesAppToSourceManifest(t *testing.T) {
	isolateWebhookStateForDashboard(t, time.Now)
	t.Setenv(spoke.EnvHeartbeatKey, "hb-key")
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != appPermissionManifestPath {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		// The manifest's app_slug names the source App; it must match the
		// installed App for the manifest to be applied (an App's manifest is
		// never merged over a different App).
		_ = json.NewEncoder(w).Encode(apphealth.PermissionManifest{AppSlug: "hivecommons-hive", Version: 3, Permissions: []apphealth.PermissionManifestEntry{
			{Name: apphealth.PermissionOrganizationHooks, Level: "write", Feature: "creating the GitHub webhook automatically"},
			{Name: "actions", Level: "read", Feature: "reading workflow runs"},
			// Already granted below: must NOT be reported.
			{Name: "issues", Level: "write"},
		}})
	}))
	defer hub.Close()

	// The App declares everything except organization_hooks and actions.
	appGrants := map[string]string{
		"issues": "write", "pull_requests": "write", "contents": "read",
		"checks": "read", "workflows": "write",
	}
	oldProbe := installationPermissionProbe
	t.Cleanup(func() { installationPermissionProbe = oldProbe })
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{
			InstallationID: 1, Account: "hivecommons", AccountType: "Organization",
			AppSlug: "hivecommons-hive", Permissions: appGrants,
		}, nil
	}
	oldIdentity := appIdentityProbe
	t.Cleanup(func() { appIdentityProbe = oldIdentity })
	appIdentityProbe = func(context.Context, *ghpkg.AppAuth) (ghpkg.AppIdentity, error) {
		return ghpkg.AppIdentity{
			Owner: "kubestellar", OwnerType: "Organization", Slug: "hivecommons-hive",
			Permissions: appGrants,
		}, nil
	}

	srv := newFullServer(t)
	srv.deps.Config.Dashboard.PublicURL = "https://hive.example.org"
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	srv.deps.Config.HiveID = "hive-1"
	srv.deps.Config.Hub.Enabled = true
	srv.deps.Config.Hub.URL = hub.URL

	srv.runAppPermissionPreflight(context.Background())

	alert := systemAlertByID(srv, appPermissionAlertAllID)
	if alert == nil {
		t.Fatalf("no permission banner raised; alerts=%+v", srv.systemAlerts)
	}
	for _, want := range []string{
		"this hive's GitHub App `hivecommons-hive`",
		"2 permissions the source App `hivecommons-hive` declares",
		"`organization_hooks: write`",
		"`actions: read`",
		"https://github.com/organizations/kubestellar/settings/apps/hivecommons-hive/permissions",
	} {
		if !strings.Contains(alert.Message, want) {
			t.Errorf("banner missing %q: %s", want, alert.Message)
		}
	}
	if strings.Contains(alert.Message, "`issues: write`") {
		t.Errorf("granted permission listed as missing: %s", alert.Message)
	}
	if strings.Contains(alert.Message, "organizations/hivecommons") {
		t.Errorf("link used the installation org instead of the App owner: %s", alert.Message)
	}
}

// organization_hooks only serves one-click webhook creation, so a hive that
// polls by design is not asked for it; a reachable hive still is.
func TestWithoutUnusableHookPermission(t *testing.T) {
	required := []apphealth.PermissionRequirement{
		{Permission: apphealth.PermissionIssues, Level: apphealth.PermissionLevelWrite},
		{Permission: apphealth.PermissionOrganizationHooks, Level: apphealth.PermissionLevelWrite},
	}
	for _, tc := range []struct {
		name, publicURL string
		pollingOnly     bool
		want            int
	}{
		{"reachable", "https://hive.example.org", false, 2},
		{"polling only", "https://hive.example.org", true, 1},
		{"private host", tailnetPayloadHost, false, 1},
		{"no public URL", "", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateWebhookStateForDashboard(t, time.Now)
			s := webhookTestServer(t)
			s.deps.Config.Dashboard.PublicURL = tc.publicURL
			s.deps.Config.GitHub.Webhooks.PollingOnly = tc.pollingOnly
			got := s.withoutUnusableHookPermission(required)
			if len(got) != tc.want || got[0].Permission != apphealth.PermissionIssues {
				t.Fatalf("required = %+v, want %d entries starting with issues", got, tc.want)
			}
		})
	}
}
