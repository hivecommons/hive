package apphealth

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// isolateWebhookSecretState clears the per-hive webhook secret and relay key
// sources so tests reason about a hive that has nothing configured yet.
func isolateWebhookSecretState(t *testing.T) {
	t.Helper()
	t.Setenv(github.WebhookSecretEnvVar, "")
	dir := t.TempDir()
	restoreSecret := github.SetWebhookSecretPathForTest(filepath.Join(dir, "webhook-secret.key"))
	t.Cleanup(restoreSecret)
	restoreRelay := github.SetWebhookRelayKeyPathForTest(filepath.Join(dir, "webhook-relay.key"))
	t.Cleanup(restoreRelay)
}

func cfgWithRepos() *config.Config {
	return &config.Config{Project: config.ProjectConfig{Org: "acme", Repos: []string{"widget"}}}
}

func TestRequiredPermissionsDefaults(t *testing.T) {
	isolateWebhookSecretState(t)

	reqs := RequiredPermissions(cfgWithRepos())
	got := map[string]string{}
	for _, r := range reqs {
		got[r.Permission] = r.Level
	}
	for perm, want := range map[string]string{
		PermissionIssues:       PermissionLevelWrite,
		PermissionPullRequests: PermissionLevelWrite,
		PermissionContents:     PermissionLevelRead,
		PermissionChecks:       PermissionLevelRead,
		// The contributor lane is default-on, so workflows: write is required.
		PermissionWorkflows: PermissionLevelWrite,
	} {
		if got[perm] != want {
			t.Errorf("required[%s] = %q, want %q (all: %+v)", perm, got[perm], want, reqs)
		}
	}
	// No webhook configured yet, so no organization_hooks requirement.
	if _, ok := got[PermissionOrganizationHooks]; ok {
		t.Errorf("organization_hooks required without a configured webhook: %+v", reqs)
	}
}

func TestRequiredPermissionsFollowEnabledFeatures(t *testing.T) {
	isolateWebhookSecretState(t)

	// No repos: nothing to require.
	if reqs := RequiredPermissions(&config.Config{}); len(reqs) != 0 {
		t.Fatalf("no-repo hive required %+v, want none", reqs)
	}

	// Configure a per-hive secret: organization_hooks becomes required.
	if _, err := github.GenerateWebhookSecret(); err != nil {
		t.Fatalf("generate webhook secret: %v", err)
	}
	reqs := RequiredPermissions(cfgWithRepos())
	if !hasRequirement(reqs, PermissionOrganizationHooks) {
		t.Fatalf("organization_hooks not required with a configured webhook: %+v", reqs)
	}

	// Disable the contributor lane: workflows: write is no longer needed.
	off := false
	cfg := cfgWithRepos()
	cfg.AutoMerge.ContributorLane.Enabled = &off
	reqs = RequiredPermissions(cfg)
	if hasRequirement(reqs, PermissionWorkflows) {
		t.Fatalf("workflows required with the contributor lane disabled: %+v", reqs)
	}
}

func hasRequirement(reqs []PermissionRequirement, permission string) bool {
	for _, r := range reqs {
		if r.Permission == permission {
			return true
		}
	}
	return false
}

func TestMissingPermissions(t *testing.T) {
	reqs := []PermissionRequirement{
		{Permission: PermissionIssues, Level: PermissionLevelWrite},
		{Permission: PermissionPullRequests, Level: PermissionLevelWrite},
		{Permission: PermissionContents, Level: PermissionLevelRead},
		{Permission: PermissionChecks, Level: PermissionLevelRead},
	}
	granted := map[string]string{
		"issues":        "write",
		"pull_requests": "read",  // read does not satisfy write
		"contents":      "admin", // admin satisfies read
	}
	missing := MissingPermissions(granted, reqs)
	if len(missing) != 2 {
		t.Fatalf("missing = %+v, want 2 (pull_requests, checks)", missing)
	}
	if missing[0].Permission != PermissionPullRequests || missing[1].Permission != PermissionChecks {
		t.Fatalf("missing order = %+v", missing)
	}
	if got := MissingPermissions(map[string]string{"issues": "write", "pull_requests": "write", "contents": "read", "checks": "read"}, reqs); len(got) != 0 {
		t.Fatalf("healthy grants reported missing: %+v", got)
	}
}

func TestGrantSatisfies(t *testing.T) {
	cases := []struct {
		granted, required string
		want              bool
	}{
		{"write", "write", true},
		{"admin", "write", true},
		{"read", "write", false},
		{"write", "read", true},
		{"admin", "read", true},
		{"none", "read", false},
		{"", "read", false},
	}
	for _, c := range cases {
		if got := grantSatisfies(c.granted, c.required); got != c.want {
			t.Errorf("grantSatisfies(%q,%q) = %v, want %v", c.granted, c.required, got, c.want)
		}
	}
}

func TestPermissionGapMessageNamesGapsAndSettingsURL(t *testing.T) {
	msg := PermissionGapMessage(
		[]PermissionRequirement{
			{Permission: PermissionChecks, Level: PermissionLevelRead, Feature: "reading CI check runs"},
			{Permission: PermissionWorkflows, Level: PermissionLevelWrite, Feature: "merging workflow-file changes"},
		},
		"acme", "hive-app", "",
	)
	for _, want := range []string{
		"`checks: read`", "`workflows: write`",
		"https://github.com/organizations/acme/settings/apps/hive-app/permissions",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q: %s", want, msg)
		}
	}
	if PermissionGapMessage(nil, "acme", "hive-app", "") != "" {
		t.Error("empty gap list must render an empty message")
	}
}
