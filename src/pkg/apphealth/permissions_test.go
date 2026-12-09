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
		PermissionGapContext{
			AppSlug:       "hive-app",
			AppOwner:      "app-owner-org",
			AppOwnerType:  "Organization",
			SourceAppSlug: "hive-source",
			APIURL:        "",
		},
	)
	for _, want := range []string{
		"`checks: read`", "`workflows: write`",
		"the source App `hive-source` declares",
		"2 permissions",
		"https://github.com/organizations/app-owner-org/settings/apps/hive-app/permissions",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q: %s", want, msg)
		}
	}
	// The link must point at the App OWNER, never a guessed installation account.
	if strings.Contains(msg, "organizations/acme") {
		t.Errorf("message built a link from a guessed account: %s", msg)
	}
	if PermissionGapMessage(nil, PermissionGapContext{AppSlug: "hive-app"}) != "" {
		t.Error("empty gap list must render an empty message")
	}
}

func TestPermissionGapMessageOmitsLinkWithoutAppOwner(t *testing.T) {
	msg := PermissionGapMessage(
		[]PermissionRequirement{{Permission: PermissionChecks, Level: PermissionLevelRead}},
		PermissionGapContext{AppSlug: "hive-app", APIURL: ""},
	)
	if strings.Contains(msg, "https://github.com") {
		t.Errorf("message emitted a guessed settings URL with no owner: %s", msg)
	}
	if !strings.Contains(msg, "on the App's Permissions & events page") {
		t.Errorf("message lacks the no-link remedy: %s", msg)
	}
	if !strings.Contains(msg, "1 permission") || strings.Contains(msg, "1 permissions") {
		t.Errorf("singular permission not pluralised correctly: %s", msg)
	}
}

func TestPermissionGapMessageReportsInstallationPendingSeparately(t *testing.T) {
	msg := PermissionGapMessage(
		[]PermissionRequirement{{Permission: PermissionOrganizationHooks, Level: PermissionLevelWrite}},
		PermissionGapContext{
			AppSlug:             "hive-app",
			AppOwner:            "app-owner",
			SourceAppSlug:       "hive-source",
			InstallationPending: []PermissionRequirement{{Permission: PermissionWorkflows, Level: PermissionLevelWrite}},
		},
	)
	if !strings.Contains(msg, "The installation has not accepted: `workflows: write`") {
		t.Errorf("message did not separate the unaccepted installation grant: %s", msg)
	}
}

func requirementLevel(reqs []PermissionRequirement, permission string) string {
	for _, r := range reqs {
		if r.Permission == permission {
			return r.Level
		}
	}
	return ""
}

func TestMergePermissionManifest(t *testing.T) {
	compiled := []PermissionRequirement{
		{Permission: PermissionIssues, Level: PermissionLevelWrite, Feature: "issues"},
		{Permission: PermissionContents, Level: PermissionLevelRead, Feature: "contents"},
		{Permission: PermissionChecks, Level: PermissionLevelRead, Feature: "checks"},
	}
	m := &PermissionManifest{AppSlug: "hive-app", Version: CompiledPermissionsVersion + 2, Permissions: []PermissionManifestEntry{
		// Hub wins on a higher level.
		{Name: PermissionContents, Level: "write", Feature: "pushing fixes"},
		// A lower level never downgrades the compiled requirement.
		{Name: PermissionIssues, Level: "read"},
		// A permission the compiled table does not know is added.
		{Name: "actions", Level: "read", Feature: "reading workflow runs"},
		// Gated on a newer hive than this one: skipped.
		{Name: "deployments", Level: "write", MinHiveVersion: "v6.2.0"},
		// Gated on this hive's release line or older: applied.
		{Name: "statuses", Level: "read", MinHiveVersion: "v6.1.0"},
	}}

	merged, applied := MergePermissionManifest(compiled, m, "hive-app", "6.1.3-4-gabcdef0")
	if !applied {
		t.Fatal("a current manifest for this App was not applied")
	}
	for perm, want := range map[string]string{
		PermissionContents: "write",
		PermissionIssues:   PermissionLevelWrite,
		PermissionChecks:   PermissionLevelRead,
		"actions":          "read",
		"statuses":         "read",
		"deployments":      "",
	} {
		if got := requirementLevel(merged, perm); got != want {
			t.Errorf("merged[%s] = %q, want %q (all: %+v)", perm, got, want, merged)
		}
	}
	if merged[1].Feature != "pushing fixes" {
		t.Errorf("raised requirement keeps the compiled feature %q, want the manifest's", merged[1].Feature)
	}
	if merged[3].Permission != "actions" {
		t.Errorf("unknown permission not appended after the compiled ones: %+v", merged)
	}
	if compiled[1].Level != PermissionLevelRead {
		t.Errorf("merge mutated the compiled slice: %+v", compiled)
	}

	// An older manifest than the compiled set is ignored.
	old := &PermissionManifest{AppSlug: "hive-app", Version: CompiledPermissionsVersion - 1, Permissions: m.Permissions}
	if got, applied := MergePermissionManifest(compiled, old, "hive-app", "6.1.3"); applied || len(got) != len(compiled) || requirementLevel(got, PermissionContents) != PermissionLevelRead {
		t.Errorf("older manifest applied: applied=%v %+v", applied, got)
	}
	// Another App's manifest is ignored.
	if _, applied := MergePermissionManifest(compiled, m, "other-app", "6.1.3"); applied {
		t.Error("manifest for another App applied")
	}
	// No manifest: the compiled table alone.
	if got, applied := MergePermissionManifest(compiled, nil, "hive-app", "6.1.3"); applied || len(got) != len(compiled) {
		t.Errorf("nil manifest: applied=%v %+v", applied, got)
	}
	// An unknown (development) hive version skips every gated entry.
	merged, _ = MergePermissionManifest(compiled, m, "hive-app", "0.0.0-dev")
	if requirementLevel(merged, "statuses") != "" || requirementLevel(merged, "actions") != "read" {
		t.Errorf("dev build merge = %+v, want gated entries skipped and ungated kept", merged)
	}
}

func TestRequiredPermissionsWithManifestNeedsRepos(t *testing.T) {
	isolateWebhookSecretState(t)
	m := &PermissionManifest{AppSlug: "hive-app", Version: CompiledPermissionsVersion, Permissions: []PermissionManifestEntry{{Name: "actions", Level: "read"}}}
	if reqs, applied := RequiredPermissionsWithManifest(&config.Config{}, m, "hive-app", "6.1.0"); applied || len(reqs) != 0 {
		t.Fatalf("no-repo hive required %+v (applied=%v), want none", reqs, applied)
	}
	reqs, applied := RequiredPermissionsWithManifest(cfgWithRepos(), m, "hive-app", "6.1.0")
	if !applied || !hasRequirement(reqs, "actions") || !hasRequirement(reqs, PermissionIssues) {
		t.Fatalf("repo hive = %+v (applied=%v), want compiled plus actions", reqs, applied)
	}
}

func TestHiveVersionAtLeast(t *testing.T) {
	cases := []struct {
		have, min string
		want      bool
	}{
		{"6.1.0", "v6.1.0", true},
		{"v6.2.0", "6.1.9", true},
		{"6.1.0-7-gabc", "6.1.0", true},
		{"6.0.9", "6.1.0", false},
		{"6", "6.0.0", true},
		{"", "6.0.0", false},
		{"unknown", "6.0.0", false},
		{"6.1.0", "not-a-version", false},
	}
	for _, c := range cases {
		if got := hiveVersionAtLeast(c.have, c.min); got != c.want {
			t.Errorf("hiveVersionAtLeast(%q, %q) = %v, want %v", c.have, c.min, got, c.want)
		}
	}
}

// TestPermissionGapMessagePendingOnly pins the case where the App declares the
// permission but the installation has not accepted the update: that is still a
// gap and must raise copy, not an empty message.
func TestPermissionGapMessagePendingOnly(t *testing.T) {
	msg := PermissionGapMessage(nil, PermissionGapContext{
		AppSlug:             "hive-app",
		AppOwner:            "app-owner",
		InstallationPending: []PermissionRequirement{{Permission: PermissionOrganizationHooks, Level: PermissionLevelWrite}},
	})
	if msg == "" {
		t.Fatal("pending-only gap rendered an empty message")
	}
	if !strings.Contains(msg, "declares `organization_hooks: write`, but this installation has not accepted the permission update") {
		t.Errorf("pending-only message is not explicit: %s", msg)
	}
	if strings.Contains(msg, "missing 0") {
		t.Errorf("pending-only message claims zero missing permissions: %s", msg)
	}
}
