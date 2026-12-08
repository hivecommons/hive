package dashboard

import "strings"

// Alert is one entry of /api/status `alerts` (hivecommons/hive#22447): a
// condition the operator can fix, with the page that fixes it. It is one
// machine-readable list over state the hive already computes (the App banner
// and the per-permission system alerts the App permission preflight in
// app_permission_alert.go raises), so a client reads one field instead of
// learning every banner's shape.
type Alert struct {
	// ID is stable per condition: "github_app" for the App banner, the
	// system alert id ("github-app-missing-permission:<name>") otherwise.
	ID string `json:"id"`
	// Severity is AlertSeverityWarn or AlertSeverityError.
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	// RemedyURL is the page where the condition is fixed; empty when no
	// working link can be built.
	RemedyURL string `json:"remedy_url"`
}

const (
	AlertSeverityWarn  = "warn"
	AlertSeverityError = "error"

	// alertIDGitHubApp is the App banner promoted into the list. The
	// dashboard keeps rendering it from the githubApp* status fields.
	alertIDGitHubApp = "github_app"
)

// statusAlerts is the `alerts` list of /api/status. It reads only state the
// background loops already computed, so serving it makes no GitHub call.
// Always non-nil, so the payload carries `[]` rather than null.
func (s *Server) statusAlerts() []Alert {
	alerts := []Alert{}
	if a, ok := s.githubAppAlert(); ok {
		alerts = append(alerts, a)
	}
	return append(alerts, s.appPermissionStatusAlerts()...)
}

// githubAppAlert promotes the App banner (githubAppRequired /
// githubAppPermIssue / githubAppState) into one alert with the banner's copy.
// The banner's own status fields are unchanged.
func (s *Server) githubAppAlert() (Alert, bool) {
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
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

// appPermissionStatusAlerts lists the preflight's per-permission system
// alerts (appPermissionAlertPrefix) as Alerts, keeping their ids and copy and
// adding the App permissions page as a structured remedy_url.
func (s *Server) appPermissionStatusAlerts() []Alert {
	s.systemAlertsMu.RLock()
	defer s.systemAlertsMu.RUnlock()
	var alerts []Alert
	for _, sa := range s.systemAlerts {
		permission, ok := strings.CutPrefix(sa.ID, appPermissionAlertPrefix)
		if !ok {
			continue
		}
		alerts = append(alerts, Alert{
			ID:        sa.ID,
			Severity:  AlertSeverityWarn,
			Title:     "GitHub App permission missing: " + permission,
			Detail:    sa.Message,
			RemedyURL: s.appPermissionAlertRemedyURL,
		})
	}
	return alerts
}
