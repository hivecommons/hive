package config

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/ioscan"
)

// Requirement ids an ACMM pack level can list under `requires:`
// (hivecommons/hive#20520). Each one has a check in packRequirementChecks.
const (
	// PackRequirementIoscanClassifier: the semantic input classifier must be
	// able to run, because the level makes it fail closed and kicks that
	// carry untrusted text are withheld while it cannot.
	PackRequirementIoscanClassifier = "ioscan-classifier"
	// PackRequirementTrajectoryReviewer: the Trajectory Review lane is on and
	// needs a reviewer endpoint and model (GovernorConfig.ReviewerReady), or
	// it shows as enabled while reviewing nothing.
	PackRequirementTrajectoryReviewer = "trajectory-reviewer"
)

// PackRequirement is one setting a pack level needs and the hive does not
// have yet. Settings names the dashboard place to fix it; Anchor is the
// dashboard hash (#settings/<yaml.key>) that opens that Settings tab, scrolls
// to the exact field and highlights it (#20519).
type PackRequirement struct {
	ID       string `json:"id"`
	Reason   string `json:"reason"`
	Settings string `json:"settings"`
	Anchor   string `json:"anchor"`
}

type packRequirementCheck struct {
	settings string
	anchor   string
	// unmet returns a reason when cfg does not meet the requirement at level,
	// or "" when it does.
	unmet func(cfg *Config, level int) string
}

var packRequirementChecks = map[string]packRequirementCheck{
	PackRequirementIoscanClassifier: {
		settings: "Settings → Security → Input Defense",
		anchor:   "#settings/ioscan.classifier.backend",
		unmet:    ioscanClassifierRequirementUnmet,
	},
	PackRequirementTrajectoryReviewer: {
		settings: "Settings → Features → Trajectory Review",
		anchor:   "#settings/governor.trajectory.endpoint",
		unmet:    trajectoryReviewerRequirementUnmet,
	},
}

// KnownPackRequirement reports whether id has a check, so a pack cannot
// declare a requirement the preflight silently ignores.
func KnownPackRequirement(id string) bool {
	_, ok := packRequirementChecks[id]
	return ok
}

// PackRequirementAnchors returns each known requirement's Settings anchor by
// id, so the dashboard tests can check every anchor opens a field that
// Settings renders.
func PackRequirementAnchors() map[string]string {
	out := make(map[string]string, len(packRequirementChecks))
	for id, check := range packRequirementChecks {
		out[id] = check.anchor
	}
	return out
}

// UnmetPackRequirements returns the requirements the pack declares that cfg
// does not meet at the pack's level, in the pack's order. Applying a pack
// does not write the settings these checks read (ioscan, governor.litellm,
// governor.trajectory), so checking the current config at the target level
// gives the state the hive will be in after the apply.
func UnmetPackRequirements(cfg *Config, pack ACMMPack) []PackRequirement {
	out := []PackRequirement{}
	if cfg == nil {
		return out
	}
	for _, id := range pack.Requires {
		check, ok := packRequirementChecks[id]
		if !ok {
			continue
		}
		if reason := check.unmet(cfg, pack.Level); reason != "" {
			out = append(out, PackRequirement{ID: id, Reason: reason, Settings: check.settings, Anchor: check.anchor})
		}
	}
	return out
}

// ioscanClassifierRequirementUnmet uses the same level-aware switches boot
// does (ClassifierEnabledAtLevel, ClassifierFailClosedAtLevel): a hive that
// turned the classifier off or set it to fail open has nothing blocking.
// Otherwise the classifier needs a configured CLI backend that can run
// tool-less, or a model endpoint: ResolveReviewer's, else the model gateway
// IoscanClassifierGateway picks, the endpoints boot gives the HTTP
// classifier. Boot's last resort, the CLI most agents run on,
// does not count: whether that CLI is signed in cannot be known before it is
// tried, and an unusable one is what blocked kicks in hivecommons/hive#20518.
func ioscanClassifierRequirementUnmet(cfg *Config, level int) string {
	if !cfg.Ioscan.ClassifierEnabledAtLevel(level) || !cfg.Ioscan.ClassifierFailClosedAtLevel(level) {
		return ""
	}
	withheld := fmt.Sprintf("L%d needs the input classifier: without it, kicks that carry untrusted text are withheld", level)
	cl := cfg.Ioscan.Classifier
	if backend := cl.CLIBackend(); backend != "" {
		if !ioscan.SupportsToolless(backend) {
			return fmt.Sprintf("%s. ioscan.classifier.backend %q cannot run without tools; use one of %s.", withheld, backend, strings.Join(ioscan.ToollessBackends(), ", "))
		}
		if ioscan.RequiresModel(backend) && strings.TrimSpace(cl.Model) == "" && !agentOnBackendHasModel(cfg, backend) {
			return fmt.Sprintf("%s. ioscan.classifier.backend %q needs a model; set ioscan.classifier.model.", withheld, backend)
		}
		return ""
	}
	if endpoint, _, _ := cfg.Governor.ResolveReviewer(); endpoint != "" {
		return ""
	}
	if IoscanClassifierGateway(cfg) != nil {
		return ""
	}
	return withheld + ". No model endpoint resolves (governor.trajectory, governor.litellm or Settings → Model Gateways) and no ioscan.classifier.backend is set. " +
		"Setting governor.trajectory.endpoint also turns on the trajectory review lane, which can pause agents; a model gateway or ioscan.classifier.backend fixes the classifier alone."
}

// IoscanClassifierGateway is the model gateway the classifier uses when
// governor.trajectory and governor.litellm resolve no endpoint: the default
// (first) gateway, else the first gateway of kind litellm. A gateway with no
// endpoint, or of kind watsonx (which needs an IAM-minted bearer, not the raw
// key), is skipped. nil when none is usable. Boot and the pack preflight
// both read it, so they agree on whether the classifier has an endpoint.
func IoscanClassifierGateway(cfg *Config) *GatewayConfig {
	usable := func(gw GatewayConfig) bool {
		return strings.TrimSpace(gw.Endpoint) != "" && !strings.EqualFold(strings.TrimSpace(gw.Kind), GatewayKindWatsonx)
	}
	gws := cfg.Governor.ResolvedGateways()
	if len(gws) > 0 && usable(gws[0]) {
		gw := gws[0]
		return &gw
	}
	for _, gw := range gws {
		if strings.EqualFold(strings.TrimSpace(gw.Kind), GatewayKindLiteLLM) && usable(gw) {
			return &gw
		}
	}
	return nil
}

// agentOnBackendHasModel reports whether any agent on backend names a model,
// the model boot hands a CLI backend that has no default of its own.
func agentOnBackendHasModel(cfg *Config, backend string) bool {
	for _, agent := range cfg.Agents {
		if strings.EqualFold(strings.TrimSpace(agent.Backend), backend) && strings.TrimSpace(agent.Model) != "" {
			return true
		}
	}
	return false
}

// trajectoryReviewerRequirementUnmet is GovernorConfig.ReviewerReady for a
// lane that is on. A lane the operator turned off reviews nothing by choice.
func trajectoryReviewerRequirementUnmet(cfg *Config, _ int) string {
	if !cfg.Governor.Trajectory.IsEnabled() || cfg.Governor.ReviewerReady() {
		return ""
	}
	return "Trajectory Review is on, but no reviewer endpoint and model resolve, so the lane does not run. With an endpoint set it reviews running agents and, with on_divergence: pause, pauses an agent that drifts."
}
