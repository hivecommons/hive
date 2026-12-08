package apphealth

import (
	"testing"

	"github.com/hivecommons/hive/pkg/github"
)

func fullGrant() map[string]string {
	return map[string]string{
		"issues": "write", "pull_requests": "write", "contents": "write",
		"checks": "read", "workflows": "write", github.PermissionOrganizationHooks: "write",
	}
}

// One entry per missing permission, naming it and the level the hive needs.
func TestPreflightPermissions_OneEntryPerMissingPermission(t *testing.T) {
	perms := fullGrant()
	perms["contents"] = "read"
	delete(perms, "workflows")
	info := &github.InstallationInfo{Permissions: perms}

	got := PreflightPermissions(info, RequiredPermissions(true, false))
	if len(got) != 2 {
		t.Fatalf("missing = %+v, want exactly contents and workflows", got)
	}
	if got[0] != (MissingPermission{Name: "contents", Level: "write", Granted: "read"}) {
		t.Errorf("missing[0] = %+v, want contents write (granted read)", got[0])
	}
	if got[1] != (MissingPermission{Name: "workflows", Level: "write", Granted: ""}) {
		t.Errorf("missing[1] = %+v, want workflows write (not granted)", got[1])
	}
}

func TestPreflightPermissions_HealthyIsEmpty(t *testing.T) {
	info := &github.InstallationInfo{Permissions: fullGrant()}
	if got := PreflightPermissions(info, RequiredPermissions(true, true)); len(got) != 0 {
		t.Fatalf("fully granted installation reported missing %+v", got)
	}
}

func TestPreflightPermissions_AdminSatisfiesWrite(t *testing.T) {
	perms := fullGrant()
	perms["contents"] = "admin"
	info := &github.InstallationInfo{Permissions: perms}
	if got := PreflightPermissions(info, RequiredPermissions(false, false)); len(got) != 0 {
		t.Fatalf("admin did not satisfy write: %+v", got)
	}
}

func TestPreflightPermissions_NilInfoIsNoVerdict(t *testing.T) {
	if got := PreflightPermissions(nil, RequiredPermissions(true, true)); got != nil {
		t.Fatalf("nil installation produced %+v, want nil", got)
	}
}

func TestRequiredPermissions_FeatureGated(t *testing.T) {
	base := RequiredPermissions(false, false)
	for name, level := range map[string]string{"issues": "write", "pull_requests": "write", "contents": "write", "checks": "read"} {
		if base[name] != level {
			t.Errorf("base[%s] = %q, want %q", name, base[name], level)
		}
	}
	if _, ok := base["workflows"]; ok {
		t.Error("workflows required with no workflow-pushing lane")
	}
	if _, ok := base[github.PermissionOrganizationHooks]; ok {
		t.Error("organization_hooks required with webhooks not configured")
	}
	if RequiredPermissions(true, false)["workflows"] != "write" {
		t.Error("workflows: write not required for a workflow-pushing lane")
	}
	if RequiredPermissions(false, true)[github.PermissionOrganizationHooks] != "write" {
		t.Error("organization_hooks: write not required with webhooks configured")
	}

	perms := fullGrant()
	delete(perms, github.PermissionOrganizationHooks)
	info := &github.InstallationInfo{Permissions: perms}
	if got := PreflightPermissions(info, RequiredPermissions(true, false)); len(got) != 0 {
		t.Errorf("organization_hooks reported missing without webhooks: %+v", got)
	}
	if got := PreflightPermissions(info, RequiredPermissions(true, true)); len(got) != 1 || got[0].Name != github.PermissionOrganizationHooks {
		t.Errorf("with webhooks configured, missing = %+v, want organization_hooks", got)
	}
}
