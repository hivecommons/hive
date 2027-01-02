package dashboard

// check is one row of the health summary the dashboard serves (deep health,
// spoke heartbeats): a named pass/warn/fail with its detail line. It was
// healthSummaryFor's own type; it moved to package scope so health helpers
// outside server.go can append rows too.
type check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	// DocsURL links a check to the docs page that explains it (kick_refusal).
	DocsURL string `json:"docs_url,omitempty"`
	// Onboarding/GuideStep mark setup problems the Getting Started guide
	// has a step for (see OnboardingIssue); the SPA renders a guide tip.
	Onboarding bool   `json:"onboarding,omitempty"`
	GuideStep  string `json:"guideStep,omitempty"`
}

// appendExternalVerdictGrantHealth adds the authenticated health-summary warn
// row for review.external_verdicts grant drift, so healthSummaryFor stays
// flat. The public /api/health/deep response deliberately omits these grant
// identities and repository names; the opt-in public snapshot does not:
// /api/snapshot (HubView AutoSnapshot) serves the whole status payload,
// including this row's grant logins and repository names.
func (s *Server) appendExternalVerdictGrantHealth(checks []check, warns int) ([]check, int) {
	if s.deps == nil {
		return checks, warns
	}
	if detail, drifted := externalVerdictGrantCoverageHealth(s.deps.Config); drifted {
		checks = append(checks, check{Name: "review_verdict_grants", Status: "warn", Detail: detail})
		warns++
	}
	return checks, warns
}
