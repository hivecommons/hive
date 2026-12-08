package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

const statusAlertsTestSlug = "hive-app"

func statusAlertsFullGrant() map[string]string {
	return map[string]string{
		"issues": "write", "pull_requests": "write", "contents": "write", "checks": "read",
	}
}

// newStatusAlertsServer is a server with App auth whose installation probe
// returns perms, and no webhook secret configured.
func newStatusAlertsServer(t *testing.T, perms map[string]string) *Server {
	t.Helper()
	t.Setenv(ghpkg.WebhookSecretEnvVar, "")
	t.Cleanup(ghpkg.SetWebhookSecretPathForTest(filepath.Join(t.TempDir(), "absent.key")))
	orig := installationPermissionProbe
	t.Cleanup(func() { installationPermissionProbe = orig })
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{Account: "testorg", AppSlug: statusAlertsTestSlug, Permissions: perms}, nil
	}
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	return srv
}

func statusAlertsRemedyURL(srv *Server) string {
	return ghpkg.AppAuthDiagnosis{
		ExpectedAccount: "testorg",
		AppSlug:         statusAlertsTestSlug,
		APIURL:          srv.deps.Config.GitHub.ResolvedAPIURL(),
	}.AppPermissionsURL()
}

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
	srv := newStatusAlertsServer(t, statusAlertsFullGrant())
	srv.RefreshAppPermissionAlerts(context.Background())
	if raw := getStatusAlerts(t, srv); string(raw) != "[]" {
		t.Fatalf("healthy hive alerts = %s, want []", raw)
	}
}

func TestStatusAlerts_OneAlertPerMissingPermission(t *testing.T) {
	perms := statusAlertsFullGrant()
	perms["contents"] = "read"
	delete(perms, "checks")
	srv := newStatusAlertsServer(t, perms)
	srv.RefreshAppPermissionAlerts(context.Background())

	alerts := decodeAlerts(t, getStatusAlerts(t, srv))
	if len(alerts) != 2 {
		t.Fatalf("alerts = %+v, want one each for checks and contents", alerts)
	}
	want := statusAlertsRemedyURL(srv)
	if want == "" {
		t.Fatal("test setup: App permissions URL is empty")
	}
	for i, name := range []string{"checks", "contents"} {
		a := alerts[i]
		if a.ID != "app_permission_missing:"+name || a.Severity != AlertSeverityWarn {
			t.Errorf("alert[%d] = %+v, want app_permission_missing:%s warn", i, a, name)
		}
		if !strings.Contains(a.Title, name) || a.RemedyURL != want || len(a.Steps) == 0 {
			t.Errorf("alert[%d] = %+v, want title naming %s and remedy %s", i, a, name, want)
		}
	}
	if !strings.Contains(alerts[1].Title, "contents: write") {
		t.Errorf("contents alert title %q does not name the level", alerts[1].Title)
	}

	// Granting it clears the alert on the next preflight.
	perms["contents"] = "write"
	perms["checks"] = "read"
	srv.RefreshAppPermissionAlerts(context.Background())
	if raw := getStatusAlerts(t, srv); string(raw) != "[]" {
		t.Fatalf("after granting, alerts = %s, want []", raw)
	}
}

// An unreadable installation is no verdict: a network blip must not clear a
// real gap.
func TestStatusAlerts_ProbeErrorKeepsPreviousAlerts(t *testing.T) {
	perms := statusAlertsFullGrant()
	delete(perms, "issues")
	srv := newStatusAlertsServer(t, perms)
	srv.RefreshAppPermissionAlerts(context.Background())
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return nil, errors.New("dial tcp: i/o timeout")
	}
	srv.RefreshAppPermissionAlerts(context.Background())
	if alerts := srv.statusAlerts(); len(alerts) != 1 || alerts[0].ID != "app_permission_missing:issues" {
		t.Fatalf("alerts after a failed probe = %+v, want the issues alert kept", alerts)
	}
}

func TestStatusAlerts_FeatureGatedPermissions(t *testing.T) {
	srv := newStatusAlertsServer(t, statusAlertsFullGrant())
	srv.deps.Config.Agents["ci-maintainer"] = config.AgentConfig{Role: "ci-maintainer", Mode: "ISSUES_AND_PRS", Enabled: true}
	t.Setenv(ghpkg.WebhookSecretEnvVar, "mounted")
	srv.RefreshAppPermissionAlerts(context.Background())
	var ids []string
	for _, a := range srv.statusAlerts() {
		ids = append(ids, a.ID)
	}
	if strings.Join(ids, ",") != "app_permission_missing:organization_hooks,app_permission_missing:workflows" {
		t.Fatalf("alert ids = %v, want organization_hooks and workflows", ids)
	}
}

func TestStatusAlerts_AppBannerIsOneAlert(t *testing.T) {
	srv := newStatusAlertsServer(t, statusAlertsFullGrant())
	srv.SetGitHubAppRequired(true)
	srv.SetGitHubAppState("insufficient-permissions")
	srv.SetGitHubAppPermIssue("the App installation lacks Issues: Read & Write")

	alerts := decodeAlerts(t, getStatusAlerts(t, srv))
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want exactly the App alert", alerts)
	}
	a := alerts[0]
	if a.ID != alertIDGitHubApp || a.Severity != AlertSeverityError ||
		a.Title != "GitHub App - Insufficient Permissions" || a.Detail != "the App installation lacks Issues: Read & Write" {
		t.Fatalf("App alert = %+v", a)
	}

	srv.SetGitHubAppRequired(false)
	if alerts := srv.statusAlerts(); len(alerts) != 0 {
		t.Fatalf("cleared App banner still alerts: %+v", alerts)
	}
}

// The webhook-create 412 links the same App permissions page as the alerts.
func TestWebhookCreate_412CarriesRemedyURL(t *testing.T) {
	t.Setenv(ghpkg.WebhookSecretEnvVar, "mounted")
	srv, stub := newWebhookCreateServer(t, nil)
	srv.deps.Config.Project.Org = "testorg"
	webhookPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{Account: "testorg", AppSlug: statusAlertsTestSlug, Permissions: map[string]string{ghpkg.PermissionOrganizationHooks: "read"}}, nil
	}
	want := statusAlertsRemedyURL(srv)
	if want == "" {
		t.Fatal("test setup: App permissions URL is empty")
	}
	for _, payload := range []string{`{"scope":"org"}`, `{"scope":"repo","repo":"bluefin"}`} {
		rec, _ := postWebhookCreate(srv, payload)
		if rec.Code != http.StatusPreconditionFailed {
			t.Fatalf("%s: %d %s, want 412", payload, rec.Code, rec.Body.String())
		}
		var body struct {
			Error     string `json:"error"`
			RemedyURL string `json:"remedy_url"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode 412: %v", err)
		}
		if body.RemedyURL != want || !strings.Contains(body.Error, "_hooks") {
			t.Fatalf("%s: 412 body = %+v, want remedy_url %s", payload, body, want)
		}
	}
	if stub.totalPosts() != 0 {
		t.Fatal("hook created without the permission")
	}
}
