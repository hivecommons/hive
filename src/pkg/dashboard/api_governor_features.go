package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/retro"
	"github.com/hivecommons/hive/pkg/worksource"
)

// Sampling-ratio bounds for the tracing head-based sampler. The config treats a
// zero value as "sample everything" (see TracingConfig.SampleRatio), so the
// accepted operator range is the full closed interval [0.0, 1.0].
const (
	minTracingSampleRatio = 0.0
	maxTracingSampleRatio = 1.0
)

// handleGovernorFeatures updates non-security-posture feature/observability
// settings from the Governor config dialog so operators do not have to hand-edit
// hive.yaml:
//
//   - ioscan            (legacy API compatibility; UI moved to Security)
//   - otel/tracing      (Config.OTel/Tracing Enabled + advanced exporter fields)
//   - retro             (Config.Retro enabled, analysis model and the pacing
//     knobs scan_interval_s, max_fix_attempts, max_kicks, long_stall_days and
//     recent_closed_window_s; the lane is built at startup, so these take
//     effect after a restart)
//   - mint              (Config.Mint.Enabled + Issuer; KeyPath is returned
//     read-only by featuresPlatformResponse and never written here, and the
//     key's contents are never read)
//   - plan_from_label   (Config.Planning.PlanFromLabel, a *bool tri-state)
//   - planning.child_routing (Config.Planning.ChildRouting, a *bool tri-state:
//     the plan-child governor sweep of hivecommons/hive#24362, default on at
//     ACMM L5+)
//   - quality.formal    (Config.Quality.Formal opt-in, ACMM L5+ effective gate)
//   - review.plan_match (Config.Review.PlanMatch.Enabled, the plan_match
//     review perspective, hivecommons/hive#8317)
//   - review.final_review (Config.Review.FinalReview.Enabled, the opt-in
//     final_review merge gate, hivecommons/hive#21582; refused while the
//     rest of the config would fail its load check)
//   - runs.spektacular  (Config.Runs.Spektacular.Enabled + Binary; the stage
//     runner of hivecommons/hive#8303, default off)
//   - publication       (Config.Publication: the audit campaign's authorized
//     issue publisher, default off, ACMM L3+ effective gate, plus the private
//     disclosure channel security-sensitive findings route to)
//   - runs.external.flue (Enabled + Mode of the report-only Flue binding, #8361)
//   - runs.external.omp  (Enabled + Mode of the report-only OMP workbench host,
//     #8361 step 9; workflow version is yaml-only)
//
// Every field is a pointer so an absent key leaves the corresponding config
// untouched — the same "only what you send is changed" contract the other
// governor-config handlers use (see handleGovernorHealth / handleGovernorTrajectory).
// This handler only exposes the features' configuration; it changes none of
// their runtime behavior. saveConfig() persists a secret-free overlay to the
// PVC that the entrypoint merges on restart, so a hosted hive picks the change
// up on its next boot.
//
// OWNER-ONLY (audit F22, 2026-08-14). The body carries OTelEndpoint,
// OTelHeaders, OTelInsecure and TracingEndpoint, which feed a live OTLP
// exporter (pkg/tracing/tracing.go WithEndpointURL/WithHeaders/WithInsecure).
// Un-gated, any read-write or merger member could redirect the hive's entire
// trace stream — spans carry hive.agent, issue refs, model names and token
// counts (pkg/tracing/semconv.go) — to an attacker-controlled collector, and
// flip OTelInsecure to strip TLS off it. Eleven of the twelve governor-config
// writers already called requireOwnerRole; this one was the lone outlier,
// exactly the asymmetry that established F16.
// governorFeaturesMu serializes PUT /api/config/governor/features.
var governorFeaturesMu sync.Mutex

func (s *Server) handleGovernorFeatures(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	// The apply copies the whole config (cfgBefore) and writes fields
	// unconditionally, so two saves at once race on the struct. One save
	// at a time keeps concurrent write-back card edits (#19640) apart.
	governorFeaturesMu.Lock()
	defer governorFeaturesMu.Unlock()
	var body struct {
		IoscanEnabled *bool `json:"ioscanEnabled"`

		TracingEnabled     *bool              `json:"tracingEnabled"`
		TracingEndpoint    *string            `json:"tracingEndpoint"`
		TracingSampleRatio *float64           `json:"tracingSampleRatio"`
		OTelEnabled        *bool              `json:"otelEnabled"`
		OTelEndpoint       *string            `json:"otelEndpoint"`
		OTelServiceName    *string            `json:"otelServiceName"`
		OTelInsecure       *bool              `json:"otelInsecure"`
		OTelSampleRatio    *float64           `json:"otelSampleRatio"`
		OTelHeaders        *map[string]string `json:"otelHeaders"`

		RetroEnabled       *bool   `json:"retroEnabled"`
		RetroAnalysisModel *string `json:"retroAnalysisModel"`
		// Retro pacing knobs. 0 means the built-in default (no window for
		// recent_closed_window_s); negative values are rejected.
		RetroScanIntervalS       *int `json:"retroScanIntervalS"`
		RetroMaxFixAttempts      *int `json:"retroMaxFixAttempts"`
		RetroMaxKicks            *int `json:"retroMaxKicks"`
		RetroLongStallDays       *int `json:"retroLongStallDays"`
		RetroRecentClosedWindowS *int `json:"retroRecentClosedWindowS"`

		MintEnabled *bool   `json:"mintEnabled"`
		MintIssuer  *string `json:"mintIssuer"`

		PlanFromLabel *bool `json:"planFromLabel"`
		// ChildRouting is the plan-child governor sweep's *bool tri-state
		// (hivecommons/hive#24362): absent leaves the config untouched,
		// explicit true/false wins at every ACMM level.
		ChildRouting *bool `json:"childRouting"`

		FormalEnabled *bool `json:"formalEnabled"`

		PersonaLearningEnabled *bool `json:"personaLearningEnabled"`

		CheckpointSpecEnabled      *bool   `json:"checkpointSpecEnabled"`
		CheckpointPlanEnabled      *bool   `json:"checkpointPlanEnabled"`
		CheckpointImplementEnabled *bool   `json:"checkpointImplementEnabled"`
		RunWaitTimeoutSeconds      *int    `json:"runWaitTimeoutSeconds"`
		RunWaitSeverity            *string `json:"runWaitSeverity"`

		PlanMatchEnabled          *bool     `json:"planMatchEnabled"`
		FinalReviewEnabled        *bool     `json:"finalReviewEnabled"`
		SpektacularEnabled        *bool     `json:"spektacularEnabled"`
		SpektacularBinary         *string   `json:"spektacularBinary"`
		SpektacularPollS          *int      `json:"spektacularPollS"`
		SpektacularHubExecutor    *bool     `json:"spektacularHubExecutor"`
		SpektacularHubBackend     *string   `json:"spektacularHubExecutorBackend"`
		SpektacularHubModel       *string   `json:"spektacularHubExecutorModel"`
		SpektacularHubEffort      *string   `json:"spektacularHubExecutorReasoningEffort"`
		SpektacularHubTimeoutS    *int      `json:"spektacularHubExecutorTimeoutS"`
		SpektacularHubMaxConc     *int      `json:"spektacularHubExecutorMaxConcurrent"`
		SpektacularInterview      *string   `json:"spektacularInterview"`
		MaxStageRetries           *int      `json:"maxStageRetries"`
		RunStages                 *bool     `json:"runStages"`
		TriageEnabled             *bool     `json:"triageEnabled"`
		TriageSpecLabels          *[]string `json:"triageSpecLabels"`
		TriageFixLabels           *[]string `json:"triageFixLabels"`
		TriageMinBodyChars        *int      `json:"triageMinBodyChars"`
		TriageClarifyComment      *bool     `json:"triageClarifyComment"`
		PublicationEnabled        *bool     `json:"publicationEnabled"`
		PublicationPrivateChannel *string   `json:"publicationPrivateChannel"`
		PublicationOwner          *string   `json:"publicationOwner"`
		// #8361: the report-only Flue external-execution binding. Endpoint
		// and workflow version are in featuresRunsBody.
		ExtFlueEnabled *bool   `json:"extFlueEnabled"`
		ExtFlueMode    *string `json:"extFlueMode"`
		// #8361 step 9: the OMP workbench host, an independent toggle beside
		// the Flue one. Workflow version is in featuresRunsBody.
		ExtOMPEnabled *bool   `json:"extOmpEnabled"`
		ExtOMPMode    *string `json:"extOmpMode"`

		WavefrontEnabled     *bool   `json:"wavefrontEnabled"`
		WavefrontPath        *string `json:"wavefrontPath"`
		WavefrontURL         *string `json:"wavefrontUrl"`
		WavefrontRepo        *string `json:"wavefrontRepo"`
		WavefrontReceiptsDir *string `json:"wavefrontReceiptsDir"`

		ClaimsEnabled *bool `json:"claimsEnabled"`
		ClaimsTTLS    *int  `json:"claimsTtlS"`
		// #10981: ranked-claim lifetimes. 0 means the default; the ledger
		// policy is updated live on save.
		ClaimsHumanTTLS       *int `json:"claimsHumanTtlS"`
		ClaimsAgentTTLS       *int `json:"claimsAgentTtlS"`
		ClaimsContributorTTLS *int `json:"claimsContributorTtlS"`
		ClaimsMaxTTLS         *int `json:"claimsMaxTtlS"`

		PRFollowUpEnabled *bool `json:"prFollowUpEnabled"`

		// #18742: customers.enabled, the one switch for the Customers
		// section. Read at boot, so a change applies on the next restart.
		CustomersEnabled *bool `json:"customersEnabled"`
		// #18742: customers.inference.enabled, goal and satisfaction
		// suggestions made with a model. Default off.
		CustomersInferenceEnabled *bool `json:"customersInferenceEnabled"`
		// customers.avatars.enabled: GitHub profile pictures on the
		// Customers list. Default on.
		CustomersAvatarsEnabled *bool `json:"customersAvatarsEnabled"`
		// #19163: customers.hub_import.enabled, the import of fields a
		// person consented on the hub to share with this hive. Default off.
		CustomersHubImportEnabled *bool `json:"customersHubImportEnabled"`
		// #18884: customers.mention_search.enabled, the budgeted GitHub
		// search made when a suggested person is accepted. Default off.
		CustomersSearchEnabled *bool `json:"customersSearchEnabled"`
		// #19302: customers.profile_fill.enabled, filling profile fields
		// from public forge profiles. Default off.
		CustomersProfileFillEnabled *bool `json:"customersProfileFillEnabled"`

		AutonomyAutoPromote  *bool   `json:"autonomyAutoPromote"`
		AutonomyAutoDemote   *bool   `json:"autonomyAutoDemote"`
		AutonomyPromoteAfter *int    `json:"autonomyPromoteAfter"`
		AutonomyDemoteOn     *string `json:"autonomyDemoteOn"`
		AutonomyMaxLevel     *int    `json:"autonomyMaxLevel"`
		AutonomyCooldownDays *int    `json:"autonomyCooldownDays"`

		// Nous / Experiment Lab (nous.* in hive.yaml, RFC #11585). A nil
		// pointer leaves the key alone; an empty fetch allowlist is a real
		// value (deny every fetch), distinct from the absent default.
		NousDispatcher                  *string   `json:"nousDispatcher"`
		NousGatePollSeconds             *int      `json:"nousGatePollSeconds"`
		NousFetchAllowlist              *[]string `json:"nousFetchAllowlist"`
		NousArtifactRepo                *string   `json:"nousArtifactRepo"`
		NousArtifactBranch              *string   `json:"nousArtifactBranch"`
		NousArtifactPath                *string   `json:"nousArtifactPath"`
		NousArtifactSyncIntervalSeconds *int      `json:"nousArtifactSyncIntervalSeconds"`
		NousObservationsEnabled         *bool     `json:"nousObservationsEnabled"`
		NousObservationsMaxPerWeek      *int      `json:"nousObservationsMaxPerWeek"`

		RotationEnabled            *bool                                     `json:"rotationEnabled"`
		RotationThresholdPct       *int                                      `json:"rotationThresholdPct"`
		RotationHighVolumeCadenceS *int                                      `json:"rotationHighVolumeCadenceS"`
		RotationProviders          *map[string]config.ProviderRotationConfig `json:"rotationProviders"`
		RotationAgents             *map[string]string                        `json:"rotationAgents"`

		featuresOpsBody
		featuresPlatformBody
		featuresWritebackBody
		featuresRunsBody
		featuresAskBody
		featuresEnrichmentBody
		featuresRossoctlBody
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	cfg := s.deps.Config

	// --- validate before mutating anything ---
	endpoint := firstStringPtr(body.OTelEndpoint, body.TracingEndpoint)
	if endpoint != nil {
		ep := strings.TrimSpace(*endpoint)
		if ep != "" {
			u, err := url.Parse(ep)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				jsonError(w, "otel endpoint must be empty or an http(s) URL", http.StatusBadRequest)
				return
			}
		}
	}
	sampleRatio := firstFloatPtr(body.OTelSampleRatio, body.TracingSampleRatio)
	if sampleRatio != nil {
		if *sampleRatio < minTracingSampleRatio || *sampleRatio > maxTracingSampleRatio {
			jsonError(w, "otel sample_ratio must be between 0.0 and 1.0", http.StatusBadRequest)
			return
		}
	}
	claimsTTLsChanged := body.ClaimsTTLS != nil || body.ClaimsHumanTTLS != nil || body.ClaimsAgentTTLS != nil ||
		body.ClaimsContributorTTLS != nil || body.ClaimsMaxTTLS != nil
	if claimsTTLsChanged {
		probe := s.deps.Config.Governor.Claims
		applyClaimsTTLs(&probe, body.ClaimsTTLS, body.ClaimsHumanTTLS, body.ClaimsAgentTTLS, body.ClaimsContributorTTLS, body.ClaimsMaxTTLS)
		if err := probe.ValidateTTLs(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.SpektacularPollS != nil && *body.SpektacularPollS <= 0 {
		jsonError(w, "spektacular poll interval must be positive", http.StatusBadRequest)
		return
	}
	if body.SpektacularHubTimeoutS != nil && *body.SpektacularHubTimeoutS <= 0 {
		jsonError(w, "spektacular hub executor timeout must be positive", http.StatusBadRequest)
		return
	}
	if body.SpektacularHubMaxConc != nil && *body.SpektacularHubMaxConc <= 0 {
		jsonError(w, "spektacular hub executor max concurrent must be positive", http.StatusBadRequest)
		return
	}
	if body.SpektacularHubEffort != nil && strings.TrimSpace(*body.SpektacularHubEffort) != "" {
		effBackend := strings.TrimSpace(*firstStringPtr(body.SpektacularHubBackend, &cfg.Runs.Spektacular.HubExecutor.Backend))
		if effBackend == "" {
			effBackend = defaultHubExecutorBackend(cfg)
		}
		effModel := strings.TrimSpace(*firstStringPtr(body.SpektacularHubModel, &cfg.Runs.Spektacular.HubExecutor.Model))
		if err := s.validateSpekReasoningEffort(effBackend, effModel, strings.TrimSpace(*body.SpektacularHubEffort)); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.MaxStageRetries != nil && *body.MaxStageRetries < 0 {
		jsonError(w, "max stage retries must be zero (default) or positive", http.StatusBadRequest)
		return
	}
	if body.TriageMinBodyChars != nil && *body.TriageMinBodyChars < 0 {
		jsonError(w, "triage min body chars must be zero (default) or positive", http.StatusBadRequest)
		return
	}
	if body.ExtFlueMode != nil && !config.ValidFlueBindingMode(*body.ExtFlueMode) {
		jsonError(w, fmt.Sprintf("extFlueMode must be one of %s", strings.Join(config.FlueBindingModes(), ", ")), http.StatusBadRequest)
		return
	}
	if body.ExtOMPMode != nil && !config.ValidExternalBindingMode(*body.ExtOMPMode) {
		jsonError(w, fmt.Sprintf("extOmpMode must be one of %s", strings.Join(config.ExternalBindingModes(), ", ")), http.StatusBadRequest)
		return
	}
	if body.RotationThresholdPct != nil && (*body.RotationThresholdPct < 1 || *body.RotationThresholdPct > 100) {
		jsonError(w, "rotation threshold must be between 1 and 100", http.StatusBadRequest)
		return
	}
	if body.RunWaitTimeoutSeconds != nil && *body.RunWaitTimeoutSeconds <= 0 {
		jsonError(w, "run wait timeout must be positive", http.StatusBadRequest)
		return
	}
	if body.SpektacularInterview != nil && !validSpektacularInterview(*body.SpektacularInterview) {
		jsonError(w, "spektacular interview must be auto or human", http.StatusBadRequest)
		return
	}
	if body.RunWaitSeverity != nil {
		if !validRunWaitSeverity(*body.RunWaitSeverity) {
			jsonError(w, "run wait severity must be info, decision, or page", http.StatusBadRequest)
			return
		}
	}
	if body.CheckpointImplementEnabled != nil && !*body.CheckpointImplementEnabled &&
		s.deps.Config.ACMMLevelOrZero() < config.RunImplementCheckpointMinACMM {
		jsonError(w, "implement checkpoint changes require ACMM L5+", http.StatusBadRequest)
		return
	}
	if body.RotationAgents != nil {
		for agent, tier := range *body.RotationAgents {
			if !validRotationTier(tier) {
				jsonError(w, fmt.Sprintf("invalid rotation tier for %s: %s", agent, tier), http.StatusBadRequest)
				return
			}
		}
	}
	if body.FinalReviewEnabled != nil && *body.FinalReviewEnabled {
		if err := s.deps.Config.FinalReviewEnableError(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.PublicationPrivateChannel != nil {
		probe := config.PublicationConfig{PrivateChannel: strings.TrimSpace(*body.PublicationPrivateChannel)}
		if err := probe.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.WavefrontEnabled != nil || body.WavefrontPath != nil || body.WavefrontURL != nil || body.WavefrontRepo != nil || body.WavefrontReceiptsDir != nil {
		probe := cfg.Governor.WorkSource.Wavefront
		if body.WavefrontEnabled != nil {
			probe.Enabled = *body.WavefrontEnabled
		}
		if body.WavefrontPath != nil {
			probe.Path = strings.TrimSpace(*body.WavefrontPath)
		}
		if body.WavefrontURL != nil {
			probe.URL = strings.TrimSpace(*body.WavefrontURL)
		}
		if body.WavefrontRepo != nil {
			probe.Repo = strings.TrimSpace(*body.WavefrontRepo)
		}
		if body.WavefrontReceiptsDir != nil {
			probe.ReceiptsDir = strings.TrimSpace(*body.WavefrontReceiptsDir)
		}
		if err := probe.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.RotationProviders != nil {
		knownBackends := governorFeatureBackendIDs()
		for provider, providerCfg := range *body.RotationProviders {
			for _, backend := range providerCfg.Backends {
				if _, ok := knownBackends[backend]; !ok {
					jsonError(w, fmt.Sprintf("unknown backend for rotation provider %s: %s", provider, backend), http.StatusBadRequest)
					return
				}
			}
		}
	}
	// Autonomy policy (autonomy.* in hive.yaml): one canonicalising validator
	// so every path agrees on bounds and case handling. Zero means "use the
	// default" for the numeric keys, matching AutonomyConfig.Effective*.
	if body.AutonomyPromoteAfter != nil && *body.AutonomyPromoteAfter < 0 {
		jsonError(w, "autonomy promote_after must be 0 (default) or greater", http.StatusBadRequest)
		return
	}
	if body.AutonomyCooldownDays != nil && *body.AutonomyCooldownDays < 0 {
		jsonError(w, "autonomy cooldown_days must be 0 (default) or greater", http.StatusBadRequest)
		return
	}
	if body.AutonomyMaxLevel != nil && *body.AutonomyMaxLevel != 0 &&
		(*body.AutonomyMaxLevel < config.MinACMMLevel || *body.AutonomyMaxLevel > config.MaxACMMLevel) {
		jsonError(w, fmt.Sprintf("autonomy max_level must be %d-%d", config.MinACMMLevel, config.MaxACMMLevel), http.StatusBadRequest)
		return
	}
	var autonomyDemoteOn string
	if body.AutonomyDemoteOn != nil {
		canonical, ok := config.CanonicalAutonomyDemoteOn(*body.AutonomyDemoteOn)
		if !ok {
			jsonError(w, fmt.Sprintf("autonomy demote_on must be one of %s", strings.Join(config.AutonomyDemoteOnValues(), ", ")), http.StatusBadRequest)
			return
		}
		autonomyDemoteOn = canonical
	}
	// Nous / Experiment Lab: validate the patched section with the config
	// package's own rules so the dialog and `hive.yaml` agree on what loads.
	nousNext, nousErr := patchNousConfig(cfg.Nous, nousPatch{
		dispatcher: body.NousDispatcher, gatePollSeconds: body.NousGatePollSeconds, fetchAllowlist: body.NousFetchAllowlist,
		artifactRepo: body.NousArtifactRepo, artifactBranch: body.NousArtifactBranch, artifactPath: body.NousArtifactPath,
		artifactSyncIntervalSeconds: body.NousArtifactSyncIntervalSeconds,
		observationsEnabled:         body.NousObservationsEnabled, observationsMaxPerWeek: body.NousObservationsMaxPerWeek,
	})
	if nousErr != nil {
		jsonError(w, nousErr.Error(), http.StatusBadRequest)
		return
	}
	for _, f := range []struct {
		v    *int
		name string
	}{
		{body.RetroScanIntervalS, "scan_interval_s"},
		{body.RetroMaxFixAttempts, "max_fix_attempts"},
		{body.RetroMaxKicks, "max_kicks"},
		{body.RetroLongStallDays, "long_stall_days"},
		{body.RetroRecentClosedWindowS, "recent_closed_window_s"},
	} {
		if f.v != nil && *f.v < 0 {
			jsonError(w, fmt.Sprintf("retro %s must be 0 (default) or greater", f.name), http.StatusBadRequest)
			return
		}
	}
	applyOps, err := body.featuresOpsBody.prepare(s.deps.Config)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	applyPlatform, err := body.featuresPlatformBody.prepare(s.deps.Config)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	editWriteback, err := body.featuresWritebackBody.prepare()
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	applyRuns, err := body.featuresRunsBody.prepare(s.deps.Config)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	applyAsk, err := body.featuresAskBody.prepare()
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	applyEnrichment, err := body.featuresEnrichmentBody.prepare()
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	applyRossoctl, err := body.featuresRossoctlBody.prepare(cfg.Rossoctl)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	// The Quorum pod mode's gate (#27251): refuse a Spektacular toggle that
	// breaks it before the live config changes. The write-back branch below
	// persists through SaveWritebackEdit, whose generic failure answer cannot
	// name the setting at fault. Spektacular and its hub executor are the
	// only Features fields the gate reads.
	if body.SpektacularEnabled != nil || body.SpektacularHubExecutor != nil {
		gated := *cfg
		if body.SpektacularEnabled != nil {
			gated.Runs.Spektacular.Enabled = *body.SpektacularEnabled
		}
		if body.SpektacularHubExecutor != nil {
			v := *body.SpektacularHubExecutor
			gated.Runs.Spektacular.HubExecutor.Enabled = &v
		}
		if err := gated.ValidateQuorumPodGate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	// --- apply ---
	// runsBefore is compared after the apply to decide whether the stage
	// runner / hub executor, which snapshot runs config, must be rewired
	// (#9172). The apply below replaces pointer and slice fields rather than
	// writing through them, so a shallow copy is a faithful "before".
	runsBefore := cfg.Runs
	// Struct copy of the whole config, restored if the save fails so a 500
	// does not leave unsaved, unwired changes live (#10122).
	cfgBefore := cfg.CopyForRollback()
	applyOps(cfg)
	applyPlatform(cfg)
	applyAsk(cfg)
	applyRuns(cfg)
	applyEnrichment(cfg)
	applyRossoctl(cfg)
	if body.IoscanEnabled != nil {
		v := *body.IoscanEnabled
		cfg.Ioscan.Enabled = &v
	}
	otelEnabled := firstBoolPtr(body.OTelEnabled, body.TracingEnabled)
	if otelEnabled != nil || endpoint != nil || body.OTelServiceName != nil || body.OTelInsecure != nil || sampleRatio != nil || body.OTelHeaders != nil {
		merged := cfg.EffectiveOTel()
		if otelEnabled != nil {
			merged.Enabled = *otelEnabled
		}
		if endpoint != nil {
			merged.Endpoint = strings.TrimSpace(*endpoint)
		}
		if body.OTelServiceName != nil {
			merged.ServiceName = strings.TrimSpace(*body.OTelServiceName)
		}
		if body.OTelInsecure != nil {
			merged.Insecure = *body.OTelInsecure
		}
		if sampleRatio != nil {
			merged.SampleRatio = *sampleRatio
		}
		if body.OTelHeaders != nil {
			merged.Headers = sanitizedHeaderMap(*body.OTelHeaders)
		}
		cfg.OTel = merged
		cfg.Tracing = merged
	}
	if body.RetroEnabled != nil {
		cfg.Retro.Enabled = *body.RetroEnabled
	}
	if body.RetroAnalysisModel != nil {
		cfg.Retro.AnalysisModel = strings.TrimSpace(*body.RetroAnalysisModel)
	}
	for _, f := range []struct {
		src *int
		dst *int
	}{
		{body.RetroScanIntervalS, &cfg.Retro.ScanIntervalS},
		{body.RetroMaxFixAttempts, &cfg.Retro.MaxFixAttempts},
		{body.RetroMaxKicks, &cfg.Retro.MaxKicks},
		{body.RetroLongStallDays, &cfg.Retro.LongStallDays},
		{body.RetroRecentClosedWindowS, &cfg.Retro.RecentClosedWindowS},
	} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if body.MintEnabled != nil {
		cfg.Mint.Enabled = *body.MintEnabled
	}
	if body.MintIssuer != nil {
		cfg.Mint.Issuer = strings.TrimSpace(*body.MintIssuer)
	}
	if body.PlanFromLabel != nil {
		v := *body.PlanFromLabel
		cfg.Planning.PlanFromLabel = &v
	}
	if body.ChildRouting != nil {
		v := *body.ChildRouting
		cfg.Planning.ChildRouting = &v
	}
	if body.FormalEnabled != nil {
		cfg.Quality.Formal = *body.FormalEnabled
	}
	if body.PersonaLearningEnabled != nil {
		cfg.Persona.Learning.Enabled = *body.PersonaLearningEnabled
	}
	if body.CheckpointSpecEnabled != nil {
		v := *body.CheckpointSpecEnabled
		cfg.Runs.Checkpoints.Spec = &v
	}
	if body.CheckpointPlanEnabled != nil {
		v := *body.CheckpointPlanEnabled
		cfg.Runs.Checkpoints.Plan = &v
	}
	if body.CheckpointImplementEnabled != nil {
		v := *body.CheckpointImplementEnabled
		cfg.Runs.Checkpoints.Implement = &v
	}
	if body.RunWaitTimeoutSeconds != nil {
		cfg.Runs.WaitTimeoutSeconds = *body.RunWaitTimeoutSeconds
	}
	if body.RunWaitSeverity != nil {
		cfg.Runs.WaitSeverity = strings.ToLower(strings.TrimSpace(*body.RunWaitSeverity))
	}
	if body.PlanMatchEnabled != nil {
		cfg.Review.PlanMatch.Enabled = *body.PlanMatchEnabled
	}
	if body.FinalReviewEnabled != nil {
		cfg.Review.FinalReview.Enabled = *body.FinalReviewEnabled
	}
	if body.ClaimsEnabled != nil {
		cfg.Governor.Claims.Enabled = *body.ClaimsEnabled
	}
	if body.CustomersEnabled != nil {
		on := *body.CustomersEnabled
		cfg.Customers.Enabled = &on
	}
	if body.CustomersInferenceEnabled != nil {
		on := *body.CustomersInferenceEnabled
		cfg.Customers.Inference.Enabled = &on
	}
	if body.CustomersAvatarsEnabled != nil {
		on := *body.CustomersAvatarsEnabled
		cfg.Customers.Avatars.Enabled = &on
	}
	if body.CustomersHubImportEnabled != nil {
		on := *body.CustomersHubImportEnabled
		cfg.Customers.HubImport.Enabled = &on
	}
	if body.CustomersProfileFillEnabled != nil {
		on := *body.CustomersProfileFillEnabled
		cfg.Customers.ProfileFill.Enabled = &on
	}
	if body.CustomersSearchEnabled != nil {
		on := *body.CustomersSearchEnabled
		cfg.Customers.MentionSearch.Enabled = &on
	}
	if claimsTTLsChanged {
		applyClaimsTTLs(&cfg.Governor.Claims, body.ClaimsTTLS, body.ClaimsHumanTTLS, body.ClaimsAgentTTLS, body.ClaimsContributorTTLS, body.ClaimsMaxTTLS)
		// Live claims keep their expiry; claims made or renewed from now on
		// use the new lifetimes.
		s.claimsLedger().SetPolicy(cfg.Governor.Claims.Policy())
	}
	if body.PRFollowUpEnabled != nil {
		cfg.Turn.PRFollowUp.Enabled = *body.PRFollowUpEnabled
	}
	if body.SpektacularEnabled != nil {
		cfg.Runs.Spektacular.Enabled = *body.SpektacularEnabled
		if *body.SpektacularEnabled {
			cfg.Governor.WorkSource.RunStages = true
		}
	}
	if body.SpektacularBinary != nil {
		cfg.Runs.Spektacular.Binary = strings.TrimSpace(*body.SpektacularBinary)
	}
	if body.SpektacularPollS != nil {
		cfg.Runs.Spektacular.PollIntervalS = *body.SpektacularPollS
	}
	if body.SpektacularHubExecutor != nil {
		v := *body.SpektacularHubExecutor
		cfg.Runs.Spektacular.HubExecutor.Enabled = &v
	}
	if body.SpektacularHubBackend != nil {
		cfg.Runs.Spektacular.HubExecutor.Backend = strings.TrimSpace(*body.SpektacularHubBackend)
	}
	if body.SpektacularHubModel != nil {
		cfg.Runs.Spektacular.HubExecutor.Model = strings.TrimSpace(*body.SpektacularHubModel)
	}
	if body.SpektacularHubEffort != nil {
		cfg.Runs.Spektacular.HubExecutor.ReasoningEffort = strings.ToLower(strings.TrimSpace(*body.SpektacularHubEffort))
	}
	if body.SpektacularHubTimeoutS != nil {
		cfg.Runs.Spektacular.HubExecutor.TimeoutSeconds = *body.SpektacularHubTimeoutS
	}
	if body.SpektacularHubMaxConc != nil {
		cfg.Runs.Spektacular.HubExecutor.MaxConcurrent = *body.SpektacularHubMaxConc
	}
	if body.SpektacularInterview != nil {
		cfg.Runs.Spektacular.Interview = config.SpektacularConfig{Interview: *body.SpektacularInterview}.InterviewMode()
	}
	if body.MaxStageRetries != nil {
		cfg.Runs.MaxStageRetries = *body.MaxStageRetries
	}
	if body.RunStages != nil && !cfg.Runs.PlanningEngineEnabled() {
		cfg.Governor.WorkSource.RunStages = *body.RunStages
	}
	if body.TriageEnabled != nil {
		cfg.Runs.Triage.Enabled = *body.TriageEnabled
	}
	if body.TriageSpecLabels != nil {
		cfg.Runs.Triage.SpecLabels = trimStringSlice(*body.TriageSpecLabels)
	}
	if body.TriageFixLabels != nil {
		cfg.Runs.Triage.FixLabels = trimStringSlice(*body.TriageFixLabels)
	}
	if body.TriageMinBodyChars != nil {
		cfg.Runs.Triage.MinBodyChars = *body.TriageMinBodyChars
	}
	if body.TriageClarifyComment != nil {
		v := *body.TriageClarifyComment
		cfg.Runs.Triage.ClarifyComment = &v
	}
	if body.PublicationEnabled != nil {
		cfg.Publication.Enabled = *body.PublicationEnabled
	}
	if body.PublicationPrivateChannel != nil {
		cfg.Publication.PrivateChannel = strings.TrimSpace(*body.PublicationPrivateChannel)
	}
	if body.PublicationOwner != nil {
		cfg.Publication.Owner = strings.TrimSpace(*body.PublicationOwner)
	}
	if body.AutonomyAutoPromote != nil {
		cfg.Autonomy.AutoPromote = *body.AutonomyAutoPromote
	}
	if body.AutonomyAutoDemote != nil {
		cfg.Autonomy.AutoDemote = *body.AutonomyAutoDemote
	}
	if body.AutonomyPromoteAfter != nil {
		cfg.Autonomy.PromoteAfter = *body.AutonomyPromoteAfter
	}
	if body.AutonomyDemoteOn != nil {
		cfg.Autonomy.DemoteOn = autonomyDemoteOn
	}
	if body.AutonomyMaxLevel != nil {
		cfg.Autonomy.MaxLevel = *body.AutonomyMaxLevel
	}
	if body.AutonomyCooldownDays != nil {
		cfg.Autonomy.CooldownDays = *body.AutonomyCooldownDays
	}
	cfg.Nous = nousNext
	if body.ExtFlueEnabled != nil {
		cfg.Runs.External.Flue.Enabled = *body.ExtFlueEnabled
	}
	if body.ExtFlueMode != nil {
		cfg.Runs.External.Flue.Mode = strings.TrimSpace(*body.ExtFlueMode)
	}
	if body.ExtOMPEnabled != nil {
		cfg.Runs.External.OMP.Enabled = *body.ExtOMPEnabled
	}
	if body.ExtOMPMode != nil {
		cfg.Runs.External.OMP.Mode = strings.TrimSpace(*body.ExtOMPMode)
	}
	if body.WavefrontEnabled != nil {
		cfg.Governor.WorkSource.Wavefront.Enabled = *body.WavefrontEnabled
	}
	if body.WavefrontPath != nil {
		cfg.Governor.WorkSource.Wavefront.Path = strings.TrimSpace(*body.WavefrontPath)
	}
	if body.WavefrontURL != nil {
		cfg.Governor.WorkSource.Wavefront.URL = strings.TrimSpace(*body.WavefrontURL)
	}
	if body.WavefrontRepo != nil {
		cfg.Governor.WorkSource.Wavefront.Repo = strings.TrimSpace(*body.WavefrontRepo)
	}
	if body.WavefrontReceiptsDir != nil {
		cfg.Governor.WorkSource.Wavefront.ReceiptsDir = strings.TrimSpace(*body.WavefrontReceiptsDir)
	}
	if body.RotationEnabled != nil {
		cfg.Governor.Rotation.Enabled = *body.RotationEnabled
	}
	if body.RotationThresholdPct != nil {
		cfg.Governor.Rotation.ThresholdPct = *body.RotationThresholdPct
	}
	if body.RotationHighVolumeCadenceS != nil {
		cfg.Governor.Rotation.HighVolumeCadenceS = *body.RotationHighVolumeCadenceS
	}
	if body.RotationProviders != nil {
		cfg.Governor.Rotation.Providers = *body.RotationProviders
	}
	if body.RotationAgents != nil {
		cfg.Governor.Rotation.AgentTiers = *body.RotationAgents
	}

	if editWriteback != nil {
		err := s.saveConfigWith(func() error { return cfg.SaveWritebackEdit(editWriteback) })
		if err != nil {
			// The same contract as the plain save below: a refused or failed
			// write must not leave the change live in memory (#10122). The
			// save guard can refuse this edit on a pod-mode hive (#27251);
			// the pre-check above names that setting, this covers the rest.
			cfg.RestoreKeepingHub(cfgBefore)
			s.logger.Error("failed to persist write-back settings", "error", err)
			if errors.Is(err, config.ErrConfigChangedOnDisk) {
				jsonError(w, "Configuration changed on disk. Refresh and try again.", http.StatusConflict)
			} else {
				jsonError(w, "Could not persist write-back settings.", http.StatusInternalServerError)
			}
			return
		}
	} else if err := s.saveConfig(); err != nil {
		// A 200 here would tell the operator a change is saved while it is
		// lost on the next restart (#9172, #20073), so roll the in-memory
		// change back and report the failure.
		cfg.RestoreKeepingHub(cfgBefore)
		s.logger.Error("failed to persist config after features update", "error", err)
		writeConfigSaveError(w, err, "")
		return
	}
	s.auditFromRequest(r, "config_governor_features", auditDetail("section", "features"), "")
	floor := s.refreshAndPersistSeq()
	out := s.featuresSectionWithLinked(cfg)
	out["minStatusSeq"] = floor
	if !reflect.DeepEqual(runsBefore, cfg.Runs) {
		// Tell the UI whether the new settings are live, instead of
		// implying they are.
		out["spektacularApply"] = s.applySpektacularChange()
	}
	jsonResponse(w, out)
}

// Values of the features response's spektacularApply field (#9172).
const (
	spektacularApplyLive     = "live"     // runner/executor/probe rewired now
	spektacularApplyDeferred = "deferred" // waiting for the busy hub executor; retried every stage worker tick
	spektacularApplyRestart  = "restart"  // nothing wired to rewire; takes effect on next boot
)

// applySpektacularChange rewires the Spektacular runner after a runs config
// change and reports how the change took effect.
func (s *Server) applySpektacularChange() string {
	if s.ReconfigureSpektacular() {
		return spektacularApplyLive
	}
	if s.SpektacularReconfigurePending() {
		return spektacularApplyDeferred
	}
	return spektacularApplyRestart
}

// applyClaimsTTLs sets each claim lifetime the request carried.
func applyClaimsTTLs(c *config.ClaimsConfig, ttl, human, agent, contributor, max *int) {
	for _, f := range []struct {
		src *int
		dst *int
	}{
		{ttl, &c.TTLS},
		{human, &c.HumanTTLS},
		{agent, &c.AgentTTLS},
		{contributor, &c.ContributorTTLS},
		{max, &c.MaxTTLS},
	} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
}

// claimsTTLsResponse reports the ranked-claim lifetimes for the Features
// dialog (#10981): the effective value in force, the default each falls back
// to when unset, and whether the key is set explicitly.
func claimsTTLsResponse(c config.ClaimsConfig) map[string]interface{} {
	human, agent, contributor, max := c.EffectiveTTLs()
	dHuman, dAgent, dContributor, dMax := c.DefaultTTLs()
	return map[string]interface{}{
		"claimsHumanTtlS":       int(human.Seconds()),
		"claimsAgentTtlS":       int(agent.Seconds()),
		"claimsContributorTtlS": int(contributor.Seconds()),
		"claimsMaxTtlS":         int(max.Seconds()),
		"claimsTtlDefaults": map[string]int{
			"claimsHumanTtlS":       int(dHuman.Seconds()),
			"claimsAgentTtlS":       int(dAgent.Seconds()),
			"claimsContributorTtlS": int(dContributor.Seconds()),
			"claimsMaxTtlS":         int(dMax.Seconds()),
		},
		"claimsTtlSet": map[string]bool{
			"claimsHumanTtlS":       c.HumanTTLS > 0,
			"claimsAgentTtlS":       c.AgentTTLS > 0,
			"claimsContributorTtlS": c.ContributorTTLS > 0,
			"claimsMaxTtlS":         c.MaxTTLS > 0,
		},
	}
}

// featuresSectionResponse builds the opt-in-features payload for the governor
// config GET so the Features dialog can prefill its controls. The mint signing
// key path (Config.Mint.KeyPath) is returned read-only; the key itself is
// never read, keeping the response secret-free.
//
// planFromLabel is reported as a tri-state: null when the key is unset (falls
// back to the ACMM-level gate), otherwise the explicit true/false the operator
// chose, so the dialog can show "default" versus an explicit override.
// featuresLinkedView adds the build-dependent external-execution flags that
// only the server's ExternalExec seam knows (#8361).
func (s *Server) featuresLinkedView() map[string]interface{} {
	return map[string]interface{}{
		"extFlueLinked":       s.externalExecLinked(extExecEngineFlue),
		"extOmpLinked":        s.externalExecLinked(extExecEngineOMP),
		"extVibeKanbanLinked": s.externalExecLinked(extExecEngineVibeKanban),
	}
}

// featuresSectionWithLinked is featuresSectionResponse plus the linked view,
// which is what the governor config GET serves.
func (s *Server) featuresSectionWithLinked(cfg *config.Config) map[string]interface{} {
	out := featuresSectionResponse(cfg)
	for k, v := range s.featuresBenchmarksResponse(cfg) {
		out[k] = v
	}
	for k, v := range s.featuresLinkedView() {
		out[k] = v
	}
	if fn := s.goodFirstIssueStats.Load(); fn != nil && *fn != nil {
		out["goodFirstIssueStats"] = (*fn)()
	}
	return out
}

func featuresSectionResponse(cfg *config.Config) map[string]interface{} {
	var planFromLabel interface{}
	if cfg.Planning.PlanFromLabel != nil {
		planFromLabel = *cfg.Planning.PlanFromLabel
	}
	// childRouting is the same tri-state: null when the key is unset (falls
	// back to the ACMM-level gate), otherwise the explicit override. The
	// effective value is reported separately so the toggle can show what the
	// sweep will actually do at this hive's level.
	var childRouting interface{}
	if cfg.Planning.ChildRouting != nil {
		childRouting = *cfg.Planning.ChildRouting
	}
	otelCfg := cfg.EffectiveOTel()
	acmmLevel := cfg.ACMMLevelOrZero()
	rotationCfg := cfg.Governor.Rotation
	nousArtifact := cfg.Nous.ArtifactRepo.Resolve(os.Getenv)
	out := map[string]interface{}{
		"ioscanEnabled":                       cfg.Ioscan.IsEnabled(),
		"tracingEnabled":                      otelCfg.Enabled,
		"tracingEndpoint":                     otelCfg.Endpoint,
		"tracingSampleRatio":                  otelCfg.SampleRatio,
		"otelEnabled":                         otelCfg.Enabled,
		"otelEndpoint":                        otelCfg.Endpoint,
		"otelServiceName":                     otelCfg.ServiceName,
		"otelInsecure":                        otelCfg.Insecure,
		"otelSampleRatio":                     otelCfg.SampleRatio,
		"otelHasHeaders":                      len(otelCfg.Headers) > 0,
		"retroEnabled":                        cfg.Retro.Enabled,
		"retroAnalysisModel":                  cfg.Retro.AnalysisModel,
		"retroScanIntervalS":                  cfg.Retro.ScanIntervalS,
		"retroMaxFixAttempts":                 cfg.Retro.MaxFixAttempts,
		"retroMaxKicks":                       cfg.Retro.MaxKicks,
		"retroLongStallDays":                  cfg.Retro.LongStallDays,
		"retroRecentClosedWindowS":            cfg.Retro.RecentClosedWindowS,
		"mintEnabled":                         cfg.Mint.Enabled,
		"mintIssuer":                          cfg.Mint.Issuer,
		"planFromLabel":                       planFromLabel,
		"childRouting":                        childRouting,
		"childRoutingEffective":               cfg.Planning.ChildRoutingEnabled(acmmLevel),
		"formalEnabled":                       cfg.Quality.Formal,
		"planMatchEnabled":                    cfg.Review.PlanMatch.Enabled,
		"finalReviewEnabled":                  cfg.Review.FinalReview.Enabled,
		"extFlueEnabled":                      cfg.Runs.External.Flue.Enabled,
		"extFlueMode":                         cfg.FlueBindingMode(),
		"extFlueModes":                        config.FlueBindingModes(),
		"extFlueEndpoint":                     cfg.Runs.External.Flue.Endpoint,
		"extFlueEndpointSet":                  strings.TrimSpace(cfg.Runs.External.Flue.Endpoint) != "",
		"extFlueWorkflowVersion":              cfg.Runs.External.Flue.WorkflowVersion,
		"extOmpEnabled":                       cfg.Runs.External.OMP.Enabled,
		"extOmpMode":                          cfg.OMPBindingMode(),
		"extOmpModes":                         config.ExternalBindingModes(),
		"extOmpVersionSet":                    strings.TrimSpace(cfg.Runs.External.OMP.WorkflowVersion) != "",
		"formalAvailable":                     acmmLevel >= config.FormalQualityMinACMMLevel,
		"formalMinACMMLevel":                  config.FormalQualityMinACMMLevel,
		"personaLearningEnabled":              cfg.Persona.Learning.Enabled,
		"checkpointSpecEnabled":               cfg.Runs.CheckpointBlocks("spec"),
		"checkpointPlanEnabled":               cfg.Runs.CheckpointBlocks("plan"),
		"checkpointImplementEnabled":          cfg.Runs.CheckpointBlocks("implement"),
		"checkpointImplementAvailable":        acmmLevel >= config.RunImplementCheckpointMinACMM,
		"checkpointImplementMinACMMLevel":     config.RunImplementCheckpointMinACMM,
		"runWaitTimeoutSeconds":               cfg.Runs.EffectiveWaitTimeoutSeconds(),
		"runWaitSeverity":                     cfg.Runs.EffectiveWaitSeverity(),
		"claimsEnabled":                       cfg.Governor.Claims.Enabled,
		"claimsTtlS":                          int(cfg.Governor.Claims.EffectiveTTL().Seconds()),
		"prFollowUpEnabled":                   cfg.Turn.PRFollowUp.Enabled,
		"prFollowUpEffective":                 cfg.PRFollowUpResumeEnabled(),
		"customersEnabled":                    cfg.Customers.IsEnabled(),
		"customersEffective":                  cfg.CustomersEnabled(),
		"customersInference":                  cfg.Customers.Inference.IsEnabled(),
		"customersInferenceEffective":         cfg.CustomersInferenceEnabled(),
		"customersAvatars":                    cfg.Customers.Avatars.IsEnabled(),
		"customersAvatarsEffective":           cfg.CustomersAvatarsEnabled(),
		"customersSearch":                     cfg.Customers.MentionSearch.IsEnabled(),
		"customersSearchEffective":            cfg.CustomersMentionSearchEnabled(),
		"publicationEnabled":                  cfg.Publication.Enabled,
		"publicationPrivateChannel":           cfg.Publication.PrivateChannel,
		"publicationOwner":                    cfg.Publication.Owner,
		"publicationAvailable":                acmmLevel >= config.PublicationMinACMMLevel,
		"publicationMinACMMLevel":             config.PublicationMinACMMLevel,
		"acmmLevel":                           acmmLevel,
		"spektacularEnabled":                  cfg.Runs.Spektacular.Enabled,
		"spektacularBinary":                   cfg.Runs.Spektacular.Binary,
		"spektacularPollS":                    int(cfg.Runs.Spektacular.PollInterval().Seconds()),
		"spektacularHubExecutor":              cfg.Runs.Spektacular.HubExecutorEnabled(),
		"spektacularHubExecutorBackend":       cfg.Runs.Spektacular.HubExecutor.BackendOrDefault(defaultHubExecutorBackend(cfg)),
		"spektacularHubExecutorModel":         cfg.Runs.Spektacular.HubExecutor.Model,
		"spektacularHubExecutorTimeoutS":      int(cfg.Runs.Spektacular.HubExecutor.Timeout().Seconds()),
		"spektacularHubExecutorMaxConcurrent": cfg.Runs.Spektacular.HubExecutor.MaxConcurrentOrDefault(),
		"spektacularInterview":                cfg.Runs.Spektacular.InterviewMode(),
		"maxStageRetries":                     cfg.Runs.MaxStageRetriesOrDefault(),
		"runStages":                           cfg.Governor.WorkSource.RunStages,
		"triageEnabled":                       cfg.Runs.Triage.Enabled,
		"triageSpecLabels":                    cfg.Runs.Triage.EffectiveSpecLabels(),
		"triageFixLabels":                     cfg.Runs.Triage.EffectiveFixLabels(),
		"triageMinBodyChars":                  cfg.Runs.Triage.EffectiveMinBodyChars(),
		"triageClarifyComment":                cfg.Runs.Triage.ShouldClarifyComment(),
		"wavefrontEnabled":                    cfg.Governor.WorkSource.Wavefront.Enabled,
		"wavefrontPath":                       cfg.Governor.WorkSource.Wavefront.Path,
		"wavefrontUrl":                        cfg.Governor.WorkSource.Wavefront.URL,
		"wavefrontRepo":                       cfg.Governor.WorkSource.Wavefront.Repo,
		"wavefrontReceiptsDir":                cfg.Governor.WorkSource.Wavefront.ReceiptsDir,
		"autonomyAutoPromote":                 cfg.Autonomy.AutoPromote,
		"autonomyAutoDemote":                  cfg.Autonomy.AutoDemote,
		"autonomyPromoteAfter":                cfg.Autonomy.EffectivePromoteAfter(),
		"autonomyDemoteOn":                    cfg.Autonomy.EffectiveDemoteOn(),
		"autonomyMaxLevel":                    cfg.Autonomy.EffectiveMaxLevel(config.MaxACMMLevel),
		"autonomyCooldownDays":                cfg.Autonomy.EffectiveCooldownDays(),
		"nousDispatcher":                      cfg.Nous.Dispatcher,
		"nousDispatcherEffective":             cfg.Nous.ResolvedDispatcher(),
		"nousDispatcherValues":                config.NousDispatcherValues(),
		"nousGatePollSeconds":                 cfg.Nous.GatePollSeconds,
		"nousGatePollSecondsEffective":        int(cfg.Nous.GatePollInterval().Seconds()),
		"nousFetchAllowlist":                  cfg.Nous.FetchAllowlist,
		"nousFetchAllowlistEffective":         cfg.Nous.ResolvedFetchAllowlist(),
		"nousArtifactRepo":                    cfg.Nous.ArtifactRepo.Repo,
		"nousArtifactBranch":                  cfg.Nous.ArtifactRepo.Branch,
		"nousArtifactPath":                    cfg.Nous.ArtifactRepo.Path,
		"nousArtifactSyncIntervalSeconds":     cfg.Nous.ArtifactRepo.SyncIntervalSeconds,
		"nousArtifactSyncMinSeconds":          int(config.MinNousArtifactSyncInterval.Seconds()),
		"nousObservationsEnabled":             cfg.Nous.Observations.Enabled,
		"nousObservationsMaxPerWeek":          cfg.Nous.Observations.ResolvedMaxPerWeek(),
		"nousObservationsMaxPerWeekDefault":   config.DefaultNousObservationsMaxPerWeek,
		"nousArtifactEnabled":                 nousArtifact.Enabled,
		"nousArtifactRepoEffective":           nousArtifact.Repo,
		"rotationEnabled":                     rotationCfg.Enabled,
		"rotationThresholdPct":                rotationCfg.EffectiveThreshold(),
		"rotationHighVolumeCadenceS":          rotationCfg.EffectiveHighVolumeCadenceS(),
		"rotationProviders":                   rotationCfg.Providers,
		"rotationAgents":                      rotationCfg.AgentTiers,
		"customersHubImport":                  cfg.Customers.HubImport.IsEnabled(),
		"customersHubImportEffective":         cfg.CustomersHubImportEnabled(),
		"customersProfileFill":                cfg.Customers.ProfileFill.IsEnabled(),
		"customersProfileFillEffective":       cfg.CustomersProfileFillEnabled(),
	}
	for k, v := range claimsTTLsResponse(cfg.Governor.Claims) {
		out[k] = v
	}
	// Built-in values a zero retro pacing knob falls back to, so the dialog
	// can show them as placeholders.
	out["retroDefaults"] = map[string]int{
		"retroScanIntervalS":  retro.DefaultScanIntervalS,
		"retroMaxFixAttempts": retro.DefaultMaxFixAttempts,
		"retroMaxKicks":       retro.DefaultMaxKicks,
		"retroLongStallDays":  retro.DefaultLongStallDays,
	}
	for k, v := range featuresOpsResponse(cfg) {
		out[k] = v
	}
	for k, v := range featuresPlatformResponse(cfg) {
		out[k] = v
	}
	for k, v := range featuresRunsResponse(cfg) {
		out[k] = v
	}
	for k, v := range featuresAskResponse(cfg) {
		out[k] = v
	}
	for k, v := range featuresEnrichmentResponse(cfg) {
		out[k] = v
	}
	for k, v := range featuresRossoctlResponse(cfg) {
		out[k] = v
	}
	out["spektacularHubExecutorReasoningEffort"] = cfg.Runs.Spektacular.HubExecutor.NormalizedReasoningEffort()
	return out
}

func trimStringSlice(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func validRotationTier(tier string) bool {
	switch tier {
	case "T1", "T2", "T3":
		return true
	default:
		return false
	}
}

func validSpektacularInterview(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "auto", "human":
		return true
	default:
		return false
	}
}

func validRunWaitSeverity(severity string) bool {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "info", "decision", "page":
		return true
	default:
		return false
	}
}

func governorFeatureBackendIDs() map[string]struct{} {
	return map[string]struct{}{
		"claude": {}, "copilot": {}, bobBackendID: {}, "gemini": {}, "goose": {}, agyBackendID: {}, ompBackendID: {},
		"vllm": {}, "llm-d": {}, "litellm": {},
	}
}

func firstBoolPtr(primary, fallback *bool) *bool {
	if primary != nil {
		return primary
	}
	return fallback
}

func firstFloatPtr(primary, fallback *float64) *float64 {
	if primary != nil {
		return primary
	}
	return fallback
}

func firstStringPtr(primary, fallback *string) *string {
	if primary != nil {
		return primary
	}
	return fallback
}

// Bounds for the advisory settings the dashboard may set.
//
// MaxFindings has a floor of 1: 0 is the UNSET sentinel that config defaulting
// resolves back to 10, so accepting it here would silently discard the
// operator's edit on the next reload. Rendering everything is ShowAll's job.
// StalenessDays has a floor of one day because a sub-day window would close
// findings between eval cycles, before the agent that reports them has had a
// chance to run again.
const (
	minAdvisoryMaxFindings   = 1
	minAdvisoryStalenessDays = 1
)

// handleGovernorAdvisoryGet returns the advisory digest settings so the Governor
// dialog can prefill its controls.
//
// OWNER-ONLY, matching the write side and the rest of the governor-config
// surface: these settings decide what the hive reports to repo owners, and
// lowering max_findings or shortening the staleness window is a way to make real
// findings disappear from the digest.
func (s *Server) handleGovernorAdvisoryGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, advisorySectionResponse(s.deps.Config))
}

// handleGovernorAdvisoryPut updates the advisory digest settings. Every field is
// a pointer, so an absent key leaves that setting untouched — the same "only
// what you send is changed" contract the other governor-config writers use.
func (s *Server) handleGovernorAdvisoryPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		MaxFindings       *int                              `json:"max_findings"`
		ShowAll           *bool                             `json:"show_all"`
		StalenessDays     *int                              `json:"staleness_days"`
		PRAutoClose       *bool                             `json:"pr_autoclose"`
		UpdateIntervalS   *int                              `json:"update_interval_s"`
		DigestMinInterval *string                           `json:"digest_min_interval"`
		PostRetryBackoffS *int                              `json:"post_retry_backoff_s"`
		Target            *string                           `json:"target"`
		LinearIssue       *string                           `json:"linear_issue"`
		PerRepo           *bool                             `json:"per_repo"`
		QueueHealth       *config.AdvisoryQueueHealthConfig `json:"queue_health"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	// Normalize the digest target up front so the validation below and the
	// stored value agree. Empty means "unset" (GitHub) and is stored as such
	// so hive.yaml keeps round-tripping without the key.
	if body.Target != nil {
		v := strings.ToLower(strings.TrimSpace(*body.Target))
		body.Target = &v
	}
	if body.LinearIssue != nil {
		v := strings.TrimSpace(*body.LinearIssue)
		body.LinearIssue = &v
	}

	// --- validate before mutating anything ---
	if body.MaxFindings != nil && *body.MaxFindings < minAdvisoryMaxFindings {
		jsonError(w, "max_findings must be 1 or greater — use show_all to render every finding", http.StatusBadRequest)
		return
	}
	if body.StalenessDays != nil && *body.StalenessDays < minAdvisoryStalenessDays {
		jsonError(w, "staleness_days must be 1 or greater", http.StatusBadRequest)
		return
	}
	// 0 is the explicit "default cadence" sentinel; anything else must land in
	// the allowed band. Rejecting (rather than silently clamping) an
	// out-of-range dashboard edit matches the max_findings/staleness_days
	// contract above: the operator sees the rule instead of a mystery value.
	if body.UpdateIntervalS != nil && *body.UpdateIntervalS != 0 &&
		(*body.UpdateIntervalS < config.MinAdvisoryUpdateIntervalS || *body.UpdateIntervalS > config.MaxAdvisoryUpdateIntervalS) {
		jsonError(w, fmt.Sprintf("update_interval_s must be 0 (default cadence) or between %d and %d seconds",
			config.MinAdvisoryUpdateIntervalS, config.MaxAdvisoryUpdateIntervalS), http.StatusBadRequest)
		return
	}
	// digest_min_interval (hivecommons/hive#17435) is a Go duration; empty
	// restores the 1h default and "0" disables the floor, so only the shape
	// is validated here.
	if body.DigestMinInterval != nil {
		v := strings.TrimSpace(*body.DigestMinInterval)
		if v != "" {
			if _, err := time.ParseDuration(v); err != nil {
				jsonError(w, "digest_min_interval must be a Go duration such as 1h or 30m (empty restores the 1h default, 0 disables)", http.StatusBadRequest)
				return
			}
		}
		body.DigestMinInterval = &v
	}
	if body.QueueHealth != nil {
		qh := body.QueueHealth
		if qh.BlockedPRPct < 0 || qh.NeedsHumanPRPct < 0 || qh.NeedsHumanIssuePct < 0 ||
			qh.StaleBlockedPRs < 0 || qh.LaneSharePct < 0 || qh.CheckSharePct < 0 {
			jsonError(w, "queue_health thresholds must be zero or greater", http.StatusBadRequest)
			return
		}
	}

	cfg := s.deps.Config
	if body.Target != nil && *body.Target != "" &&
		*body.Target != config.AdvisoryTargetGitHub && *body.Target != config.AdvisoryTargetLinear {
		jsonError(w, fmt.Sprintf("target must be %q or %q", config.AdvisoryTargetGitHub, config.AdvisoryTargetLinear), http.StatusBadRequest)
		return
	}
	// Selecting Linear without an issue to post to would fail closed on
	// every cycle; catch it here where the operator can see the rule instead
	// of in the governor log. The effective values are whatever this request
	// sets, falling back to what is already stored.
	effectiveTarget := cfg.Governor.Advisory.ResolvedTarget()
	if body.Target != nil {
		effectiveTarget = (config.AdvisoryConfig{Target: *body.Target}).ResolvedTarget()
	}
	effectiveLinearIssue := cfg.Governor.Advisory.LinearIssue
	if body.LinearIssue != nil {
		effectiveLinearIssue = *body.LinearIssue
	}
	if effectiveTarget == config.AdvisoryTargetLinear && effectiveLinearIssue == "" {
		jsonError(w, "linear_issue (e.g. ONB-123) is required when target is linear", http.StatusBadRequest)
		return
	}

	// --- apply ---
	if body.Target != nil {
		cfg.Governor.Advisory.Target = *body.Target
	}
	if body.LinearIssue != nil {
		cfg.Governor.Advisory.LinearIssue = *body.LinearIssue
	}
	if body.MaxFindings != nil {
		cfg.Governor.Advisory.MaxFindings = *body.MaxFindings
	}
	if body.ShowAll != nil {
		cfg.Governor.Advisory.ShowAll = *body.ShowAll
	}
	if body.StalenessDays != nil {
		cfg.Governor.Advisory.StalenessDays = *body.StalenessDays
	}
	if body.PRAutoClose != nil {
		v := *body.PRAutoClose
		cfg.Governor.Advisory.PRAutoClose = &v
	}
	if body.UpdateIntervalS != nil {
		cfg.Governor.Advisory.UpdateIntervalS = *body.UpdateIntervalS
	}
	if body.DigestMinInterval != nil {
		cfg.Governor.Advisory.DigestMinInterval = *body.DigestMinInterval
	}
	if body.PostRetryBackoffS != nil {
		cfg.Governor.Advisory.PostRetryBackoffS = *body.PostRetryBackoffS
	}
	if body.QueueHealth != nil {
		cfg.Governor.Advisory.QueueHealth = *body.QueueHealth
	}
	// per_repo (#18448) decides whether every monitored repo gets its own
	// advisory report, so its before/after goes into the audit detail.
	auditKV := []string{"section", "advisory"}
	if body.PerRepo != nil {
		before := cfg.Governor.Advisory.PerRepoEnabled()
		v := *body.PerRepo
		cfg.Governor.Advisory.PerRepo = &v
		auditKV = append(auditKV, "per_repo", fmt.Sprintf("%t->%t", before, v))
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after advisory update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_advisory", auditDetail(auditKV...), "")
	s.refreshAndPersist()
	jsonResponse(w, advisorySectionResponse(cfg))
}

// advisorySectionResponse renders AdvisoryConfig for the dashboard, resolving
// pr_autoclose's tri-state to the boolean the hive actually acts on so the UI
// never has to know the default.
func advisorySectionResponse(cfg *config.Config) map[string]interface{} {
	a := cfg.Governor.Advisory
	return map[string]interface{}{
		"max_findings":         a.MaxFindings,
		"show_all":             a.ShowAll,
		"staleness_days":       a.StalenessDays,
		"pr_autoclose":         a.PRAutoCloseEnabled(),
		"update_interval_s":    a.UpdateIntervalS,
		"digest_min_interval":  a.DigestMinInterval,
		"post_retry_backoff_s": a.PostRetryBackoffS,
		"queue_health": map[string]interface{}{
			"blocked_pr_pct":        a.QueueHealth.BlockedPRPct,
			"needs_human_pr_pct":    a.QueueHealth.NeedsHumanPRPct,
			"needs_human_issue_pct": a.QueueHealth.NeedsHumanIssuePct,
			"stale_blocked_prs":     a.QueueHealth.StaleBlockedPRs,
			"lane_share_pct":        a.QueueHealth.LaneSharePct,
			"check_share_pct":       a.QueueHealth.CheckSharePct,
		},
		"target":       a.ResolvedTarget(),
		"linear_issue": a.LinearIssue,
		"per_repo":     a.PerRepoEnabled(),
	}
}

// handleGovernorReplanGet returns the stall-replan lane settings so the
// Governor dialog can prefill its controls. OWNER-ONLY, matching the rest of
// the governor-config surface.
func (s *Server) handleGovernorReplanGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, replanSectionResponse(s.deps.Config))
}

// handleGovernorReplanPut updates the stall-replan lane settings. Every field
// is a pointer, so an absent key leaves that setting untouched — the same
// "only what you send is changed" contract the other governor-config writers
// use.
func (s *Server) handleGovernorReplanPut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Enabled         *bool `json:"enabled"`
		IntervalS       *int  `json:"interval_s"`
		StallThresholdS *int  `json:"stall_threshold_s"`
		MaxReplans      *int  `json:"max_replans"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// --- validate before mutating anything ---
	if body.IntervalS != nil && *body.IntervalS < 0 {
		jsonError(w, "interval_s must be 0 (default) or greater", http.StatusBadRequest)
		return
	}
	if body.StallThresholdS != nil && *body.StallThresholdS < 0 {
		jsonError(w, "stall_threshold_s must be 0 (default) or greater", http.StatusBadRequest)
		return
	}
	if body.MaxReplans != nil && *body.MaxReplans < 0 {
		jsonError(w, "max_replans must be 0 (default) or greater", http.StatusBadRequest)
		return
	}

	// --- apply ---
	cfg := s.deps.Config
	if body.Enabled != nil {
		v := *body.Enabled
		cfg.Governor.Replan.Enabled = &v
	}
	if body.IntervalS != nil {
		cfg.Governor.Replan.IntervalS = *body.IntervalS
	}
	if body.StallThresholdS != nil {
		cfg.Governor.Replan.StallThresholdS = *body.StallThresholdS
	}
	if body.MaxReplans != nil {
		cfg.Governor.Replan.MaxReplans = *body.MaxReplans
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after replan update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_replan", auditDetail("section", "replan"), "")
	s.refreshAndPersist()
	jsonResponse(w, replanSectionResponse(cfg))
}

// replanSectionResponse renders ReplanConfig for the dashboard, resolving
// enabled's tri-state (nil = on by default) to the boolean the hive actually
// acts on so the UI never has to know the default.
func replanSectionResponse(cfg *config.Config) map[string]interface{} {
	rp := cfg.Governor.Replan
	return map[string]interface{}{
		"enabled":           rp.IsEnabled(),
		"interval_s":        rp.IntervalS,
		"stall_threshold_s": rp.StallThresholdS,
		"max_replans":       rp.MaxReplans,
	}
}

// handleGovernorWorkSourceGet returns the work_source config so the Governor
// dialog's Work Source tab can prefill its controls. OWNER-ONLY, matching the
// rest of the governor-config surface.
func (s *Server) handleGovernorWorkSourceGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, s.workSourceSectionResponse(s.deps.Config))
}

// handleGovernorWorkSourcePut updates the work_source config. The type and
// per-source credential/setting fields are accepted; for Linear the full
// team→repo map (teams), session_agent and assigned_only are accepted too, and
// Wavefront's additive migration-graph block can be staged without hand-editing
// YAML. List-valued fields (hold_labels, teams) replace the stored list when
// present and are left alone when absent.
func (s *Server) handleGovernorWorkSourcePut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Type           *string `json:"type"`
		GitHubProjects *struct {
			Org            *string  `json:"org"`
			ProjectNumber  *int     `json:"project_number"`
			States         []string `json:"states"`
			PriorityField  *string  `json:"priority_field"`
			IterationField *string  `json:"iteration_field"`
			DefaultRepo    *string  `json:"default_repo"`
		} `json:"github_projects"`
		Linear *struct {
			APIKey       *string                         `json:"api_key"`
			HoldLabels   []string                        `json:"hold_labels"`
			SessionAgent *string                         `json:"session_agent"`
			AssignedOnly *bool                           `json:"assigned_only"`
			Teams        []config.LinearTeamSourceConfig `json:"teams"`
		} `json:"linear"`
		Jira      *workSourceJiraPatch     `json:"jira"`
		Gitea     *workSourceForgePatch    `json:"gitea"`
		GitLab    *workSourceForgePatch    `json:"gitlab"`
		External  *workSourceExternalPatch `json:"external"`
		Wavefront *struct {
			Enabled     *bool   `json:"enabled"`
			Path        *string `json:"path"`
			URL         *string `json:"url"`
			Repo        *string `json:"repo"`
			ReceiptsDir *string `json:"receipts_dir"`
		} `json:"wavefront"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// --- validate before mutating anything ---
	if body.Type != nil {
		switch *body.Type {
		case "", "github", "github_projects", "linear", "jira", "gitea", "gitlab", "external":
		default:
			jsonError(w, "type must be one of: github, github_projects, linear, jira, gitea, gitlab, external", http.StatusBadRequest)
			return
		}
	}
	cfg := s.deps.Config
	if body.Linear != nil {
		if msg := validateLinearWorkSourcePatch(cfg, body.Linear.SessionAgent, body.Linear.AssignedOnly, body.Linear.Teams, s.linearStoredViewerID()); msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
	}
	if body.Jira != nil {
		candidate := cfg.Governor.WorkSource.Jira
		applyJiraWorkSourcePatch(&candidate, body.Jira)
		if err := validateJiraWorkSourceTLSPatch(candidate); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if msg := validateJiraRepoRules(candidate.Repos); msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
	}
	if body.External != nil {
		candidate := cfg.Governor.WorkSource.External
		applyExternalWorkSourcePatch(&candidate, body.External)
		if err := validateExternalWorkSourcePatch(candidate, effectiveWorkSourceType(cfg, body.Type)); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.Wavefront != nil {
		candidate := cfg.Governor.WorkSource.Wavefront
		applyWavefrontWorkSourcePatch(&candidate, body.Wavefront.Enabled, body.Wavefront.Path, body.Wavefront.URL, body.Wavefront.Repo, body.Wavefront.ReceiptsDir)
		if msg := validateWavefrontWorkSource(candidate); msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
	}

	// --- apply ---
	ws := &cfg.Governor.WorkSource
	if body.Type != nil {
		ws.Type = *body.Type
	}
	if body.GitHubProjects != nil {
		g := body.GitHubProjects
		if g.Org != nil {
			ws.GitHubProjects.Org = *g.Org
		}
		if g.ProjectNumber != nil {
			ws.GitHubProjects.ProjectNumber = *g.ProjectNumber
		}
		if g.States != nil {
			ws.GitHubProjects.States = g.States
		}
		if g.PriorityField != nil {
			ws.GitHubProjects.PriorityField = *g.PriorityField
		}
		if g.IterationField != nil {
			ws.GitHubProjects.IterationField = *g.IterationField
		}
		if g.DefaultRepo != nil {
			ws.GitHubProjects.DefaultRepo = *g.DefaultRepo
		}
	}
	if body.Linear != nil {
		l := body.Linear
		if l.APIKey != nil {
			ws.Linear.APIKey = *l.APIKey
		}
		if l.HoldLabels != nil {
			ws.Linear.HoldLabels = l.HoldLabels
		}
		if l.SessionAgent != nil {
			ws.Linear.SessionAgent = strings.TrimSpace(*l.SessionAgent)
		}
		if l.AssignedOnly != nil {
			ws.Linear.AssignedOnly = *l.AssignedOnly
		}
		if l.Teams != nil {
			ws.Linear.Teams = l.Teams
		}
	}
	if body.Jira != nil {
		applyJiraWorkSourcePatch(&ws.Jira, body.Jira)
	}
	if body.Gitea != nil {
		applyForgeWorkSourcePatch(&ws.Gitea, body.Gitea)
	}
	if body.GitLab != nil {
		applyForgeWorkSourcePatch(&ws.GitLab, body.GitLab)
	}
	if body.External != nil {
		applyExternalWorkSourcePatch(&ws.External, body.External)
	}
	if body.Wavefront != nil {
		applyWavefrontWorkSourcePatch(&ws.Wavefront, body.Wavefront.Enabled, body.Wavefront.Path, body.Wavefront.URL, body.Wavefront.Repo, body.Wavefront.ReceiptsDir)
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after work-source update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_work_source", auditDetail("section", "work_source"), "")
	s.refreshAndPersist()
	jsonResponse(w, s.workSourceSectionResponse(cfg))
}

// workSourceSectionResponse renders WorkSourceConfig for the dashboard's
// Work Source tab and the governor config GET payload. It is a method so the
// external block can add this eval cycle's worksource.DisplaySource reading
// (display_name badge fallback and dropped-item counter, ADR-0020 "Dashboard
// terminology", #10174) without a second config lookup.
func (s *Server) workSourceSectionResponse(cfg *config.Config) map[string]interface{} {
	ws := cfg.Governor.WorkSource
	return map[string]interface{}{
		"type": ws.Type,
		"github_projects": map[string]interface{}{
			"org":             ws.GitHubProjects.Org,
			"project_number":  ws.GitHubProjects.ProjectNumber,
			"states":          ws.GitHubProjects.States,
			"priority_field":  ws.GitHubProjects.PriorityField,
			"iteration_field": ws.GitHubProjects.IterationField,
			"default_repo":    ws.GitHubProjects.DefaultRepo,
		},
		"linear": map[string]interface{}{
			// The key itself is never echoed: the form only needs to know
			// whether one is stored (leave the field blank to keep it).
			"api_key_set":   ws.Linear.APIKey != "",
			"hold_labels":   ws.Linear.HoldLabels,
			"session_agent": ws.Linear.SessionAgent,
			"assigned_only": ws.Linear.AssignedOnly,
			"teams":         linearTeamsResponse(ws.Linear.Teams),
		},
		"jira": map[string]interface{}{
			"deployment":           ws.Jira.Deployment,
			"base_url":             ws.Jira.BaseURL,
			"email":                ws.Jira.Email,
			"username":             ws.Jira.Username,
			"api_token_set":        ws.Jira.APIToken != "",
			"password_set":         ws.Jira.Password != "",
			"ca_bundle_set":        ws.Jira.CABundle != "",
			"insecure_skip_verify": ws.Jira.InsecureSkipVerify,
			"client_cert_set":      ws.Jira.ClientCert != "",
			"client_key_set":       ws.Jira.ClientKey != "",
			"project_keys":         ws.Jira.ProjectKeys,
			"jql":                  ws.Jira.JQL,
			"repo":                 ws.Jira.Repo,
			"repos":                jiraRepoRulesResponse(ws.Jira.Repos),
			"hold_labels":          ws.Jira.HoldLabels,
		},
		"gitea":  forgeWorkSourceResponse(ws.Gitea),
		"gitlab": forgeWorkSourceResponse(ws.GitLab),
		// The external block echoes auth_token and ca_bundle verbatim. That is
		// safe — and necessary for a round-trip — only because validation
		// rejects anything that is not a `${VAR}`/`$VAR` reference, so what is
		// stored here is never the credential itself (ADR-0020, "Secrets").
		"external": s.workSourceExternalSectionResponse(ws.External),
		"wavefront": map[string]interface{}{
			"enabled":      ws.Wavefront.Enabled,
			"path":         ws.Wavefront.Path,
			"url":          ws.Wavefront.URL,
			"repo":         ws.Wavefront.Repo,
			"receipts_dir": ws.Wavefront.ReceiptsDir,
		},
	}
}

// workSourceExternalSectionResponse adds the live dropped-item counter (last
// eval cycle's worksource.DisplaySource reading) to the stored external
// config block. The counter reads 0/unset until the external source has run
// at least one cycle, and is cleared whenever the configured primary source
// is not external (ClearWorkSourceExternalStats), so it never shows a stale
// reading from a source that is no longer selected.
func (s *Server) workSourceExternalSectionResponse(e config.ExternalSourceConfig) map[string]interface{} {
	dropped := int64(0)
	if _, d, ok := s.workSourceExternalStatsSnapshot(); ok {
		dropped = d
	}
	return map[string]interface{}{
		"name":            e.Name,
		"display_name":    e.DisplayName,
		"base_url":        e.BaseURL,
		"auth_token":      e.AuthToken,
		"ca_bundle":       e.CABundle,
		"repos":           e.Repos,
		"hold_labels":     e.HoldLabels,
		"timeout_seconds": e.TimeoutSeconds,
		"dropped_items":   dropped,
	}
}

// workSourceExternalPatch is the PUT shape of the external work-source block.
// Every scalar is a pointer so an absent key leaves the stored value alone.
type workSourceExternalPatch struct {
	Name           *string  `json:"name"`
	DisplayName    *string  `json:"display_name"`
	BaseURL        *string  `json:"base_url"`
	AuthToken      *string  `json:"auth_token"`
	CABundle       *string  `json:"ca_bundle"`
	Repos          []string `json:"repos"`
	HoldLabels     []string `json:"hold_labels"`
	TimeoutSeconds *int     `json:"timeout_seconds"`
}

func applyExternalWorkSourcePatch(e *config.ExternalSourceConfig, patch *workSourceExternalPatch) {
	if patch.Name != nil {
		e.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.DisplayName != nil {
		e.DisplayName = strings.TrimSpace(*patch.DisplayName)
	}
	if patch.BaseURL != nil {
		e.BaseURL = strings.TrimSpace(*patch.BaseURL)
	}
	if patch.AuthToken != nil {
		e.AuthToken = strings.TrimSpace(*patch.AuthToken)
	}
	if patch.CABundle != nil {
		e.CABundle = strings.TrimSpace(*patch.CABundle)
	}
	if patch.Repos != nil {
		e.Repos = patch.Repos
	}
	if patch.HoldLabels != nil {
		e.HoldLabels = patch.HoldLabels
	}
	if patch.TimeoutSeconds != nil {
		e.TimeoutSeconds = *patch.TimeoutSeconds
	}
}

// validateExternalWorkSourcePatch gates what may be persisted.
//
// A block that is about to become the active source must satisfy every rule.
// A block the operator is still staging only has to keep its credentials as
// environment references — that is the rule which, if skipped, would write a
// real provider token into the dashboard overlay on disk.
func validateExternalWorkSourcePatch(candidate config.ExternalSourceConfig, effectiveType string) error {
	if effectiveType == "external" {
		return candidate.Validate()
	}
	return candidate.ValidateSecretRefs()
}

// effectiveWorkSourceType is the type this request leaves configured: the
// patched value when the body carries one, otherwise the stored value.
func effectiveWorkSourceType(cfg *config.Config, patched *string) string {
	if patched != nil {
		return strings.TrimSpace(*patched)
	}
	return strings.TrimSpace(cfg.Governor.WorkSource.Type)
}

type workSourceForgePatch struct {
	BaseURL    *string                            `json:"base_url"`
	Token      *string                            `json:"token"`
	TokenEnv   *string                            `json:"token_env"`
	Org        *string                            `json:"org"`
	Repos      []config.ForgeWorkRepoSourceConfig `json:"repos"`
	States     []string                           `json:"states"`
	Labels     []string                           `json:"labels"`
	Assignee   *string                            `json:"assignee"`
	HoldLabels []string                           `json:"hold_labels"`
}

type forgeWorkSourcePatchTarget interface {
	config.GiteaSourceConfig | config.GitLabSourceConfig
}

func applyForgeWorkSourcePatch[T forgeWorkSourcePatchTarget](target *T, patch *workSourceForgePatch) {
	switch t := any(target).(type) {
	case *config.GiteaSourceConfig:
		applyGiteaWorkSourcePatch(t, patch)
	case *config.GitLabSourceConfig:
		applyGitLabWorkSourcePatch(t, patch)
	}
}

func applyGiteaWorkSourcePatch(g *config.GiteaSourceConfig, patch *workSourceForgePatch) {
	if patch.BaseURL != nil {
		g.BaseURL = strings.TrimSpace(*patch.BaseURL)
	}
	if patch.Token != nil {
		g.Token = *patch.Token
	}
	if patch.TokenEnv != nil {
		g.TokenEnv = strings.TrimSpace(*patch.TokenEnv)
	}
	if patch.Org != nil {
		g.Org = strings.TrimSpace(*patch.Org)
	}
	if patch.Repos != nil {
		g.Repos = patch.Repos
	}
	if patch.States != nil {
		g.States = patch.States
	}
	if patch.Labels != nil {
		g.Labels = patch.Labels
	}
	if patch.Assignee != nil {
		g.Assignee = strings.TrimSpace(*patch.Assignee)
	}
	if patch.HoldLabels != nil {
		g.HoldLabels = patch.HoldLabels
	}
}

func applyGitLabWorkSourcePatch(g *config.GitLabSourceConfig, patch *workSourceForgePatch) {
	if patch.BaseURL != nil {
		g.BaseURL = strings.TrimSpace(*patch.BaseURL)
	}
	if patch.Token != nil {
		g.Token = *patch.Token
	}
	if patch.TokenEnv != nil {
		g.TokenEnv = strings.TrimSpace(*patch.TokenEnv)
	}
	if patch.Org != nil {
		g.Org = strings.TrimSpace(*patch.Org)
	}
	if patch.Repos != nil {
		g.Repos = patch.Repos
	}
	if patch.States != nil {
		g.States = patch.States
	}
	if patch.Labels != nil {
		g.Labels = patch.Labels
	}
	if patch.Assignee != nil {
		g.Assignee = strings.TrimSpace(*patch.Assignee)
	}
	if patch.HoldLabels != nil {
		g.HoldLabels = patch.HoldLabels
	}
}

func forgeWorkSourceResponse[T forgeWorkSourcePatchTarget](src T) map[string]interface{} {
	switch v := any(src).(type) {
	case config.GiteaSourceConfig:
		return map[string]interface{}{"base_url": v.BaseURL, "token_set": v.Token != "", "token_env": v.TokenEnv, "org": v.Org, "repos": v.Repos, "states": v.States, "labels": v.Labels, "assignee": v.Assignee, "hold_labels": v.HoldLabels}
	case config.GitLabSourceConfig:
		return map[string]interface{}{"base_url": v.BaseURL, "token_set": v.Token != "", "token_env": v.TokenEnv, "org": v.Org, "repos": v.Repos, "states": v.States, "labels": v.Labels, "assignee": v.Assignee, "hold_labels": v.HoldLabels}
	default:
		return map[string]interface{}{}
	}
}

type workSourceJiraPatch struct {
	Deployment         *string  `json:"deployment"`
	BaseURL            *string  `json:"base_url"`
	Email              *string  `json:"email"`
	Username           *string  `json:"username"`
	APIToken           *string  `json:"api_token"`
	Password           *string  `json:"password"`
	CABundle           *string  `json:"ca_bundle"`
	InsecureSkipVerify *bool    `json:"insecure_skip_verify"`
	ClientCert         *string  `json:"client_cert"`
	ClientKey          *string  `json:"client_key"`
	ProjectKeys        []string `json:"project_keys"`
	JQL                *string  `json:"jql"`
	Repo               *string  `json:"repo"`
	// Repos replaces the component/label routing rules when present; an
	// empty list clears them.
	Repos      *[]config.JiraRepoRuleConfig `json:"repos"`
	HoldLabels []string                     `json:"hold_labels"`
}

func applyJiraWorkSourcePatch(j *config.JiraSourceConfig, patch *workSourceJiraPatch) {
	if patch.Deployment != nil {
		j.Deployment = strings.TrimSpace(*patch.Deployment)
	}
	if patch.BaseURL != nil {
		j.BaseURL = *patch.BaseURL
	}
	if patch.Email != nil {
		j.Email = *patch.Email
	}
	if patch.Username != nil {
		j.Username = *patch.Username
	}
	if patch.APIToken != nil {
		j.APIToken = *patch.APIToken
	}
	if patch.Password != nil {
		j.Password = *patch.Password
	}
	if patch.CABundle != nil {
		j.CABundle = *patch.CABundle
	}
	if patch.InsecureSkipVerify != nil {
		j.InsecureSkipVerify = *patch.InsecureSkipVerify
	}
	if patch.ClientCert != nil {
		j.ClientCert = *patch.ClientCert
	}
	if patch.ClientKey != nil {
		j.ClientKey = *patch.ClientKey
	}
	if patch.ProjectKeys != nil {
		j.ProjectKeys = patch.ProjectKeys
	}
	if patch.JQL != nil {
		j.JQL = *patch.JQL
	}
	if patch.Repo != nil {
		j.Repo = *patch.Repo
	}
	if patch.Repos != nil {
		rules := make([]config.JiraRepoRuleConfig, 0, len(*patch.Repos))
		for _, r := range *patch.Repos {
			rules = append(rules, config.JiraRepoRuleConfig{
				Component: strings.TrimSpace(r.Component),
				Label:     strings.TrimSpace(r.Label),
				Repo:      strings.TrimSpace(r.Repo),
			})
		}
		j.Repos = rules
	}
	if patch.HoldLabels != nil {
		j.HoldLabels = patch.HoldLabels
	}
}

// validateJiraRepoRules reports the first rule without a selector or without an
// owner/name repo, using the same check the Jira source build applies.
func validateJiraRepoRules(rules []config.JiraRepoRuleConfig) string {
	if err := config.ValidateJiraRepoRules(rules); err != nil {
		return err.Error()
	}
	return ""
}

var dashboardSecretRefPattern = regexp.MustCompile(`^\$(?:\{([A-Za-z_][A-Za-z0-9_]*)\}|([A-Za-z_][A-Za-z0-9_]*))$`)
var dashboardOwnerRepoPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

func applyWavefrontWorkSourcePatch(w *config.WavefrontSourceConfig, enabled *bool, path, url, repo, receiptsDir *string) {
	if enabled != nil {
		w.Enabled = *enabled
	}
	if path != nil {
		w.Path = strings.TrimSpace(*path)
	}
	if url != nil {
		w.URL = strings.TrimSpace(*url)
	}
	if repo != nil {
		w.Repo = strings.TrimSpace(*repo)
	}
	if receiptsDir != nil {
		w.ReceiptsDir = strings.TrimSpace(*receiptsDir)
	}
}

func validateWavefrontWorkSource(w config.WavefrontSourceConfig) string {
	if !w.Enabled {
		return ""
	}
	graphPath := strings.TrimSpace(w.Path)
	endpoint := strings.TrimSpace(w.URL)
	switch {
	case graphPath == "" && endpoint == "":
		return "wavefront requires exactly one of path or url when enabled"
	case graphPath != "" && endpoint != "":
		return "wavefront path and url are mutually exclusive"
	}
	if endpoint != "" && !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		return "wavefront url must start with http:// or https://"
	}
	repo := strings.TrimSpace(w.Repo)
	if repo == "" {
		return "wavefront repo is required when enabled"
	}
	if !dashboardOwnerRepoPattern.MatchString(repo) {
		return "wavefront repo must use owner/name"
	}
	return ""
}

func validateJiraWorkSourceTLSPatch(j config.JiraSourceConfig) error {
	if !dashboardJiraIsDataCenter(j.Deployment) {
		return nil
	}
	caBundle, err := resolveDashboardSecretRef("work_source.jira.ca_bundle", j.CABundle)
	if err != nil {
		return err
	}
	clientCert, err := resolveDashboardSecretRef("work_source.jira.client_cert", j.ClientCert)
	if err != nil {
		return err
	}
	clientKey, err := resolveDashboardSecretRef("work_source.jira.client_key", j.ClientKey)
	if err != nil {
		return err
	}
	return worksource.ValidateJiraTLSConfig(worksource.JiraConfig{
		Deployment:         j.Deployment,
		CABundle:           caBundle,
		InsecureSkipVerify: j.InsecureSkipVerify,
		ClientCert:         clientCert,
		ClientKey:          clientKey,
	})
}

func dashboardJiraIsDataCenter(deployment string) bool {
	switch strings.ToLower(strings.TrimSpace(deployment)) {
	case "datacenter", "server":
		return true
	default:
		return false
	}
}

func resolveDashboardSecretRef(field, raw string) (string, error) {
	m := dashboardSecretRefPattern.FindStringSubmatch(raw)
	if m == nil {
		return raw, nil
	}
	name := m[1]
	if name == "" {
		name = m[2]
	}
	val, ok := os.LookupEnv(name)
	if !ok || val == "" {
		return "", fmt.Errorf("%s references environment variable %s, which is not set in the hive's environment", field, name)
	}
	return val, nil
}

// linearTeamsResponse renders the team list as plain maps so the form always
// receives a JSON array (never null) with every field present.
func linearTeamsResponse(teams []config.LinearTeamSourceConfig) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(teams))
	for _, t := range teams {
		projects := make([]map[string]interface{}, 0, len(t.Projects))
		for _, p := range t.Projects {
			projects = append(projects, map[string]interface{}{"name": p.Name, "repo": p.Repo})
		}
		states := t.States
		if states == nil {
			states = []string{}
		}
		out = append(out, map[string]interface{}{
			"key":      t.Key,
			"repo":     t.Repo,
			"states":   states,
			"cycles":   t.Cycles,
			"projects": projects,
		})
	}
	return out
}

// validateLinearWorkSourcePatch checks the Linear fields of a work-source PUT
// before anything is mutated. It mirrors the rules the work-source factory
// and the session responder enforce at runtime, so the dashboard refuses to
// persist a config that would only fail at the next reload:
//   - every team needs a key and a repo (the team→repo map is what makes
//     enumeration work at all);
//   - session_agent must name a configured agent (unknownSessionAgentError);
//   - assigned_only requires a connected Linear agent (fail closed, same as
//     worksource.New).
//
// Returns the 400 message, or "" when the patch is acceptable.
// storedViewerID probes the persisted Linear install (viewer id + store
// path); nil disables the probe (bare test servers), reading as no install.
func validateLinearWorkSourcePatch(cfg *config.Config, sessionAgent *string, assignedOnly *bool, teams []config.LinearTeamSourceConfig, storedViewerID func() (string, string)) string {
	for i, t := range teams {
		if strings.TrimSpace(t.Key) == "" {
			return fmt.Sprintf("linear.teams[%d].key is required", i)
		}
		if strings.TrimSpace(t.Repo) == "" {
			return fmt.Sprintf("linear.teams[%d].repo is required (owner/name agents clone for team %s)", i, t.Key)
		}
		if t.Cycles != "" && t.Cycles != "current" {
			return fmt.Sprintf("linear.teams[%d].cycles must be empty or \"current\"", i)
		}
		for j, p := range t.Projects {
			if strings.TrimSpace(p.Name) == "" {
				return fmt.Sprintf("linear.teams[%d].projects[%d].name is required", i, j)
			}
		}
	}
	if sessionAgent != nil {
		if name := strings.TrimSpace(*sessionAgent); name != "" {
			if _, ok := cfg.Agents[name]; !ok {
				return (&unknownSessionAgentError{name: name}).Error()
			}
		}
	}
	if assignedOnly != nil && *assignedOnly {
		viewerID, storePath := "", ""
		if storedViewerID != nil {
			viewerID, storePath = storedViewerID()
		}
		if viewerID == "" {
			return "assigned_only requires a connected Linear agent: connect the workspace via POST /api/linear/agent/install first (no install found at " + storePath + ")"
		}
	}
	return ""
}

// linearStoredViewerID returns the Dependencies install probe, or nil.
func (s *Server) linearStoredViewerID() func() (string, string) {
	if s.deps == nil {
		return nil
	}
	return s.deps.LinearStoredViewerID
}

// defaultHubExecutorBackend mirrors cmd/hive's defaultAgentBackend so the
// card shows the backend the executor is actually built with (#10126).
func defaultHubExecutorBackend(cfg *config.Config) string {
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		a := cfg.Agents[name]
		if a.Enabled && strings.TrimSpace(a.Backend) != "" {
			return strings.TrimSpace(a.Backend)
		}
	}
	return config.DefaultSpektacularHubExecutorBackend
}

func jiraRepoRulesResponse(rules []config.JiraRepoRuleConfig) []config.JiraRepoRuleConfig {
	if rules == nil {
		return []config.JiraRepoRuleConfig{}
	}
	return rules
}
