package dashboard

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
)

// Server-side getting-started checks (hivecommons/hive#22979, RFC #22969
// "Getting-started gate", and the first-time skin). The browser used to derive
// these from the status payload in js/welcome.js (welcomeStepDone /
// refreshWelcomeAutoChecks); the same derivation now runs here so the gate can
// be driven from one source: GET /api/onboarding/status and the `onboarding`
// block of every status stream frame. The gate is presentation only: nothing
// here refuses any other API.

// Getting-started step ids. They match the Getting Started guide's
// WELCOME_STEPS ids in js/welcome.js.
const (
	OnboardingStepGitHubApp = GuideStepGitHubApp
	OnboardingStepMethods   = config.OnboardingStepMethods
	OnboardingStepLogins    = "logins"
)

// First-time reclaim window constants. A hive the hub provisioned must finish
// the three first-time conditions within this window or it is eligible for
// reclaim. The spoke never chooses the window: it renders a deadline the
// provisioner stamped (HIVE_PROVISIONED_AT or HIVE_RECLAIM_DEADLINE). Keeping
// the TTL named here is what stops the browser and the server disagreeing.
const (
	// FirstTimeReclaimTTL is the 24-hour window the owner specified.
	FirstTimeReclaimTTL = 24 * time.Hour
	// EnvProvisionedAt is the RFC3339 instant the provisioner created this
	// hive. The deadline is this plus FirstTimeReclaimTTL.
	EnvProvisionedAt = "HIVE_PROVISIONED_AT"
	// EnvReclaimDeadline is an explicit RFC3339 deadline. It wins over
	// EnvProvisionedAt when both are set, so a provisioner that already
	// computed the deadline does not have to also expose the start.
	EnvReclaimDeadline = "HIVE_RECLAIM_DEADLINE"
)

// modelAutoSentinels mirrors AUTO_MODEL_SENTINELS in js/backends-tokens.js:
// a backend whose "auto" value is a deliberate auto-select choice, not a
// concrete model the owner picked. bob has exactly one option ("auto"), so it
// always counts as chosen.
var modelAutoSentinels = map[string][]string{
	"copilot": {"auto"},
	"bob":     {"auto"},
}

// Optional budget step. These presets are the plain-language choices the
// first-time skin offers on top of governor.budget. Setting a budget is NOT a
// gate condition: skipping it must never keep the gate up, and completing it
// must never be required for the auto-switch. The numbers are named here so
// the browser and the tests cannot disagree, and so no magic number appears in
// either.
const (
	// FirstTimeBudgetSmallTokens is enough for a small hive at L1-L2 (agents
	// mostly observing and reporting) over one weekly window.
	FirstTimeBudgetSmallTokens int64 = 5_000_000
	// FirstTimeBudgetMediumTokens suits L3-L4, where agents also open PRs and
	// work review queues.
	FirstTimeBudgetMediumTokens int64 = 20_000_000
	// FirstTimeBudgetLargeTokens suits L5-L6, where agents run continuous and
	// autonomous lanes.
	FirstTimeBudgetLargeTokens int64 = 50_000_000
	// FirstTimeBudgetPeriodDays is the governor budget window the presets
	// pair with. It matches config.defaultBudgetPeriodDays (weekly).
	FirstTimeBudgetPeriodDays = 7
)

// BudgetPreset is one plain-language budget choice for the optional step.
type BudgetPreset struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
	TotalTokens int64  `json:"totalTokens"`
	PeriodDays  int    `json:"periodDays"`
	Recommended bool   `json:"recommended"`
}

// FirstTimeBudgetPresets returns the small/medium/large presets with the one
// recommended for the hive's ACMM level flagged. The recommendation is
// advisory: the owner may pick any preset, or a custom value through the same
// governor budget API.
func FirstTimeBudgetPresets(level int) []BudgetPreset {
	level = ClampACMMLevel(level)
	recommended := "medium"
	if level <= 2 {
		recommended = "small"
	} else if level >= 5 {
		recommended = "large"
	}
	presets := []BudgetPreset{
		{ID: "small", Label: "Small", Description: "Enough for agents that mostly observe and report.", TotalTokens: FirstTimeBudgetSmallTokens, PeriodDays: FirstTimeBudgetPeriodDays},
		{ID: "medium", Label: "Medium", Description: "Agents also open pull requests and work review queues.", TotalTokens: FirstTimeBudgetMediumTokens, PeriodDays: FirstTimeBudgetPeriodDays},
		{ID: "large", Label: "Large", Description: "Agents run continuous and autonomous lanes.", TotalTokens: FirstTimeBudgetLargeTokens, PeriodDays: FirstTimeBudgetPeriodDays},
	}
	for i := range presets {
		presets[i].Recommended = presets[i].ID == recommended
	}
	return presets
}

// OnboardingStep is one required getting-started step.
type OnboardingStep struct {
	ID     string `json:"id"`
	Done   bool   `json:"done"`
	Reason string `json:"reason"`
	// Agent names the canonical agent key (FrontendAgent.Name) when this step
	// is waiting on a specific agent (methods/models), so the gate button can
	// open that agent's card directly instead of defaulting to agents[0].
	Agent string `json:"agent,omitempty"`
}

// OnboardingStatus is the getting-started state: the required steps in
// guide order, whether all of them are done, and (only when this hive is on a
// reclaim clock) the server-authoritative deadline.
type OnboardingStatus struct {
	Done  bool             `json:"done"`
	Steps []OnboardingStep `json:"steps"`
	// ReclaimDeadline is RFC3339, or empty when the hive is not
	// hub-provisioned / not on a first-run clock. The browser never invents
	// one: absent or unparseable means no countdown.
	ReclaimDeadline string `json:"reclaim_deadline,omitempty"`
	// BudgetPresets drives the OPTIONAL budget step. It is separate from
	// Steps on purpose: nothing here can hold the gate up.
	BudgetPresets []BudgetPreset `json:"budget_presets,omitempty"`
}

// onboardingStatusFor derives the required getting-started steps from a
// status payload whose GitHub App fields are final (see UpdateStatusIfFresh).
// cfg supplies dashboard.onboarding (required steps, gate switch, deadline);
// nil means the defaults. Pure: no locks, no I/O beyond reading the
// provisioner's env stamp.
func onboardingStatusFor(status *StatusPayload, cfg *config.Config) *OnboardingStatus {
	out := &OnboardingStatus{}
	if cfg != nil && !cfg.Dashboard.Onboarding.GateEnabled() {
		// The gate is off: nothing is required, so the dashboard opens and
		// the first-time skin is never selected.
		out.Done = true
		out.Steps = []OnboardingStep{}
		return out
	}
	required := config.DashboardOnboardingConfig{}.RequiredStepsOrDefault()
	var onboardingCfg config.DashboardOnboardingConfig
	if cfg != nil {
		onboardingCfg = cfg.Dashboard.Onboarding
		required = onboardingCfg.RequiredStepsOrDefault()
	}
	deadline := firstTimeReclaimDeadline(onboardingCfg, status)
	// A hive inside its first-run reclaim window is a hub-provisioned
	// placeholder: both pack-owned defaults (FieldOwnerPack) and pre-marker
	// empty owners can only have come from the provisioning pack, so neither
	// counts as an owner choice until the owner picks. Outside that window —
	// self-hosted or hand-seeded hives, and hosted hives whose 24-hour window
	// has elapsed — pack-owned and unmarked concrete values are accepted so
	// upgrading an established hive never re-opens the gate (#23804, #22979
	// follow-up). The stamp's presence alone is not enough: hosted spokes keep
	// HIVE_PROVISIONED_AT in their pod spec long after the window, and treating
	// that stale stamp as a live clock would re-gate an established hosted hive.
	onReclaimClock := reclaimClockActive(deadline, time.Now())
	steps := make([]OnboardingStep, 0, len(required))
	done := true
	for _, id := range required {
		st := onboardingStepFor(status, id, onReclaimClock)
		if !st.Done {
			done = false
		}
		steps = append(steps, st)
	}
	out.Steps = steps
	out.Done = done
	out.ReclaimDeadline = deadline
	level := 1
	if status != nil {
		level = status.ACMMLevel
	}
	out.BudgetPresets = FirstTimeBudgetPresets(level)
	return out
}

// reclaimClockActive reports whether the first-run reclaim window is still
// open at now. A deadline that has elapsed keeps rendering as an ended window
// (the browser says so), but it no longer marks the hive as a fresh
// placeholder: after the window the hive is established, so pack-owned
// defaults must not re-open the gate.
func reclaimClockActive(deadline string, now time.Time) bool {
	d := parseRFC3339(deadline)
	return !d.IsZero() && now.Before(d)
}

// firstTimeReclaimDeadline resolves the one server-authoritative deadline the
// first-time skin may render. Precedence: the explicit config value, the
// explicit provisioner env, then provisioned-at + TTL. Anything absent or
// unparseable yields "" so the browser renders no timer (fail-safe).
func firstTimeReclaimDeadline(onboarding config.DashboardOnboardingConfig, status *StatusPayload) string {
	if d := parseRFC3339(onboarding.ReclaimDeadline); !d.IsZero() {
		return d.UTC().Format(time.RFC3339)
	}
	if d := parseRFC3339(os.Getenv(EnvReclaimDeadline)); !d.IsZero() {
		return d.UTC().Format(time.RFC3339)
	}
	if start := parseRFC3339(os.Getenv(EnvProvisionedAt)); !start.IsZero() {
		return start.Add(FirstTimeReclaimTTL).UTC().Format(time.RFC3339)
	}
	// A status payload field is the last resort so a hub that already pushes
	// the stamp can use the existing status channel.
	if status != nil {
		if d := parseRFC3339(status.ReclaimDeadline); !d.IsZero() {
			return d.UTC().Format(time.RFC3339)
		}
	}
	return ""
}

// parseRFC3339 returns the parsed instant, or the zero time for empty or
// invalid input. Zero is the safe direction: no timer rather than a guess.
func parseRFC3339(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// onboardingStepFor derives one step by id. Ids an operator may name in
// dashboard.onboarding.required_steps but that have no automatic check are
// reported not done, with a reason that says so, rather than silently passing.
func onboardingStepFor(status *StatusPayload, id string, onReclaimClock bool) OnboardingStep {
	switch id {
	case OnboardingStepGitHubApp:
		return onboardingGitHubAppStep(status)
	case OnboardingStepMethods:
		return onboardingMethodsStep(status, onReclaimClock)
	case "models":
		return onboardingModelsStep(status, onReclaimClock)
	case OnboardingStepLogins:
		return onboardingLoginsStep(status)
	default:
		return OnboardingStep{
			ID:     id,
			Reason: "This step is required by dashboard.onboarding.required_steps but has no automatic check.",
		}
	}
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

// onboardingAgentStepReasons is the prose for one agent-backed step. The
// methods and models steps share one evaluation loop but describe their own
// waiting state, so each caller supplies its own reasons.
type onboardingAgentStepReasons struct {
	Nil   string // status payload not available yet
	Empty string // no agents configured
	OK    string // every agent satisfied
}

// onboardingMethodsStep: every available agent has a concrete method AND a
// concrete model. This is the first-time skin's "pick methods and models for
// the agents" condition, presented per the hive's ACMM level in its reason.
func onboardingMethodsStep(status *StatusPayload, onReclaimClock bool) OnboardingStep {
	reasons := onboardingAgentStepReasons{
		Nil:   "The hive is still starting; agent methods are not known yet.",
		Empty: "No agents are configured yet; add an agent and pick its method and model.",
	}
	if status != nil {
		reasons.OK = "Every agent has a method and a model at ACMM level L" + strconv.Itoa(ClampACMMLevel(status.ACMMLevel)) + "."
	}
	return onboardingAgentsStep(
		status,
		OnboardingStepMethods,
		reasons,
		func(a FrontendAgent) string {
			if reason := agentMethodIssue(a, onReclaimClock); reason != "" {
				return reason
			}
			return agentModelIssue(a, onReclaimClock)
		},
	)
}

// onboardingModelsStep is the standalone "models" variant an operator may name
// instead of (or beside) "methods".
func onboardingModelsStep(status *StatusPayload, onReclaimClock bool) OnboardingStep {
	return onboardingAgentsStep(
		status,
		"models",
		onboardingAgentStepReasons{
			Nil:   "The hive is still starting; agent models are not known yet.",
			Empty: "No agents are configured yet, so no model is chosen.",
			OK:    "Every agent has a concrete model.",
		},
		func(a FrontendAgent) string {
			return agentModelIssue(a, onReclaimClock)
		},
	)
}

// onboardingAgentsStep evaluates every configured agent with issueFn, returning
// the first failing agent's key name in Agent and naming both that agent and
// the total count of agents needing a choice when more than one fails.
func onboardingAgentsStep(status *StatusPayload, stepID string, reasons onboardingAgentStepReasons, issueFn func(FrontendAgent) string) OnboardingStep {
	st := OnboardingStep{ID: stepID}
	if status == nil {
		st.Reason = reasons.Nil
		return st
	}
	if len(status.Agents) == 0 {
		st.Reason = reasons.Empty
		return st
	}
	var firstReason string
	var firstAgent string
	failing := 0
	for _, a := range status.Agents {
		reason := issueFn(a)
		if reason == "" {
			continue
		}
		if failing == 0 {
			firstReason = reason
			firstAgent = agentKeyName(a)
		}
		failing++
	}
	if failing > 0 {
		st.Agent = firstAgent
		if failing > 1 {
			st.Reason = firstReason + " (" + strconv.Itoa(failing) + " agents need a choice)."
		} else {
			st.Reason = firstReason + "."
		}
		return st
	}
	st.Done = true
	st.Reason = reasons.OK
	return st
}

// agentMethodIssue reports why an agent's method still blocks onboarding, or ""
// when satisfied.
func agentMethodIssue(a FrontendAgent, onReclaimClock bool) string {
	if !agentOwnerChosen(a.BackendOwner, onReclaimClock) {
		return "Agent " + agentLabel(a) + " still has the method the provisioning pack supplied; choose a method to finish this step"
	}
	if !configuredAgentValue(agentBackend(a)) {
		return "Agent " + agentLabel(a) + " has no method chosen yet"
	}
	return ""
}

// agentModelIssue reports why an agent's model still blocks onboarding, or ""
// when satisfied.
func agentModelIssue(a FrontendAgent, onReclaimClock bool) string {
	if !agentOwnerChosen(a.ModelOwner, onReclaimClock) {
		return "Agent " + agentLabel(a) + " still has the model the provisioning pack supplied; choose a model to finish this step"
	}
	if !agentHasConcreteModel(a) {
		return "Agent " + agentLabel(a) + " has no model chosen yet"
	}
	return ""
}

// agentKeyName is the canonical agent key ocSelectAgent expects (a.Name,
// falling back to a.ID when Name is empty). Unlike agentLabel, it never
// returns DisplayName or a prose placeholder.
func agentKeyName(a FrontendAgent) string {
	for _, candidate := range []string{a.Name, a.ID} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return ""
}

// agentLabel is the agent's display name, falling back to its id then "an
// agent", so a reason never reads "Agent  has no".
func agentLabel(a FrontendAgent) string {
	for _, candidate := range []string{a.DisplayName, a.Name, a.ID} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v
		}
	}
	return "an agent"
}

// agentBackend is the agent's method (backend): the configured cli, else the
// governor-resolved backend. Mirrors _welcomeAgentBackend in welcome.js.
func agentBackend(a FrontendAgent) string {
	if v := strings.TrimSpace(a.CLI); v != "" {
		return v
	}
	return strings.TrimSpace(a.GovBackend)
}

// agentOwnerChosen reports whether a method/model value belongs to the owner
// rather than to an unconfigured provisioning-pack default. While the
// first-run reclaim window is open (a hub-provisioned hive in its setup
// flow), neither FieldOwnerPack nor an unmarked legacy owner counts until the
// owner picks. Outside that window (self-hosted or hand-seeded hives, and
// hosted hives whose window has elapsed), pack-owned and unmarked values stay
// accepted so upgrading an established hive never re-opens the gate (#23804,
// #22979 follow-up).
func agentOwnerChosen(owner string, onReclaimClock bool) bool {
	if !onReclaimClock {
		return true
	}
	switch owner {
	case config.FieldOwnerPack, "":
		return false
	default:
		return true
	}
}

// agentHasConcreteModel reports whether the agent has a concrete model, or
// uses a backend that offers exactly one (bob), the same rule
// _welcomeAgentHasConcreteModel applies.
func agentHasConcreteModel(a FrontendAgent) bool {
	backend := agentBackend(a)
	// bob offers exactly one model ("auto"), so choosing anything there IS a
	// concrete choice. Mirrors SINGLE_OPTION_BACKENDS in welcome.js.
	if backend == "bob" {
		return true
	}
	model := strings.TrimSpace(a.Model)
	if model == "" {
		model = strings.TrimSpace(a.GovModel)
	}
	if !configuredAgentValue(model) {
		return false
	}
	// copilot's "auto" exists only as a committed auto-select value, which the
	// guide's "choose models" step treats as not yet chosen.
	for _, sentinel := range modelAutoSentinels[backend] {
		if model == sentinel {
			return false
		}
	}
	return true
}

// configuredAgentValue rejects empty and the UI's "not chosen" placeholders.
func configuredAgentValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto", "default":
		return false
	}
	return true
}

// onboardingLoginsStep: at least one model provider is signed in. An
// owner-established credential wins outright. Otherwise the per-agent auth
// probe (authKnown / authAvailable), the agent's run state and the pane login
// prompt (needsLogin) decide — but a pack-provisioned agent is never by itself
// proof the owner signed in, because the pack can stage a machine credential
// and launch an agent on it.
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
	if provider, ok := firstOwnerProviderLogin(status.OwnerProviderLogins); ok {
		st.Done = true
		st.Reason = "Signed in to " + provider + " (owner sign-in)."
		return st
	}
	for _, a := range status.Agents {
		if agentProviderSignedIn(a, status.OwnerProviderLogins) {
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

// firstOwnerProviderLogin returns the first named provider with an
// owner-established credential.
func firstOwnerProviderLogin(providers []string) (string, bool) {
	for _, p := range providers {
		if v := strings.TrimSpace(p); v != "" {
			return v, true
		}
	}
	return "", false
}

// agentProviderSignedIn reports whether the agent's backend has working
// credentials. The pane login prompt (needsLogin) always means no. An
// owner-established credential for the agent's provider is positive evidence.
// A pack-provisioned agent is NOT: the provisioning pack supplies both the
// method/model and the machine credential it runs on, so a running placeholder
// agent says nothing about whether the owner has signed in. For any other
// agent, either the auth probe confirmed credentials, or the agent is running:
// the probe deliberately reports "no opinion" (authKnown=false) for a running
// interactive agent with no login prompt, because a running agent is itself
// the positive evidence that it is signed in (crux AgentAuthState rule 2).
func agentProviderSignedIn(a FrontendAgent, ownerLogins []string) bool {
	if a.NeedsLogin {
		return false
	}
	if agentProviderOwnerLoggedIn(a, ownerLogins) {
		return true
	}
	if agentIsPackProvisioned(a) {
		return false
	}
	if a.AuthKnown {
		return a.AuthAvailable
	}
	return a.State == "running"
}

// agentProviderOwnerLoggedIn reports whether the agent's provider has a
// credential the owner established.
func agentProviderOwnerLoggedIn(a FrontendAgent, ownerLogins []string) bool {
	backend := strings.TrimSpace(agentBackend(a))
	if backend == "" {
		return false
	}
	for _, p := range ownerLogins {
		if strings.EqualFold(strings.TrimSpace(p), backend) {
			return true
		}
	}
	return false
}

// agentIsPackProvisioned reports whether the provisioning pack supplied this
// agent's method and/or model. Such an agent's runtime state and its staged
// credential are the pack's, not the owner's.
func agentIsPackProvisioned(a FrontendAgent) bool {
	return a.BackendOwner == config.FieldOwnerPack || a.ModelOwner == config.FieldOwnerPack
}

// ownerProviderLogins names the AI providers whose credential the owner
// established by their own action, as opposed to a credential provisioning
// staged for the hive. It is the explicit provenance the getting-started gate
// needs to tell "the owner signed in" from "the pack launched an agent on a
// machine token":
//
//   - Copilot: the agent manager tracks where its held token came from.
//     Env means a provisioned/machine token and does not count; a dashboard
//     login, a persisted dashboard login, or an in-agent /login promoted from
//     the shared CLI config are all owner actions.
//   - Claude: /data/claude-user-token is written only by the dashboard OAuth
//     exchange, so its presence is a dashboard sign-in. The operator's
//     long-lived token (HIVE_CLAUDE_OAUTH_TOKEN) is provisioning/config and
//     deliberately does NOT count.
//
// Returns nil when nothing was owner-established or the runtime is not wired.
func (s *Server) ownerProviderLogins() []string {
	var out []string
	if s != nil && s.deps != nil && s.deps.AgentMgr != nil {
		switch s.deps.AgentMgr.CopilotTokenSource() {
		case crux.CopilotTokenSourceDashboardLogin,
			crux.CopilotTokenSourceDurableFile,
			crux.CopilotTokenSourceCLIConfig:
			out = append(out, "copilot")
		}
	}
	if data, err := os.ReadFile(claudeTokenFilePath); err == nil && strings.TrimSpace(string(data)) != "" {
		out = append(out, "claude")
	}
	return out
}

// handleOnboardingStatus serves GET /api/onboarding/status: the required
// getting-started steps, each with id, done and a one-line reason, plus the
// reclaim deadline when one applies. Signed-in only: the auth middleware
// refuses unauthenticated callers before this runs, and the handler refuses
// any request that reaches it without a resolved identity.
func (s *Server) handleOnboardingStatus(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Hive-User") == "" && r.Header.Get("X-Hive-Role") == "" {
		jsonError(w, "sign in to read onboarding status", http.StatusUnauthorized)
		return
	}
	var cfg *config.Config
	if s.deps != nil {
		cfg = s.deps.Config
	}
	s.statusMu.RLock()
	var out *OnboardingStatus
	if s.status != nil && s.status.Onboarding != nil {
		out = s.status.Onboarding
	} else {
		out = onboardingStatusFor(s.status, cfg)
	}
	s.statusMu.RUnlock()
	w.Header().Set("Cache-Control", "no-store")
	jsonResponse(w, out)
}
