package dashboard

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/apphealth"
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
