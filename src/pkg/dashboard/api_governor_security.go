package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/ioscan"
)

// handleGovernorSecurity serves PUT /api/config/governor/security. It is
// OWNER-ONLY: the body carries agentSandboxEnabled, ioscanFailMode, ioscanClassifierFailMode and
// intentEnforce, so an un-gated version let any read-write member turn the
// agent sandbox off outright. Every sibling governor-config handler
// (health/logging/hub/trajectory/thresholds/...) already calls requireOwnerRole;
// this one was the outlier. Audit F16 (2026-08-13).
func (s *Server) handleGovernorSecurity(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body struct {
		IoscanEnabled  *bool   `json:"ioscanEnabled"`
		IoscanFailMode *string `json:"ioscanFailMode"`
		IoscanCanaries *bool   `json:"ioscanCanaries"`
		// The classifier CLI backend ("" = model endpoint) and, for a CLI
		// backend, its per-pass budget and per-UTC-day quota (0 = default).
		IoscanClassifierBackend          *string `json:"ioscanClassifierBackend"`
		IoscanClassifierCLIBudgetPerEval *int    `json:"ioscanClassifierCliBudgetPerEval"`
		IoscanClassifierCLIDailyQuota    *int    `json:"ioscanClassifierCliDailyQuota"`
		// ioscan.classifier.endpoint_calls_per_eval: the per-pass call limit
		// when the classifier uses a model endpoint (0 = default, #20765).
		IoscanClassifierEndpointCallsPerEval *int `json:"ioscanClassifierEndpointCallsPerEval"`
		// ioscan.classifier.timeout_s: the model endpoint request timeout in
		// seconds (0 = default 20, otherwise 1 to 300, #20784).
		IoscanClassifierTimeoutS *int `json:"ioscanClassifierTimeoutS"`
		// The classifier's own fail mode ("open", "closed", or "" to follow
		// ioscan.fail_mode). It leaves the rule scan's fail mode alone (#20526).
		IoscanClassifierFailMode *string `json:"ioscanClassifierFailMode"`
		IntentEnforce            *bool   `json:"intentEnforce"`
		IntentShadow             *bool   `json:"intentShadow"`
		IntentAlignmentModel     *string `json:"intentAlignmentModel"`
		// Intent classifier lists. An empty list restores the built-in
		// defaults (nil), matching how the intent package treats them.
		IntentTestPathPatterns      *[]string                      `json:"intentTestPathPatterns"`
		IntentDocsPathPatterns      *[]string                      `json:"intentDocsPathPatterns"`
		IntentGuardrailPathPatterns *[]string                      `json:"intentGuardrailPathPatterns"`
		IntentFeatureSignals        *[]string                      `json:"intentFeatureSignals"`
		ReviewRequire               *bool                          `json:"reviewRequireApproval"`
		ReviewFanOut                *bool                          `json:"reviewFanOut"`
		ReviewMaxParallel           *int                           `json:"reviewMaxParallelReviews"`
		ReviewReviewerAgents        *[]string                      `json:"reviewReviewerAgents"`
		ReviewFixerAgent            *string                        `json:"reviewFixerAgent"`
		AgentSandboxEnabled         *bool                          `json:"agentSandboxEnabled"`
		SandboxImage                *string                        `json:"agentSandboxImage"`
		SandboxEnvAllowlist         *[]string                      `json:"agentSandboxEnvAllowlist"`
		SandboxNetworkMode          *string                        `json:"agentSandboxNetworkMode"`
		SandboxTimeoutS             *int                           `json:"agentSandboxTimeoutS"`
		SandboxWorkspaceDir         *string                        `json:"agentSandboxWorkspaceDir"`
		SandboxRuntime              *string                        `json:"agentSandboxRuntime"`
		SandboxJobServiceAccount    *string                        `json:"agentSandboxJobServiceAccount"`
		SandboxJobSchedulerName     *string                        `json:"agentSandboxJobSchedulerName"`
		SandboxJobTTLSeconds        *int                           `json:"agentSandboxJobTtlSeconds"`
		SandboxJobWorkspaceClaim    *string                        `json:"agentSandboxJobWorkspaceClaim"`
		SandboxJobClaimMount        *string                        `json:"agentSandboxJobWorkspaceClaimMount"`
		SandboxJobEnvFromSecrets    *[]string                      `json:"agentSandboxJobEnvFromSecrets"`
		SandboxSubstrate            *config.SandboxSubstrateConfig `json:"agentSandboxSubstrate"`
		// Job scheduling, resources, preflight and the read relay (#19553).
		sandboxJobDefaultsBody
		// Sentinel (suspicious-activity alerts) is pointer-typed per field
		// so an absent key means "unchanged" — a save that only toggled a
		// behavior must not wipe the sensitive-path list.
		Sentinel *struct {
			Enabled             *bool     `json:"enabled"`
			Label               *string   `json:"label"`
			SensitivePaths      *[]string `json:"sensitivePaths"`
			DisabledBehaviors   *[]string `json:"disabledBehaviors"`
			ExemptLogins        *[]string `json:"exemptLogins"`
			TrustedAuthorsBlock *bool     `json:"trustedAuthorsBlock"`
			Repos               *[]string `json:"repos"`
			MaxActions          *int      `json:"maxActions"`
			// sentinel.auto_refine (#22248): opt-in, default off.
			AutoRefineEnabled     *bool `json:"autoRefineEnabled"`
			AutoRefineMinReleases *int  `json:"autoRefineMinReleases"`
			AutoRefineMaxShapes   *int  `json:"autoRefineMaxShapes"`
		} `json:"sentinel"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	var nextSentinel *config.SentinelConfig
	if body.Sentinel != nil {
		sc := s.deps.Config.Sentinel
		if body.Sentinel.Enabled != nil {
			v := *body.Sentinel.Enabled
			sc.Enabled = &v
		}
		if body.Sentinel.Label != nil {
			label := strings.TrimSpace(*body.Sentinel.Label)
			if err := validateGovernorLabels([]string{label}); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			sc.Label = sanitizeString(label)
		}
		if body.Sentinel.SensitivePaths != nil {
			// An empty list restores the shipped defaults (nil). Operators
			// who want no path rule switch off the sensitive_path behavior.
			sc.SensitivePaths = trimNonEmpty(*body.Sentinel.SensitivePaths)
			if len(sc.SensitivePaths) == 0 {
				sc.SensitivePaths = nil
			}
		}
		if body.Sentinel.DisabledBehaviors != nil {
			sc.DisabledBehaviors = trimNonEmpty(*body.Sentinel.DisabledBehaviors)
		}
		if body.Sentinel.ExemptLogins != nil {
			sc.ExemptLogins = trimNonEmpty(*body.Sentinel.ExemptLogins)
		}
		if body.Sentinel.TrustedAuthorsBlock != nil {
			sc.TrustedAuthorsBlock = *body.Sentinel.TrustedAuthorsBlock
		}
		if body.Sentinel.Repos != nil {
			sc.Repos = trimNonEmpty(*body.Sentinel.Repos)
		}
		if body.Sentinel.MaxActions != nil {
			sc.MaxActions = *body.Sentinel.MaxActions
		}
		if body.Sentinel.AutoRefineEnabled != nil {
			sc.AutoRefine.Enabled = *body.Sentinel.AutoRefineEnabled
		}
		if body.Sentinel.AutoRefineMinReleases != nil {
			sc.AutoRefine.MinReleases = *body.Sentinel.AutoRefineMinReleases
		}
		if body.Sentinel.AutoRefineMaxShapes != nil {
			sc.AutoRefine.MaxShapes = *body.Sentinel.AutoRefineMaxShapes
		}
		if err := config.ValidateSentinel(sc); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		nextSentinel = &sc
	}
	if body.IoscanFailMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*body.IoscanFailMode))
		if mode != "" && mode != "open" && mode != "closed" {
			jsonError(w, "ioscan fail_mode must be open or closed", http.StatusBadRequest)
			return
		}
	}

	if body.IoscanClassifierFailMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*body.IoscanClassifierFailMode))
		if mode != "" && mode != "open" && mode != "closed" {
			jsonError(w, "ioscan classifier fail_mode must be open, closed or empty", http.StatusBadRequest)
			return
		}
	}

	if body.IoscanClassifierBackend != nil {
		if b := strings.TrimSpace(*body.IoscanClassifierBackend); b != "" && !ioscan.SupportsToolless(b) {
			jsonError(w, "ioscan classifier backend must be empty or one of "+strings.Join(ioscan.ToollessBackends(), ", ")+"; "+b+" cannot run without tools", http.StatusBadRequest)
			return
		}
	}
	nextClassifier := s.deps.Config.Ioscan.Classifier
	if body.IoscanClassifierCLIBudgetPerEval != nil {
		nextClassifier.CLIBudgetPerEval = *body.IoscanClassifierCLIBudgetPerEval
	}
	if body.IoscanClassifierCLIDailyQuota != nil {
		nextClassifier.CLIDailyQuota = *body.IoscanClassifierCLIDailyQuota
	}
	if body.IoscanClassifierEndpointCallsPerEval != nil {
		nextClassifier.EndpointCallsPerEval = *body.IoscanClassifierEndpointCallsPerEval
	}
	if body.IoscanClassifierTimeoutS != nil {
		nextClassifier.TimeoutS = *body.IoscanClassifierTimeoutS
	}
	if err := nextClassifier.ValidateCLI(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if body.ReviewMaxParallel != nil && (*body.ReviewMaxParallel < 0 || *body.ReviewMaxParallel > 64) {
		jsonError(w, "review max_parallel_reviews must be between 0 and 64", http.StatusBadRequest)
		return
	}
	// Validated before anything changes, so a refused value leaves the whole
	// request unapplied.
	jobDefaults, err := body.sandboxJobDefaultsBody.parse(s.deps.Config.AgentSandbox)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if jobDefaults.jobChanged {
		next := s.deps.Config.AgentSandbox
		next.Job = jobDefaults.job
		for name, agent := range s.deps.Config.Agents {
			effectiveJob := agent.SandboxJob(next)
			if err := config.ValidateSandboxJobMetadata(&effectiveJob); err != nil {
				jsonError(w, fmt.Sprintf("agent %s: %v", name, err), http.StatusBadRequest)
				return
			}
		}
	}

	cfg := s.deps.Config
	if body.IoscanEnabled != nil {
		v := *body.IoscanEnabled
		cfg.Ioscan.Enabled = &v
	}
	if body.IoscanFailMode != nil {
		// "open" is stored as given: an empty fail_mode follows the ACMM
		// pack, which is closed at L5+, so the operator's choice would be
		// silently lost there (#16973).
		cfg.Ioscan.FailMode = strings.ToLower(strings.TrimSpace(*body.IoscanFailMode))
	}
	if body.IoscanClassifierBackend != nil {
		cfg.Ioscan.Classifier.Backend = strings.TrimSpace(*body.IoscanClassifierBackend)
	}
	if body.IoscanClassifierFailMode != nil {
		cfg.Ioscan.Classifier.FailMode = strings.ToLower(strings.TrimSpace(*body.IoscanClassifierFailMode))
	}
	cfg.Ioscan.Classifier.CLIBudgetPerEval = nextClassifier.CLIBudgetPerEval
	cfg.Ioscan.Classifier.CLIDailyQuota = nextClassifier.CLIDailyQuota
	cfg.Ioscan.Classifier.EndpointCallsPerEval = nextClassifier.EndpointCallsPerEval
	cfg.Ioscan.Classifier.TimeoutS = nextClassifier.TimeoutS
	if body.IoscanCanaries != nil {
		cfg.Ioscan.Canaries = body.IoscanCanaries
	}
	if body.IntentEnforce != nil {
		cfg.Intent.Enforce = *body.IntentEnforce
	}
	if body.IntentShadow != nil {
		cfg.Intent.Shadow = *body.IntentShadow
	}
	if body.IntentAlignmentModel != nil {
		cfg.Intent.AlignmentModel = strings.TrimSpace(*body.IntentAlignmentModel)
	}
	for _, f := range []struct {
		in  *[]string
		dst *[]string
	}{
		{body.IntentTestPathPatterns, &cfg.Intent.TestPathPatterns},
		{body.IntentDocsPathPatterns, &cfg.Intent.DocsPathPatterns},
		{body.IntentGuardrailPathPatterns, &cfg.Intent.GuardrailPathPatterns},
		{body.IntentFeatureSignals, &cfg.Intent.FeatureSignals},
	} {
		if f.in == nil {
			continue
		}
		list := sanitizeStringSlice(*f.in)
		if len(list) == 0 {
			list = nil
		}
		*f.dst = list
	}
	if body.ReviewRequire != nil {
		cfg.Review.RequireApproval = *body.ReviewRequire
	}
	if body.ReviewFanOut != nil {
		cfg.Review.FanOut = *body.ReviewFanOut
	}
	if body.ReviewMaxParallel != nil {
		cfg.Review.MaxParallelReviews = *body.ReviewMaxParallel
	}
	if body.ReviewReviewerAgents != nil {
		cfg.Review.ReviewerAgents = sanitizeStringSlice(*body.ReviewReviewerAgents)
	}
	if body.ReviewFixerAgent != nil {
		cfg.Review.FixerAgent = sanitizeString(strings.TrimSpace(*body.ReviewFixerAgent))
	}
	if body.AgentSandboxEnabled != nil {
		cfg.AgentSandbox.Enabled = *body.AgentSandboxEnabled
	}
	if rt := body.SandboxRuntime; rt != nil {
		v := strings.TrimSpace(*rt)
		if v != "" && !config.ValidSandboxRuntimes[v] {
			http.Error(w, "invalid agentSandboxRuntime", http.StatusBadRequest)
			return
		}
		cfg.AgentSandbox.Runtime = v
	}
	var envFromSecrets []string
	if body.SandboxJobEnvFromSecrets != nil {
		raw := make([]interface{}, 0, len(*body.SandboxJobEnvFromSecrets))
		for _, n := range *body.SandboxJobEnvFromSecrets {
			raw = append(raw, n)
		}
		names, err := secretNamesFromBody(raw)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		envFromSecrets = names
	}
	if body.SandboxTimeoutS != nil && *body.SandboxTimeoutS < 0 || body.SandboxJobTTLSeconds != nil && *body.SandboxJobTTLSeconds < 0 {
		http.Error(w, "sandbox timeouts must be >= 0", http.StatusBadRequest)
		return
	}
	if body.SandboxTimeoutS != nil {
		if err := config.ValidateSandboxTimeoutS(*body.SandboxTimeoutS); err != nil {
			http.Error(w, "agent_sandbox."+err.Error(), http.StatusBadRequest)
			return
		}
	}
	for _, f := range []struct {
		in  *string
		dst *string
	}{
		{body.SandboxImage, &cfg.AgentSandbox.Image},
		{body.SandboxNetworkMode, &cfg.AgentSandbox.NetworkMode},
		{body.SandboxWorkspaceDir, &cfg.AgentSandbox.WorkspaceDir},
	} {
		if f.in != nil {
			*f.dst = sanitizeString(strings.TrimSpace(*f.in))
		}
	}
	if body.SandboxEnvAllowlist != nil {
		cfg.AgentSandbox.EnvAllowlist = sanitizeStringSlice(*body.SandboxEnvAllowlist)
	}
	if body.SandboxTimeoutS != nil {
		cfg.AgentSandbox.TimeoutS = *body.SandboxTimeoutS
	}
	jobDefaults.apply(&cfg.AgentSandbox)
	if body.SandboxJobServiceAccount != nil || body.SandboxJobSchedulerName != nil || body.SandboxJobTTLSeconds != nil ||
		body.SandboxJobWorkspaceClaim != nil || body.SandboxJobClaimMount != nil || body.SandboxJobEnvFromSecrets != nil {
		if cfg.AgentSandbox.Job == nil {
			cfg.AgentSandbox.Job = &config.SandboxJobConfig{}
		}
		job := cfg.AgentSandbox.Job
		if body.SandboxJobServiceAccount != nil {
			job.ServiceAccount = sanitizeString(strings.TrimSpace(*body.SandboxJobServiceAccount))
		}
		if body.SandboxJobSchedulerName != nil {
			job.SchedulerName = sanitizeString(strings.TrimSpace(*body.SandboxJobSchedulerName))
		}
		if body.SandboxJobWorkspaceClaim != nil {
			job.WorkspaceClaim = sanitizeString(strings.TrimSpace(*body.SandboxJobWorkspaceClaim))
		}
		if body.SandboxJobClaimMount != nil {
			job.WorkspaceClaimMount = sanitizeString(strings.TrimSpace(*body.SandboxJobClaimMount))
		}
		if body.SandboxJobTTLSeconds != nil {
			job.TTLSeconds = *body.SandboxJobTTLSeconds
		}
		if body.SandboxJobEnvFromSecrets != nil {
			job.EnvFromSecrets = envFromSecrets
		}
	}
	if body.SandboxSubstrate != nil {
		sub, err := sanitizeSubstrateConfig(*body.SandboxSubstrate)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		cfg.AgentSandbox.Substrate = sub
	}
	if nextSentinel != nil {
		cfg.Sentinel = *nextSentinel
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after security update", "error", err)
	}
	ioscanChanged := body.IoscanEnabled != nil || body.IoscanFailMode != nil || body.IoscanClassifierBackend != nil ||
		body.IoscanClassifierFailMode != nil || body.IoscanClassifierCLIBudgetPerEval != nil || body.IoscanClassifierCLIDailyQuota != nil ||
		body.IoscanClassifierEndpointCallsPerEval != nil || body.IoscanClassifierTimeoutS != nil
	if ioscanChanged && s.deps.IoscanConfigApplied != nil {
		s.deps.IoscanConfigApplied()
	}
	s.auditFromRequest(r, "config_governor_security", auditDetail("section", "security"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

func securitySectionResponse(cfg *config.Config) map[string]interface{} {
	failMode := "open"
	if cfg.Ioscan.FailClosedAtLevel(cfg.ACMMLevelOrZero()) {
		failMode = "closed"
	}
	sandboxed := 0
	reviewCapable := 0
	for name, a := range cfg.Agents {
		if a.SandboxEnabled(cfg.AgentSandbox) {
			sandboxed++
		}
		if dashboardAgentReviewCapable(name, a, cfg.Review.ReviewerAgents) {
			reviewCapable++
		}
	}
	// sandboxWarnings surfaces the exact diagnostic that boot/reload already
	// log at WARN (config.AgentSandboxGateWarnings) into the same response the
	// Security tab renders from. Before this, the two-gate misconfiguration
	// #4918 describes — global agent_sandbox.enabled on, no (or partial)
	// per-agent opt-in — was reported only to the server log, which the
	// operator flipping the Security tab toggle has no reason to be watching.
	// Empty means the diagnostic has nothing to say (off globally, or fully
	// opted in); see AgentSandboxGateWarnings for the exact conditions.
	sandboxWarnings := config.AgentSandboxGateWarnings(cfg)
	if sandboxWarnings == nil {
		// Always an array in the JSON response, never null — the frontend
		// (and any other API consumer) should not need a nil-check on top of
		// the falsy-array check it already does.
		sandboxWarnings = []string{}
	}

	// credentialWarnings (#9586): the non-fatal GitHub credential-posture
	// diagnosis the spoke logs at ERROR on boot - today an unrecognized
	// HIVE_PROXY_INJECT_GH_AUTH value, which leaves injection OFF and the
	// agents' real tokens in their caches. Boot deliberately does not refuse
	// it (auto-deployed upgrades would crash-loop), so this is where the
	// operator sees it. Read from the process env, the same source the proxy
	// and the token-divert path read.
	credentialWarnings := credentialPostureWarnings(os.Getenv)
	// credentialInjection (#9586): the proxy-injection state and why
	// (explicit on, explicit off, unrecognized, or unset = off because
	// injection is opt-in), matching the line logged at boot - so the operator
	// sees what an unset variable means without reading the pod log.
	credentialInjection := config.ResolveProxyInjectGHAuth(os.Getenv)

	out := map[string]interface{}{
		"credentialWarnings":                 credentialWarnings,
		"credentialInjection":                credentialInjection,
		"ioscanEnabled":                      cfg.Ioscan.IsEnabled(),
		"ioscanFailMode":                     failMode,
		"ioscanClassifierBackend":            cfg.Ioscan.Classifier.Backend,
		"ioscanClassifierFailMode":           cfg.Ioscan.Classifier.FailMode,
		"ioscanClassifierCliBudgetPerEval":   cfg.Ioscan.Classifier.CLIBudgetPerEval,
		"ioscanClassifierCliDailyQuota":      cfg.Ioscan.Classifier.CLIDailyQuota,
		"ioscanCanaries":                     cfg.Ioscan.CanariesEnabled(),
		"intentEnforce":                      cfg.Intent.Enforce,
		"intentShadow":                       cfg.Intent.Shadow,
		"intentAlignmentModel":               cfg.Intent.AlignmentModel,
		"intentTestPathPatterns":             nonNilStrings(cfg.Intent.TestPathPatterns),
		"intentDocsPathPatterns":             nonNilStrings(cfg.Intent.DocsPathPatterns),
		"intentGuardrailPathPatterns":        nonNilStrings(cfg.Intent.GuardrailPathPatterns),
		"intentFeatureSignals":               nonNilStrings(cfg.Intent.FeatureSignals),
		"intentDefaults":                     intentDefaultsResponse(),
		"reviewRequireApproval":              cfg.Review.RequireApproval,
		"reviewFanOut":                       cfg.Review.FanOut,
		"reviewMaxParallelReviews":           cfg.Review.EffectiveMaxParallelReviews(),
		"reviewReviewerAgents":               cfg.Review.ReviewerAgents,
		"reviewFixerAgent":                   cfg.Review.FixerAgent,
		"reviewCapableAgents":                reviewCapable,
		"reviewSeverityThresholdAvailable":   false,
		"agentSandboxEnabled":                cfg.AgentSandbox.Enabled,
		"agentSandboxImage":                  cfg.AgentSandbox.Image,
		"agentSandboxEnvAllowlist":           nonNilStrings(cfg.AgentSandbox.EnvAllowlist),
		"agentSandboxNetworkMode":            cfg.AgentSandbox.NetworkMode,
		"agentSandboxTimeoutS":               cfg.AgentSandbox.TimeoutS,
		"agentSandboxWorkspaceDir":           cfg.AgentSandbox.WorkspaceDir,
		"agentSandboxRuntime":                cfg.AgentSandbox.Runtime,
		"agentSandboxJobServiceAccount":      sandboxJobOrEmpty(cfg).ServiceAccount,
		"agentSandboxJobSchedulerName":       sandboxJobOrEmpty(cfg).SchedulerName,
		"agentSandboxJobTtlSeconds":          sandboxJobOrEmpty(cfg).TTLSeconds,
		"agentSandboxJobWorkspaceClaim":      sandboxJobOrEmpty(cfg).WorkspaceClaim,
		"agentSandboxJobWorkspaceClaimMount": sandboxJobOrEmpty(cfg).WorkspaceClaimMount,
		"agentSandboxJobEnvFromSecrets":      nonNilStrings(sandboxJobOrEmpty(cfg).EnvFromSecrets),
		"agentSandboxSubstrate":              substrateOrEmpty(cfg.AgentSandbox.Substrate),
		"sandboxedAgents":                    sandboxed,
		"totalAgents":                        len(cfg.Agents),
		"sandboxWarnings":                    sandboxWarnings,
		"sentinel":                           sentinelSectionResponse(cfg.Sentinel),
	}
	// ioscan.classifier.endpoint_calls_per_eval (0 = default, #20765).
	out["ioscanClassifierEndpointCallsPerEval"] = cfg.Ioscan.Classifier.EndpointCallsPerEval
	// ioscan.classifier.timeout_s as stored (0 = default) and the effective
	// value the classifier uses, for the Input Defense card (#20784).
	out["ioscanClassifierTimeoutS"] = cfg.Ioscan.Classifier.TimeoutS
	out["ioscanClassifierEffectiveTimeoutS"] = cfg.Ioscan.Classifier.TimeoutSecondsOrDefault()
	for k, v := range sandboxJobDefaultsResponse(cfg) {
		out[k] = v
	}
	return out
}

// sentinelSectionResponse renders the suspicious-activity block. It sends
// the EFFECTIVE sensitive-path list plus whether that list is the shipped
// default, so the UI can show the defaults pre-filled and offer a reset.
func sentinelSectionResponse(sc config.SentinelConfig) map[string]interface{} {
	rules := config.SentinelBehaviors()
	behaviors := make([]map[string]interface{}, 0, len(rules))
	disabled := map[string]bool{}
	for _, d := range sc.DisabledBehaviors {
		disabled[strings.ToLower(strings.TrimSpace(d))] = true
	}
	for _, r := range rules {
		behaviors = append(behaviors, map[string]interface{}{
			"name":        r.Name,
			"description": r.Description,
			"enabled":     !disabled[r.Name],
		})
	}
	return map[string]interface{}{
		"enabled":               sc.IsEnabled(),
		"label":                 sc.LabelOrDefault(),
		"sensitivePaths":        sc.EffectiveSensitivePaths(),
		"sensitivePathsDefault": sc.SensitivePaths == nil,
		"defaultSensitivePaths": config.DefaultSentinelSensitivePaths(),
		"behaviors":             behaviors,
		"exemptLogins":          nonNilStrings(sc.ExemptLogins),
		"trustedAuthorsBlock":   sc.TrustedAuthorsBlock,
		"repos":                 nonNilStrings(sc.Repos),
		"maxActions":            sc.MaxActionsOrDefault(),
		// sentinel.refinements: maintainer-confirmed (path, shape) pairs
		// from the release-feedback loop (#22247), editable here only
		// through the proposals panel's Confirm and Revert (the leaves are
		// also valid by hand in hive.yaml).
		"refinements": nonNilSentinelRefinements(sc.Refinements),
		// sentinel.auto_refine.enabled / .min_releases / .max_shapes
		// (#22248): opt-in auto-refinement after N releases at distinct
		// heads, capped at max_shapes pairs (never above the ceiling).
		"autoRefineEnabled":          sc.AutoRefine.Enabled,
		"autoRefineMinReleases":      sc.AutoRefine.MinReleasesOrDefault(),
		"autoRefineMaxShapes":        sc.AutoRefine.MaxShapesOrDefault(),
		"autoRefineMaxShapesCeiling": config.MaxSentinelAutoRefineShapes,
	}
}

// nonNilSentinelRefinements renders the confirmed refinements as a
// non-nil slice so the JSON field is [] rather than null.
func nonNilSentinelRefinements(in []config.SentinelRefinement) []config.SentinelRefinement {
	if in == nil {
		return []config.SentinelRefinement{}
	}
	return in
}

// intentDefaultsResponse lists the built-in intent patterns an empty
// intent.* list falls back to, so the UI can show them as placeholders.
func intentDefaultsResponse() map[string][]string {
	d := config.DefaultIntentConfig()
	return map[string][]string{
		"testPathPatterns":      d.TestPathPatterns,
		"docsPathPatterns":      d.DocsPathPatterns,
		"guardrailPathPatterns": d.GuardrailPathPatterns,
		"featureSignals":        d.FeatureSignals,
	}
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// credentialPostureWarnings returns config.ProxyInjectGHAuthWarnings as an
// always-non-nil slice, so the JSON field is [] rather than null.
func credentialPostureWarnings(getenv func(string) string) []string {
	if w := config.ProxyInjectGHAuthWarnings(getenv); w != nil {
		return w
	}
	return []string{}
}

func sanitizeStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	for _, item := range in {
		if s := strings.TrimSpace(sanitizeString(item)); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func sanitizedHeaderMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		key := strings.TrimSpace(sanitizeString(k))
		if key == "" {
			continue
		}
		out[key] = strings.TrimSpace(v)
	}
	return out
}

func sandboxJobOrEmpty(cfg *config.Config) config.SandboxJobConfig {
	if cfg.AgentSandbox.Job == nil {
		return config.SandboxJobConfig{}
	}
	return *cfg.AgentSandbox.Job
}

func substrateOrEmpty(sub *config.SandboxSubstrateConfig) config.SandboxSubstrateConfig {
	if sub == nil {
		return config.SandboxSubstrateConfig{}
	}
	return *sub
}

// sanitizeSubstrateConfig trims and validates a Substrate block from the
// Settings dialog. An all-empty block returns nil so the YAML key is dropped.
func sanitizeSubstrateConfig(in config.SandboxSubstrateConfig) (*config.SandboxSubstrateConfig, error) {
	if in.TimeoutS < 0 || in.BridgePort < 0 || in.CPUMillicores < 0 || in.MemoryBytes < 0 {
		return nil, errors.New("substrate numeric settings must be >= 0")
	}
	clean := func(s string) string { return sanitizeString(strings.TrimSpace(s)) }
	out := config.SandboxSubstrateConfig{
		Endpoint:           clean(in.Endpoint),
		Atespace:           clean(in.Atespace),
		TokenEnv:           clean(in.TokenEnv),
		TokenFile:          clean(in.TokenFile),
		CAFile:             clean(in.CAFile),
		InsecureTLS:        in.InsecureTLS,
		TimeoutS:           in.TimeoutS,
		RouterURL:          clean(in.RouterURL),
		RouterClientBundle: clean(in.RouterClientBundle),
		RouterCAFile:       clean(in.RouterCAFile),
		BridgePort:         in.BridgePort,
		Image:              clean(in.Image),
		BridgeCommand:      sanitizeStringSlice(in.BridgeCommand),
		CPUMillicores:      in.CPUMillicores,
		MemoryBytes:        in.MemoryBytes,
		WorkerSelector:     sanitizedHeaderMap(in.WorkerSelector),
		SnapshotOnIdle:     in.SnapshotOnIdle,
		AllowHosts:         sanitizeStringSlice(in.AllowHosts),
		PolicyProfile:      clean(in.PolicyProfile),
	}
	if len(out.BridgeCommand) == 0 {
		out.BridgeCommand = nil
	}
	if len(out.AllowHosts) == 0 {
		out.AllowHosts = nil
	}
	if reflect.DeepEqual(out, config.SandboxSubstrateConfig{}) {
		return nil, nil
	}
	return &out, nil
}
