package dashboard

import (
	"net/http"
	"strings"
)

// Server-side getting-started checks (hivecommons/hive#22979, RFC #22969
// "Getting-started gate"). The browser used to derive these from the status
// payload in js/welcome.js (welcomeStepDone / refreshWelcomeAutoChecks); the
// same derivation now runs here so the gate can be driven from one source:
// GET /api/onboarding/status and the `onboarding` block of every status
// stream frame. The gate is presentation only: nothing here refuses any
// other API.

// Getting-started step ids. They match the Getting Started guide's
// WELCOME_STEPS ids in js/welcome.js.
const (
	OnboardingStepGitHubApp = GuideStepGitHubApp
	OnboardingStepLogins    = "logins"
)

// OnboardingStep is one required getting-started step.
type OnboardingStep struct {
	ID     string `json:"id"`
	Done   bool   `json:"done"`
	Reason string `json:"reason"`
}

// OnboardingStatus is the getting-started state: the required steps in
// guide order, and whether all of them are done.
type OnboardingStatus struct {
	Done  bool             `json:"done"`
	Steps []OnboardingStep `json:"steps"`
}

// onboardingStatusFor derives the required getting-started steps from a
// status payload whose GitHub App fields are final (see UpdateStatusIfFresh).
// Pure: no locks, no I/O. A nil payload (hive still starting) reports every
// step not done.
func onboardingStatusFor(status *StatusPayload) *OnboardingStatus {
	steps := []OnboardingStep{
		onboardingGitHubAppStep(status),
		onboardingLoginsStep(status),
	}
	done := true
	for _, st := range steps {
		if !st.Done {
			done = false
		}
	}
	return &OnboardingStatus{Done: done, Steps: steps}
}

// onboardingGitHubAppStep: the forge app is installed and reachable. Uses the
// same fields the Forge App banner and the guide's github-app step read.
func onboardingGitHubAppStep(status *StatusPayload) OnboardingStep {
	st := OnboardingStep{ID: OnboardingStepGitHubApp}
	switch {
	case status == nil:
		st.Reason = "The hive is still starting; setup state is not known yet."
	case status.GitHubAppInstallMissing || status.GitHubAppState == githubAppStateNotInstalledToken:
		st.Reason = "The Forge App is not installed on this hive's project."
	case status.GitHubAppRequired && ghAppStateOperatorSide(status.GitHubAppState):
		st.Reason = "The Forge App credentials are missing or invalid; the hub operator must supply them."
	case status.GitHubAppRequired:
		reason := "The Forge App cannot act on this hive's project yet."
		if msg := strings.TrimSpace(status.GitHubAppPermIssue); msg != "" {
			reason = msg
		}
		st.Reason = reason
	case status.GitHubReachability != nil:
		host := strings.TrimSpace(status.GitHubReachability.Host)
		if host == "" {
			host = "the forge"
		}
		st.Reason = "The Forge App is installed but " + host + " cannot be reached from this hive."
	default:
		st.Done = true
		st.Reason = "The Forge App is installed and reachable."
	}
	return st
}

// ghAppStateOperatorSide mirrors GH_APP_OPERATOR_STATES in the SPA: App
// failures the hub operator, not the hive owner, has to fix.
func ghAppStateOperatorSide(state string) bool {
	switch strings.TrimSpace(state) {
	case githubAppStateKeyMissingToken, githubAppStateKeyInvalidToken, githubAppStateNoAppAssignedToken:
		return true
	}
	return false
}

// onboardingLoginsStep: at least one model provider is signed in, judged
// from the per-agent auth probe already carried on the status payload
// (authKnown / authAvailable), the agent's run state and the pane login
// prompt (needsLogin).
func onboardingLoginsStep(status *StatusPayload) OnboardingStep {
	st := OnboardingStep{ID: OnboardingStepLogins}
	switch {
	case status == nil:
		st.Reason = "The hive is still starting; setup state is not known yet."
		return st
	case len(status.Agents) == 0:
		st.Reason = "No agents are configured, so no model provider is signed in."
		return st
	}
	for _, a := range status.Agents {
		if agentProviderSignedIn(a) {
			st.Done = true
			provider := strings.TrimSpace(a.CLI)
			if provider == "" {
				provider = "a model provider"
			}
			st.Reason = "Signed in to " + provider + " (agent " + a.Name + ")."
			return st
		}
	}
	st.Reason = "No model provider is signed in yet; log in once per method from an agent card."
	return st
}

// agentProviderSignedIn reports whether the agent's backend has working
// credentials. The pane login prompt (needsLogin) always means no. Otherwise
// either the auth probe confirmed credentials, or the agent is running: the
// probe deliberately reports "no opinion" (authKnown=false) for a running
// interactive agent with no login prompt, because a running agent is itself
// the positive evidence that it is signed in (crux AgentAuthState rule 2).
func agentProviderSignedIn(a FrontendAgent) bool {
	if a.NeedsLogin {
		return false
	}
	if a.AuthKnown {
		return a.AuthAvailable
	}
	return a.State == "running"
}

// handleOnboardingStatus serves GET /api/onboarding/status: the required
// getting-started steps, each with id, done and a one-line reason. Signed-in
// only: the auth middleware refuses unauthenticated callers before this
// runs, and the handler refuses any request that reaches it without a
// resolved identity.
func (s *Server) handleOnboardingStatus(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Hive-User") == "" && r.Header.Get("X-Hive-Role") == "" {
		jsonError(w, "sign in to read onboarding status", http.StatusUnauthorized)
		return
	}
	s.statusMu.RLock()
	var out *OnboardingStatus
	if s.status != nil && s.status.Onboarding != nil {
		out = s.status.Onboarding
	} else {
		out = onboardingStatusFor(s.status)
	}
	s.statusMu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, out)
}
