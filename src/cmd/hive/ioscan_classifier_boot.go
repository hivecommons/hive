package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/ioscan"
)

// ioscanClassifierSink is the part of the scheduler boot installs the
// semantic classifier on.
type ioscanClassifierSink interface {
	SetClassifier(ioscan.Classifier, ioscan.Thresholds)
	SetClassifierBudgetPerEval(int)
	SetClassifierUnavailableFunc(func(error))
	SetClassifierBlockedKickFunc(func(agent string))
}

// ioscanClassifierAlerter is the part of the dashboard boot raises the
// blocked-kick alert on (dashboard.Server satisfies it). nil means no
// dashboard.
type ioscanClassifierAlerter interface {
	AddSystemAlert(id, severity, message string)
	ClearSystemAlert(id string)
}

// ioscanClassifierBlockedAlertID identifies the persistent dashboard alert
// raised when the classifier is required at the current ACMM level but
// cannot run, so every kick carrying untrusted text is being withheld.
const ioscanClassifierBlockedAlertID = "ioscan-classifier-blocked"

// installIoscanClassifier builds the semantic injection classifier when the
// ACMM level (or an explicit setting) enables it. An empty
// ioscan.classifier.backend uses the OpenAI-compatible HTTP endpoint when
// one is resolved (governor.trajectory, then governor.litellm, then a model
// gateway from governor.gateways, #20518); with no endpoint it falls back to
// the subscription CLI the hive's own agents run on, when that CLI can run
// tool-less (#14499) and its own sign-in check does not report it signed
// out (#20524; a backend with no check, or an unclear answer, keeps it). A named
// backend runs the classifier through that CLI, tool-less, with the low
// per-pass budget and the daily quota. A backend that cannot run tool-less
// is refused with one log line and handled like any classifier that cannot
// be built: withheld text at fail-closed, no classifier at fail-open. When
// the classifier is fail-closed and cannot run, a persistent dashboard alert
// says that kicks are being blocked and how to fix it; the alert is cleared
// on a successful score or a boot where the classifier runs or is not required.
func installIoscanClassifier(sched ioscanClassifierSink, alerts ioscanClassifierAlerter, cfg *config.Config, logger *slog.Logger, now func() time.Time) {
	acmmLevel := cfg.ACMMLevelOrZero()
	// alert holds what the blocked-kick alert says: the route this boot
	// picked (set below, before any score can fail), the last classifier
	// error and the agents whose kicks were withheld.
	alert := &ioscanClassifierAlert{alerts: alerts, acmmLevel: acmmLevel}
	sched.SetClassifierUnavailableFunc(func(err error) {
		if err == nil {
			alert.clear()
			return
		}
		alert.raise(err)
	})
	sched.SetClassifierBlockedKickFunc(alert.blockedKick)
	resolved := config.ResolveIoscanClassifier(cfg, acmmLevel, ioscanClassifierFallbackBackend(cfg))
	if !resolved.Enabled {
		alert.clear()
		return
	}
	classifierFailClosed := resolved.FailClosed
	cl := cfg.Ioscan.Classifier
	thresholds := ioscan.Thresholds{Warn: cl.WarnThreshold, Block: cl.BlockThreshold}
	accepted := strings.Join(ioscan.ToollessBackends(), ", ")

	backend, endpoint, apiKey, model := resolved.Backend, resolved.Endpoint, resolved.APIKey, resolved.Model
	endpointSource, fallback := resolved.EndpointSource, resolved.Fallback
	signedOut := ""
	// Only an explicit signed-out result rejects the boot-only CLI fallback.
	if fallback && ioscanClassifierCLIAuthProbe(context.Background(), backend) == ioscan.CLIAuthSignedOut {
		signedOut, backend, fallback = backend, "", false
	}
	tried := ""
	switch {
	case signedOut != "":
		tried = "no model endpoint (none in governor.trajectory, governor.litellm or Settings → Model Gateways), then the " + signedOut +
			" CLI most of the hive's agents run on, which was skipped because its own sign-in check reports it is not signed in on the hive host (as the hive process user); " +
			"add a model gateway, or sign that CLI in and save Input Defense"
	case fallback:
		tried = "no model endpoint (none in governor.trajectory, governor.litellm or Settings → Model Gateways), then the " + backend + " CLI most of the hive's agents run on"
	case backend != "":
		tried = "the " + backend + " CLI set in ioscan.classifier.backend"
	case endpoint != "":
		tried = "the model endpoint from " + endpointSource
	default:
		tried = "no model endpoint (none in governor.trajectory, governor.litellm or Settings → Model Gateways) and no agent runs on a CLI the classifier can use"
	}
	alert.setTried(tried)

	if backend != "" {
		// A backend with no default model of its own (omp in its isolated
		// profile) takes the model the hive's agents on that backend run
		// with when ioscan.classifier.model is empty.
		cliModel, modelFromAgents := cl.Model, false
		if cliModel == "" && ioscan.RequiresModel(backend) {
			cliModel = ioscanClassifierAgentModel(cfg, backend)
			modelFromAgents = cliModel != ""
		}
		// NewCLIClassifier refuses exactly the backends SupportsToolless
		// rejects, and a model-less launch of a backend that needs one.
		classifier, cerr := ioscan.NewCLIClassifier(backend, cliModel, cl.CLIDailyQuotaOrDefault(), now)
		if cerr != nil {
			if classifierFailClosed {
				sched.SetClassifier(ioscan.UnavailableClassifier{Err: cerr}, ioscan.Thresholds{})
				alert.raise(cerr)
			} else {
				alert.clear()
			}
			if errors.Is(cerr, ioscan.ErrCLIModelRequired) {
				logger.Error("ioscan classifier backend refused: it has no default model in the classifier's isolated profile and none is configured",
					"backend", backend, "backend_from_agents", fallback, "fail_closed", classifierFailClosed, "acmm_level", acmmLevel,
					"fix", "set ioscan.classifier.model (Settings → Security → Input Defense), or give the hive's "+backend+" agents a model in agents.*.model")
				return
			}
			logger.Error("ioscan classifier backend refused: it cannot run with no tools, no MCP, no GitHub token and an empty working directory",
				"backend", backend, "accepted", accepted, "fail_closed", classifierFailClosed, "acmm_level", acmmLevel,
				"fix", "set ioscan.classifier.backend to one of "+accepted+", or leave it empty to use the model endpoint (Settings → Security → Input Defense)")
			return
		}
		sched.SetClassifier(ioscan.NewCachedClassifier(classifier, ioscan.DefaultClassifierCacheEntries), thresholds)
		sched.SetClassifierBudgetPerEval(cl.CLIBudgetPerEvalOrDefault())
		alert.clear()
		logger.Info("ioscan semantic classifier enabled", "backend", backend, "backend_from_agents", fallback, "model", cliModel, "model_from_agents", modelFromAgents,
			"budget_per_eval", cl.CLIBudgetPerEvalOrDefault(), "daily_quota", cl.CLIDailyQuotaOrDefault(), "fail_closed", classifierFailClosed)
		return
	}

	if cl.Model != "" {
		model = cl.Model
	}
	if model == "" {
		model = ioscan.DefaultClassifierModel
	}
	effort := cl.NormalizedReasoningEffort()
	classifier, cerr := ioscan.NewLLMClassifier(ioscan.LLMClassifierConfig{
		Endpoint:   endpoint,
		APIKeyFunc: ioscanClassifierAPIKey(cfg, endpoint, apiKey),
		Model:      model,
		// ioscan.classifier.timeout_s; unset keeps the 20s default (#20784).
		Timeout: cl.TimeoutOrDefault(),
		// ioscan.classifier.reasoning_effort; empty omits it (#23258).
		ReasoningEffort: effort,
	})
	switch {
	case cerr != nil && classifierFailClosed:
		// The level requires the classifier and it cannot run: withhold
		// untrusted text rather than silently scanning without it.
		sched.SetClassifier(ioscan.UnavailableClassifier{Err: cerr}, ioscan.Thresholds{})
		alert.raise(cerr)
		logger.Error("ioscan classifier required at this ACMM level but not running; untrusted text is withheld and kicks carrying it are blocked",
			"reason", cerr.Error(), "acmm_level", acmmLevel, "signed_out_cli", signedOut,
			"fix", "add a model gateway (Settings → Model Gateways) or configure governor.trajectory/litellm, set ioscan.classifier.backend to one of "+accepted+", or set ioscan.classifier.enabled: false or ioscan.classifier.fail_mode: open")
	case cerr != nil:
		alert.clear()
		logger.Warn("ioscan classifier enabled but not running", "reason", cerr.Error(), "signed_out_cli", signedOut)
	default:
		sched.SetClassifier(ioscan.NewCachedClassifier(classifier, ioscan.DefaultClassifierCacheEntries), thresholds)
		// An endpoint call starts no process, so it gets its own, larger
		// per-pass call limit (#20763).
		sched.SetClassifierBudgetPerEval(cl.EndpointCallsPerEvalOrDefault())
		alert.clear()
		logger.Info("ioscan semantic classifier enabled", "model", model, "endpoint_from", endpointSource,
			"calls_per_eval", cl.EndpointCallsPerEvalOrDefault(), "timeout_s", cl.TimeoutSecondsOrDefault(),
			"reasoning_effort", effort, "fail_closed", classifierFailClosed)
	}
}

// reinstallIoscanClassifier re-runs installIoscanClassifier against the live
// config after an Input Defense save, so a new backend or fail mode applies
// without a restart (#16973). A run that installs nothing (classifier off, or
// fail-open with no runnable classifier) drops the classifier an earlier run
// installed, so a stale unavailable classifier cannot keep withholding text.
func reinstallIoscanClassifier(sched ioscanClassifierSink, alerts ioscanClassifierAlerter, cfg *config.Config, logger *slog.Logger, now func() time.Time) {
	rec := &ioscanClassifierSetRecorder{ioscanClassifierSink: sched}
	installIoscanClassifier(rec, alerts, cfg, logger, now)
	if !rec.set {
		sched.SetClassifier(nil, ioscan.Thresholds{})
	}
}

// ioscanAlerts is the dashboard the ioscan classifier raises its blocked-kick
// alert on, as a nil interface (not a typed nil) when there is no dashboard.
func (b *boot) ioscanAlerts() ioscanClassifierAlerter {
	if b == nil || b.dashSrv == nil {
		return nil
	}
	return b.dashSrv
}

// reinstallIoscanClassifier rebuilds the scheduler's semantic classifier
// from the live config: after an Input Defense save (#16973) and after a
// runtime ACMM level change, since the level decides whether the classifier
// is required and which fail mode applies. No-op before the scheduler exists.
func (b *boot) reinstallIoscanClassifier() {
	if b == nil || b.sched == nil || b.cfg == nil {
		return
	}
	logger := b.logger
	if logger == nil {
		logger = slog.Default()
	}
	reinstallIoscanClassifier(b.sched, b.ioscanAlerts(), b.cfg, logger, time.Now)
}

// ioscanClassifierSetRecorder notes whether installIoscanClassifier installed
// a classifier.
type ioscanClassifierSetRecorder struct {
	ioscanClassifierSink
	set bool
}

func (r *ioscanClassifierSetRecorder) SetClassifier(c ioscan.Classifier, t ioscan.Thresholds) {
	r.set = true
	r.ioscanClassifierSink.SetClassifier(c, t)
}

// ioscanClassifierGateway is config.IoscanClassifierGateway: the model
// gateway the classifier uses when governor.trajectory and governor.litellm
// resolve no endpoint. The pack preflight reads the same function.
func ioscanClassifierGateway(cfg *config.Config) *config.GatewayConfig {
	return config.IoscanClassifierGateway(cfg)
}

// ioscanClassifierAPIKey resolves the endpoint classifier's key from the live
// config for each request, so a key rotated in Settings → Model Gateways, in
// governor.litellm or in its key file reaches the classifier on its next call.
// Nothing reinstalls the classifier on those saves, so a key fixed at install
// kept sending the old key, the endpoint answered 401 and fail-closed withheld
// every untrusted text until a restart (#21057). The live route's key is only
// used while it still resolves the endpoint the classifier was built for;
// otherwise the key resolved at install is kept, never another endpoint's.
func ioscanClassifierAPIKey(cfg *config.Config, endpoint, installed string) func() string {
	return func() string {
		if r := config.ResolveIoscanClassifier(cfg, cfg.ACMMLevelOrZero(), ""); r.Endpoint == endpoint {
			return r.APIKey
		}
		return installed
	}
}

// ioscanClassifierCLIAuthProbe is the fallback CLI's own sign-in check,
// replaced in tests.
var ioscanClassifierCLIAuthProbe = ioscan.ProbeCLIAuth

// ioscanClassifierFallbackBackend picks the subscription CLI the classifier
// runs through when no backend is configured and no model endpoint is
// resolved: the tool-less-capable backend most of the hive's agents run on,
// ties broken by name so the choice is stable across boots. Empty when no
// agent runs on a backend ioscan.SupportsToolless accepts.
func ioscanClassifierFallbackBackend(cfg *config.Config) string {
	counts := map[string]int{}
	for _, agent := range cfg.Agents {
		b := strings.ToLower(strings.TrimSpace(agent.Backend))
		if ioscan.SupportsToolless(b) {
			counts[b]++
		}
	}
	if len(counts) == 0 {
		return ""
	}
	backends := make([]string, 0, len(counts))
	for b := range counts {
		backends = append(backends, b)
	}
	sort.Slice(backends, func(i, j int) bool {
		if counts[backends[i]] != counts[backends[j]] {
			return counts[backends[i]] > counts[backends[j]]
		}
		return backends[i] < backends[j]
	})
	return backends[0]
}

// ioscanClassifierAgentModel is the model the classifier uses for a CLI
// backend that has no default of its own when ioscan.classifier.model is
// empty: the model most of the hive's agents on that backend run with, ties
// broken by name so the choice is stable across boots. Empty when no agent
// on that backend names a model.
func ioscanClassifierAgentModel(cfg *config.Config, backend string) string {
	counts := map[string]int{}
	for _, agent := range cfg.Agents {
		if !strings.EqualFold(strings.TrimSpace(agent.Backend), backend) {
			continue
		}
		if m := strings.TrimSpace(agent.Model); m != "" {
			counts[m]++
		}
	}
	if len(counts) == 0 {
		return ""
	}
	models := make([]string, 0, len(counts))
	for m := range counts {
		models = append(models, m)
	}
	sort.Slice(models, func(i, j int) bool {
		if counts[models[i]] != counts[models[j]] {
			return counts[models[i]] > counts[models[j]]
		}
		return models[i] < models[j]
	})
	return models[0]
}

// ioscanClassifierMaxBlockedAgents bounds how many blocked agents the alert
// names; the rest are counted.
const ioscanClassifierMaxBlockedAgents = 10

// Settings deep links for the alert. A field the dashboard renders gets the
// per-field anchor #settings/<yaml.key>, which opens its tab, scrolls to the
// field and highlights it (#20519); Model Gateways is a tab with no single
// field, so it keeps #config/governor/<tab>. The dashboard renders
// [label](#settings/...) and [label](#config/...) as in-page links.
const (
	ioscanClassifierBackendLink  = "[Classifier backend](#settings/ioscan.classifier.backend)"
	ioscanModelGatewaysLink      = "[Model Gateways](#config/governor/Model%20Gateways)"
	ioscanTrajectoryEndpointLink = "[Reviewer endpoint](#settings/governor.trajectory.endpoint)"
)

// ioscanClassifierAlert is the blocked-kick alert one install raises: the
// route tried, the last classifier error, and the agents whose kicks were
// withheld (deduplicated, at most ioscanClassifierMaxBlockedAgents named).
// The scheduler calls it from kick paths, so it is safe for concurrent use.
type ioscanClassifierAlert struct {
	alerts    ioscanClassifierAlerter
	acmmLevel int

	mu      sync.Mutex
	tried   string
	cause   error
	blocked []string
	seen    map[string]bool
}

func (a *ioscanClassifierAlert) setTried(tried string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tried = tried
}

// raise records cause and raises (or refreshes) the alert.
func (a *ioscanClassifierAlert) raise(cause error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cause = cause
	a.publishLocked()
}

// clear drops the alert and forgets the blocked agents: the classifier ran,
// or is not required.
func (a *ioscanClassifierAlert) clear() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cause = nil
	a.blocked, a.seen = nil, nil
	clearIoscanClassifierAlert(a.alerts)
}

// blockedKick notes that agent's kick was withheld while the classifier was
// failing and refreshes the alert when that adds a new agent.
func (a *ioscanClassifierAlert) blockedKick(agent string) {
	agent = strings.TrimSpace(agent)
	if agent == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.seen[agent] {
		return
	}
	if a.seen == nil {
		a.seen = map[string]bool{}
	}
	a.seen[agent] = true
	a.blocked = append(a.blocked, agent)
	if a.cause != nil {
		a.publishLocked()
	}
}

func (a *ioscanClassifierAlert) publishLocked() {
	if a.alerts == nil || a.cause == nil {
		return
	}
	a.alerts.AddSystemAlert(ioscanClassifierBlockedAlertID, "error",
		ioscanClassifierBlockedAlertMessage(a.acmmLevel, a.tried, a.blocked, a.cause))
}

// ioscanClassifierBlockedAgents is the alert's list of blocked agents, sorted,
// with the ones past ioscanClassifierMaxBlockedAgents counted. Empty when no
// kick has been withheld yet.
func ioscanClassifierBlockedAgents(agents []string) string {
	if len(agents) == 0 {
		return ""
	}
	names := append([]string(nil), agents...)
	sort.Strings(names)
	more := 0
	if len(names) > ioscanClassifierMaxBlockedAgents {
		more = len(names) - ioscanClassifierMaxBlockedAgents
		names = names[:ioscanClassifierMaxBlockedAgents]
	}
	out := strings.Join(names, ", ")
	if more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

// ioscanClassifierBlockedAlertMessage is the dashboard text for a required
// classifier that cannot run. tried names the route the hive picked and
// blocked the agents whose kicks were withheld so far.
func ioscanClassifierBlockedAlertMessage(acmmLevel int, tried string, blocked []string, cause error) string {
	if tried == "" {
		tried = "unknown"
	}
	blockedLine := ""
	if names := ioscanClassifierBlockedAgents(blocked); names != "" {
		blockedLine = "Kicks withheld so far for: " + names + ". "
	}
	return fmt.Sprintf("ioscan semantic classifier is required at ACMM L%d but failed or is unavailable (%v). "+
		"Tried: %s. "+
		"%s"+
		"Kicks carrying untrusted text (issues, comments, PR bodies, reviews) can be withheld until this is fixed. "+
		"Fix: add a model gateway in Settings → Model Gateways (or configure governor.trajectory or governor.litellm), "+
		"set ioscan.classifier.backend to one of %s in Settings → Security → Input Defense, or accept scanning without the classifier by setting ioscan.fail_mode to open "+
		"(the Fail mode control in that tab; ioscan.classifier.fail_mode: open in hive.yaml overrides it for the classifier alone). "+
		"Note: setting the Trajectory Review reviewer endpoint (governor.trajectory.endpoint) also turns on the trajectory review lane, "+
		"which reviews running agents and, with on_divergence: pause, pauses an agent that drifts; a model gateway or ioscan.classifier.backend fixes the classifier alone. "+
		"Input Defense changes saved in Settings → Security apply immediately; a model endpoint or hive.yaml edit takes effect after the hive restarts. "+
		"Open: %s, %s, %s.",
		acmmLevel, cause, tried, blockedLine, strings.Join(ioscan.ToollessBackends(), ", "), ioscanClassifierBackendLink, ioscanModelGatewaysLink, ioscanTrajectoryEndpointLink)
}

func clearIoscanClassifierAlert(alerts ioscanClassifierAlerter) {
	if alerts == nil {
		return
	}
	alerts.ClearSystemAlert(ioscanClassifierBlockedAlertID)
}
