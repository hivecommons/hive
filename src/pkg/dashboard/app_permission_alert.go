package dashboard

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/apphealth"
	"github.com/hivecommons/hive/pkg/github"
)

// GitHub App permission preflight banners (hivecommons/hive#22441).
//
// apphealth.RequiredPermissions is the table of permissions the hive's enabled
// features need; this file turns the gaps into the dashboard's existing
// system-alert banners (the `systemAlerts` list in /api/status). One alert per
// missing permission, so a banner disappears the moment that single grant
// lands rather than waiting for all of them.

// appPermissionAlertPrefix keys the per-permission "App is missing a
// permission" banners. Keep the prefix so ClearSystemAlertsExcept can expire
// the ones no longer missing on the next pass.
const appPermissionAlertPrefix = "github-app-missing-permission:"

// appPermissionAlertSeverity is a warning: the hive still works, but the
// affected feature will fail or degrade when it reaches the missing grant.
const appPermissionAlertSeverity = "warning"

// appPermissionPreflightInterval bounds how often the preflight calls GitHub.
// The installation's grants change only when an owner accepts a permission
// update, so ten minutes is frequent enough to surface a fix promptly without
// adding meaningful API traffic.
const appPermissionPreflightInterval = 10 * time.Minute

// appPermissionAlertID is the banner id for one missing permission.
func appPermissionAlertID(permission string) string {
	return appPermissionAlertPrefix + permission
}

// reconcileAppPermissionAlerts is level-triggered: missing is the complete
// current set, so any previously raised permission banner not in it is cleared.
// Each missing permission gets its own alert naming that grant and the App
// settings URL, so granting one removes exactly that banner.
func (s *Server) reconcileAppPermissionAlerts(missing []apphealth.PermissionRequirement, account, appSlug, apiURL string) {
	remedyURL := ""
	if len(missing) > 0 {
		remedyURL = github.AppAuthDiagnosis{ExpectedAccount: account, AppSlug: appSlug, APIURL: apiURL}.AppPermissionsURL()
	}
	s.systemAlertsMu.Lock()
	s.appPermissionAlertRemedyURL = remedyURL
	s.systemAlertsMu.Unlock()
	keep := make(map[string]struct{}, len(missing))
	for _, m := range missing {
		id := appPermissionAlertID(m.Permission)
		keep[id] = struct{}{}
		msg := apphealth.PermissionGapMessage([]apphealth.PermissionRequirement{m}, account, appSlug, apiURL)
		s.AddSystemAlert(id, appPermissionAlertSeverity, msg)
	}
	s.ClearSystemAlertsExcept(appPermissionAlertPrefix, keep)
}

// StartAppPermissionPreflight runs the permission preflight from a background
// ticker. It is safe to call once from Start(); the first probe runs after one
// interval so a rolling pod restart never adds startup GitHub traffic.
func (s *Server) StartAppPermissionPreflight(ctx context.Context) {
	go func() {
		t := time.NewTicker(appPermissionPreflightInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.runAppPermissionPreflight(ctx)
			}
		}
	}()
}

// runAppPermissionPreflight probes the installation's granted permissions and
// reconciles the banners. A probe error is treated as "no new information" and
// leaves the existing banners alone: a transient GitHub outage must not make a
// real permission gap disappear.
func (s *Server) runAppPermissionPreflight(ctx context.Context) {
	if s.deps == nil || s.deps.Config == nil {
		return
	}
	auth := s.deps.GHAppAuth
	if auth == nil {
		// Token-authenticated hive: there is no installation to check.
		s.reconcileAppPermissionAlerts(nil, "", "", "")
		return
	}
	info, err := installationPermissionProbe(ctx, auth)
	if err != nil || info == nil {
		return
	}
	cfg := s.deps.Config
	missing := apphealth.MissingPermissions(info.Permissions, apphealth.RequiredPermissions(cfg))
	s.reconcileAppPermissionAlerts(missing, info.Account, info.AppSlug, cfg.GitHub.APIURL)
}
