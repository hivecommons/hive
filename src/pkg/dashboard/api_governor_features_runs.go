package dashboard

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// featuresRunsBody is the part of the Features PUT that covers the long-running
// runs block: the runs.engine selector, the optional engines' runs.openspec and
// runs.speckit scalars, runs.checkpoints.*, runs.wait_*, the scalar runs.triage
// keys and the runs.external bindings' endpoint, workflow versions and the
// vibe-kanban host (#22712 added the selector and the two engine blocks). Every
// field is a pointer so an absent key leaves the config untouched.
//
// runs.external.vibe_kanban.mcp_command is deliberately read-only (returned by
// GET, never accepted on PUT): it names a local command the hive executes. List
// keys (triage labels, recheck sources and egress allow-list) stay yaml-only.
type featuresRunsBody struct {
	RunsEngine *string `json:"runsEngine"`
	// The optional planning engines' own blocks (#22712). Selecting an engine
	// with runsEngine does not turn it on; each block's enabled switch decides
	// whether its stage observer is installed (PlanningEngineEnabled).
	OpenSpecEnabled       *bool   `json:"openspecEnabled"`
	OpenSpecBinary        *string `json:"openspecBinary"`
	OpenSpecPollIntervalS *int    `json:"openspecPollIntervalS"`
	SpecKitEnabled        *bool   `json:"speckitEnabled"`
	SpecKitBinary         *string `json:"speckitBinary"`
	SpecKitPollIntervalS  *int    `json:"speckitPollIntervalS"`

	RunsCheckpointSpec      *bool   `json:"runsCheckpointSpec"`
	RunsCheckpointPlan      *bool   `json:"runsCheckpointPlan"`
	RunsCheckpointImplement *bool   `json:"runsCheckpointImplement"`
	RunsWaitTimeoutSeconds  *int    `json:"runsWaitTimeoutSeconds"`
	RunsWaitSeverity        *string `json:"runsWaitSeverity"`

	RunsTriageEnabled        *bool `json:"runsTriageEnabled"`
	RunsTriageMinBodyChars   *int  `json:"runsTriageMinBodyChars"`
	RunsTriageClarifyComment *bool `json:"runsTriageClarifyComment"`

	RunsTriageClarityGateEnabled   *bool `json:"runsTriageClarityGateEnabled"`
	RunsTriageClarityGateThreshold *int  `json:"runsTriageClarityGateThreshold"`

	RunsTriagePriorArtEnabled   *bool `json:"runsTriagePriorArtEnabled"`
	RunsTriagePriorArtThreshold *int  `json:"runsTriagePriorArtThreshold"`

	RunsTriagePriorArtKinds            *string `json:"runsTriagePriorArtKinds"`
	RunsTriagePriorArtMaxFindings      *int    `json:"runsTriagePriorArtMaxFindings"`
	RunsTriagePriorArtMaxParksPerCycle *int    `json:"runsTriagePriorArtMaxParksPerCycle"`
	RunsTriagePriorArtBotCloseTTL      *string `json:"runsTriagePriorArtBotCloseTtl"`

	ExtFlueEndpoint        *string `json:"extFlueEndpoint"`
	ExtFlueWorkflowVersion *string `json:"extFlueWorkflowVersion"`
	ExtOMPWorkflowVersion  *string `json:"extOmpWorkflowVersion"`

	ExtVibeKanbanEnabled         *bool   `json:"extVibeKanbanEnabled"`
	ExtVibeKanbanMode            *string `json:"extVibeKanbanMode"`
	ExtVibeKanbanProjectID       *string `json:"extVibeKanbanProjectId"`
	ExtVibeKanbanStateDir        *string `json:"extVibeKanbanStateDir"`
	ExtVibeKanbanWorkflowVersion *string `json:"extVibeKanbanWorkflowVersion"`
}

// runsWaitSeverities mirrors pkg/escalate's catalogued severities; the
// dashboard import ratchet keeps this package off pkg/escalate.
var runsWaitSeverities = []string{"decision", "info"}

// knownRunsEngines lists the engine names the settings dialog may select:
// the engines this build actually registered (config.RegisteredRunsEngines,
// installed by pkg/planengine), or just the default while no engine package
// is linked.
func knownRunsEngines() []string {
	if config.RegisteredRunsEngines != nil {
		if names := config.RegisteredRunsEngines(); len(names) > 0 {
			return names
		}
	}
	return []string{config.DefaultRunsEngine}
}

// maxRunsSettingLen bounds the free-text runs settings (workflow versions and
// the vibe-kanban project id).
const maxRunsSettingLen = 200

// minRunsEnginePollIntervalS is the shortest poll cadence the Features dialog
// accepts for an optional planning engine. hive.yaml reads zero or negative as
// "use the default", but an explicit control value must name a real cadence.
const minRunsEnginePollIntervalS = 1

// prepare validates every field the request carried and returns the mutation
// to apply. Nothing is changed when an error is returned. The current config
// is accepted for symmetry with the other features bodies; no runs field
// needs it since the recheck discovery proxy was retired.
func (b featuresRunsBody) prepare(_ *config.Config) (func(*config.Config), error) {
	var steps []func(*config.Config)

	if b.RunsEngine != nil {
		v := strings.ToLower(strings.TrimSpace(*b.RunsEngine))
		known := knownRunsEngines()
		if v != "" && !slices.Contains(known, v) {
			return nil, fmt.Errorf("runs engine must be empty (default %s) or one of %s", config.DefaultRunsEngine, strings.Join(known, ", "))
		}
		steps = append(steps, func(c *config.Config) { c.Runs.Engine = v })
	}

	// The optional engines mirror the Spektacular enable path: turning one on
	// also turns on the run-stage work source, which every planning engine
	// needs before a lease is offered (stage_leases.go) and which the
	// Spektacular toggle already sets.
	for _, f := range []struct {
		v   *bool
		dst func(*config.Config) *bool
	}{
		{b.OpenSpecEnabled, func(c *config.Config) *bool { return &c.Runs.OpenSpec.Enabled }},
		{b.SpecKitEnabled, func(c *config.Config) *bool { return &c.Runs.SpecKit.Enabled }},
	} {
		if f.v == nil {
			continue
		}
		v := *f.v
		dst := f.dst
		steps = append(steps, func(c *config.Config) {
			*dst(c) = v
			if v {
				c.Governor.WorkSource.RunStages = true
			}
		})
	}
	for _, f := range []struct {
		raw  *string
		name string
		dst  func(*config.Config) *string
	}{
		{b.OpenSpecBinary, "runs openspec binary", func(c *config.Config) *string { return &c.Runs.OpenSpec.Binary }},
		{b.SpecKitBinary, "runs speckit binary", func(c *config.Config) *string { return &c.Runs.SpecKit.Binary }},
	} {
		if f.raw == nil {
			continue
		}
		v := sanitizeString(strings.TrimSpace(*f.raw))
		if strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("%s must be a single line", f.name)
		}
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = v })
	}
	for _, f := range []struct {
		v    *int
		name string
		dst  func(*config.Config) *int
	}{
		{b.OpenSpecPollIntervalS, "runs openspec poll_interval_s", func(c *config.Config) *int { return &c.Runs.OpenSpec.PollIntervalS }},
		{b.SpecKitPollIntervalS, "runs speckit poll_interval_s", func(c *config.Config) *int { return &c.Runs.SpecKit.PollIntervalS }},
	} {
		if f.v == nil {
			continue
		}
		if *f.v < minRunsEnginePollIntervalS {
			return nil, fmt.Errorf("%s must be at least %d", f.name, minRunsEnginePollIntervalS)
		}
		v := *f.v
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = v })
	}

	for _, f := range []struct {
		v   *bool
		dst func(*config.Config) **bool
	}{
		{b.RunsCheckpointSpec, func(c *config.Config) **bool { return &c.Runs.Checkpoints.Spec }},
		{b.RunsCheckpointPlan, func(c *config.Config) **bool { return &c.Runs.Checkpoints.Plan }},
		{b.RunsCheckpointImplement, func(c *config.Config) **bool { return &c.Runs.Checkpoints.Implement }},
		{b.RunsTriageClarifyComment, func(c *config.Config) **bool { return &c.Runs.Triage.ClarifyComment }},
		{b.RunsTriagePriorArtEnabled, func(c *config.Config) **bool { return &c.Runs.Triage.PriorArt.Enabled }},
	} {
		if f.v == nil {
			continue
		}
		v := *f.v
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = &v })
	}
	for _, f := range []struct {
		v   *bool
		dst func(*config.Config) *bool
	}{
		{b.RunsTriageEnabled, func(c *config.Config) *bool { return &c.Runs.Triage.Enabled }},
		{b.RunsTriageClarityGateEnabled, func(c *config.Config) *bool { return &c.Runs.Triage.ClarityGate.Enabled }},
		{b.ExtVibeKanbanEnabled, func(c *config.Config) *bool { return &c.Runs.External.VibeKanban.Enabled }},
	} {
		if f.v == nil {
			continue
		}
		v := *f.v
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = v })
	}

	for _, f := range []struct {
		v    *int
		name string
		dst  func(*config.Config) *int
	}{
		{b.RunsWaitTimeoutSeconds, "runs wait_timeout_seconds", func(c *config.Config) *int { return &c.Runs.WaitTimeoutSeconds }},
		{b.RunsTriageMinBodyChars, "runs triage min_body_chars", func(c *config.Config) *int { return &c.Runs.Triage.MinBodyChars }},
		{b.RunsTriagePriorArtMaxFindings, "runs triage prior_art max_findings", func(c *config.Config) *int { return &c.Runs.Triage.PriorArt.MaxFindings }},
		{b.RunsTriagePriorArtMaxParksPerCycle, "runs triage prior_art max_parks_per_cycle", func(c *config.Config) *int { return &c.Runs.Triage.PriorArt.MaxParksPerCycle }},
	} {
		if f.v == nil {
			continue
		}
		if *f.v < 0 {
			return nil, fmt.Errorf("%s must be 0 (default) or greater", f.name)
		}
		v := *f.v
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = v })
	}

	if b.RunsTriageClarityGateThreshold != nil {
		v := *b.RunsTriageClarityGateThreshold
		if v < 0 || v > 100 {
			return nil, fmt.Errorf("runs triage clarity_gate threshold must be 0 (default) to 100")
		}
		steps = append(steps, func(c *config.Config) { c.Runs.Triage.ClarityGate.Threshold = v })
	}
	if b.RunsTriagePriorArtThreshold != nil {
		v := *b.RunsTriagePriorArtThreshold
		if v < 0 || v > 100 {
			return nil, fmt.Errorf("runs triage prior_art threshold must be 0 (default) to 100")
		}
		steps = append(steps, func(c *config.Config) { c.Runs.Triage.PriorArt.Threshold = v })
	}
	if b.RunsTriagePriorArtKinds != nil {
		kinds := []string{}
		for _, part := range strings.Split(*b.RunsTriagePriorArtKinds, ",") {
			k := strings.ToLower(strings.TrimSpace(part))
			if k == "" {
				continue
			}
			if !slices.Contains(config.DefaultPriorArtGateKinds, k) {
				return nil, fmt.Errorf("runs triage prior_art kinds must be empty (default) or a comma-separated list of %s", strings.Join(config.DefaultPriorArtGateKinds, ", "))
			}
			if !slices.Contains(kinds, k) {
				kinds = append(kinds, k)
			}
		}
		if len(kinds) == 0 {
			kinds = nil
		}
		steps = append(steps, func(c *config.Config) { c.Runs.Triage.PriorArt.Kinds = kinds })
	}
	if b.RunsTriagePriorArtBotCloseTTL != nil {
		d, err := parseSettingsDuration("runs triage prior_art bot_close_ttl", *b.RunsTriagePriorArtBotCloseTTL)
		if err != nil {
			return nil, err
		}
		steps = append(steps, func(c *config.Config) { c.Runs.Triage.PriorArt.BotCloseTTL = d })
	}

	if b.RunsWaitSeverity != nil {
		v := strings.ToLower(strings.TrimSpace(*b.RunsWaitSeverity))
		valid := v == ""
		for _, s := range runsWaitSeverities {
			valid = valid || v == s
		}
		if !valid {
			return nil, fmt.Errorf("runs wait_severity must be empty (default) or one of %s", strings.Join(runsWaitSeverities, ", "))
		}
		steps = append(steps, func(c *config.Config) { c.Runs.WaitSeverity = v })
	}

	if b.ExtFlueEndpoint != nil {
		v := strings.TrimRight(strings.TrimSpace(*b.ExtFlueEndpoint), "/")
		if v != "" {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
				return nil, fmt.Errorf("runs external flue endpoint must be empty or an http(s) URL without credentials, query or fragment")
			}
		}
		steps = append(steps, func(c *config.Config) { c.Runs.External.Flue.Endpoint = v })
	}

	if b.ExtVibeKanbanMode != nil && !config.ValidExternalBindingMode(*b.ExtVibeKanbanMode) {
		return nil, fmt.Errorf("extVibeKanbanMode must be one of %s", strings.Join(config.ExternalBindingModes(), ", "))
	}
	if b.ExtVibeKanbanMode != nil {
		v := strings.TrimSpace(*b.ExtVibeKanbanMode)
		steps = append(steps, func(c *config.Config) { c.Runs.External.VibeKanban.Mode = v })
	}
	if b.ExtVibeKanbanStateDir != nil {
		p, err := settingsAbsPath("runs external vibe_kanban state_dir", *b.ExtVibeKanbanStateDir, true)
		if err != nil {
			return nil, err
		}
		steps = append(steps, func(c *config.Config) { c.Runs.External.VibeKanban.StateDir = p })
	}

	for _, f := range []struct {
		raw  *string
		name string
		dst  func(*config.Config) *string
	}{
		{b.ExtFlueWorkflowVersion, "runs external flue workflow_version", func(c *config.Config) *string { return &c.Runs.External.Flue.WorkflowVersion }},
		{b.ExtOMPWorkflowVersion, "runs external omp workflow_version", func(c *config.Config) *string { return &c.Runs.External.OMP.WorkflowVersion }},
		{b.ExtVibeKanbanWorkflowVersion, "runs external vibe_kanban workflow_version", func(c *config.Config) *string { return &c.Runs.External.VibeKanban.WorkflowVersion }},
		{b.ExtVibeKanbanProjectID, "runs external vibe_kanban project_id", func(c *config.Config) *string { return &c.Runs.External.VibeKanban.ProjectID }},
	} {
		if f.raw == nil {
			continue
		}
		v := sanitizeString(*f.raw)
		if len(v) > maxRunsSettingLen || strings.ContainsAny(v, " \t\r\n") {
			return nil, fmt.Errorf("%s must be at most %d characters with no whitespace", f.name, maxRunsSettingLen)
		}
		dst := f.dst
		steps = append(steps, func(c *config.Config) { *dst(c) = v })
	}

	return func(c *config.Config) {
		for _, step := range steps {
			step(c)
		}
	}, nil
}

// featuresRunsResponse is the GET side of featuresRunsBody. Checkpoints and
// clarify_comment report their effective value (an unset key means true).
// The extFlueModeSetting/extOmpModeSetting/extVibeKanbanModeSetting values are
// the raw configured modes, so the mode selects show what hive.yaml holds
// rather than the effective "off" of a disabled binding.
func featuresRunsResponse(cfg *config.Config) map[string]interface{} {
	r := cfg.Runs
	vk := r.External.VibeKanban
	return map[string]interface{}{
		"runsEngine":              r.EngineOrDefault(),
		"runsEngines":             knownRunsEngines(),
		"openspecEnabled":         r.OpenSpec.Enabled,
		"openspecBinary":          r.OpenSpec.Binary,
		"openspecPollIntervalS":   int(r.OpenSpec.PollInterval().Seconds()),
		"speckitEnabled":          r.SpecKit.Enabled,
		"speckitBinary":           r.SpecKit.Binary,
		"speckitPollIntervalS":    int(r.SpecKit.PollInterval().Seconds()),
		"runsCheckpointSpec":      r.CheckpointBlocks("spec"),
		"runsCheckpointPlan":      r.CheckpointBlocks("plan"),
		"runsCheckpointImplement": r.CheckpointBlocks("implement"),
		"runsWaitTimeoutSeconds":  r.WaitTimeoutSeconds,
		"runsWaitSeverity":        r.WaitSeverity,
		"runsWaitSeverities":      runsWaitSeverities,

		"runsTriageEnabled":        r.Triage.Enabled,
		"runsTriageMinBodyChars":   r.Triage.MinBodyChars,
		"runsTriageClarifyComment": r.Triage.ShouldClarifyComment(),

		"runsTriageClarityGateEnabled":   r.Triage.ClarityGate.Enabled,
		"runsTriageClarityGateThreshold": r.Triage.ClarityGate.Threshold,

		"runsTriagePriorArtEnabled":   r.Triage.PriorArt.IsEnabled(),
		"runsTriagePriorArtThreshold": r.Triage.PriorArt.Threshold,

		"runsTriagePriorArtKinds":            strings.Join(r.Triage.PriorArt.Kinds, ", "),
		"runsTriagePriorArtMaxFindings":      r.Triage.PriorArt.MaxFindings,
		"runsTriagePriorArtMaxParksPerCycle": r.Triage.PriorArt.MaxParksPerCycle,
		"runsTriagePriorArtBotCloseTtl":      settingsDurationString(r.Triage.PriorArt.BotCloseTTL),

		"extFlueModeSetting":     r.External.Flue.Mode,
		"extFlueEndpoint":        r.External.Flue.Endpoint,
		"extFlueWorkflowVersion": r.External.Flue.WorkflowVersion,
		"extOmpModeSetting":      r.External.OMP.Mode,
		"extOmpWorkflowVersion":  r.External.OMP.WorkflowVersion,

		"extVibeKanbanEnabled":         vk.Enabled,
		"extVibeKanbanMode":            cfg.VibeKanbanBindingMode(),
		"extVibeKanbanModeSetting":     vk.Mode,
		"extVibeKanbanMcpCommand":      vk.MCPCommand,
		"extVibeKanbanProjectId":       vk.ProjectID,
		"extVibeKanbanStateDir":        vk.StateDir,
		"extVibeKanbanWorkflowVersion": vk.WorkflowVersion,

		"runsDefaults": map[string]interface{}{
			"runsEngine":                         config.DefaultRunsEngine,
			"openspecBinary":                     config.DefaultOpenSpecBinary,
			"openspecPollIntervalS":              config.DefaultOpenSpecPollS,
			"speckitBinary":                      config.DefaultSpecKitBinary,
			"speckitPollIntervalS":               config.DefaultSpecKitPollS,
			"runsWaitTimeoutSeconds":             config.DefaultRunsWaitTimeoutSeconds,
			"runsWaitSeverity":                   config.DefaultRunsWaitSeverity,
			"runsTriageMinBodyChars":             config.DefaultTriageMinBodyChars,
			"runsTriageClarityGateThreshold":     config.DefaultClarityGateThreshold,
			"runsTriagePriorArtThreshold":        config.DefaultPriorArtGateThreshold,
			"runsTriagePriorArtKinds":            strings.Join(config.DefaultPriorArtGateKinds, ", "),
			"runsTriagePriorArtMaxFindings":      config.DefaultPriorArtGateMaxFindings,
			"runsTriagePriorArtMaxParksPerCycle": config.DefaultPriorArtGateMaxParksPerCycle,
			"runsTriagePriorArtBotCloseTtl":      config.DefaultPriorArtGateBotCloseTTL.String(),
			"extFlueMode":                        config.DefaultFlueBindingMode,
			"implementCheckpointMinAcmm":         config.RunImplementCheckpointMinACMM,
		},
	}
}
