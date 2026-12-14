package dashboard

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func TestPackPreflightGitHubAppPermissions(t *testing.T) {
	oldProbe := installationPermissionProbe
	t.Cleanup(func() { installationPermissionProbe = oldProbe })
	grants := map[string]string{
		"metadata": "read", "contents": "write", "issues": "write",
		"pull_requests": "write", "checks": "read", "workflows": "write",
		"vulnerability_alerts": "read",
	}
	calls := 0
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		calls++
		return &ghpkg.InstallationInfo{Account: "testorg", Permissions: grants}, nil
	}
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	srv.deps.Config.Governor.LiteLLM.Endpoint = "http://litellm:4000"
	srv.deps.Config.Governor.LiteLLM.DefaultModel = "m"
	srv.deps.Config.Project.Repos = []string{"git", "forge"}
	srv.deps.Config.Project.Forge = config.ForgeForgejo
	if _, resp := getPackPreflight(t, srv, "6"); !resp.Ready || len(resp.Unmet) != 0 || calls != 0 {
		t.Fatalf("Forgejo-only: ready=%v unmet=%+v calls=%d", resp.Ready, resp.Unmet, calls)
	}
	srv.deps.Config.Project.Forge = config.ForgeGitHub
	srv.deps.Config.Project.Repos = []string{"git"}
	delete(grants, "workflows")
	_, githubResp := getPackPreflight(t, srv, "6")
	var githubMissing bool
	for _, item := range githubResp.Unmet {
		if strings.Contains(item.Reason, "git: the App lacks `workflows: write`") {
			githubMissing = true
		}
	}
	if !githubMissing {
		t.Fatalf("GitHub missing grant not reported: %+v", githubResp.Unmet)
	}
	calls = 0
	srv.deps.Config.Project.Forge = config.ForgeForgejo
	srv.deps.Config.Project.Repos = []string{"git", "forge"}

	srv.deps.Config.Project.RepoPolicies = []config.RepoPolicy{{Repo: "git", Forge: config.ForgeGitHub}}
	delete(grants, "workflows")
	_, resp := getPackPreflight(t, srv, "6")
	if resp.Ready || calls != 1 {
		t.Fatalf("mixed preflight: ready=%v calls=%d", resp.Ready, calls)
	}
	var found bool
	for _, item := range resp.Unmet {
		if item.ID != config.PackRequirementGitHubAppPermissions {
			continue
		}
		if strings.Contains(item.Reason, "forge:") {
			t.Errorf("Forgejo repo reported: %s", item.Reason)
		}
		if strings.Contains(item.Reason, "git: the App lacks `workflows: write`") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing workflows grant not reported for GitHub repo: %+v", resp.Unmet)
	}

	grants["workflows"] = "write"
	_, resp = getPackPreflight(t, srv, "4")
	if !resp.Ready || len(resp.Unmet) != 0 {
		t.Fatalf("tier limits must not block readiness: ready=%v unmet=%+v", resp.Ready, resp.Unmet)
	}
	found = false
	scannerFound := false
	for _, note := range resp.Notes {
		if strings.Contains(note, "ci-maintainer") && strings.Contains(note, "contributor tier") && strings.Contains(note, "trusted tier") {
			found = true
		}
		if strings.Contains(note, "scanner agent's newcomer tier") && strings.Contains(note, "trusted tier") {
			scannerFound = true
		}
	}
	if !found {
		t.Fatalf("workflow tier limit not reported: %+v", resp.Notes)
	}
	if !scannerFound {
		t.Fatalf("scanner workflow tier limit not reported: %+v", resp.Notes)
	}
	// Advisory scanners do not attempt fixes and should not produce a limit.
	_, resp = getPackPreflight(t, srv, "2")
	if !resp.Ready || len(resp.Unmet) != 0 || len(resp.Notes) != 0 {
		t.Fatalf("advisory scanner should not report a tier limit: %+v", resp)
	}
}

func TestPackPreflightDoesNotApplyAnotherOwnersGrant(t *testing.T) {
	oldProbe := installationPermissionProbe
	t.Cleanup(func() { installationPermissionProbe = oldProbe })
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{Account: "testorg", Permissions: map[string]string{}}, nil
	}
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	srv.deps.Config.Project.Repos = []string{"testorg/one", "other/two"}
	_, resp := getPackPreflight(t, srv, "2")
	var ownMissing, otherUnknown bool
	for _, item := range resp.Unmet {
		if strings.Contains(item.Reason, "testorg/one: the App lacks") {
			ownMissing = true
		}
		if strings.Contains(item.Reason, "other/two: cannot check permissions") {
			otherUnknown = true
		}
		if strings.Contains(item.Reason, "other/two: the App lacks") {
			t.Errorf("another owner's grants were inferred from this installation: %s", item.Reason)
		}
	}
	if !ownMissing || !otherUnknown {
		t.Fatalf("expected missing grant for installation owner and unknown for other owner: %+v", resp.Unmet)
	}
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{Permissions: map[string]string{}}, nil
	}
	_, resp = getPackPreflight(t, srv, "2")
	for _, item := range resp.Unmet {
		if !strings.Contains(item.Reason, "owner could not be determined") {
			t.Errorf("unknown installation owner must not produce grant claims: %s", item.Reason)
		}
	}
	if len(resp.Unmet) != 2 {
		t.Fatalf("unknown installation owner must be reported for both repos: %+v", resp.Unmet)
	}
}

func TestPackPreflightGitHubAppProbeFailureIsNotMissingGrant(t *testing.T) {
	oldProbe := installationPermissionProbe
	t.Cleanup(func() { installationPermissionProbe = oldProbe })
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return nil, errors.New("unavailable")
	}
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	_, resp := getPackPreflight(t, srv, "2")
	if resp.Ready || len(resp.Unmet) != 1 || !strings.Contains(resp.Unmet[0].Reason, "could not read") || strings.Contains(resp.Unmet[0].Reason, "lacks") {
		t.Fatalf("probe failure: ready=%v unmet=%+v", resp.Ready, resp.Unmet)
	}
}

// The GitHub App rows link to the installation's settings page — where an
// operator accepts permission changes — instead of describing the navigation
// in prose (#21216).
func TestPackPreflightGitHubAppRowsLinkInstallationSettings(t *testing.T) {
	oldProbe := installationPermissionProbe
	t.Cleanup(func() { installationPermissionProbe = oldProbe })

	// Missing permission: the probe resolved, so the link uses its id and the
	// installation's account.
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{InstallationID: 55, Account: "testorg", Permissions: map[string]string{}}, nil
	}
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	srv.deps.Config.Project.Repos = []string{"testorg/one"}
	_, resp := getPackPreflight(t, srv, "2")
	const wantURL = "https://github.com/organizations/testorg/settings/installations/55"
	var linked bool
	for _, item := range resp.Unmet {
		if item.ID != config.PackRequirementGitHubAppPermissions {
			continue
		}
		if item.URL != wantURL {
			t.Errorf("url = %q, want %q", item.URL, wantURL)
		}
		linked = true
	}
	if !linked {
		t.Fatalf("no GitHub App requirement row: %+v", resp.Unmet)
	}

	// Probe failure: the link falls back to the CONFIGURED installation id
	// and the repo owner — a stale or suspended installation is exactly when
	// the operator needs that page, and the reason names the cause.
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return nil, errors.New("resolving installation 55: 404 Not Found")
	}
	srv.deps.GHAppAuth.AdoptInstallationID(55)
	_, resp = getPackPreflight(t, srv, "2")
	if len(resp.Unmet) != 1 {
		t.Fatalf("unmet = %+v, want one row", resp.Unmet)
	}
	if resp.Unmet[0].URL != wantURL {
		t.Errorf("probe-failure url = %q, want %q", resp.Unmet[0].URL, wantURL)
	}
	if !strings.Contains(resp.Unmet[0].Reason, "404 Not Found") {
		t.Errorf("probe-failure reason should name the cause: %s", resp.Unmet[0].Reason)
	}
}

func TestPackPreflightWithoutGitHubApp(t *testing.T) {
	srv := newFullServer(t)
	srv.deps.GHAppAuth = nil
	srv.deps.Config.Project.Repos = []string{"testorg/one", "testorg/two"}
	_, resp := getPackPreflight(t, srv, "2")
	if !resp.Ready || len(resp.Unmet) != 0 {
		t.Fatalf("no App configured: ready=%v unmet=%+v", resp.Ready, resp.Unmet)
	}
	_, resp = getPackPreflight(t, srv, "4")
	if !resp.Ready || len(resp.Unmet) != 0 || len(resp.Notes) == 0 {
		t.Fatalf("no App configured should only report tier notes: %+v", resp)
	}
}

func TestPackPreflightMissingPermissionUserAccountNamesBothSteps(t *testing.T) {
	oldProbe := installationPermissionProbe
	t.Cleanup(func() { installationPermissionProbe = oldProbe })
	installationPermissionProbe = func(context.Context, *ghpkg.AppAuth) (*ghpkg.InstallationInfo, error) {
		return &ghpkg.InstallationInfo{
			InstallationID: 156191969, Account: "testorg", AccountType: "User", AppSlug: "my-hive",
			Permissions: map[string]string{"metadata": "read"},
		}, nil
	}
	oldIdentity := appIdentityProbe
	t.Cleanup(func() { appIdentityProbe = oldIdentity })
	// The App is owned by a USER account here, which selects the personal
	// settings URL form rather than the organization one.
	appIdentityProbe = func(context.Context, *ghpkg.AppAuth) (ghpkg.AppIdentity, error) {
		return ghpkg.AppIdentity{Owner: "testorg", OwnerType: "User", Slug: "my-hive"}, nil
	}
	srv := newFullServer(t)
	srv.deps.GHAppAuth = &ghpkg.AppAuth{}
	srv.deps.Config.Governor.LiteLLM.Endpoint = "http://litellm:4000"
	srv.deps.Config.Governor.LiteLLM.DefaultModel = "m"
	srv.deps.Config.Project.Forge = config.ForgeGitHub
	srv.deps.Config.Project.Repos = []string{"git"}
	_, resp := getPackPreflight(t, srv, "6")
	var checked bool
	for _, item := range resp.Unmet {
		if item.ID != config.PackRequirementGitHubAppPermissions || !strings.Contains(item.Reason, "the App lacks `") {
			continue
		}
		checked = true
		if strings.HasPrefix(strings.TrimPrefix(item.URL, "https://github.com"), "/organizations/") {
			t.Errorf("user-account URL uses the organization form: %s", item.URL)
		}
		if item.URL != "https://github.com/settings/installations/156191969" {
			t.Errorf("URL = %q", item.URL)
		}
		for _, want := range []string{
			"Permissions & events",
			"https://github.com/settings/apps/my-hive/permissions",
			"https://github.com/settings/installations/156191969",
		} {
			if !strings.Contains(item.Reason, want) {
				t.Errorf("reason missing %q: %s", want, item.Reason)
			}
		}
		if !strings.Contains(item.Settings, "Developer settings") {
			t.Errorf("settings text does not name the App settings path: %s", item.Settings)
		}
	}
	if !checked {
		t.Fatalf("no missing-permission row: %+v", resp.Unmet)
	}
}
