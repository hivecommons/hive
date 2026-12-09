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

	"github.com/hivecommons/hive/pkg/apphealth"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

func TestAppPermissionAlertsPerPermissionAndRecovery(t *testing.T) {
	s := NewServer(0, slog.Default())
	missing := []apphealth.PermissionRequirement{
		{Permission: apphealth.PermissionChecks, Level: apphealth.PermissionLevelRead, Feature: "reading CI check runs"},
		{Permission: apphealth.PermissionWorkflows, Level: apphealth.PermissionLevelWrite, Feature: "merging workflow-file changes"},
	}
	s.reconcileAppPermissionAlerts(missing, "acme", "hive-app", "")

	if n := countSystemAlertsWithPrefix(s, appPermissionAlertPrefix); n != 2 {
		t.Fatalf("permission banners = %d, want 2 (one per missing permission)", n)
	}
	checks := systemAlertByID(s, appPermissionAlertID(apphealth.PermissionChecks))
	if checks == nil || checks.Severity != appPermissionAlertSeverity {
		t.Fatalf("checks banner = %+v", checks)
	}
	if !strings.Contains(checks.Message, "`checks: read`") ||
		!strings.Contains(checks.Message, "https://github.com/organizations/acme/settings/apps/hive-app/permissions") {
		t.Errorf("checks banner lacks the grant or settings URL: %s", checks.Message)
	}

	// Repeated reconciliation must not duplicate.
	s.reconcileAppPermissionAlerts(missing, "acme", "hive-app", "")
	if n := countSystemAlertsWithPrefix(s, appPermissionAlertPrefix); n != 2 {
		t.Fatalf("permission banners after repeat = %d, want 2", n)
	}

	// Granting one permission clears only that banner.
	s.reconcileAppPermissionAlerts(missing[1:], "acme", "hive-app", "")
	if systemAlertByID(s, appPermissionAlertID(apphealth.PermissionChecks)) != nil {
		t.Fatal("checks banner not cleared once granted")
	}
	if systemAlertByID(s, appPermissionAlertID(apphealth.PermissionWorkflows)) == nil {
		t.Fatal("workflows banner wrongly cleared")
	}

	// Healthy installation clears everything.
	s.reconcileAppPermissionAlerts(nil, "acme", "hive-app", "")
	if n := countSystemAlertsWithPrefix(s, appPermissionAlertPrefix); n != 0 {
		t.Fatalf("permission banners after recovery = %d, want 0", n)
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
	deadline := time.Now().Add(5 * time.Second)
	for systemAlertByID(srv, appPermissionAlertID(apphealth.PermissionWorkflows)) == nil {
		if time.Now().After(deadline) {
			t.Fatal("workflows banner not raised by the signalled preflight")
		}
		time.Sleep(10 * time.Millisecond)
	}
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
	if systemAlertByID(srv, appPermissionAlertID(apphealth.PermissionChecks)) == nil {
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
	if systemAlertByID(srv, appPermissionAlertID("actions")) == nil {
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
