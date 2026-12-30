package main

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/proxy"
	cruxruntime "github.com/hivecommons/hive/crux/runtime"
	"github.com/hivecommons/hive/crux/sessiontaint"
	"github.com/hivecommons/hive/crux/toolapprove"
	"github.com/hivecommons/hive/crux/trajectory"
	"github.com/hivecommons/hive/crux/watchdog"
	"github.com/hivecommons/hive/pkg/advisory"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/convergence/outcome"
	"github.com/hivecommons/hive/pkg/convergence/publish"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/dashboard/scalehist"
	"github.com/hivecommons/hive/pkg/dashchat"
	"github.com/hivecommons/hive/pkg/datajanitor"
	"github.com/hivecommons/hive/pkg/defsrc"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/forgestate"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/inbox"
	"github.com/hivecommons/hive/pkg/issuewriting"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/knowledge/connector"
	"github.com/hivecommons/hive/pkg/mailallow"
	"github.com/hivecommons/hive/pkg/meetings"
	"github.com/hivecommons/hive/pkg/meetings/betty"
	"github.com/hivecommons/hive/pkg/meetings/live"
	"github.com/hivecommons/hive/pkg/meetings/schedule"
	"github.com/hivecommons/hive/pkg/mention"
	"github.com/hivecommons/hive/pkg/mergelane"
	"github.com/hivecommons/hive/pkg/notify"
	"github.com/hivecommons/hive/pkg/perspsrc"
	"github.com/hivecommons/hive/pkg/planning"
	"github.com/hivecommons/hive/pkg/priorart"
	"github.com/hivecommons/hive/pkg/promptsrc"
	"github.com/hivecommons/hive/pkg/questionclose"
	"github.com/hivecommons/hive/pkg/releasefeed"
	"github.com/hivecommons/hive/pkg/repoagents"
	"github.com/hivecommons/hive/pkg/retro"
	"github.com/hivecommons/hive/pkg/review/eventdispatch"
	"github.com/hivecommons/hive/pkg/rotation"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/search"
	"github.com/hivecommons/hive/pkg/snapshot"
	"github.com/hivecommons/hive/pkg/startrec"
	"github.com/hivecommons/hive/pkg/taskworkflow"
	"github.com/hivecommons/hive/pkg/tokens"
	"github.com/hivecommons/hive/pkg/writeback"
)

// boot is the state main() used to keep in ~40 local variables, made explicit
// so main() can be split into phases (#7571, step 1 — the follow-up to the
// runEvalCycle and boot_seams extractions of #7232). Each boot* method is a
// contiguous slice of the old main() body, called in the original order; the
// fields are grouped by the phase that sets them, and a later phase reads
// only fields an earlier phase has set.
//
// Why one shared struct rather than a return value per phase: three of the
// phases install closures that REASSIGN ghClient and appAuth long after boot
// (the dashboard's ReinitGitHubFunc, the config watcher's reload handler, and
// the heartbeat's GitHub App config callback), and every later reader — the
// eval cycle, refreshDashboard, the Re-check button, the canary scanner —
// must see the replacement. In main() that worked because they all captured
// the same local; here it works because they all read b.ghClient through the
// same pointer. Per-phase return structs would have to be threaded by
// pointer through every subsequent phase to preserve that, which is this
// struct with more plumbing.
//
// Behaviour is unchanged by construction: nothing is reordered, no goroutine
// starts earlier or later, and the deferred cleanups run in the order they
// always did (see cleanup).
type boot struct {
	// cleanup collects what main() used to `defer` so it still runs LIFO on
	// main()'s return, not on the return of the phase that registered it.
	cleanup deferStack

	// cfgReloadMu serializes the config watcher's reload callback (which runs
	// on a timer goroutine and swaps/mutates *cfg, including cfg.Agents) with
	// the governor loop's tick bodies that read cfg. Without it, a reload
	// racing the fast agent-status tick crashed the process with "concurrent
	// map read and map write" in buildConfiguredAgents.
	//
	// The governor loop holds it for a whole tick, so the watcher callback
	// never waits for it: submitConfigReload parks the reload in
	// pendingReload and the holder applies it at its next safe point via
	// lockCfg/unlockCfg (hivecommons/hive#17467).
	cfgReloadMu sync.Mutex
	// reloadApply swaps a reloaded config into cfg and re-syncs the
	// subsystems that cache it. Caller holds cfgReloadMu; it returns the
	// ACMM level transition to fire once the lock is released.
	reloadApply func(*config.Config) (prevACMMLevel, nextACMMLevel int)
	// pendingACMM holds ACMM transitions applied under cfgReloadMu that
	// unlockCfg fires after releasing it; guarded by cfgReloadMu.
	pendingACMM [][2]int
	// pendingReloadMu guards pendingReload, the newest reload the watcher
	// delivered that has not been applied yet, and parkedSaveSeq, the
	// config.SaveSeq() seen when the oldest of those reloads was parked.
	pendingReloadMu sync.Mutex
	pendingReload   *config.Config
	parkedSaveSeq   uint64
	// parkedDashboardSeq is config.DashboardSaveSeq() at the same moment;
	// guarded by pendingReloadMu.
	parkedDashboardSeq uint64
	// configSaveSeq and saveConfig default to config.SaveSeq and cfg.Save;
	// tests replace them.
	configSaveSeq func() uint64
	saveConfig    func() error
	// loadConfigForReload reads the config from disk for a reload the
	// persist path runs itself (hivecommons/hive#19561); nil means
	// config.LoadWithDashboardOverlay(configPath). Tests replace it.
	loadConfigForReload func() (*config.Config, error)
	// reloadSupersededFn replaces Config.SupersededByOwnSave for a parked
	// reload, in tests.
	reloadSupersededFn func(*config.Config) bool
	// sweepConfig is an immutable copy published outside long-running eval IO.
	sweepConfig atomic.Pointer[config.Config]
	// sweepConfigStale is set when a config save asks for sweepConfig to be
	// republished, and cleared by publishSweepConfig. A save made while
	// another goroutine holds cfgReloadMu leaves it set for that holder to
	// publish at its next safe point (requestSweepConfigPublish).
	sweepConfigStale atomic.Bool

	// ghClientLive is the GitHub client provider that long-lived consumers
	// (collectors, the scheduler's triage commenter) read on every use, and
	// requestRelays runs the request watchers and the self-authored merge
	// sweep on the current client. adoptGitHubClient swaps both on every
	// rebuild (#9621); see github_client_provider.go.
	ghClientLive atomic.Pointer[githubClientRef]
	// priorArtSearcher is the prior-art gate's Searcher, shared by the
	// scheduler's park and the issue relay's filing verdict (#13879).
	priorArtSearcher atomic.Pointer[priorart.Searcher]
	// issueWriting is the issues.write_for_floor_tier resolver, shared by
	// the scheduler's filing kicks and the issue relay
	// (issue_writing_wire.go), so both see the same contributor model list.
	issueWriting     *issuewriting.Resolver
	issueWritingOnce sync.Once
	// searchIndexer is the portfolio search indexer once started
	// (search.enabled); the prior-art gate's search source reads its
	// backend through it (#14639).
	searchIndexer atomic.Pointer[search.Indexer]

	// forgeState is the per-repo GitHub state cache the governor work
	// source reads from when `forgestate.enabled` is on (#13375). Built
	// once by the first configureGitHubClient and attached to every
	// rebuilt client after that; forgeStateOnce guards the build. Held in
	// an atomic because the dashboard's count wiring reads it late, from
	// the metrics collector goroutine (#13376).
	forgeState                        atomic.Pointer[forgestate.Store]
	forgeStateOnce                    sync.Once
	requestRelays                     *requestRelaySupervisor
	integrationEligibility            automerge.IntegrationEligibilityGate
	integrationPreparationEligibility automerge.IntegrationEligibilityGate

	// bootConfig
	startTime time.Time
	// startID ties hive log lines to this start; startRecord is the start
	// record (#11945), nil when none could be written.
	startID     string
	startRecord *startrec.Recorder
	configPath  string
	logger      *slog.Logger
	cfg         *config.Config
	ctx         context.Context
	// evalCtx is the context eval cycles run with. It is b.ctx's child and
	// the signal handler cancels it BEFORE preShutdownHooks run, whereas
	// b.ctx is canceled only after them, so an in-flight cycle stops making
	// GitHub calls and writing merge-eligible.json as soon as SIGTERM lands
	// (hivecommons/hive#24638). Use evalContext(), which falls back to
	// b.ctx for a boot that never went through bootConfig.
	evalCtx          context.Context
	preShutdownHooks shutdownHooks
	ghAuth           githubAuth
	ghClient         *github.Client
	appAuth          *github.AppAuth
	// userSessions is the one Sessions runtime behind /api/sessions; the
	// dashboard dependencies are rebuilt, the runtime (and its workspace
	// lock) is not. See userSessionRuntime.
	userSessions            *cruxruntime.UserSessions
	ciFailureKicker         *ciFailureKicker
	gov                     *governor.Governor
	sched                   *scheduler.Scheduler
	notifier                *notify.Notifier
	repoTargetMisconfigured func() bool
	repoTargetIssueMessage  func() string
	advisoryIssues          map[string]int
	advisoryStore           *advisory.Store
	agentMgr                hostedRuntime
	approvalDesk            *toolapprove.Desk
	approvalInbox           *toolapprove.Inbox
	dashChat                *dashchat.Bot
	issueClaims             *claims.Ledger
	dashSrv                 *dashboard.Server
	// agentActivityCh receives activity-driven agent-status broadcast requests
	// (hivecommons/hive#22386). Buffered to avoid blocking the GitHub relay.
	agentActivityCh chan struct{}
	dataJanitor     *datajanitor.Janitor // set by wireDataJanitor; nil until bootCollectors
	// clankerScale is the per-group 24-hour Clanker scale series behind the
	// "All agents" sparklines (hivecommons/hive#28700), built in
	// wireBootClosures, served through the dashboard's Dependencies and
	// sampled by the loop bootCollectors starts.
	clankerScale *scalehist.Store
	// taskEngine is nil unless workflow.tasks.enabled; it is published to the sandbox relay after the runner starts.
	taskEngine                    atomic.Pointer[taskworkflow.Engine]
	writeback                     *writeback.Gate
	writebackOnce                 sync.Once
	sessionTaintOnce              sync.Once
	sessionTaint                  *sessiontaint.Observer
	beadStores                    map[string]*beads.Store
	beadStoreLoadFailures         int
	tokenCollector                *tokens.Collector
	metricsCollector              *dashboard.MetricsCollector
	fleetStatsCollector           *collect.FleetStatsCollector
	activityCollector             *collect.ActivityCollector
	repoCostCollector             *collect.RepoCostCollector
	launchCostCollector           *collect.LaunchCostCollector
	lastActionable                atomic.Pointer[github.ActionableResult]
	lastMergeVerdicts             atomic.Pointer[map[string]github.MergeVerdict]
	evalCycles                    uint64
	knowledgeAPI                  *knowledge.KnowledgeAPI
	beadSynth                     *knowledge.BeadSynthesizer
	nousState                     *dashboard.NousState
	rotationMgr                   *rotation.Manager
	questionAutoclose             atomic.Pointer[questionclose.Manager]
	wd                            *watchdog.Reconciler
	onDemandFromPack              map[string]bool
	mentionWebhook                http.Handler
	mentionEvents                 atomic.Pointer[mention.WebhookReceiver]
	mentionStore                  *mention.Store
	mentionPollerCancel           context.CancelFunc
	refreshDashboard              func()
	mutationBoundary              effects.Boundary
	mergeLaneOnce                 sync.Once
	mergeLane                     *mergelane.Lane
	mergeLaneErr                  error
	findingPublisher              *publish.Publisher
	outcomeLedger                 *outcome.Ledger
	heartbeatFleetStats           func() (*int, *int, *int, string)
	heartbeatRepoActivity         func() ([]spoke.RepoActivityWire, string, int, int)
	heartbeatBudgetWindow         func() (*int64, *int64, *bool, string, string)
	heartbeatACMMLevel            func() int
	heartbeatAgents               func(govState governor.State, currentMode string, includeBlockingChecks bool) []spoke.AgentSummary
	dashboardURLForFreshHeartbeat func() string
	leaderboardForHeartbeat       func() []spoke.LeaderboardEntry
	ownerForHeartbeat             func() string
	dashboardURLForHeartbeat      func() string
	dashboardDependencies         func() *dashboard.Dependencies

	// bootGitHub
	appAuthFailure string
	appAuthState   github.AppAuthState

	// bootGovernor
	promptFetcher              promptsrc.Fetcher
	defFetcher                 defsrc.Fetcher
	definitionResolver         *defsrc.Resolver
	repoAgents                 *repoagents.Discoverer // #18491; nil without a GitHub client
	perspectivesResolver       *perspsrc.Resolver
	pendingTokenSeed           []dashboard.TokenSparklineEntry
	pendingFactSeed            []dashboard.FactHistoryEntry
	pendingCostSeed            []dashboard.CostHistoryEntry
	pendingCostRollupSeed      []dashboard.CostDailyRollup
	pendingBudgetWindowSeed    []collect.BudgetWindowEntry
	pendingConvergenceSoakSeed []dashboard.ConvergenceSoakEntry
	pendingTrendSeed           []dashboard.TrendHistoryEntry

	// bootAdvisory
	acmmLevel         int
	githubAppDiag     string
	githubAppState    github.AppAuthState
	githubAppRequired bool
	policyDirPath     string
	projectCtx        crux.ProjectContext
	mutationStats     *effects.Recorder
	// mutationLedgerStats reports the mutation claim ledger's load to
	// /api/health; nil until the mutation boundary is wired.
	mutationLedgerStats func() any

	// bootAgents
	agentMinter crux.AgentMintIssuer

	// bootState
	saved *snapshot.PersistedState

	// bootKnowledge
	gitSyncer           *knowledge.GitSyncer
	knowledgeConnectors *connector.Syncer
	// knowledgeConnectorsMu guards knowledgeConnectors once the dashboard
	// can hot-load it (#18091); startConnectorSyncer is the boot starter
	// reused for a syncer first built after boot.
	knowledgeConnectorsMu sync.Mutex
	startConnectorSyncer  func(ctx context.Context, s *connector.Syncer)
	inboxSvc              *inbox.Service
	knowledgePublish      *connector.Mirror
	promotionScheduler    *knowledge.PromotionScheduler
	quotaAccount          string
	quotaPoolDir          string
	explicitQuotaPoolDir  bool
	// knowledgeAPIFallback records that knowledgeAPI is the file-only API
	// bootKnowledge auto-enables when knowledge.enabled is false, not one
	// built from the configured layers/engine/curator (#9231).
	knowledgeAPIFallback bool
	// knowledgePrimerMu serializes building/publishing the scheduler's kick
	// primer (knowledgePrimerControl) with the async graph-store wiring.
	knowledgePrimerMu sync.Mutex

	// bootSupervision
	quotaReadingPublisher    *rotation.Manager
	linearCredentialResolver func() crux.LinearCredential

	// bootWatchers
	configWatcher *config.Watcher

	// bootProxy
	githubProxy *proxy.GitHubProxy
	// referenceRepos keeps the derived reference-repo state between the
	// boot pass, config reloads and the periodic re-derive
	// (hivecommons/hive#18159); nil until wireReferenceRepos ran.
	referenceRepos *referenceRepoRuntime
	// ownerIdentity is the hive owner's connected GitHub account that
	// write-tier reference repos are written as (hivecommons/hive#18197);
	// created with the proxy, shared with the dashboard's consent routes.
	ownerIdentity *github.OwnerIdentityStore
	// inferenceSink is the one per-agent inference usage ledger; the proxy
	// records into it in-process and the hive callback's usage capability
	// records into it for a sidecar runtime (#14138 stage 4).
	inferenceSink     *tokens.InferenceSink
	inferenceSinkMu   sync.Mutex
	inferenceActivity func() map[string]time.Time

	// bootHeartbeat
	reporterName     string
	processStartedAt time.Time
	hubURL           string

	// bootLanes
	trajLane   *trajectory.Lane
	replanLane *planning.ReplanLane
	retroLane  *retro.Lane
	// advisorDecisions is the knowledge-advisor decision store (#17211),
	// written by the ranking decorator and read by the retro lane; opened
	// once by knowledgeAdvisorDecisions.
	advisorDecisions     *retro.AdvisorDecisionStore
	advisorDecisionsOnce sync.Once

	// matrixIngestSt gates the incremental Matrix ingest pass (#16276),
	// owned by its independent ticker goroutine.
	matrixIngestSt      *matrixIngestState
	matrixIngestStarted bool
	// releaseFeed is the release-feed watcher (#18494), started once by
	// startReleaseFeedWatcher.
	releaseFeed *releasefeed.Watcher
	// gfi is good-first-issue curation state (good_first_issue.*).
	gfi *gfiState
	// firstTimer is first-time contributor welcome state
	// (governor.first_timer_welcome.*).
	firstTimer *firstTimerState
	// rfcCoverage is the triage existing-coverage check state
	// (issues.rfc_existing_check.*).
	rfcCoverage *rfcCoverageState
	// rfcNotify is the RFC lifecycle Discord notice state
	// (notifications.discord.rfc_channel_id).
	rfcNotify *rfcNotifyState

	// reviewEvents queues webhook-triggered review dispatch and reviewWake
	// carries its wakes to the governor loop (hivecommons/hive#11091).
	reviewEvents *eventdispatch.Dispatcher
	reviewWake   chan struct{}
	// verdictWaker turns dispatched review verdicts the relay records into
	// early eval cycles, at most one per governor.webhook_wake_min_gap_s
	// (hivecommons/hive#14705).
	verdictWaker *webhookWaker

	// webhookWaker coalesces cache-invalidating GitHub webhooks into early
	// eval cycles and evalLoop is the pacing block /api/status reports.
	webhookWaker *webhookWaker
	evalLoop     *evalLoopState
	// snapshotPatch applies webhook re-reads to lastActionable so wake
	// cycles plan from a patched snapshot instead of re-listing.
	snapshotPatch *snapshotPatcher

	// sentinelEvents serializes the per-PR sentinel evaluations that
	// `pull_request` webhooks request (#13379).
	sentinelEvents *sentinelEventQueue
	// clankerEvents serializes the clanker-requested policy evaluations that
	// `pull_request` opened/reopened webhooks request (#23935).
	clankerEvents *clankerEventQueue
	// forgeView is the owner/name view over forgeState the automerge lanes
	// read and sweepTrigger their webhook trigger over it (#13377).
	forgeView    *github.ForgeStateView
	sweepTrigger *automerge.SweepTrigger
	// verdictTrigger names pull requests whose review just finished; the
	// merge lanes evaluate them at once (hivecommons/hive#28109).
	verdictTrigger *automerge.SweepTrigger
	// cruxSupervision is the sidecar runtime's child supervisor and probe
	// loop (hivecommons/hive#14138 stage 4); nil in-process.
	cruxSupervision *cruxRuntimeSupervision

	// meetingsQuorum is the Quorum child supervisor
	// (hivecommons/hive#18289); nil when meetings are off.
	meetingsQuorum quorumSupervisor
	// meetingsMgr runs meeting lifecycles over the Quorum child
	// (hivecommons/hive#18290); nil when meetings are off.
	meetingsMgr *meetings.Manager
	// meetingsSched is the meeting scheduler behind the Calendar; nil when
	// meetings are off. The customers sweep reads its events (#18742).
	meetingsSched *schedule.Scheduler
	// mailAllow is the calendar email allowlist; nil when it could not be
	// opened. The customers sweep reads proven emails from it (#18742).
	mailAllow *mailallow.Store
	// customers is the people store behind the Customers section
	// (hivecommons/hive#18742); nil when customers are off. Atomic because
	// a colony.db another process held at boot is attached later, from a
	// background retry (#22690), while the sweeps read it.
	customers atomic.Pointer[customersDashboard]
	// customersEnricher holds the colony providers across enrichment
	// passes (customers.enrichment); built on first use.
	customersEnricher *customersEnricher
	// meetingsLive is the Spektacular live loop (hivecommons/hive#18291).
	meetingsLive *live.Runner
	// meetingsGaps is the unanswered-question gap store, shared by the
	// persona and the dashboard panel (meetings.persona.gaps).
	meetingsGaps *betty.GapStore
	// meetingsInboxSrc lists ended meetings in the inbox (#18293).
	meetingsInboxSrc inbox.Source
}

// deferStack stands in for the `defer` statements that used to sit in
// main(). A phase pushes what it would have deferred; main() defers run()
// once, so everything still fires LIFO when main() returns — a phase's own
// return does not trigger it, and os.Exit still skips it, exactly as before.
type deferStack struct {
	fns []func()
}

// push registers fn to run when main() returns. A nil fn is ignored.
func (d *deferStack) push(fn func()) {
	if fn == nil {
		return
	}
	d.fns = append(d.fns, fn)
}

// run calls the pushed functions last-in first-out, the order `defer` uses.
func (d *deferStack) run() {
	for i := len(d.fns) - 1; i >= 0; i-- {
		d.fns[i]()
	}
}

// evalContext is the context an eval cycle runs with: b.evalCtx, which the
// signal handler cancels before the shutdown hooks run, or b.ctx when the
// boot was assembled without bootConfig (tests).
func (b *boot) evalContext() context.Context {
	if b.evalCtx != nil {
		return b.evalCtx
	}
	return b.ctx
}
