package dashboard

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/crux/agentmode"
	"github.com/hivecommons/hive/pkg/apphealth"
	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Alert is one entry of /api/status `alerts` (hivecommons/hive#22447): a
// condition the operator can fix, with the page that fixes it. It is the
// single list the top bar renders, so producers add entries here instead of
// adding another status field and banner.
type Alert struct {
	// ID is stable per condition, e.g. "app_permission_missing:contents".
	ID string `json:"id"`
	// Severity is AlertSeverityWarn or AlertSeverityError.
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	// RemedyURL is the page where the condition is fixed; empty when no
	// working link can be built.
	RemedyURL string   `json:"remedy_url"`
	Steps     []string `json:"steps,omitempty"`
}

const (
	AlertSeverityWarn  = "warn"
	AlertSeverityError = "error"

	// alertIDGitHubApp is the App banner promoted into the list. The
	// dashboard already renders it as its own banner, so the alerts banner
	// skips this id.
	alertIDGitHubApp = "github_app"
	// alertIDAppPermissionMissingPrefix is followed by the permission name.
	alertIDAppPermissionMissingPrefix = "app_permission_missing:"
)

// statusAlerts is the `alerts` list of /api/status. It reads only state the
// background loops already computed, so serving it makes no GitHub call.
// Always non-nil, so the payload carries `[]` rather than null.
func (s *Server) statusAlerts() []Alert {
	alerts := []Alert{}
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
	if a, ok := s.githubAppAlertLocked(); ok {
		alerts = append(alerts, a)
	}
	return append(alerts, s.appPermissionAlerts...)
}

// githubAppAlertLocked promotes the App banner (githubAppRequired /
// githubAppPermIssue / githubAppState) into one alert with the banner's copy.
// The caller holds githubAppMu.
func (s *Server) githubAppAlertLocked() (Alert, bool) {
	if !s.githubAppRequired {
		return Alert{}, false
	}
	a := Alert{ID: alertIDGitHubApp, Severity: AlertSeverityError, Detail: s.githubAppPermIssue}
	switch s.githubAppState {
	case githubAppStateKeyMissingToken, githubAppStateKeyInvalidToken, githubAppStateNoAppAssignedToken:
		// Operator-side: no link, the user has nothing to install.
		a.Title = "GitHub App credentials pending - no action needed from you"
		return a, true
	case githubAppStateNotInstalledToken, "wrong-installation":
		a.Title = "GitHub App Not Installed"
	default:
		if s.githubAppPermIssue != "" {
			a.Title = "GitHub App - Insufficient Permissions"
		} else {
			a.Title = "GitHub App Not Installed"
		}
	}
	a.RemedyURL = s.githubAppInstallURL
	return a, true
}

// RefreshAppPermissionAlerts is the App permission preflight
// (hivecommons/hive#22447): it reads the installation's granted permissions
// once and replaces the app_permission_missing alerts with one per permission
// the enabled features need and the installation lacks. It runs on the App
// self-heal cadence, never per request. An unreadable installation leaves the
// previous alerts in place: the App banner reports credential failures, and a
// network blip must not clear a real gap.
func (s *Server) RefreshAppPermissionAlerts(ctx context.Context) {
	if s == nil || s.deps == nil || s.deps.Config == nil || s.deps.GHAppAuth == nil {
		s.setAppPermissionAlerts(nil)
		return
	}
	cfg := s.deps.Config
	info, err := installationPermissionProbe(ctx, s.deps.GHAppAuth)
	if err != nil || info == nil {
		return
	}
	required := apphealth.RequiredPermissions(workflowPushingLane(cfg), ghpkg.WebhookSecretSource() != ghpkg.WebhookSecretSourceNone)
	missing := apphealth.PreflightPermissions(info, required)
	remedy := s.appPermissionRemedyURL(info)
	alerts := make([]Alert, 0, len(missing))
	for _, m := range missing {
		alerts = append(alerts, appPermissionAlert(m, remedy))
	}
	s.setAppPermissionAlerts(alerts)
}

func (s *Server) setAppPermissionAlerts(alerts []Alert) {
	if s == nil {
		return
	}
	s.githubAppMu.Lock()
	defer s.githubAppMu.Unlock()
	s.appPermissionAlerts = alerts
}

// appPermissionRemedyURL is the App's Permissions & events page for the
// installation's account (else project.org), GHE-aware. Shared by the
// preflight alerts and the webhook-create 412 so both link the same page.
func (s *Server) appPermissionRemedyURL(info *ghpkg.InstallationInfo) string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return ""
	}
	owner := s.deps.Config.Project.Org
	if info != nil && strings.TrimSpace(info.Account) != "" {
		owner = info.Account
	}
	return s.appPermissionsURL(owner, info)
}

func appPermissionAlert(m apphealth.MissingPermission, remedy string) Alert {
	granted := m.Granted
	if granted == "" {
		granted = "none"
	}
	return Alert{
		ID:        alertIDAppPermissionMissingPrefix + m.Name,
		Severity:  AlertSeverityWarn,
		Title:     fmt.Sprintf("GitHub App permission missing: %s: %s", m.Name, m.Level),
		Detail:    fmt.Sprintf("The GitHub App installation grants %s: %s; this hive needs %s: %s.", m.Name, granted, m.Name, m.Level),
		RemedyURL: remedy,
		Steps: []string{
			fmt.Sprintf("The App owner adds %s: %s on the App's Permissions & events page.", m.Name, m.Level),
			"The installation owner accepts the new permissions on the installation page (Review request, then Accept new permissions).",
		},
	}
}

// workflowPushingLane reports whether an enabled lane pushes workflow files:
// the CI-maintainer lane with a push-capable mode, the same rule the pack
// preflight uses.
func workflowPushingLane(cfg *config.Config) bool {
	if cfg == nil {
		return false
	}
	for name, a := range cfg.Agents {
		if !a.Enabled {
			continue
		}
		role := a.Role
		if role == "" {
			role = name
		}
		if role != "ci-maintainer" {
			continue
		}
		if mode, ok := agentmode.ParseAgentMode(a.Mode); ok && mode.CanPush() {
			return true
		}
	}
	return false
}
