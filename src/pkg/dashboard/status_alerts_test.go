package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/apphealth"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const statusAlertsTestSlug = "hive-app"

// getStatusAlerts serves /api/status and returns its raw `alerts` value.
func getStatusAlerts(t *testing.T, srv *Server) json.RawMessage {
	t.Helper()
	srv.statusMu.Lock()
	srv.status = &StatusPayload{HiveID: "alerts-test"}
	srv.statusMu.Unlock()
	rec := httptest.NewRecorder()
	srv.handleStatus(rec, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var got map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode /api/status: %v", err)
	}
	raw, ok := got["alerts"]
	if !ok {
		t.Fatalf("/api/status has no top-level alerts: %s", rec.Body.String())
	}
	return raw
}

func decodeAlerts(t *testing.T, raw json.RawMessage) []Alert {
	t.Helper()
	var alerts []Alert
	if err := json.Unmarshal(raw, &alerts); err != nil {
		t.Fatalf("decode alerts %s: %v", raw, err)
	}
	return alerts
}

func TestStatusAlerts_HealthyHiveIsEmptyList(t *testing.T) {
	srv := newFullServer(t)
	if raw := getStatusAlerts(t, srv); string(raw) != "[]" {
		t.Fatalf("healthy hive alerts = %s, want []", raw)
	}
}

// The preflight's per-permission system alerts (app_permission_alert.go) are
// listed with their ids and copy, plus the App permissions page as remedy_url.
// Unrelated system alerts stay out of the list.
func TestStatusAlerts_ListsAppPermissionSystemAlerts(t *testing.T) {
	srv := newFullServer(t)
	srv.AddSystemAlert("some-other-alert", "warning", "unrelated")
	missing := []apphealth.PermissionRequirement{
		{Permission: apphealth.PermissionChecks, Level: apphealth.PermissionLevelRead, Feature: "reading CI check runs"},
		{Permission: apphealth.PermissionContents, Level: apphealth.PermissionLevelRead, Feature: "reading repository contents"},
	}
	srv.reconcileAppPermissionAlerts(missing, "testorg", statusAlertsTestSlug, "")
	want := ghpkg.AppAuthDiagnosis{ExpectedAccount: "testorg", AppSlug: statusAlertsTestSlug}.AppPermissionsURL()
	if want == "" {
		t.Fatal("test setup: App permissions URL is empty")
	}

	alerts := decodeAlerts(t, getStatusAlerts(t, srv))
	if len(alerts) != 2 {
		t.Fatalf("alerts = %+v, want one each for checks and contents", alerts)
	}
	for i, m := range missing {
		a := alerts[i]
		if a.ID != appPermissionAlertID(m.Permission) || a.Severity != AlertSeverityWarn {
			t.Errorf("alert[%d] = %+v, want %s warn", i, a, appPermissionAlertID(m.Permission))
		}
		if !strings.Contains(a.Title, m.Permission) || !strings.Contains(a.Detail, "`"+m.String()+"`") || a.RemedyURL != want {
			t.Errorf("alert[%d] = %+v, want title and detail naming %s and remedy_url %s", i, a, m, want)
		}
	}

	// Granting everything clears the list on the next preflight.
	srv.reconcileAppPermissionAlerts(nil, "testorg", statusAlertsTestSlug, "")
	if raw := getStatusAlerts(t, srv); string(raw) != "[]" {
		t.Fatalf("after granting, alerts = %s, want []", raw)
	}
}

func TestStatusAlerts_AppBannerIsOneAlert(t *testing.T) {
	srv := newFullServer(t)
	srv.SetGitHubAppRequired(true)
	srv.SetGitHubAppState("insufficient-permissions")
	srv.SetGitHubAppPermIssue("the App installation lacks Issues: Read & Write")

	alerts := decodeAlerts(t, getStatusAlerts(t, srv))
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want exactly the App alert", alerts)
	}
	a := alerts[0]
	if a.ID != alertIDGitHubApp || a.Severity != AlertSeverityError ||
		a.Title != "GitHub App - Insufficient Permissions" || a.Detail != "the App installation lacks Issues: Read & Write" ||
		a.RemedyURL == "" {
		t.Fatalf("App alert = %+v", a)
	}

	srv.SetGitHubAppRequired(false)
	if alerts := srv.statusAlerts(); len(alerts) != 0 {
		t.Fatalf("cleared App banner still alerts: %+v", alerts)
	}
}

// The webhook-create 412 keeps its error text (with the remedy sentence) and
// adds the App permissions page as a structured remedy_url.
func TestWebhookCreate_412CarriesRemedyURL(t *testing.T) {
	t.Setenv(ghpkg.WebhookSecretEnvVar, "mounted")
	srv, stub := newWebhookCreateServer(t, nil)
	webhookPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{AppSlug: statusAlertsTestSlug, Permissions: map[string]string{ghpkg.PermissionOrganizationHooks: "read"}}, nil
	}
	want := ghpkg.AppAuthDiagnosis{
		ExpectedAccount: srv.deps.Config.Project.Org,
		AppSlug:         statusAlertsTestSlug,
		APIURL:          srv.deps.GHAppAuth.APIURL(),
	}.AppPermissionsURL()
	if want == "" {
		t.Fatal("test setup: App permissions URL is empty")
	}
	for _, tc := range []struct{ payload, permission string }{
		{`{"scope":"org"}`, "organization_hooks"},
		{`{"scope":"repo","repo":"bluefin"}`, "repository_hooks"},
	} {
		rec, _ := postWebhookCreate(srv, tc.payload)
		if rec.Code != http.StatusPreconditionFailed {
			t.Fatalf("%s: %d %s, want 412", tc.payload, rec.Code, rec.Body.String())
		}
		var body struct {
			OK        *bool  `json:"ok"`
			Error     string `json:"error"`
			RemedyURL string `json:"remedy_url"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode 412: %v", err)
		}
		if body.OK == nil || *body.OK || body.RemedyURL != want ||
			!strings.Contains(body.Error, tc.permission) || !strings.Contains(body.Error, "grant it at "+want) {
			t.Fatalf("%s: 412 body = %s, want ok=false, error naming %s with the remedy, remedy_url %s", tc.payload, rec.Body.String(), tc.permission, want)
		}
	}
	if stub.totalPosts() != 0 {
		t.Fatal("hook created without the permission")
	}
}
