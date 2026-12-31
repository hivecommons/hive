package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentsmd"
	"github.com/hivecommons/hive/crux/paneclass"
	"github.com/hivecommons/hive/crux/skillreg"
	"github.com/hivecommons/hive/crux/watchdog"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/housestyle"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/planning"
	"github.com/hivecommons/hive/pkg/resolve"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/tokens"
	"github.com/hivecommons/hive/pkg/upstreamwatch"
)

// skillsConventionalDir is the conventional on-disk location the dashboard
// probes for a skills registry. It is the same directory the scheduler loads at
// kick time (scheduler.skillsRegistryDir), so the count reported here and the
// skills actually injected into an agent's context come from one place. The
// load stays best-effort and optional: an absent directory reports "not
// configured" rather than an error.
//
// It is a var, not a const, purely so tests can point it at a temp dir.
var skillsConventionalDir = dataVolumePath + "/skills"

const defaultLookbackHours = 24

// Cadence sentinel values: a per-mode cadence set to one of these means the
// governor will not kick the agent on a timer in that mode. Named constants so
// the two next-kick computations below agree on the exact spellings the config
// layer emits, rather than each carrying its own literal list — the drift these
// were introduced to prevent, and which had already started before they were
// wired in.
//
// config.Cadence.IsPaused() remains the authority for the interval-mode
// judgment (it also accepts "paused" and "0"); these are the string-cadence
// spellings the dashboard's own formatting paths compare against.
const (
	cadencePause    = "pause"
	cadenceOff      = "off"
	cadenceOnDemand = "on demand"
)

// SetProxyViolationsProvider registers a function that returns per-agent
// proxy violation counts, called during status builds.
func SetProxyViolationsProvider(fn func() map[string]int) {
	proxyViolationsMu.Lock()
	defer proxyViolationsMu.Unlock()
	proxyViolationsFn = fn
}

func getProxyViolationsFn() func() map[string]int {
	proxyViolationsMu.RLock()
	defer proxyViolationsMu.RUnlock()
	return proxyViolationsFn
}

// SetBackendAuthProvider registers a function reporting whether shared
// credentials exist for a CLI backend (available, known). Lets the status
// build show honest auth state for agents with no running pane.
func SetBackendAuthProvider(fn func(backend string) (bool, bool)) {
	backendAuthMu.Lock()
	defer backendAuthMu.Unlock()
	backendAuthFn = fn
}

func getBackendAuthFn() func(backend string) (bool, bool) {
	backendAuthMu.RLock()
	defer backendAuthMu.RUnlock()
	return backendAuthFn
}

// SetAgentAuthProvider registers a PER-AGENT auth probe (agent.Manager's
// AgentAuthAvailable). It supersedes the backend-level SetBackendAuthProvider
// wherever it is registered, because the backend-level probe stats ONE shared
// credential path (/data/home/.claude/.credentials.json) that is empty under
// the per-agent-UID layout — every agent then reported (known, !available) and
// the dashboard painted a 🔑 "needs login" badge on agents that were running,
// being kicked, and passing deep health. The per-agent probe resolves the
// agent's OWN home and gates on whether the backend has an interactive login
// at all. The backend-level provider is retained as a fallback for callers
// that only know a backend name.
func SetAgentAuthProvider(fn func(agentName string) (bool, bool)) {
	backendAuthMu.Lock()
	defer backendAuthMu.Unlock()
	agentAuthFn = fn
}

func getAgentAuthFn() func(agentName string) (bool, bool) {
	backendAuthMu.RLock()
	defer backendAuthMu.RUnlock()
	return agentAuthFn
}

// SetAgentRefreshableProvider registers the per-agent "is this credential
// refreshable without a human login?" probe (agent.Manager's
// AgentCredentialRefreshable, ADR-0024). known=false leaves
// backendAuthRefreshable absent.
func SetAgentRefreshableProvider(fn func(agentName string) (bool, bool)) {
	backendAuthMu.Lock()
	defer backendAuthMu.Unlock()
	agentRefreshableFn = fn
}

func getAgentRefreshableFn() func(agentName string) (bool, bool) {
	backendAuthMu.RLock()
	defer backendAuthMu.RUnlock()
	return agentRefreshableFn
}

var (
	backendAuthMu sync.RWMutex
	backendAuthFn func(backend string) (bool, bool)
	agentAuthFn   func(agentName string) (bool, bool)

	agentRefreshableFn func(agentName string) (bool, bool)

	cachedHealth   map[string]any
	cachedHealthMu sync.RWMutex

	// cachedGreenStreak carries the real green-CI streak (#5226) computed on
	// the status-build path, where a GitHub client and context already exist.
	// The ACMM advisor endpoint reads this cache rather than calling GitHub
	// itself, so an advisory HTTP request never triggers an Actions API call.
	// cachedGreenStreakOK stays false until a collect has actually succeeded,
	// which is what keeps "not measured yet" distinct from a measured zero.
	cachedGreenStreak   int
	cachedGreenStreakOK bool
	cachedGreenStreakMu sync.RWMutex

	proxyViolationsMu sync.RWMutex
	proxyViolationsFn func() map[string]int

	entitledModelsMu sync.RWMutex
	entitledModelsFn func(endpoint string) (models []string, source string, known bool)

	inferenceAuthMu sync.RWMutex
	inferenceAuthFn func() (errMsg string, since time.Time)
	// inferenceLastError* carry the proxy's per-agent most recent inference
	// error text (#11761) — the full message, not the clipped pane line.
	inferenceLastErrorMu sync.RWMutex
	inferenceLastErrorFn func(agent string) (msg string, status int, at time.Time, ok bool)
	// inferenceBudget* carry the PROVIDER spending-limit signal (#4294) —
	// distinct from the auth signal above and from the hive's own token budget.
	inferenceBudgetMu sync.RWMutex
	inferenceBudgetFn func() (errMsg string, since, lastRebuff time.Time, rebuffs int)

	// releaseLineLag* carry the v5-behind-v4 drift signal (#6960): how far the
	// hosted edge line has fallen behind the stable default branch, and whether
	// that lag has crossed the alarm threshold. Wired to hub.ReleaseLineLagStatus
	// where the SHA poller runs; nil elsewhere, which buildReleaseLineLag treats
	// as "unknown" (NOT healthy).
	releaseLineLagMu sync.RWMutex
	releaseLineLagFn func() *FrontendReleaseLineLag
)

// SetEntitledModelsProvider registers a function that reports the per-key
// entitled model set the proxy has learned for a LiteLLM endpoint (from a
// key-info probe or a "team not allowed" 403). The dashboard uses it to narrow
// the LiteLLM model dropdown to models the configured key can actually use.
func SetEntitledModelsProvider(fn func(endpoint string) (models []string, source string, known bool)) {
	entitledModelsMu.Lock()
	defer entitledModelsMu.Unlock()
	entitledModelsFn = fn
}

func getEntitledModelsFn() func(endpoint string) (models []string, source string, known bool) {
	entitledModelsMu.RLock()
	defer entitledModelsMu.RUnlock()
	return entitledModelsFn
}

// SetInferenceAuthProvider registers a function reporting the proxy's current
// inference-backend auth-failure signal: a non-empty, log-safe cause string
// (and the time it first latched) ONLY while the backend has been auth-failing
// for several consecutive calls, empty otherwise. The heartbeat builder reports
// it to the hub so a hive silently 401'ing on every inference call surfaces as
// a health signal instead of merely looking quiet. Wired to the proxy's
// InferenceAuthError; nil in tests and on spokes with no proxy, which the
// accessors below tolerate.
func SetInferenceAuthProvider(fn func() (errMsg string, since time.Time)) {
	inferenceAuthMu.Lock()
	defer inferenceAuthMu.Unlock()
	inferenceAuthFn = fn
}

func getInferenceAuthFn() func() (errMsg string, since time.Time) {
	inferenceAuthMu.RLock()
	defer inferenceAuthMu.RUnlock()
	return inferenceAuthFn
}

// SetInferenceLastErrorProvider registers a function reporting the most recent
// inference error the proxy returned to one agent (#11761). Claude Code clips
// its retry status line to one pane row beside the "Retrying in Ns" countdown,
// so the pane-derived ProviderErrorLine is truncated until every retry is
// exhausted; the proxy generated that message and holds it in full. Wired to
// the proxy's LastInferenceError; nil in tests and on spokes with no proxy,
// which agentInferenceLastError tolerates (the card then keeps the pane line).
func SetInferenceLastErrorProvider(fn func(agent string) (msg string, status int, at time.Time, ok bool)) {
	inferenceLastErrorMu.Lock()
	defer inferenceLastErrorMu.Unlock()
	inferenceLastErrorFn = fn
}

func getInferenceLastErrorFn() func(agent string) (msg string, status int, at time.Time, ok bool) {
	inferenceLastErrorMu.RLock()
	defer inferenceLastErrorMu.RUnlock()
	return inferenceLastErrorFn
}

// inferenceLastErrorMaxAge bounds how old a proxy-recorded inference error may
// be and still be shown on an agent card. Claude Code's whole retry ladder
// (10 attempts, backoff capped near 40s) finishes well inside it, so a live
// outage stays visible, while an error from an agent that has since gone quiet
// without a successful call (which would clear it) ages out.
const inferenceLastErrorMaxAge = 15 * time.Minute

// agentInferenceLastError returns the proxy's full last-inference-error text
// for proc, or ok=false when it should not be shown. Conservative gating: the
// entry must be recent (inferenceLastErrorMaxAge) AND relevant to the agent's
// current state — either hive already classified a provider/backend-auth
// error from the pane, or the error happened during the current turn (newer
// than the last kick), which is exactly the mid-retry window #11761 is about.
// A successful inference call clears the proxy entry, so a recovered agent
// never shows it.
func agentInferenceLastError(proc *crux.Process, now time.Time) (msg string, at time.Time, ok bool) {
	fn := getInferenceLastErrorFn()
	if fn == nil || proc == nil {
		return "", time.Time{}, false
	}
	m, _, when, found := fn(proc.Name)
	m = strings.TrimSpace(m)
	if !found || m == "" || when.IsZero() || now.Sub(when) > inferenceLastErrorMaxAge {
		return "", time.Time{}, false
	}
	providerErr := proc.ProviderErrorClass != "" && now.Before(proc.ProviderErrorBackoffUntil)
	backendAuthErr := proc.BackendAuth.Status != "" && proc.BackendAuth.Status != crux.BackendAuthOK
	duringTurn := proc.LastKick != nil && when.After(*proc.LastKick)
	if !providerErr && !backendAuthErr && !duringTurn {
		return "", time.Time{}, false
	}
	return m, when, true
}

// preferFullInferenceError returns the proxy's full message in place of a
// clipped pane-derived line. A pane summary such as "Inference backend
// rejected credentials (401): <clipped>" keeps its classification prefix —
// the dashboard keys its backend-auth banner title on it — and only the
// clipped detail after it is replaced.
func preferFullInferenceError(paneLine, full string) string {
	if full == "" {
		return paneLine
	}
	if strings.HasPrefix(paneLine, "Inference backend ") {
		if i := strings.Index(paneLine, "): "); i >= 0 {
			return paneLine[:i+len("): ")] + full
		}
	}
	return full
}

// SetInferenceBudgetProvider registers a function reporting the proxy's current
// PROVIDER spending-limit signal (kubestellar/hive#4294): a non-empty log-safe
// cause, when it latched, and how many rebuffs have been seen — only while the
// provider is refusing on a money limit.
//
// This is deliberately a separate provider from the auth one: an operator
// facing "the gateway rejects our key" and one facing "the gateway will not
// spend more money today" take different actions, and folding them into one
// signal would tell neither of them which they have. Wired to the proxy's
// InferenceBudgetExceeded; nil in tests and on spokes with no proxy, which the
// accessor tolerates.
func SetInferenceBudgetProvider(fn func() (errMsg string, since, lastRebuff time.Time, rebuffs int)) {
	inferenceBudgetMu.Lock()
	defer inferenceBudgetMu.Unlock()
	inferenceBudgetFn = fn
}

// InferenceBudgetExceeded returns the current provider spending-limit signal,
// or zero values when no provider is registered or the provider is serving.
//
// lastRebuff (the most recent rebuff, which moves forward; since does not) is
// carried through because the eval cycle suppresses kicks only while it is
// fresh — suppressing on the latch alone would withhold the very traffic that
// clears the latch. See pkg/proxy/inference_budget.go.
func InferenceBudgetExceeded() (errMsg string, since, lastRebuff time.Time, rebuffs int) {
	inferenceBudgetMu.RLock()
	fn := inferenceBudgetFn
	inferenceBudgetMu.RUnlock()
	if fn == nil {
		return "", time.Time{}, time.Time{}, 0
	}
	return fn()
}

// InferenceAuthError returns the current inference-backend auth-failure signal
// from the registered provider, or ("", zero) when none is registered or the
// backend is healthy. It is the single source both heartbeat fields read (the
// AdvisoryError fold and the dedicated inference-auth field) so they can never
// disagree about whether a hive is auth-failing.
func InferenceAuthError() (errMsg string, since time.Time) {
	fn := getInferenceAuthFn()
	if fn == nil {
		return "", time.Time{}
	}
	return fn()
}

// AgentStatusPayload is a lightweight payload containing only agent metadata,
// broadcast on a fast cadence (every ~10s) independent of the full eval cycle.
type AgentStatusPayload struct {
	Timestamp        string                    `json:"timestamp"`
	Agents           []FrontendAgent           `json:"agents"`
	ConfiguredAgents []FrontendConfiguredAgent `json:"configuredAgents"`
	// ClankerAgents lists the hive agents currently being run by a Clanker,
	// keyed by connection so the hive's own agent of the same role is never
	// relabelled. Server-derived; the broadcast paths stamp it.
	ClankerAgents []FrontendClankerAgent `json:"clankerAgents,omitempty"`
	// ClankerTaskAgents lists the live task-driven Clanker sessions, the
	// connections that declared no role (see
	// ContributeWSHub.ClankerTaskAgents). Server-derived like ClankerAgents.
	ClankerTaskAgents []FrontendClankerAgent `json:"clankerTaskAgents,omitempty"`
	// UnregisteredClankerRoles lists granted Clanker roles no live relay and
	// no fresh presence heartbeat covers (see Server.unregisteredClankerRoles).
	// Server-derived like ClankerAgents; display only.
	UnregisteredClankerRoles []FrontendUnregisteredClankerRole `json:"unregisteredClankerRoles,omitempty"`
	// ClankerRoleCadences is the governor's cadence decision per Clanker-run
	// role (see Server.clankerRoleCadences). Server-derived like
	// ClankerAgents.
	ClankerRoleCadences []roleCadenceInfo `json:"clankerRoleCadences,omitempty"`
	// Doctors lists the Clanker-run hive doctors currently connected. It is
	// server-derived from admitted connections (see ContributeWSHub.ClankerDoctors)
	// and is deliberately NOT filled by BuildAgentOnlyStatus, which has no hub:
	// the broadcast paths stamp it. Each entry names the USER running the
	// Clanker, not a synthetic agent name.
	Doctors []FrontendDoctor `json:"doctors,omitempty"`
	GovMode string           `json:"govMode"`
	// HiddenAgents is diagnostic-only (#6581): runtime entries the manager
	// reports that were left out of Agents, and why. See HiddenAgentInfo.
	HiddenAgents []HiddenAgentInfo `json:"hiddenAgents,omitempty"`
}

// BuildAgentOnlyStatus builds a lightweight agent-only status from in-memory
// data. No GitHub API calls, no metrics collection — just agent state.
func BuildAgentOnlyStatus(
	govState governor.State,
	agentStatuses map[string]*crux.Process,
	cfg *config.Config,
) *AgentStatusPayload {
	agents, hidden := buildAgentsWithHidden(agentStatuses, cfg, govState)
	applyRunMeter(defaultRunMeter, agents, agentStatuses, nil, time.Now())
	return &AgentStatusPayload{
		Timestamp:        time.Now().UTC().Format(time.RFC3339),
		Agents:           agents,
		ConfiguredAgents: buildConfiguredAgents(cfg),
		GovMode:          strings.ToLower(string(govState.Mode)),
		HiddenAgents:     hidden,
	}
}

type statusOptions struct {
	supersededPR         func(repo string, number int) (github.ReviewQueueSuperseded, bool)
	hub                  *ContributeWSHub
	mergeVerdicts        map[string]github.MergeVerdict
	mergeLaneTakesAuthor func(repo, author string) bool
	// trustedBotReviewAdvisory: see ownershipEnv.trustedBotReviewAdvisory.
	trustedBotReviewAdvisory func(repo, author string) bool
}

// StatusOption adjusts BuildFrontendStatus.
type StatusOption func(*statusOptions)

// WithContributeHub lets the your-turn decision see the hub's unexpired task
// leases.
func WithContributeHub(hub *ContributeWSHub) StatusOption {
	return func(o *statusOptions) { o.hub = hub }
}

// WithMergeVerdicts attaches the merge classifier's per-PR verdicts before the
// your-turn decision runs, so it reads the same verdict the PR pill paints.
func WithMergeVerdicts(verdicts map[string]github.MergeVerdict) StatusOption {
	return func(o *statusOptions) { o.mergeVerdicts = verdicts }
}

// WithMergeLaneTakesAuthor lets the your-turn decision ask whether a Hive merge
// lane admits a PR's author (automerge.Engine.MergeLaneTakesAuthor).
func WithMergeLaneTakesAuthor(takes func(repo, author string) bool) StatusOption {
	return func(o *statusOptions) { o.mergeLaneTakesAuthor = takes }
}

// WithTrustedBotReviewAdvisory lets the your-turn decision ask whether the
// merge sweeps treat the review verdict as advisory for a PR's author
// (automerge.Engine.TrustedBotReviewAdvisory).
func WithTrustedBotReviewAdvisory(advisory func(repo, author string) bool) StatusOption {
	return func(o *statusOptions) { o.trustedBotReviewAdvisory = advisory }
}

// stageStore is the store BuildFrontendStatus stamps suppressed stages from:
// the hub's server's (Server.stageStoreOrShared), not the hub's own injected
// store, so the build and the publish (UpdateStatusIfFresh) stamp from one
// store. Without a hub it is the process-wide stagelabels.Shared().
func (o statusOptions) stageStore() *stagelabels.Store {
	var s *Server
	if o.hub != nil {
		s = o.hub.server
	}
	return s.stageStoreOrShared()
}

// ownershipEnvAdjust hands the options the your-turn decision reads to its
// environment.
func (o statusOptions) ownershipEnvAdjust(env *ownershipEnv) {
	env.mergeLaneTakesAuthor = o.mergeLaneTakesAuthor
	env.trustedBotReviewAdvisory = o.trustedBotReviewAdvisory
	env.supersededPR = o.supersededPR
	// A needs-human labelled fork PR the hive's supersede can now carry is
	// the hive's, not a person's (forkTakeoverInReachFor). Only with a
	// server: without one the hive's adoption policy is unknown, so the
	// takeover is never assumed and the PR stays a person's.
	var server *Server
	if o.hub != nil {
		server = o.hub.server
	}
	if server != nil {
		env.forkTakeoverInReach = forkTakeoverInReachFor(o.stageStore(), env.reviewSwarm.org, env.sentinelLabel, server)
	}
	if server != nil {
		env.stuckDelegatedDecision = func(repo string, number int) (string, bool) {
			return checkStuckDelegatedDecision(server, repo, number)
		}
	}
}

func BuildFrontendStatus(
	govState governor.State,
	actionable *github.ActionableResult,
	agentStatuses map[string]*crux.Process,
	cfg *config.Config,
	tokenCollector *tokens.Collector,
	gov *governor.Governor,
	beadStores map[string]*beads.Store,
	ghClient *github.Client,
	ctx context.Context,
	metricsCollector *MetricsCollector,
	opts ...StatusOption,
) *StatusPayload {
	var options statusOptions
	for _, opt := range opts {
		opt(&options)
	}
	agentMetrics := map[string]any{}
	if metricsCollector != nil {
		agentMetrics = metricsCollector.Get()
	}

	issueToMerge := buildIssueToMerge(metricsCollector)
	ghRateLimits := buildGHRateLimits(ghClient, ctx, cfg)

	agents, hiddenAgents := buildAgentsWithHidden(agentStatuses, cfg, govState)
	fleetRun := applyRunMeter(defaultRunMeter, agents, agentStatuses, tokenCollector, time.Now())
	health := buildHealth(ghClient, ctx)
	mergeAgentAuthHealth(health, agents)

	hiveIDLocked, hiveIDLockReason := hiveIDLockedByHub(cfg)

	var forge forgeOpenCounter
	if metricsCollector != nil {
		if fc := metricsCollector.ForgeCounts(); fc != nil {
			forge = fc
		}
	}
	repos := buildReposWithForge(cfg, actionable, govState, forge)
	generatedAt := time.Now().UTC()
	attachRepoMergeVerdicts(repos, options.mergeVerdicts)
	// Before the your-turn decision: it reads the stage the write-back gate
	// kept off GitHub (frontendPullRequest), as the card and bands do.
	attachSuppressedStages(repos, options.stageStore())
	// The agents busy on an item, from the same agent rows the Overview card
	// and the Activity monitor read, so the three agree on who is working it.
	ownershipWorkers := func(env *ownershipEnv) { env.workers = stageTrackerWorkersFromStatus(&StatusPayload{Agents: agents}) }
	applyOwnershipDecisions(cfg, repos, agentStatuses, strings.ToLower(string(govState.Mode)), generatedAt, options.hub, options.ownershipEnvAdjust, ownershipWorkers)
	yourTurn := computeCriticalPath(repos)
	payload := &StatusPayload{
		YourTurn:              yourTurn,
		Timestamp:             generatedAt.Format(time.RFC3339),
		TimeZone:              dashboardTimeZoneName(),
		HiveID:                cfg.HiveID,
		HiveIDEditable:        !hiveIDLocked,
		HiveIDLockReason:      hiveIDLockReason,
		Features:              buildFeatures(cfg),
		Agents:                agents,
		HiddenAgents:          hiddenAgents,
		ConfiguredAgents:      buildConfiguredAgents(cfg),
		Governor:              buildGovernorWithLaneDepths(govState, cfg, buildLaneQueueDepths(cfg, actionable), apiBudgetFromRateLimits(ghRateLimits)),
		Tokens:                buildTokens(tokenCollector),
		Repos:                 repos,
		ReferenceRepos:        buildReferenceRepos(cfg),
		OverviewKPIIncomplete: overviewKPIIncomplete(cfg, actionable) || overviewStaleSince(repos) != "",
		StaleSince:            earliestRFC3339(staleSinceRFC3339(actionable), overviewStaleSince(repos)),
		RestartRefresh:        restartRefreshInfo(actionable, repos),
		Beads:                 BuildBeadsFromConfig(beadStores, cfg),
		Planning:              BuildPlanning(beadStores, architectPausedFromStatuses(agentStatuses), detectACMMLevel(cfg)),
		Health:                health,
		Budget:                buildBudget(gov, tokenCollector),
		CadenceMatrix:         buildCadenceMatrix(cfg, agentStatuses, strings.ToLower(string(govState.Mode))),
		GHRateLimits:          ghRateLimits,
		APIBudget:             apiBudgetFromRateLimits(ghRateLimits),
		AgentMetrics:          agentMetrics,
		OverviewCoverage:      buildOverviewCoverage(agentMetrics, cfg),
		Hold:                  buildHold(actionable),
		FleetRun:              fleetRun,
		IssueToMerge:          issueToMerge,
		IssuesDisabledRepos:   metricsCollector.GetIssuesDisabledRepos(),
		ACMMLevel:             detectACMMLevel(cfg),
		AdmissionLabels:       cfg.Project.IssueFilter.ReporterTrustRequiredLabelsForNotice(),
		ACMMLevelConfigured:   cfg.ACMMLevel != nil,
		ACMMPackAgents:        buildACMMPackAgents(cfg),
		SystemResources:       collectSystemResources(),
		Platform:              buildPlatform(cfg),
		Security:              buildSecurity(cfg),
		ReleaseLineLag:        buildReleaseLineLag(),
		RequestWatcher:        buildRequestWatcher(ghClient),
		Providers:             buildProviderStatus(agents, cfg),
	}
	payload.ListedAt = statusListedAt(actionable)
	return payload
}

// buildProviderStatus is the ADR-0024 per-provider auth/availability roll-up
// for /api/status — the same crux.RollUpProviderStatus the hub heartbeat
// carries, keyed by each agent's effective backend. nil when disabled.
func buildProviderStatus(agents []FrontendAgent, cfg *config.Config) []crux.ProviderStatus {
	if cfg == nil || !cfg.Providers.StatusEnabled() {
		return nil
	}
	evidence := make([]crux.ProviderAgentEvidence, 0, len(agents))
	for _, a := range agents {
		ac, ok := cfg.Agents[a.Name]
		if !ok && a.ReplicaBase != "" {
			ac, ok = cfg.Agents[a.ReplicaBase]
		}
		e := crux.ProviderAgentEvidence{
			Agent:       a.Name,
			Provider:    a.GovBackend,
			Enabled:     ok && ac.Enabled,
			NeedsLogin:  a.NeedsLogin,
			AuthStatus:  a.BackendAuthStatus,
			Refreshable: a.BackendAuthRefreshable,
		}
		if t, err := time.Parse(time.RFC3339, a.BackendAuthSince); err == nil {
			e.AuthSince = t
		}
		evidence = append(evidence, e)
	}
	return crux.RollUpProviderStatus(evidence)
}

// staleSinceRFC3339 renders the snapshot's stale-since marker; the
// generation time stands in for an older snapshot that has no marker.
func staleSinceRFC3339(actionable *github.ActionableResult) string {
	if !actionable.Stale() {
		return ""
	}
	since := actionable.StaleSince
	if since.IsZero() {
		since = actionable.GeneratedAt
	}
	if since.IsZero() {
		return ""
	}
	return since.UTC().Format(time.RFC3339)
}

func overviewKPIIncomplete(cfg *config.Config, actionable *github.ActionableResult) bool {
	if cfg == nil || len(cfg.Project.Repos) == 0 {
		return false
	}
	if actionable == nil {
		return true
	}
	// A repo served from its last-good enumeration after a transient GitHub
	// refusal has counts, but they are not this snapshot's observation; KPI
	// history must not record them as a fresh point.
	if actionable.Stale() {
		return true
	}
	for _, repoName := range cfg.Project.Repos {
		if _, paused := cfg.RepoPauseFor(repoName); paused {
			continue
		}
		if actionable.TotalByRepo == nil {
			return true
		}
		if _, ok := actionable.TotalByRepo[repoName]; !ok {
			return true
		}
	}
	return false
}

// buildOverviewCoverage builds the Overview tile's coverage payload from the
// quality agent's metrics. A measured reading carries the percentage; a
// degraded one (the badge's "unknown"/"stale" message, or an unreadable
// badge, #28644) keeps the tile with that status instead of letting it
// silently vanish, so a reader can tell a lost measurement from a feature
// that was never configured. nil — no tile at all — only when no badge is
// configured.
func buildOverviewCoverage(agentMetrics map[string]any, cfg *config.Config) *FrontendOverviewCoverage {
	quality, _ := agentMetrics[qualityAgentName].(map[string]any)
	if quality == nil {
		return nil
	}
	target, ok := overviewMetricInt(quality["coverageTarget"])
	if !ok || target <= 0 {
		target = coverageTarget
	}
	source, _ := quality["coverageSource"].(string)
	if strings.TrimSpace(source) == "" {
		source = qualityCoverageSource
	}
	coverage, hasCoverage := overviewMetricInt(quality["coverage"])
	if !hasCoverage {
		status, _ := quality[coverageStatusKey].(string)
		status = strings.TrimSpace(status)
		if status == "" {
			return nil
		}
		return &FrontendOverviewCoverage{
			Target: target,
			Source: source,
			Repo:   overviewCoverageRepo(cfg),
			Status: status,
		}
	}
	return &FrontendOverviewCoverage{
		Coverage: coverage,
		Target:   target,
		Source:   source,
		Repo:     overviewCoverageRepo(cfg),
	}
}

func overviewMetricInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		if math.Trunc(n) == n {
			return int(n), true
		}
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return int(i), true
		}
	}
	return 0, false
}

func overviewCoverageRepo(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	repo := strings.TrimSpace(cfg.Project.PrimaryRepo)
	if repo == "" && len(cfg.Project.Repos) > 0 {
		repo = strings.TrimSpace(cfg.Project.Repos[0])
	}
	if repo == "" {
		return ""
	}
	if strings.Contains(repo, "/") || strings.TrimSpace(cfg.Project.Org) == "" {
		return repo
	}
	return strings.TrimSpace(cfg.Project.Org) + "/" + repo
}

func buildFeatures(cfg *config.Config) FrontendFeatures {
	if cfg == nil {
		return FrontendFeatures{}
	}
	// The deprecated dashboard.strategy_lab alias is normally folded into
	// ExperimentLab by applyDefaults; honour it here too for configs built
	// without going through the loader.
	enabled := cfg.Dashboard.ExperimentLab || cfg.Dashboard.StrategyLab
	return FrontendFeatures{
		ExperimentLab:           enabled,
		StrategyLab:             enabled,
		SubscriptionGaugeHeader: cfg.Dashboard.SubscriptionGaugeHeader,
		// HubView copy, not a bare field read: the hub block is rewritten by
		// request handlers and reloads (#27732).
		ContributeEvalEnabled: cfg.HubView().ContributeEvalEnabled,
	}
}

func mergeAgentAuthHealth(health map[string]any, agents []FrontendAgent) {
	if health == nil {
		return
	}
	for _, a := range agents {
		if a.StructuredStatus == "BLOCKED" &&
			strings.Contains(strings.ToLower(a.StatusEvidence), "blocked: inference (auth)") {
			health["agent_auth"] = 0
			return
		}
	}
	health["agent_auth"] = 1
}

// agentDisabledInConfig reports whether an agent is switched OFF in config —
// `enabled: false` — as opposed to merely not running right now.
//
// The distinction matters because a disabled agent is never started, so it has
// no tmux session and no captured pane, yet it still appears in the runtime
// roster: ApplyPack adds every agent in the ACMM level's pack to the manager
// and gates only the Start on Enabled (api_packs.go). That is deliberate — the
// runtime card is how an operator turns the agent back on — but it means every
// consumer reading "not running" has to ask WHY before calling it a fault.
//
// The live config wins; proc.Config is the manager's copy and only refreshes
// on UpdateConfig/reconcile. Callers must check "running" FIRST: an agent
// disabled while it is still up keeps running until the next reconcile, and it
// genuinely does have a session until then.
func agentDisabledInConfig(cfg *config.Config, name string, proc *crux.Process) bool {
	if cfg != nil {
		if liveCfg, ok := cfg.Agents[name]; ok {
			return !liveCfg.Enabled
		}
	}
	if proc != nil {
		return !proc.Config.Enabled
	}
	return false
}

// activeOutsidePack reports whether a runtime entry outside the current ACMM
// pack still represents an agent the operator expects to see. Pack membership
// is a default roster, not an exclusivity boundary: custom agents and agents
// explicitly enabled in YAML may legitimately run beside it. The running state
// wins during config/reconcile races; otherwise enabled and unpaused is the
// active configuration. Pack-paused or disabled entries remain suppressible as
// the inactive higher-level "ghost" agents the dashboard filter targets.
//
// An agent whose pause/run state the operator owns is never such a ghost: an
// agent created by hand is operator-owned from birth (handleAgentCreate) and is
// never in any pack's roster, so without this a hand-created agent vanished
// from every dashboard view the moment it was paused, while its name stayed
// taken in the config (#18730). The pack sweep never touches such an agent, so
// the only one who can bring it back is the operator, through its card.
func activeOutsidePack(cfg *config.Config, name string, proc *crux.Process) bool {
	if operatorOwnsPauseState(cfg, name) {
		return true
	}
	if proc == nil {
		return false
	}
	if proc.State == crux.StateRunning {
		return true
	}
	return !agentDisabledInConfig(cfg, name, proc) &&
		!proc.Paused && proc.State != crux.StatePaused
}

// operatorOwnsPauseState reports whether the live config records the
// operator as the owner of name's pause/run state (#5706).
func operatorOwnsPauseState(cfg *config.Config, name string) bool {
	if cfg == nil {
		return false
	}
	ac, ok := cfg.Agents[name]
	return ok && ac.PauseIsOperatorOwned()
}

func buildConfiguredAgents(cfg *config.Config) []FrontendConfiguredAgent {
	if cfg == nil {
		return []FrontendConfiguredAgent{}
	}
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		left, right := cfg.Agents[names[i]], cfg.Agents[names[j]]
		if left.GetSortOrder() != right.GetSortOrder() {
			return left.GetSortOrder() < right.GetSortOrder()
		}
		return names[i] < names[j]
	})

	acmmLevel := 0
	if cfg.ACMMLevel != nil {
		acmmLevel = *cfg.ACMMLevel
	}

	agents := make([]FrontendConfiguredAgent, 0, len(names))
	for _, name := range names {
		if !crux.AgentAvailableAtACMMLevel(name, acmmLevel) {
			continue
		}
		agentCfg := cfg.Agents[name]
		// Same resolution buildAgents uses: explicit per-agent Mode wins,
		// otherwise the ACMM level default for this agent.
		mode := crux.DefaultAgentMode(name, acmmLevel)
		if modeStr := agentCfg.Mode; modeStr != "" {
			if parsed, ok := crux.ParseAgentMode(modeStr); ok {
				mode = parsed
			}
		}
		agents = append(agents, FrontendConfiguredAgent{
			Name: name, DisplayName: agentCfg.DisplayName,
			Description: agentCfg.Description, SortOrder: agentCfg.GetSortOrder(),
			Emoji: agentCfg.Emoji, Color: agentCfg.Color, Enabled: agentCfg.Enabled,
			ModelOwner: agentCfg.ModelOwner, BackendOwner: agentCfg.BackendOwner,
			Mode: mode.String(), ModeEmoji: mode.Emoji(),
		})
	}
	return agents
}

// buildSecurity summarizes operator-facing security posture from effective
// config. It is additive and secret-free, so older dashboards can ignore it.
func buildSecurity(cfg *config.Config) *FrontendSecurity {
	sec := &FrontendSecurity{}
	if cfg == nil {
		return sec
	}
	sec.IntentEnforced = cfg.Intent.Enforce
	sec.IoscanEnabled = cfg.Ioscan.IsEnabled()
	sec.IoscanFailMode = "open"
	if cfg.Ioscan.FailClosedAtLevel(cfg.ACMMLevelOrZero()) {
		sec.IoscanFailMode = "closed"
	}
	sec.IoscanCanaries = cfg.Ioscan.CanariesEnabled()
	sec.ReviewRequireApproval = cfg.Review.RequireApproval
	sec.ReviewFanOut = cfg.Review.FanOut
	sec.RetroEnabled = cfg.Retro.Enabled
	sec.OTelEnabled = cfg.EffectiveOTel().Enabled
	sec.SandboxEnabled = cfg.AgentSandbox.Enabled
	sec.TotalAgents = len(cfg.Agents)
	for name, a := range cfg.Agents {
		if a.SandboxEnabled(cfg.AgentSandbox) {
			sec.SandboxedAgents++
		}
		if dashboardAgentReviewCapable(name, a, cfg.Review.ReviewerAgents) {
			sec.ReviewCapableAgents++
		}
	}
	return sec
}

func dashboardAgentReviewCapable(name string, a config.AgentConfig, allowed []string) bool {
	if !a.Enabled || a.Paused || a.OnDemand {
		return false
	}
	return review.ReviewCapable(review.CapabilityFromConfig(name, a), review.ReviewerAgentSet(allowed))
}

// buildPlatform surfaces the v4 spoke capabilities (forge, mint, skills) from
// config. It is nil-safe and never panics: a nil config yields a zero-value
// block (github forge, mint off, skills unavailable), matching the additive
// contract that a github-only, mint-off hive sees no behavior change. No secret
// or key material is ever exposed — the mint block reports only enabled/issuer/
// keyPresent.
func buildPlatform(cfg *config.Config) *FrontendPlatform {
	p := &FrontendPlatform{
		Forge:  FrontendForge{Kind: config.ForgeGitHub, Repos: []string{}},
		Skills: buildSkills(),
	}
	if cfg == nil {
		return p
	}

	// --- Forge ---
	p.Forge.Kind = cfg.Project.ForgeKind()
	p.Forge.PrimaryRepo = cfg.Project.PrimaryRepo
	repos := cfg.Project.Repos
	if repos == nil {
		repos = []string{}
	}
	p.Forge.Repos = repos
	p.Forge.RepoCount = len(repos)
	// InstanceURL is reported only for a non-default self-managed instance;
	// the public SaaS defaults (github.com / gitlab.com) stay empty so the UI
	// shows a URL only when it is meaningful.
	switch p.Forge.Kind {
	case config.ForgeGitLab:
		if url := cfg.GitLab.InstanceURL(); url != "" && url != config.DefaultGitLabURL {
			p.Forge.InstanceURL = url
		}
	case config.ForgeGitea:
		// Gitea has no public default, so any configured URL is meaningful.
		p.Forge.InstanceURL = cfg.Gitea.InstanceURL()
	case config.ForgeForgejo:
		p.Forge.InstanceURL = cfg.Forgejo.InstanceURL()
	}

	// --- Mint --- (never expose key material — enabled/issuer/keyPresent only)
	p.Mint = FrontendMint{
		Enabled: cfg.Mint.Enabled,
		Issuer:  cfg.Mint.Issuer,
	}
	if cfg.Mint.KeyPath != "" {
		if _, err := os.Stat(cfg.Mint.KeyPath); err == nil {
			p.Mint.KeyPresent = true
		}
	}

	return p
}

// buildSkills probes the conventional skills directory and reports the registry
// state. This is best-effort and honest-empty: when the directory does not exist
// it reports available=false / loaded=0 ("not configured") rather than
// fabricating a count. When the dir is present, ListFiles describes every "*.md"
// without failing on one bad file, so Loaded and Skipped come from one read and
// the Settings badge can say how many files the loader will refuse.
func buildSkills() FrontendSkills {
	dir := skillsConventionalDir
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return FrontendSkills{Available: false, Loaded: 0}
	}
	entries, lErr := skillreg.ListFiles(dir)
	if lErr != nil {
		return FrontendSkills{Available: false, Loaded: 0, Dir: dir}
	}
	loaded, skipped := 0, 0
	for _, e := range entries {
		if e.Loaded {
			loaded++
		} else {
			skipped++
		}
	}
	return FrontendSkills{Available: true, Loaded: loaded, Skipped: skipped, Dir: dir}
}

// restartsLast24h counts the agent's restarts inside the rolling 24h window
// and returns the most recent restart reason seen in that window (falling back
// to LastRestartReason). Same window the manager's RestartTelemetry reports to
// the hub heartbeat — buildAgents works from process snapshots, so it counts
// the cloned RestartEvents directly (#6237).
func restartsLast24h(proc *crux.Process, now time.Time) (int, string) {
	cutoff := now.Add(-24 * time.Hour)
	count := 0
	reason := ""
	for _, ev := range proc.RestartEvents {
		if ev.At.IsZero() || ev.At.Before(cutoff) {
			continue
		}
		count++
		if strings.TrimSpace(ev.Reason) != "" {
			reason = strings.TrimSpace(ev.Reason)
		}
	}
	if reason == "" {
		reason = strings.TrimSpace(proc.LastRestartReason)
	}
	return count, reason
}

// firstRestartSince is the earliest restart event at or after cutoff — the
// "since" of a crash-loop BLOCKED verdict (#14409). Zero when none.
func firstRestartSince(proc *crux.Process, cutoff time.Time) time.Time {
	var first time.Time
	for _, ev := range proc.RestartEvents {
		if ev.At.IsZero() || ev.At.Before(cutoff) {
			continue
		}
		if first.IsZero() || ev.At.Before(first) {
			first = ev.At
		}
	}
	return first
}

// blockedReasonFromEvidence derives FrontendAgent.BlockedReason: the
// StatusEvidence prose minus its "blocked:" prefix, only while the structured
// status is BLOCKED. Empty evidence yields "reason not recorded" so a consumer
// never has to special-case a BLOCKED agent with no WHY.
func blockedReasonFromEvidence(structuredStatus, evidence string) string {
	if structuredStatus != "BLOCKED" {
		return ""
	}
	reason := strings.TrimSpace(evidence)
	if lower := strings.ToLower(reason); strings.HasPrefix(lower, "blocked:") {
		reason = strings.TrimSpace(reason[len("blocked:"):])
	}
	if reason == "" {
		return "reason not recorded"
	}
	return reason
}

// HiddenAgentInfo names an entry that IS present in the agent manager's
// runtime status map but was left out of the Agents cards, and the stable
// reason category why. It exists so an operator staring at an empty (or
// short) Agents section on the dashboard can tell, from /api/status alone
// and without shell access, whether the hive even attempted to surface that
// agent — closing the observability gap #6581 reopened after #6503: the
// dashboard is currently silent about every card it declines to render.
type HiddenAgentInfo struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Hidden-agent reason categories. Kept as constants (not ad hoc strings at
// each call site) so a reason can be compared/asserted on on exactly, the same
// way StartFailureClass is a stable class rather than its rendered sentence.
const (
	hiddenReasonBelowACMMGate = "below-acmm-gate"
	hiddenReasonPackInactive  = "pack-inactive"
	hiddenReasonDisabled      = "disabled-in-config"
)

func buildAgents(statuses map[string]*crux.Process, cfg *config.Config, govState governor.State) []FrontendAgent {
	agents, _ := buildAgentsWithHidden(statuses, cfg, govState)
	return agents
}

// buildAgentsWithHidden is buildAgents plus the list of runtime entries it
// declined to surface as cards, and why. Split out from buildAgents so every
// existing caller (and every existing test) keeps its original single-value
// signature; only BuildFrontendStatus/BuildAgentOnlyStatus need the second
// value to publish it on the status payload.
func buildAgentsWithHidden(statuses map[string]*crux.Process, cfg *config.Config, govState governor.State) ([]FrontendAgent, []HiddenAgentInfo) {
	currentMode := strings.ToLower(string(govState.Mode))

	// The watchdog's authority is hive-wide, but it rides each agent's payload
	// because it is only meaningful next to that agent's conditions: it is what
	// tells a reader whether a condition implied an action actually taken.
	watchdogMode := ""
	if cfg != nil {
		if s, _ := watchdog.SettingsFrom(cfg.Governor.Watchdog); s.Enabled() {
			watchdogMode = string(s.Mode)
		}
	}

	packAllowed := acmmPackAllowedSet(cfg)
	onDemandSet := config.OnDemandAgentsFromPacks()
	acmmLevel := 0
	if cfg.ACMMLevel != nil {
		acmmLevel = *cfg.ACMMLevel
	}

	var hidden []HiddenAgentInfo
	names := make([]string, 0, len(statuses))
	// seen marks every name that already went through the runtime-status gate
	// above — whether it was surfaced as a card or explicitly hidden — so the
	// config-only pass below only ever considers agents with NO runtime entry
	// at all. Marking it inside the runtime loop (rather than only when a name
	// is added to `names`) is load-bearing: without it, an agent the runtime
	// gate just decided to hide (e.g. paused-outside-pack, still present in
	// `statuses`) could be re-evaluated by the config pass using a different,
	// looser signal (agentCfg.Paused instead of the runtime proc state) and
	// resurrected as a normal card — while simultaneously still listed in
	// `hidden`. That would undo the ACMM/pack gate the runtime loop just
	// applied instead of only filling the gap left by agents missing entirely.
	seen := make(map[string]bool, len(statuses))
	for name, proc := range statuses {
		seen[name] = true
		// The operability-agent gate is a hard availability boundary, unlike
		// membership in a pack's default roster. Keep it authoritative even if
		// a stale manager snapshot still contains one of those processes.
		if !crux.AgentAvailableAtACMMLevel(name, acmmLevel) {
			hidden = append(hidden, HiddenAgentInfo{Name: name, Reason: hiddenReasonBelowACMMGate})
			slog.Debug("agent card omitted: below ACMM operability gate", "agent", name, "acmm_level", acmmLevel)
			continue
		}
		if packAllowed != nil && !packAllowed[name] && !activeOutsidePack(cfg, name, proc) {
			hidden = append(hidden, HiddenAgentInfo{Name: name, Reason: hiddenReasonPackInactive})
			slog.Debug("agent card omitted: outside ACMM pack and not active", "agent", name, "acmm_level", acmmLevel)
			continue
		}
		names = append(names, name)
	}
	if cfg != nil {
		for name, agentCfg := range cfg.Agents {
			if seen[name] {
				continue
			}
			// Every drop below has to record a reason. The runtime loop above
			// reports why it omitted a card, but this config-only pass used to
			// `continue` silently, so an agent that exists in the config and
			// never got a runtime entry vanished from the UI AND from
			// hiddenAgents — leaving the diagnostic added for #6581 reporting
			// an empty list on precisely the configuration that has no cards
			// (#6652). "No cards and nothing hidden" is indistinguishable from
			// "the builder never saw your config", which is what made the
			// original report impossible to act on.
			if !crux.AgentAvailableAtACMMLevel(name, acmmLevel) {
				hidden = append(hidden, HiddenAgentInfo{Name: name, Reason: hiddenReasonBelowACMMGate})
				slog.Debug("agent card omitted: config-only agent below ACMM operability gate", "agent", name, "acmm_level", acmmLevel)
				seen[name] = true
				continue
			}
			if packAllowed != nil && !packAllowed[name] && !activeOutsidePack(cfg, name, nil) && !agentCfg.Enabled {
				hidden = append(hidden, HiddenAgentInfo{Name: name, Reason: hiddenReasonPackInactive})
				slog.Debug("agent card omitted: config-only disabled agent outside ACMM pack", "agent", name, "acmm_level", acmmLevel)
				seen[name] = true
				continue
			}
			if packAllowed != nil && !packAllowed[name] && agentCfg.Paused && !agentCfg.PauseIsOperatorOwned() {
				hidden = append(hidden, HiddenAgentInfo{Name: name, Reason: hiddenReasonPackInactive})
				slog.Debug("agent card omitted: config-only agent outside ACMM pack and paused", "agent", name, "acmm_level", acmmLevel)
				seen[name] = true
				continue
			}
			names = append(names, name)
			seen[name] = true
		}
	}
	sort.Slice(names, func(i, j int) bool {
		orderI := 100
		orderJ := 100
		if agentI, ok := cfg.Agents[names[i]]; ok {
			orderI = agentI.GetSortOrder()
		}
		if agentJ, ok := cfg.Agents[names[j]]; ok {
			orderJ = agentJ.GetSortOrder()
		}
		if orderI != orderJ {
			return orderI < orderJ
		}
		return names[i] < names[j]
	})

	agents := make([]FrontendAgent, 0, len(statuses))
	for _, name := range names {
		proc := statuses[name]
		if proc == nil {
			if cfg == nil {
				continue
			}
			agentCfg, ok := cfg.Agents[name]
			if !ok {
				continue
			}
			agents = append(agents, buildMissingRuntimeAgent(name, agentCfg, cfg, currentMode, onDemandSet))
			continue
		}
		cli := proc.Config.Backend
		if proc.BackendOverride != "" {
			cli = proc.BackendOverride
		}
		model := proc.Config.Model
		if proc.ModelOverride != "" {
			model = proc.ModelOverride
		}

		// busy: "working" used to mean nothing more than "the process is
		// running" — an agent parked at its idle prompt after a fruitless kick
		// read exactly like one mid-task (#7421). A kicked turn the manager has
		// seen END is idle, whatever the process state says; liveness is not
		// evidence of work. An agent never kicked is idle too (#18458).
		busy := "idle"
		if proc.TurnInFlight() {
			busy = "working"
		}
		// awaitingCI (#9673 item 3): the manager's CI-poll guard already
		// detects "the agent's recent tool calls are all CI polls" (it uses
		// the same signal to decide whether to send the stop-polling nudge).
		// A "working" agent stuck there reads exactly like one making
		// progress, so the dashboard needs its own flag to render "Waiting on
		// CI" instead — only meaningful while busy is "working".
		awaitingCI := busy == "working" && proc.AwaitingCI

		lastKick := ""
		lastKickAt := ""
		if proc.LastKick != nil {
			lastKick = formatHumanTime(*proc.LastKick)
			lastKickAt = proc.LastKick.UTC().Format(time.RFC3339)
		}

		cadenceValue := lookupCadenceValueForMode(name, currentMode, cfg)
		if cadenceValue == "" {
			cadenceValue = lookupCadenceValue(name, cfg)
		}
		cadence := cadenceDisplay(cadenceValue)
		modeCadence := cfg.CadenceValueForMode(name, currentMode)
		offByCadence := cfg.OffByCadence(name, currentMode, proc.Config.OnDemand || onDemandSet[name])
		continuousNow := proc.Config.ContinuousInMode(currentMode, modeCadence) ||
			(!offByCadence && govState.Boost.Selects(name, proc.Config, time.Now()))
		nextKick := ""
		nextKickAt := ""
		if next, ok := computeNextKickTimeFromCadence(proc.LastKick, cadenceValue); ok {
			nextKick = formatHumanTime(next)
			nextKickAt = next.UTC().Format(time.RFC3339)
		}
		nextKickIn := computeNextKickETA(proc.LastKick, cadenceValue)
		continuousState := govState.Continuous[name]
		if continuousNow && !continuousState.NextKick.IsZero() {
			nextKick = formatHumanTime(continuousState.NextKick)
			nextKickAt = continuousState.NextKick.UTC().Format(time.RFC3339)
			if d := time.Until(continuousState.NextKick); d > 0 {
				nextKickIn = formatETA(d)
			} else {
				nextKickIn = "due now"
			}
		}

		// offByCadence: the agent's cadence for the CURRENT governor mode is a
		// non-kicking value ("pause"/"off"), so the governor will never kick it
		// even though the process itself may be perfectly healthy. This is how
		// a hive stuck in SURGE (where surge:{scanner:pause,...}) leaves every
		// agent alive-but-off. The dashboard surfaces this as a hollow-green
		// dot so operators do not mistake a governor-paused agent for a running
		// one. On-demand agents are excluded — they are intentionally not on a
		// cadence and carry their own on-demand styling.
		//
		// Derived from the shared cadence resolver so it agrees exactly with the
		// heartbeat's ExpectedActive (config.ExpectedActive): both read the same
		// per-mode cadence and the same IsPaused semantics. offByCadence is the
		// stricter "has a pause/off ENTRY" form (an ABSENT cadence is not off),
		// which is why it checks the resolved cadence directly rather than
		// negating ExpectedActive. config.OffByCadence is also the watchdog's
		// not-producing gate (#11910), so the card and the banner agree.

		// noCadence: NO governor mode names this agent in its cadence map and it
		// has never been kicked, so nothing will ever schedule it — the silent
		// idle class named by governor.NoCadenceAgents (#5577). offByCadence is
		// the OPPOSITE situation (an explicit pause/off entry, i.e. an operator
		// choice), which is why the two are separate flags and both can be false.
		//
		// Predicate deliberately identical to the governor's, down to the
		// never-kicked clause, so the fleet banner and the agent card cannot
		// name different agents (#5594). The cadence lookup itself is the shared
		// config.HasAnyCadenceIn the governor calls.
		agentEnabled := !agentDisabledInConfig(cfg, name, proc)
		noCadence := agentEnabled &&
			!proc.Config.OnDemand && !onDemandSet[name] &&
			proc.Config.UsesGovernorKick() &&
			!cfg.HasAnyCadence(name) &&
			proc.LastKick == nil

		// unscheduledInMode: SOME mode names this agent but the current one
		// does not, and neither does idle (the fallback every mode inherits),
		// so the governor will not kick it until the mode changes — the
		// surge-only reviewer of #7474, which every other flag calls healthy.
		// Same predicate as governor.ModeUnscheduledAgents, via the shared
		// config.ModeSchedules, so the fleet banner and this card agree.
		unscheduledInMode, cadenceModes := agentUnscheduledInMode(cfg, name, currentMode, agentEnabled,
			proc.Config.OnDemand || onDemandSet[name], proc.Config.UsesGovernorKick())

		pinnedCli := proc.PinnedCLI != "" || proc.Config.CLIPinned
		pinnedModel := proc.PinnedModel != ""

		const summaryLines = 20
		var liveSummary string
		if pane := proc.PaneLines(summaryLines); len(pane) > 0 {
			liveSummary = redactTokens(paneclass.SanitizePaneText(strings.Join(pane, "\n"), summaryLines))
		}
		var detailSummary string
		const maxDetailLines = 50
		if buf := proc.OutputBuffer; buf != nil && buf.Count() > 0 {
			detailSummary = redactTokens(paneclass.SanitizePaneText(strings.Join(buf.Last(buf.Count()), "\n"), maxDetailLines))
		} else if pane := proc.FilteredPaneLines(0); len(pane) > 0 {
			detailSummary = redactTokens(paneclass.SanitizePaneText(strings.Join(pane, "\n"), maxDetailLines))
		}

		agentID := proc.ID
		if agentID == "" {
			agentID = name
		}

		agentCfg := proc.Config
		// Provenance for the getting-started gate: prefer the live effective
		// config so an owner's pick is visible before the agent restarts, and
		// fall back to the launch-time snapshot the process carries.
		modelOwner, backendOwner := agentCfg.ModelOwner, agentCfg.BackendOwner
		if current, ok := cfg.Agents[name]; ok {
			modelOwner, backendOwner = current.ModelOwner, current.BackendOwner
		}
		var sandboxRun *FrontendSandboxRun
		if agentCfg.SandboxEnabled(cfg.AgentSandbox) {
			sr := sandboxRunHealth(proc, cadenceValue, agentCfg.OnDemand || onDemandSet[name], time.Now())
			sandboxRun = &sr
			// A sandboxed agent has no pane; after a pod roll its output ring
			// is empty too, so the persisted run summary is the activity.
			if detailSummary == "" && sr.Summary != "" {
				detailSummary = sr.Summary
			}
		}
		continuousModes := cfg.ContinuousModes(name)
		continuousBlocked := continuousState.Blocked
		if !continuousNow && len(continuousModes) > 0 {
			continuousBlocked = "not_in_mode"
		}
		a := FrontendAgent{
			Name:            name,
			ID:              agentID,
			DisplayName:     agentCfg.DisplayName,
			Description:     agentCfg.Description,
			Role:            agentCfg.Role,
			SortOrder:       agentCfg.GetSortOrder(),
			Emoji:           agentCfg.Emoji,
			Color:           agentCfg.Color,
			BeadRole:        agentCfg.GetBeadRole(),
			Effect:          string(agentQueueEffect(cfg, name)),
			Managed:         agentCfg.Managed,
			Enabled:         agentEnabled,
			ReplicaBase:     agentCfg.ReplicaOf,
			ReplicaIndex:    agentCfg.ReplicaIndex,
			ReplicaCount:    agentCfg.ReplicaCount,
			OnDemand:        agentCfg.OnDemand,
			Sandboxed:       agentCfg.SandboxEnabled(cfg.AgentSandbox),
			SandboxRun:      sandboxRun,
			SandboxRuntime:  effectiveSandboxRuntime(agentCfg, cfg),
			SandboxWarnings: config.SandboxPreflightWarningsFor(effectiveSandboxRuntime(agentCfg, cfg)),
			Session:         name,
			State:           string(proc.State),
			Starting:        proc.Starting && proc.State != crux.StateRunning,
			Busy:            busy,
			AwaitingCI:      awaitingCI,
			CodeWork:        proc.CodeWork,
			Paused:          proc.Paused,
			PausedAt:        formatOptionalTime(proc.PausedAt),
			PausedReason:    redactTokens(proc.PausedReason),
			PausedTrigger:   proc.PausedTrigger,
			PausedBy:        proc.PausedBy,
			OperatorStopped: proc.OperatorStopped,
			OffByCadence:    offByCadence,
			NoCadence:       noCadence,
			CLI:             cli,
			Model:           model,
			ModelOwner:      modelOwner,
			BackendOwner:    backendOwner,
			ReasoningEffort: agentCfg.ReasoningEffort,
			Cadence:         cadence,
			PinnedCli:       pinnedCli,
			PinnedModel:     pinnedModel,
			PinnedBoth:      pinnedCli && pinnedModel,
			Pinned:          pinnedCli || pinnedModel,
			LastKick:        lastKick,
			LastKickAt:      lastKickAt,
			StyleSource:     string(housestyle.SourceFromKick(proc.LastKickMessage)),
			NextKick:        nextKick,
			NextKickAt:      nextKickAt,
			NextKickIn:      nextKickIn,
			Continuous:      continuousNow,
			FrontendAgentContinuous: FrontendAgentContinuous{
				ContinuousBlocked: continuousBlocked,
				ContinuousModes:   continuousModes,
				ContinuousKicks:   continuousState.Kicks,
				ContinuousTokens:  continuousState.TokensConsumed,
				PresumedTurnEnds:  continuousState.PresumedTurnEnds,
				LastKickEnd:       formatOptionalTime(continuousState.LastKickEnd),
				IdleSince:         formatOptionalTime(continuousIdleSince(continuousNow, busy, continuousState.LastKickEnd, continuousState.NextKick)),
			},
			KicksUndeliverable:     proc.KicksUndeliverable,
			BusySince:              formatOptionalTime(proc.BusySince),
			LastTranscriptActivity: formatOptionalTime(proc.LastTranscriptActivity),
			Condition:              proc.BusyCondition,
			ConditionMessage:       proc.BusyConditionMessage,
			Restarts:               proc.RestartCount,
			GovBackend:             cli,
			GovModel:               model,
			GovCostWeight:          0,
			LiveSummary:            liveSummary,
			DetailSummary:          detailSummary,
			SubAgentModels:         proc.SubAgentModels,
			StatsConfig:            resolveStatsSources(loadStatsConfig(name), cfg),
			LastError:              redactTokens(proc.LastError),
			LoginURL:               proc.LoginURL,
			StallNudges:            proc.StallNudges,
			StallRecoveries:        proc.StallRecoveries,
			SessionRssMb:           proc.SessionRSSMB,
			SessionAge:             formatSessionAge(proc.StartedAt, time.Now()),
			SessionRecycles:        proc.SessionRecycles,
			ActionNudges:           proc.ActionNudges,
			// #4697: transient-API-error retry nudges, surfaced beside the
			// other two nudge counters.
			TransientNudges: proc.TransientNudges,
			// #9673: CI-poll stop nudges, surfaced beside the other nudge
			// counters so a fleet operator can spot an agent that keeps
			// polling CI after the harness told it to stop.
			CIPollNudges: proc.CIPollNudges,
			Conditions:   proc.WatchdogConditions,
			WatchdogMode: watchdogMode,

			UnscheduledInMode: unscheduledInMode,
			CadenceModes:      cadenceModes,
		}
		applyAgentLastAction(&a, proc, busy)
		// #14550: the repeat-failure note and check state; nothing while
		// the check is off.
		a.RepeatFailureCheck = string(proc.RepeatFailure.Check)
		a.RepeatFailureCheckMessage = proc.RepeatFailure.Check.Message()
		a.RepeatFailureNote = redactTokens(proc.RepeatFailure.Note)
		if a.CodeWork != nil {
			if proc.LastKick == nil || !proc.LastKick.Equal(a.CodeWork.KickAt) {
				a.CodeWork = nil
			} else {
				observation := *a.CodeWork
				a.CodeWork = &observation
			}
		}
		// #7421: how the last kicked turn ended, so the card can say "asked
		// the operator what to do" or "stood down" instead of implying work.
		if proc.KickOutcome.Settled(proc.LastKick) {
			a.KickOutcome = proc.KickOutcome.Kind
			a.KickOutcomeReason = proc.KickOutcome.Reason
			a.KickOutcomeAt = formatOptionalTime(proc.KickOutcome.At)
			if proc.KickOutcome.Kind == crux.KickOutcomeStandDown {
				a.StructuredStatus = "BLOCKED"
				a.BlockedSince = a.KickOutcomeAt
				a.StatusEvidence = "blocked: policy stand-down"
				if r := strings.TrimSpace(proc.KickOutcome.Reason); r != "" {
					a.StatusEvidence += ": " + r
				}
			}
		}
		// #11761: the proxy's full inference error beats the pane line Claude
		// Code clips beside its retry countdown.
		inferenceLastErr, inferenceLastErrAt, hasInferenceLastErr := agentInferenceLastError(proc, time.Now())
		if hasInferenceLastErr {
			a.InferenceLastError = inferenceLastErr
			a.InferenceLastErrorAt = formatOptionalTime(inferenceLastErrAt)
		}
		if status := proc.BackendAuth.Status; status != "" && status != crux.BackendAuthOK {
			a.BackendAuthStatus = status
			a.BackendAuthSince = formatOptionalTime(proc.BackendAuth.Since)
			a.BackendAuthLastError = proc.BackendAuth.LastError
			if hasInferenceLastErr {
				a.BackendAuthLastError = preferFullInferenceError(a.BackendAuthLastError, inferenceLastErr)
			}
		}
		// #18111: the pane-poll quota flag covers every backend (Copilot's
		// "exceeded your monthly quota" never reaches BackendAuthStatus).
		a.QuotaExhausted = proc.QuotaExhausted
		if refreshableFn := getAgentRefreshableFn(); refreshableFn != nil {
			if refreshable, known := refreshableFn(name); known {
				a.BackendAuthRefreshable = &refreshable
			}
		}
		if proc.ProviderErrorClass != "" && time.Now().Before(proc.ProviderErrorBackoffUntil) {
			a.StructuredStatus = "BLOCKED"
			a.BlockedSince = formatOptionalTime(proc.BackendAuth.Since)
			if a.BlockedSince == "" && hasInferenceLastErr {
				a.BlockedSince = formatOptionalTime(inferenceLastErrAt)
			}
			a.StatusEvidence = "blocked: inference (" + proc.ProviderErrorClass + ")"
			line := strings.TrimSpace(proc.ProviderErrorLine)
			if hasInferenceLastErr {
				line = preferFullInferenceError(line, inferenceLastErr)
			}
			if line != "" {
				a.StatusEvidence += ": " + line
			}
			if continuousNow && !continuousState.BackoffUntil.IsZero() && time.Now().Before(continuousState.BackoffUntil) {
				a.ContinuousBackoff = continuousState.Backoff.Round(time.Second).String()
				a.ContinuousBackoffUntil = continuousState.BackoffUntil.UTC().Format(time.RFC3339)
				if a.Condition == "" {
					a.Condition = "ContinuousBackoff"
					a.ConditionMessage = "continuous re-kick backed off after failed delivery"
					if continuousState.LastError != "" {
						a.ConditionMessage += ": " + continuousState.LastError
					}
				}
			}
			if a.Condition == "" {
				a.Condition = "ProviderError"
				a.ConditionMessage = a.StatusEvidence
			}
		}
		if proc.BusyCondition != "" && a.StructuredStatus == "" {
			a.StructuredStatus = "NEEDS_CONTEXT"
			a.StatusEvidence = proc.BusyConditionMessage
		}
		// #6237: an agent whose CLI dies on every launch reported exactly the
		// same state=running / busy=working as one doing real work — on a live
		// spoke that hid a total seven-agent outage (restart_count 918) for
		// hours. The watchdog kept restarting it correctly; nothing escalated
		// the permanently-failing loop into a visible fault. Escalate a restart
		// storm through the same StructuredStatus channel as the other launch
		// faults, using the SAME rolling-24h threshold the hub's fleet verdict
		// applies (spoke.AgentRestartProblemThreshold, overridable via
		// HIVE_HUB_AGENT_RESTART_PROBLEM_THRESHOLD) so the local card and the
		// fleet view can never disagree about the same agent. Written before
		// the StartBlocked block on purpose: a spoke that has STOPPED
		// relaunching carries the more specific reason, so it wins.
		if n, reason := restartsLast24h(proc, time.Now()); n >= spoke.AgentRestartProblemThreshold() {
			a.StructuredStatus = "BLOCKED"
			a.BlockedSince = formatOptionalTime(firstRestartSince(proc, time.Now().Add(-24*time.Hour)))
			a.StatusEvidence = fmt.Sprintf("blocked: crash-looping (%d restarts in 24h)", n)
			if reason != "" {
				a.StatusEvidence += ": " + reason
			}
		}
		// #5958: the card said "restart needed" for an agent that had failed to
		// start the same way three times running, so the one control it offered
		// was the one that could not help. Show the reason and the recurrence
		// instead. Written after the inference block on purpose — an agent that
		// cannot START is a more basic fault than one whose provider is erroring,
		// and it is the one the operator has to act on first.
		if proc.StartBlocked {
			a.StructuredStatus = "BLOCKED"
			a.BlockedSince = formatOptionalTime(proc.StartFailureLastAt)
			a.StatusEvidence = "blocked: " + strings.TrimSpace(proc.StartFailureReason)
			if proc.StartFailureCount > 0 {
				a.StatusEvidence += fmt.Sprintf(" (%d consecutive failed starts)", proc.StartFailureCount)
			}
		}
		a.BlockedReason = blockedReasonFromEvidence(a.StructuredStatus, a.StatusEvidence)

		acmmLevel := 0
		if cfg.ACMMLevel != nil {
			acmmLevel = *cfg.ACMMLevel
		}
		mode := crux.DefaultAgentMode(name, acmmLevel)
		if modeStr := agentCfg.Mode; modeStr != "" {
			if parsed, ok := crux.ParseAgentMode(modeStr); ok {
				mode = parsed
			}
		}
		defaultMode := crux.DefaultAgentMode(name, acmmLevel)
		a.Mode = mode.String()
		a.ModeEmoji = mode.Emoji()
		a.DefaultMode = defaultMode.String()
		a.IsCustomMode = mode != defaultMode
		// #9576: proc.NeedsLogin is a pane TEXT match ("Please run /login …")
		// and fires on ANY backend whose CLI prints that imperative,
		// including an inference backend (litellm/vllm/watsonx) reporting its
		// OWN upstream 401 (e.g. a dead gateway DB connection) with the same
		// generic banner Claude Code always prints on an API 401. An
		// inference backend has no interactive login at all — there is no
		// URL that will ever appear on its pane — so painting the 🔑 badge
		// and "Copy login URL" control there promises a login flow that does
		// not exist and cannot be fixed by clicking Copy. Gate on the same
		// method check the auth probe already applies
		// (BackendRequiresInteractiveAuth) so the badge and control only
		// ever appear for a backend where a login URL is a real possibility.
		a.NeedsLogin = proc.NeedsLogin && crux.BackendRequiresInteractiveAuth(cli)
		a.CredentialBridgeBroken = proc.CredentialBridgeBroken
		// Per-agent probe FIRST: it resolves this agent's own per-UID HOME and
		// answers "does this backend even have an interactive login?" before
		// looking at any file. The backend-level probe (shared legacy path
		// only) is the fallback for deployments where the per-agent provider
		// was not registered.
		if agentFn := getAgentAuthFn(); agentFn != nil {
			avail, known := agentFn(name)
			a.AuthAvailable = avail
			a.AuthKnown = known
		} else if authFn := getBackendAuthFn(); authFn != nil {
			avail, known := authFn(cli)
			a.AuthAvailable = avail
			a.AuthKnown = known
		}
		a.NeedsRestart = proc.HasLaunched && proc.LaunchedMode != mode
		a.OnDemand = agentCfg.OnDemand || onDemandSet[name]
		if pvFn := getProxyViolationsFn(); pvFn != nil {
			a.ProxyViolations = pvFn()[name]
		}

		agents = append(agents, a)
	}
	// Drain mode (hivecommons/hive#26131): mark the producers the hold is
	// what pauses, so the roster tells them apart from a manual pause.
	drainNow := time.Now().UTC()
	for i := range agents {
		stampProducerDrain(&agents[i], cfg, currentMode, drainNow)
	}
	return agents, hidden
}

// agentQueueEffect is the queue effect an /api/status agent entry reports:
// the configured category (the agent's own queue_effect, its base agent's, or
// the built-in default for its name or role; see config.AgentQueueEffect),
// else the auto-balancer's classification of the name, so one value feeds the
// badges, Drain mode and the balancer (hivecommons/hive#22459, #22460).
func agentQueueEffect(cfg *config.Config, name string) autobalance.Effect {
	if e := cfg.AgentQueueEffect(name); e != "" {
		return autobalance.Effect(e)
	}
	return autobalance.EffectOf(name)
}

func buildMissingRuntimeAgent(name string, agentCfg config.AgentConfig, cfg *config.Config, currentMode string, onDemandSet map[string]bool) FrontendAgent {
	agentID := agentCfg.ID
	if agentID == "" {
		agentID = name
	}
	cli := agentCfg.Backend
	model := agentCfg.Model
	cadenceValue := lookupCadenceValueForMode(name, currentMode, cfg)
	if cadenceValue == "" {
		cadenceValue = lookupCadenceValue(name, cfg)
	}
	onDemand := agentCfg.OnDemand || onDemandSet[name]
	noCadence := agentCfg.Enabled && !onDemand && agentCfg.UsesGovernorKick() && !cfg.HasAnyCadence(name)
	unscheduledInMode, cadenceModes := agentUnscheduledInMode(cfg, name, currentMode, agentCfg.Enabled, onDemand, agentCfg.UsesGovernorKick())

	acmmLevel := 0
	if cfg.ACMMLevel != nil {
		acmmLevel = *cfg.ACMMLevel
	}
	mode := crux.DefaultAgentMode(name, acmmLevel)
	if modeStr := agentCfg.Mode; modeStr != "" {
		if parsed, ok := crux.ParseAgentMode(modeStr); ok {
			mode = parsed
		}
	}
	defaultMode := crux.DefaultAgentMode(name, acmmLevel)

	backendKind := "backend"
	if config.IsInferenceBackend(cli) {
		backendKind = "inference backend"
	} else if gw := cfg.Governor.ResolveGateway(cli); gw != nil && cli != "" {
		backendKind = "configured gateway backend"
		if model == "" {
			model = gw.DefaultModel
		}
	}
	evidence := ""
	if agentCfg.Enabled {
		evidence = fmt.Sprintf("configured and enabled, but no runtime agent process was registered for %s %q", backendKind, cli)
		if err := cfg.Governor.ValidateBackend(cli); err != nil {
			evidence = err.Error()
		}
	}

	return FrontendAgent{
		Name:            name,
		ID:              agentID,
		DisplayName:     agentCfg.DisplayName,
		Description:     agentCfg.Description,
		Role:            agentCfg.Role,
		SortOrder:       agentCfg.GetSortOrder(),
		Emoji:           agentCfg.Emoji,
		Color:           agentCfg.Color,
		BeadRole:        agentCfg.GetBeadRole(),
		Effect:          string(agentQueueEffect(cfg, name)),
		Managed:         agentCfg.Managed,
		ReplicaBase:     agentCfg.ReplicaOf,
		ReplicaIndex:    agentCfg.ReplicaIndex,
		ReplicaCount:    agentCfg.ReplicaCount,
		OnDemand:        onDemand,
		Sandboxed:       agentCfg.SandboxEnabled(cfg.AgentSandbox),
		SandboxRuntime:  effectiveSandboxRuntime(agentCfg, cfg),
		Session:         name,
		State:           string(crux.StateStopped),
		Busy:            "idle",
		Paused:          agentCfg.Paused,
		OffByCadence:    false,
		NoCadence:       noCadence,
		CLI:             cli,
		Model:           model,
		ModelOwner:      agentCfg.ModelOwner,
		BackendOwner:    agentCfg.BackendOwner,
		ReasoningEffort: agentCfg.ReasoningEffort,
		Cadence:         cadenceDisplay(cadenceValue),
		Continuous:      agentCfg.ContinuousInMode(currentMode, cadenceValue),
		FrontendAgentContinuous: FrontendAgentContinuous{
			ContinuousBlocked: func() string {
				if agentCfg.ContinuousInMode(currentMode, cadenceValue) || len(cfg.ContinuousModes(name)) == 0 {
					return ""
				}
				return "not_in_mode"
			}(),
			ContinuousModes: cfg.ContinuousModes(name),
		},
		GovBackend:   cli,
		GovModel:     model,
		StatsConfig:  resolveStatsSources(loadStatsConfig(name), cfg),
		Mode:         mode.String(),
		ModeEmoji:    mode.Emoji(),
		DefaultMode:  defaultMode.String(),
		IsCustomMode: mode != defaultMode,
		StructuredStatus: func() string {
			if evidence == "" {
				return ""
			}
			return "BLOCKED"
		}(),
		StatusEvidence: evidence,
		BlockedReason:  blockedReasonFromEvidence("BLOCKED", evidence),
		LastError:      evidence,
		Enabled:        agentCfg.Enabled,

		UnscheduledInMode: unscheduledInMode,
		CadenceModes:      cadenceModes,
	}
}

// agentStatsDataDir is where per-agent files (stats.json, restrictions.conf)
// live. A variable so tests can point the readers and writers at a temp dir.
var agentStatsDataDir = "/data/agents"

func agentStatsPath(name string) string {
	return fmt.Sprintf("%s/%s/stats.json", agentStatsDataDir, name)
}

// ciMaintainerStatsAgent is the one agent whose stat strip is the primary
// repo's CI/coverage/release health. That strip is a description of the
// repository's workflows, not of the agent, so it only means something on the
// agent that owns them.
const ciMaintainerStatsAgent = "ci-maintainer"

// statKeys returns the ordered key list of a stats config.
func statKeys(stats []any) []string {
	keys := make([]string, 0, len(stats))
	for _, raw := range stats {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		k, _ := m["key"].(string)
		keys = append(keys, k)
	}
	return keys
}

// isClonedCIMaintainerStrip reports whether a stats config stored for `name`
// is ci-maintainer's CI/coverage strip verbatim — the same keys in the same
// order — on an agent that is not ci-maintainer.
//
// Why this exists: the image used to seed /data/agents/reviewer/stats.json
// with a byte-copy of ci-maintainer's set (a retired seed, copied by
// `cp -rn` on every boot until the file existed). Any spoke that later
// created an agent named "reviewer" — an ADVISORY, on-demand agent that owns
// no repository — inherited the strip and rendered "COVERAGE 0% current,
// goal: 91%" plus thirteen workflow dots for pipelines it does not have
// (#7411). The seed is gone, but the copies it already made persist on
// existing spokes; this predicate lets the readers recognise and drop them.
func isClonedCIMaintainerStrip(name string, stats []any) bool {
	if name == ciMaintainerStatsAgent {
		return false
	}
	want := statKeys(defaultStatsConfig(ciMaintainerStatsAgent))
	got := statKeys(stats)
	if len(got) != len(want) || len(got) == 0 {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// clonedStatsPruned guards the once-per-agent log line for a pruned clone.
var clonedStatsPruned sync.Map

// readAgentStatsFile reads /data/agents/{name}/stats.json, accepting either the
// {"stats":[...]} wrapper the API writes or a bare array (the seed shape).
// Returns ok=false when the file is missing, unparseable, or empty — callers
// then fall back to config/defaults.
//
// A file that is ci-maintainer's strip cloned onto another agent is treated as
// absent AND removed, so the fabricated coverage/CI numbers stop rendering on
// the next status build instead of persisting until an operator finds the
// Stats tab (#7411, fix 4). Removal is logged once per agent.
func readAgentStatsFile(name string) ([]any, bool) {
	statsFile := agentStatsPath(name)
	data, err := os.ReadFile(statsFile)
	if err != nil {
		return nil, false
	}
	var stats []any
	var wrapper struct {
		Stats []any `json:"stats"`
	}
	if json.Unmarshal(data, &wrapper) == nil && len(wrapper.Stats) > 0 {
		stats = wrapper.Stats
	} else if json.Unmarshal(data, &stats) != nil || len(stats) == 0 {
		return nil, false
	}
	if isClonedCIMaintainerStrip(name, stats) {
		if err := os.Remove(statsFile); err != nil && !os.IsNotExist(err) {
			slog.Warn("could not remove cloned ci-maintainer stats", "agent", name, "path", statsFile, "error", err)
		} else if _, seen := clonedStatsPruned.LoadOrStore(name, true); !seen {
			slog.Warn("removed stats.json that cloned ci-maintainer's CI/coverage strip onto another agent (#7411)", "agent", name, "path", statsFile)
		}
		return nil, false
	}
	return stats, true
}

// loadStatsConfig reads the per-agent stats configuration from /data/agents/{name}/stats.json.
// Falls back to built-in defaults when the file is missing or empty.
func loadStatsConfig(name string) []any {
	if stats, ok := readAgentStatsFile(name); ok {
		return stats
	}
	return defaultStatsConfig(name)
}

// statsResolverSources are the stat `source` values that are fulfilled by the
// variable-resolution engine (pkg/resolve) rather than by a client-side data
// blob. "resolver" reads the stat's `field` as a ${VAR} reference / variable
// name; env/static/script/http name a resolver type directly and read `field`
// as the variable name. Everything else (agentMetrics, health, tokens, status)
// stays a dashboard-native, client-resolved source and is passed through
// untouched — this keeps existing stats byte-for-byte the same.
var statsResolverSources = map[string]bool{
	"resolver": true, "env": true, "static": true, "script": true, "http": true,
}

// resolveStatsSources fills in a server-computed `value` for any stat whose
// source is resolver-backed, using the config's variable-resolution registry.
// A resolver-backed stat carries its variable name in `field`; the resolved
// string is attached as `value`, which the dashboard renders directly (its
// resolveStatValue prefers a pre-resolved value). Stats with a dashboard-native
// source are returned unchanged. Unresolvable resolver stats get no value and
// render blank, exactly like any other missing metric — never an error.
func resolveStatsSources(stats []any, cfg *config.Config) []any {
	if cfg == nil || len(stats) == 0 {
		return stats
	}
	var reg *resolve.Registry
	for _, raw := range stats {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		src, _ := m["source"].(string)
		if !statsResolverSources[src] {
			continue
		}
		field, _ := m["field"].(string)
		if field == "" {
			continue
		}
		if reg == nil {
			reg = cfg.ResolveRegistry(nil)
		}
		// Resolve ${field} in template scope, exposing no runtime built-ins —
		// a stat value comes from operator-defined variables, not kick built-ins.
		val := reg.Expand(context.Background(), "${"+field+"}", resolve.ScopeTemplate, nil)
		// Leave value unset if it did not resolve (still the literal ${field}).
		if val != "${"+field+"}" {
			m["value"] = val
		}
	}
	return stats
}

// LoadStatsConfigWithCfg reads stats from disk, then falls back to config StatsDisplay field.
func LoadStatsConfigWithCfg(name string, cfg *config.Config) []any {
	if stats, ok := readAgentStatsFile(name); ok {
		return stats
	}
	if agentCfg, ok := cfg.Agents[name]; ok && len(agentCfg.StatsDisplay) > 0 {
		result := make([]any, 0, len(agentCfg.StatsDisplay))
		for _, s := range agentCfg.StatsDisplay {
			entry := map[string]any{
				"key": s.Key, "label": s.Label,
				"source": s.Source, "field": s.Field, "style": s.Style,
			}
			if s.Icon != "" {
				entry["icon"] = s.Icon
			}
			if s.TrendField != "" {
				entry["trendField"] = s.TrendField
			}
			if s.Target > 0 {
				entry["target"] = s.Target
			}
			if s.Desc != "" {
				entry["desc"] = s.Desc
			}
			result = append(result, entry)
		}
		return result
	}
	return defaultStatsConfig(name)
}

func defaultStatsConfig(name string) []any {
	defaults := map[string][]any{
		"scanner": {
			map[string]any{"key": "actionable", "label": "Actionable", "source": "status", "field": "actionableCount", "style": "spark", "trendField": "actionable"},
			map[string]any{"key": "openPrs", "label": "Open PRs", "source": "status", "field": "openPrCount", "style": "spark", "trendField": "openPrs"},
			map[string]any{"key": "mergeable", "label": "Mergeable", "source": "status", "field": "mergeableCount", "style": "spark", "trendField": "mergeable"},
		},
		"ci-maintainer": {
			map[string]any{"key": "coverage", "label": "Coverage", "source": "agentMetrics", "field": "coverage", "style": "pct-bar", "target": 91},
		},
		// The quality agent drives coverage at ACMM Level 3 (#11150). The key
		// is "testCoverage", not "coverage", so a saved quality strip never
		// matches ci-maintainer's and is never pruned as a clone (#7411).
		qualityAgentName: {
			map[string]any{"key": "testCoverage", "label": "Test coverage", "source": "agentMetrics", "field": "coverage", "style": "pct-bar", "target": coverageTarget,
				"desc": "Primary repo test coverage from the " + qualityCoverageSource + "; — when no badge is configured or it is unreadable. ~90% is the ACMM Level 3 → 4 signal."},
		},
		"outreach": {
			map[string]any{"key": "stars", "label": "Stars", "source": "agentMetrics", "field": "stars", "style": "spark", "trendField": "stars"},
			map[string]any{"key": "forks", "label": "Forks", "source": "agentMetrics", "field": "forks", "style": "number"},
			map[string]any{"key": "contributors", "label": "Contributors", "source": "agentMetrics", "field": "contributors", "style": "number"},
			map[string]any{"key": "adopters", "label": "Adopters", "source": "agentMetrics", "field": "adopters", "style": "number"},
			map[string]any{"key": "acmm", "label": "ACMM", "source": "agentMetrics", "field": "acmm", "style": "number"},
			map[string]any{"key": "outreachOpen", "label": "Open PRs", "source": "agentMetrics", "field": "outreachOpen", "style": "spark", "trendField": "outreachOpen"},
			map[string]any{"key": "outreachMerged", "label": "Merged PRs", "source": "agentMetrics", "field": "outreachMerged", "style": "spark", "trendField": "outreachMerged"},
		},
		"architect": {
			map[string]any{"key": "prs", "label": "PRs", "source": "agentMetrics", "field": "prs", "style": "number"},
			map[string]any{"key": "closed", "label": "Closed", "source": "agentMetrics", "field": "closed", "style": "number"},
		},
	}
	if d, ok := defaults[name]; ok {
		return d
	}
	return []any{}
}

// CollectAgentStats resolves current stat values for all agents, keyed by agent name then stat key.
func CollectRepoSnapshots(payload *StatusPayload) map[string]governor.RepoSnapshot {
	if payload == nil || len(payload.Repos) == 0 {
		return nil
	}
	result := make(map[string]governor.RepoSnapshot, len(payload.Repos))
	for _, r := range payload.Repos {
		result[r.Name] = governor.RepoSnapshot{
			Issues: r.Issues,
			PRs:    r.PRs,
			Mode:   governor.Mode(strings.ToUpper(r.Mode)),
		}
	}
	return result
}

// openPRIsMergeable reports whether one entry of FrontendRepo.OpenPrs carries
// the tri-state verdict github.MergeableYes.
//
// OpenPrs is []any: buildRepos fills it with github.PullRequest values, and a
// payload that has been through JSON (tests, replayed snapshots) carries
// map[string]any with the verdict serialised as the string "yes"/"no"/"".
// Both shapes are read here. The verdict has been a string since #2365, so a
// bool comparison never matched and the "Mergeable" sparkline sat at zero
// (#7471); "" (unknown) and "no" both count as not mergeable.
func openPRIsMergeable(pr any) bool {
	switch p := pr.(type) {
	case FrontendPR:
		return p.Mergeable == github.MergeableYes
	case *FrontendPR:
		return p != nil && p.Mergeable == github.MergeableYes
	case github.PullRequest:
		return p.Mergeable == github.MergeableYes
	case *github.PullRequest:
		return p != nil && p.Mergeable == github.MergeableYes
	case map[string]any:
		s, _ := p["mergeable"].(string)
		return s == string(github.MergeableYes)
	}
	return false
}

// FrontendPR is one entry of FrontendRepo.OpenPrs: the enumerated PR as the
// forge returned it, plus the governor's merge-eligibility verdict for it
// (hivecommons/hive#7478). The embedding keeps every PullRequest field on the
// wire under its own name; merge_verdict rides beside them and is absent
// until AttachMergeVerdicts has run for this snapshot, so a consumer can tell
// "not classified" from any verdict.
type FrontendPR struct {
	github.PullRequest
	MergeVerdict *github.MergeVerdict `json:"merge_verdict,omitempty"`
	// SuppressedStage is the stage label the hive holds this PR at but the
	// write-back gate kept off GitHub, with the gate's reason
	// (attachSuppressedStages); "" when the labels carry the stage.
	SuppressedStage       string `json:"suppressed_stage,omitempty"`
	SuppressedStageReason string `json:"suppressed_stage_reason,omitempty"`
}

// AttachMergeVerdicts stamps the governor's per-PR merge verdicts onto the
// snapshot's open PRs, keyed the way writeMergeEligible recorded them
// (github.MergeVerdictKey). The classifier runs earlier in the same eval
// tick than the snapshot is built, so every PR in the snapshot has a
// verdict; one that does not (a PR enumerated by a path the classifier did
// not see) is left without, and the pill then falls back to GitHub's
// mergeable verdict, painted amber — never green — because "the sweep would
// merge this" is exactly what such a PR has not been shown to satisfy.
func AttachMergeVerdicts(payload *StatusPayload, verdicts map[string]github.MergeVerdict) {
	if payload == nil {
		return
	}
	attachRepoMergeVerdicts(payload.Repos, verdicts)
}

func attachRepoMergeVerdicts(repos []FrontendRepo, verdicts map[string]github.MergeVerdict) {
	if len(verdicts) == 0 {
		return
	}
	for ri := range repos {
		for pi, entry := range repos[ri].OpenPrs {
			fp, ok := entry.(FrontendPR)
			if !ok {
				continue
			}
			if v, ok := verdicts[github.MergeVerdictKey(fp.PullRequest)]; ok {
				v := v
				fp.MergeVerdict = &v
				repos[ri].OpenPrs[pi] = fp
			}
		}
	}
}

// AttachReviewLinks stamps each snapshot PR with the hive's own most recent
// review on it, read from the durable review-links ledger
// (github.LoadReviewLinks). It mirrors AttachMergeVerdicts: the snapshot is
// already built, and this adds display-only evidence beside each PR.
//
// The point is to answer "has the hive looked at this one?" directly in the
// queue view. Without it, a maintainer scanning a repo card cannot tell a PR
// the hive reviewed from one it has never reached — and on a queue of
// hundreds, that is the difference between the hive's work being visible and
// being invisible.
//
// A PR with no entry is left untouched: absent means "no review recorded",
// which the frontend renders as no pill rather than as "not reviewed", since
// the ledger only goes back as far as its retention window.
//
// Held PRs get the same stamp: a hold parks a PR for a human, and "has the
// hive already reviewed this one?" is exactly what that human wants to know
// before they look (hivecommons/hive#7896).
func AttachReviewLinks(payload *StatusPayload, links map[string]github.ReviewLink) {
	if payload == nil || len(links) == 0 {
		return
	}
	for ri := range payload.Repos {
		attachReviewLinksTo(payload.Repos[ri].OpenPrs, payload.Repos[ri].Full, links)
		attachReviewLinksTo(payload.Repos[ri].HeldPrs, payload.Repos[ri].Full, links)
	}
}

func attachReviewLinksTo(prs []any, full string, links map[string]github.ReviewLink) {
	for pi, entry := range prs {
		fp, ok := entry.(FrontendPR)
		if !ok {
			continue
		}
		link, ok := lookupReviewLink(links, full, fp.Repo, fp.Number)
		if !ok || link.URL == "" {
			continue
		}
		fp.ReviewURL = link.URL
		fp.ReviewState = link.State
		fp.ReviewCount = link.Count
		if !link.At.IsZero() {
			at := link.At
			fp.ReviewedAt = &at
		}
		prs[pi] = fp
	}
}

// lookupReviewLink resolves a snapshot PR against the review-links ledger,
// tolerating the two spellings of a repository that meet here.
//
// The ledger is written by the review relay, which records the full
// "owner/repo" it submitted against. A snapshot PR's Repo, by contrast, is
// the BARE repository name ("common", not "projectbluefin/common"), because
// the repo card already carries the owner in FrontendRepo.Full. Keying the
// lookup on FrontendPR.Repo alone therefore asked for "common#1121" against a
// ledger holding "projectbluefin/common#1121" and missed every time, so no PR
// in the queue ever received a review pill even when the hive had reviewed it
// minutes earlier. The unit tests did not catch it because they built the
// payload with full names on the PRs, which production never does.
//
// The full name is tried first: it is what the relay records, and it is
// unambiguous when two configured repos share a bare name across owners.
func lookupReviewLink(links map[string]github.ReviewLink, full, repo string, number int) (github.ReviewLink, bool) {
	for _, name := range []string{full, repo} {
		if strings.TrimSpace(name) == "" {
			continue
		}
		if link, ok := links[github.ReviewLinkKey(name, number)]; ok {
			return link, true
		}
	}
	return github.ReviewLink{}, false
}

func CollectAgentStats(payload *StatusPayload) map[string]map[string]any {
	result := make(map[string]map[string]any)
	for _, a := range payload.Agents {
		statsConfig := a.StatsConfig
		if len(statsConfig) == 0 {
			continue
		}
		vals := make(map[string]any)
		for _, raw := range statsConfig {
			stat, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			key, _ := stat["key"].(string)
			if key == "" {
				continue
			}
			source, _ := stat["source"].(string)
			field, _ := stat["field"].(string)
			var v any
			switch source {
			case "status":
				switch field {
				case "actionableCount":
					total := 0
					for _, r := range payload.Repos {
						total += len(r.ActionableIssues)
					}
					v = total
				case "openPrCount":
					total := 0
					for _, r := range payload.Repos {
						total += len(r.OpenPrs)
					}
					v = total
				case "mergeableCount":
					total := 0
					for _, r := range payload.Repos {
						for _, pr := range r.OpenPrs {
							if openPRIsMergeable(pr) {
								total++
							}
						}
					}
					v = total
				}
			case "health":
				if payload.Health != nil {
					v = payload.Health[field]
				}
			case "agentMetrics":
				if am, ok := payload.AgentMetrics[a.Name]; ok {
					if m, ok := am.(map[string]any); ok {
						v = m[field]
					}
				}
			case "tokens":
				if bucket, ok := payload.Tokens.ByAgent[a.Name]; ok {
					switch field {
					case "input":
						v = bucket.Input
					case "output":
						v = bucket.Output
					case "cacheRead":
						v = bucket.CacheRead
					case "cacheCreate":
						v = bucket.CacheCreate
					case "sessions":
						v = bucket.Sessions
					case "messages":
						v = bucket.Messages
					}
				}
			}
			if v != nil {
				vals[key] = v
			}
		}
		if len(vals) > 0 {
			result[a.Name] = vals
		}
	}
	return result
}

func formatHumanTime(t time.Time) string {
	local := t.Local()
	return local.Format("1/2 3:04 PM MST")
}

func computeNextKickTimeFromCadence(lastKick *time.Time, cadence config.Cadence) (time.Time, bool) {
	if cadence == "" || cadence.IsPaused() {
		return time.Time{}, false
	}
	base := time.Now()
	if lastKick != nil && cadence.Mode() == config.CadenceModeInterval {
		base = *lastKick
	}
	return cadence.NextAfter(base)
}

func computeNextKickFromCadence(lastKick *time.Time, cadence config.Cadence) string {
	next, ok := computeNextKickTimeFromCadence(lastKick, cadence)
	if !ok {
		return ""
	}
	return formatHumanTime(next)
}

func parseCadenceDuration(cadence string) time.Duration {
	cadence = strings.TrimSpace(cadence)
	if cadence == "" || cadence == cadenceOff || cadence == cadencePause || cadence == cadenceOnDemand {
		return 0
	}
	d, err := time.ParseDuration(cadence)
	if err == nil {
		return d
	}
	// Handle shorthand like "15m", "1h", "2m" — already valid for ParseDuration
	// Handle "5min" style
	cadence = strings.Replace(cadence, "min", "m", 1)
	d, err = time.ParseDuration(cadence)
	if err == nil {
		return d
	}
	return 0
}

func formatCadenceDuration(seconds int64) string {
	const secondsPerHour = 3600
	const secondsPerMinute = 60
	if seconds%secondsPerHour == 0 {
		return fmt.Sprintf("%dh", seconds/secondsPerHour)
	}
	if seconds%secondsPerMinute == 0 {
		return fmt.Sprintf("%dm", seconds/secondsPerMinute)
	}
	return fmt.Sprintf("%ds", seconds)
}

func lookupCadenceValue(agentName string, cfg *config.Config) config.Cadence {
	return lookupCadenceValueForMode(agentName, "idle", cfg)
}

// agentUnscheduledInMode is the per-agent form of governor.ModeUnscheduledAgents
// (#7474): enabled, governor-kickable, not on-demand, named by SOME mode's
// cadence map but by nothing the governor resolves in currentMode (the mode's
// own entry or idle's). It returns the modes that do schedule the agent so
// the card can name them. A nil config reports nothing: "cannot tell" must
// not read as "unscheduled" on the operator's screen.
func agentUnscheduledInMode(cfg *config.Config, name, currentMode string, enabled, onDemand, usesGovernorKick bool) (bool, []string) {
	if cfg == nil || !enabled || onDemand || !usesGovernorKick {
		return false, nil
	}
	if !cfg.HasAnyCadence(name) || cfg.ModeSchedules(name, currentMode) {
		return false, nil
	}
	return true, cfg.CadenceModes(name)
}

func lookupCadenceValueForMode(agentName, modeName string, cfg *config.Config) config.Cadence {
	if mode, ok := cfg.Governor.Modes[modeName]; ok {
		if c, ok := mode.Cadences[agentName]; ok {
			return c
		}
		baseName := cfg.BaseAgentName(agentName)
		if baseName != agentName {
			if c, ok := mode.Cadences[baseName]; ok {
				return c
			}
		}
	}
	return ""
}

func cadenceDisplay(c config.Cadence) string {
	if c == "" {
		return ""
	}
	if c.Mode() == config.CadenceModeInterval {
		return c.Interval()
	}
	return c.ShortLabel(time.Now())
}

func buildGovernor(state governor.State, cfg *config.Config, apiBudget ...map[string]any) FrontendGovernor {
	return buildGovernorWithLaneDepths(state, cfg, nil, apiBudget...)
}

func buildGovernorWithLaneDepths(state governor.State, cfg *config.Config, laneDepths map[string]int, apiBudget ...map[string]any) FrontendGovernor {
	// The gauge must show the thresholds the governor ACTUALLY laddered on, or
	// it explains the current mode with numbers that did not produce it. This
	// used to be a private copy of the defaults plus its own explicit-wins
	// check; both now come from config.EffectiveThreshold, which is the same
	// call pkg/governor makes. Scaling by repo count (#3498) is what made the
	// duplication actively wrong rather than merely redundant.
	repos := cfg.Project.RepoCount()
	thresholds := FrontendThresholds{
		Quiet: cfg.Governor.EffectiveThreshold("quiet", repos),
		Busy:  cfg.Governor.EffectiveThreshold("busy", repos),
		Surge: cfg.Governor.EffectiveThreshold("surge", repos),
	}

	nextKick := ""
	nextKickAt := ""
	nextKickIn := ""
	if interval := governorStatusEvalInterval(cfg, apiBudget...); interval > 0 {
		base := time.Now()
		if !state.LastEval.IsZero() {
			base = state.LastEval
		}
		next := base.Add(interval)
		nextKick = formatHumanTime(next)
		nextKickAt = next.UTC().Format(time.RFC3339)
		nextKickIn = formatETA(time.Until(next))
	}

	return FrontendGovernor{
		Active:           true,
		Mode:             strings.ToLower(string(state.Mode)),
		Issues:           state.QueueIssues,
		PRs:              state.QueuePRs,
		Thresholds:       thresholds,
		NextKick:         nextKick,
		SuppressedLanes:  cloneStringSlice(state.SuppressedLanes),
		LaneQueueDepths:  cloneStatusIntMap(laneDepths),
		LanePauseReasons: cloneStringStringMap(state.LanePauseReasons),
		CoveredLanes:     frontendLaneCoverage(state.CoveredLanes),
		NextKickAt:       nextKickAt,
		NextKickIn:       nextKickIn,
		NextAgents:       append([]string(nil), state.PendingKicks...),
		// hivecommons/hive#28748: the hive's producer issue cap, stated so
		// the worker autoscaler can see it and stand back from
		// HIVE_PRODUCER_MAX_ISSUES while the hive owns the knob. 0 / nil
		// (the default) serialise away, which an older autoscaler reads as
		// "the hive states no number".
		ProducerMaxIssues:       cfg.Governor.ProducerMaxIssuesForGlobal(),
		ProducerMaxIssuesByRole: cloneStatusIntMap(cfg.Governor.ProducerMaxIssuesByRole),
	}
}

func buildLaneQueueDepths(cfg *config.Config, actionable *github.ActionableResult) map[string]int {
	if cfg == nil || actionable == nil {
		return nil
	}
	depths := make(map[string]int, len(cfg.Agents))
	// Reviewer lanes work on PULL REQUESTS, not issues: counting issue.Lane
	// left every reviewer depth at 0 while green PRs waited for review
	// (hivecommons/hive#<issue>). The review-pending stage is the queue the
	// planner and the merge gate both key on, so it is the honest depth.
	reviewBacklog := reviewPendingPRs(actionable)
	for lane := range cfg.Agents {
		if lane == "scanner" {
			depths[lane] = len(actionable.Issues.Items)
			continue
		}
		if reviewerLane(cfg, lane) {
			depths[lane] = reviewBacklog
			continue
		}
		count := 0
		for _, issue := range actionable.Issues.Items {
			if issue.Lane == lane || issue.Lane == "" {
				count++
			}
		}
		depths[lane] = count
	}
	return depths
}

// reviewerLane reports whether lane is one of the configured review agents
// (review.reviewer_agents), plus the historical "reviewer" name so a hive that
// leaves the list empty still reports its one reviewer lane.
func reviewerLane(cfg *config.Config, lane string) bool {
	if lane == "reviewer" {
		return true
	}
	for _, r := range cfg.Review.ReviewerAgents {
		if r == lane {
			return true
		}
	}
	return false
}

// reviewPendingPRs counts open PRs wearing the review-pending stage label, the
// work a reviewer lane owes. It is the PR analogue of the issue-lane count
// buildLaneQueueDepths uses for every other lane.
func reviewPendingPRs(actionable *github.ActionableResult) int {
	want := stagelabels.ReviewPending.Label()
	count := 0
	for _, pr := range actionable.PRs.Items {
		for _, label := range pr.Labels {
			if label == want {
				count++
				break
			}
		}
	}
	return count
}

func cloneStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneStatusIntMap(in map[string]int) map[string]int {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneStringStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func governorStatusEvalInterval(cfg *config.Config, apiBudget ...map[string]any) time.Duration {
	if cfg == nil || cfg.Governor.EvalIntervalS <= 0 {
		return 0
	}
	base := cfg.Governor.EvalIntervalS
	effective := base
	switch governorAPIBudgetMode(apiBudget...) {
	case "critical":
		effective = base * 4
	case "conserve":
		multiplier := cfg.Governor.ConserveIntervalMultiplier
		if multiplier < 1 {
			multiplier = 2
		}
		effective = base * multiplier
	}
	if cfg.Governor.EvalIntervalMaxS > 0 && effective > cfg.Governor.EvalIntervalMaxS {
		effective = cfg.Governor.EvalIntervalMaxS
	}
	if cfg.Governor.EvalIntervalWebhookS > effective && github.WebhookModeSnapshot().Mode == github.WebhookModeWebhook {
		effective = cfg.Governor.EvalIntervalWebhookS
		if cfg.Governor.EvalIntervalMaxS > 0 && effective > cfg.Governor.EvalIntervalMaxS {
			effective = cfg.Governor.EvalIntervalMaxS
		}
	}
	// API budget pacing (governor.api_budget_pacing) only ever lengthens the
	// interval; while it holds a stretch the next kick is that far away.
	if p := github.APIBudgetPacingSnapshot(); p.Active && p.EffectiveIntervalS > effective {
		effective = p.EffectiveIntervalS
	}
	return time.Duration(effective) * time.Second
}

func governorAPIBudgetMode(apiBudget ...map[string]any) string {
	if len(apiBudget) == 0 || apiBudget[0] == nil {
		return ""
	}
	if mode, _ := apiBudget[0]["mode"].(string); mode != "" {
		return strings.ToLower(mode)
	}
	return ""
}

func buildTokens(collector *tokens.Collector) FrontendTokens {
	ft := FrontendTokens{
		LookbackHours: defaultLookbackHours,
		Totals:        FrontendTokenTotals{},
		Sessions:      []FrontendSession{},
		ByAgent:       make(map[string]FrontendTokenBucket),
		ByModel:       make(map[string]FrontendTokenBucket),
		ByAgentModel:  make(map[string]string),
	}

	if collector == nil {
		return ft
	}

	summary := collector.Summary()
	if summary == nil {
		return ft
	}

	ft.Totals.Sessions = summary.SessionCount
	ft.Totals.Input = summary.TotalInput
	ft.Totals.Output = summary.TotalOutput
	ft.Totals.CacheRead = summary.TotalCacheRead
	ft.Totals.CacheCreate = summary.TotalCacheCreate
	ft.Totals.Messages = summary.TotalMessages
	ft.CoinsByAgent = summary.BobRecordedCoins

	// Per-agent breakdown with full detail
	for agentName, detail := range summary.ByAgentDetail {
		bucket := FrontendTokenBucket{
			Input:       detail.Input,
			Output:      detail.Output,
			CacheRead:   detail.CacheRead,
			CacheCreate: detail.CacheCreate,
			Messages:    detail.Messages,
			Sessions:    detail.Sessions,
		}
		if detail.Sessions > 0 {
			totalForAgent := detail.Input + detail.Output + detail.CacheRead + detail.CacheCreate
			bucket.AvgPerSession = totalForAgent / int64(detail.Sessions)
		}
		ft.ByAgent[agentName] = bucket
	}

	// Per-model breakdown with full detail
	for modelName, detail := range summary.ByModelDetail {
		bucket := FrontendTokenBucket{
			Input:       detail.Input,
			Output:      detail.Output,
			CacheRead:   detail.CacheRead,
			CacheCreate: detail.CacheCreate,
			Messages:    detail.Messages,
			Sessions:    detail.Sessions,
		}
		if detail.Sessions > 0 {
			totalForModel := detail.Input + detail.Output + detail.CacheRead + detail.CacheCreate
			bucket.AvgPerSession = totalForModel / int64(detail.Sessions)
		}
		ft.ByModel[modelName] = bucket
	}

	// Per-agent RESOLVED model: the model of each agent's most recently active
	// session. Config models that are routing aliases ("auto"/"default") only
	// name a concrete model at runtime, and that resolved id is what the session
	// logs record. Exposing it lets the frontend attribute an auto-mode agent's
	// live badge to the row where its tokens actually land.
	ft.ByAgentModel = resolveAgentModels(summary.Sessions)

	// Individual sessions are omitted from the status payload to reduce size
	// (~70% savings). Use GET /api/tokens for the full session list.

	return ft
}

// aliasModels are model ids that are routing aliases, not concrete models. A
// session logged under one of these carries no resolved-model information, so
// it must not be used as an agent's resolved model.
var aliasModels = map[string]bool{
	"":        true,
	"unknown": true,
	"auto":    true,
	"default": true,
}

// resolveAgentModels maps each agent to the concrete model of its most recently
// active session. Sessions whose Model is empty/"unknown"/an alias ("auto",
// "default") are skipped, since they carry no resolved-model signal. When two
// qualifying sessions exist for an agent, the one with the greater LastActive
// wins (ties keep the first seen). Agents with no qualifying session are absent
// from the result.
func resolveAgentModels(sessions []tokens.SessionSummary) map[string]string {
	type pick struct {
		model      string
		lastActive int64
	}
	best := make(map[string]pick)
	for _, s := range sessions {
		if s.Agent == "" {
			continue
		}
		if aliasModels[strings.ToLower(strings.TrimSpace(s.Model))] {
			continue
		}
		if cur, ok := best[s.Agent]; !ok || s.LastActive > cur.lastActive {
			best[s.Agent] = pick{model: s.Model, lastActive: s.LastActive}
		}
	}
	out := make(map[string]string, len(best))
	for agent, p := range best {
		out[agent] = p.model
	}
	return out
}

// forgeOpenCounter is the slice of *forgestate.Counts buildRepos reads: the
// cache's open issue / PR totals per repo (hivecommons/hive#13376).
type forgeOpenCounter interface {
	Open(repo string) (forgestate.OpenCounts, bool)
	OpenItems(repo string) (forgestate.Snapshot, bool)
}

// restartRefreshInfo reports the post-restart window: the published
// snapshot is the one this process restored from disk (RestoredAt set,
// cmd/hive bootCollectors) and is still marked stale because no
// enumeration has replaced it. Nil otherwise, including once the first
// enumeration publishes a fresh result (which carries no RestoredAt), so
// the Overview's "refreshing after restart" wording clears with the stale
// badge. The repo tally counts unpaused configured repos whose counts are
// not stale, so the banner can say "N/M repos scanned".
func restartRefreshInfo(actionable *github.ActionableResult, repos []FrontendRepo) *FrontendRestartRefresh {
	if actionable == nil || !actionable.Stale() || actionable.RestoredAt.IsZero() {
		return nil
	}
	out := &FrontendRestartRefresh{RestoredAt: actionable.RestoredAt.UTC().Format(time.RFC3339)}
	if !actionable.GeneratedAt.IsZero() {
		out.SnapshotAt = actionable.GeneratedAt.UTC().Format(time.RFC3339)
	}
	for _, r := range repos {
		if r.Paused {
			continue
		}
		out.ReposTotal++
		if !r.CountsStale {
			out.ReposScanned++
		}
	}
	return out
}

// overviewStaleSince is the earliest countsStaleSince over repos, or "" when
// no repo is serving last-good counts. The Overview shows it as "stale since
// <t>" instead of zeros, and KPI history skips the snapshot.
func overviewStaleSince(repos []FrontendRepo) string {
	earliest := ""
	for _, r := range repos {
		if !r.CountsStale || r.CountsStaleSince == "" {
			continue
		}
		if earliest == "" || r.CountsStaleSince < earliest {
			earliest = r.CountsStaleSince
		}
	}
	return earliest
}

// applyForgeOpenCounts overlays the forgestate cache's open totals on r. The
// cache is authoritative for how many issues and PRs are open: the
// enumeration's TotalByRepo is its own (possibly refused) listing, while the
// cache keeps last-good items through a 403 and removes closed ones on their
// webhook. When the enumeration classified fewer items than the cache holds,
// the difference lands in the breakdown's Other bucket so the Overview's
// partition still sums to the total; the cache can never lower a bucket the
// enumeration actually saw. A repo whose cache is not ready yet is left as
// the enumeration reported it.
func applyForgeOpenCounts(r *FrontendRepo, open forgestate.OpenCounts) bool {
	if !open.Ready {
		return false
	}
	r.Issues = open.Issues
	r.PRs = open.PRs
	if r.WorkBreakdown != nil {
		wb := *r.WorkBreakdown
		classified := wb.Issues.Total() - wb.Issues.Other
		wb.Issues.Other = max(0, open.Issues-classified)
		classified = wb.PRs.Total() - wb.PRs.Other
		wb.PRs.Other = max(0, open.PRs-classified)
		r.WorkBreakdown = &wb
	}
	r.CountsIncomplete = false
	if open.Stale {
		r.CountsStale = true
		if !open.StaleSince.IsZero() {
			r.CountsStaleSince = earliestRFC3339(r.CountsStaleSince, open.StaleSince.UTC().Format(time.RFC3339))
		}
	}
	return true
}

// earliestRFC3339 returns the earlier of two RFC 3339 timestamps, ignoring
// empty ones; RFC 3339 UTC strings order lexically.
func earliestRFC3339(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	case b < a:
		return b
	default:
		return a
	}
}

// repoForge returns the forge kind repo's card carries and, for GitLab and
// Gitea/Forgejo, the instance web root its links point at. A
// per-repo forge / forge_url policy wins over the project-wide forge, so one
// card can name a different forge from the rest. GitHub reports no URL:
// the SPA takes the GitHub host from /api/config, as it always has.
func repoForge(cfg *config.Config, repo string) (kind, url string) {
	kind = cfg.ForgeKindForRepo(repo)
	switch kind {
	case config.ForgeGitLab, config.ForgeGitea, config.ForgeForgejo:
		url = cfg.ForgeURLForRepo(repo)
	}
	return kind, strings.TrimRight(url, "/")
}

func buildRepos(cfg *config.Config, actionable *github.ActionableResult, govState governor.State) []FrontendRepo {
	return buildReposWithForge(cfg, actionable, govState, nil)
}

// buildReferenceRepos lists project.reference_repos with their tier for the
// dashboard's minimal reference cards (hivecommons/hive#18015).
func buildReferenceRepos(cfg *config.Config) []FrontendReferenceRepo {
	if cfg == nil || len(cfg.Project.ReferenceRepos) == 0 {
		return nil
	}
	out := make([]FrontendReferenceRepo, 0, len(cfg.Project.ReferenceRepos))
	for _, rr := range cfg.Project.ReferenceRepos {
		tier := rr.WriteLabel()
		out = append(out, FrontendReferenceRepo{
			Full: rr.Repo, Tier: tier, ReferenceTier: tier,
			DerivedFrom: rr.DerivedFrom, DerivedFromURL: referenceRepoSourceURL(rr.DerivedFrom, cfg.GitHub.ResolvedBaseURL()),
			CredentialState: rr.CredentialState, CredentialReason: rr.CredentialReason, CredentialLogin: rr.CredentialLogin,
			CredentialIdentity: rr.CredentialIdentity, CredentialNote: rr.CredentialNote,
		})
	}
	return out
}

// referenceRepoSourceURL turns a derived entry's "owner/repo#N" provenance
// into the request issue's web URL on base (hivecommons/hive#18161). Anything
// that is not exactly owner/repo#N with a positive N yields "" so the
// dashboard shows the bare reference rather than a guessed link.
func referenceRepoSourceURL(derivedFrom, base string) string {
	repo, num, ok := strings.Cut(strings.TrimSpace(derivedFrom), "#")
	if !ok {
		return ""
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return ""
	}
	n, err := strconv.Atoi(num)
	if err != nil || n <= 0 {
		return ""
	}
	return overviewItemURL("", repo, n, "issue", base)
}

func buildReposWithForge(cfg *config.Config, actionable *github.ActionableResult, govState governor.State, forge forgeOpenCounter) []FrontendRepo {
	repos := make([]FrontendRepo, 0, len(cfg.Project.Repos))
	// The running roles whose coverage each repo row reports (#28769), the
	// per-repo transpose of the role-repos answer: resolved once, before the
	// loop, so every card answers against the same roster.
	coverageRoles := repoCoverageRoles(cfg)
	repoRows := make(map[string]string, len(cfg.Project.Repos)*2)
	qualify := func(repoName string) string {
		if cfg.Project.Org != "" && !strings.Contains(repoName, "/") {
			return cfg.Project.Org + "/" + repoName
		}
		return repoName
	}
	for _, repoName := range cfg.Project.Repos {
		full := qualify(repoName)
		repoRows[repoName] = repoName
		repoRows[full] = repoName
	}

	var watchState upstreamwatch.State
	if len(cfg.UpstreamWatch.Repos) > 0 {
		// An unreadable state file only hides the last-check time.
		watchState, _ = upstreamwatch.NewFileStore(upstreamWatchStatePath).Load()
	}

	issuesByRepo := make(map[string][]any)
	prsByRepo := make(map[string][]any)
	heldIssuesByRepo := make(map[string][]any)
	heldPrsByRepo := make(map[string][]any)
	nonActionableIssuesByRepo := make(map[string][]any)
	nonActionablePrsByRepo := make(map[string][]any)

	if actionable != nil {
		for _, issue := range actionable.Issues.Items {
			key := repoRowKey(repoRows, issue.Repo)
			issuesByRepo[key] = append(issuesByRepo[key], issue)
		}
		for _, pr := range actionable.PRs.Items {
			key := repoRowKey(repoRows, pr.Repo)
			prsByRepo[key] = append(prsByRepo[key], FrontendPR{PullRequest: pr})
		}
		for _, pr := range actionable.PRs.StaleDrafts {
			key := repoRowKey(repoRows, pr.Repo)
			prsByRepo[key] = append(prsByRepo[key], FrontendPR{PullRequest: pr})
		}
		// Held items ride beside the actionable ones so the card can show
		// what its own counts include (hivecommons/hive#7896). PRs.Held is
		// the full PullRequest (labels, author, URL); a held issue exists
		// only as its HoldItem, and Hold.Items also lists the held PRs, so
		// only the issue entries are taken from it.
		for _, pr := range actionable.PRs.Held {
			key := repoRowKey(repoRows, pr.Repo)
			heldPrsByRepo[key] = append(heldPrsByRepo[key], FrontendPR{PullRequest: pr})
		}
		for _, item := range actionable.Hold.Items {
			if item.Type == "issue" {
				key := repoRowKey(repoRows, item.Repo)
				heldIssuesByRepo[key] = append(heldIssuesByRepo[key], item)
			}
		}
		for repo, details := range actionable.WorkDetailsByRepo {
			key := repoRowKey(repoRows, repo)
			for _, issue := range details.Issues {
				nonActionableIssuesByRepo[key] = append(nonActionableIssuesByRepo[key], issue)
			}
			for _, pr := range details.PRs {
				nonActionablePrsByRepo[key] = append(nonActionablePrsByRepo[key], pr)
			}
		}
	}

	for _, repoName := range cfg.Project.Repos {
		// A repo entry may be a bare name ("cuga-agent") or an explicit
		// cross-org reference ("laredo/cuga-agent") — both are supported config.
		// Prefixing the org unconditionally turned the latter into
		// "laredo/laredo/cuga-agent" in the REPOSITORIES card and in every
		// GitHub link built from it.
		full := qualify(repoName)

		issueCount := 0
		prCount := 0
		var workBreakdown *github.RepoWorkBreakdown
		countsPresent := false
		if actionable != nil && actionable.TotalByRepo != nil {
			if counts, ok := actionable.TotalByRepo[repoName]; ok {
				countsPresent = true
				issueCount = counts.Issues
				prCount = counts.PRs
			}
		}
		if actionable != nil && actionable.WorkBreakdownByRepo != nil {
			if breakdown, ok := actionable.WorkBreakdownByRepo[repoName]; ok {
				workBreakdown = &breakdown
			}
		}
		forgeKind, forgeURL := repoForge(cfg, repoName)

		r := FrontendRepo{
			Name:                 repoName,
			Full:                 full,
			Issues:               issueCount,
			PRs:                  prCount,
			WorkBreakdown:        workBreakdown,
			Mode:                 repoMode(govState, repoName, full),
			ActionableIssues:     issuesByRepo[repoName],
			OpenPrs:              prsByRepo[repoName],
			HeldIssues:           heldIssuesByRepo[repoName],
			HeldPrs:              heldPrsByRepo[repoName],
			NonActionableIssues:  nonActionableIssuesByRepo[repoName],
			NonActionablePrs:     nonActionablePrsByRepo[repoName],
			AutoMerge:            cfg.RepoAutoMergeEnabled(repoName),
			MergeStrategy:        cfg.RepoMergeStrategy(repoName),
			RequireCurrentBase:   cfg.AutoMerge.RequireCurrentBaseFor(full),
			Forge:                forgeKind,
			ForgeURL:             forgeURL,
			OpenPRsMode:          string(cfg.RepoOpenPRsSetting(repoName)),
			OpenPRsModeEffective: string(cfg.RepoOpenPRsMode(repoName)),
			RoleCoverage:         buildRepoRoleCoverage(cfg, coverageRoles, repoName),
			CoverageHeld:         repoCoverageHeld(cfg, full),
		}
		if cp, ok := github.CIPressureFor(repoName); ok {
			r.CIPressure = &cp
		}
		// Deliberately iterating cfg.Project.Repos above, not ActiveRepos: a
		// paused repo keeps its card and its counts. Dropping it here would
		// reproduce the very thing pause exists to avoid — a repo that vanishes
		// from the operator's view and is easy to forget to bring back (#6203).
		r.Archived = cfg.IsRepoArchived(repoName)
		if rp, paused := cfg.RepoPauseFor(repoName); paused {
			r.Paused = true
			r.PausedBy = rp.By
			r.PauseReason = rp.Reason
			if rp.At != nil && !rp.At.IsZero() {
				r.PausedAt = rp.At.UTC().Format(time.RFC3339)
			}
		}
		if actionable != nil {
			if fact := github.RedMainFactFor(actionable.RedMain, full); fact != nil {
				r.RedMain = fact
				r.RedMainLine = fact.CardLine()
			}
		}
		watchKey := repoName
		wc, watched := cfg.UpstreamWatch.Repos[watchKey]
		if !watched {
			watchKey = full
			wc, watched = cfg.UpstreamWatch.Repos[watchKey]
		}
		if watched {
			r.Upstream = strings.TrimSpace(wc.Upstream)
			r.UpstreamWatchOn = cfg.UpstreamWatch.Enabled
			if sum, ok := watchState.Summary(watchKey, 1); ok {
				if sum.Upstream != "" {
					r.Upstream = sum.Upstream
				}
				if !sum.LastRunAt.IsZero() {
					r.UpstreamLastCheck = sum.LastRunAt.UTC().Format(time.RFC3339)
				}
			}
		}
		if st, ok := agentsmd.StatusFor(full); ok {
			r.AgentsMd = &st
		}
		if !r.Paused && !countsPresent {
			r.CountsIncomplete = true
		}
		r.ownershipDataMissing = actionable == nil
		if actionable != nil && slices.Contains(actionable.StaleRepos, repoName) {
			r.CountsStale = true
			r.CountsStaleSince = staleSinceRFC3339(actionable)
		}
		if forge != nil {
			if open, ok := forge.Open(full); ok {
				applyForgeOpenCounts(&r, open)
			}
			if snap, ok := forge.OpenItems(full); ok {
				seedOpenItemsFromForge(&r, full, snap)
			}
		}
		// The item lists are the one source the tile, the sidebar pill and
		// the activity monitor count from; TotalByRepo and the cache's
		// totals only contribute the "unlisted" remainder (open_items.go).
		reconcileRepoOpenItems(&r)
		markIssuesSyncing(&r, time.Now().UTC().Format(time.RFC3339))
		if r.ActionableIssues == nil {
			r.ActionableIssues = []any{}
		}
		if r.OpenPrs == nil {
			r.OpenPrs = []any{}
		}
		if r.HeldIssues == nil {
			r.HeldIssues = []any{}
		}
		if r.HeldPrs == nil {
			r.HeldPrs = []any{}
		}
		if r.NonActionableIssues == nil {
			r.NonActionableIssues = []any{}
		}
		if r.NonActionablePrs == nil {
			r.NonActionablePrs = []any{}
		}
		repos = append(repos, r)
	}

	return repos
}

func repoRowKey(rows map[string]string, repo string) string {
	if key, ok := rows[repo]; ok {
		return key
	}
	return repo
}

func repoMode(govState governor.State, repoName, full string) string {
	if len(govState.RepoModes) == 0 {
		return ""
	}
	for _, key := range []string{repoName, full} {
		if mode, ok := govState.RepoModes[key]; ok {
			return strings.ToLower(string(mode))
		}
	}
	return ""
}

// BuildPlanning computes the governor PLANNING metric block from bead metadata
// across all stores (Phase 2 planning intelligence). An epic is "active" once it
// carries a plan_status; "awaiting review" while that status is draft; and
// "decomposing" (executing) when approved with at least one open child. Replans24h
// (Phase 3) counts epics whose last_replan_at metadata falls within the last 24h,
// so the tile reflects real governor stall-replans purely from bead state.
// PendingDecompose (Phase 4) counts issue-sourced epics not yet built by the
// architect; architectPaused says whether that queue is blocked on a paused
// architect (so the tile can show the "resume the architect" message).
func BuildPlanning(stores map[string]*beads.Store, architectPaused bool, acmmLevel int) FrontendPlanning {
	return buildPlanningAt(stores, architectPaused, acmmLevel, time.Now())
}

// buildPlanningAt is BuildPlanning with an injected `now`, so the replans_24h
// window is unit-testable with backdated last_replan_at timestamps.
func buildPlanningAt(stores map[string]*beads.Store, architectPaused bool, acmmLevel int, now time.Time) FrontendPlanning {
	fp := FrontendPlanning{Available: planning.PlanningAllowedAtLevel(acmmLevel)}
	cutoff := now.Add(-planningReplanWindow)
	for _, store := range stores {
		all := store.List(beads.ListFilter{})

		// Count open children per epic so we can tell executing plans apart from
		// fully-completed ones.
		openChildrenByEpic := make(map[string]int)
		for _, b := range all {
			if epicID := b.Meta(planning.MetaParentEpic); epicID != "" {
				if b.Status == beads.StatusOpen || b.Status == beads.StatusInProgress {
					openChildrenByEpic[epicID]++
				}
			}
		}

		for _, b := range all {
			if b.Type != beads.TypeEpic {
				continue
			}
			status := b.Meta(planning.MetaPlanStatus)
			if status == "" {
				continue // never decomposed
			}
			fp.ActivePlans++
			switch status {
			case planning.PlanStatusDraft:
				fp.AwaitingReview++
			case planning.PlanStatusApproved:
				if openChildrenByEpic[b.ID] > 0 {
					fp.Decomposing++
				}
			}
			// Phase 4: an issue-sourced epic still marked decompose_pending is
			// queued for the architect (children not yet materialized).
			if planning.DecomposeQueued(b) {
				if planning.DecomposeStuck(b) {
					fp.StuckDecompose++
				} else {
					fp.PendingDecompose++
				}
			}
			if raw := b.Meta(planning.MetaLastReplanAt); raw != "" {
				if t, err := time.Parse(time.RFC3339, raw); err == nil && t.After(cutoff) {
					fp.Replans24h++
				}
			}
		}
	}
	// Only flag the paused-architect condition when it actually matters: there is
	// queued work AND the architect is paused. Otherwise the tile stays quiet.
	fp.ArchitectPaused = fp.PendingDecompose > 0 && architectPaused
	// Issue links and the waiting-on-human list ride the same payload so the
	// pills and the tile need no second fetch (hivecommons/hive#8011).
	for _, p := range planning.ListPlans(stores) {
		if p.IssueRepo != "" && p.IssueNumber != "" {
			fp.Issues = append(fp.Issues, PlanIssueLink{
				EpicID: p.EpicID, Agent: p.Agent,
				IssueRepo: p.IssueRepo, IssueNumber: p.IssueNumber,
				State: p.State, ChildrenOpen: p.ChildrenOpen, ChildrenTotal: p.ChildrenTotal,
			})
		}
		if p.NeedsHuman() {
			item := PlanWaitItem{EpicID: p.EpicID, EpicTitle: p.EpicTitle, Reason: p.State}
			switch p.State {
			case planning.PlanStateDesignReview:
				item.Reason = "design posted — approve or request changes"
			case planning.PlanStateDesignStuck:
				item.Reason = "design revisions exhausted — needs a human"
			}
			if p.IssueRepo != "" && p.IssueNumber != "" {
				item.Issue = p.IssueRepo + "#" + p.IssueNumber
			}
			fp.WaitingOnHuman = append(fp.WaitingOnHuman, item)
		}
	}
	return fp
}

// planningReplanWindow is the trailing window over which replans_24h counts
// re-decomposed plans (matches the tile label "24h").
const planningReplanWindow = 24 * time.Hour

// architectPausedFromStatuses reads the architect's paused state from the
// already-collected agent statuses, so the PLANNING tile can flag a queue
// blocked on a paused architect WITHOUT taking the agent-manager lock.
func architectPausedFromStatuses(statuses map[string]*crux.Process) bool {
	if ap, ok := statuses[planning.ArchitectAgentName]; ok && ap != nil {
		return ap.Paused
	}
	return false
}

// BuildBeadsFromConfig uses agent config bead_role to partition bead counts.
func BuildBeadsFromConfig(stores map[string]*beads.Store, cfg *config.Config) FrontendBeads {
	fb := FrontendBeads{}
	for name, store := range stores {
		count := store.Count()
		role := "worker"
		if agentCfg, ok := cfg.Agents[name]; ok {
			role = agentCfg.GetBeadRole()
		}
		if role == "supervisor" {
			fb.Supervisor = count
		} else {
			fb.Workers += count
		}
	}
	return fb
}

func copyHealthMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// buildRequestWatcher reads the issue-request watcher's fold counter; nil
// without a GitHub client, where no watcher runs. The counter is
// process-wide: the watcher runs on the relay supervisor's client, not on
// ghClient, so reading it from ghClient reported 0 through real folds
// (hivecommons/hive#25157).
func buildRequestWatcher(ghClient *github.Client) *FrontendRequestWatcher {
	if ghClient == nil {
		return nil
	}
	return &FrontendRequestWatcher{Consolidated: github.IssueFoldCount()}
}

func buildHealth(ghClient *github.Client, ctx context.Context) map[string]any {
	// The legacy repo-workflow health map was a KubeStellar-console-specific
	// convenience (Brew, Helm, Nightly, deploy jobs, etc.). Those checks are not
	// real hive health and should not feed the navbar health dropdown or System
	// Diagnostics. Keep this payload empty; the real spoke health lives in
	// DeepHealth, and the quality diagnostics card renders from the quality
	// agent's configured stats.
	health := map[string]any{}

	if ghClient != nil && ctx != nil {
		// Keep the ACMM green-CI streak refresh here because it is consumed by the
		// advisor independently of the removed dashboard workflow-health payload.
		if streak, measured := ghClient.GreenCIStreak(ctx); measured {
			cachedGreenStreakMu.Lock()
			cachedGreenStreak = streak
			cachedGreenStreakOK = true
			cachedGreenStreakMu.Unlock()
		}
	}

	cachedHealthMu.Lock()
	cachedHealth = health
	cachedHealthMu.Unlock()
	return copyHealthMap(health)
}

// greenCIStreakSnapshot returns the last successfully measured green-CI streak
// and whether one has ever been measured. measured=false means "unknown", and
// the ACMM advisor leaves its GreenStreak signal at the conservative zero
// rather than treating the absence of data as a measured zero.
func greenCIStreakSnapshot() (streak int, measured bool) {
	cachedGreenStreakMu.RLock()
	defer cachedGreenStreakMu.RUnlock()
	return cachedGreenStreak, cachedGreenStreakOK
}

func buildBudget(gov *governor.Governor, tokenCollector *tokens.Collector) FrontendBudget {
	budget := gov.GetBudget()
	windowStart, windowEnd, hasWindow := gov.BudgetWindow()
	now := time.Now()

	var totalTokens int64
	if tokenCollector != nil {
		if summary := tokenCollector.Summary(); summary != nil {
			totalTokens = summary.TotalTokens
		}
	}

	// Compute elapsed/remaining wall-clock time from the governor's effective
	// budget period. BudgetWindow is the single source of truth for configured
	// period_days; using the default duration here makes a two-day budget look
	// like a seven-day one in the dashboard.
	var hoursElapsed float64
	var windowHoursRemaining float64
	if hasWindow {
		hoursElapsed = now.Sub(windowStart).Hours()
		if hoursElapsed < 0 {
			hoursElapsed = 0
		}
		windowHoursRemaining = windowEnd.Sub(now).Hours()
		if windowHoursRemaining < 0 {
			windowHoursRemaining = 0
		}
	}

	used := totalTokens
	if !budget.ResetAt.IsZero() {
		// Governor window is open: CurrentSpend is the live window-relative
		// spend. The collector lifetime total remains the fallback for
		// limit-less tracking before any window exists.
		used = budget.CurrentSpend
	}

	fb := FrontendBudget{
		WeeklyBudget:         budget.WeeklyLimit,
		Used:                 used,
		CoinBudget:           budget.CoinLimit,
		CoinsUsed:            budget.CoinSpend,
		CoinLabel:            budget.CoinLabel,
		USDBudget:            budget.USDLimit,
		USDUsed:              budget.USDSpend,
		ExhaustedUnit:        budget.ExhaustedUnit,
		LastUpdated:          now.UTC().Format(time.RFC3339),
		WindowHoursRemaining: windowHoursRemaining,
	}
	if budget.CoinLimit > 0 {
		fb.CoinsRemaining = budget.CoinLimit - budget.CoinSpend
		if fb.CoinsRemaining < 0 {
			fb.CoinsRemaining = 0
		}
	}
	if budget.USDLimit > 0 {
		fb.USDRemaining = budget.USDLimit - budget.USDSpend
		if fb.USDRemaining < 0 {
			fb.USDRemaining = 0
		}
	}

	if budget.WeeklyLimit > 0 {
		const pctMultiplier = 100.0
		remaining := budget.WeeklyLimit - used
		if remaining < 0 {
			remaining = 0
		}
		fb.Remaining = remaining
		fb.PctUsed = float64(used) / float64(budget.WeeklyLimit) * pctMultiplier

		if hoursElapsed > 0 {
			burnRate := float64(used) / hoursElapsed
			fb.BurnRateHourly = burnRate
			fb.BurnRateInstant = burnRate
			periodHours := governor.BudgetWindowDuration.Hours()
			if hasWindow {
				periodHours = windowEnd.Sub(windowStart).Hours()
			}
			fb.ProjectedWeekly = int64(burnRate * periodHours)
			fb.ProjectedPct = float64(fb.ProjectedWeekly) / float64(budget.WeeklyLimit) * pctMultiplier
			if burnRate > 0 {
				fb.HoursRemaining = float64(remaining) / burnRate
			}
		}
		fb.HoursElapsed = hoursElapsed

		fb.Exhausted = used >= budget.WeeklyLimit
		if budget.CoinLimit > 0 && budget.CoinSpend >= budget.CoinLimit {
			fb.Exhausted = true
		}
		if budget.USDLimit > 0 && budget.USDSpend >= budget.USDLimit {
			fb.Exhausted = true
		}
		if hasWindow {
			fb.WindowEndsAt = windowEnd.UTC().Format(time.RFC3339)
			fb.WindowStartsAt = windowStart.UTC().Format(time.RFC3339)
		}
	}
	if budget.WeeklyLimit == 0 && (budget.CoinLimit > 0 || budget.USDLimit > 0) {
		const pctMultiplier = 100.0
		if budget.CoinLimit > 0 {
			fb.PctUsed = budget.CoinSpend / budget.CoinLimit * pctMultiplier
			fb.Exhausted = budget.CoinSpend >= budget.CoinLimit
		}
		if budget.USDLimit > 0 {
			usdPct := budget.USDSpend / budget.USDLimit * pctMultiplier
			if usdPct > fb.PctUsed {
				fb.PctUsed = usdPct
			}
			fb.Exhausted = fb.Exhausted || budget.USDSpend >= budget.USDLimit
		}
		if hasWindow {
			fb.WindowEndsAt = windowEnd.UTC().Format(time.RFC3339)
			fb.WindowStartsAt = windowStart.UTC().Format(time.RFC3339)
		}
	}

	return fb
}

func buildCadenceMatrix(cfg *config.Config, agentStatuses map[string]*crux.Process, currentMode string) []FrontendCadence {
	if cfg == nil {
		return nil
	}
	acmmLevel := 0
	if cfg.ACMMLevel != nil {
		acmmLevel = *cfg.ACMMLevel
	}
	sortedNames := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		if !crux.AgentAvailableAtACMMLevel(name, acmmLevel) {
			continue
		}
		sortedNames = append(sortedNames, name)
	}
	sort.Strings(sortedNames)

	matrix := make([]FrontendCadence, 0, len(sortedNames))
	for _, name := range sortedNames {
		entry := FrontendCadence{Agent: name}

		paused := false
		var lastKick *time.Time
		if proc, ok := agentStatuses[name]; ok {
			if proc.Paused {
				paused = true
			}
			lastKick = proc.LastKick
		}

		onDemand := false
		if agentCfg, ok := cfg.Agents[name]; ok && agentCfg.OnDemand {
			onDemand = true
		}

		for modeName, mode := range cfg.Governor.Modes {
			rawCadence := mode.Cadences[name]
			cadence := cadenceDisplay(rawCadence)
			title := cadenceTooltip(rawCadence, lastKick, modeName == currentMode)
			if agentCfg, ok := cfg.Agents[name]; ok && agentCfg.ContinuousInMode(modeName, rawCadence) {
				cadence = "continuous"
				title = "Re-kicks after each session ends, +" + agentCfg.EffectiveContinuousCooldown().String() + " cooldown"
			}
			if cadence == "" || cadence == "pause" {
				cadence = "off"
			}
			if onDemand {
				cadence = "on demand"
			} else if paused && cadence != "off" {
				cadence = "paused"
			}
			switch modeName {
			case "idle":
				entry.Idle = cadence
				entry.IdleTitle = title
			case "quiet":
				entry.Quiet = cadence
				entry.QuietTitle = title
			case "busy":
				entry.Busy = cadence
				entry.BusyTitle = title
			case "surge":
				entry.Surge = cadence
				entry.SurgeTitle = title
			}
		}
		matrix = append(matrix, entry)
	}

	return matrix
}

// cadenceTooltip renders the Governor-matrix cell tooltip. It shares the card's
// "next kick" computation (computeNextKickFromCadence) by construction so the two
// surfaces cannot disagree on when an interval agent next fires (#7109).
//
// active reports whether this cell is the governor's CURRENTLY active mode. Only
// the active cell has a meaningful "next": for the other modes lastKick+interval
// is hypothetical (that kick never happens while the mode is inactive), so we
// show only the human summary and omit "next:" rather than render three future
// times that will never occur.
func cadenceTooltip(c config.Cadence, lastKick *time.Time, active bool) string {
	if c == "" || c.IsPaused() {
		return ""
	}
	summary := c.HumanSummary()
	if !active {
		return summary
	}
	next := computeNextKickFromCadence(lastKick, c)
	if next == "" {
		return summary
	}
	return summary + " — next: " + next
}

func buildHold(actionable *github.ActionableResult) FrontendHold {
	if actionable == nil {
		return FrontendHold{Items: []any{}}
	}
	items := make([]any, 0, len(actionable.Hold.Items))
	var holdIssues, holdPRs int
	for _, item := range actionable.Hold.Items {
		items = append(items, item)
		if item.Type == "pr" {
			holdPRs++
		} else {
			holdIssues++
		}
	}
	return FrontendHold{
		Issues: holdIssues,
		PRs:    holdPRs,
		Total:  actionable.Hold.Total,
		Items:  items,
	}
}

const (
	ghRateLimitCriticalRemainingFraction = 0.10
	ghRateLimitWarnRemainingFraction     = 0.25
)

func ghRateLimitResetPassed(reset, now time.Time) bool {
	return !reset.IsZero() && !now.Before(reset)
}

func ghRateLimitRemainingFraction(limit, remaining int) float64 {
	if limit <= 0 {
		return 1
	}
	if remaining < 0 {
		remaining = 0
	}
	if remaining > limit {
		remaining = limit
	}
	return float64(remaining) / float64(limit)
}

func ghRateLimitStatus(limit, remaining int, reset, now time.Time) string {
	if limit <= 0 {
		return "unknown"
	}
	if ghRateLimitResetPassed(reset, now) {
		remaining = limit
	}
	fraction := ghRateLimitRemainingFraction(limit, remaining)
	if fraction <= ghRateLimitCriticalRemainingFraction {
		return "critical"
	}
	if fraction <= ghRateLimitWarnRemainingFraction {
		return "warning"
	}
	return "ok"
}

func normalizeGHRateLimitForDisplay(entry github.RateLimitEntry, now time.Time) github.RateLimitEntry {
	if entry.Limit > 0 && ghRateLimitResetPassed(entry.Reset, now) {
		entry.Remaining = entry.Limit
	}
	return entry
}

func buildGHRateLimits(ghClient *github.Client, ctx context.Context, cfg *config.Config) map[string]any {
	result := map[string]any{
		"core":       map[string]any{},
		"alerts":     []any{},
		"pullbacks":  []any{},
		"api_budget": map[string]any{"mode": "normal", "skipped_steps": []string{}},
	}

	authType := "token"
	authLabel := "unknown"
	// HasApp() so a placeholder app_id is not reported as App-authenticated
	// identity in the rate-limit card — it has no installation and mints no
	// tokens.
	if cfg.GitHub.HasApp() {
		authType = "app"
		authLabel = cfg.Project.Org
	} else if cfg.GitHub.Token != "" {
		authType = "token"
		authLabel = "personal"
	}
	result["identity"] = map[string]any{
		"type":  authType,
		"label": authLabel,
	}

	if ghClient != nil && ctx != nil {
		limits, err := ghClient.RateLimits(ctx)
		if err == nil && limits != nil {
			result["api_budget"] = apiBudgetMap(limits.APIBudget)
			now := time.Now()
			coreEntry := normalizeGHRateLimitForDisplay(limits.Core, now)
			core := map[string]any{
				"limit":              coreEntry.Limit,
				"remaining":          coreEntry.Remaining,
				"reset":              coreEntry.Reset.Format(time.RFC3339),
				"remaining_fraction": ghRateLimitRemainingFraction(coreEntry.Limit, coreEntry.Remaining),
				"status":             ghRateLimitStatus(coreEntry.Limit, coreEntry.Remaining, coreEntry.Reset, now),
			}
			if ghRateLimitResetPassed(coreEntry.Reset, now) {
				core["reset_passed"] = true
			}
			// observed_at is when this reading was actually taken
			// (kubestellar/hive#5733). reset cannot answer that — it moves
			// independently of the sample, and was 8.5 minutes adrift of
			// reality while the card sat pinned at the full limit. Emitted
			// only when known, so a client that has never observed a bucket
			// does not publish a zero timestamp that renders as 1970.
			if !coreEntry.ObservedAt.IsZero() {
				core["observed_at"] = coreEntry.ObservedAt.Format(time.RFC3339)
			}
			result["core"] = core
			result["etag_cache"] = map[string]any{
				"hits":        limits.ETagCache.Hits,
				"misses":      limits.ETagCache.Misses,
				"entries":     limits.ETagCache.Entries,
				"bytes":       limits.ETagCache.Bytes,
				"max_bytes":   limits.ETagCache.MaxBytes,
				"max_entries": limits.ETagCache.MaxEntries,
				"evictions":   limits.ETagCache.Evictions,
			}
			top := make([]map[string]any, 0, len(limits.TopConsumers))
			for _, c := range limits.TopConsumers {
				top = append(top, map[string]any{
					"caller":       c.Caller,
					"endpoint":     c.Endpoint,
					"method":       c.Method,
					"requests":     c.Requests,
					"charged":      c.Charged,
					"not_modified": c.NotModified,
					"rate_limited": c.RateLimited,
				})
			}
			result["top_consumers"] = top
			// The burn projection (#23151): null with projection_reason while
			// there is too little call history to measure a rate.
			result["projection"] = limits.Projection
			if limits.ProjectionReason != "" {
				result["projection_reason"] = limits.ProjectionReason
			}
		}
	}
	// Per-agent proxy caps and calls in the current hour (github_api_cap_view.go).
	// Config and proxy only: present even before the first rate-limit reading.
	result["agent_caps"] = buildAgentGitHubCaps(cfg)

	return result
}

// buildIssueToMerge converts the MTTR result from the metrics collector into
// the map[string]any format that the dashboard frontend expects.
func buildIssueToMerge(mc *MetricsCollector) map[string]any {
	if mc == nil {
		return map[string]any{}
	}
	mttr := mc.GetMTTR()
	if mttr == nil || mttr.Count == 0 {
		return map[string]any{}
	}

	history := make([]map[string]any, 0, len(mttr.History))
	for _, h := range mttr.History {
		history = append(history, map[string]any{
			"t":      h.T,
			"avg":    h.Avg,
			"median": h.Median,
		})
	}

	return map[string]any{
		"avg_minutes":     mttr.AvgMinutes,
		"median_minutes":  mttr.MedianMinutes,
		"p90_minutes":     mttr.P90Minutes,
		"count":           mttr.Count,
		"fastest_minutes": mttr.FastestMinutes,
		"slowest_minutes": mttr.SlowestMinutes,
		"updated_at":      mttr.UpdatedAt,
		"history":         history,
	}
}

func acmmPackAllowedSet(cfg *config.Config) map[string]bool {
	if cfg.ACMMLevel == nil {
		return nil
	}
	level := *cfg.ACMMLevel
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		return nil
	}
	allowed := make(map[string]bool, len(pack.Agents))
	for _, a := range pack.Agents {
		if !a.Hidden {
			allowed[a.Name] = true
		}
	}
	return allowed
}

func buildACMMPackAgents(cfg *config.Config) []string {
	level := detectACMMLevel(cfg)
	pack, err := config.ACMMPackByLevel(level)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(pack.Agents))
	for _, a := range pack.Agents {
		if !a.Hidden {
			names = append(names, a.Name)
		}
	}
	return names
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}

// SystemResources contains disk and memory usage metrics for the host system.
type SystemResources struct {
	DiskUsedGB  float64 `json:"diskUsedGB"`
	DiskTotalGB float64 `json:"diskTotalGB"`
	DiskPct     float64 `json:"diskPct"`
	MemUsedMB   float64 `json:"memUsedMB"`
	MemTotalMB  float64 `json:"memTotalMB"`
	MemPct      float64 `json:"memPct"`
	CpuPct      float64 `json:"cpuPct"`
	CpuCores    int     `json:"cpuCores"`
	// MemLimit, MemLimitBytes and OOMKillCount are the container's own
	// memory limit and out-of-memory kill count (hivecommons/hive#11945);
	// see readMemoryEvidence. They are added beside the fields above, which
	// the web UI reads and which keep their meaning.
	MemLimit      string `json:"memLimit,omitempty"`
	MemLimitBytes int64  `json:"memLimitBytes,omitempty"`
	OOMKillCount  *int64 `json:"oomKillCount,omitempty"`
}

const (
	bytesPerGB          = 1024.0 * 1024.0 * 1024.0
	bytesPerMB          = 1024.0 * 1024.0
	microsecondsPerSec  = 1_000_000.0
	pctMultiplierSysRes = 100.0
	cpuSampleDelayMs    = 200

	// dataVolumePath is the mount point for the hive data volume.
	dataVolumePath = "/data"

	// cgroupMemCurrent is the cgroup v2 file for current memory usage.
	cgroupMemCurrent = "/sys/fs/cgroup/memory.current"

	// cgroupMemMax is the cgroup v2 file for memory limit.
	cgroupMemMax = "/sys/fs/cgroup/memory.max"

	// cgroupCPUStat is the cgroup v2 file for CPU accounting.
	cgroupCPUStat = "/sys/fs/cgroup/cpu.stat"

	// cgroupV1MemUsage is the cgroup v1 file for current memory usage.
	cgroupV1MemUsage = "/sys/fs/cgroup/memory/memory.usage_in_bytes"

	// cgroupV1MemLimit is the cgroup v1 file for memory limit.
	cgroupV1MemLimit = "/sys/fs/cgroup/memory/memory.limit_in_bytes"

	// cgroupV1CPUUsage is the cgroup v1 file for accumulated CPU time (nanoseconds).
	cgroupV1CPUUsage = "/sys/fs/cgroup/cpuacct/cpuacct.usage"

	// nanosPerMicro converts nanoseconds to microseconds.
	nanosPerMicro = 1000

	// maxCgroupMemBytes is the sentinel value cgroups uses to indicate "no limit".
	maxCgroupMemBytes = 1 << 62

	// cgroupV1UnlimitedMemBytes is the cgroup v1 sentinel for "no limit".
	cgroupV1UnlimitedMemBytes int64 = 9223372036854771712

	// maxReasonableDiskBytes caps disk reporting to filter out virtual filesystems (e.g., OCI NFS reporting 8 EiB).
	maxReasonableDiskBytes = 100 * 1024 * 1024 * 1024 * 1024

	// rootFSPath is the fallback mount point when /data reports unreasonable values.
	rootFSPath = "/"
)

// collectSystemResources gathers disk, memory, and CPU usage.
// Disk comes from sampleDataDiskUsage (Statfs on /data).
// Memory comes from cgroup v2 files.
// CPU comes from cgroup v2 cpu.stat (usage_usec sampled twice).
func collectSystemResources() *SystemResources {
	res := &SystemResources{}

	// --- Disk ---
	// Always the real sample, never the health-check seam: the gauge reports
	// what the host actually has, and only the health classification needs a
	// hermetic fixture under test.
	if usage, ok := sampleDataDiskUsage(); ok {
		res.DiskTotalGB = roundTo(float64(usage.TotalBytes)/bytesPerGB, 1)
		res.DiskUsedGB = roundTo(float64(usage.UsedBytes)/bytesPerGB, 1)
		res.DiskPct = roundTo(usage.Pct(), 1)
	}

	// --- Memory (cgroup v2, with v1 fallback) ---
	memCurrent := readCgroupInt64(cgroupMemCurrent)
	if memCurrent < 0 {
		memCurrent = readCgroupInt64(cgroupV1MemUsage)
	}
	memMax := readCgroupInt64(cgroupMemMax)
	if memMax < 0 {
		memMax = readCgroupInt64(cgroupV1MemLimit)
	}
	if memMax <= 0 || memMax >= maxCgroupMemBytes || memMax == cgroupV1UnlimitedMemBytes {
		memMax = readProcMemTotalBytes()
	}
	if memCurrent > 0 && memMax > 0 {
		res.MemUsedMB = roundTo(float64(memCurrent)/bytesPerMB, 0)
		res.MemTotalMB = roundTo(float64(memMax)/bytesPerMB, 0)
		res.MemPct = roundTo(float64(memCurrent)/float64(memMax)*pctMultiplierSysRes, 1)
	}

	// --- CPU (cgroup v2, with v1 fallback, sampled) ---
	usec1 := readCgroupCPUUsageUsec(cgroupCPUStat)
	if usec1 < 0 {
		usec1 = readCgroupV1CPUUsageUsec(cgroupV1CPUUsage)
	}
	if usec1 >= 0 {
		time.Sleep(cpuSampleDelayMs * time.Millisecond)
		usec2 := readCgroupCPUUsageUsec(cgroupCPUStat)
		if usec2 < 0 {
			usec2 = readCgroupV1CPUUsageUsec(cgroupV1CPUUsage)
		}
		if usec2 > usec1 {
			deltaUsec := float64(usec2 - usec1)
			deltaSec := float64(cpuSampleDelayMs) / 1000.0
			numCPUs := float64(runtime.NumCPU())
			if numCPUs < 1 {
				numCPUs = 1
			}
			cpuFraction := deltaUsec / (deltaSec * microsecondsPerSec * numCPUs)
			res.CpuPct = roundTo(cpuFraction*pctMultiplierSysRes, 1)
			// Clamp: on a noisy/oversubscribed host (e.g. a shared CI
			// runner), scheduler bursts within the short cpuSampleDelayMs
			// window can push the measured delta a hair past the
			// theoretical 100% ceiling (observed: 100.1). CpuPct is a
			// display/reporting value, so clamp rather than let a
			// momentary sampling artifact read as over-100% or negative.
			if res.CpuPct > pctMultiplierSysRes {
				res.CpuPct = pctMultiplierSysRes
			} else if res.CpuPct < 0 {
				res.CpuPct = 0
			}
		}
	}

	res.CpuCores = runtime.NumCPU()

	ev := ReadMemoryEvidence()
	res.MemLimit, res.MemLimitBytes, res.OOMKillCount = ev.Limit, ev.LimitBytes, ev.OOMKills

	return res
}

// readCgroupInt64 reads a single int64 from a cgroup file. Returns -1 on error
// or if the value is "max" (unlimited).
func readCgroupInt64(path string) int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	s := strings.TrimSpace(string(data))
	if s == "max" {
		return -1
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return -1
	}
	return v
}

// procMeminfo is the path to the host memory info file.
const procMeminfo = "/proc/meminfo"

// kbToBytes converts kB (as reported by /proc/meminfo) to bytes.
const kbToBytes = 1024

// readProcMemTotalBytes reads MemTotal from /proc/meminfo and returns
// the value in bytes. Returns -1 on error.
func readProcMemTotalBytes() int64 {
	data, err := os.ReadFile(procMeminfo)
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return kb * kbToBytes
				}
			}
		}
	}
	return -1
}

// readCgroupCPUUsageUsec parses usage_usec from a cgroup v2 cpu.stat file.
// Returns -1 if unavailable.
func readCgroupCPUUsageUsec(path string) int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "usage_usec ") {
			parts := strings.Fields(line)
			if len(parts) >= 2 {
				v, err := strconv.ParseInt(parts[1], 10, 64)
				if err == nil {
					return v
				}
			}
		}
	}
	return -1
}

// readCgroupV1CPUUsageUsec reads cgroup v1 cpuacct.usage (nanoseconds) and
// converts to microseconds for compatibility with the v2 sampling logic.
func readCgroupV1CPUUsageUsec(path string) int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	nanos, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return -1
	}
	return nanos / nanosPerMicro
}

// roundTo rounds f to the specified number of decimal places.
func roundTo(f float64, decimals int) float64 {
	shift := math.Pow10(decimals)
	return math.Round(f*shift) / shift
}

// redactTokens delegates to crux.RedactPaneTokens (itself a thin seam over
// pkg/logscrub) so dashboard applies the runtime's identical pane redaction
// without importing pkg/logscrub directly.
func redactTokens(s string) string {
	return crux.RedactPaneTokens(s)
}

// SetReleaseLineLagProvider registers a function reporting how far the edge
// release line (v5) sits behind the stable default branch (v4), for the
// dashboard's release-line drift surface (#6960). Wired to hub.ReleaseLineLagStatus
// at boot; nil in tests and on processes without the SHA poller, where the
// surface renders "unknown".
func SetReleaseLineLagProvider(fn func() *FrontendReleaseLineLag) {
	releaseLineLagMu.Lock()
	defer releaseLineLagMu.Unlock()
	releaseLineLagFn = fn
}

func getReleaseLineLagFn() func() *FrontendReleaseLineLag {
	releaseLineLagMu.RLock()
	defer releaseLineLagMu.RUnlock()
	return releaseLineLagFn
}

// buildReleaseLineLag renders the release-line drift surface from the wired
// provider. With no provider registered the lag is UNKNOWN — never a healthy
// zero — so a process that cannot measure the drift says so rather than
// silently claiming the lines are in sync (the #6960 failure mode).
func buildReleaseLineLag() *FrontendReleaseLineLag {
	fn := getReleaseLineLagFn()
	if fn == nil {
		return &FrontendReleaseLineLag{
			EdgeBranch:   releaseLineEdgeBranch,
			StableBranch: releaseLineStableBranch,
			Known:        false,
		}
	}
	return fn()
}

func apiBudgetMap(snapshot github.APIBudgetSnapshot) map[string]any {
	mode := snapshot.Mode
	if mode == "" {
		mode = "normal"
	}
	out := map[string]any{
		"mode":             mode,
		"remaining":        snapshot.Remaining,
		"limit":            snapshot.Limit,
		"skipped_steps":    append([]string(nil), snapshot.SkippedSteps...),
		"unstick_steps":    append([]string(nil), github.APIBudgetUnstickSteps...),
		"enrichment_steps": append([]string(nil), github.APIBudgetEnrichmentSteps...),
	}
	if !snapshot.Reset.IsZero() {
		out["reset"] = snapshot.Reset.Format(time.RFC3339)
	}
	if !snapshot.Since.IsZero() {
		out["since"] = snapshot.Since.Format(time.RFC3339)
	}
	if len(snapshot.Recent) > 0 {
		out["recent"] = snapshot.Recent
	}
	return out
}

func apiBudgetFromRateLimits(rateLimits map[string]any) map[string]any {
	if rateLimits == nil {
		return map[string]any{"mode": "normal", "skipped_steps": []string{}}
	}
	if budget, ok := rateLimits["api_budget"].(map[string]any); ok {
		return budget
	}
	return map[string]any{"mode": "normal", "skipped_steps": []string{}}
}

// formatSessionAge renders how long the agent's current CLI session has
// been up (#14842); "" when the launch time is unknown.
func formatSessionAge(startedAt *time.Time, now time.Time) string {
	if startedAt == nil || startedAt.IsZero() {
		return ""
	}
	age := now.Sub(*startedAt)
	if age < 0 {
		age = 0
	}
	if age < time.Minute {
		return age.Round(time.Second).String()
	}
	return age.Round(time.Minute).String()
}

// effectiveSandboxRuntime is the agent's resolved sandbox.runtime, or ""
// when the agent is not sandboxed (a non-sandboxed agent has a tmux
// terminal whatever the global runtime says).
func effectiveSandboxRuntime(agentCfg config.AgentConfig, cfg *config.Config) string {
	if !agentCfg.SandboxEnabled(cfg.AgentSandbox) {
		return ""
	}
	return agentCfg.SandboxRuntime(cfg.AgentSandbox)
}
