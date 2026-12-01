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
	found = false
	scannerFound := false
	for _, item := range resp.Unmet {
		if item.ID != config.PackRequirementGitHubAppPermissions {
			continue
		}
		if strings.Contains(item.Reason, "App lacks `workflows") {
			t.Errorf("tier limit mislabeled as missing grant: %s", item.Reason)
		}
		if strings.Contains(item.Reason, "ci-maintainer") && strings.Contains(item.Reason, "contributor tier") && strings.Contains(item.Reason, "trusted tier") {
			found = true
		}
		if strings.Contains(item.Reason, "scanner agent's newcomer tier") && strings.Contains(item.Reason, "trusted tier") {
			scannerFound = true
		}
	}
	if !found {
		t.Fatalf("workflow tier limit not reported: %+v", resp.Unmet)
	}
	if !scannerFound {
		t.Fatalf("scanner workflow tier limit not reported: %+v", resp.Unmet)
	}
	// Advisory scanners do not attempt fixes and should not produce a limit.
	_, resp = getPackPreflight(t, srv, "2")
	if !resp.Ready || len(resp.Unmet) != 0 {
		t.Fatalf("advisory scanner should not report a tier limit: %+v", resp.Unmet)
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

func TestPackPreflightWithoutGitHubApp(t *testing.T) {
	srv := newFullServer(t)
	srv.deps.GHAppAuth = nil
	srv.deps.Config.Project.Repos = []string{"testorg/one", "testorg/two"}
	_, resp := getPackPreflight(t, srv, "2")
	if !resp.Ready || len(resp.Unmet) != 0 {
		t.Fatalf("no App configured: ready=%v unmet=%+v", resp.Ready, resp.Unmet)
	}
	_, resp = getPackPreflight(t, srv, "4")
	for _, item := range resp.Unmet {
		if item.ID == config.PackRequirementGitHubAppPermissions && !strings.Contains(item.Reason, "tier does not carry") {
			t.Errorf("no App configured should only report tier limits: %s", item.Reason)
		}
	}
}
