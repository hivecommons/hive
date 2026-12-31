package dashboard

import (
	"bufio"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/agentsmd"
	"github.com/hivecommons/hive/crux/watchdog"
	"github.com/hivecommons/hive/pkg/acmmadvisor"
	"github.com/hivecommons/hive/pkg/advisor"
	"github.com/hivecommons/hive/pkg/checkdrift"
	"github.com/hivecommons/hive/pkg/compliance"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/dashboard/viewlevel"
	"github.com/hivecommons/hive/pkg/dashboard/webstatic"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/hiveadvisor"
	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/lanehealth"
	"github.com/hivecommons/hive/pkg/mailallow"
	"github.com/hivecommons/hive/pkg/maintainernotes"
	"github.com/hivecommons/hive/pkg/planning"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/runtimeobs"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/timeline"
	"github.com/hivecommons/hive/pkg/tokens"
	"github.com/hivecommons/hive/pkg/webassets/kioskcta"
	"github.com/hivecommons/hive/pkg/writeback"
)

//go:embed static
var staticFS embed.FS

func dashboardTimeZoneName() string {
	name := time.Now().Location().String()
	if name == "Local" {
		return ""
	}
	return name
}

const agentSkipAfterFullBroadcastS = 5 * time.Second

const maxSSEClients = 100

// sseDropWarnInterval bounds how often dropped SSE events are logged at WARN.
const sseDropWarnInterval = 5 * time.Minute

const sessionCookieName = "hive_session"

const sessionCookieMaxAge = 30 * 24 * 60 * 60

// terminalAssertionCookieName carries the short-lived, HMAC-signed
// {user,hive,role,exp} assertion the Node proxy verifies as the PRIMARY per-hive
// terminal gate (finding C3 follow-up). It is Path=/terminal-scoped and NOT
// domain-widened to .hive.kubestellar.io (unlike the hub-wide hive_hub_user
// cookie), so the browser only ever sends it to THIS hive's own terminal path.
const terminalAssertionCookieName = "hive_terminal_assertion"

const terminalHandoffCodeParam = "code"

// proxyAuthHeader is the proof-of-proxy header the hub's auth-check injects
// (value = this hive's dashboard token) so a hub-proxied spoke can verify a
// request actually transited the hub nginx rather than being forged on the pod
// network. See authenticate() (F2). Must match the hub's constant.
const proxyAuthHeader = "X-Hive-Proxy-Auth"

// ownerRoleVerifiedHeader is a server-only request marker set by authenticate
// when the owner role came from a trusted source, not an inbound client header.
const ownerRoleVerifiedHeader = "X-Hive-Owner-Role-Verified"

func isOwnerRole(role string) bool {
	return strings.EqualFold(strings.TrimSpace(role), config.RoleOwner)
}

// proxyProofRequired controls F2 enforcement strictness. Default true =
// fail-closed: a request with no X-Hive-Proxy-Auth proof header (or a wrong
// one) is rejected even if it carries X-Hive-User/X-Hive-Role identity.
// A WRONG proof header is ALWAYS rejected regardless of this setting.
var proxyProofRequired = true

// staleDropStarvationThreshold bounds consecutive stale-snapshot drops (no
// publish between): the build that would be the Nth consecutive drop is
// published anyway, logged at Warn, so sustained mutation churn cannot
// starve consumers. The counter resets on every publish.
const staleDropStarvationThreshold = 5

// etagEvictionWindow keeps eviction baselines at least etagEvictionWindowSpan
// apart. The warning compares against the older baseline, so every probe in a
// window sees the same verdict regardless of how many pollers read it.
type etagEvictionWindow struct {
	mu         sync.Mutex
	cur, older int64
	curAt      time.Time
	hasOlder   bool
}

const etagEvictionWindowSpan = 5 * time.Minute

func (w *etagEvictionWindow) baseline(evictions int64, now time.Time) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.curAt.IsZero() {
		w.cur, w.curAt = evictions, now
		return evictions
	}
	if now.Sub(w.curAt) >= etagEvictionWindowSpan {
		w.older, w.hasOlder = w.cur, true
		w.cur, w.curAt = evictions, now
	}
	if w.hasOlder {
		return w.older
	}
	return w.cur
}

type Server struct {
	// etagEvictions tracks cache evictions across deep-health probes so the
	// check can tell a cache that keeps evicting from one that merely filled
	// once, without one probe hiding the signal from the next.
	etagEvictions etagEvictionWindow

	nativeQueueTracker  nativeQueueTrackerRuntime
	ask                 askRuntime         // Ask AI help asker, built on first use (#19183)
	buzzsaw             buzzsawRuntime     // Buzzsaw CI panel cache (#24523)
	consoleDiag         consoleDiagRuntime // contributor console diagnostics store, opened on first use (#22612)
	integration         integrationRuntime
	webhookSigWarnMu    sync.Mutex     // guards webhookSigWarnAt
	webhookSigWarnAt    time.Time      // last WARN for a bad webhook signature (#22759)
	webhookNoSecretOnce sync.Once      // warn once per process about a missing webhook secret (#13666)
	prGateOnce          sync.Once      // builds the PR gate on first use (#19038)
	prGate              *github.PRGate // nil until built, and when no GitHub client is configured
	githubReach         atomic.Pointer[github.ReachabilityTracker]
	webhookRelaySeen    webhookRelayReplayCache // hub-relayed delivery IDs already accepted (#17911)

	// filedForHelpReleases maps owner/repo#N (lower case) to when a
	// maintainer released that issue to its filer from the dashboard
	// (api_repo_item_release_filed_for_help.go, hivecommons/hive#24141).
	filedForHelpReleases sync.Map

	feedbackRefreshBackoff feedbackBackoff

	// agentRoutes is the effective backend and model of each enabled agent,
	// read once per request for gateway pricing (#20934).
	agentRoutes atomic.Pointer[agentRoutesSnapshot]

	// taskWF is the task workflow runner, tokens and hook rate limiter
	// (api_task_workflows.go, hivecommons/hive#20642). Empty while
	// workflow.tasks.enabled is off, and every task workflow route 404s.
	taskWF taskWorkflowsState

	// forgeProbe caches the github_auth token probe so a dead forge host
	// cannot hold HealthSummary past forgeProbeBudget (health_forge_probe.go).
	forgeProbe forgeProbeState

	// forgejoKeys holds the served forgejo.integration key list and its rate
	// limiter (forgejo_key_list.go, #19996).
	forgejoKeys forgejoKeyListState

	// mergeTrains remembers the trains between tracker builds: the hourly
	// "merge train stalled" activity-log line per train and each member's
	// first estimate (stage_tracker_merge_train.go).
	mergeTrains mergeTrainMemory

	// chatGroundedInflight caps concurrent grounded chat turns
	// (api_chat_grounded.go); created lazily by chatGroundedSlots.
	chatGroundedOnce     sync.Once
	chatGroundedInflight chan struct{}
	// chatConfigProposals holds pending chat config proposals (#19978).
	// In memory only: a restart drops them.
	chatConfigProposals chatConfigProposalStore

	// matrix is the dashboard.matrix line source (matrix_source.go); nil
	// until MatrixObserver is called with an active config.
	matrixMu    sync.Mutex
	matrix      *matrixSource
	matrixNudge stageTrackerNudger

	// knowledgeConnectorsRTMu guards deps.KnowledgeConnectors, which a
	// dashboard connector edit can swap at runtime (#18091).
	knowledgeConnectorsRTMu sync.RWMutex

	port         int
	authToken    string
	sweepMu      sync.RWMutex
	sweepCadence map[string]sweepCadence
	statusMu     sync.RWMutex
	status       *StatusPayload
	// laneHealth is the provider lane-health latch (lane_health.go,
	// hivecommons/hive#29294): the per-lane degraded verdicts the standby
	// failover trigger and the status rows read. Built lazily by
	// laneHealthMonitor.
	laneHealthMu sync.Mutex
	laneHealth   *lanehealth.Monitor
	// flowBalance is the auto-balancer's in-memory last-suggestion state
	// (flow_balance.go, hivecommons/hive#22459). Deliberately not persisted.
	flowBalance flowBalanceState
	sseClients  map[chan []byte]struct{}
	sseMu       sync.Mutex
	sseDropped  int       // events dropped since the last summary warning; guarded by sseMu
	sseDropWarn time.Time // last summary warning; guarded by sseMu
	// agentActivityDebounce guards the sub-second debounce for activity-driven
	// agent-status broadcasts (hivecommons/hive#22386).
	agentActivityDebounce *time.Timer
	logger                *slog.Logger
	mux                   *http.ServeMux
	deps                  *Dependencies

	// benchmarksPub is the hourly hivecommons/benchmarks publisher state
	// (api_benchmarks.go), built lazily by benchmarks().
	benchmarksOnce sync.Once
	benchmarksPub  *benchmarksPublisher

	// stageStore is the stage-label memory /api/stage-tracker reads; nil
	// means the process-wide stagelabels.Shared(). Tests inject one.
	stageStore *stagelabels.Store
	// presenceLookup overrides the contribute hub as the tracker's author
	// presence source for 072 rows (stage_tracker_adoption.go); tests only.
	presenceLookup func(login string) (automerge.ContributorPresence, bool)
	// fixWorkLookup overrides the contribute hub as the tracker's fix-queue
	// source for the rework-pickup signal (stage_tracker_rework.go); tests only.
	fixWorkLookup func(login, repo string, number int) (StageTrackerFixWork, bool)
	// sweepState overrides the automerge lanes' live sweep state for the
	// tracker's merge-gate rows (stage_tracker_merge_gate.go); tests only.
	sweepState func() automerge.SweepState
	// adoptNowWait / rerouteAfterFunc let tests shorten the Adopt now
	// sweep wait and run the reroute pickup timer by hand
	// (api_repo_item_decision_reroute.go); zero/nil use the real clock.
	adoptNowWait     time.Duration
	rerouteAfterFunc func(time.Duration, func())
	// adoptWorkflowFence remembers the PR heads whose files the decision
	// endpoint found to edit fenced files, so the row stops
	// offering Adopt now there (adopt_workflow_fence.go).
	adoptWorkflowFence adoptWorkflowFenceCache
	// rerouteCandidates overrides the contribute hub as the tracker's
	// online-clanker source for the Reroute submenu; tests only.
	rerouteCandidates func(author string) []RerouteCandidate
	// mergeAttempts overrides the process-wide merge-attempt registry for
	// the tracker's "Merging" rows (stage_tracker_merge_gate.go); tests only.
	mergeAttempts func() []github.MergeAttempt
	// stageTrackerCache is the last /api/stage-tracker payload, served until its TTL lapses (stage_tracker_build.go).
	stageTrackerCache   stageTrackerCache
	stageTrackerCacheMu sync.Mutex
	savedBoard          stageTrackerBoardStore // stage_tracker_saved_board.go
	workFlow            throughputFlowCaches   // GET /api/work-flow and /api/flow-charts answers (flow_chart.go)
	// prMergeOperators remembers who requested a direct merge until the pr_merged
	// audit line (pr_transition_hook.go), which precedes the repo_item_decision_merge
	// entry that names the operator.
	prMergeOperatorMu sync.Mutex
	prMergeOperators  map[string]prMergeOperatorNote
	// stageTrackerBuild is the one rebuild in flight, nil when none; it is
	// guarded by stageTrackerCacheMu, which is never held across the build.
	stageTrackerBuild *stageTrackerBuild
	// stageTrackerGen counts invalidations so a build can tell whether the
	// status it rendered was superseded while it ran.
	stageTrackerGen uint64
	// stageTrackerBuildFn replaces buildStageTracker in tests that need a
	// build they can hold open; nil in production.
	stageTrackerBuildFn func(status *StatusPayload, store *stagelabels.Store, now time.Time) StageTrackerResponse
	// stageTrackerLinks memoises the issue lookups that title the tracker's
	// untitled links across rebuilds (stage_tracker_links.go).
	stageTrackerLinks stageTrackerLinkMemo
	// evidenceHB is the background-refreshed evidence aggregate the hub
	// heartbeat reads (evidence_heartbeat.go); zero value is ready to use.
	evidenceHB evidenceHeartbeatCache
	// repoHealth serves GET /api/repos/{owner}/{repo}/health
	// (api_repo_health.go); zero value reports search as disabled.
	repoHealth repoHealthSource
	// stageTrackerServed flips once /api/stage-tracker has been built; it
	// gates the SSE nudge UpdateStatusIfFresh sends after a publish.
	stageTrackerServed bool
	// stageTrackerNudge coalesces the SSE nudges to one per ~2s.
	stageTrackerNudge stageTrackerNudger
	// webhookRefresh re-reads the PR or issue a GitHub webhook named and
	// patches its tracker row (webhook_tracker_refresh.go); built lazily.
	webhookRefresh     *webhookTrackerRefresher
	webhookRefreshOnce sync.Once
	// webhookPatches remembers the webhook re-reads applied to the status
	// snapshot so UpdateStatusIfFresh can re-apply them to a snapshot the
	// governor built from an older enumeration (webhook_tracker_refresh.go).
	// Guarded by statusMu.
	webhookPatches map[string]webhookPatchEntry
	// closedSweep is the tracker's closed-item backstop
	// (stage_tracker_closed_sweep.go).
	closedSweep closedSweepState
	// residentHolds are the resident fixer's kicks being sent or running
	// (resident_fix_hold.go, hivecommons/hive#26253). residentProcessHook
	// replaces the runtime's view of an agent in tests.
	residentHolds residentFixHolds
	// fixerDiffs counts where whoIsFixing and a caller's own check disagree
	// (fixer_authority_compare.go).
	fixerDiffs             fixerComparison
	residentProcessHook    func(agent string) *crux.Process
	sidebar                interface{}
	sidebarMu              sync.RWMutex
	actionsJWKSMu          sync.Mutex
	actionsJWKSUntil       time.Time
	actionsJWKSLastRefetch time.Time
	actionsJWKSKeys        map[string]interface{}
	// Built on first use: the record of merged PRs (merged_ledger.go) and the title bar's history (flow_history.go).
	merged     *MergedLedger
	mergedOnce sync.Once
	flow       flowHistoryOnce
	// flowUpgrade is the Flow panel's reading of the running build against
	// its target, rebuilt at most once a minute (flow_upgrade.go,
	// hivecommons/hive#28744).
	flowUpgrade flowUpgradeCache
	// clanker is the clanker MTTR / rework ledger (clanker_resolution.go,
	// hivecommons/hive#20604); built lazily by clankerLedger.
	clanker     *clankerLedger
	clankerOnce sync.Once
	// clankerModeState is the clanker-requested policy's mode-entry state
	// (clanker_mode_entries.go, hivecommons/hive#23935); built lazily by
	// ClankerModeEntries.
	clankerModeState *clankerModeEntries
	clankerModeOnce  sync.Once
	// clankerLaneStore is the claim registry behind the generic role-work
	// surface (api_clanker_role_work.go, hivecommons/hive#25060), backed by
	// the durable lane claim ledger; built lazily by clankerLaneClaims.
	clankerLaneStore *clankerLaneClaimStore
	clankerLaneOnce  sync.Once
	// rotation is the contributor round-robin's turn-keeper, built on first
	// use (contributor_rotation.go, hivecommons/hive#26265).
	rotation     *contributorRotation
	rotationOnce sync.Once
	// roleTurnStore is the durable record of Clanker-run role turns the
	// governor's cadence is decided from (role_cadence.go,
	// hivecommons/hive#26195). Loaded on first use.
	roleTurnStore *roleTurnStore
	roleTurnOnce  sync.Once
	// repoVisitStore is the durable record of each managed repository's
	// last producer visit, recorded from producer-class role-turn reports
	// (repo_visits.go, hivecommons/hive#28769). Loaded on first use.
	repoVisitStore *repoVisitStore
	repoVisitOnce  sync.Once
	// externalWorkerPresence is the in-memory, TTL-bounded registry behind
	// POST/GET /api/contribute/worker-presence (api_external_worker_presence.go).
	// It is DISPLAY ONLY: no path reads it as a relay, a claim or liveness.
	// Built lazily by workerPresence().
	externalWorkerPresenceStore *externalWorkerPresenceStore
	externalWorkerPresenceOnce  sync.Once
	// recentlyClosed is the in-memory list behind
	// StageTrackerResponse.RecentlyClosed (stage_tracker_recently_closed.go).
	recentlyClosedMu sync.Mutex
	recentlyClosed   []StageTrackerClosed

	// startedAt marks process start, used by /api/livez to bound the
	// startup-grace window before the first heartbeat has to have succeeded.
	startedAt time.Time

	agentPipelines    map[string]map[string]bool
	agentHooks        map[string]map[string][]any
	pipelineMu        sync.RWMutex
	hooksMu           sync.RWMutex
	knowledgeMu       sync.Mutex
	levelMu           sync.Mutex
	restartMu         sync.Mutex // serializes concurrent agent restart operations
	advisorWriteMu    sync.Mutex // serializes advisor edits so a rollback cannot undo a concurrent edit
	gatewayHealthOnce sync.Once
	gatewayHealth     *serverGatewayHealthStore

	// agentConfigMu serialises the agent config section writers. Each holds it
	// from its first read of the current values through mutation and save,
	// so two writes cannot interleave. Lock order: agentConfigMu, then the
	// config's saveMu (#19788).
	agentConfigMu sync.Mutex

	acmmEvalMu       sync.RWMutex
	acmmIssueMu      sync.Mutex
	acmmEvalCache    *ACMMEvaluation
	acmmEvalCachedAt time.Time

	// Operator-initiated repository rescan (POST /api/repos/rescan). The
	// mutex guards all three: repoRescanInFlight collapses concurrent
	// presses onto one GitHub sweep, repoRescanAt is the debounce clock, and
	// repoRescanLast is the latest attempt: the GET endpoint's answer (status
	// rescanned, or failed with an Error and zero counts), and the counts a
	// debounced/in-flight caller is answered with so the UI never has to
	// render an empty result.
	repoRescanMu       sync.Mutex
	repoRescanInFlight bool
	repoRescanAt       time.Time
	repoRescanLast     ReposRescanResult
	repoHoldPermMu     sync.Mutex
	repoHoldPermCache  map[string]repoHoldPermissionCacheEntry
	// maintainerNotes is the per-item note store /api/notes serves; nil
	// means the process-wide maintainernotes.Default().
	maintainerNotes *maintainernotes.Store
	// maintainerNotesSeq numbers the `maintainer-notes` SSE frames.
	maintainerNotesSeq atomic.Uint64
	// delegatedJobs tracks "Let hive decide" jobs by repo#number
	// (api_repo_item_decide_delegated.go).
	delegatedJobs delegatedDecisionJobs
	// reviewQuestionAuto is the reviewer-question auto-decide sweep's
	// pacing and once-per-head ledger (review_question_autodecide.go).
	reviewQuestionAuto reviewQuestionAutodecide
	// stallFallbackMu guards stallFallbackRunning/LastAt, the pacing of the
	// stall-budget sweep (stage_tracker_stall_fallback.go).
	stallFallbackMu      sync.Mutex
	stallFallbackRunning bool
	stallFallbackLastAt  time.Time
	// operatorActionStore is the owner row-action ledger behind the
	// activity monitor's ✓ badge (operator_actions.go), opened on first use.
	operatorActionStore            *operatorActionStore
	operatorActionsOnce            sync.Once
	starStoreInst, noticeStoreInst *starStore
	starsOnce, noticesOnce         sync.Once
	// acmmLinearBaseURL overrides the Linear GraphQL endpoint the ACMM
	// "Open Issue" path posts issueCreate to. Empty = production; tests
	// point it at an httptest server.
	acmmLinearBaseURL string

	// snapshotDir overrides the directory handleSnapshotPage/buildSnapshot
	// read and write snapshot-{mode}.html under (#5235). Empty = production
	// default "/data/snapshots"; tests point it at t.TempDir() so the
	// stale-threshold rebuild decision can be exercised against real mtimes
	// without touching the host filesystem. Read via s.snapshotDirOrDefault().
	snapshotDir string
	// contributorsDir overrides the durable contributor state directory. Empty
	// derives from the configured data directory roots (normally /data).
	contributorsDir string
	// buildSnapshotFn, if non-nil, replaces the Node builder invocation in
	// buildSnapshot (#5235) — the same nil-in-production hook convention as
	// pkg/hub's afterGenerationsReadAttempt (#5080). Production leaves this
	// nil, in which case buildSnapshot runs the real `node
	// build-snapshot.mjs` subprocess; tests set it to a fake that writes a
	// fixture file instead, so the CSP-stamping/rewrite pipeline in
	// handleSnapshotPage can be exercised without a Node toolchain on the
	// test host.
	buildSnapshotFn func(s *Server, outputFile, mode string)

	// captureFullLogFn, if non-nil, replaces AgentMgr.CaptureFullLog for
	// handleAgentFullLog tests so handler success paths can be exercised without
	// a live tmux pane.
	captureFullLogFn func(name string) (string, error)

	// jobTerminal holds the test seams for the sandbox.runtime: job
	// terminal (job_terminal.go); zero values take in-cluster defaults.
	jobTerminal jobTerminalDeps

	// Sparkline histories, all backed by the generic timeSeries ring buffer
	// (see timeseries.go). Lazily constructed via the tokenSeries()/factSeries()
	// /costSeries() accessors so the zero-value Server needs no constructor
	// change. Each keeps its own typed entry struct and JSON contract, so the
	// unification is internal — on-disk files and /api/* endpoints are unchanged.
	histOnce  sync.Once
	tokenHist *collect.TimeSeries[TokenSparklineEntry]
	factHist  *collect.TimeSeries[FactHistoryEntry]
	costHist  *collect.TimeSeries[CostHistoryEntry]
	// costRollup holds per-UTC-day spend folded out of costHist so the Cost
	// section can reach beyond the ring's ~30 days (see cost_rollup.go).
	costRollupMu sync.Mutex
	costRollup   map[string]CostDailyRollup
	// budgetWindowHist records one row per CLOSED budget window (#4298). Lazily
	// built like the sparkline rings so a zero-value Server works in tests.
	budgetWindowOnce sync.Once
	budgetWindowHist *collect.BudgetWindowTracker
	// posture is the compliance posture-check runner and its history
	// (hivecommons/hive#11079). Lazily built like the rings above.
	postureOnce sync.Once
	posture     *compliance.PostureRunner
	// attestations is the compliance owner-attestation store
	// (hivecommons/hive#11081). Lazily opened like the posture runner.
	attestOnce   sync.Once
	attestations *compliance.AttestationStore

	// convergenceModeTrk captures one (mode, generation) pair per enrolled
	// eval pass and detects transitions (#4263). convergenceSoakTrk records the
	// bounded per-pass soak telemetry. Both lazily built like the rings above.
	convergenceModeOnce sync.Once
	convergenceModeTrk  *convergenceModeTracker
	convergenceSoakOnce sync.Once
	convergenceSoakTrk  *convergenceSoakTracker
	mutationStats       func() interface{}

	// lastFullBroadcast is guarded by statusMu (set/read alongside s.status).
	lastFullBroadcast time.Time
	// lastAgentRunnersSig is the doctor and Clanker-run agent set last sent in
	// an agent-status frame. Guarded by statusMu.
	lastAgentRunnersSig string

	// statusSeq / statusMutationEpoch power the stale-snapshot guard (#4348).
	// statusSeq increments on every published full snapshot and travels in the
	// payload so the frontend can drop out-of-order status responses.
	// statusMutationEpoch increments on every state mutation; a snapshot
	// rebuild that STARTED before the latest mutation is dropped at publish
	// time, so no published snapshot can revert a mutation the operator has
	// already been told succeeded. Both guarded by statusMu.
	statusSeq           uint64
	statusMutationEpoch uint64
	// statusStaleDrops counts snapshots UpdateStatusIfFresh refused because
	// a mutation landed mid-build. Published on the payload so a dashboard
	// whose snapshot stops advancing shows whether the guard is the reason.
	statusStaleDrops uint64
	// statusConsecutiveStaleDrops resets on every publish; reaching
	// staleDropStarvationThreshold means publishing is starved.
	statusConsecutiveStaleDrops uint64

	// fact/cost histories were migrated to the generic timeSeries store (#2041);
	// the trend history (#2039) remains a dedicated buffer for now.
	trendHistoryMu sync.RWMutex
	trendHistory   []TrendHistoryEntry

	advisoryMu     sync.RWMutex
	advisoryDigest any

	// stdioBuildMu guards lastSeenStdio and lastSeenStdioAt (#12318).
	stdioBuildMu    sync.RWMutex
	lastSeenStdio   string
	lastSeenStdioAt time.Time
	// advisoryLastPostedAt / advisoryLastFindings / advisoryLastError record the
	// outcome of the most recent advisory-digest post ATTEMPT, so the heartbeat
	// builder can report it to the hub and a hive whose digest has quietly gone
	// stale (working App, advisory agents, but the digest stopped updating)
	// becomes visible in My Hives instead of needing a per-hive log sweep.
	//
	// advisoryLastPostedAt stays zero until the spoke SUCCESSFULLY posts a
	// digest at least once. That zero is what makes "this hive is not in the
	// advisory-posting business" (pure PR/merge mode, no advisory agents — it
	// never reaches the post path) indistinguishable on the wire from "old
	// spoke": both report an empty timestamp, which the hub must read as UNKNOWN
	// and never as a stale alarm. Only a hive that HAS posted at least once, and
	// then stopped, can trip the hub's staleness gate.
	//
	// advisoryLastError holds the log-safe error string from the most recent
	// FAILED post attempt (403 issues:write, rate limit, auth failure), or "" on
	// success. It is set from the same error the spoke already logs, so it never
	// carries key material.
	advisoryLastPostedAt time.Time
	advisoryLastFindings int
	// advisoryLastOverflow is how many findings the top-N cap held BACK from the
	// digest that was last posted (0 when nothing was capped). It rides to the
	// hub alongside the finding count so My Hives can say "12 findings (top 10)"
	// rather than implying the ten shown are all there are.
	advisoryLastOverflow int
	advisoryLastError    string

	// decomposeKickerOverride is a test-only seam for the Phase 4 plan-from-issue
	// decompose handoff; production leaves it nil and uses deps.AgentMgr.
	decomposeKickerOverride planning.DecomposeKicker

	deviceFlowMu    sync.Mutex
	deviceFlowState *github.DeviceFlowState
	// deviceFlowID binds the in-progress device flow to the caller who started
	// it: /start returns it, /poll must present it (both routes are public, and
	// the session cookie is minted on the poll response — without this secret
	// any anonymous poller could race the operator and steal the session).
	deviceFlowID string

	// forgeOAuthFlows holds the pending GitLab/Gitea sign-in states
	// (api_forge_oauth.go, hivecommons/hive#22087), the authorization-code
	// analogue of the device flow above: the start route mints a single-use
	// state, the public callback must present it, and each entry expires on
	// its own so an abandoned browser cannot grow the map.
	forgeOAuthMu    sync.Mutex
	forgeOAuthFlows map[string]forgeOAuthFlow

	// ownerIdentityFlow is the in-progress consent for the hive owner's
	// GitHub identity (hivecommons/hive#18197, api_github_owner_identity.go);
	// separate from the login device flow above because it asks for a scope
	// and persists a token, which login never does.
	ownerIdentityFlowMu sync.Mutex
	ownerIdentityFlow   *ownerIdentityFlow

	// PAT rotation (hivecommons/hive#19633, api_github_token.go) runs under
	// githubConfigMu, the same lock PUT /api/config/github and installation
	// discovery take, so it cannot interleave with an App setup. These two
	// fields are guarded by it: githubTokenVerified is the last token this
	// process verified (fingerprint, login, when; never the token) and
	// githubTokenRejectedAt is when a candidate token last failed
	// verification, which starts the cooldown on further attempts.
	// githubTokenNow is a test clock; nil means time.Now.
	githubTokenVerified   *githubTokenVerification
	githubTokenRejectedAt time.Time
	githubTokenNow        func() time.Time

	// userSessions maps a random opaque session id (stored in the client's
	// hive_session cookie on direct-route spokes) to the authenticated user.
	// This replaces the previous single shared s.authToken cookie so two
	// different people get two distinct sessions and each sees THEMSELVES.
	sessionMu    sync.RWMutex
	userSessions map[string]*userSession
	// sessionStorePath, when non-empty, persists userSessions across restarts
	// (see EnableSessionPersistence). Guarded by sessionMu.
	sessionStorePath string
	// githubLinkRevokes is the owner's GitHub login link revocation list
	// (github_link.go, #19992).
	githubLinkRevokes githubLinkRevocations

	// Sessions (api_sessions.go): lazily opened metadata store and the mutex
	// serialising create/resume so the per-spoke and per-user caps hold.
	sessionsOnce sync.Once
	sessionStore *sessionStore
	sessionsMu   sync.Mutex
	// sessionsPreparing holds the ids whose background start is in flight in
	// THIS process; a `preparing` record without one is left over from a
	// restart and is marked failed on the next reconcile. Guarded by sessionsMu.
	sessionsPreparing map[string]bool
	// sessionUnknownSince holds when each running session's probe started
	// failing as unknown; past sessionUnknownGrace it counts as gone
	// (api_sessions.go). Guarded by sessionsMu.
	sessionUnknownSince map[string]time.Time
	// sessionSeeds holds Inbox seeds parked for sessions being created; the
	// background start delivers each once its session is running
	// (api_sessions_seed.go). Guarded by sessionsMu.
	sessionSeeds map[string]*sessionSeed
	// sessionPublishing holds the ids with a publish in flight
	// (api_sessions_publish.go), so a double click cannot file twice.
	// Guarded by sessionsMu.
	sessionPublishing map[string]bool
	// sessionPublishAttempts holds the outcome of each publish-request
	// attempt by "<session id>/<attempt id>", so a dashboard whose response
	// was lost can read what that attempt did without publishing again
	// (api_sessions_publish_attempt.go, #23691). Guarded by sessionsMu.
	sessionPublishAttempts map[string]*sessionPublishAttempt
	// sessionPublishGH overrides the GitHub writer of the publish action
	// (tests); nil means deps.GHClient.
	sessionPublishGH sessionPublishClient
	// sessionAttaches are the live terminal websockets of user sessions
	// (presence and the keyboard lease, api_sessions_keyboard.go); keyed by
	// attach id, guarded by sessionAttachMu.
	sessionAttachMu  sync.Mutex
	sessionAttaches  map[string]*sessionAttach
	sessionAttachSeq uint64
	// sessionQueues holds the per-session Send queues and their workers
	// (api_sessions_queue.go); guarded by sessionQueuesMu.
	sessionQueuesMu sync.Mutex
	sessionQueues   map[string]*sessionQueue
	// sessionTurns tracks which sessions were last seen mid-turn and since
	// when, for the self-upgrade drain (api_sessions_midturn.go, #24513);
	// guarded by sessionTurnsMu.
	sessionTurnsMu sync.Mutex
	sessionTurns   map[string]sessionTurn
	// sessionQueueTiming overrides the workers' pacing (tests); zero = defaults.
	sessionQueueTiming sessionQueuePacing
	// sessionStartups holds the startup auto-answer state of running sessions
	// (api_sessions_autostart.go); guarded by sessionStartupMu, a leaf lock.
	sessionStartupMu sync.Mutex
	sessionStartups  map[string]*sessionStartup
	// sessionAutostartTiming overrides the auto-answer's pacing (tests).
	sessionAutostartTiming sessionAutostartPacing
	terminalHandoffMu      sync.Mutex
	terminalHandoffs       map[string]terminalHandoff

	claudeOAuthFlow claudeOAuthFlow

	copilotAuthFlow copilotAuthFlow

	// openRouterStateStore holds in-progress OpenRouter "scan-to-fund" PKCE
	// flows (single-use state → verifier/hive/model). Lazily initialized via
	// openRouterState() so the zero-value Server needs no constructor change.
	openRouterStateOnce sync.Once
	openRouterFlows     OpenRouterFlowStore

	// Linear agent integration (RFC #4492 Part 2): lazily-built service
	// bundling the install store, control-plane client, webhook receiver, and
	// session responder. See api_linear_agent.go.
	linearAgentOnce sync.Once
	linearAgentSvc  LinearAgentGateway

	// meetingsActions is the queue of drafts people asked the meeting
	// persona for (hivecommons/hive#18406); nil while meetings are off.
	meetingsActions atomic.Pointer[meetingsActionsHolder]
	// hiveNewsModel resolves the model Hive News words its stories with
	// (SetHiveNewsModel, hivecommons/hive#28898); nil keeps the plain words.
	hiveNewsModel atomic.Pointer[HiveNewsModel]
	// meetingsGaps is the persona's unanswered-question store behind the
	// Meetings panel (meetings.persona.gaps); nil while it is off.
	meetingsGaps atomic.Pointer[meetingsGapsHolder]
	// meetings is the meetings feature (hivecommons/hive#18292); nil
	// holder or service while meetings are off.
	meetings atomic.Pointer[meetingsHolder]
	// meetingsSchedule is the meeting scheduler behind the Calendar
	// section (hivecommons/hive#18394); nil while meetings are off.
	meetingsSchedule atomic.Pointer[meetingsScheduleHolder]
	// customers is the people store behind the Customers section
	// (hivecommons/hive#18742); nil while customers are off.
	customers atomic.Pointer[customersHolder]
	// meetingsAttendee is Settings, Meeting attendee: the boot persona,
	// the TTS service and the email-in data (hivecommons/hive#18396).
	meetingsAttendee meetingsAttendeeState
	// mailAllow is the email allowlist behind the hive-mx email-in endpoints
	// (hivecommons/hive#18395, api_meetings_email.go); nil until wired.
	mailAllow atomic.Pointer[mailallow.Store]

	audit *AuditLog
	// mergePolicyHistory caches the config_auto_merge change history the
	// scheduler's merge-policy kick seam reads (merge_policy_history.go).
	mergePolicyHistory mergePolicyHistoryCache

	// advisorRecords holds the advisor lane's review records (#9722); nil
	// until the composition root wires a store. advisorStatus reports whether
	// the advisor actually reviews a named agent and why not when it does not
	// (unsupported backend, not enabled). See api_advisor.go.
	advisorRecords *advisor.Store
	advisorStatus  func(agent string) (bool, string)

	// portfolioSearch is the search backend GET /api/search reads (#14637);
	// nil until the indexer starts. See api_search.go.
	portfolioSearch searchBackendState

	// presenceEngagedAt maps a username to the last time their browser
	// reported ENGAGED presence (tab visible + recent input; see presence.go).
	// Lazily initialized under presenceMu, freshness-pruned on read.
	presenceMu        sync.Mutex
	presenceEngagedAt map[string]time.Time

	// promptHistory stores the fully-expanded kick prompts delivered to each
	// agent, so an owner can review what their agents were actually told.
	promptHistory *PromptHistory

	versionMu           sync.RWMutex
	cachedLatestHash    string
	cachedLatestMessage string
	cachedLatestAt      time.Time
	commitBehindCache   map[string]int
	// commitBehindFailedAt remembers when a compare for a base...head pair
	// last FAILED, so the status builder does not retry it on every tick
	// (#7430: ~1/s against an exhausted quota). Guarded by versionMu.
	commitBehindFailedAt map[string]time.Time
	// hubUpgradePolicy is the hub's upgrade posture for this spoke as last
	// delivered on the heartbeat (#7262); nil until the first beat carrying
	// one, or forever on a spoke the hub does not manage. Guarded by versionMu.
	hubUpgradePolicy   *spoke.HeartbeatUpgradePolicy
	hubUpgradePolicyAt time.Time
	// upgradeDrain reports the live self-upgrade drain latch (cmd/hive's
	// selfUpgradeDrain) so /api/status can show the countdown and the agents
	// holding it (#14856). Guarded by versionMu; nil when not installed.
	upgradeDrain upgradeDrainSource
	// upgradeAnnounce is the announced/restarting roll record (#15788);
	// see upgrade_announce.go. Zero value is usable.
	upgradeAnnounce upgradeAnnounceStore
	// startupPhase names the boot phase the process is in while s.status is
	// still nil, so a dashboard reconnecting onto a fresh pod can show
	// "starting: <phase>" instead of a bare spinner (#15788).
	startupPhase atomic.Value
	// hubPushedDashboardURL is the vanity dashboard URL the hub last delivered
	// on a heartbeat (#7451). Non-empty means the hub owns hub.dashboard_url:
	// an operator edit would be reverted by the next push, and until then a
	// wrong value feeds the OAuth callback origin. Guarded by versionMu.
	hubPushedDashboardURL string

	contributeHub *ContributeWSHub
	// contributorWaitsStore is the contributor waiting list (#25003), created
	// on first use by contributorWaits.
	contributorWaitsMu    sync.Mutex
	contributorWaitsStore *contributorWaitStore
	// stageRunner is the Spektacular stage runner (hivecommons/hive#8303),
	// installed at boot and rewired on config change (#9172); nil when
	// runs.spektacular.enabled is off.
	stageRunner     StageRunner
	stageRunnerMu   sync.Mutex
	stageExecutor   StageExecutor
	stageExecutorMu sync.Mutex
	// planCheckpointApproveMu serializes a plan checkpoint's approve, lease
	// advance and rollback so a concurrent approval refused by the generation
	// fence cannot roll back the plan another approval already advanced
	// (hivecommons/hive#10119).
	planCheckpointApproveMu sync.Mutex

	spektacularMu     sync.RWMutex
	spektacularStatus *FrontendSpektacular

	// spektacularReconfigureFn rewires runner/executor/probe from the live
	// config (#9172); spektacularReconfPending marks a deferred apply the
	// cleanup loop retries. Guarded by spektacularReconfMu.
	spektacularReconfMu      sync.Mutex
	spektacularReconfigureFn func() bool
	spektacularReconfPending bool

	// contributeMetrics holds the persistent hourly time-series behind the
	// Operations + Leaderboard sparklines (queue depth, tasks/hour, fleet size,
	// per-user completions). Lazily built via contributeMetricsStore() so the
	// zero-value Server needs no constructor change; the rollup goroutine is
	// started by StartContributeMetrics(ctx). See contribute_metrics.go.
	contributeMetricsOnce sync.Once
	contributeMetrics     *metricsStore

	// contributePRLink is the live, best-effort PR→issue link projection behind the
	// Operations triage view + queue PR badges (#2612 part c). It memoises "does a
	// Fixes/Closes PR exist for owner/repo#number, open or merged?" behind a short
	// TTL over the hive's existing GitHub client — NO new persistent store. Lazily
	// built via contributePRLinkResolver(); see contribute_prlink.go.
	contributePRLinkOnce sync.Once
	contributePRLink     *prLinkResolver

	inferenceMu        sync.RWMutex
	inferenceEndpoints map[string][]string // backend id → list of base URLs

	// cliModels caches best-effort runtime model discovery for the CLI
	// backends (copilot/claude/gemini/goose/codex/agy), each with its own discovery
	// source and static fallback. See cli_models.go.
	cliModels *cliModelCache
	// copilotLogin remembers which GitHub account the current Copilot token
	// resolves to, so a rejected probe can name it without a /user round trip
	// per 30 s re-probe. Zero value ready. See copilotTokenLogin.
	copilotLogin copilotLoginCache
	// accountIDs caches the signed-in account identities (#20897) shown to
	// write-access viewers. Zero value ready. See account_identity.go.
	accountIDs accountIdentityCache
	// copilotSeat remembers the most recent seat-verification verdict for the
	// current Copilot credential, so the polled auth-status endpoint can report
	// it without a network call per poll. Zero value ready. See
	// copilot_seat_verify.go.
	copilotSeat copilotSeatCache

	ready   bool
	readyAt time.Time
	// serving / listenerBound back /api/readyz, the readiness probe (see
	// readiness.go). ready means "the dashboard's own wiring is up"; serving
	// means "the hive finished booting and can answer real requests". Keeping
	// them separate is what stops a rolling update from retiring the old pod
	// while the new one is still booting. Guarded by servingMu.
	servingMu      sync.RWMutex
	serving        bool
	servingReason  string
	servingAt      time.Time
	listenerBound  bool
	listenerReason string
	// shuttingDown is set once by MarkShuttingDown and never cleared: the
	// process is exiting, so readiness stays closed whatever else reopens.
	shuttingDown bool

	githubAppMu         sync.RWMutex
	githubConfigMu      sync.Mutex
	githubAppRequired   bool
	githubAppInstallURL string
	githubAppPermIssue  string // non-empty when app is installed but lacks required permissions
	// githubAppState is the classified reason App auth is failing (a
	// github.AppAuthState wire token: "key-missing", "not-installed", …).
	// It exists so the UI can tell an OPERATOR-side failure (the hive's key
	// was never delivered, or belongs to a different App) apart from a
	// USER-side one (App not installed, wrong installation_id) and stop
	// blaming users for problems only an admin can fix. Empty means the
	// state was never classified.
	githubAppState            string
	pendingGitHubAppInstall   bool
	pendingGitHubAppInstallAt time.Time

	systemAlertsMu sync.RWMutex
	dataJanitor    atomic.Pointer[dataJanitorHolder] // see data_janitor.go
	systemAlerts   []SystemAlert

	hubBannerMu sync.RWMutex
	hubBanner   *HubBannerState

	// appPermHub is the hub permissions manifest state of the App permission
	// preflight (app_permission_alert.go, #22484).
	appPermHub appPermissionHubState

	// workSourceExternalStatsMu guards the last eval cycle's reading of the
	// configured work_source.external adapter's worksource.DisplaySource
	// (ADR-0020, "Dashboard terminology", #10174). nil when the configured
	// primary source does not implement DisplaySource (every built-in source
	// today), so the Settings → Work Source badge and dropped-item counter
	// fall back to the configured name/zero rather than showing a stale
	// external reading.
	workSourceExternalStatsMu sync.RWMutex
	workSourceExternalStats   *workSourceExternalStats

	hiveAdviceMu     sync.RWMutex
	hiveAdviceEpoch  *hiveadvisor.Epoch
	hiveAdviceLast   *hiveadvisor.Result
	hiveAdviceLoaded bool

	githubAppRecheckFn func() bool
	// goodFirstIssueStats provides the good-first-issue curation counters
	// (selected / released / converted) the Features card shows. The value
	// is JSON-encoded as-is (cmd/hive passes gfi.Stats); typed as any so the
	// dashboard does not import pkg/gfi (import ratchets).
	goodFirstIssueStats atomic.Pointer[func() any]
	// advisorSummary feeds GET /api/knowledge/advisor/summary (api_knowledge_advisor.go).
	advisorSummary atomic.Pointer[knowledgeAdvisorSource]
	// writebackGate is the unsolicited write-back gate (api_writeback.go);
	// sentinelFindings is the ring behind /api/sentinel.
	writebackMu      sync.RWMutex
	writebackGate    *writeback.Gate
	sentinelFindings sentinelFindings

	overviewCardCaches // the Overview card's leaf-locked caches (overview_card_stash.go)

	// hotspotSource is the merge-hotspot advisor's store (api_hotspots.go).
	hotspotMu     sync.RWMutex
	hotspotSource HotspotSource

	// forgeAppInventoryFn supplies the Forge App tab's key inventory from
	// cmd/hive (resolved active key path + per-app-id PVC keys, fingerprints
	// only). Set once at startup via SetForgeAppInventoryFn; nil in tests and
	// early boot, which the handler tolerates.
	forgeAppInventoryFn func() ForgeAppInventory
	// sessionTaintViewFn supplies the read-only session taint view
	// (api_session_taint.go). Set once at startup via SetSessionTaintView;
	// nil in tests and early boot, which the handler reports as disabled.
	sessionTaintViewFn func() SessionTaintView
	swarmMu            sync.Mutex
	swarm              *swarmStore
	swarmAnnouncer     SwarmAnnouncer

	// nps rate-limits NPS feedback submissions (#9610). Zero value is ready.
	nps npsRateLimiter
	// npsIssueLimiter rate-limits detractor public issues (#9610, nps_extras.go).
	npsIssueLimiter npsRateLimiter
	// npsIssueFiler overrides the forge client for detractor issues (tests).
	npsIssueFiler npsIssueFiler
	// nousIssueFiler overrides the forge client for promoted Experiment Lab
	// verdict issues (tests).
	nousIssueFiler nousIssueFiler

	// requestLog records each dashboard request (hivecommons/hive#11944,
	// request_log.go). Start() opens it; nil disables recording, as in the
	// tests built on Handler().
	requestLog        *slog.Logger
	externalAgentJoin *externalAgentJoin
}

// StatusPayload matches the JSON contract the dashboard frontend render() expects.
type StatusPayload struct {
	OverviewBands *OverviewBands `json:"overview_bands,omitempty"`
	// OverviewSlices is the Overview charts' slice taxonomy; each issue and
	// PR row carries its slice as chart_slice (hivecommons/hive#11507).
	OverviewSlices *OverviewSlices        `json:"overview_slices,omitempty"`
	OverviewCard   *OverviewCard          `json:"overview_card,omitempty"` // served copy only (overview_card.go)
	OverviewTotals FrontendOverviewTotals `json:"overviewTotals"`
	ActionableNow  FrontendActionableNow  `json:"actionableNow"`
	// OpenItems is the canonical open-items set the Overview tile, its
	// sidebar pill and the Hive activity monitor all count (open_items.go).
	OpenItems        FrontendOpenItems         `json:"openItems"`
	OverviewCoverage *FrontendOverviewCoverage `json:"overviewCoverage,omitempty"`
	// PerRepoCoverage is the org-wide quality-coverage map: one row per
	// watched repo with its measured coverage against the configured floor
	// (HIVE_PER_REPO_COVERAGE_TARGET, 85% by default), the last-measured
	// date and its source. Repos with no readable measurement
	// carry status "unknown" and no coverage figure — the UI renders those
	// as "no coverage reporting" (per_repo_coverage.go).
	PerRepoCoverage map[string]FrontendPerRepoCoverage `json:"perRepoCoverage,omitempty"`
	// LabelPresets are the built-in label-filter presets the Projects cards'
	// faceted filter offers (hivecommons/hive#12172). Served rather than
	// hard-coded in the page so the "Needs human" preset is the same
	// hard-suppress / hold label set the enumeration parks on.
	LabelPresets []FrontendLabelPreset `json:"labelPresets,omitempty"`
	// StageEngine is the ADR-0025 central stage engine's mode and counters
	// (governor.labels.stage.engine.mode). Filled at serve time from
	// Dependencies.StageEngineStatus; absent when the hive has no engine.
	StageEngine *stageengine.Status `json:"stageEngine,omitempty"`
	// FixerAuthority is the comparison between the one answer to "is someone
	// fixing this pull request" and each caller's own check
	// (contribute.fixer_authority). Filled at serve time.
	FixerAuthority *FixerAuthorityStatus `json:"fixerAuthority,omitempty"`
	// ReviewerAutoscale is the reviewer-lane autoscaler's snapshot
	// (hivecommons/hive#14685); absent when autoscale is off.
	ReviewerAutoscale *autoscale.Status `json:"reviewerAutoscale,omitempty"`
	// ScannerAutoscale is the scanner-lane autoscaler's snapshot
	// (hivecommons/hive#21236); absent when autoscale is off.
	ScannerAutoscale *autoscale.Status `json:"scannerAutoscale,omitempty"`
	// LaneHealth is the per-lane provider-health verdict
	// (hivecommons/hive#29294): every configured lane is healthy or
	// degraded with the guard that latched it, and a degraded lane whose
	// standby block opted into failover_on_degraded carries the failover
	// marker. Absent when the hive has no configured agents.
	LaneHealth []LaneHealthRow `json:"laneHealth,omitempty"`
	// SLA is the fleet-wide Delivery SLA roll-up (spans, 30-day history,
	// stale in-progress issues, targets); per-repo blocks sit on each repo.
	SLA *FrontendSLA `json:"sla,omitempty"`
	// OverviewKPIIncomplete means at least one configured repo did not produce
	// forge totals for this status snapshot, so Overview KPI history must not
	// record it as a real point.
	OverviewKPIIncomplete bool `json:"overviewKPIIncomplete"`
	// StaleSince (RFC 3339) is set when any repo's counts and items are
	// last-good figures rather than a fresh read: the previous enumeration
	// kept after GitHub refused the fetch (#13382), or the forgestate cache's
	// last-good open totals after a failed reconcile (#13376). The Overview
	// says "stale since <t>" instead of showing zeros. Empty when fresh.
	StaleSince string `json:"staleSince,omitempty"`
	// RestartRefresh is set while StaleSince points at the snapshot this
	// process restored from disk at startup, before its first enumeration
	// completed. The Overview then says "refreshing after restart · N/M
	// repos scanned · showing snapshot from <t>" instead of "stale since
	// <previous process's time>". Nil once a fresh enumeration publishes.
	RestartRefresh *FrontendRestartRefresh `json:"restartRefresh,omitempty"`
	Timestamp      string                  `json:"timestamp"`
	TimeZone       string                  `json:"timeZone,omitempty"`
	// ListedAt is when the enumeration behind Repos' item lists ran
	// (ActionableResult.GeneratedAt); zero when unknown. Not served: the
	// fleet card asks it whether a listing is older than a PR's evidence.
	ListedAt time.Time `json:"-"`
	// StatusSeq is a monotonic publish sequence (#4348): the frontend drops
	// any status payload whose seq is older than the last one it rendered,
	// so a stale in-flight poll/SSE response can never repaint over a newer
	// snapshot (e.g. reverting a just-reset restart counter).
	StatusSeq uint64 `json:"statusSeq"`
	// StatusInstance identifies the server process that produced the seq.
	// Seqs restart at 1 when the spoke restarts; the frontend resets its
	// guard counters when the instance changes instead of dropping forever.
	StatusInstance string `json:"statusInstance"`
	// StatusStaleDrops is how many full snapshots this process refused to
	// publish because a state mutation raced their build. A rising count
	// alongside a static StatusSeq means the guard — not the publisher — is
	// starving the dashboard.
	StatusStaleDrops uint64 `json:"statusStaleDrops,omitempty"`
	HiveID           string `json:"hiveId"`
	// HiveIDEditable reports whether the Hive ID may be changed from this
	// dashboard, and HiveIDLockReason explains why not when it may not
	// (#7247). Computed server-side for the same reason the release-channel
	// selector is: whether a hive is hub-managed is not something the browser
	// can determine, and a UI that guesses would either offer an edit that
	// always 409s or hide one that is legitimately available.
	HiveIDEditable   bool             `json:"hiveIdEditable"`
	HiveIDLockReason string           `json:"hiveIdLockReason,omitempty"`
	Features         FrontendFeatures `json:"features"`
	Agents           []FrontendAgent  `json:"agents"`
	// Providers rolls Agents up per provider into two separate dimensions,
	// auth_state and availability_state (ADR-0024, #12611). Redacted; the
	// same block the hub heartbeat carries. Omitted when disabled.
	Providers []crux.ProviderStatus `json:"providers,omitempty"`
	// HiddenAgents is diagnostic-only (#6581): agent-manager runtime entries
	// that were left out of Agents (the dashboard cards), each with the stable
	// reason category it was omitted for. It exists so an operator whose
	// Agents section renders empty or short can tell, from /api/status alone,
	// whether the hive even attempted to surface a given agent — see
	// HiddenAgentInfo (status_builder.go).
	HiddenAgents     []HiddenAgentInfo         `json:"hiddenAgents,omitempty"`
	ConfiguredAgents []FrontendConfiguredAgent `json:"configuredAgents"`
	// ClankerAgents lists the hive agents live Clanker connections are running
	// right now, keyed by connection like the agent-status payload's copy (see
	// ContributeWSHub.ClankerAgents). Stamped on the response copy at serve
	// time, never on the cached snapshot: a page load or a status poll alone
	// must show the live Clanker rows even when the fast agent-status stream is
	// quiet (it can be starved by full-broadcast suppression; see
	// BroadcastAgentStatus).
	ClankerAgents []FrontendClankerAgent `json:"clankerAgents,omitempty"`
	// ClankerTaskAgents lists the live task-driven Clanker sessions: relay
	// connections that declared no role and take whatever task is offered
	// (see ContributeWSHub.ClankerTaskAgents). Each row has an empty role.
	// Stamped at serve time like ClankerAgents.
	ClankerTaskAgents []FrontendClankerAgent `json:"clankerTaskAgents,omitempty"`
	// ContributorRotation is the contributor round-robin as the "All agents"
	// section reads it: per role lane, each contributor's hand-out counts,
	// runners in flight, idle workers waiting and whose turn it is
	// (hivecommons/hive#26265). Stamped at serve time like ClankerAgents.
	ContributorRotation *FrontendContributorRotation `json:"contributorRotation,omitempty"`
	// UnregisteredClankerRoles names granted Clanker roles with no live relay
	// and no fresh presence heartbeat (see Server.unregisteredClankerRoles).
	// Stamped at serve time like ClankerAgents; display only.
	UnregisteredClankerRoles []FrontendUnregisteredClankerRole `json:"unregisteredClankerRoles,omitempty"`
	// ClankerRoleCadences is the governor's cadence decision per Clanker-run
	// role (hivecommons/hive#26195): every role with a recorded turn or a
	// recent ask, and every role a clankerAgents row names. A scheduled
	// one-shot role has no row in clankerAgents, so this is where its
	// cadence, last turn, next allowed time and waiting reason are read.
	ClankerRoleCadences []roleCadenceInfo `json:"clankerRoleCadences,omitempty"`
	// Doctors lists the Clanker-run hive doctors currently connected (see
	// ContributeWSHub.ClankerDoctors), stamped at serve time for the same
	// reason as ClankerAgents.
	Doctors  []FrontendDoctor `json:"doctors,omitempty"`
	Governor FrontendGovernor `json:"governor"`
	// YourTurn is the hive-wide your-turn count and its collapsed root
	// causes (computeCriticalPath); the phone widget's YOUR TURN cells read
	// the root causes.
	YourTurn *FrontendYourTurn `json:"yourTurn,omitempty"`
	Tokens   FrontendTokens    `json:"tokens"`
	Repos    []FrontendRepo    `json:"repos"`
	// ReferenceRepos are project.reference_repos (hivecommons/hive#18015):
	// studied, not worked. Kept apart from Repos so no queue, ACMM or
	// work-item consumer ever treats one as managed.
	ReferenceRepos []FrontendReferenceRepo `json:"referenceRepos,omitempty"`
	Swarm          SwarmStatus             `json:"swarm"`
	Beads          FrontendBeads           `json:"beads"`
	Planning       FrontendPlanning        `json:"planning"`
	Runs           []RunSummary            `json:"runs"`
	// RunHistory is the bounded public run block (#8349): live runs plus the
	// most recent finished ones, titles scrubbed. Omitted (nil) when the run
	// registry is unavailable so snapshot consumers render unknown, not zero.
	RunHistory *RunHistory    `json:"runHistory,omitempty"`
	Health     map[string]any `json:"health"`
	// DeepHealth carries the spoke's own deep health checks (HealthSummary:
	// ready, github_auth, agents, …) — the same checks the heartbeat reports
	// to the hub. The dashboard's header Health pill renders from these, NOT
	// from the shallow /api/health liveness signal or the repo-workflow
	// Health map above, so the pill can never show "Health OK" while the
	// spoke's own agents are down (#2465).
	DeepHealth    map[string]any    `json:"deepHealth,omitempty"`
	Budget        FrontendBudget    `json:"budget"`
	CadenceMatrix []FrontendCadence `json:"cadenceMatrix"`
	GHRateLimits  map[string]any    `json:"ghRateLimits"`
	APIBudget     map[string]any    `json:"api_budget"`
	AgentMetrics  map[string]any    `json:"agentMetrics"`
	Hold          FrontendHold      `json:"hold"`
	// FleetRun is the governor-strip `running N · $X this hour` figure (#14576).
	FleetRun            FrontendFleetRun `json:"fleetRun"`
	IssueToMerge        map[string]any   `json:"issueToMerge"`
	ACMMLevel           int              `json:"acmmLevel"`
	ACMMLevelConfigured bool             `json:"acmmLevelConfigured"`
	ACMMPackAgents      []string         `json:"acmmPackAgents"`
	// AdmissionLabels are the labels a maintainer adds to admit an untrusted
	// reporter's issue (project.issue_filter.reporter_trust); the "your turn"
	// menu for an ADMIT item names them. It is read from configuration, with
	// no GitHub call.
	AdmissionLabels []string `json:"admissionLabels,omitempty"`
	// ACMMAdvice is the advisory level-up recommendation (#5225), derived from
	// the same live signals the /api/acmm-recommendation endpoint serves so the
	// two surfaces can never drift. It is ADVISORY ONLY: nothing acts on it
	// automatically — a human approves a level change via handlePackSetLevel.
	// Omitted when it could not be computed (e.g. no config yet).
	ACMMAdvice          *acmmadvisor.Recommendation `json:"acmmAdvice,omitempty"`
	HiveAdvice          *hiveadvisor.Result         `json:"hiveAdvice,omitempty"`
	FleetReport         *fleetreport.Result         `json:"fleetReport,omitempty"`
	AdvisoryDigest      any                         `json:"advisoryDigest,omitempty"`
	ContributorPool     *ContributorPoolStatus      `json:"contributorPool,omitempty"`
	SystemResources     *SystemResources            `json:"systemResources,omitempty"`
	GitHubAppRequired   bool                        `json:"githubAppRequired,omitempty"`
	GitHubAppInstallURL string                      `json:"githubAppInstallURL,omitempty"`
	// Capabilities summarises the GitHub App permissions tracker items are
	// blocked on (pkg/blocker ledger): ⚙ → Security/Features reads
	// "GitHub App permissions: missing `workflows` · N items blocked"
	// (hivecommons/hive#15099).
	Capabilities       *FrontendCapabilities `json:"capabilities,omitempty"`
	GitHubAppPermIssue string                `json:"githubAppPermIssue,omitempty"`
	GitHubAppState     string                `json:"githubAppState,omitempty"`
	// PRGate is the PR-contents gate's state while auto_merge.pr_gate is
	// configured for any repository (hivecommons/hive#19038); absent otherwise.
	PRGate *github.PRGateHealth `json:"prGate,omitempty"`
	// ClankerRequested is the clanker-requested policy's per-repository
	// activity counts and cannot-act warnings (hivecommons/hive#23935);
	// absent while the policy is off everywhere.
	ClankerRequested *ClankerRequestedStatus `json:"clankerRequested,omitempty"`
	// GitHubReachability is set only while GitHub cannot be reached for N
	// consecutive governor ticks (egress blocked, token mint failing).
	GitHubReachability *github.ReachabilityStatus `json:"githubReachability,omitempty"`
	// GitHubAppInstallMissing is CONFIG TRUTH, independent of any auth probe
	// or classification: a real App is named (app_id set, not the placeholder)
	// but installation_id is 0. That state alone means every token is a
	// countdown, so the install banner keys off this field FIRST — no recheck,
	// classification, or raw-URL sniffing may gate it (the vllmd-13 reset left
	// blank raw fields suppressing the banner while auth was not-installed).
	GitHubAppInstallMissing bool   `json:"githubAppInstallMissing,omitempty"`
	RepoTargetMisconfigured bool   `json:"repoTargetMisconfigured,omitempty"`
	RepoTargetIssue         string `json:"repoTargetIssue,omitempty"`
	// IssuesDisabledRepos lists watched repos with has_issues=false, from the
	// metrics collector's proactive probe (#9972). Drives the Issues-disabled
	// banner; omitted when every watched repo accepts issues.
	IssuesDisabledRepos []IssuesDisabledRepo `json:"issuesDisabledRepos,omitempty"`
	GitHubBaseURL       string               `json:"githubBaseURL,omitempty"`
	// OnboardingIssues lists the setup problems in force that the Getting
	// Started guide has a step for (GitHub App not installed / wrong org /
	// permissions / credentials, repo target, no projects, no agents). The
	// SPA appends an "open the 🧭 Guide → step …" tip wherever these are
	// rendered and keeps the Guide chip visible while any is active.
	OnboardingIssues []OnboardingIssue `json:"onboardingIssues,omitempty"`
	// Onboarding is the getting-started gate state (#22979): the required
	// setup steps (github-app, logins) with done and a one-line reason, the
	// same body GET /api/onboarding/status serves, so a client sees a step
	// finish on the status stream without polling.
	Onboarding *OnboardingStatus `json:"onboarding,omitempty"`
	// ReclaimDeadline is the provisioner's RFC3339 first-run deadline, when a
	// hub (or a heartbeat push) supplies one. The onboarding status resolver
	// reads it as its last fallback; empty means no reclaim clock.
	ReclaimDeadline string `json:"reclaim_deadline,omitempty"`
	// OwnerProviderLogins names the AI providers whose credential the owner
	// established by their own action — a dashboard sign-in or an in-agent
	// /login — rather than a credential provisioning staged (an env token the
	// pack injected). The getting-started gate's logins step reads it so a
	// staged credential on a fresh placeholder never satisfies "sign in to a
	// model provider". Populated at status build from the agent manager's
	// credential provenance; absent means "none or not yet known".
	OwnerProviderLogins []string           `json:"ownerProviderLogins,omitempty"`
	InferenceBackends   []InferenceBackend `json:"inferenceBackends,omitempty"`
	SystemAlerts        []SystemAlert      `json:"systemAlerts,omitempty"`
	HubBanner           *HubBannerState    `json:"hubBanner,omitempty"`
	// Platform surfaces the v4 spoke capabilities — the configured forge, the
	// mint token service state, and the skills registry. It is additive and
	// nil-safe: a github-only, mint-off hive with no skills dir still gets a
	// populated (all-zero) block, so existing status output is unchanged.
	Platform *FrontendPlatform `json:"platform,omitempty"`
	Security *FrontendSecurity `json:"security,omitempty"`
	// ReleaseLineLag surfaces how far the hosted edge line (v5) is behind the
	// stable default branch (v4) so v4→v5 sync drift can never go unnoticed
	// (#6960). Always present: an unknown lag renders as "unknown", never a
	// healthy zero.
	ReleaseLineLag *FrontendReleaseLineLag `json:"releaseLineLag,omitempty"`
	// RequestWatcher is the issue-request watcher's activity since process
	// start (hivecommons/hive#24287); nil without a GitHub client.
	RequestWatcher *FrontendRequestWatcher `json:"requestWatcher,omitempty"`
	Inception      *FrontendInception      `json:"inception,omitempty"`
	Spektacular    *FrontendSpektacular    `json:"spektacular,omitempty"`
}

// FrontendSpektacular reports the configured stage-runner CLI detected at boot.
type FrontendSpektacular struct {
	// Engine is the selected planning engine's registry name (runs.engine,
	// ADR-0021); "spektacular" for the baseline.
	Engine      string                          `json:"engine,omitempty"`
	Present     bool                            `json:"present"`
	Version     string                          `json:"version,omitempty"`
	Binary      string                          `json:"binary"`
	HubExecutor *FrontendSpektacularHubExecutor `json:"hub_executor,omitempty"`
}

type FrontendInception struct {
	Active    bool                     `json:"active"`
	Phase     knowledge.InceptionPhase `json:"phase,omitempty"`
	Questions []knowledge.Question     `json:"questions,omitempty"`
	Answers   map[string]string        `json:"answers,omitempty"`
}

// FrontendOverviewCoverage and FrontendPerRepoCoverage — the coverage
// payload types — live in coverage_payload.go beside their builders.

type FrontendOverviewTotals struct {
	Issues FrontendOverviewTotal `json:"issues"`
	PRs    FrontendOverviewTotal `json:"prs"`
}

type FrontendOverviewTotal struct {
	Forge     int            `json:"forge"`
	Tracked   int            `json:"tracked"`
	Held      int            `json:"held"`
	Outside   int            `json:"outside"`
	Breakdown map[string]int `json:"breakdown,omitempty"`
}

// FrontendFeatures is the secret-free set of dashboard feature flags consumed
// by the SPA.
type FrontendFeatures struct {
	// ExperimentLab gates the Nous / Experiment Lab section.
	ExperimentLab bool `json:"experiment_lab"`
	// StrategyLab mirrors ExperimentLab under the pre-rename name so external
	// snapshot builders keep working for one release (#11695).
	//
	// Deprecated: read experiment_lab instead.
	StrategyLab bool `json:"strategy_lab"`
	// SubscriptionGaugeHeader adds the owner-only Claude subscription usage
	// chip to the header (the Overview gauge needs no flag). Only the flag
	// travels here; owners fetch readings from /api/providers/headroom.
	SubscriptionGaugeHeader bool `json:"subscription_gauge_header"`
	// ContributeEvalEnabled mirrors hub.contribute_eval_enabled (#28741):
	// the Head-to-head (eval) surfaces — the Governor panel tile here, the
	// Operations page card on /contribute — render and fetch their results
	// only while the operator switched evaluation mode on. The Settings >
	// Hub switch itself stays visible either way; only the result boxes
	// follow the flag.
	ContributeEvalEnabled bool `json:"contribute_eval_enabled"`
}

// FrontendSecurity summarizes the effective operator security posture for compact dashboard display.
type FrontendSecurity struct {
	IntentEnforced        bool   `json:"intentEnforced"`
	IoscanEnabled         bool   `json:"ioscanEnabled"`
	IoscanFailMode        string `json:"ioscanFailMode"`
	IoscanCanaries        bool   `json:"ioscanCanaries"`
	ReviewRequireApproval bool   `json:"reviewRequireApproval"`
	ReviewFanOut          bool   `json:"reviewFanOut"`
	ReviewCapableAgents   int    `json:"reviewCapableAgents"`
	RetroEnabled          bool   `json:"retroEnabled"`
	OTelEnabled           bool   `json:"otelEnabled"`
	SandboxEnabled        bool   `json:"sandboxEnabled"`
	SandboxedAgents       int    `json:"sandboxedAgents"`
	TotalAgents           int    `json:"totalAgents"`
}

// FrontendPlatform reports the v4 spoke capabilities (forge, mint, skills) for
// the dashboard Diagnostics Platform tile. Every field is honest-empty when unconfigured;
// building it never panics on a nil or zero-value config.
type FrontendPlatform struct {
	Forge  FrontendForge  `json:"forge"`
	Mint   FrontendMint   `json:"mint"`
	Skills FrontendSkills `json:"skills"`
}

// FrontendForge describes the configured source forge. Kind is one of
// "github" | "gitlab" | "gitea" | "forgejo". InstanceURL is set only for a non-default
// self-managed instance (empty for github.com / gitlab.com defaults).
type FrontendForge struct {
	Kind        string   `json:"kind"`
	InstanceURL string   `json:"instanceUrl,omitempty"`
	PrimaryRepo string   `json:"primaryRepo,omitempty"`
	Repos       []string `json:"repos"`
	RepoCount   int      `json:"repoCount"`
}

// FrontendMint reports the mint token-service state. No secret or key material
// is ever exposed — only whether it is enabled, its issuer, and whether the
// signing key file is present on disk.
type FrontendMint struct {
	Enabled    bool   `json:"enabled"`
	Issuer     string `json:"issuer,omitempty"`
	KeyPresent bool   `json:"keyPresent"`
}

// FrontendSkills reports the skills registry. Available is false with Loaded=0
// when no skills directory is configured/derivable, so the UI can honestly show
// "not configured" rather than a fabricated count.
type FrontendSkills struct {
	Available bool `json:"available"`
	Loaded    int  `json:"loaded"`
	// Skipped is how many files in the directory the loader will not load.
	// The dashboard renders a warning count on the Settings control from it.
	Skipped int    `json:"skipped"`
	Dir     string `json:"dir,omitempty"`
}

// HubBannerState is a banner message from the hub admin displayed on spoke dashboards.
type HubBannerState struct {
	ID      string `json:"id"`
	Message string `json:"message"`
	Color   string `json:"color"`
}

// SystemAlert represents a critical runtime problem surfaced to the dashboard.
type SystemAlert struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	// Onboarding/GuideStep are set (ClassifyOnboardingMessage) when the
	// message is a setup problem the Getting Started guide has a step for,
	// so the alert row can offer "open the 🧭 Guide → step …".
	Onboarding bool   `json:"onboarding,omitempty"`
	GuideStep  string `json:"guideStep,omitempty"`
	// FlowBalanceID is the auto-balancer suggestion id this alert shows, so
	// Apply can post the id the operator actually saw.
	FlowBalanceID string `json:"flow_balance_id,omitempty"`
}

// InferenceBackend describes a live inference endpoint and its available models.
type InferenceBackend struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Inference bool     `json:"inference"`
	Models    []string `json:"models"`
	// KeySHA256 is the SHA-256 of the effective gateway key used for discovery/agent routing.
	// It is empty when no key is configured; the raw key is never serialized.
	KeySHA256 string `json:"keySHA256,omitempty"`
	// ModelsFallback is true when Models is NOT an authoritative census of
	// what the backend offers: the static alias list substituted because
	// live /v1/models discovery failed (endpoint down, 403, etc), a PARTIAL
	// sweep in which some endpoints answered and others did not, or the
	// HIVE_*_MODELS env list standing in for a registered endpoint that
	// failed to answer. The UI must not treat any of these as evidence that
	// models were actually added or removed (#4426, #4438) — diffing against
	// one is what produced the "Model removed from litellm: …" toast storms.
	ModelsFallback bool `json:"models_fallback,omitempty"`
}

// FrontendDoctor is one connected hive doctor: a person running a Clanker as
// the hive-doctor role. Login is the authenticated contributor's GitHub
// login, never a client-supplied display name, so the row reads as the person
// and not as a synthetic agent.
type FrontendDoctor struct {
	Login string `json:"login"`
	Role  string `json:"role"`
	Since string `json:"since,omitempty"`
}

// Clanker instance transports. A "relay" is a live contributor WebSocket the
// hub holds; an "external" instance announced itself over the display-only
// presence channel (it has no socket here). The sidebar renders both the same
// way and shows an honest marker for anything that is not a relay, so an
// external runner never reads as a relay.
const (
	ClankerTransportRelay    = "relay"
	ClankerTransportExternal = "external"
)

// FrontendClankerAgent is one live hive agent a contributor is running in a
// ClankeR. It is keyed by CONNECTION, so it never merges with or relabels the
// hive's own in-process agent of the same role. Login is the authenticated
// contributor; Role is the hive agent role the connection was admitted for.
type FrontendClankerAgent struct {
	Login string `json:"login"`
	Role  string `json:"role"`
	Since string `json:"since,omitempty"`
	// ContributorID is the relay identity (c-<hex>) behind the row, so the
	// left menu can name the person it belongs to on hover without a second
	// lookup. Empty when the profile carries no id.
	ContributorID string `json:"contributorId,omitempty"`
	// Admitted reports whether the connection cleared the Clanker admission
	// gate (a grant for this role). A contributor relay holding a role
	// through the ordinary delegatable-role path is still a runner on
	// someone's laptop, so it is listed too, with Admitted false.
	Admitted bool `json:"admitted"`
	// NotAuthorized reports that the hub would REFUSE this runner's role
	// claim today: the role is missing from hub.clanker_agent_roles, the
	// login holds no hub.clanker_agent_grants entry, the profile is missing
	// its agent_role_grants entry, or the trust tier is below the role's
	// floor. The row stays visible so "connected" and "allowed" stay
	// distinguishable (a revoked Clanker-path relay is closed and therefore
	// disappears; this marks the runners that LINGER: ordinary relay role
	// claims and external presence workers). Display only — it grants
	// nothing and never covers the role in the unregistered computation.
	NotAuthorized bool `json:"notAuthorized,omitempty"`
	// AuthorizationReason is the hub's own refusal for this runner, verbatim
	// (the same string roleClaimAllowedForRunner returns), so the UI can name
	// the missing gate instead of guessing. Empty when authorized.
	AuthorizationReason string `json:"authorizationReason,omitempty"`
	// InstanceID names THIS instance among the ones the same person runs for
	// the same role: the contributor id plus a one-based ordinal
	// (c-<hex>-1, c-<hex>-2) in connection order. The ordinal is recomputed
	// each poll, so it renumbers when an earlier sibling leaves: a display
	// label, not a durable identity. It is what lets the sidebar list each
	// live relay instance separately instead of only a ×N count. Empty for an
	// external row, which is named by Instance.
	InstanceID string `json:"instanceId,omitempty"`
	// Transport says how this runner reached the hive: "relay" for a live
	// contributor WebSocket connection, "external" for a heartbeat-only
	// worker (POST /api/contribute/worker-presence). It is DISPLAY ONLY.
	// An external row is never a relay: it cannot hold a lane claim, satisfy
	// contributor-first coverage, or keep a task alive. See
	// ContributeWSHub.externalWorkerAgents.
	Transport string `json:"transport"`
	// Instance names one worker within a (login, role) pair for an external
	// row, so two workers of the same login are listed separately. Empty for
	// a relay row, which is already keyed by its connection.
	Instance string `json:"instance,omitempty"`
	// Items are the work this runner reports right now: the tasks a relay
	// connection holds, or the items an external worker announced. Display
	// only; it is not a claim and grants nothing.
	Items []FrontendClankerAgentItem `json:"items,omitempty"`
	// ExpiresAt is when an external worker's heartbeat lapses and its row
	// disappears. Empty for a relay row, whose liveness is its socket.
	ExpiresAt string `json:"expiresAt,omitempty"`
	// PauseSource is "drain" while Drain mode is holding this runner's role:
	// the role's queue effect is `produces`, so the hub hands the relay no
	// task and refuses its producer turns until the hold ends
	// (hivecommons/hive#26131). PauseUntil is the hold's deadline (RFC3339),
	// empty when it has none.
	PauseSource string `json:"pauseSource,omitempty"`
	PauseUntil  string `json:"pauseUntil,omitempty"`
	// The governor's cadence for this runner's role in the current mode
	// (hivecommons/hive#26195), the Clanker counterpart of a hive agent
	// row's cadence. CadenceMode is the governor mode, Cadence the effective
	// value ("30m", "pause", "" when no mode sets one) and CadenceSource the
	// config key it came from. CadenceEnforced reports whether the hive holds
	// it (governor.clanker_cadence_classes, or its cadence lane). CadenceWait is
	// why the role is not due (roleCadenceInfo.Refusal), empty when a turn
	// may start; NextAllowedAt is when the next one is due and LastTurnAt
	// when the role's last turn started (both RFC3339).
	CadenceMode     string `json:"cadenceMode,omitempty"`
	Cadence         string `json:"cadence,omitempty"`
	CadenceSource   string `json:"cadenceSource,omitempty"`
	CadenceEnforced bool   `json:"cadenceEnforced,omitempty"`
	CadenceWait     string `json:"cadenceWait,omitempty"`
	NextAllowedAt   string `json:"nextAllowedAt,omitempty"`
	LastTurnAt      string `json:"lastTurnAt,omitempty"`
	// State is the one word for what the instance is doing now: working,
	// remediating, reviewing, delivering, claiming, idle or connecting (see
	// clanker_roster.go). Derived by the server from the dispatch record, the
	// heartbeat and the claim ledger; the menu prints it instead of guessing.
	State string `json:"state,omitempty"`
	// Phase is an external worker's own word for where it is in its turn
	// (claiming, reviewing, delivering, idle), verbatim from its heartbeat.
	Phase string `json:"phase,omitempty"`
	// LastSeen is when the instance was last heard from: the newest heartbeat
	// frame of a relay socket, or the newest presence heartbeat.
	LastSeen string `json:"lastSeen,omitempty"`
	// ClaimInstance is the instance an external worker sends on its lane
	// claims, when its heartbeat names one. The claim holder is
	// login#claimInstance.
	ClaimInstance string `json:"claimInstance,omitempty"`
	// Mismatch is set when the worker's heartbeat and the claim ledger
	// disagree about what the instance holds; it says how. The items shown
	// are then the ledger's. Empty when they agree.
	Mismatch string `json:"mismatch,omitempty"`
	// CLIBackend and RelayVersion name the client behind a task-driven row
	// (ClankerTaskAgents): the CLI the relay drives and the hive release the
	// relay reported, when it said. Empty on a role row.
	CLIBackend   string `json:"cliBackend,omitempty"`
	RelayVersion string `json:"relayVersion,omitempty"`
}

// FrontendUnregisteredClankerRole names a role the hive has granted to a
// Clanker but for which no live relay connection and no fresh presence
// heartbeat exists. It is the operator's "a Clanker may be running this and
// nothing is listed" view: display only, never authority, and its absence
// proves nothing beyond "no runner announced itself in the TTL window".
type FrontendUnregisteredClankerRole struct {
	Role string `json:"role"`
	// GrantedLogins are the contributors holding a grant for this role.
	GrantedLogins []string `json:"grantedLogins,omitempty"`
	Reason        string   `json:"reason"`
}

type FrontendAgent struct {
	Name        string `json:"name"`
	ID          string `json:"id"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
	Role        string `json:"role,omitempty"`
	SortOrder   int    `json:"sortOrder"`
	Emoji       string `json:"emoji,omitempty"`
	Color       string `json:"color,omitempty"`
	BeadRole    string `json:"beadRole,omitempty"`
	// Effect is the agent's queue effect (produces/resolves/gates), the class
	// the auto-balancer and Drain mode act on (hivecommons/hive#22459). It
	// honours a configured queue_effect (hivecommons/hive#22460).
	Effect       string `json:"effect,omitempty"`
	Managed      bool   `json:"managed,omitempty"`
	ReplicaBase  string `json:"replicaBase,omitempty"`
	ReplicaIndex int    `json:"replicaIndex,omitempty"`
	ReplicaCount int    `json:"replicaCount,omitempty"`
	Session      string `json:"session"`
	State        string `json:"state"`
	// Starting is true while the agent is queued in the post-restart boot
	// stagger or its launch is in progress. State is still "stopped" then;
	// the SPA renders this window as "starting" rather than down.
	Starting bool   `json:"starting,omitempty"`
	Busy     string `json:"busy"`
	// AwaitingCI (#9673 item 3) is true only while Busy=="working" AND the
	// manager's CI-poll guard sees the agent's recent tool calls as all CI
	// polls (gh run watch/view/list, gh pr checks) with it currently idle at
	// the prompt. The SPA renders this as "Waiting on CI" instead of
	// "Working" so a stalled-on-CI agent no longer looks indistinguishable
	// from one making progress.
	AwaitingCI    bool           `json:"awaitingCI,omitempty"`
	CodeWork      *crux.CodeWork `json:"codeWork,omitempty"`
	Paused        bool           `json:"paused"`
	PausedAt      string         `json:"pausedAt,omitempty"`
	PausedReason  string         `json:"pausedReason,omitempty"`
	PausedTrigger string         `json:"pausedTrigger,omitempty"`
	PausedBy      string         `json:"pausedBy,omitempty"`
	// PauseSource is "drain" while Drain mode is what holds this agent: it is
	// a producer whose running cadence the hold replaced with a pause
	// (hivecommons/hive#26131). Empty for a manual pause, which PausedBy
	// names, and for every other reason an agent is not scheduled.
	// PauseUntil is the hold's deadline (RFC3339), empty when it has none.
	PauseSource string `json:"pauseSource,omitempty"`
	PauseUntil  string `json:"pauseUntil,omitempty"`
	// OperatorStopped is true when the agent was stopped explicitly (not by a
	// crash), so the governor will not revive it.
	OperatorStopped bool   `json:"operatorStopped,omitempty"`
	OffByCadence    bool   `json:"offByCadence"`
	NoCadence       bool   `json:"noCadence"`
	NeedsLogin      bool   `json:"needsLogin"`
	LoginURL        string `json:"loginURL,omitempty"`

	// CredentialBridgeBroken: a Claude token refresh replaced this agent's
	// link to the shared login with a private file (crux.Process). The card
	// names it instead of a generic needs-login.
	CredentialBridgeBroken bool `json:"credentialBridgeBroken,omitempty"`

	AuthAvailable bool   `json:"authAvailable"`
	AuthKnown     bool   `json:"authKnown"`
	CLI           string `json:"cli"`
	Model         string `json:"model"`
	// ModelOwner / BackendOwner record WHO last set Model / Backend (pack,
	// operator, spec). The getting-started gate reads them to tell a method or
	// model the owner picked from one the provisioning pack supplied: a
	// pack-owned pair is a provisioning default, not an owner choice
	// (#22979 follow-up).
	ModelOwner      string `json:"modelOwner,omitempty"`
	BackendOwner    string `json:"backendOwner,omitempty"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
	Cadence         string `json:"cadence"`
	Doing           string `json:"doing"`
	PinnedCli       bool   `json:"pinnedCli"`
	PinnedModel     bool   `json:"pinnedModel"`
	PinnedBoth      bool   `json:"pinnedBoth"`
	Pinned          bool   `json:"pinned"`
	LastKick        string `json:"lastKick,omitempty"`
	LastKickAt      string `json:"lastKickAt,omitempty"`
	// StyleSource is which house style the last kick carried: repo
	// (HIVE_STYLE.md in the managed repo), hive (project.style /
	// style_file) or built-in; empty when the agent has not been kicked
	// since the feature landed.
	StyleSource       string `json:"styleSource,omitempty"`
	NextKick          string `json:"nextKick,omitempty"`
	NextKickAt        string `json:"nextKickAt,omitempty"`
	NextKickIn        string `json:"nextKickIn,omitempty"`
	Continuous        bool   `json:"continuous,omitempty"`
	ContinuousBackoff string `json:"continuousBackoff,omitempty"`
	FrontendAgentContinuous
	SubAgentModels []crux.SubAgentModel `json:"subAgentModels,omitempty"`

	KicksUndeliverable     int    `json:"kicksUndeliverable,omitempty"`
	BusySince              string `json:"busySince,omitempty"`
	LastTranscriptActivity string `json:"lastTranscriptActivity,omitempty"`
	Condition              string `json:"condition,omitempty"`
	ConditionMessage       string `json:"conditionMessage,omitempty"`
	Restarts               int    `json:"restarts"`
	LiveSummary            string `json:"liveSummary,omitempty"`
	DetailSummary          string `json:"detailSummary,omitempty"`
	StructuredStatus       string `json:"structuredStatus,omitempty"`
	StatusEvidence         string `json:"statusEvidence,omitempty"`
	SummaryUpdated         string `json:"summaryUpdated,omitempty"`
	GovBackend             string `json:"govBackend"`
	GovModel               string `json:"govModel"`
	GovCostWeight          int    `json:"govCostWeight"`
	GovReason              string `json:"govReason,omitempty"`
	StatsConfig            []any  `json:"statsConfig"`
	Mode                   string `json:"mode,omitempty"`
	ModeEmoji              string `json:"modeEmoji,omitempty"`
	DefaultMode            string `json:"defaultMode,omitempty"`
	IsCustomMode           bool   `json:"isCustomMode,omitempty"`
	NeedsRestart           bool   `json:"needsRestart,omitempty"`
	ProxyViolations        int    `json:"proxyViolations"`
	OnDemand               bool   `json:"onDemand,omitempty"`
	Sandboxed              bool   `json:"sandboxed,omitempty"`
	// SandboxRun is the last sandboxed run and the health verdict derived
	// from it (sandbox_health.go). Present only for sandboxed agents; the
	// SPA reads health from here instead of State, which is "idle" between
	// kicks for an agent that has no session to be down.
	SandboxRun *FrontendSandboxRun `json:"sandboxRun,omitempty"`
	// SandboxRuntime is the effective sandbox.runtime for a sandboxed agent
	// ("podman" or "job"); the SPA routes "▶ terminal" to the Job pod log
	// viewer for "job" (hivecommons/hive#14798). Empty when not sandboxed.
	SandboxRuntime string `json:"sandboxRuntime,omitempty"`
	// SandboxWarnings are the boot/reload preflight findings for this agent's
	// sandbox runtime (openshell or substrate), from the stored
	// config.AgentSandboxGateReport; no preflight runs on the status path.
	SandboxWarnings []string `json:"sandbox_warnings,omitempty"`
	LastError       string   `json:"lastError,omitempty"`
	StallNudges     int      `json:"stallNudges,omitempty"`
	StallRecoveries int      `json:"stallRecoveries,omitempty"`
	ActionNudges    int      `json:"actionNudges,omitempty"`
	TransientNudges int      `json:"transientNudges,omitempty"`
	// SessionRssMb is the resident memory of the agent's CLI process tree
	// (MiB) and SessionAge how long the current CLI session has been up,
	// both sampled on the health tick (#14842). SessionRecycles counts
	// RSS/age-budget recycles since boot.
	SessionRssMb    int    `json:"sessionRssMb,omitempty"`
	SessionAge      string `json:"sessionAge,omitempty"`
	SessionRecycles int    `json:"sessionRecycles,omitempty"`
	CIPollNudges    int    `json:"ciPollNudges,omitempty"`
	// LastAction is the last issue or PR the agent acted on through the hive
	// (#10925); see FrontendAgentLastAction.
	LastAction *FrontendAgentLastAction `json:"lastAction,omitempty"`
	// KickOutcome is how the last kicked turn ENDED (#7421): "question" (asked
	// the operator what to do — a defect), "stand-down" (policy refusal —
	// blocked), "no-op" (reported nothing produced) or "ended". Empty while
	// the turn is still running. KickOutcomeReason is the deciding pane line.
	KickOutcome       string `json:"kickOutcome,omitempty"`
	KickOutcomeReason string `json:"kickOutcomeReason,omitempty"`
	// RepeatFailureCheck is the repeat-failure check state (#14550): "on",
	// "not_covered" or "no_data", with RepeatFailureCheckMessage as the row
	// text. RepeatFailureNote is "Repeating failure: `<command>` failed N
	// times in M min (exit S)" while a command repeats. All empty while the
	// check is off, so the row shows nothing. Monitor only: never pauses.
	RepeatFailureCheck        string `json:"repeatFailureCheck,omitempty"`
	RepeatFailureCheckMessage string `json:"repeatFailureCheckMessage,omitempty"`
	RepeatFailureNote         string `json:"repeatFailureNote,omitempty"`
	// Run is the live per-run figure (#14576): this kick's estimated cost,
	// tokens, elapsed time, last visible test result and files changed.
	// Present only while Busy is "working".
	Run *FrontendAgentRun `json:"run,omitempty"`
	// BackendAuth* surfaces this agent's backend-auth canary (#6558): derived
	// from the same classifyProviderError verdict as StructuredStatus's
	// "blocked: inference" evidence, so the dashboard can render an explicit
	// auth-health badge without re-parsing StatusEvidence prose. Empty status
	// means ok — also what a legacy agent that predates the field reports.
	BackendAuthStatus    string `json:"backendAuthStatus,omitempty"`
	BackendAuthSince     string `json:"backendAuthSince,omitempty"`
	BackendAuthLastError string `json:"backendAuthLastError,omitempty"`
	// BackendAuthRefreshable is claude.HasUsableToken over this agent's own
	// credential (ADR-0024): true = a CLI restart heals an expired access
	// token, false = a human must log in. Absent for backends with no
	// verified refresh semantics.
	BackendAuthRefreshable *bool `json:"backendAuthRefreshable,omitempty"`
	// QuotaExhausted mirrors crux.Process.QuotaExhausted (#18111): the pane
	// poll saw a provider quota refusal (e.g. Copilot "exceeded your monthly
	// quota"). Unlike BackendAuthStatus "quota" it covers every backend, so
	// the dashboard can paint the agent "out of quota" instead of green.
	QuotaExhausted bool `json:"quotaExhausted,omitempty"`
	// InferenceLastError is the full text of the most recent inference error
	// hive's proxy returned to this agent (#11761), shown while Claude Code's
	// own retry line is still clipped to one pane row. Empty when unknown,
	// stale, or cleared by a later successful call.
	InferenceLastError   string `json:"inferenceLastError,omitempty"`
	InferenceLastErrorAt string `json:"inferenceLastErrorAt,omitempty"`
	// Conditions is the watchdog reconciler's observed-truth condition set
	// (Ready/Authenticated/Producing — RFC #4665), replacing trust in the
	// State config echo. Empty until the watchdog's first sweep.
	Conditions []watchdog.Condition `json:"conditions,omitempty"`
	// WatchdogMode is the authority the watchdog was running under when it
	// published Conditions. The UI needs it to say whether a condition implied
	// an action that was actually TAKEN: in observe mode a "crash-looping"
	// verdict means the agent was NOT paused, and a reader must not conclude
	// otherwise.
	WatchdogMode string `json:"watchdogMode,omitempty"`
	// Enabled mirrors the CONFIG flag, not a runtime state, and is the only
	// thing that distinguishes "switched off on purpose" from "stopped because
	// something broke" — State reads "stopped" for both.
	//
	// A disabled agent reaches this payload at all because ApplyPack adds every
	// pack agent to the runtime roster and gates only the Start on Enabled
	// (api_packs.go), which is deliberate: the card is how an operator turns
	// the agent on. But without this field the card cannot say so, and it
	// offers a terminal and a full log for an agent that has never had a tmux
	// session — a dead end that reports "no tmux socket found for session
	// hive-<name>".
	//
	// NOT omitempty: false is the meaningful value here, and omitempty would
	// erase exactly the case this exists to report.
	Enabled bool `json:"enabled"`

	// UnscheduledInMode: some governor mode names this agent, but the
	// current one does not (nor idle, which every mode inherits), so the
	// governor will not kick it until the mode changes — the surge-only
	// reviewer of #7474. Disjoint from OffByCadence (an explicit pause/off
	// entry) and NoCadence (no entry in any mode). CadenceModes lists the
	// modes that DO schedule it, threshold order, so the card can say "only
	// in surge".
	UnscheduledInMode bool     `json:"unscheduledInMode"`
	CadenceModes      []string `json:"cadenceModes,omitempty"`

	// BlockedReason is the operator-facing WHY behind StructuredStatus ==
	// "BLOCKED" (#14409): StatusEvidence with its "blocked:" prefix stripped,
	// so Hive Chat and the Agents page read the same reason from the same
	// payload. BlockedSince is when that block was first observed, where the
	// underlying record carries a timestamp (auth canary, inference error,
	// policy stand-down, first restart of a crash loop); empty otherwise.
	BlockedReason string `json:"blockedReason,omitempty"`
	BlockedSince  string `json:"blockedSince,omitempty"`
	// KickOutcomeAt is when the last kicked turn was observed to END — the
	// "last completed run" the chat answers "which agent completed last" from.
	KickOutcomeAt string `json:"kickOutcomeAt,omitempty"`
}

// FrontendConfiguredAgent is the secret-free config inventory used by the
// dashboard to surface agents that have no runtime process (notably agents
// configured with enabled: false). Runtime details remain in FrontendAgent.
type FrontendConfiguredAgent struct {
	Name         string `json:"name"`
	DisplayName  string `json:"displayName,omitempty"`
	Description  string `json:"description,omitempty"`
	SortOrder    int    `json:"sortOrder"`
	Emoji        string `json:"emoji,omitempty"`
	Color        string `json:"color,omitempty"`
	Enabled      bool   `json:"enabled"`
	ModelOwner   string `json:"modelOwner,omitempty"`
	BackendOwner string `json:"backendOwner,omitempty"`
	// Mode/ModeEmoji are resolved the same way buildAgents resolves them for a
	// running agent: the agent's own Mode override if set, else the ACMM level
	// default. A disabled agent has no runtime entry, so without these the
	// sidebar cannot say what the agent WOULD do once enabled — which is the
	// one thing an operator wants to check before enabling it.
	Mode      string `json:"mode,omitempty"`
	ModeEmoji string `json:"modeEmoji,omitempty"`
}

type FrontendActionableNow struct {
	Issues        int                         `json:"issues"`
	PRs           int                         `json:"prs"`
	Total         int                         `json:"total"`
	Equation      *FrontendActionableEquation `json:"equation,omitempty"`
	IssueEquation *FrontendActionableEquation `json:"issueEquation,omitempty"`
	PREquation    *FrontendActionableEquation `json:"prEquation,omitempty"`
	Outside       *FrontendActionableOutside  `json:"outside,omitempty"`
}

type FrontendActionableEquation struct {
	Kind       string                           `json:"kind,omitempty"`
	Open       int                              `json:"open,omitempty"`
	OpenIssues int                              `json:"openIssues"`
	OpenPRs    int                              `json:"openPrs"`
	TotalOpen  int                              `json:"totalOpen"`
	Result     int                              `json:"result,omitempty"`
	Terms      []FrontendActionableEquationTerm `json:"terms"`
	Text       string                           `json:"text"`
	Title      string                           `json:"title,omitempty"`
}

type FrontendActionableEquationTerm struct {
	Key       string                            `json:"key"`
	Label     string                            `json:"label"`
	Count     int                               `json:"count"`
	Breakdown []FrontendActionableBreakdownTerm `json:"breakdown,omitempty"`
	Rule      string                            `json:"rule,omitempty"`
}

type FrontendActionableOutside struct {
	Count     int                               `json:"count"`
	Breakdown []FrontendActionableBreakdownTerm `json:"breakdown"`
}

type FrontendActionableBreakdownTerm struct {
	Key          string `json:"key"`
	Label        string `json:"label"`
	Count        int    `json:"count"`
	Rule         string `json:"rule"`
	SettingPath  string `json:"settingPath"`
	SettingValue string `json:"settingValue"`
	HowToChange  string `json:"howToChange"`
	SettingsTab  string `json:"settingsTab,omitempty"`
	DocsHref     string `json:"docsHref,omitempty"`
}

type FrontendGovernor struct {
	Active            bool               `json:"active"`
	Mode              string             `json:"mode"`
	Issues            int                `json:"issues"`
	PRs               int                `json:"prs"`
	Thresholds        FrontendThresholds `json:"thresholds"`
	NextKick          string             `json:"nextKick,omitempty"`
	SuppressedLanes   []string           `json:"suppressed_lanes,omitempty"`
	LaneQueueDepths   map[string]int     `json:"lane_queue_depths,omitempty"`
	LanePauseReasons  map[string]string  `json:"lane_pause_reasons,omitempty"`
	QualifiedStandbys map[string]int     `json:"qualified_standbys,omitempty"`
	SuspendedStandbys map[string]int     `json:"suspended_standbys,omitempty"`
	// CoveredLanes are the contributor-first lanes (agents.<name>.contributor_first)
	// whose resident kicks the governor is withholding because a connected
	// contributor relay is acting as the role, keyed by agent name.
	CoveredLanes map[string]FrontendLaneCoverage `json:"covered_lanes,omitempty"`
	NextKickAt   string                          `json:"nextKickAt,omitempty"`
	NextKickIn   string                          `json:"nextKickIn,omitempty"`
	NextAgents   []string                        `json:"nextAgents,omitempty"`
	// ProducerMaxIssues is the hive's cap on how many issues one producer
	// turn files (producer_max_issues, under governor, hivecommons/hive#28748):
	// 0 when the hive states no number. The worker autoscaler reads it to
	// know when to stand back from HIVE_PRODUCER_MAX_ISSUES.
	ProducerMaxIssues int `json:"producerMaxIssues,omitempty"`
	// ProducerMaxIssuesByRole is governor.producer_max_issues_by_role, the
	// per-role overrides of ProducerMaxIssues. nil when none are set.
	ProducerMaxIssuesByRole map[string]int `json:"producerMaxIssuesByRole,omitempty"`
}

// FrontendLaneCoverage is one contributor-first lane the governor is
// withholding kicks for: who covers it, since when, and — while no relay
// covers it — when the resident agent resumes. Times are RFC 3339.
type FrontendLaneCoverage struct {
	Contributors []string `json:"contributors,omitempty"`
	Since        string   `json:"since,omitempty"`
	LastSeen     string   `json:"last_seen,omitempty"`
	GraceUntil   string   `json:"grace_until,omitempty"`
}

type FrontendThresholds struct {
	Quiet int `json:"quiet"`
	Busy  int `json:"busy"`
	Surge int `json:"surge"`
}

type FrontendTokens struct {
	LookbackHours int                            `json:"lookbackHours"`
	Sessions      []FrontendSession              `json:"sessions"`
	Totals        FrontendTokenTotals            `json:"totals"`
	ByAgent       map[string]FrontendTokenBucket `json:"byAgent"`
	ByModel       map[string]FrontendTokenBucket `json:"byModel"`
	// ByAgentModel maps an agent name to the RESOLVED model of its most
	// recently active session. An agent whose config model is a routing alias
	// ("auto"/"default") resolves at runtime to a concrete model (e.g. copilot
	// "auto" → gpt-5.3-codex); the resolved id is parsed from session logs into
	// SessionSummary.Model. The frontend uses this so an auto-mode agent's
	// "running agents" badge lands on the resolved-model row where its tokens
	// actually accrue, instead of showing nothing on that row.
	ByAgentModel map[string]string `json:"byAgentModel"`
	// CoinsByAgent is the Bobcoins bobshell 2.x recorded per agent. Separate
	// from ByAgent because those agents have coins and no token counts.
	CoinsByAgent map[string]float64 `json:"coinsByAgent,omitempty"`
}

type FrontendTokenTotals struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	CacheRead   int64 `json:"cacheRead"`
	CacheCreate int64 `json:"cacheCreate"`
	Messages    int   `json:"messages"`
	Sessions    int   `json:"sessions"`
}

type FrontendTokenBucket struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheRead     int64 `json:"cacheRead"`
	CacheCreate   int64 `json:"cacheCreate,omitempty"`
	Messages      int   `json:"messages,omitempty"`
	Sessions      int   `json:"sessions,omitempty"`
	AvgPerSession int64 `json:"avgPerSession,omitempty"`
}

// FrontendSession represents an individual CLI session for the Active Sessions list.
type FrontendSession struct {
	ID         string `json:"id"`
	Agent      string `json:"agent"`
	Model      string `json:"model"`
	Total      int64  `json:"total"`
	Messages   int    `json:"messages"`
	LastActive string `json:"lastActive,omitempty"`
	Estimated  bool   `json:"estimated,omitempty"`
}

// FrontendRestartRefresh describes the post-restart window in which the
// Overview serves the snapshot restored from disk (FrontendStatus.RestartRefresh).
type FrontendRestartRefresh struct {
	// RestoredAt (RFC 3339) is when this process read the snapshot back.
	RestoredAt string `json:"restoredAt"`
	// SnapshotAt (RFC 3339) is when the restored snapshot was last read
	// from GitHub by the previous process.
	SnapshotAt string `json:"snapshotAt,omitempty"`
	// ReposScanned is how many unpaused configured repos already have a
	// fresh read this process; ReposTotal is the unpaused configured count.
	ReposScanned int `json:"reposScanned"`
	ReposTotal   int `json:"reposTotal"`
}

// FrontendReferenceRepo is one project.reference_repos entry for the repos
// card: the slug and its tier ("read-only", "issues", "prs", "issues+prs").
// It deliberately carries no ACMM, work-item or pause fields (#18021).
type FrontendReferenceRepo struct {
	Full string `json:"full"`
	Tier string `json:"tier"`
	// ReferenceTier repeats Tier under the name API consumers key on to tell
	// a reference entry from a managed repo row (hivecommons/hive#18021).
	ReferenceTier string `json:"reference_tier"`
	// DerivedFrom is the "owner/repo#N" request issue a derived entry came
	// from (hivecommons/hive#18139); empty for a hand-written entry.
	DerivedFrom string `json:"derived_from,omitempty"`
	// DerivedFromURL is the web link to that request issue on the hive's
	// GitHub host, so the dashboard links "from owner/repo#N" without
	// re-deriving the host (hivecommons/hive#18161); empty when DerivedFrom
	// is empty or not an "owner/repo#N" reference.
	DerivedFromURL string `json:"derived_from_url,omitempty"`
	// CredentialState is a derived entry's resolved credential:
	// "write-tier", "read-only" or "unresolved" (hivecommons/hive#18158);
	// CredentialReason says why when it is not write-tier.
	CredentialState  string `json:"credential_state,omitempty"`
	CredentialReason string `json:"credential_reason,omitempty"`
	// CredentialLogin is the GitHub login the writes appear under
	// (hivecommons/hive#18197): the hive owner's, or a write_token_file's.
	CredentialLogin string `json:"credential_login,omitempty"`
	// CredentialIdentity says which identity that login is ("bot", "owner"
	// or "token_file") and CredentialNote why, per
	// project.remote_write_identity (hivecommons/hive#18516).
	CredentialIdentity string `json:"credential_identity,omitempty"`
	CredentialNote     string `json:"credential_note,omitempty"`
}

type FrontendRepo struct {
	Name             string `json:"name"`
	Full             string `json:"full"`
	Issues           int    `json:"issues"`
	PRs              int    `json:"prs"`
	Mode             string `json:"mode,omitempty"`
	CountsIncomplete bool   `json:"countsIncomplete,omitempty"`
	// CountsStale means this repo's counts are last-good figures: either the
	// previous successful enumeration because GitHub refused this pass's fetch
	// transiently (rate limit, 5xx; see github.ActionableResult.StaleRepos) or
	// the forgestate cache's last-good open totals after a failed reconcile
	// (hivecommons/hive#13376).
	CountsStale bool `json:"countsStale,omitempty"`
	// CountsStaleSince (RFC 3339) is when the stale figures were last read
	// for real; set with CountsStale.
	CountsStaleSince string `json:"countsStaleSince,omitempty"`
	// UnlistedIssues / UnlistedPRs are open items the enumeration or the
	// forgestate cache reported in its totals but could not list as item
	// rows. Issues/PRs count only listed items (the canonical open-items set,
	// open_items.go), so these are shown beside the total, not inside it.
	UnlistedIssues int `json:"unlistedIssues,omitempty"`
	UnlistedPRs    int `json:"unlistedPrs,omitempty"`
	// IssuesSyncing means the repo lists open pull requests but no open
	// issues while its issue side is stale or unlisted: the issue list has
	// not come back for real yet, so the printed 0 is a pending fetch, not
	// an empty backlog (hosted hive, 2026-10-22). Set by markIssuesSyncing.
	IssuesSyncing bool `json:"issuesSyncing,omitempty"`
	// CIPressure is the repo's CI queue level (normal|busy|saturated), queued
	// count and oldest queued age (hivecommons/hive#22649); observe only.
	CIPressure    *github.CIPressureStatus  `json:"ciPressure,omitempty"`
	WorkBreakdown *github.RepoWorkBreakdown `json:"workBreakdown,omitempty"`
	SLA           *timeline.SLARepoReport   `json:"sla,omitempty"`
	// ActionableIssues and OpenPrs are the items the agents may act on: the
	// enumeration's actionable sets, minus anything held or exempt. Every
	// automated consumer — the contribute queue, the mergeable counter, the
	// PR list behind /api/prs — reads these two and only these two.
	ActionableIssues []any `json:"actionableIssues"`
	OpenPrs          []any `json:"openPrs"`
	// HeldIssues and HeldPrs are the repo's items parked behind a hold label
	// (github.HoldLabels): the enumeration moves them out of the actionable
	// sets, so they used to be invisible on the card even though the Issues /
	// PRs numbers counted them — a card reading "3 PRs" with no PR pill under
	// it (hivecommons/hive#7896). They are display-only: kept apart from
	// OpenPrs on purpose so the hold gate stays exactly where it was and no
	// automated consumer can pick a held item up by reading the snapshot.
	// HeldPrs carries github.PullRequest values (from PRs.Held, so drafts are
	// excluded exactly as they are from OpenPrs); HeldIssues carries
	// github.HoldItem values, which is all the enumeration keeps for a held
	// issue.
	HeldIssues []any `json:"heldIssues"`
	HeldPrs    []any `json:"heldPrs"`
	// NonActionableIssues are display-only issue records for the counted
	// buckets that are intentionally outside the agent lane (advisory,
	// filtered, reporter triage, and similar named exclusions). They keep the
	// repo card's total honest without adding anything to the queues.
	NonActionableIssues []any `json:"nonActionableIssues,omitempty"`
	// ACMMLevel is the repository's effective ACMM level
	// (Config.EffectiveACMMLevelForRepo: the hive level, lowered by a
	// repository-policy override). The card's L5/L6 collapse and the inbox
	// empty-state wording read it, because the status payload's own
	// acmmLevel is hive-wide.
	ACMMLevel int `json:"acmmLevel"`
	// Ownership is the your-turn decision for every issue and PR row above,
	// keyed by ownershipKey and computed once per status refresh
	// (applyOwnershipDecisions). Response copies attach each decision to its
	// row; it is not serialized here.
	Ownership map[string]Ownership `json:"-"`
	// ownershipURLs maps the same keys to each item's GitHub URL, for the
	// ownership_transition audit entry written by the status refresh.
	ownershipURLs map[string]string
	// ownershipDataMissing is set when the snapshot was built without
	// enumeration data, so the rows cannot show that an item left.
	ownershipDataMissing bool
	// NonActionablePrs are display-only github.RepoWorkPR records of the open
	// PRs the enumeration sidelined (drafts, exempt labels) so the Hive
	// activity monitor can list every open PR (hivecommons/hive#12682).
	// Like NonActionableIssues they feed no queue.
	NonActionablePrs []any `json:"nonActionablePrs,omitempty"`
	// Paused and its provenance (#6203). A paused repo still gets a card —
	// that is the point of pause over deleting it from project.repos — so the
	// card has to say so, or a deliberately quiet repo is indistinguishable
	// from one nobody has gotten to. By/At/Reason answer the question an
	// unexplained pause always raises a week later (#4041/#4042): who did this,
	// when, and why.
	Paused      bool   `json:"paused,omitempty"`
	PausedBy    string `json:"pausedBy,omitempty"`
	PausedAt    string `json:"pausedAt,omitempty"`
	PauseReason string `json:"pauseReason,omitempty"`
	// Archived is set when GitHub reports the repo archived. Such a repo is
	// also Paused, and there is nothing to resume until it is unarchived.
	Archived bool `json:"archived,omitempty"`
	// RedMain is the repo's red-main circuit breaker fact (#13630) and
	// RedMainLine its card summary: "main red since <time> on <check>; fix:
	// #N waiting on <who>". Empty while the default branch is green.
	RedMain     *github.RedMainFact `json:"redMain,omitempty"`
	RedMainLine string              `json:"redMainLine,omitempty"`
	// YourTurn is the repository's your-turn critical path summary
	// (hivecommons/hive#13646): the your-turn items ordered by how many
	// others they unblock, the dependents collapsed under their root cause,
	// the root-cause counts and the red-main banner input. CriticalPath is
	// the per-row half, keyed by ownershipKey like Ownership; response
	// copies attach each entry to its row (computeCriticalPath).
	YourTurn     *RepoYourTurn           `json:"yourTurn,omitempty"`
	CriticalPath map[string]CriticalPath `json:"-"`
	AutoMerge    bool                    `json:"autoMerge"`
	// MergeStrategy is the repo's merge_strategy (direct or hive-serialized).
	MergeStrategy string `json:"mergeStrategy"`
	// OpenPRsMode is the repo's own open-PRs mode (on, off, workflow_only;
	// repo_policies[].open_prs) and OpenPRsModeEffective the mode in force after
	// the hive-wide project.open_prs switch. The repo card's select shows
	// the first and says so when the second differs.
	// (OpenPrs above is the list of open PRs; these are not.)
	OpenPRsMode          string `json:"openPrsMode,omitempty"`
	OpenPRsModeEffective string `json:"openPrsModeEffective,omitempty"`
	// RequireCurrentBase is the effective current-base gate for this repo
	// (auto_merge.require_current_base / skip_current_base over the hive-wide
	// default, hivecommons/hive#15335); the repo card shows a "current-base"
	// chip when it is on.
	RequireCurrentBase bool `json:"requireCurrentBase,omitempty"`
	// Upstream is the upstream a fork repo follows (hivecommons/hive#11433):
	// the repo's upstream_watch entry, resolved to the fork parent once the
	// watch has run. Empty for a repo that is not in the watch. UpstreamWatchOn
	// says whether the watch is switched on, and UpstreamLastCheck is the RFC3339
	// time of the last check, empty when the fork was never checked.
	Upstream          string `json:"upstream,omitempty"`
	UpstreamWatchOn   bool   `json:"upstreamWatchOn,omitempty"`
	UpstreamLastCheck string `json:"upstreamLastCheck,omitempty"`
	// Forge is the source forge the repo lives on — "github", "gitlab" or
	// "gitea" (Gitea and Forgejo) — from the project forge setting (hivecommons/hive#14115),
	// so the card names the right host instead of always reading github.com.
	// ForgeURL is the instance web root for a GitLab or Gitea forge, used for
	// the card's links; it is empty for GitHub, whose host the SPA already reads
	// from /api/config.
	Forge    string `json:"forge"`
	ForgeURL string `json:"forgeUrl,omitempty"`
	// AgentsMd is what the last kick did with this repo's AGENTS.md
	// (hivecommons/hive#18495): file size, effective cap, injected size and
	// any sections dropped by the cap. Nil until a kick has read the file.
	AgentsMd *agentsmd.InjectionStatus `json:"agentsMd,omitempty"`
	// RoleCoverage is every running agent role's coverage of this repository
	// (hivecommons/hive#28769): the per-repo transpose of the role-repos
	// answer the workers act on, so the dashboard shows which roles cover it
	// and names the setting that restricts a role that does not. Empty while
	// the hive has no running role.
	RoleCoverage []FrontendRepoRoleCoverage `json:"roleCoverage,omitempty"`
	// CoverageHeld names the write-restricting settings in force on this
	// repository (open_prs:off, open_prs:workflow_only, auto_merge:off, the
	// role-repos vocabulary): the repository stays covered by its roles
	// while these hold its writes back (hivecommons/hive#28769).
	CoverageHeld []string `json:"coverageHeld,omitempty"`
	// The producer rotation flag (hivecommons/hive#28769): the evidence over
	// time behind the coverage above. LastProducerVisit is the last producer
	// visit recorded from a turn report (RFC3339, empty when none is);
	// ProducerRotationSeconds is the expected rotation window (a producer
	// cadence interval times the repositories that role covers); and
	// ProducerRotationOverdue flags a managed repository no producer has
	// visited within that window — the incident the issue opened on, two
	// repositories covered on paper that no producer pass ever reached.
	// Empty window means no expectation is known, and a hive whose
	// producers report nothing flags nothing.
	LastProducerVisit       string `json:"lastProducerVisit,omitempty"`
	ProducerRotationSeconds int64  `json:"producerRotationSeconds,omitempty"`
	ProducerRotationOverdue bool   `json:"producerRotationOverdue,omitempty"`
}

type FrontendBeads struct {
	Workers    int `json:"workers"`
	Supervisor int `json:"supervisor"`
}

// FrontendPlanning is the governor-facing PLANNING metric block (Phase 2
// planning intelligence). It is computed from bead metadata (parent_epic +
// plan_status) across all bead stores.
// PlanIssueLink is the compact issue→plan join the frontend needs to decorate
// an issue pill: where the plan lives, what state it is in, and its progress.
type PlanIssueLink struct {
	EpicID        string `json:"epicId"`
	Agent         string `json:"agent"`
	IssueRepo     string `json:"issueRepo"`
	IssueNumber   string `json:"issueNumber"`
	State         string `json:"state"`
	ChildrenOpen  int    `json:"childrenOpen"`
	ChildrenTotal int    `json:"childrenTotal"`
}

// PlanWaitItem is one plan that needs a human: Reason is the plan state
// ("review" or "stuck"), Issue is "owner/repo#N" or "" for bd-created epics.
type PlanWaitItem struct {
	EpicID    string `json:"epicId"`
	EpicTitle string `json:"epicTitle"`
	Issue     string `json:"issue,omitempty"`
	Reason    string `json:"reason"`
}

type FrontendPlanning struct {
	// Available is true only when planning is usable at the current ACMM level
	// (>= 5, where the architect that decomposes plans is scheduled). The
	// governor PLANNING tile renders only when this is true, so it never shows a
	// misleading "0 plans" at levels where planning can't run at all.
	Available bool `json:"available"`
	// ActivePlans counts epics that have been decomposed (carry a plan_status),
	// i.e. plans currently in flight (draft or approved).
	ActivePlans int `json:"active_plans"`
	// AwaitingReview counts epics whose plan_status is draft — the
	// human-action-required state the governor tile highlights.
	AwaitingReview int `json:"awaiting_review"`
	// Decomposing counts approved plans that still have open (unfinished)
	// children — plans actively being executed by agents.
	Decomposing int `json:"decomposing"`
	// Replans24h counts plans re-decomposed in the last 24h by the Phase 3
	// governor stall-replan loop, derived from each epic's last_replan_at
	// metadata.
	Replans24h int `json:"replans_24h"`
	// PendingDecompose counts epics minted from an issue (Phase 4) that are
	// accepted but not yet decomposed by the architect (decompose_pending). While
	// >0 there is planning work queued for the architect.
	PendingDecompose int `json:"pending_decompose"`
	// StuckDecompose counts pending epics the architect was kicked
	// planning.DecomposeMaxAttempts times for without producing children
	// (decompose_failed). They are NOT in PendingDecompose: the tile must show
	// them as stuck, not as work the architect is about to do
	// (hivecommons/hive#8010).
	StuckDecompose int `json:"stuck_decompose"`
	// ArchitectPaused is true when >=1 plan is pending AND the architect is paused,
	// so nothing will be built until the operator resumes it. The tile shows the
	// "architect is paused" message when this is set.
	ArchitectPaused bool `json:"architect_paused"`
	// Issues links each issue-sourced plan back to its GitHub issue so the
	// REPOSITORIES issue pills can show the plan's state chip instead of a bare
	// Plan button (hivecommons/hive#8011). Keyed client-side on repo#number.
	Issues []PlanIssueLink `json:"issues,omitempty"`
	// WaitingOnHuman lists the plans parked on a person — awaiting review or
	// stuck — so the PLANNING tile can say WHICH ones, not just how many.
	WaitingOnHuman []PlanWaitItem `json:"waiting_on_human,omitempty"`
}

type FrontendBudget struct {
	WeeklyBudget    int64   `json:"BUDGET_WEEKLY"`
	Used            int64   `json:"BUDGET_USED"`
	Remaining       int64   `json:"BUDGET_REMAINING"`
	CoinBudget      float64 `json:"COIN_BUDGET,omitempty"`
	CoinsUsed       float64 `json:"COINS_USED,omitempty"`
	CoinsRemaining  float64 `json:"COINS_REMAINING,omitempty"`
	CoinLabel       string  `json:"COIN_LABEL,omitempty"`
	USDBudget       float64 `json:"USD_BUDGET,omitempty"`
	USDUsed         float64 `json:"USD_USED,omitempty"`
	USDRemaining    float64 `json:"USD_REMAINING,omitempty"`
	ExhaustedUnit   string  `json:"BUDGET_EXHAUSTED_UNIT,omitempty"`
	PctUsed         float64 `json:"BUDGET_PCT_USED"`
	BurnRateHourly  float64 `json:"BURN_RATE_HOURLY"`
	BurnRateInstant float64 `json:"BURN_RATE_INSTANT"`
	HoursElapsed    float64 `json:"HOURS_ELAPSED"`
	HoursRemaining  float64 `json:"HOURS_REMAINING"`
	ProjectedWeekly int64   `json:"PROJECTED_WEEKLY"`
	ProjectedPct    float64 `json:"PROJECTED_PCT"`
	// WindowHoursRemaining is wall-clock time until the current budget period
	// resets. HoursRemaining above is instead how long the remaining token
	// allowance would last at the observed burn rate.
	WindowHoursRemaining float64 `json:"WINDOW_HOURS_REMAINING"`
	LastUpdated          string  `json:"LAST_UPDATED"`
	// Exhausted is true when the weekly limit is set and window spend has
	// reached it — the governor is suppressing kicks for non-exempt agents.
	Exhausted bool `json:"BUDGET_EXHAUSTED"`
	// WindowEndsAt is when the current budget window rolls (RFC3339);
	// empty unless a weekly limit is set and a window is open.
	WindowEndsAt string `json:"WINDOW_ENDS_AT"`
	// WindowStartsAt is when the current window opened (RFC3339), i.e. the last
	// reset. Additive (#4298): it is what lets a usage graph mark where the
	// resets fell, and what bounds each row of the per-window history. Empty
	// under exactly the same conditions as WindowEndsAt.
	WindowStartsAt string `json:"WINDOW_STARTS_AT,omitempty"`
}

type FrontendCadence struct {
	Agent      string `json:"agent"`
	Idle       string `json:"idle"`
	Quiet      string `json:"quiet"`
	Busy       string `json:"busy"`
	Surge      string `json:"surge"`
	IdleTitle  string `json:"idleTitle,omitempty"`
	QuietTitle string `json:"quietTitle,omitempty"`
	BusyTitle  string `json:"busyTitle,omitempty"`
	SurgeTitle string `json:"surgeTitle,omitempty"`
}

type FrontendHold struct {
	Issues int   `json:"issues"`
	PRs    int   `json:"prs"`
	Total  int   `json:"total"`
	Items  []any `json:"items"`
}

// TokenSparklineEntry is a single timestamped snapshot of token metrics,
// persisted to disk so sparklines survive container restarts.
type TokenSparklineEntry struct {
	Timestamp   int64            `json:"t"`
	Input       int64            `json:"tokenInput"`
	Output      int64            `json:"tokenOutput"`
	CacheRead   int64            `json:"tokenCacheRead"`
	CacheCreate int64            `json:"tokenCacheCreate"`
	Messages    int              `json:"tokenMessages"`
	ByAgent     map[string]int64 `json:"tokens,omitempty"`
	ByModel     map[string]int64 `json:"tokenModels,omitempty"`
}

// tokenSparklineMaxEntries caps the on-disk history to ~24h at 5-min intervals.
const tokenSparklineMaxEntries = 288

const (
	dashboardFallbackOwnerUser = "owner"
	dashboardInternalActorUser = "internal"
)

// FactHistoryEntry records a total-facts snapshot at a point in time.
type FactHistoryEntry struct {
	Timestamp int64 `json:"t"`
	Count     int   `json:"count"`
}

// factHistoryMaxEntries caps the fact sparkline to ~30 days at 5-min intervals.
const factHistoryMaxEntries = 8640

// factHistoryMinIntervalMs prevents recording more than once per 5 minutes (ms).
const factHistoryMinIntervalMs = 300_000

// CostHistoryEntry records an estimated-cost ($) snapshot at a point in time.
// USD is the all-time cumulative estimated total (token counts × list prices),
// the same figure GET /api/cost returns.
type CostHistoryEntry struct {
	Timestamp int64   `json:"t"`
	USD       float64 `json:"usd"`
	// Agents maps agent name → cumulative estimated $ at this snapshot,
	// enabling per-agent spend-over-window on the client. Omitted on entries
	// recorded before this field existed.
	Agents map[string]float64 `json:"agents,omitempty"`
	// Models maps model name → cumulative token/cost snapshot, feeding the
	// per-model mini sparklines in the cost table. Omitted on older entries.
	Models map[string]CostModelSnap `json:"models,omitempty"`
	// AgentTokens maps agent name → cumulative token counters at this
	// snapshot, beside Agents' dollars, so a window can report each agent's
	// tokens as well as its spend (GET /api/cost/agents, #18968). Omitted on
	// entries recorded before this field existed; a window over those reads
	// the agent's tokens as unknown, never as zero.
	AgentTokens map[string]CostAgentSnap `json:"agent_tokens,omitempty"`
}

// CostModelSnap is one model's cumulative counters at a history snapshot.
type CostModelSnap struct {
	Input  int64   `json:"i"`
	Output int64   `json:"o"`
	USD    float64 `json:"usd"`
}

// costHistoryMaxEntries caps the cost sparkline to ~30 days at 5-min intervals,
// mirroring factHistoryMaxEntries.
const costHistoryMaxEntries = 8640

// costHistoryMinIntervalMs prevents recording more than once per 5 minutes (ms),
// mirroring factHistoryMinIntervalMs.
const costHistoryMinIntervalMs = 300_000

// TrendHistoryEntry records a point-in-time snapshot of the governor / per-repo
// / beads / system-gauge trends that were previously kept only in the browser's
// localStorage (hive_sparkline_history) and thus lost on a pod restart or a new
// viewer. Persisting these server-side (same ring-buffer + PVC-seed treatment
// as the fact/cost histories) makes the corresponding sparklines survive
// restarts and render immediately for any viewer.
type TrendHistoryEntry struct {
	Timestamp int64 `json:"t"`
	// Governor actionable counts.
	GovIssues int `json:"govIssues"`
	GovPrs    int `json:"govPrs"`
	GovTotal  int `json:"govTotal"`
	GovHold   int `json:"govHold"`
	// YourTurnRootIssues / YourTurnRootPrs are the collapsed your-turn root
	// causes (FrontendYourTurn) the phone widget plots. Pointers so entries
	// recorded before they existed omit them instead of reading 0.
	YourTurnRootIssues *int `json:"yourTurnRootIssues,omitempty"`
	YourTurnRootPrs    *int `json:"yourTurnRootPrs,omitempty"`
	// Overview KPI row counts. These are sampled with the same persisted ring as
	// the governor pressure history so the Admin overview tiles have restart-safe
	// sparkline data without a second PVC file.
	OverviewKPI        bool `json:"overviewKPI,omitempty"`
	OverviewOpenIssues int  `json:"overviewOpenIssues,omitempty"`
	OverviewOpenPRs    int  `json:"overviewOpenPrs,omitempty"`
	OverviewActionable int  `json:"overviewActionable,omitempty"`
	OverviewHeld       int  `json:"overviewHeld,omitempty"`
	OverviewYourTurn   int  `json:"overviewYourTurn,omitempty"`
	OverviewWaiting    int  `json:"overviewWaiting,omitempty"`
	OverviewBlocked    int  `json:"overviewBlocked,omitempty"`
	OverviewOutside    int  `json:"overviewOutside,omitempty"`
	OverviewCoverageOK bool `json:"overviewCoverageOK,omitempty"`
	OverviewCoverage   int  `json:"overviewCoverage,omitempty"`

	OverviewCardSamples // the Overview card's six tiles (overview_card.go)

	// Beads worker/supervisor counts.
	BeadsWorkers    int `json:"beadsWorkers"`
	BeadsSupervisor int `json:"beadsSupervisor"`
	// Repos maps repo name → issues/prs at this snapshot. Omitted when empty.
	Repos map[string]TrendRepoSnap `json:"repos,omitempty"`
	// System gauges (disk/mem/cpu percent). Pointer so an entry recorded when
	// systemResources was unavailable omits the field rather than reporting 0.
	System *TrendSystemSnap `json:"system,omitempty"`
}

// TrendRepoSnap is one repo's actionable issue/PR counts at a snapshot.
type TrendRepoSnap struct {
	Issues int `json:"issues"`
	PRs    int `json:"prs"`
}

// TrendSystemSnap is the disk/mem/cpu percentages at a snapshot.
type TrendSystemSnap struct {
	DiskPct float64 `json:"diskPct"`
	MemPct  float64 `json:"memPct"`
	CpuPct  float64 `json:"cpuPct"`
}

// trendHistoryMaxEntries caps the trend sparklines to ~30 days at 5-min
// intervals, mirroring factHistoryMaxEntries / costHistoryMaxEntries.
const trendHistoryMaxEntries = 8640

// trendHistoryMinIntervalMs prevents recording more than once per 5 minutes (ms),
// mirroring factHistoryMinIntervalMs / costHistoryMinIntervalMs.
const trendHistoryMinIntervalMs = 300_000

const overviewKPIHistoryMaxPoints = 96

const sseRetryMs = 3000

// sseKeepaliveInterval is how often an idle /api/events stream emits a
// `keepalive` event. Status frames only flow when the eval cycle publishes,
// so without this a connection dropped by a NAT/proxy idle timeout (or a
// browser that resumed from sleep) looks identical to a quiet hive: the
// browser's EventSource never fires onerror, the server never notices the
// dead writer, and the tab keeps painting the last snapshot it received
// while the "live" dot stays green. The keepalive gives the client a cadence
// to watch (index.html sseStreamIdle) and gives the server a write that fails
// on a dead socket so the slot in sseClients is freed. A var so tests can
// shorten it.
var sseKeepaliveInterval = 20 * time.Second

// NewServer constructs a dashboard server with no auth token. It is
// equivalent to NewServerWithAuth(port, "", logger).
func NewServer(port int, logger *slog.Logger) *Server {
	return NewServerWithAuth(port, "", logger)
}

func NewServerWithAuth(port int, authToken string, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		port:             port,
		authToken:        authToken,
		sseClients:       make(map[chan []byte]struct{}),
		logger:           logger,
		mux:              http.NewServeMux(),
		agentPipelines:   make(map[string]map[string]bool),
		agentHooks:       make(map[string]map[string][]any),
		audit:            newAuditLog(),
		promptHistory:    newPromptHistory(),
		userSessions:     make(map[string]*userSession),
		terminalHandoffs: make(map[string]terminalHandoff),
		cliModels:        newCLIModelCache(),
		startedAt:        time.Now(),
		matrixNudge:      stageTrackerNudger{interval: matrixLinesNudgeInterval},
	}
	s.registerCoreRoutes()
	setOwnershipAuditSink(func(at time.Time, repo string, number int, detail string) {
		s.audit.LogRecordAt(at.UTC().Format(time.RFC3339), "system", ownershipTransitionAction, detail, "", repo, number)
	})
	// A merge attempt beginning or ending is a tracker change the next poll
	// must see (hivecommons/hive#15245, #15808).
	github.DefaultMergeAttempts().SetOnChange(s.noteMergeAttempt)
	return s
}

// SetInferenceEndpoints registers base URLs for inference backends
// so the dashboard can query them for available models at runtime.
func (s *Server) SetInferenceEndpoints(endpoints map[string][]string) {
	s.inferenceMu.Lock()
	defer s.inferenceMu.Unlock()
	s.inferenceEndpoints = endpoints
}

// UpdateInferenceEndpoint registers or replaces the endpoint list for a
// single inference backend at runtime (e.g. after a governor LiteLLM
// config save). An empty list unregisters the backend.
func (s *Server) UpdateInferenceEndpoint(backend string, endpoints []string) {
	s.inferenceMu.Lock()
	defer s.inferenceMu.Unlock()
	if s.inferenceEndpoints == nil {
		s.inferenceEndpoints = make(map[string][]string)
	}
	if len(endpoints) == 0 {
		delete(s.inferenceEndpoints, backend)
		return
	}
	s.inferenceEndpoints[backend] = endpoints
}

// getInferenceEndpoints returns the registered base URLs for a backend.
func (s *Server) getInferenceEndpoints(backend string) ([]string, bool) {
	s.inferenceMu.RLock()
	defer s.inferenceMu.RUnlock()
	endpoints, ok := s.inferenceEndpoints[backend]
	return endpoints, ok
}

func (s *Server) inferenceBackendKeySHA256(backend string) string {
	key := s.inferenceAPIKey(backend)
	return config.APIKeySHA256(key)
}

func (s *Server) buildInferenceBackends() []InferenceBackend {
	var backends []InferenceBackend
	for _, b := range []struct{ id, name string }{
		{"vllm", "vLLM (self-hosted)"},
		{"llm-d", "llm-d (self-hosted)"},
	} {
		models, fallback := s.queryInferenceModelsDetailed(b.id)
		backends = append(backends, InferenceBackend{
			ID: b.id, Name: b.name, Inference: true, Models: models, ModelsFallback: fallback,
			KeySHA256: s.inferenceBackendKeySHA256(b.id),
		})
	}
	// litellm has no in-cluster default — include it only when an endpoint
	// is registered, so an unconfigured backend isn't SSE-pushed empty.
	if endpoints, ok := s.getInferenceEndpoints("litellm"); ok && len(endpoints) > 0 {
		models, fallback := s.queryInferenceModelsDetailed("litellm")
		backends = append(backends, InferenceBackend{
			ID: "litellm", Name: "LiteLLM (proxy)", Inference: true,
			Models: models, ModelsFallback: fallback,
			KeySHA256: s.inferenceBackendKeySHA256("litellm"),
		})
	}
	return backends
}

// SetSkipReloadFunc sets the callback used by saveConfig to skip the
// config watcher's next reload after a programmatic save. Call after
// the watcher is created but before it starts.
func (s *Server) SetSkipReloadFunc(fn func()) {
	if s.deps != nil {
		s.deps.SkipReloadFunc = fn
	}
}

func (s *Server) registerCoreRoutes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/health/deep", s.handleHealthDeep)
	s.mux.HandleFunc("GET /api/livez", s.handleLivez)
	// Readiness probe target (readiness.go): 200 only once the hive finished
	// booting and the listener is accepting, so a rolling update never retires
	// the old pod for a new one that is still starting up.
	s.mux.HandleFunc("GET "+ReadinessPath, s.handleReadyz)
	// The forgejo.integration key list, anonymous and opt-in
	// (forgejo.integration.serve_key_list); 404 while off (#19996).
	s.mux.HandleFunc("GET /.well-known/openid-configuration", s.handleForgejoKeyList) // forgejoDiscoveryRoute
	s.mux.HandleFunc("GET /jwks.json", s.handleForgejoKeyList)                        // forgejoKeyListRoute
	// Prometheus scrape endpoint for estimated LLM cost — opt-in via
	// HIVE_METRICS_ENABLED, and the handler additionally requires the
	// HIVE_METRICS_TOKEN bearer token (fails closed with 403 when the token is
	// unset, #3785) since the series expose cost/agent data. See isPublicPath.
	if metricsEnabled() {
		s.mux.HandleFunc("GET /metrics", s.handleMetrics)
		if metricsToken() == "" && s.logger != nil {
			s.logger.Warn("HIVE_METRICS_ENABLED is set but HIVE_METRICS_TOKEN is not; /metrics will refuse every request (403) until a token is configured — set HIVE_METRICS_TOKEN and the scraper's bearer_token to match")
		}
	}
	s.mux.HandleFunc("GET /api/status", s.handleStatus)
	s.mux.HandleFunc("GET /api/clankers/roster", s.handleClankerRoster)
	s.mux.HandleFunc("GET /api/status/summary", s.handleStatusSummary)
	s.mux.HandleFunc("GET /api/onboarding/status", s.handleOnboardingStatus)
	s.mux.HandleFunc("GET /api/experience/layers", s.handleExperienceLayers)
	// The view level belongs to the signed-in account, not the browser
	// (#28959). Its store and handlers live in pkg/dashboard/viewlevel so
	// Server does not grow a field and a method per feature
	// (shape_admission_test.go); the closure reads the account the same
	// npsActor way the handlers-once-here did.
	viewLevelActor := func(r *http.Request) string { login, _ := s.npsActor(r); return login }
	s.mux.HandleFunc("GET /api/experience/tier", viewlevel.HandleGet(viewLevelActor))
	s.mux.HandleFunc("PUT /api/experience/tier", viewlevel.HandlePut(viewLevelActor, experienceTiers))
	s.mux.HandleFunc("GET /api/classifier/stats", s.handleClassifierStats)
	s.mux.HandleFunc("POST "+adminMCPEndpointPath, s.handleAdminMCP)
	s.mux.HandleFunc("GET /api/overview/issues.csv", s.handleOverviewIssuesCSV)
	s.mux.HandleFunc("GET /api/overview/issues.json", s.handleOverviewIssuesJSON)
	s.mux.HandleFunc("GET /api/overview/prs.csv", s.handleOverviewPRsCSV)
	s.mux.HandleFunc("GET /api/overview/prs.json", s.handleOverviewPRsJSON)
	s.mux.HandleFunc("GET /api/events", s.handleSSE)
	s.mux.HandleFunc("POST /api/github-app/recheck", s.handleGitHubAppRecheck)
	s.mux.HandleFunc("POST /api/github-app/install-clicked", s.handleGitHubAppInstallClicked)
	s.mux.HandleFunc("GET /gh-setup", s.handleGitHubAppSetupCallback)
	// SSO handoff: exchange a hub-minted, HMAC-signed token for a local session
	// so a hub-authenticated user opens this (direct-route) spoke without a
	// second GitHub device-flow login. Public path (see isPublicPath) because
	// the caller has no session yet — the token IS the credential.
	s.mux.HandleFunc("GET /sso", s.handleSSO)
	// Terminal-assertion renewal (audit F4 residual). Re-mints the host-only,
	// Path=/terminal assertion cookie from the caller's SPOKE-LOCAL session, so a
	// live session can sustain a live terminal grant without the domain-scoped
	// hive_hub_user cookie being consulted. NOT a public path: it authenticates
	// on hive_session and 401s without one.
	s.mux.HandleFunc("POST "+renewTerminalAssertionPath, s.handleRenewTerminalAssertion)
	s.mux.HandleFunc("POST "+terminalHandoffPath, s.handleCreateTerminalHandoff)
	// /terminal → in-container ttyd, so the dashboard's "▶ terminal" links
	// work even when the cluster route sends the whole host to this server
	// (see registerTerminalProxy).
	s.registerTerminalProxy()
}

func (s *Server) Start() error {
	staticContent, err := fs.Sub(staticFS, "static")
	if err != nil {
		return fmt.Errorf("loading embedded static files: %w", err)
	}
	// The SPA shell and content-addressed main script get dedicated ETag/gzip
	// handlers (see pkg/dashboard/webstatic): http.FileServer would serve the
	// ~1.3 MB inline document uncompressed with no cache validators (embed.FS
	// has a zero ModTime, so not even Last-Modified), forcing a full re-download
	// on every visit. The generated monolith remains embedded for source
	// consumers; extraction happens after all startup injections. "/{$}" matches
	// the root exactly; other static paths use the revalidating file server below.
	var idx *webstatic.IndexDocument
	var mainScript *webstatic.DashboardScript
	if rawIndex, err := fs.ReadFile(staticContent, "index.html"); err == nil {
		// Strings are baked in ONCE here, unlike custom.css which is read per
		// request: the document carries a strong ETag and one immutable gzip
		// body, so its content cannot vary per request without discarding both.
		// Editing branding.json therefore needs a restart; editing the
		// stylesheet does not. That asymmetry is documented in branding.md.
		branded := applyBranding(rawIndex, s.loadBranding())
		// Link the override stylesheet only when there is one to serve
		// (brandingCSSLinkable): an unconditional link made every un-branded
		// hive fetch /branding/custom.css and 404 it in the console on each
		// load. Like branding.json, creating or deleting the file now needs a
		// restart; editing an existing override still takes effect on reload.
		if s.brandingCSSLinkable() {
			branded = webstatic.InjectBranding(branded)
		}
		// The kiosk call-to-action badge (#16236) is baked in the same way:
		// its QR code and copy are static per process.
		branded = kioskcta.Inject(branded, s.kioskCTAOptions())
		branded, mainScript = webstatic.ExternalizeDashboardScript(branded)
		if mainScript != nil {
			// Keep registration statically discoverable by route parity checks;
			// the handler serves only its exact content-addressed path.
			s.mux.Handle("GET /assets/{script}", mainScript)
		} else {
			s.logger.Warn("dashboard main script extraction unavailable; serving original inline dashboard")
		}
		idx = webstatic.NewIndexDocument(branded)
		// Hand the FINAL served bytes to the CSP layer explicitly, rather than
		// having the document constructor reach out and set global state:
		// constructing a document should not silently change the process-wide
		// CSP, and a test building a throwaway document must not shrink the
		// real allowlist.
		setBrandedIndex(branded)
		s.mux.Handle("GET /{$}", idx)
		s.mux.Handle("GET /index.html", idx)
	} else {
		s.logger.Warn("embedded index.html unavailable; falling back to plain file serving", "error", err)
	}
	// Operator branding override: an optional stylesheet on the data volume,
	// served at the path the index document links to. Lets a deployment carry
	// its own colours/logo without forking the embedded SPA or rebuilding the
	// image — the override is data, not code.
	//
	// Read per request (not cached at startup) so dropping a file in takes
	// effect on reload. It is a single small stylesheet on local disk; the
	// index document itself remains immutable and one-time precompressed.
	// The route is PUBLIC (isPublicPath): a stylesheet must be loadable
	// pre-authentication — behind the gate it is answered by the sign-in page
	// or, on a hosted spoke, by the Ingress's 302 to the hub login, neither of
	// which a browser will apply as CSS.
	s.mux.HandleFunc("GET /branding/custom.css", s.handleBrandingCSS)

	// Hive Doctors detail (hivecommons/hive#24939): the same self-report
	// identity rows the hive files, fetched lazily when a doctor row is
	// opened so the agent-status payload stays small. Authenticated like
	// every other dashboard read.
	s.mux.HandleFunc("GET /api/doctors/identity", s.handleDoctorIdentity)

	s.mux.Handle("GET /", webstatic.FileServer(staticContent))

	// authenticate is outermost so the identity headers it injects from a
	// per-user session are visible to roleEnforcement's read-only write-gate.
	s.openRequestLog()
	handler := s.observeRequests(s.withServerTiming(s.withHostedGatewayPassthrough(s.noIndex(s.authenticatedMux()))))

	const dashboardReadTimeout = 30 * time.Second
	const dashboardIdleTimeout = 120 * time.Second
	addr := fmt.Sprintf(":%d", s.port)
	s.logger.Info("dashboard starting", "addr", addr)
	srv := &http.Server{
		Addr:        addr,
		Handler:     handler,
		ReadTimeout: dashboardReadTimeout,
		IdleTimeout: dashboardIdleTimeout,
		// Connection-level timing for the request log's queue_ms/accept_ms
		// (hivecommons/hive#28839): the wait a slow spell adds in front of
		// the handlers is invisible to duration_ms, which starts at the
		// handler. Both hooks receive the conn exactly as Accept returned
		// it, so the timingListener wrapper is what they see.
		ConnState:   observeConnState,
		ConnContext: connTimingContext,
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	ln = &timingListener{Listener: ln}
	// The readiness gate is already open on "boot complete" by now (the boot
	// phases run before Start in the composition root), but /api/readyz also
	// requires a bound listener so a failed or not-yet-run bind never reads as
	// Ready.
	s.MarkListenerBound()
	if idx != nil {
		// Bind before BestCompression work so readiness/liveness probes can
		// answer even when a saturated node is slow to build the static cache.
		go idx.Precompress()
	}
	if mainScript != nil {
		go mainScript.Precompress()
	}
	// Viewer-independent cost sampling (#13483); the ring's throttle is the
	// same interval, so this is exactly one snapshot per period.
	costTicker := time.NewTicker(costHistoryMinIntervalMs * time.Millisecond)
	defer costTicker.Stop()
	go s.runCostSampler(costTicker.C)
	// The operator's "Rebase, then merge as maintainer" follow-throughs
	// (rebase_merge_followthrough.go) poll from here.
	followCtx, cancelFollow := context.WithCancel(context.Background())
	defer cancelFollow()
	s.StartRebaseMergeFollowThrough(followCtx)
	// Hourly anonymized benchmark push to the hub (hivecommons/hive#17694).
	s.StartBenchmarksPublisher(followCtx)
	// Sessions: reconcile after a restart, then close idle sessions.
	s.StartSessionSweeper(followCtx)
	// PR-contents gate backstop (#19285): re-post the gate on open PR heads
	// the webhook path missed. A no-op while auto_merge.pr_gate is off.
	s.StartPRGateBackstop(followCtx)
	// GitHub App permission preflight (#22441): compare the installation's
	// granted permissions with the set the enabled features need and raise the
	// per-permission banners.
	s.StartAppPermissionPreflight(followCtx)
	// Contributor MCP: return lapsed external agent claims to the queue.
	s.StartExternalAgentReaper(followCtx)
	// Hive News: publish the daily edition when it is due.
	startHiveNews(followCtx, s)
	err = srv.Serve(ln)
	// Serve returning means the listener is gone (or refused to serve). A pod
	// whose HTTP server died must not keep advertising readiness.
	s.MarkListenerStopped("http listener stopped: " + serveStopReason(err))
	return err
}

// serveStopReason renders a Serve return value for the readiness reason. A
// clean close is still a stopped listener.
func serveStopReason(err error) string {
	if err == nil {
		return "server closed"
	}
	return err.Error()
}

type serverTimingResponseWriter struct {
	http.ResponseWriter
	start time.Time
	// queue is the wait from the connection reading the request to the
	// handler chain starting (hivecommons/hive#28839), known only when the
	// request came off a listener this server accepted (the Start() chain);
	// timed says whether it is.
	queue time.Duration
	timed bool
	wrote bool
}

func (w *serverTimingResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *serverTimingResponseWriter) WriteHeader(status int) {
	if !w.wrote {
		// app;dur is the handler's own time. queue;dur is everything the
		// request waited inside this process before the handler chain
		// started — during a slow spell the two together say whether the
		// hive's process or something in front of it held the request.
		timing := fmt.Sprintf("app;dur=%.1f", float64(time.Since(w.start).Microseconds())/1000)
		if w.timed {
			timing += fmt.Sprintf(", queue;dur=%.1f", float64(w.queue.Microseconds())/1000)
		}
		w.Header().Add("Server-Timing", timing)
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *serverTimingResponseWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *serverTimingResponseWriter) Flush() {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *serverTimingResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return h.Hijack()
}

func (w *serverTimingResponseWriter) Push(target string, opts *http.PushOptions) error {
	p, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return p.Push(target, opts)
}

func (w *serverTimingResponseWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(r)
	}
	return io.Copy(w.ResponseWriter, r)
}

func (s *Server) withServerTiming(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		tw := &serverTimingResponseWriter{ResponseWriter: w, start: start}
		if q, _, _, ok := connQueueWait(r.Context(), start); ok {
			tw.queue = q
			tw.timed = true
		}
		next.ServeHTTP(tw, r)
	})
}

// isSessionTerminalRequest reports whether r is a /terminal request that names
// a user session (?arg=hive-sess-<id>), the only terminal document the
// dashboard embeds in an iframe.
func isSessionTerminalRequest(r *http.Request) bool {
	if !isTerminalPath(r.URL.Path) {
		return false
	}
	for _, a := range r.URL.Query()["arg"] {
		if strings.HasPrefix(a, sessionTmuxPrefix) {
			return true
		}
	}
	return false
}

func (s *Server) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		frameAncestors := "'none'"
		snapshotAllowlist := false
		if r.URL.Path == "/snapshot" && s.deps != nil && s.deps.Config != nil && len(s.deps.Config.Dashboard.SnapshotFrameAncestors) > 0 {
			frameAncestors = s.deps.Config.Dashboard.SnapshotFrameAncestorsCSP()
			snapshotAllowlist = true
		}
		// X-Frame-Options cannot express an origin allowlist. When /snapshot has
		// an explicit CSP frame-ancestors allowlist, omit XFO for that document
		// only; every other route keeps DENY, and an empty allowlist fails closed.
		//
		// A user-session terminal (/terminal?arg=hive-sess-<id>) is the one
		// document the dashboard itself embeds: the Sessions section renders it
		// in a same-origin iframe. With 'none'/DENY the browser fetches ttyd's
		// page and then refuses to display it, so the pane stays blank and the
		// terminal never opens its websocket. Framing is allowed for that
		// document from this origin only; agent terminals and everything else
		// keep 'none'/DENY. Authorisation is unchanged (guardTerminalSession).
		switch {
		case isSessionTerminalRequest(r):
			frameAncestors = "'self'"
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		case !snapshotAllowlist:
			w.Header().Set("X-Frame-Options", "DENY")
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-XSS-Protection", "1; mode=block")
		// SECURITY (#3315 → #3848 part 1, #3907): script-src is scoped into its
		// element and attribute halves, the same decomposition ADR-0015 applied
		// to style-src, because the same asymmetry decides it — see ADR-0016 and
		// csp_script_src.go for the full rationale:
		//
		//   script-src-elem 'self' 'sha256-…'  — inline <script> ELEMENTS.
		//     CLOSED. Every inline script this server sends is hash-allowlisted:
		//     the embedded SPA and the device-flow login page at startup
		//     (baseScriptSrcElem), the per-response documents (/contribute,
		//     /snapshot) by applyDocumentScriptSrcElem over the exact bytes
		//     served. No 'unsafe-inline': an injected inline <script> cannot
		//     match a hash and does not execute in any CSP3 browser. Hashes, not
		//     nonces, so the #3863 startup-pre-gzip + strong-ETag design for the
		//     SPA document is untouched.
		//
		//   script-src-attr 'none'  — inline on*= HANDLER attributes.
		//     CLOSED by the #3848 event-delegation refactor: every former on*=
		//     attribute in static/index.html and in Go-generated HTML now uses
		//     data-action / data-* attributes dispatched by central document
		//     listeners, so no markup-level handler attribute remains and an
		//     injected on*= attribute never executes.
		//     TestCSPScriptSrcAttrUnsafeInlineIsAbsent pins this closed.
		//
		//   script-src 'self'  — the CSP2 fallback, now also without
		//     'unsafe-inline' (nothing inline-attribute-based remains to allow),
		//     and it must NEVER carry the hashes: a hash in this directive makes
		//     hash-aware browsers ignore 'unsafe-inline' here, and a browser
		//     that knows hashes but not script-src-elem/-attr (Firefox < 108)
		//     would then block every inline handler and blank the dashboard.
		//
		// The secret that 'unsafe-inline' used to expose is gone regardless: the
		// dashboard token is never rendered into the page (see serveIndex in
		// proxy/server.js and handleAuthToken in api.go), so an inline-script
		// XSS has no token to steal from the served HTML. form-action 'self'
		// stops an injected <form> from posting credentials off-origin.
		//
		// /terminal is excluded from the split: those responses are ttyd's own
		// UI streamed through a reverse proxy, this server never sees the
		// document bytes to hash, and a wrong allowlist there would brick the
		// terminal. It keeps the blanket CSP2 policy it has always had.
		//
		// style-src (#3848 part 2) is scoped as TWO directives rather than one
		// blanket allowance, because the two halves have different futures:
		//
		//   style-src-attr 'unsafe-inline'  — the ~2,055 inline style="" attributes.
		//     ACCEPTED, permanently, and not a staging compromise (ADR-0015/0016):
		//     CSP has no nonce or hash form for attribute-level styles, so there
		//     is no policy that both allows them and constrains them, and CSS
		//     injection is not an XSS vector — an injected style attribute can
		//     deface the page but cannot execute script. Closing this
		//     would mean deleting every style attribute in the UI. See
		//     ADR-0015 for the rationale and the residual risk.
		//
		//   style-src-elem 'self' 'unsafe-inline' — the 7 inline <style> elements.
		//     CLOSABLE, unlike the attributes: <style> elements do take hashes.
		//     Left open today because tightening it while script-src still
		//     allows inline script buys nothing — anyone who can inject <style>
		//     can inject <script> — so it is sequenced AFTER script-src, where
		//     it starts to matter. TestCSPStyleSrcElemUnsafeInlineIsStaged is
		//     its tripwire, mirroring the script-src one.
		//
		// Both are listed AFTER the style-src fallback, which browsers without
		// CSP3 support use instead; the effective policy is identical either way,
		// so this split names the decision without changing behaviour.
		//
		// GA4 (#9610): only while HIVE_NPS_GA4_MEASUREMENT_ID is set, the NPS
		// prompt may load gtag.js, so Google's tag hosts join script-src(-elem)
		// and connect-src. Unset, both strings are empty and the policy is
		// unchanged. See npsGA4CSPSources in nps_extras.go.
		gaScript, gaConnect := npsGA4CSPSources()
		scriptDirectives := "script-src 'self'" + gaScript + "; script-src-elem " + baseScriptSrcElem() + gaScript + "; script-src-attr 'none'"
		if r.URL.Path == "/terminal" || strings.HasPrefix(r.URL.Path, "/terminal/") {
			scriptDirectives = "script-src 'self' 'unsafe-inline'"
			gaConnect = ""
		}
		w.Header().Set("Content-Security-Policy",
			"default-src 'self'; "+scriptDirectives+"; style-src 'self' 'unsafe-inline'; style-src-elem 'self' 'unsafe-inline'; style-src-attr 'unsafe-inline'; img-src 'self' data: https:; font-src 'self' data:; connect-src 'self' ws: wss:"+gaConnect+"; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors "+frameAncestors)
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		s.guardSettingsWrites(next).ServeHTTP(w, r) // settings_write_guard.go (#27678)
	})
}

// writeProxyProofRejected answers a request that arrived with hub identity
// headers (X-Hive-User/X-Hive-Role) whose X-Hive-Proxy-Auth proof was missing
// or did not match this spoke's dashboard token. It is 403, never 401: the
// hub already authenticated the browser, so the failure is a hub↔spoke
// misconfiguration (or a forged header) that re-authenticating cannot fix —
// and on a hosted spoke the Ingress rewrites a backend 401 into the hub's
// auth-signin redirect, which is how #9785 looped. The page names the cause so
// the hive's operator can act on it instead of seeing a browser error.
func writeProxyProofRejected(w http.ResponseWriter, r *http.Request, reason string) {
	if n, ok := proxyProofWarnGate.allow(reason+"|"+r.URL.Path, time.Now()); ok {
		slog.Warn("dashboard: rejected hub-proxied request with unverified proxy proof; hub and spoke dashboard tokens disagree or hub omitted the proof",
			"reason", reason, "path", r.URL.Path, "user", r.Header.Get("X-Hive-User"), "suppressed", n)
	}
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		jsonStatusResponse(w, http.StatusForbidden, map[string]string{"error": reason})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = fmt.Fprintf(w, proxyProofRejectedPage, html.EscapeString(reason))
}

// proxyProofRejectedPage is the HTML writeProxyProofRejected renders for a
// page request. %s is the escaped rejection reason.
const proxyProofRejectedPage = `<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Hive — signed in, but this hive could not verify the hub</title>
<style>
:root{color-scheme:light dark}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;
font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;background:#0d1117;color:#e6edf3}
.card{width:min(520px,94vw);padding:40px;border:1px solid #30363d;border-radius:18px;background:#161b22}
h1{font-size:22px;margin:0 0 14px}
p{color:#c9d1d9;font-size:15px;line-height:1.5}
code{color:#e6edf3}
.foot{margin-top:24px;color:#8b949e;font-size:13px;line-height:1.5}
</style></head><body>
<div class="card">
<h1>Signed in, but this hive could not verify the hub</h1>
<p>The Hive hub signed you in, but this hive rejected the hub's identity proof (<code>%s</code>), so it cannot show you the dashboard. Signing in again will not help.</p>
<div class="foot">This is a configuration mismatch between the hub and this hive, not a problem with your account. Tell the hive's owner: the hub's copy of this hive's dashboard token no longer matches the one the hive is running with.</div>
</div></body></html>`

// authenticate resolves the caller's identity and enforces authentication. It
// runs OUTERMOST — before roleEnforcement — so that the X-Hive-User/X-Hive-Role
// it injects from a per-user session are visible to roleEnforcement's read-only
// write-gate. (If this ran inside roleEnforcement, roleEnforcement would read an
// empty role and never block a read-only viewer's writes.)
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/matrix/lines" {
			w.Header().Set("Cache-Control", "no-store") // Cover 401 responses that never reach handleMatrixLines' no-store header.
		}
		directRouteAuthz := s.directRouteAuthzEnabled()

		// FAIL CLOSED: a spoke with an authorized_users allowlist (direct-route)
		// MUST enforce auth even if authToken is empty. Previously an empty
		// authToken short-circuited ALL auth here, silently leaving the dashboard
		// WIDE OPEN despite the allowlist — anyone with the URL got in. That was a
		// real exposure on direct-route spokes provisioned without an auth_token.
		// The allowlist is the security boundary on these standalone spokes, so
		// its mere presence must force authentication; identity then comes only
		// from a server-side session (device-flow login), never a bypass.
		//
		// The authToken=="" bypass remains for spokes that are genuinely open by
		// design (no allowlist AND no token) — e.g. a local/dev dashboard.
		inboundUser := r.Header.Get("X-Hive-User")
		inboundRole := r.Header.Get("X-Hive-Role")

		// Treat identity headers as an internal request attribute. Preserve inbound
		// values only after the request has proved it transited the trusted hub
		// proxy; this must happen before public-path dispatch because several public
		// contribute handlers consult X-Hive-User/X-Hive-Role for optional identity.
		r.Header.Del("X-Hive-User")
		r.Header.Del("X-Hive-Role")
		r.Header.Del(ownerRoleVerifiedHeader)

		trustProxyIdentity := func(markOwner bool) (bool, string) {
			if directRouteAuthz || inboundUser == "" || inboundRole == "" {
				return false, ""
			}
			proof := r.Header.Get(proxyAuthHeader)
			switch {
			case proof != "" && s.authToken != "" && secureCompare(proof, s.authToken):
				r.Header.Set("X-Hive-User", inboundUser)
				r.Header.Set("X-Hive-Role", inboundRole)
				if markOwner && isOwnerRole(inboundRole) {
					r.Header.Set(ownerRoleVerifiedHeader, "true")
				}
				return true, ""
			case proof == "" && !proxyProofRequired:
				r.Header.Set("X-Hive-User", inboundUser)
				r.Header.Set("X-Hive-Role", inboundRole)
				return true, ""
			case proof == "":
				return false, "missing proxy proof header"
			default:
				return false, "invalid proxy proof header"
			}
		}

		// A hook path is public only as written: an escaped form (%2F) is
		// decoded here but routed by the mux to some other handler.
		escapedHook := r.URL.RawPath != "" && isTaskWorkflowHookPath(r.URL.Path)
		if s.isPublicRequest(r) && !escapedHook {
			// Public endpoints remain reachable anonymously, but identity headers are
			// visible to handlers only when backed by the hub's proxy proof.
			// With no proxy proof (self-hosted hive, no hub in front), resolve the
			// session cookie so in-handler gates such as requireContributorWrite see
			// the caller's role. A request carrying NO inbound identity is never
			// rejected here. One carrying identity headers whose proof does not
			// verify is a hub<->spoke token mismatch: the identity is stripped
			// and the request continues anonymously (logging the cause), EXCEPT
			// on /auth/return, whose whole job is to bounce the visitor to the
			// hub login when no identity is visible — answering there with the
			// named 403 page (as the gated paths do) is what stops the
			// hub<->spoke redirect loop instead of recreating it (#9785 class).
			proofReason := ""
			sessionRestored := false
			if ok, reason := trustProxyIdentity(true); !ok {
				proofReason = reason
				if sess := s.sessionFromRequest(r); sess != nil {
					if role, ok := s.liveSessionRole(sess); ok {
						r.Header.Set("X-Hive-User", sess.Username)
						r.Header.Set("X-Hive-Role", role)
						sessionRestored = true
						if isOwnerRole(role) {
							r.Header.Set(ownerRoleVerifiedHeader, "true")
						}
					}
				}
			}
			if proofReason != "" && !sessionRestored {
				if r.URL.Path == "/auth/return" {
					writeProxyProofRejected(w, r, proofReason)
					return
				}
				if n, logged := proxyProofWarnGate.allow(proofReason+"|"+r.URL.Path, time.Now()); logged {
					slog.Warn("dashboard: public request arrived with unverified hub proxy proof; identity stripped, request continues anonymously",
						"reason", proofReason, "path", r.URL.Path, "user", inboundUser, "suppressed", n)
				}
			}
			next.ServeHTTP(w, r)
			return
		}

		if r.URL.Query().Get("token") != "" {
			writeQueryTokenRejected(w, r)
			return
		}
		if s.authToken == "" && !directRouteAuthz {
			// Open by design — but still resolve a session if the caller has one,
			// so an SSO handoff on a token-less spoke yields a request that KNOWS
			// who the user is. Without this the handoff sets a cookie, the next
			// request is let through anonymously, the UI sees no identity and
			// sends the user back to log in — a bounce. This grants no extra
			// access: everyone is already admitted on this branch.
			if sess := s.sessionFromRequest(r); sess != nil {
				// Role comes from liveSessionRole, never sess.Role directly: a
				// Manage Access change must not stay frozen in a 30-day session.
				if role, ok := s.liveSessionRole(sess); ok {
					r.Header.Set("X-Hive-User", sess.Username)
					r.Header.Set("X-Hive-Role", role)
					if isOwnerRole(role) {
						r.Header.Set(ownerRoleVerifiedHeader, "true")
					}
				}
			} else if inboundRole != "" {
				// Open/dev spokes have no auth boundary; preserve an explicit role so
				// local role-gate tests and read-only demos can still exercise least
				// privilege. Public paths returned above with unproved identity stripped.
				if inboundUser != "" {
					r.Header.Set("X-Hive-User", inboundUser)
				}
				r.Header.Set("X-Hive-Role", inboundRole)
				if config.RoleAtLeast(inboundRole, config.RoleReadWrite) && r.Header.Get("X-Hive-User") == "" {
					r.Header.Set("X-Hive-User", s.verifiedOwnerUser(dashboardFallbackOwnerUser))
				}
				if isOwnerRole(inboundRole) {
					r.Header.Set(ownerRoleVerifiedHeader, "true")
				}
			} else {
				r.Header.Set("X-Hive-User", s.verifiedOwnerUser(dashboardFallbackOwnerUser))
				r.Header.Set("X-Hive-Role", config.RoleOwner)
				r.Header.Set(ownerRoleVerifiedHeader, "true")
			}
			next.ServeHTTP(w, r)
			return
		}
		// Internal automation authenticates with the shared token via the
		// X-Hive-Internal header; this is a trusted server-to-server path
		// (the local proxy injects it) and carries a server-selected operator
		// identity when no browser session scopes it down.
		// Guard against an empty authToken: subtle.ConstantTimeCompare("","")
		// is TRUE, so without this an absent/empty header would authenticate on
		// a direct-route spoke that has no token. The shared-token paths are only
		// valid when a real token is configured.
		internalTrusted := s.authToken != "" && secureCompare(r.Header.Get("X-Hive-Internal"), s.authToken)
		trusted := internalTrusted
		if internalTrusted {
			if sess := s.sessionFromRequest(r); sess != nil {
				// Scope the shared-token request down to the session's user, at
				// their LIVE allowlist role (liveSessionRole): a hub-side grant,
				// downgrade, or revocation must take effect now, not when the
				// 30-day session happens to expire. A revoked user (ok=false)
				// gets no identity injected at all — possession of the internal
				// token still authenticates the request, but it must not carry
				// the revoked user's name or any role.
				if role, ok := s.liveSessionRole(sess); ok {
					r.Header.Set("X-Hive-User", sess.Username)
					r.Header.Set("X-Hive-Role", role)
					if isOwnerRole(role) {
						r.Header.Set(ownerRoleVerifiedHeader, "true")
					}
				}
			} else {
				// No per-user session to scope this request down: the shared
				// internal token IS the operator credential on this path (the
				// local gateway authenticates the browser with the same token,
				// strips client identity headers, then injects X-Hive-Internal).
				// Grant owner with the server-set verified marker so owner-only
				// mutations (budget save, pause, etc.) work for the operator.
				// Inbound identity headers were already stripped above, so this
				// cannot be reached by spoofing — only by presenting the secret,
				// which is owner-equivalent by definition. Without this, the F14
				// provenance hardening locked the real owner out of owner-gated
				// endpoints on every shared-token deployment (#4134).
				r.Header.Set("X-Hive-User", s.verifiedOwnerUser(dashboardInternalActorUser))
				r.Header.Set("X-Hive-Role", config.RoleOwner)
				r.Header.Set(ownerRoleVerifiedHeader, "true")
				// The chat spine authenticates with this header (it must: the
				// bearer path below is disabled on direct-route spokes, #9134)
				// and delegates audit attribution exactly as it did on the bearer
				// path (#9125). Only the owner-equivalent shared token reaches
				// here, and only when no session identity exists, so a claimed
				// actor never overrides a session/proxy identity or changes role.
				if actor := r.Header.Get("X-Hive-Chat-Actor"); actor != "" {
					r.Header.Set("X-Hive-User", actor)
				}
			}
		}

		// Hub-proxied path: nginx injects the identity headers from the hub's
		// per-user/per-hive auth-check. Only trust them when this spoke is NOT a
		// direct-route spoke (see strip above).
		//
		// SECURITY (F2): identity headers alone are forgeable by anything on the
		// pod network that reaches :3002 directly, bypassing the hub nginx. The
		// hub now also emits X-Hive-Proxy-Auth = this hive's dashboard token (the
		// same secret we hold as authToken) on the auth-check success path, which
		// only the trusted proxy can produce. Require it as PROOF the request
		// transited the hub.
		//
		// Missing or incorrect proof fails closed. Older hub images that do not
		// inject X-Hive-Proxy-Auth must be upgraded before their identity headers
		// are accepted.
		proxyProofRejectReason := ""
		if !trusted {
			if ok, reason := trustProxyIdentity(true); ok {
				trusted = true
			} else {
				proxyProofRejectReason = reason
			}
		}

		// Terminal handoff path: the dashboard first creates a short-lived,
		// single-use code via an authenticated POST, then opens /terminal with only
		// that code in the URL. Always redeem a presented code so a hosted request
		// that is already trusted by hub-injected identity still burns its code on
		// first use. When the request is not otherwise trusted, a valid code also
		// authenticates the initial ttyd document load and establishes the
		// Path=/terminal assertion cookie for subsequent asset/websocket requests.
		//
		// A code bound to a user session was minted only after the caller was
		// found able to see that session, and opens nothing but it; the read
		// role is admitted on that path as a read-only viewer
		// (guardTerminalSession decides the attach mode). Agent terminals
		// keep requiring owner or read-write.
		if isTerminalPath(r.URL.Path) {
			if user, role, bound, ok := s.redeemTerminalHandoffBound(r.URL.Query().Get(terminalHandoffCodeParam)); ok && (terminalRoleAllowed(role) || bound != "") && handoffBindingMatches(bound, r.URL.Query()["arg"]) {
				if !trusted {
					r.Header.Set("X-Hive-User", user)
					r.Header.Set("X-Hive-Role", role)
					if isOwnerRole(role) {
						r.Header.Set(ownerRoleVerifiedHeader, "true")
					}
					s.setTerminalAssertionCookie(w, r, user, role)
					trusted = true
				}
			}
		}

		if !trusted && isTerminalPath(r.URL.Path) {
			if user, role, ok := s.terminalAssertionFromRequest(r); ok && (terminalRoleAllowed(role) || requestNamesUserSession(r)) {
				r.Header.Set("X-Hive-User", user)
				r.Header.Set("X-Hive-Role", role)
				if isOwnerRole(role) {
					r.Header.Set(ownerRoleVerifiedHeader, "true")
				}
				trusted = true
			}
		}

		// Per-user session path (device flow): resolve the session id in the
		// hive_session cookie to THIS request's user and inject that user's
		// identity. Two different people therefore get two different sessions
		// and each sees themselves — no shared identity.
		if !trusted {
			if sess := s.sessionFromRequest(r); sess != nil {
				// The role is re-resolved against the LIVE allowlist on every
				// request (liveSessionRole), never read from the session record:
				// the hub heartbeat keeps cfg.Dashboard.AuthorizedUsers in sync
				// with Manage Access, and a grant/downgrade/revocation must bind
				// now — not after the 30-day session expires. This is the fix for
				// the recurring "owner access required for a granted owner" class
				// (3rd report; see session_live_role.go). ok=false means the
				// allowlist is enforced and the user was REVOKED: fall through
				// unauthenticated instead of honoring the stale session.
				if role, ok := s.liveSessionRole(sess); ok {
					r.Header.Set("X-Hive-User", sess.Username)
					r.Header.Set("X-Hive-Role", role)
					if isOwnerRole(role) {
						r.Header.Set(ownerRoleVerifiedHeader, "true")
					}
					trusted = true
				}
			}
		}

		// Shared-token header path for programmatic API clients. This is
		// an internal credential, not a browser session, so it is only accepted
		// from the Authorization header — never from the URL query string or session
		// cookie. On a direct-route spoke it is DISABLED: the shared token grants
		// no per-user identity, so accepting it would let any holder act as an
		// unscoped owner and defeat the per-hive allowlist. Direct-route callers
		// must use a per-user session instead.
		if !trusted && !directRouteAuthz && s.authToken != "" {
			token := r.Header.Get("Authorization")
			expected := "Bearer " + s.authToken
			if secureCompare(token, expected) || secureCompare(token, s.authToken) {
				trusted = true
				// Same reasoning as the X-Hive-Internal path above: the shared
				// dashboard token is the operator credential, and the dashboard
				// UI itself authenticates with it (Authorization: Bearer from
				// localStorage) on token-secured spokes reached directly. The
				// per-user session path already ran and did not match, and
				// inbound identity headers were stripped, so granting owner here
				// requires possession of the secret — nothing less (#4134).
				r.Header.Set("X-Hive-User", s.verifiedOwnerUser(dashboardFallbackOwnerUser))
				r.Header.Set("X-Hive-Role", config.RoleOwner)
				r.Header.Set(ownerRoleVerifiedHeader, "true")
				// The chat spine delegates audit attribution with its operator token.
				// Only this authenticated path may consume the claimed actor;
				// session/proxy identities and authorization remain authoritative.
				if actor := r.Header.Get("X-Hive-Chat-Actor"); actor != "" {
					r.Header.Set("X-Hive-User", actor)
				}
			}
		}

		// Read-only widget token (#12147): admits ONLY a GET of the widget
		// summary path, as a read-role identity. It is never consulted for any
		// other path, so it cannot reach a mutation or stand in for a session.
		if !trusted && widgetTokenAuthenticates(r) {
			trusted = true
			widgetTokenIdentity(r)
		}
		// Linux widget keys (#23679): the same read-only gate, checked against
		// their own store, so they never disturb the token above.
		if !trusted && linuxWidgetKeyAuthenticates(r) {
			trusted = true
		}

		// Desktop companion token (#18596): admits ONLY the companion meeting
		// routes, as the minting user at their live role (read-write or
		// owner). It never reaches the token page or any other route.
		if !trusted && s.companionTokenAuthenticates(r) {
			trusted = true
		}

		if !trusted && r.URL.Path == "/api/knowledge/export" {
			profile, reason := authenticateContributorToken(registrationTokenFromAuthorization(r), s.contributorTokenPolicy())
			if profile == nil && reason == contributorTokenExpired {
				jsonError(w, reason, http.StatusUnauthorized)
				return
			}
			if profile != nil && profile.TrustTier != "revoked" {
				trusted = true
				r.Header.Set("X-Hive-User", profile.GitHubUsername)
				r.Header.Set("X-Hive-Role", config.RoleRead)
			}
		}

		if !trusted {
			if proxyProofRejectReason != "" {
				// The hub ALREADY authenticated this browser (it injected
				// X-Hive-User) and only the proof failed, so signing in again
				// can never help. This must not be a 401: the hosted Ingress
				// runs with proxy_intercept_errors and `error_page 401 =
				// auth-signin`, so a 401 here is turned into a redirect to the
				// hub's /login, which finds a valid session and bounces the
				// browser straight back — the redirect loop of #9785, which the
				// hub cannot break because its own auth-check keeps passing.
				writeProxyProofRejected(w, r, proxyProofRejectReason)
				return
			}
			// A top-level browser navigation (the address bar, or a link posted
			// in an advisory digest) cannot read a JSON error body, so it gets
			// the sign-in page instead of a dead end — carrying the requested
			// path so the device flow returns the person to the export rather
			// than dropping them on the dashboard root (#21120). Programmatic
			// clients (fetch, curl, SSE) keep the JSON 401 they can parse.
			browserNavigation := (r.Method == http.MethodGet || r.Method == http.MethodHead) && wantsHTMLDocument(r)
			if strings.HasPrefix(r.URL.Path, "/api/") && !browserNavigation {
				w.Header().Set("Content-Type", "application/json")
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			} else {
				next := ""
				if browserNavigation {
					next = r.URL.RequestURI()
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(s.signInPageFor(next)))
			}
			return
		}
		// A user-session terminal is the exception: the read role watches it
		// read-only, authorised per session by guardTerminalSession.
		if isTerminalPath(r.URL.Path) && !terminalRoleAllowed(r.Header.Get("X-Hive-Role")) && !requestNamesUserSession(r) {
			writeTerminalRoleForbidden(w, r)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// directRouteAuthzEnabled reports whether this spoke enforces per-user
// authorization on device-flow logins (a per-hive authorized-users allowlist is
// configured). When true the spoke is reached directly (no hub nginx), so
// client-supplied identity headers are untrusted and identity comes only from a
// server-side session.
func (s *Server) directRouteAuthzEnabled() bool {
	return s.deps != nil && s.deps.Config != nil &&
		s.deps.Config.Dashboard.IsDirectRouteAuthzEnabled()
}

func (s *Server) verifiedOwnerUser(fallback string) string {
	if owner := s.configuredOwnerUser(); owner != "" {
		return owner
	}
	if fallback = strings.TrimSpace(fallback); fallback != "" {
		return fallback
	}
	return dashboardFallbackOwnerUser
}

func (s *Server) configuredOwnerUser() string {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return ""
	}
	for i, entry := range s.deps.Config.Dashboard.AuthorizedUsers {
		name, role := dashboardAuthorizedUserEntry(entry)
		if name == "" {
			continue
		}
		if role == config.RoleOwner || (role == "" && i == 0) {
			return name
		}
	}
	return ""
}

// isOwnerLogin reports whether login holds the dashboard owner role. It is
// the hive's explicit owner check: the configured owner identities in
// dashboard.authorized_users (the first entry without an explicit role, plus
// every ":owner" entry), normalised the way the ownership and fleet-report
// surfaces normalise them and compared case-insensitively. It deliberately
// does not consult a contributor trust tier or merge rights, so a merger who
// is not an owner is not treated as one.
func (s *Server) isOwnerLogin(login string) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	check := ownerLoginCheck(s.deps.Config)
	return check != nil && check(login)
}

// AuthorizedUserEntry splits a dashboard.authorized_users entry
// ("login" or "login:role") into its login and role.
func AuthorizedUserEntry(entry string) (name, role string) {
	return dashboardAuthorizedUserEntry(entry)
}

func dashboardAuthorizedUserEntry(entry string) (name, role string) {
	entry = strings.TrimSpace(entry)
	if idx := strings.LastIndex(entry, ":"); idx >= 0 {
		name = strings.TrimSpace(entry[:idx])
		role = strings.ToLower(strings.TrimSpace(entry[idx+1:]))
		if config.ValidRole(role) {
			return name, role
		}
	}
	return entry, ""
}

// requestRoleAllowsOwner reports whether the request should be treated as an
// owner for owner-gated endpoints. It reads X-Hive-Role, which the authenticate
// middleware injects from a per-user session or from a proof-verified hub header.
//
// SECURITY (F9, CWE-862): a MISSING role must default to LEAST privilege on any
// spoke that has an auth boundary (a shared token or a direct-route allowlist).
// On such a spoke an empty role means no identity was established — either a
// dev/misconfig, or a request that reached the handler without being
// authenticated — and must NOT be silently promoted to owner (which previously
// let a missing-header request download the raw hive.yaml verbatim). The
// legitimate owner always arrives with X-Hive-Role set.
//
// The empty-role==owner convenience is preserved ONLY for a genuinely open spoke
// (no auth_token AND no allowlist), where there is no security boundary at all
// and the whole dashboard is already admitted anonymously.
func (s *Server) requestRoleAllowsOwner(r *http.Request) bool {
	role := r.Header.Get("X-Hive-Role")
	if role == "owner" {
		return true
	}
	if role == "" {
		// Least privilege: only an open/dev spoke (no boundary) may treat a
		// missing role as owner.
		return s.authToken == "" && !s.directRouteAuthzEnabled()
	}
	return false
}

// hubProxied reports whether this spoke sits behind the hub's nginx, which
// injects per-user X-Hive-User/X-Hive-Role identity headers. There the shared
// dashboard token is a server-to-server credential only and must never be
// requested from (or disclosed to) a browser.
func (s *Server) hubProxied() bool {
	return s.deps != nil && s.deps.Config != nil && s.deps.Config.Dashboard.HubProxied
}

// isPublicRequest is isPublicPath with the method in hand. The /api/skins
// subtree is public for READS (catalogue, manifests, compiled CSS) but its
// library mutations — POST /api/skins/import and
// DELETE /api/skins/{owner}/{slug}/{version} — share the prefix and must
// stay behind full authentication: the public branch resolves only proxy
// and session identities, so routing the shared-token operator
// (X-Hive-Internal) through it would lock the owner out of their own
// library (#4134 class). Everything else is method-blind as before.
func (s *Server) isPublicRequest(r *http.Request) bool {
	if !s.isPublicPath(r.URL.Path) {
		return false
	}
	if r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/skins/") {
		return false
	}
	return true
}

// isPublicPath returns true for paths that should be accessible without
// authentication even when DASHBOARD_AUTH_TOKEN is set. This covers health
// checks, the snapshot preview, the contribute flow, and auth negotiation.
func (s *Server) isPublicPath(path string) bool {
	switch {
	case strings.HasPrefix(path, "/api/health"):
		return true
	case path == "/api/readyz":
		// The kubelet readiness probe hits this UNAUTHENTICATED. Public like
		// /api/health and /api/livez, or every probe 401s and the pod never
		// becomes Ready.
		return true
	case path == "/api/livez":
		// The kubelet liveness probe hits this UNAUTHENTICATED — it must be
		// public like /api/health, or every probe 401s, the probe never fails
		// on a stale heartbeat (it fails on auth instead), and a dead-heartbeat
		// pod is never restarted (the exact bug this endpoint was added to fix).
		return true
	case path == "/api/auth/token":
		return true
	case isForgejoKeyListPath(path) && s.forgejoServedIntegration() != nil:
		// The forgejo.integration discovery document and key list (#19996).
		// Public only while forgejo.integration.serve_key_list is on; they
		// hold public keys only, and Forgejo fetches them with no credential
		// and follows no redirect, so a login gate would break every token.
		// handleForgejoKeyList re-checks the setting, serves GET only and
		// rate limits per client address.
		return true
	case path == "/auth/return":
		return true
	case isTaskWorkflowHookPath(path) && s.taskWorkflowHooksOn():
		// Task workflow run-trigger hooks (#20642). Public only while task
		// workflows and run-trigger tokens are on; the handler does the real
		// authentication (a scoped, revocable token) and audits every use.
		return true
	case path == publicKnowledgeMCPPath && s.publicKnowledgeEnabled():
		// Owner-switched, read-only MCP knowledge endpoint (#10615). Public only
		// while the dashboard setting or HIVE_PUBLIC_KNOWLEDGE is on;
		// handlePublicKnowledgeMCP re-checks the switch and 404s otherwise,
		// and serves no write method at all.
		return true
	case path == "/metrics" && metricsEnabled():
		// Prometheus scrape target — bypasses dashboard auth only when
		// explicitly enabled via HIVE_METRICS_ENABLED (Prometheus cannot
		// authenticate via device flow). NOT actually open: handleMetrics
		// requires the HIVE_METRICS_TOKEN bearer token and fails closed (403)
		// when no token is configured (#3785).
		return true
	case path == "/snapshot" || strings.HasPrefix(path, "/snapshot/"):
		return true
	case strings.HasPrefix(path, "/api/snapshot"):
		return true
	case path == "/api/style":
		// Sanitized, same-origin CSS for public snapshot/read-only preview links.
		return true
	case path == "/api/experience/layers":
		// Experience layer catalog (RFC #22969). Static presentation metadata:
		// sections, defaults and control gates, with no identity, config or
		// secret in the payload. The browser needs it before the first status
		// render, and the gate itself still comes from the signed-in
		// /api/onboarding/status.
		return true
	case path == "/api/themes" || path == "/api/theme.css":
		// Shared dashboard/contributor theme catalog and stylesheet. /contribute is
		// public, so its same-origin theme CSS and contributor-scoped picker data
		// must be public too. The owner-only config API remains private.
		return true
	case path == "/api/skins" || path == "/api/skin.css" || path == "/api/skin/layout":
		// Built-in skin catalogue and compiled skin CSS and layout (ADR-0102).
		// Public for the same reason as /api/themes and /api/theme.css, which
		// they wrap: they carry only presentation, never data or permissions.
		return true
	case strings.HasPrefix(path, "/api/skins/"):
		// Skin manifests (GET /api/skins/{owner}/{slug}/{version}, ADR-0102):
		// metadata of a library skin, presentation only, so public like the
		// catalogue. READS ONLY — the library mutations under the same prefix
		// (POST /api/skins/import, DELETE /api/skins/{owner}/{slug}/{version})
		// are pulled back behind full authentication, method-aware, in
		// isPublicRequest so the shared-token operator path keeps working.
		return true
	case path == "/tokens.css":
		// Shared ADR-0018 design-token sheet. /contribute is public when a
		// spoke uses dashboard auth, so its same-origin stylesheet must be public
		// too; the sheet contains only static custom properties and aliases.
		return true
	case path == "/branding/custom.css":
		// Operator branding stylesheet (#5854 guards). It is linked from the
		// served index and must be loadable WITHOUT a session: behind the auth
		// gate an unauthenticated fetch is answered by the sign-in page (or,
		// on a hosted spoke, by the Ingress's 302 to the hub login), which the
		// browser refuses to apply as CSS — a stylesheet cannot require auth.
		// Public like the other presentation-only sheets: the handler reads a
		// guarded operator file and serves only text/css.
		return true
	case path == "/manifest.webmanifest":
		// PWA manifest (RFC #22969 S-19): public metadata only — name, icons,
		// theme colour, display. The browser fetches it as a subresource, and
		// behind the auth gate that fetch is answered by the sign-in page or,
		// on a hosted spoke, redirected to the hub login — a cross-origin URL
		// the dashboard CSP (default-src 'self', no manifest-src) blocks, so
		// the manifest silently never loaded. Public like the static file this
		// handler replaced; the display member leaks no secret.
		return true
	case path == "/components.css":
		// Shared ADR-0018 component recipes. /contribute is public when a spoke
		// uses dashboard auth, so its same-origin stylesheet must be public too.
		// The unlinked /design-system.html preview remains auth-gated.
		return true
	case path == "/contribute" || strings.HasPrefix(path, "/contribute/"):
		return true
	case path == "/api/contribute" || strings.HasPrefix(path, "/api/contribute/"):
		// SECURITY (C5): match ONLY the contribute flow (/api/contribute and its
		// subtree /api/contribute/...), NOT the sibling admin routes under
		// /api/contributors/... (trust/revoke/requeue/delete). A bare HasPrefix
		// of "/api/contribute" also matched "/api/contributors/..." because the
		// letters after the prefix ("rs/...") don't start with a boundary — so
		// those mutation routes were exempted from authenticate entirely and were
		// reachable anonymously on OpenShift Routes / in-cluster (no auth proxy).
		// The trailing-slash boundary excludes /api/contributors while keeping the
		// real public routes (register, the WS upgrade, status, etc.) public.
		return true
	case path == "/api/v1" || strings.HasPrefix(path, "/api/v1/"):
		// GitHub bearer authentication is enforced by handleAPIv1. Keeping this
		// versioned prefix outside dashboard session auth lets non-browser clients
		// reach that handler without trusting cookies or X-Hive-* headers.
		return true
	case path == "/leaderboard" || strings.HasPrefix(path, "/leaderboard/"):
		return true
	case strings.HasPrefix(path, "/api/leaderboard"):
		return true
	case strings.HasPrefix(path, "/api/cards/"):
		return true
	case strings.HasPrefix(path, "/cards/") || strings.HasPrefix(path, "/share/"):
		return true
	case strings.HasPrefix(path, "/api/gh-user-auth/"):
		return path != "/api/gh-user-auth/logout"
	case path == openRouterCallbackPath:
		// OpenRouter OAuth PKCE return: the sponsor's browser comes back with no
		// session, so the path must be public. The single-use state token in the
		// query IS the credential — the handler verifies it (unknown/expired/
		// replayed states are rejected) before storing anything.
		return true
	case path == linearAgentCallbackPath:
		// Linear agent OAuth return (RFC #4492 Part 2): the installing admin's
		// browser comes back from linear.app with no hive session. The
		// single-use state token is the credential, verified server-side.
		return true
	case path == meetingsInvitesPath || path == meetingsCalendarProofPath || path == inboxEmailPath ||
		path == inboxEmailChunkPath || path == inboxEmailReportPath:
		// hive-mx mail relayed by the hub (#18395): hive-mx and the hub hold
		// no dashboard session. The chunk path carries every delivery over
		// one relay piece (#18564): left out of this list, a mail with more
		// than about 512 KiB of attachments was turned away here with a 401
		// and retried by its sender until it expired (#18699).
		// NOT actually open: each handler fails closed
		// without this hive's relay key and verifies the hub's relay
		// signature (X-Hive-Relay-Delivery, skew and replay checks) over the
		// raw body before reading it.
		return true
	case path == gitlabWebhookPath || path == giteaWebhookPath:
		// GitLab and Gitea webhooks (hivecommons/hive#22087): the forge's
		// servers cannot hold a dashboard session. NOT actually open: the
		// handlers fail closed without gitlab.webhook_secret_env /
		// gitea.webhook_secret_env and verify GitLab's X-Gitlab-Token
		// (constant-time) or Gitea's HMAC X-Gitea-Signature over the raw
		// body before reading it.
		return true
	case path == gitlabAuthStartPath || path == gitlabAuthCallbackPath ||
		path == giteaAuthStartPath || path == giteaAuthCallbackPath:
		// GitLab/Gitea sign-in (hivecommons/hive#22087): the start and
		// callback legs run before any session exists. NOT actually open:
		// the callback must present the single-use state the start route
		// minted, and the session is issued only after the allowlist
		// authorizes the resolved identity.
		return true
	case path == githubWebhookPath:
		// GitHub App webhooks (direct or relayed by the hub): GitHub cannot
		// hold a dashboard session. NOT actually open — the handler fails
		// closed without GITHUB_WEBHOOK_SECRET or a hub relay key and
		// verifies the HMAC X-Hub-Signature-256 (or the hub's relay
		// signature, with replay protection) over the raw body.
		return true
	case path == linearAgentWebhookPath:
		// Linear AgentSessionEvent webhooks: Linear's servers cannot hold a
		// dashboard session. NOT actually open — the handler fails closed
		// without LINEAR_WEBHOOK_SECRET and verifies the HMAC signature over
		// the raw body plus the signed timestamp's replay window.
		return true
	case path == githubMentionWebhookPath:
		// GitHub mention accelerator webhooks: GitHub's servers cannot hold a
		// dashboard session. NOT actually open — pkg/mention verifies
		// X-Hub-Signature-256 before triggering a poll cycle.
		return true
	case path == "/sso":
		// SSO handoff exchange: the caller has no session yet, the signed hub
		// token IS the credential. The handler itself verifies the token and
		// the authorized_users allowlist before minting a session, so exposing
		// the path unauthenticated does not weaken the allowlist gate.
		return true
	case path == "/gh-setup":
		// GitHub App Setup URL return: GitHub redirects a fresh browser here
		// after install, often without a hive session. The handler accepts only
		// IDs verified by an App-JWT lookup against this app and this hive's org.
		return true
	default:
		return false
	}
}

func isPublicPath(path string) bool {
	return (&Server{}).isPublicPath(path)
}

// loginPage is a self-contained HTML page served to unauthenticated browser
// requests. It drives the GitHub Device Flow so users can log in without
// the full dashboard SPA being publicly accessible.
const loginPage = `<!DOCTYPE html>
<html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
` + dashboardRobotsMetaTag + `
<title>Hive — Sign In</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;
  background:#0f172a;color:#e2e8f0;display:flex;align-items:center;justify-content:center;min-height:100vh}
.card{background:#1e293b;border-radius:12px;padding:40px;max-width:420px;width:90%;text-align:center;
  box-shadow:0 4px 24px rgba(0,0,0,.4)}
h1{font-size:1.5rem;margin-bottom:8px;color:#f8fafc}
.subtitle{color:#94a3b8;margin-bottom:28px;font-size:.9rem}
.logo{font-size:2.5rem;margin-bottom:16px}
button{background:#238636;color:#fff;border:none;padding:12px 24px;border-radius:8px;font-size:1rem;
  cursor:pointer;width:100%;font-weight:600;transition:background .15s}
button:hover{background:#2ea043}
button:disabled{background:#374151;cursor:wait}
.code-wrap{position:relative;display:inline-block;margin:16px 0}
.code-box{font-family:monospace;font-size:2rem;font-weight:800;color:#60a5fa;letter-spacing:4px;
  padding:16px 48px 16px 16px;background:#0f172a;border-radius:8px;user-select:all}
.copy-btn{position:absolute;top:4px;right:4px;background:#238636;color:#fff;border:none;
  padding:3px 10px;border-radius:4px;cursor:pointer;font-size:.7rem;font-weight:600;width:auto;
  transition:background .15s}
.copy-btn:hover{background:#2ea043}
.copy-btn.copied{background:#166534}
.instructions{color:#94a3b8;font-size:.85rem;line-height:1.6;margin-bottom:16px}
a{color:#60a5fa;text-decoration:none}
a:hover{text-decoration:underline}
.status{margin-top:16px;font-size:.85rem;color:#94a3b8}
.spinner{display:inline-block;width:16px;height:16px;border:2px solid #475569;
  border-top-color:#60a5fa;border-radius:50%;animation:spin .8s linear infinite;vertical-align:middle;margin-right:6px}
@keyframes spin{to{transform:rotate(360deg)}}
.error{color:#f87171}
</style></head><body>
<div class="card">
  <div class="logo">🐝</div>
  <h1>Hive</h1>
  <p class="subtitle">Sign in with GitHub to access this dashboard</p>
  <div id="step-start">
    <button id="btn-start" data-action="startFlow">Sign in with GitHub</button>
  </div>
  <div id="step-code" style="display:none">
    <p class="instructions">Enter this code at GitHub:</p>
    <div class="code-wrap">
      <div class="code-box" id="user-code">--------</div>
      <button class="copy-btn" id="copy-btn" data-action="copyAndOpen">Copy &amp; Open</button>
    </div>
    <p class="instructions"><a id="verify-link" href="#" target="_blank" rel="noopener">Open GitHub verification page ↗</a></p>
    <p class="status"><span class="spinner"></span> Waiting for authorization…</p>
  </div>
  <div id="step-done" style="display:none">
    <p style="font-size:1.2rem;color:#4ade80;margin-bottom:16px">✓ Signed in</p>
    <p class="instructions">Redirecting…</p>
  </div>
  <div id="step-error" style="display:none">
    <p class="error" id="error-msg"></p>
    <button data-action="reload" style="margin-top:16px">Try again</button>
  </div>
</div>
<script>
// Event delegation (no inline on*= attributes; CSP script-src-attr is 'none').
document.addEventListener('click',function(e){
  var el=e.target.closest('[data-action]');
  if(!el)return;
  switch(el.getAttribute('data-action')){
    case 'startFlow':startFlow();break;
    case 'copyAndOpen':copyAndOpen();break;
    case 'reload':location.reload();break;
  }
});
function showStep(id){['step-start','step-code','step-done','step-error'].forEach(
  s=>document.getElementById(s).style.display=s===id?'block':'none')}
function showError(msg){document.getElementById('error-msg').textContent=msg;showStep('step-error')}
function copyAndOpen(){
  var code=document.getElementById('user-code').textContent;
  var url=document.getElementById('verify-link').href;
  var btn=document.getElementById('copy-btn');
  function open(){
    // Open the GitHub verification page in a new tab where the code is
    // already on the clipboard, ready to paste — one click, not two.
    if(url && url!=='#'){window.open(url,'_blank','noopener')}
    btn.textContent='Copied!';btn.classList.add('copied');
    setTimeout(function(){btn.textContent='Copy \u0026 Open';btn.classList.remove('copied')},2000);
  }
  if(navigator.clipboard && navigator.clipboard.writeText){
    navigator.clipboard.writeText(code).then(open,open);
  } else { open(); }
}
async function startFlow(){
  document.getElementById('btn-start').disabled=true;
  try{
    var r=await fetch('/api/gh-user-auth/start',{method:'POST'});
    var d=await r.json();
    if(!r.ok){showError(d.error||'Failed to start login');return}
    document.getElementById('user-code').textContent=d.user_code;
    document.getElementById('verify-link').href=d.verification_uri;
    showStep('step-code');
    poll(d.interval||5,d.flow_id||'');
  }catch(e){showError('Network error: '+e.message)}
}
async function poll(interval,flowId){
  var ms=interval*1000;
  // Return path attached by the server when a signed-out browser opened a
  // deep link (e.g. an advisory digest's CSV export). Empty on the plain page.
  var next=document.body.getAttribute('data-next')||'';
  async function check(){
    try{
      // flow_id proves this poll belongs to the flow WE started — the server
      // refuses to mint the session for any poll that cannot present it.
      var r=await fetch('/api/gh-user-auth/poll',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({flow_id:flowId})});
      var d=await r.json();
      if(d.status==='complete'){showStep('step-done');setTimeout(function(){location.href='/api/gh-user-auth/session'+(next?'?next='+encodeURIComponent(next):'')},1000);return}
      if(d.status==='error'){showError(d.error||'Authorization failed');return}
      if(d.status==='slow_down'){ms=Math.min(ms+5000,30000);setTimeout(check,ms);return}
      if(d.status==='pending'){setTimeout(check,ms);return}
      // Any other shape is terminal (e.g. an HTTP error body with no status) —
      // surface it instead of silently polling forever.
      if(!r.ok||d.error){showError(d.error||('Login failed ('+r.status+')'));return}
      setTimeout(check,ms);
    }catch(e){setTimeout(check,ms)}
  }
  setTimeout(check,ms);
}
</script></body></html>`

// signInPage returns the page served to an unauthenticated browser: the
// forge's own OAuth page when this hive's project.forge is GitLab or Gitea
// with a configured OAuth client (hivecommons/hive#22087), else the GitHub
// device-flow loginPage, else hubSignInPage when the operator turned GitHub
// sign-in off with dashboard.github_sign_in: false (#19618).
func (s *Server) signInPage() string {
	if kind := s.forgeSignInProvider(); kind != "" {
		return forgeSignInPageFor(kind, "")
	}
	if s.githubSignInEnabled() {
		return loginPage
	}
	return hubSignInPage(s.deps.Config.HubSignInLink())
}

// signInPageFor is signInPage with a post-login return path. next must be a
// same-origin path (see isSafeLocalNext); anything else, and the dashboard
// root itself, serves the unchanged page. The device-flow page carries the
// return path in its body tag and the forge pages in the start link; the hub
// sign-in page hands the browser to the hub's /open route, which currently
// always lands on the dashboard root.
func (s *Server) signInPageFor(next string) string {
	if kind := s.forgeSignInProvider(); kind != "" {
		return forgeSignInPageFor(kind, next)
	}
	if !s.githubSignInEnabled() || !isSafeLocalNext(next) {
		return s.signInPage()
	}
	return strings.Replace(loginPage, loginPageBodyTag,
		`<body data-next="`+html.EscapeString(next)+`">`, 1)
}

// loginPageBodyTag is the exact <body> open tag in loginPage; signInPageFor
// replaces it to attach the return path.
const loginPageBodyTag = "<body>"

// wantsHTMLDocument reports whether an unauthenticated request is a top-level
// browser navigation. Sec-Fetch-Dest is authoritative when the browser sends
// it (fetch/XHR use "empty", EventSource "empty", images "image"); without it,
// fall back to the Accept header's text/html preference.
func wantsHTMLDocument(r *http.Request) bool {
	if dest := strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")); dest != "" {
		return strings.EqualFold(dest, "document")
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// isSafeLocalNext accepts only a same-origin absolute path, so a post-login
// return can never become an open redirect. "//host" and "/\host" are
// protocol-relative in browsers, and control characters are always refused.
func isSafeLocalNext(next string) bool {
	if next == "" || next == "/" || next[0] != '/' {
		return false
	}
	if strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return false
	}
	return !strings.ContainsAny(next, "\r\n\t")
}

// githubSignInEnabled reports whether the GitHub device flow is offered.
// Without a config it stays on, as it always has.
func (s *Server) githubSignInEnabled() bool {
	if s.deps == nil || s.deps.Config == nil {
		return true
	}
	return s.deps.Config.Dashboard.GitHubSignInEnabled()
}

// hubSignInPage is the login page of a hive whose GitHub sign-in is off. It
// has no script: the only way in is a plain link to the hub's /open route,
// which signs the person in at the hub and hands them back through /sso. An
// empty link means the hive cannot build one (no hub URL or hive ID), and the
// page says so instead of showing a dead link.
func hubSignInPage(link string) string {
	action := `<p class="error">Sign-in through the hub is not configured on this hive. ` +
		`Ask the hive operator to set hub.url (or dashboard.hub_sign_in_url) and hive_id.</p>`
	if link != "" {
		action = `<a class="btn" href="` + html.EscapeString(link) + `">Sign in through the hub</a>`
	}
	return `<!DOCTYPE html>
<html lang="en"><head>
<meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
` + dashboardRobotsMetaTag + `
<title>Hive Sign In</title>
<style>
*{margin:0;padding:0;box-sizing:border-box}
body{font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;
  background:#0f172a;color:#e2e8f0;display:flex;align-items:center;justify-content:center;min-height:100vh}
.card{background:#1e293b;border-radius:12px;padding:40px;max-width:420px;width:90%;text-align:center;
  box-shadow:0 4px 24px rgba(0,0,0,.4)}
h1{font-size:1.5rem;margin-bottom:8px;color:#f8fafc}
.subtitle{color:#94a3b8;margin-bottom:28px;font-size:.9rem}
.logo{font-size:2.5rem;margin-bottom:16px}
.btn{display:block;background:#238636;color:#fff;padding:12px 24px;border-radius:8px;font-size:1rem;
  font-weight:600;text-decoration:none}
.btn:hover{background:#2ea043}
.error{color:#f87171;font-size:.9rem;line-height:1.6}
</style></head><body>
<div class="card">
  <div class="logo">🐝</div>
  <h1>Hive</h1>
  <p class="subtitle">Sign in through your hub to access this dashboard</p>
  ` + action + `
</div>
</body></html>`
}

func (s *Server) Handler() http.Handler {
	return s.observeRequests(s.withHostedGatewayPassthrough(s.noIndex(withDashboardRESTCaller(s.authenticatedMux()))))
}

// withDashboardRESTCaller attributes the GitHub REST calls a dashboard request
// makes to "hive:dashboard_api" in /api/gh-rate-limits instead of plain
// "hive". A handler that tags its calls more narrowly keeps its own name.
func withDashboardRESTCaller(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(github.WithRESTCaller(r.Context(), "hive:dashboard_api")))
	})
}

func (s *Server) roleEnforcement(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		role := r.Header.Get("X-Hive-Role")
		if role == "" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("X-Hive-Role", role)
		w.Header().Set("X-Hive-User", r.Header.Get("X-Hive-User"))
		if role == "read" && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			// SECURITY (C5): use the same trailing-slash boundary as isPublicPath so
			// the read-only write-gate exemption covers ONLY the contribute flow
			// (/api/contribute[/...]) and NOT the /api/contributors/... admin
			// mutation routes. A bare HasPrefix("/api/contribute") also matched
			// "/api/contributors/...", letting a "read" viewer promote/revoke/delete
			// contributors past this gate.
			isContributeFlow := r.URL.Path == "/api/contribute" || strings.HasPrefix(r.URL.Path, "/api/contribute/")
			// /api/stars and /api/experience/tier are personal view preferences
			// (api_stars.go, viewlevel), not hive state.
			isViewPreference := r.URL.Path == "/api/stars" || r.URL.Path == "/api/experience/tier"
			if !isContributeFlow && r.URL.Path != "/api/gh-user-auth/status" && !isViewPreference {
				http.Error(w, `{"error":"your permissions on this hive are read-only, so changes are not allowed. Contact the owner of this hive to ask for write permissions."}`, http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// BeginStatusSnapshot returns the current mutation epoch. Callers that build
// a full status snapshot should capture this BEFORE reading any state and
// pass it to UpdateStatusIfFresh, which drops the snapshot if a mutation
// landed while it was being built (#4348).
func (s *Server) BeginStatusSnapshot() uint64 {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	return s.statusMutationEpoch
}

// noteStatusMutation records that server-side state just changed. It returns
// the minimum StatusSeq a published snapshot must carry to be guaranteed to
// reflect the mutation — any snapshot published with a lower seq was built
// before it. Mutation handlers hand this floor to the frontend so it can
// discard stale in-flight status responses (#4348).
func (s *Server) noteStatusMutation() uint64 {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.statusMutationEpoch++
	return s.statusSeq + 1
}

// UpdateStatus publishes a snapshot unconditionally (epoch captured at entry).
// Prefer BeginStatusSnapshot + UpdateStatusIfFresh when the snapshot build is
// slow enough for a mutation to race it.
func (s *Server) UpdateStatus(status *StatusPayload) {
	s.UpdateStatusIfFresh(status, s.BeginStatusSnapshot())
}

// UpdateStatusIfFresh publishes the snapshot unless a state mutation happened
// after buildEpoch was captured — a stale build must not overwrite (and then
// broadcast) pre-mutation values the operator has already seen change.
// Returns whether the snapshot was published; the mutation's own
// refresh-after-mutation rebuild repaints shortly after a drop.
func (s *Server) UpdateStatusIfFresh(status *StatusPayload, buildEpoch uint64) bool {
	if status == nil {
		return false
	}
	if s.deps != nil && s.deps.Config != nil {
		status.ACMMLevel = detectACMMLevel(s.deps.Config)
		status.ACMMPackAgents = buildACMMPackAgents(s.deps.Config)
		status.GitHubBaseURL = s.deps.Config.GitHub.ResolvedBaseURL()
		if issue := config.ValidateRepoTargets(s.deps.Config); issue != nil {
			status.RepoTargetMisconfigured = true
			status.RepoTargetIssue = issue.Message
		} else {
			status.RepoTargetMisconfigured = false
			status.RepoTargetIssue = ""
		}
	}
	// The Overview card's stash for this snapshot (overview_card_stash.go),
	// built here, before the status lock, and stored with the snapshot only
	// if it is published.
	cardNext := s.buildCardStash(status)
	attachSuppressedStages(status.Repos, s.stageStoreOrShared())
	// Lane health is folded before the standby reads below: the standby
	// counts and the auto-dispatch trigger consume the same rows
	// (hivecommons/hive#29294).
	status.LaneHealth = s.observeLaneHealth(time.Now())
	cardNext.addStages(status, s.stageStoreOrShared())
	status.ContributorPool = s.BuildContributorPoolStatus()
	status.Inception = s.buildFrontendInception()
	if s.contributeHub != nil {
		// Use the admission queue that standby dispatch reads, so qualification
		// counts cannot include work assigned to another lane or held from dispatch.
		// withheldAll keeps the pass's refusals for the Overview card; the
		// queue is built by the same ladder in the same order either way.
		s.statusMu.RLock()
		var admissionSeq int64
		if s.status != nil {
			admissionSeq = int64(s.status.StatusSeq)
		}
		s.statusMu.RUnlock()
		snap := s.contributeHub.admissionQueueSnapshot(readyQueueDefaultLimit, withheldAll)
		cardNext.addAdmission(snap, admissionSeq, time.Now())
		// Issue churn rows name their merged PRs from the merged ledger;
		// the Entry lookups run only for the merged PRs of such rows.
		cardNext.addChurnMerged(func(repo string, number int) (MergedLedgerEntry, bool) {
			return s.mergedLedger().Entry(repo, number)
		})
		queue := snap.queue
		// The standby counts read the same lane set the auto-dispatch
		// trigger below uses, so a degraded lane that opted into failover
		// counts its qualified standbys exactly like a governor-paused one
		// (hivecommons/hive#29294).
		standbyLanes := s.standbyDispatchLanes(status)
		status.Governor.QualifiedStandbys = s.contributeHub.QualifiedStandbyCounts(
			standbyLanes,
			standbyLaneItems(standbyLanes, queue))
		status.Governor.SuspendedStandbys = s.contributeHub.SuspendedStandbyCounts(standbyLanes)
	}
	status.Swarm = s.SwarmSnapshot()
	s.attachFleetCostWindows(status, time.Now())

	s.githubAppMu.RLock()
	status.GitHubAppRequired = s.githubAppRequired
	status.GitHubAppInstallURL = s.githubAppInstallURL
	status.Capabilities = s.capabilitiesStatus()
	status.GitHubAppPermIssue = s.githubAppPermIssue
	status.GitHubAppState = s.githubAppState
	s.githubAppMu.RUnlock()
	status.PRGate = s.PRGateHealth()
	status.ClankerRequested = s.ClankerRequestedStatus(time.Now())
	status.GitHubReachability = s.githubReachabilityStatus()

	// CONFIG-TRUTH OVERRIDE, applied last so no probe-derived field can veto
	// it: a real App with installation_id 0 must light the install banner the
	// moment the page loads. The recheck loop's SetGitHubAppRequired state is
	// probe-derived and can lag (or, after a "Reset Forge App", hold an empty
	// install URL because the raw app_slug/base_url went blank); the RESOLVED
	// config — the same values the Forge App tab displays — is what the banner
	// must render. Operator-side classifications (key-missing/key-invalid/
	// no-app-assigned) are preserved: only an empty state is filled in, and
	// the placeholder app_id never reaches here (ConfiguredButUninstalled
	// requires a real App).
	if s.deps != nil && s.deps.Config != nil {
		g := s.deps.Config.GitHub
		if g.ConfiguredButUninstalled() {
			status.GitHubAppInstallMissing = true
			status.GitHubAppRequired = true
			if status.GitHubAppState == "" {
				status.GitHubAppState = githubAppStateNotInstalledToken
			}
		}
		if status.GitHubAppRequired && status.GitHubAppInstallURL == "" {
			status.GitHubAppInstallURL = g.AppInstallURL()
		}
	}
	// Derived AFTER the GitHub App / repo-target fields are final so the
	// classification never disagrees with the banners rendered from them.
	var onboardingCfg *config.Config
	if s.deps != nil {
		onboardingCfg = s.deps.Config
	}
	status.OnboardingIssues = onboardingIssuesFor(status, onboardingCfg)
	// Credential provenance for the gate: which providers the owner actually
	// signed in to, as opposed to ones provisioning staged a token for.
	status.OwnerProviderLogins = s.ownerProviderLogins()
	status.Onboarding = onboardingStatusFor(status, onboardingCfg)

	status.InferenceBackends = s.buildInferenceBackends()
	status.Spektacular = s.SpektacularStatus()
	if runs, err := s.activeRuns(false); err == nil {
		status.Runs = runs
		status.RunHistory = runHistoryFromProjection(runs, s.LifecycleTimeline().Journeys(0), SnapshotRunHistoryLimit)
	} else if s.logger != nil {
		s.logger.Warn("run projection unavailable for status payload", "error", err)
	}

	// Deep checks travel inside the status payload so every dashboard surface
	// (header pill included) renders the same truth the heartbeat sends the
	// hub. Judged against the payload in hand: it becomes s.status moments
	// from now, so "ready" must not fail merely because the first beat's
	// payload has not been assigned yet. Computed before statusMu is taken
	// below (healthSummaryFor must not run under it).
	s.statusMu.RLock()
	readyForDeep := s.ready
	s.statusMu.RUnlock()
	status.DeepHealth = s.healthSummaryFor(status, readyForDeep)

	s.reconcileKnowledgeGitSyncAlerts()
	s.reconcileDataJanitorAlert()
	s.reconcileWebhookAlerts()
	// Reviewer-lane saturation (hivecommons/hive#26493): reads the cached
	// dispatch state (cardFixDispatch may read the file, so it stays before
	// statusMu like every other reconcile here).
	s.reconcileReviewerLaneAlert()
	// Drain mode (producer hold) and the deterministic auto-balancer
	// (hivecommons/hive#22459): both are alerted from the same assembled
	// snapshot, and both only reassert/clear their alert on a steady state.
	s.reconcileProducerHold()
	s.reconcileFlowBalance(status)
	s.systemAlertsMu.RLock()
	if len(s.systemAlerts) > 0 {
		status.SystemAlerts = make([]SystemAlert, len(s.systemAlerts))
		copy(status.SystemAlerts, s.systemAlerts)
	}
	s.systemAlertsMu.RUnlock()

	s.hubBannerMu.RLock()
	if s.hubBanner != nil {
		b := *s.hubBanner
		status.HubBanner = &b
	}
	s.hubBannerMu.RUnlock()

	s.statusMu.Lock()
	if buildEpoch < s.statusMutationEpoch {
		curEpoch := s.statusMutationEpoch
		if s.statusConsecutiveStaleDrops+1 >= staleDropStarvationThreshold {
			// Bounded staleness: under sustained mutation churn every build
			// loses the race, so publish this one rather than starve
			// consumers. The counter resets below with the publish.
			drops := s.statusStaleDrops
			consecutive := s.statusConsecutiveStaleDrops
			s.logger.Warn("publishing possibly-stale status snapshot after consecutive stale drops",
				"buildEpoch", buildEpoch, "mutationEpoch", curEpoch, "staleDrops", drops, "consecutiveDrops", consecutive)
		} else {
			// A mutation landed after this snapshot's build began: its data
			// may predate the mutation. Drop it — the mutation's own refresh
			// rebuild (which began after the epoch bump) publishes the fresh
			// state.
			s.statusStaleDrops++
			drops := s.statusStaleDrops
			s.statusConsecutiveStaleDrops++
			consecutive := s.statusConsecutiveStaleDrops
			s.statusMu.Unlock()
			// A drop is a normal optimistic-concurrency race.
			s.logger.Info("dropping stale status snapshot built before a mutation",
				"buildEpoch", buildEpoch, "mutationEpoch", curEpoch, "staleDrops", drops, "consecutiveDrops", consecutive)
			return false
		}
	}

	// Attach the advisory ACMM level-up recommendation (#5225) from the SAME
	// signal-collection path the /api/acmm-recommendation endpoint uses, so the
	// endpoint and the status payload cannot report different advice. Pure
	// computation over already-collected signals — no I/O on this hot path.
	// ADVISORY ONLY: this must never auto-apply a level.
	if advice := acmmadvisor.RecommendFromStatus(s.buildACMMStatusInputsFromStatus(status)); advice.CurrentLevel > 0 {
		status.ACMMAdvice = &advice
		s.AttachHiveAdvice(status, time.Now().UTC())
	}
	version, commit := fleetReportBuildInfo()
	s.AttachFleetReport(status, version, commit, !s.FleetReportFilesUpstream())
	// The governor built this snapshot from the enumeration its cycle began
	// with; webhook re-reads that landed since (a PR closed mid-cycle) are
	// re-applied so the publish cannot bring a gone row back.
	s.replayWebhookPatchesLocked(status, time.Now())
	s.statusConsecutiveStaleDrops = 0
	s.statusSeq++
	status.StatusSeq = s.statusSeq
	status.StatusStaleDrops = s.statusStaleDrops
	status.StatusInstance = strconv.FormatInt(s.startedAt.UnixNano(), 10)
	status.Timestamp = time.Now().UTC().Format(time.RFC3339)
	if status.TimeZone == "" {
		status.TimeZone = dashboardTimeZoneName()
	}
	s.status = status
	s.storeCardStash(cardNext)
	s.lastFullBroadcast = time.Now()
	s.statusMu.Unlock()

	if s.contributeHub != nil {
		// Suppressed lanes plus degraded failover lanes
		// (hivecommons/hive#29294): a lane whose provider guards fired hands
		// its queue to standby clankers the same way a paused one does.
		s.contributeHub.AutoDispatchStandby(s.standbyDispatchLanes(status))
	}
	// A new status is new stage truth: drop the memoised /api/stage-tracker
	// body so the next GET rebuilds from this payload instead of serving the
	// previous one for the rest of its TTL.
	nudgeTracker := s.invalidateStageTrackerCache()
	s.buildStageTrackerBoardSoon()
	// Backstop for closed items whose delivery never arrived or whose
	// confirming read was refused (hivecommons/hive#14159, #14064).
	s.maybeSweepClosedRows(time.Now().UTC())
	// A reviewer's scope question on the hive's own green PR is the hive's
	// to decide, not an 085 park (review_question_autodecide.go).
	s.maybeAutoDecideReviewQuestions(status, time.Now().UTC())
	// A reason that keeps returning an item between the same stages ends in
	// its fallback once the cycle budget is spent (pkg/stallfallback).
	s.maybeApplyStallFallbacks(status, time.Now().UTC())

	s.AppendTokenSparkline(status)
	s.AppendTrendHistory(status)
	// #4298: fold the budget window into per-window history so a closed window's
	// consumption survives the reset that erases the live number.
	s.ObserveBudgetWindow(status)

	s.broadcastStatus(status)
	if nudgeTracker {
		s.nudgeStageTracker(status.StatusSeq)
	}
	return true
}

// broadcastStatus sends status to the SSE clients as a full frame.
func (s *Server) broadcastStatus(status *StatusPayload) {
	// Hold statusMu through the snapshot: hold moves mutate the published
	// status under the write lock. The Overview card's dispatch cache may
	// read a file, so it is refreshed first, outside the lock.
	s.cardFixDispatch(time.Now().UTC())
	clankerRows := s.clankerStatusRows(time.Now().UTC())
	s.statusMu.RLock()
	data, err := json.Marshal(s.statusForDashboard(status, time.Now().UTC(), clankerRows))
	s.statusMu.RUnlock()
	if err != nil {
		s.logger.Warn("failed to marshal status for SSE", "error", err)
		return
	}
	s.broadcastFrame(fmt.Sprintf("data: %s\n\n", data))
}

// AddSystemAlert adds a critical alert visible on the dashboard.
func (s *Server) AddSystemAlert(id, severity, message string) {
	s.systemAlertsMu.Lock()
	defer s.systemAlertsMu.Unlock()
	_, guideStep, onboarding := ClassifyOnboardingMessage(message)
	for i, a := range s.systemAlerts {
		if a.ID == id {
			s.systemAlerts[i].Message = message
			s.systemAlerts[i].Severity = severity
			s.systemAlerts[i].Onboarding = onboarding
			s.systemAlerts[i].GuideStep = guideStep
			return
		}
	}
	s.systemAlerts = append(s.systemAlerts, SystemAlert{ID: id, Severity: severity, Message: message, Onboarding: onboarding, GuideStep: guideStep})
}

// SetSystemAlertFlowBalanceID records the suggestion id on an existing alert.
func (s *Server) SetSystemAlertFlowBalanceID(id, flowBalanceID string) {
	s.systemAlertsMu.Lock()
	defer s.systemAlertsMu.Unlock()
	for i, a := range s.systemAlerts {
		if a.ID == id {
			s.systemAlerts[i].FlowBalanceID = flowBalanceID
			return
		}
	}
}

// ClearSystemAlert removes an alert by ID.
func (s *Server) ClearSystemAlert(id string) {
	s.systemAlertsMu.Lock()
	defer s.systemAlertsMu.Unlock()
	for i, a := range s.systemAlerts {
		if a.ID == id {
			s.systemAlerts = append(s.systemAlerts[:i], s.systemAlerts[i+1:]...)
			return
		}
	}
}

// ClearSystemAlertsExcept removes alerts under prefix except the IDs present in
// keep. Level-triggered alert producers use this to expire banners they did not
// reassert in the current reconciliation pass.
func (s *Server) ClearSystemAlertsExcept(prefix string, keep map[string]struct{}) {
	s.systemAlertsMu.Lock()
	defer s.systemAlertsMu.Unlock()
	filtered := s.systemAlerts[:0]
	for _, a := range s.systemAlerts {
		if strings.HasPrefix(a.ID, prefix) {
			if _, ok := keep[a.ID]; !ok {
				continue
			}
		}
		filtered = append(filtered, a)
	}
	s.systemAlerts = filtered
}

// SetHubBanner sets the hub admin banner displayed on the spoke dashboard. It is
// called on every heartbeat that carries a banner, so it logs the first display
// only when the banner ID actually changes (a new banner became active), not on
// every re-delivery of the same one.
func (s *Server) SetHubBanner(id, message, color string) {
	s.hubBannerMu.Lock()
	isNew := s.hubBanner == nil || s.hubBanner.ID != id
	s.hubBanner = &HubBannerState{ID: id, Message: message, Color: color}
	s.hubBannerMu.Unlock()
	if isNew && s.logger != nil {
		s.logger.Info("hub banner displayed", "banner_id", id, "message", message, "color", color)
	}
}

// ClearHubBanner removes the hub admin banner.
func (s *Server) ClearHubBanner() {
	s.hubBannerMu.Lock()
	defer s.hubBannerMu.Unlock()
	s.hubBanner = nil
}

// workSourceExternalStats is one eval cycle's worksource.DisplaySource
// reading of the configured external work source (ADR-0020, "Dashboard
// terminology", #10174).
type workSourceExternalStats struct {
	DisplayName  string
	DroppedItems int64
}

// SetWorkSourceExternalStats records this eval cycle's display_name and
// dropped-item tally for the configured work_source.external adapter, read by
// workSourceSectionResponse for the Settings → Work Source badge and counter.
func (s *Server) SetWorkSourceExternalStats(displayName string, dropped int64) {
	if s == nil {
		return
	}
	s.workSourceExternalStatsMu.Lock()
	defer s.workSourceExternalStatsMu.Unlock()
	s.workSourceExternalStats = &workSourceExternalStats{DisplayName: displayName, DroppedItems: dropped}
}

// ClearWorkSourceExternalStats drops the last reading. Called whenever the
// configured primary work source is not an external adapter, so switching
// back to GitHub/Linear/Jira/etc. never leaves a stale external counter
// showing.
func (s *Server) ClearWorkSourceExternalStats() {
	if s == nil {
		return
	}
	s.workSourceExternalStatsMu.Lock()
	defer s.workSourceExternalStatsMu.Unlock()
	s.workSourceExternalStats = nil
}

// workSourceExternalStatsSnapshot reads the last recorded external work-source
// stats, if any.
func (s *Server) workSourceExternalStatsSnapshot() (displayName string, dropped int64, ok bool) {
	if s == nil {
		return "", 0, false
	}
	s.workSourceExternalStatsMu.RLock()
	defer s.workSourceExternalStatsMu.RUnlock()
	if s.workSourceExternalStats == nil {
		return "", 0, false
	}
	return s.workSourceExternalStats.DisplayName, s.workSourceExternalStats.DroppedItems, true
}

// handleBannerDismissed records that an authenticated user dismissed the hub
// banner. Dismissal remains a client-side action (the banner stays in the hub
// and re-appears for other viewers) — this endpoint only produces an audit line
// attributing the dismissal to a specific user, so an admin can tell who acted
// on a banner and when.
//
// Only authenticated users with write/owner permissions may dismiss: the
// roleEnforcement middleware already rejects a "read"-role viewer's POST with
// 403, and this handler additionally 403s any request it cannot attribute to a
// signed-in user (no session, no proxy-injected identity). The frontend keeps
// the banner visible on a non-2xx so a rejected dismissal does not hide it.
func (s *Server) handleBannerDismissed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		jsonError(w, "missing banner id", http.StatusBadRequest)
		return
	}
	// The dashboard's own notices are remembered per viewer; a hub banner is not.
	if body.ID == noticeHiveDescription {
		s.dismissNotice(w, r, body.ID)
		return
	}

	// Resolve the acting user: a direct-route spoke has a per-user session
	// cookie; a hub-proxied spoke gets identity injected as X-Hive-User /
	// X-Hive-Role by nginx. Either establishes an authenticated user. The role
	// is the LIVE allowlist role (session_live_role.go): a revoked session
	// must not keep dismissing banners under its stale identity.
	username, role := "", ""
	if sess := s.sessionFromRequest(r); sess != nil {
		if live, ok := s.liveSessionRole(sess); ok {
			username, role = sess.Username, live
		}
	} else if hubUser := r.Header.Get("X-Hive-User"); hubUser != "" {
		username, role = hubUser, r.Header.Get("X-Hive-Role")
	}
	if username == "" {
		jsonError(w, "you must be signed in to dismiss this banner", http.StatusForbidden)
		return
	}
	// Defense in depth: reject a read-only user even if the middleware let this
	// through (e.g. no X-Hive-Role header on a direct-route read session).
	if role == "read" {
		jsonError(w, "read-only users cannot dismiss banners", http.StatusForbidden)
		return
	}

	if s.logger != nil {
		s.logger.Info("hub banner dismissed", "banner_id", body.ID, "by", username, "role", role)
	}
	jsonResponse(w, map[string]bool{"ok": true})
}

// systemAlertDismissible reports whether an owner may acknowledge the alert:
// plan-stall banners, and the model-id rewrite notice, which reports a fix the
// hive has already applied and so has nothing left for the operator to do
// (#19747).
func systemAlertDismissible(id string) bool {
	return strings.HasPrefix(id, planning.ReplanAlertPrefix) || strings.HasPrefix(id, modelIDNormalizedAlertPrefix)
}

// handleSystemAlertDismiss lets an owner acknowledge a plan-stall/needs-human
// or model-id rewrite banner after they have reviewed it. The replan lane
// remains level-triggered: if the plan is still truly stalled on a later
// reconciliation pass, it can reassert the alert; if the source issue
// disappeared, the pass clears it.
func (s *Server) handleSystemAlertDismiss(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	var body struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ID == "" {
		jsonError(w, "missing alert id", http.StatusBadRequest)
		return
	}
	if !systemAlertDismissible(body.ID) {
		jsonError(w, "only plan-stall and model-id rewrite alerts are dismissible", http.StatusBadRequest)
		return
	}
	s.ClearSystemAlert(body.ID)
	if s.logger != nil {
		s.logger.Info("system alert dismissed", "alert_id", body.ID)
	}
	jsonResponse(w, map[string]bool{"ok": true})
}

// githubAppStateNotInstalledToken is the pkg/github AppAuthState wire token
// for "genuinely not installed" (AppStateNotInstalled.String()), kept as the
// string the setter receives so this package needs no classifier dependency.
const githubAppStateNotInstalledToken = "not-installed"

// githubAppNotInstalled reports the config-truth state that must fail
// github_auth in BOTH health surfaces regardless of which client object still
// exists: an App with no installation cannot mint, so any working client is
// riding a cached token that cannot be renewed. Waiting for the first failed
// mint kept the banner down and the hub green for up to an hour after an
// installation was cleared — exactly when the operator needed the opposite.
// githubAuthNotApplicableDetail is the github_auth detail for a hive whose
// every repository is on another forge (Forgejo, GitLab, Gitea).
const githubAuthNotApplicableDetail = "not applicable: no repository uses GitHub"

// allReposOffGitHub reports whether no repository of this hive is on GitHub,
// using the same predicate the boot path uses to skip GitHub credentials
// (config.AllReposOffGitHub). Such a hive has no GitHub auth on purpose, so a
// missing App or token must not fail github_auth and turn its hub row red.
func (s *Server) allReposOffGitHub() bool {
	return s != nil && s.deps != nil && s.deps.Config.AllReposOffGitHub()
}

func (s *Server) githubAppNotInstalled() bool {
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
	return s.githubAppRequired && s.githubAppState == githubAppStateNotInstalledToken
}

// Operator-side pkg/github AppAuthState wire tokens (AppAuthState.
// OperatorActionable()): credential failures only the hub operator can fix.
// Kept as literals for the same reason as githubAppStateNotInstalledToken.
const (
	githubAppStateKeyMissingToken    = "key-missing"
	githubAppStateKeyInvalidToken    = "key-invalid"
	githubAppStateNoAppAssignedToken = "no-app-assigned"
)

// githubAppCredsUndelivered is the config-truth rule for the OPERATOR-SIDE
// credential states, the exact sibling of githubAppNotInstalled: an App whose
// private key never arrived (or cannot sign for it) can never mint, so
// github_auth must fail in BOTH health surfaces even while a token-based
// GHClient still works. Before this, a hive stuck on key-missing showed
// github_auth ✓ ("token-based") for 8 days while its agents could not act as
// the App at all — the green check is what let kelly-headwaters sit degraded
// and unexamined (2026-08-12 → 2026-08-20). Returns the failure detail, or ""
// when no operator-side state is in force.
func (s *Server) githubAppCredsUndelivered() string {
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
	if !s.githubAppRequired {
		return ""
	}
	switch s.githubAppState {
	case githubAppStateKeyMissingToken, githubAppStateNoAppAssignedToken:
		return "GitHub App credentials not delivered by the hub — agents cannot act as the App (operator action; no action needed from the hive owner)"
	case githubAppStateKeyInvalidToken:
		return "GitHub App private key does not match the App it authenticates as — GitHub rejects its JWT (operator must push the correct key)"
	}
	return ""
}

func (s *Server) SetGitHubAppRequired(required bool) {
	s.githubAppMu.Lock()
	defer s.githubAppMu.Unlock()
	s.githubAppRequired = required
	if required && s.deps != nil && s.deps.Config != nil {
		s.githubAppInstallURL = s.deps.Config.GitHub.AppInstallURL()
	} else if required {
		// No config loaded (tests, early boot): fall back to the zero-value
		// GitHubConfig, which resolves to the public github.com install URL.
		// Derive it rather than hardcoding so the two paths can never drift.
		s.githubAppInstallURL = config.GitHubConfig{}.AppInstallURL()
	} else {
		s.githubAppInstallURL = ""
		s.githubAppPermIssue = ""
		s.githubAppState = ""
	}
}

// SetGitHubAppState records the classified reason App auth is failing, as a
// github.AppAuthState wire token. The banner and the hub both branch on this
// to decide whether the failure is the user's to fix or the operator's, so it
// must be set alongside every SetGitHubAppPermIssue call. Pass "" to clear.
func (s *Server) SetGitHubAppState(state string) {
	s.githubAppMu.Lock()
	defer s.githubAppMu.Unlock()
	s.githubAppState = state
}

// GetGitHubAppState returns the classified App auth state ("" when unknown).
func (s *Server) GetGitHubAppState() string {
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
	return s.githubAppState
}

// SetGitHubAppPermIssue records that the app IS installed but lacks a specific
// write permission. The banner shows an "Insufficient Permissions" message
// instead of "Not Installed". Pass "" to clear.
func (s *Server) SetGitHubAppPermIssue(issue string) {
	s.githubAppMu.Lock()
	defer s.githubAppMu.Unlock()
	s.githubAppPermIssue = issue
}

func (s *Server) GetGitHubAppPermIssue() string {
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
	return s.githubAppPermIssue
}

func (s *Server) IsGitHubAppRequired() bool {
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
	return s.githubAppRequired
}

func (s *Server) SetPendingGitHubAppInstall() {
	s.githubAppMu.Lock()
	defer s.githubAppMu.Unlock()
	s.pendingGitHubAppInstall = true
	s.pendingGitHubAppInstallAt = time.Now()
}

func (s *Server) IsPendingGitHubAppInstall() bool {
	s.githubAppMu.RLock()
	defer s.githubAppMu.RUnlock()
	if !s.pendingGitHubAppInstall {
		return false
	}
	const pendingInstallExpiry = 10 * time.Minute
	return time.Since(s.pendingGitHubAppInstallAt) <= pendingInstallExpiry
}

func (s *Server) ClearPendingGitHubAppInstall() {
	s.githubAppMu.Lock()
	defer s.githubAppMu.Unlock()
	s.pendingGitHubAppInstall = false
}

// UpdateGitHubClient swaps the GitHub client and app auth references stored in
// the dashboard dependencies. Called after the config API reinitializes app auth.
func (s *Server) UpdateGitHubClient(client *github.Client, auth *github.AppAuth) {
	if s.deps != nil {
		s.deps.GHClient = client
		s.deps.GHAppAuth = auth
	}
	// The in-pod adjudicator's recommendation relay is a hook on the client,
	// not a dashboard field: the review-request watcher that calls it runs on
	// this same client, so a client adopted after a rebuild starts without
	// the relay and every recommendation would be denied fail-closed (#9614).
	// adoptGitHubClient calls this before it re-arms the request relays, so
	// the relay is in place before the new watcher generation reads it. The
	// scheduler seams the same wiring sets are idempotent re-installs of the
	// same bound methods.
	s.registerInPodAdjudicator()
}

// UpdateGitHubAppAuth swaps only the App credential the installation-discovery
// loop polls with, leaving the client untouched. Used when a hub delivery names
// a new App (or forge) whose installation is not known yet, so discovery asks
// the right forge instead of the one the pod booted against.
func (s *Server) UpdateGitHubAppAuth(auth *github.AppAuth) {
	if s.deps != nil {
		s.deps.GHAppAuth = auth
	}
}

// SetGoodFirstIssueStats installs the provider of good-first-issue curation
// counters; nil removes it.
func (s *Server) SetGoodFirstIssueStats(fn func() any) {
	if fn == nil {
		s.goodFirstIssueStats.Store(nil)
		return
	}
	s.goodFirstIssueStats.Store(&fn)
}

func (s *Server) SetGitHubAppRecheckFn(fn func() bool) {
	s.githubAppRecheckFn = fn
}

// RecheckGitHubApp runs the configured GitHub App verification (read + write,
// the same check the manual "Re-check" button performs) and, on success, clears
// the "App not installed" banner and its related pending/permission state.
// Returns true when the app is installed and write-verified. It is safe to call
// from a background loop as well as the HTTP handler; returns false (a no-op) if
// no recheck function has been wired up. This is the single place the banner is
// cleared on a successful recheck, so the periodic self-heal loop and the manual
// button stay in lockstep.
func (s *Server) RecheckGitHubApp() bool {
	if s.githubAppRecheckFn == nil {
		return false
	}
	ok := s.githubAppRecheckFn()
	if ok {
		s.SetGitHubAppRequired(false)
		s.SetGitHubAppPermIssue("")
		s.ClearPendingGitHubAppInstall()
	}
	return ok
}

func (s *Server) handleGitHubAppRecheck(w http.ResponseWriter, r *http.Request) {
	if s.githubAppRecheckFn == nil {
		http.Error(w, "recheck not configured", http.StatusNotImplemented)
		return
	}
	ctx := r.Context()
	if s.deps != nil && s.deps.Ctx != nil {
		ctx = s.deps.Ctx
	}
	_, _ = s.AutoDiscoverGitHubInstallationID(ctx, true)
	ok := s.RecheckGitHubApp()
	w.Header().Set("Content-Type", "application/json")
	if ok {
		_, _ = w.Write([]byte(`{"status":"installed"}`))
	} else {
		s.githubAppMu.RLock()
		permIssue := s.githubAppPermIssue
		s.githubAppMu.RUnlock()
		if permIssue != "" {
			detail, _ := json.Marshal(permIssue)
			_, _ = w.Write([]byte(`{"status":"insufficient_permissions","detail":` + string(detail) + `}`))
		} else {
			_, _ = w.Write([]byte(`{"status":"not_installed"}`))
		}
	}
}

// RefreshAgentSnapshot patches the agent block of the cached status snapshot
// that /api/status (and the SSE replay frame a reconnecting tab receives)
// serves, using the fast-tick agent-only payload.
//
// Without this, agent liveness on those two surfaces is only as fresh as the
// last completed eval cycle, which enumerates every configured repo against
// the GitHub API and can therefore run far past its nominal interval under
// rate-limit backoff. A whole fleet that started seconds ago then reads
// state=stopped — red "crashed" dots — for 10-15+ minutes (#7526). Agent state
// is in-memory manager state that needs no GitHub call, so it is refreshed on
// the 10s tick independently of the enumeration.
//
// Copy-on-write: handleStatus marshals the *StatusPayload it loaded outside
// statusMu, so the cached payload must never be mutated in place.
func (s *Server) RefreshAgentSnapshot(payload *AgentStatusPayload) {
	if payload == nil {
		return
	}
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.status == nil {
		return
	}
	patched := *s.status
	patched.Agents = payload.Agents
	patched.HiddenAgents = payload.HiddenAgents
	patched.ConfiguredAgents = payload.ConfiguredAgents
	s.status = &patched
}

// buildFrontendInception always reports an inactive inception: the inception
// engine was retired in favour of Inception (spek) sessions
// (hivecommons/hive#18419). The field stays in the status payload so status
// readers that still diff it (the chat spine) see a stable shape.
func (s *Server) buildFrontendInception() *FrontendInception {
	return &FrontendInception{Active: false}
}

// agentRunnersSignature identifies the doctor and Clanker-run agent set in an
// agent-status payload, so a change in it can be told apart from a redundant
// liveness frame.
func agentRunnersSignature(p *AgentStatusPayload) string {
	if p == nil {
		return ""
	}
	return fmt.Sprintf("%v|%v|%v|%v|%v", p.Doctors, p.ClankerAgents, p.UnregisteredClankerRoles, roleCadenceSignature(p.ClankerRoleCadences), p.ClankerTaskAgents)
}

// agentStatusSkippedAfterFull reports whether the fast agent-status frame is
// redundant because a full status frame just went out. The sidebar now also
// reads both lists from the full status payload (see statusForDashboard), so a
// skip here can no longer empty the section; a frame that still lists any of
// them, or whose set changed since the last frame sent (a doctor that
// disconnected), is never skipped, so the fast path keeps its liveness role.
func agentStatusSkippedAfterFull(recentFull bool, p *AgentStatusPayload, runnersChanged bool) bool {
	if !recentFull {
		return false
	}
	if p != nil && (len(p.Doctors) > 0 || len(p.ClankerAgents) > 0 || len(p.ClankerTaskAgents) > 0) {
		return false
	}
	return !runnersChanged
}

// BroadcastAgentStatus sends a lightweight agent-only SSE event on a fast
// cadence. Skipped if a full status was broadcast within the last 5 seconds
// to avoid redundant renders on the frontend, except when it carries doctors
// or Clanker-run agents (see agentStatusSkippedAfterFull).
func (s *Server) BroadcastAgentStatus(payload *AgentStatusPayload) {
	// The fast agent-only payload is built without the hub, so stamp the
	// server's runner record here before it is cached or sent: an agent a
	// live admitted Clanker is running reads as clanker, everything else as
	// in-hive (see ClankerAgentRoles).
	if payload != nil {
		now := time.Now()
		payload.ClankerAgents, payload.ClankerTaskAgents = s.clankerRosterBoth(now)
		payload.UnregisteredClankerRoles = s.unregisteredClankerRoles(now)
		payload.ClankerRoleCadences = s.clankerRoleCadences(payload.ClankerAgents, now)
		payload.Doctors = s.contributeHub.ClankerDoctors(now)
	}
	// Refresh the cached snapshot FIRST, ahead of the skip below: even when the
	// SSE frame is redundant, /api/status and the SSE replay frame must not be
	// left serving eval-cycle-old liveness (#7526).
	s.RefreshAgentSnapshot(payload)
	s.sendAgentStatus(payload)
}

// sendAgentStatus sends payload, already stamped and in the cached snapshot,
// as an SSE frame unless a full frame just went out.
func (s *Server) sendAgentStatus(payload *AgentStatusPayload) {
	sig := agentRunnersSignature(payload)
	s.statusMu.Lock()
	recentFull := time.Since(s.lastFullBroadcast) < agentSkipAfterFullBroadcastS
	skip := agentStatusSkippedAfterFull(recentFull, payload, s.lastAgentRunnersSig != sig)
	if !skip {
		s.lastAgentRunnersSig = sig
	}
	s.statusMu.Unlock()
	if skip {
		return
	}

	data, err := json.Marshal(payload)
	if err != nil {
		s.logger.Warn("failed to marshal agent status for SSE", "error", err)
		return
	}

	s.broadcastFrame(fmt.Sprintf("event: agent-status\ndata: %s\n\n", data))
}

// BroadcastAgentStatusNow sends an activity-driven agent-status SSE event
// immediately, bypassing the 5-second full-broadcast skip but debouncing
// sub-second bursts to avoid flicker (hivecommons/hive#22386).
func (s *Server) BroadcastAgentStatusNow(payload *AgentStatusPayload) {
	if payload == nil {
		return
	}
	// Same server-derived Clanker runs and doctor list as BroadcastAgentStatus.
	now := time.Now()
	payload.ClankerAgents, payload.ClankerTaskAgents = s.clankerRosterBoth(now)
	payload.UnregisteredClankerRoles = s.unregisteredClankerRoles(now)
	payload.ClankerRoleCadences = s.clankerRoleCadences(payload.ClankerAgents, now)
	payload.Doctors = s.contributeHub.ClankerDoctors(now)
	// Refresh the cached snapshot immediately so /api/status stays fresh.
	s.RefreshAgentSnapshot(payload)
	s.sendAgentStatusNow(payload)
}

// sendAgentStatusNow sends payload, already stamped and in the cached
// snapshot, as a debounced SSE frame.
func (s *Server) sendAgentStatusNow(payload *AgentStatusPayload) {
	// Debounce: if a timer is already pending, reset it to fire 200ms from now.
	// This coalesces rapid activity (e.g., a burst of comments/labels) into one
	// broadcast, preventing the sidebar from flickering.
	const debounceMs = 200
	s.statusMu.Lock()
	if s.agentActivityDebounce != nil {
		s.agentActivityDebounce.Stop()
	}
	s.agentActivityDebounce = time.AfterFunc(debounceMs*time.Millisecond, func() {
		data, err := json.Marshal(payload)
		if err != nil {
			s.logger.Warn("failed to marshal agent status for SSE", "error", err)
			return
		}
		s.broadcastFrame(fmt.Sprintf("event: agent-status\ndata: %s\n\n", data))
	})
	s.statusMu.Unlock()
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.statusMu.RLock()
	ready := s.ready
	s.statusMu.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	if !ready {
		w.WriteHeader(http.StatusServiceUnavailable)
		jsonResponse(w, map[string]string{"status": "starting"})
		return
	}
	body := map[string]any{"status": "ok", "runtime": runtimeobs.Take(), "sweeps": s.sweepCadences(time.Now())}
	s.addGitHubWriteHealth(body)
	if s.deps != nil && s.deps.CruxRuntimeHealth != nil {
		rt := s.deps.CruxRuntimeHealth()
		body["crux_runtime"] = rt
		if !rt.Reachable {
			body["status"] = "degraded"
		}
	}
	// A lock file held elsewhere past its wait, or replaced as stale, is named
	// here (#26101) instead of showing only as a growing goroutine count.
	if st, detail, entries, ok := publicFileLockHealth(time.Now()); ok {
		body[healthCheckFileLocks] = map[string]any{"status": st, "detail": detail, "locks": entries}
		body["status"] = "degraded"
	}
	jsonResponse(w, body)
}

const (
	// heartbeatSendInterval mirrors the fixed 2-minute cadence StartHeartbeat
	// is launched with in cmd/hive/main.go (see the comment there — it's
	// deliberately independent of the governor eval interval so every hive,
	// regardless of ACMM level, beats comfortably under the hub's 5-minute
	// staleness window). Duplicated as a constant here rather than plumbed
	// through from main.go because the value is a cross-package contract
	// (hub-side staleness marking, spoke-side send cadence, and now this
	// liveness threshold all need to agree on it) and hub.heartbeatSendInterval
	// isn't exported. If that interval ever changes, update both.
	heartbeatSendInterval = 2 * time.Minute

	// livezHeartbeatStallMax is how old the last heartbeat *attempt* may be
	// before /api/livez reports unhealthy. Set to 3x the send interval (6
	// minutes): long enough to absorb a couple of missed ticks under CPU
	// starvation or a slow hub round trip without flapping the pod, but tight
	// enough that a genuinely wedged loop is caught within a single
	// human-observable "gray dot" investigation window.
	//
	// Deliberately measured against attempts, not successes: a hub that is
	// down or unreachable leaves successes arbitrarily stale while the loop
	// keeps beating happily, and restarting the pod cannot fix a network
	// partition. See handleLivez.
	livezHeartbeatStallMax = 3 * heartbeatSendInterval

	// livezStartupGrace bounds how long a freshly started process is treated
	// as healthy before the heartbeat loop has made its first attempt. Covers
	// waitForReady's own up-to-3-minute wait for the dashboard to come up
	// plus one heartbeat send attempt. Without this, a pod would fail
	// liveness during normal startup, before the heartbeat loop ever got a
	// chance to run.
	livezStartupGrace = 4 * time.Minute
)

// handleLivez is the liveness-only counterpart to /api/health. It includes
// everything /api/health checks (the HTTP server itself is responsive) PLUS,
// for hub-connected hives, a check that the heartbeat goroutine is actually
// still running its loop. The heartbeat goroutine can silently die (panic
// recovered upstream, deadlock, stuck HTTP call) while this HTTP server keeps
// serving fine — that's the bug this endpoint exists to catch: /api/health
// stays green in that case and kubelet has no reason to ever restart the pod,
// so the hub keeps showing the hive as offline (gray dot) indefinitely even
// though the pod is 1/1 Running.
//
// Crucially, "still running its loop" is measured by heartbeat *attempts*,
// not *successes*. Those are very different conditions:
//
//   - Attempts stalled  => the goroutine is wedged. A restart revives it, so
//     failing liveness is the correct and only remedy.
//   - Successes stalled but attempts advancing => the hub is unreachable or
//     rejecting. The process is perfectly healthy; restarting it cannot fix
//     a network partition, and killing the pod every failureThreshold window
//     just produces a crash-loop that outlives the outage. Routine on
//     firewalled clusters that reach the hub only intermittently.
//
// Gating liveness on success staleness (as this endpoint originally did) made
// every hub outage or firewall hiccup look like a dead process and got
// healthy pods killed in a loop. Heartbeat *freshness* is a connectivity
// signal, so it is reported via /api/health/deep and the hub's own
// staleness marking (which already greys the dot) rather than via liveness.
//
// Only the livenessProbe should point here. Readiness stays on /api/health:
// a transient hub outage would otherwise pull a perfectly-serving pod out of
// the Service's endpoints for no benefit.
func (s *Server) handleLivez(w http.ResponseWriter, r *http.Request) {
	s.statusMu.RLock()
	ready := s.ready
	s.statusMu.RUnlock()

	w.Header().Set("Content-Type", "application/json")

	if !ready {
		w.WriteHeader(http.StatusServiceUnavailable)
		jsonResponse(w, map[string]string{"status": "starting"})
		return
	}

	// Hives with no hub configured never run a heartbeat loop at all, so
	// there is nothing to stall — never gate their liveness on this.
	if spoke.HeartbeatEnabled() {
		lastAttempt, hasAttemptedOnce := spoke.LastHeartbeatAttempt()
		switch {
		case !hasAttemptedOnce:
			// The loop has not reached its first send yet. Healthy during the
			// startup grace (waitForReady legitimately holds it off for
			// minutes); past that, the goroutine never got going.
			if age := time.Since(s.startedAt); age > livezStartupGrace {
				w.WriteHeader(http.StatusServiceUnavailable)
				jsonResponse(w, map[string]string{
					"status": "unhealthy",
					"detail": "heartbeat loop never started sending",
				})
				return
			}
		case time.Since(lastAttempt) > livezHeartbeatStallMax:
			// Attempts have stopped advancing entirely — the loop is wedged,
			// not merely unable to reach the hub. A restart is the remedy.
			w.WriteHeader(http.StatusServiceUnavailable)
			jsonResponse(w, map[string]string{
				"status":                    "unhealthy",
				"detail":                    "heartbeat loop stalled",
				"last_heartbeat_attempt_at": lastAttempt.UTC().Format(time.RFC3339),
			})
			return
		}
	}

	jsonResponse(w, map[string]string{"status": "ok"})
}

func (s *Server) handleHealthDeep(w http.ResponseWriter, r *http.Request) {
	checks := map[string]any{}
	overall := "ok"
	failCount := 0

	// 1. Basic readiness
	s.statusMu.RLock()
	ready := s.status != nil && s.ready
	s.statusMu.RUnlock()
	if ready {
		checks["ready"] = map[string]any{"status": "pass"}
	} else {
		checks["ready"] = map[string]any{"status": "fail", "detail": "status not yet available"}
		overall = "degraded"
		failCount++
	}

	// 2. GitHub auth — config truth first (see githubAppNotInstalled and
	// githubAppCredsUndelivered).
	if s.githubAppNotInstalled() {
		checks["github_auth"] = map[string]any{"status": "fail", "detail": "GitHub App not installed — no installation for this org", "onboarding": true, "guideStep": GuideStepGitHubApp}
		overall = "degraded"
		failCount++
	} else if detail := s.githubAppCredsUndelivered(); detail != "" {
		checks["github_auth"] = map[string]any{"status": "fail", "detail": detail, "onboarding": true, "guideStep": GuideStepGitHubApp}
		overall = "degraded"
		failCount++
	} else if s.deps != nil && s.deps.GHAppAuth != nil {
		if _, err := s.deps.GHAppAuth.Token(s.deps.Ctx); err == nil {
			checks["github_auth"] = map[string]any{"status": "pass"}
		} else {
			checks["github_auth"] = map[string]any{"status": "fail", "detail": err.Error()}
			overall = "degraded"
			failCount++
		}
	} else if s.deps != nil && s.deps.GHClient != nil {
		// Stays "pass": a too-narrow PAT authenticates fine, so the auth is not
		// what is broken — a capability is. Reporting it as a fail would send
		// an operator to re-issue working credentials. The detail carries the
		// specific missing scope so the diagnosis is not left to a runtime 403.
		detail := "token-based"
		if s.deps.GHTokenScopes.Status == github.ScopeStatusMissing {
			detail = "token-based — " + s.deps.GHTokenScopes.Detail
		}
		checks["github_auth"] = map[string]any{"status": "pass", "detail": detail}
	} else if s.allReposOffGitHub() {
		checks["github_auth"] = map[string]any{"status": "pass", "detail": githubAuthNotApplicableDetail}
	} else {
		checks["github_auth"] = map[string]any{"status": "fail", "detail": "no GitHub auth configured"}
		overall = "degraded"
		failCount++
	}

	// Required-check drift (hivecommons/pluk): branch protection names a
	// context no workflow publishes. This endpoint is PUBLIC (isPublicPath
	// exempts every /api/health path from DASHBOARD_AUTH_TOKEN), so it
	// carries only the aggregate counts: the per-repo findings name managed
	// repositories, their required contexts and workflow job names — and on
	// unknown rows the raw read error — which is not for an unauthenticated
	// caller. The authenticated status payload's health summary carries one
	// row per affected repo with the exact pair and recommendation.
	if drifted, unknown := checkdrift.Counts(); drifted > 0 || unknown > 0 {
		detail := fmt.Sprintf("managed repos requiring a check context no workflow publishes: %d", drifted)
		if unknown > 0 {
			detail += fmt.Sprintf("; repos with unreadable branch protection: %d", unknown)
		}
		status := "warn"
		if drifted == 0 {
			status = "unknown"
		}
		checks["required_check_drift"] = map[string]any{"status": status, "detail": detail}
	}

	etagInfo := github.ETagCacheInfoSnapshot()
	if w := github.ETagCacheCapWarning(etagInfo, s.etagEvictions.baseline(etagInfo.Evictions, time.Now())); w != "" {
		checks["etag_cache"] = map[string]any{"status": "warn", "detail": w}
	}

	// 3. Agents
	if s.deps != nil && s.deps.AgentMgr != nil {
		agentChecks := map[string]any{}
		for name, proc := range s.deps.AgentMgr.AllStatuses() {
			ac := map[string]any{
				"state": string(proc.State),
			}
			if proc.Paused {
				ac["paused"] = true
				ac["status"] = "skip"
			} else if proc.State == crux.StateRunning {
				ac["status"] = "pass"
				if proc.LastKick != nil {
					ac["last_kick"] = proc.LastKick.Format(time.RFC3339)
					ac["last_kick_age"] = time.Since(*proc.LastKick).Round(time.Second).String()
				}
				if proc.LastKickMessage != "" {
					ac["last_prompt_len"] = len(proc.LastKickMessage)
					hasRawVars := false
					for _, v := range []string{"${ISSUE_LIST}", "${PR_LIST}", "${HIVE_REPO}", "${KNOWLEDGE}"} {
						if strings.Contains(proc.LastKickMessage, v) {
							hasRawVars = true
							break
						}
					}
					if hasRawVars {
						ac["status"] = "warn"
						ac["detail"] = "unsubstituted template variables in last kick"
					}
				} else {
					ac["status"] = "warn"
					ac["detail"] = "no kick message recorded"
				}
				if proc.KickRefused {
					ac["status"] = "warn"
					ac["detail"] = "refused kick: " + proc.KickRefusalReason
					ac["docs_url"] = kickRefusalDocsURL(classifyKickRefusalFlag(proc.KickRefusalReason))
				}
				if detail := agentDeliveryFailure(proc, s.deps.Config); detail != "" {
					ac["status"] = "fail"
					ac["detail"] = detail
					failCount++
					if overall == "ok" {
						overall = "degraded"
					}
				}
			} else if agentDisabledInConfig(s.deps.Config, name, proc) {
				// Switched off in config, so nothing ever starts it and it has
				// no session — the same DELIBERATE non-running state the paused
				// branch above already scores as "skip". Scoring it "fail"
				// meant every hive that turns an agent off reports a permanent
				// health failure it can never clear, and (via healthSummaryFor)
				// raises a standing hub alert for an agent nobody wants running.
				ac["disabled"] = true
				ac["status"] = "skip"
				ac["detail"] = "disabled in config — not started"
			} else {
				ac["status"] = "fail"
				failCount++
			}
			agentChecks[name] = ac
		}
		checks["agents"] = agentChecks
	}

	// 4. Governor
	if s.deps != nil && s.deps.Governor != nil {
		state := s.deps.Governor.GetState()
		govCheck := map[string]any{
			"status": "pass",
			"mode":   string(state.Mode),
			"issues": state.QueueIssues,
			"prs":    state.QueuePRs,
			"hold":   state.QueueHold,
		}
		checks["governor"] = govCheck
	}

	// 5. Contribute
	if s.contributeHub != nil {
		active := s.contributeHub.ActiveCount()
		checks["contribute"] = map[string]any{
			"status":              "pass",
			"active_contributors": active,
		}
	}

	// 6. Config
	if s.deps != nil && s.deps.Config != nil {
		cfg := s.deps.Config
		checks["config"] = map[string]any{
			"status":  "pass",
			"org":     cfg.Project.Org,
			"repos":   len(cfg.Project.Repos),
			"hive_id": cfg.HiveID,
		}
		if cfg.ACMMLevel != nil {
			checks["config"].(map[string]any)["acmm_level"] = *cfg.ACMMLevel
		}
	}

	// 7. Token consumption (progress signal)
	if s.deps != nil && s.deps.Tokens != nil {
		summary := s.deps.Tokens.Summary()
		if summary != nil {
			tokenCheck := map[string]any{
				"status":       "pass",
				"total_tokens": summary.TotalTokens,
				"sessions":     summary.TotalMessages,
				"by_agent":     summary.ByAgent,
			}
			if summary.TotalTokens == 0 {
				tokenCheck["status"] = "warn"
				tokenCheck["detail"] = "zero tokens consumed — agents may not be working"
			}
			checks["tokens"] = tokenCheck
		}
	}

	// 8. MTTR (progress signal)
	if s.deps != nil && s.deps.MetricsCollector != nil {
		mttr := s.deps.MetricsCollector.GetMTTR()
		if mttr != nil && mttr.Count > 0 {
			checks["mttr"] = map[string]any{
				"status":         "pass",
				"median_minutes": mttr.MedianMinutes,
				"avg_minutes":    mttr.AvgMinutes,
				"count":          mttr.Count,
			}
		}
	}

	// 9. Agent output freshness (stall detection)
	if s.deps != nil && s.deps.AgentMgr != nil {
		const staleOutputThreshold = 30 * time.Minute
		stalled := []string{}
		for name, proc := range s.deps.AgentMgr.AllStatuses() {
			if proc.State != crux.StateRunning || proc.Paused {
				continue
			}
			if proc.OutputBuffer != nil && proc.OutputBuffer.Count() == 0 && proc.LastKick != nil {
				if time.Since(*proc.LastKick) > staleOutputThreshold {
					stalled = append(stalled, name)
				}
			}
		}
		if len(stalled) > 0 {
			checks["stall_detection"] = map[string]any{
				"status": "warn",
				"detail": "agents kicked but no output for 30+ min",
				"agents": stalled,
			}
			if overall == "ok" {
				overall = "degraded"
			}
		} else {
			checks["stall_detection"] = map[string]any{"status": "pass"}
		}
	}

	// 10. Hub heartbeat (connectivity signal).
	//
	// Deliberately reported here rather than via /api/livez: a stale
	// heartbeat means the hub is unreachable or rejecting, which a pod
	// restart cannot fix. It surfaces as "warn" so operators (and the hub
	// dashboard's gray dot) still see the connectivity problem without the
	// kubelet killing an otherwise-healthy pod. See handleLivez.
	if spoke.HeartbeatEnabled() {
		hbCheck := map[string]any{"status": "pass"}
		if lastSuccess, ok := spoke.LastHeartbeatSuccess(); ok {
			hbCheck["last_success"] = lastSuccess.UTC().Format(time.RFC3339)
			hbCheck["last_success_age"] = time.Since(lastSuccess).Round(time.Second).String()
			if time.Since(lastSuccess) > livezHeartbeatStallMax {
				hbCheck["status"] = "warn"
				hbCheck["detail"] = "hub has not accepted a heartbeat recently — check hub reachability"
			}
		} else {
			hbCheck["status"] = "warn"
			hbCheck["detail"] = "no heartbeat accepted by the hub since startup"
		}
		if lastAttempt, ok := spoke.LastHeartbeatAttempt(); ok {
			hbCheck["last_attempt"] = lastAttempt.UTC().Format(time.RFC3339)
			hbCheck["last_attempt_age"] = time.Since(lastAttempt).Round(time.Second).String()
		}
		// Report-only mirror to a second hub (#18148): visibility only. A
		// failing mirror never degrades this check, because the mirror has no
		// role in liveness or in managing the hive; the owner reads it here to
		// confirm the mirror is receiving beats (host only, never the key).
		if mirror, ok := spoke.MirrorHubStatusSnapshot(); ok {
			hbCheck["mirror"] = mirror
		}
		if hbCheck["status"] == "warn" && overall == "ok" {
			overall = "degraded"
		}
		checks["hub_heartbeat"] = hbCheck
	}

	// 11. Data volume headroom (#9869). Omitted when /data cannot be read:
	// an absent mount is not a full one.
	if usage, ok := currentDataDiskUsage(); ok {
		st, detail := dataDiskHealth(usage)
		diskCheck := map[string]any{
			"status":      st,
			"detail":      detail,
			"path":        usage.Path,
			"used_pct":    roundTo(usage.Pct(), 1),
			"used_bytes":  usage.UsedBytes,
			"total_bytes": usage.TotalBytes,
		}
		switch st {
		case "fail":
			failCount++
			if overall == "ok" {
				overall = "degraded"
			}
		case "warn":
			if overall == "ok" {
				overall = "degraded"
			}
		}
		checks[healthCheckDataDisk] = diskCheck
	}

	// State lock files held elsewhere or replaced as stale (#26101).
	if st, detail, entries, ok := publicFileLockHealth(time.Now()); ok {
		checks[healthCheckFileLocks] = map[string]any{"status": st, "detail": detail, "locks": entries}
		if st == "fail" {
			failCount++
		}
		if overall == "ok" {
			overall = "degraded"
		}
	}

	// Per-agent UID isolation (#11713). Omitted unless the deployment was
	// expected to isolate agents (see uidIsolationExpected).
	if st, detail, ok := s.uidIsolationCheck(); ok {
		checks[healthCheckUIDIsolation] = map[string]any{"status": st, "detail": detail}
		if st == "fail" {
			failCount++
			if overall == "ok" {
				overall = "degraded"
			}
		}
	}

	// Reviewer App identity fell back to the author App (#20153). Warn only.
	if st, detail, ok := reviewerIdentityCheck(); ok {
		checks[healthCheckReviewerIdentity] = map[string]any{"status": st, "detail": detail}
		if overall == "ok" {
			overall = "degraded"
		}
	}

	// Slot-placeholder project.org with a bare repo (#11846).
	if st, detail, ok := s.projectOrgCheck(); ok {
		checks[healthCheckProjectOrg] = map[string]any{"status": st, "detail": detail}
		failCount++
		if overall == "ok" {
			overall = "degraded"
		}
	}

	// Webhook receiver: why the spoke is polling (no secret, deliveries
	// failing, none arriving). A warning never changes the overall verdict:
	// the hive still works on the polling cadence.
	{
		st, detail, snap := s.webhookHealthCheck()
		wh := map[string]any{"status": st, "detail": detail, "mode": string(snap.Mode), "rejected_1h": snap.Rejected1h, "verification": snap.Verification}
		if snap.ReasonCode != "" {
			wh["mode_reason_code"] = snap.ReasonCode
		}
		checks[healthCheckWebhooks] = wh
	}

	// Chat and notification delivery (#26056): a dead bot token or a run of
	// dropped sends degrades the verdict instead of hiding in deduped logs.
	if st, detail, ok := notificationDeliveryCheck(); ok {
		checks[healthCheckNotificationDelivery] = map[string]any{"status": st, "detail": detail}
		switch st {
		case "fail":
			failCount++
			if overall == "ok" {
				overall = "degraded"
			}
		case "warn":
			if overall == "ok" {
				overall = "degraded"
			}
		}
	}

	// 12. Queue trend (is work being processed?)
	s.statusMu.RLock()
	if s.status != nil {
		totalActionable := 0
		for _, repo := range s.status.Repos {
			totalActionable += len(repo.ActionableIssues)
		}
		checks["queue"] = map[string]any{
			"status":     "pass",
			"actionable": totalActionable,
		}
	}
	s.statusMu.RUnlock()

	if failCount > 2 {
		overall = "critical"
	}

	w.Header().Set("Content-Type", "application/json")
	if overall != "ok" {
		w.WriteHeader(http.StatusOK)
	}
	jsonResponse(w, map[string]any{
		"status": overall,
		"checks": checks,
		"fails":  failCount,
	})
}

func (s *Server) MarkReady() {
	s.statusMu.Lock()
	s.ready = true
	s.readyAt = time.Now()
	s.statusMu.Unlock()
	s.logger.Info("dashboard marked ready")
}

// healthBootGrace bounds how long after process start the agents health check
// suppresses the *boot-transient* degraded conditions — agents still launching
// (0 running), a running agent sitting at a login prompt, or a non-running
// agent whose CLI has not re-authenticated yet. On a fresh start or a pod roll
// these are all expected: the supervisor relaunches each agent's tmux pane, the
// Copilot/Claude CLIs re-run their device-login handshake, and the MITM
// proxy/CA settles — none of which has completed in the first few minutes.
//
// Measured from s.startedAt (process construction), mirroring livezStartupGrace
// so both startup windows share one clock. Set to 5 minutes: an operator (Mike
// Spreitzer) saw the console hive flip to "Degraded — 4 agents need login"
// seconds after a legitimate pod roll and self-recover within ~5 minutes, so
// the window must cover the observed agent-relaunch + CLI-reauth settling time.
// It is deliberately longer than the original readyAt-based 90s grace, which
// was too short to outlast Copilot re-auth. Genuinely-persistent failures (a stale
// hub heartbeat, a 30-min output stall, a real repo/workflow failure) are NOT
// gated by this — they live outside the agents-coming-up path and keep
// degrading throughout, so a real problem is never masked by boot grace.
const healthBootGrace = 5 * time.Minute

// inHealthGrace reports whether the process is still inside the post-boot
// settling window, and how long it has been up. The age is surfaced in the
// agents check detail so an operator inspecting the health JSON sees WHY a
// not-yet-degraded hive is being graced, and can tell it apart from a healthy
// one. Once healthBootGrace elapses, a persisting need-login/down condition
// flips to the real "degraded" verdict.
func (s *Server) inHealthGrace() (bool, time.Duration) {
	age := time.Since(s.startedAt)
	return !s.startedAt.IsZero() && age < healthBootGrace, age
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	s.RecordStdioFromRequest(r)
	// The Overview card's dispatch cache may read a file: refresh it before
	// the lock.
	s.cardFixDispatch(time.Now().UTC())
	now := time.Now().UTC()
	clankerRows := s.clankerStatusRows(now)
	// Build the snapshot under statusMu: hold moves mutate the published
	// status (including repo.Ownership) under the write lock.
	s.statusMu.RLock()
	if s.status == nil {
		s.statusMu.RUnlock()
		statusJSONResponse(w, r, s.initializingStatus())
		return
	}
	status := s.status
	snapshot := s.statusForDashboard(status, now, clankerRows)
	s.statusMu.RUnlock()
	payload := statusWithWebhooks{
		statusWithWriteback:          snapshot,
		Governor:                     frontendGovernorWithHold{FrontendGovernor: snapshot.Governor, ProducerHold: s.producerHoldStatusFor(r)},
		Webhooks:                     s.webhookHealthSnapshot(),
		CIFailureSignals:             github.CIFailureSignals().Snapshot(),
		MatrixEnabled:                s.currentMatrixConfig().Active(),
		ReviewQuestionsAutodecided1h: s.reviewQuestionsAutodecided1h(now),
	}
	if s.deps != nil && s.deps.EvalLoop != nil {
		loop := s.deps.EvalLoop()
		payload.EvalLoopStatus = &loop
	}
	payload.UpgradeProgress = s.upgradeProgress(status, now)
	payload.Hotspots = s.HotspotStatusBlock()
	payload.MergeTrains = s.MergeTrainStatusBlock()
	// Child beads land straight in the architect's store (the daemon ingests
	// the plan file the architect writes), which does not rebuild this snapshot. /api/plan/{id} reads the store
	// live, so serving the snapshot's planning block made the two surfaces
	// disagree until the next eval tick (#24293). Recompute from the stores.
	payload.Planning = s.livePlanning(payload.Planning)
	payload.Benchmarks = s.BenchmarksStatusBlock()
	payload.Config = s.configHealthStatus()
	payload.DataJanitor = s.dataJanitorStatus()
	payload.Consolidator = s.consolidatorStatus()
	if s.deps != nil {
		payload.WorkflowApprovals = s.deps.GHClient.WorkflowApprovalsStatus()
		if cs := s.deps.GHClient.CodeScanningStatus(); cs.Enabled || len(cs.Repos) > 0 {
			payload.CodeScanning = &cs
		}
	}
	statusJSONResponse(w, r, filterStatusPayload(&payload, r.URL.Query().Get("fields"), r.URL.Query().Get("omit")))
}

// ConfigHealthStatus is the `config` block of /api/status: what the boot
// found wrong with the loaded config itself, as opposed to what it says.
type ConfigHealthStatus struct {
	// GateRegressions lists the safety gates a previous runtime overlay
	// carried that the running config lacks or weakens (#16438). Always a
	// list, empty on a healthy boot, so the dashboard banner needs no
	// presence check.
	GateRegressions []config.GateRegression `json:"gate_regressions"`
}

func (s *Server) configHealthStatus() *ConfigHealthStatus {
	out := &ConfigHealthStatus{GateRegressions: []config.GateRegression{}}
	if s.deps != nil && s.deps.Config != nil && len(s.deps.Config.GateRegressions) > 0 {
		out.GateRegressions = append(out.GateRegressions, s.deps.Config.GateRegressions...)
	}
	return out
}

// livePlanning rebuilds the planning block from the live bead stores so a
// plan the architect decomposed since the last snapshot does not keep reading
// as pending (hivecommons/hive#24293). /api/plan/{epicID} already reads the
// store live; the two surfaces must agree. Falls back to the snapshot's block
// when the stores are not wired (hub viewer, tests).
func (s *Server) livePlanning(snapshot FrontendPlanning) FrontendPlanning {
	if s == nil || s.deps == nil || s.deps.Config == nil || len(s.deps.BeadStores) == 0 {
		return snapshot
	}
	var statuses map[string]*crux.Process
	if s.deps.AgentMgr != nil {
		statuses = s.deps.AgentMgr.AllStatuses()
	}
	return BuildPlanning(s.deps.BeadStores, architectPausedFromStatuses(statuses), detectACMMLevel(s.deps.Config))
}

// handleStatusSummary serves the compact status the sidebar polls.
func (s *Server) handleStatusSummary(w http.ResponseWriter, r *http.Request) {
	s.RecordStdioFromRequest(r)
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()

	if status == nil {
		statusJSONResponse(w, r, map[string]string{"status": "initializing"})
		return
	}
	summary := buildStatusSummary(status)
	if s.deps != nil && s.deps.Governor != nil {
		if boost := governorBoostPayloadFrom(s.deps.Governor.GetState()); boost.Active {
			summary.Governor.Boost = &boost
		}
	}
	if hold := s.liveProducerHoldState(); hold != nil {
		summary.Governor.ProducerHold = hold
	}
	statusJSONResponse(w, r, summary)
}

func statusJSONResponse(w http.ResponseWriter, r *http.Request, data any) {
	w.Header().Add("Vary", "Accept-Encoding")
	body, ok := conditionalJSONBytes(w, r, data)
	if !ok {
		return
	}
	if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		if _, err := w.Write(body); err != nil {
			logEncodeFailure("status json write failed", err)
		}
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	gz := gzip.NewWriter(w)
	defer func() {
		if err := gz.Close(); err != nil {
			logEncodeFailure("status gzip close failed", err)
		}
	}()
	if _, err := gz.Write(body); err != nil {
		logEncodeFailure("status json gzip write failed", err)
	}
}

func filterStatusPayload(status any, fieldsCSV, omitCSV string) any {
	if strings.TrimSpace(fieldsCSV) == "" && strings.TrimSpace(omitCSV) == "" {
		return status
	}
	var full map[string]any
	data, err := json.Marshal(status)
	if err != nil || json.Unmarshal(data, &full) != nil {
		return status
	}
	fields := csvSet(fieldsCSV)
	if len(fields) > 0 {
		selected := make(map[string]any, len(fields))
		for key := range fields {
			if v, ok := full[key]; ok {
				selected[key] = v
			}
		}
		return selected
	}
	for key := range csvSet(omitCSV) {
		delete(full, key)
	}
	return full
}

func csvSet(csv string) map[string]bool {
	out := map[string]bool{}
	for _, part := range strings.Split(csv, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out[part] = true
		}
	}
	return out
}

type StatusSummaryPayload struct {
	Timestamp      string                `json:"timestamp"`
	StatusSeq      uint64                `json:"statusSeq"`
	StatusInstance string                `json:"statusInstance"`
	HiveID         string                `json:"hiveId"`
	Agents         []StatusSummaryAgent  `json:"agents"`
	Governor       StatusSummaryGovernor `json:"governor"`
	Budget         FrontendBudget        `json:"budget"`
	// YourTurn is StatusPayload.YourTurn: the phone widget's live
	// your-turn root-cause counts.
	YourTurn *FrontendYourTurn `json:"yourTurn,omitempty"`
}

type StatusSummaryAgent struct {
	Name       string `json:"name"`
	State      string `json:"state"`
	Paused     bool   `json:"paused"`
	Backend    string `json:"backend"`
	Model      string `json:"model"`
	Effort     string `json:"effort,omitempty"`
	Restarts   int    `json:"restarts"`
	NeedsLogin bool   `json:"needsLogin,omitempty"`
}

type StatusSummaryGovernor struct {
	Mode string `json:"mode,omitempty"`
	// Boost is the timed governor boost, when one is running (#21677). It is
	// read live from the governor so hive_status never reports a stale state.
	Boost *governorBoostPayload `json:"boost,omitempty"`
	// ProducerHold is the reduced Drain mode summary (#23234), when engaged,
	// read live from config so hive_status never reports a stale state.
	ProducerHold *producerHoldStatus `json:"producer_hold,omitempty"`
}

func buildStatusSummary(status *StatusPayload) StatusSummaryPayload {
	agents := make([]StatusSummaryAgent, 0, len(status.Agents))
	for _, a := range status.Agents {
		agents = append(agents, StatusSummaryAgent{
			Name: a.Name, State: a.State, Paused: a.Paused, Backend: a.CLI,
			Model: a.Model, Effort: a.ReasoningEffort, Restarts: a.Restarts,
			NeedsLogin: a.NeedsLogin,
		})
	}
	return StatusSummaryPayload{
		Timestamp: status.Timestamp, StatusSeq: status.StatusSeq, StatusInstance: status.StatusInstance,
		HiveID: status.HiveID, Agents: agents, Governor: StatusSummaryGovernor{Mode: status.Governor.Mode}, Budget: status.Budget,
		YourTurn: status.YourTurn,
	}
}

func (s *Server) currentStatusSeq() uint64 {
	s.statusMu.RLock()
	defer s.statusMu.RUnlock()
	if s.status == nil {
		return 0
	}
	return s.status.StatusSeq
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// Prevent proxies from buffering the stream (nginx honours this).
	w.Header().Set("X-Accel-Buffering", "no")
	// No CORS header — SSE is same-origin only.
	// The dashboard loads from the same host, so no cross-origin needed.

	ch := make(chan []byte, 16)
	s.sseMu.Lock()
	if len(s.sseClients) >= maxSSEClients {
		s.sseMu.Unlock()
		http.Error(w, "too many SSE connections", http.StatusServiceUnavailable)
		return
	}
	s.sseClients[ch] = struct{}{}
	s.sseMu.Unlock()

	defer func() {
		s.sseMu.Lock()
		delete(s.sseClients, ch)
		s.sseMu.Unlock()
	}()

	if _, err := fmt.Fprintf(w, "retry: %d\n\n", sseRetryMs); err != nil {
		return
	}
	flusher.Flush()

	s.cardFixDispatch(time.Now().UTC())
	clankerRows := s.clankerStatusRows(time.Now().UTC())
	s.statusMu.RLock()
	if s.status != nil {
		data, _ := json.Marshal(s.statusForDashboard(s.status, time.Now().UTC(), clankerRows))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			s.statusMu.RUnlock()
			return
		}
		flusher.Flush()
	}
	s.statusMu.RUnlock()

	keepalive := time.NewTicker(sseKeepaliveInterval)
	defer keepalive.Stop()
	for {
		select {
		case frame := <-ch:
			if _, err := w.Write(frame); err != nil {
				return
			}
			flusher.Flush()
		case now := <-keepalive.C:
			if _, err := fmt.Fprintf(w, "event: keepalive\ndata: %d\n\n", now.Unix()); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) broadcastFrame(frame string) {
	raw := []byte(frame)
	s.sseMu.Lock()
	defer s.sseMu.Unlock()

	for ch := range s.sseClients {
		select {
		case ch <- raw:
		default:
			s.sseDropped++
			s.logger.Debug("SSE client too slow, dropping event")
		}
	}
	s.warnSSEDropsLocked(time.Now())
}

// warnSSEDropsLocked emits one summary warning per sseDropWarnInterval instead
// of one per dropped event, so a single stalled browser tab does not flood logs
// or trip repeated-error fleet reporting. Caller holds sseMu.
func (s *Server) warnSSEDropsLocked(now time.Time) {
	if s.sseDropped == 0 || now.Sub(s.sseDropWarn) < sseDropWarnInterval {
		return
	}
	s.logger.Warn("SSE clients too slow, dropped events", "dropped", s.sseDropped, "interval", sseDropWarnInterval.String())
	s.sseDropped = 0
	s.sseDropWarn = now
}

// initHistories lazily builds the three sparkline ring buffers. Called (once)
// by each history accessor so a zero-value Server — as used in tests that do
// `&Server{}` — works without a constructor. Token history has no throttle
// (append every broadcast); fact/cost throttle to ~5 min. Each buffer's cap and
// interval match the previous bespoke implementation exactly, so behavior and
// on-disk shape are preserved.
func (s *Server) initHistories() {
	s.histOnce.Do(func() {
		s.tokenHist = collect.NewTimeSeries(tokenSparklineMaxEntries, 0,
			func(e TokenSparklineEntry) int64 { return e.Timestamp })
		s.factHist = collect.NewTimeSeries(factHistoryMaxEntries, factHistoryMinIntervalMs,
			func(e FactHistoryEntry) int64 { return e.Timestamp })
		s.costHist = collect.NewTimeSeries(costHistoryMaxEntries, costHistoryMinIntervalMs,
			func(e CostHistoryEntry) int64 { return e.Timestamp })
	})
}

func (s *Server) tokenSeries() *collect.TimeSeries[TokenSparklineEntry] {
	s.initHistories()
	return s.tokenHist
}

func (s *Server) factSeries() *collect.TimeSeries[FactHistoryEntry] {
	s.initHistories()
	return s.factHist
}

func (s *Server) costSeries() *collect.TimeSeries[CostHistoryEntry] {
	s.initHistories()
	return s.costHist
}

// AppendTokenSparkline extracts token metrics from the current status and
// appends a timestamped entry to the token sparkline history (no throttle).
func (s *Server) AppendTokenSparkline(status *StatusPayload) {
	if status == nil {
		return
	}

	entry := TokenSparklineEntry{
		Timestamp:   collect.NowMillis(),
		Input:       status.Tokens.Totals.Input,
		Output:      status.Tokens.Totals.Output,
		CacheRead:   status.Tokens.Totals.CacheRead,
		CacheCreate: status.Tokens.Totals.CacheCreate,
		Messages:    status.Tokens.Totals.Messages,
		ByAgent:     make(map[string]int64),
		ByModel:     make(map[string]int64),
	}

	for name, bucket := range status.Tokens.ByAgent {
		entry.ByAgent[name] = bucket.Input + bucket.Output + bucket.CacheRead
	}
	for name, bucket := range status.Tokens.ByModel {
		entry.ByModel[name] = bucket.Input + bucket.Output + bucket.CacheRead
	}

	s.tokenSeries().Append(entry)
}

// TokenSparklineHistory returns a copy of the current token sparkline history.
func (s *Server) TokenSparklineHistory() []TokenSparklineEntry {
	return s.tokenSeries().Snapshot()
}

// SeedTokenSparklineHistory restores persisted token history on startup.
func (s *Server) SeedTokenSparklineHistory(entries []TokenSparklineEntry) {
	s.tokenSeries().Seed(entries)
}

// AppendFactHistory records a total-facts count if enough time has passed.
func (s *Server) AppendFactHistory(count int) {
	s.factSeries().Append(FactHistoryEntry{
		Timestamp: collect.NowMillis(),
		Count:     count,
	})
}

// FactHistory returns a copy of the fact count history.
func (s *Server) FactHistory() []FactHistoryEntry {
	return s.factSeries().Snapshot()
}

// SeedFactHistory restores persisted fact history on startup.
func (s *Server) SeedFactHistory(entries []FactHistoryEntry) {
	s.factSeries().Seed(entries)
}

// AppendCostHistory records an estimated-cost ($) snapshot if enough time has
// passed since the last one. Mirrors AppendFactHistory: same cadence throttle
// and same ring-buffer cap so the two histories stay aligned. The optional
// agents map carries per-agent cumulative $ so the UI can derive per-agent
// spend over a time window (agent cards); variadic to keep old callers valid.
func (s *Server) AppendCostHistory(usd float64, agents ...map[string]float64) {
	var a map[string]float64
	if len(agents) > 0 {
		a = agents[0]
	}
	s.AppendCostHistoryFull(usd, a, nil)
}

// AppendCostHistoryFull is AppendCostHistory plus the per-model snapshot map
// that feeds the cost table's mini sparklines.
func (s *Server) AppendCostHistoryFull(usd float64, agents map[string]float64, models map[string]CostModelSnap) {
	entry := CostHistoryEntry{
		Timestamp: collect.NowMillis(),
		USD:       usd,
	}
	if len(agents) > 0 {
		entry.Agents = agents
	}
	if len(models) > 0 {
		entry.Models = models
	}
	if s.costSeries().Append(entry) {
		s.foldCostRollups(time.UnixMilli(entry.Timestamp))
	}
}

// sampleCostHistory records one estimated-cost snapshot — the same all-time
// cumulative estimate GET /api/cost returns, with the per-agent map that feeds
// the agent cards' spend-over-window display and the per-model map that feeds
// the cost table's mini sparklines (unpriced models included — tokens still
// trend). The ring's own 5-minute throttle makes extra calls no-ops, so it is
// safe to call from both the ticker and a viewer's poll. Returns true when a
// snapshot was actually appended.
func (s *Server) sampleCostHistory() bool {
	// Nothing scanned yet (startup, or no collector): do not record a $0 point
	// that the lineage detector would read as a reset to zero.
	if s.deps == nil || s.deps.Tokens == nil || s.deps.Tokens.Summary() == nil {
		return false
	}
	est := s.estimatedCost()
	perAgent := make(map[string]float64, len(est.ByAgent))
	perAgentTokens := make(map[string]CostAgentSnap, len(est.ByAgent))
	for _, row := range est.ByAgent {
		if row.USD > 0 {
			perAgent[row.Name] = row.USD
		}
		if row.Input > 0 || row.Output > 0 || row.CacheRead > 0 || row.CacheCreate > 0 {
			perAgentTokens[row.Name] = CostAgentSnap{Input: row.Input, Output: row.Output, CacheRead: row.CacheRead, CacheCreate: row.CacheCreate}
		}
	}
	perModel := make(map[string]CostModelSnap, len(est.ByModel))
	for _, row := range est.ByModel {
		if row.Input > 0 || row.Output > 0 || row.USD > 0 {
			perModel[row.Name] = CostModelSnap{Input: row.Input, Output: row.Output, USD: row.USD}
		}
	}
	entry := CostHistoryEntry{
		Timestamp: collect.NowMillis(),
		USD:       est.TotalUSD,
	}
	if len(perAgent) > 0 {
		entry.Agents = perAgent
	}
	if len(perAgentTokens) > 0 {
		entry.AgentTokens = perAgentTokens
	}
	if len(perModel) > 0 {
		entry.Models = perModel
	}
	if !s.costSeries().Append(entry) {
		return false
	}
	s.foldCostRollups(time.UnixMilli(entry.Timestamp))
	return true
}

// runCostSampler takes a cost snapshot on every tick until ticks is closed.
// Before #13483 the only sampler was GET /api/knowledge/stats, i.e. a browser
// polling the dashboard: with no viewer the history had multi-day holes (296 h
// on one spoke) that the trend chart drew as "$0 spent" and whose spend then
// landed as one step the moment someone opened the page. Start() drives this
// from a real ticker; tests feed the channel directly.
func (s *Server) runCostSampler(ticks <-chan time.Time) {
	for range ticks {
		s.sampleCostHistory()
	}
}

// CostHistory returns a copy of the estimated-cost history.
func (s *Server) CostHistory() []CostHistoryEntry {
	return s.costSeries().Snapshot()
}

// SeedCostHistory restores persisted cost history on startup.
func (s *Server) SeedCostHistory(entries []CostHistoryEntry) {
	s.costSeries().Seed(entries)
	s.foldCostRollups(time.Now())
}

// AppendTrendHistory samples the governor / per-repo / beads / system-gauge
// trends from the current status and records a timestamped entry if enough time
// has passed since the last one. Mirrors AppendFactHistory / AppendCostHistory:
// same 5-min cadence throttle and same ring-buffer cap so all the persisted
// histories stay aligned. No-op on a nil status.
func (s *Server) AppendTrendHistory(status *StatusPayload) {
	if status == nil {
		return
	}
	s.appendTrendHistoryAt(status, time.Now())
}

func (s *Server) appendTrendHistoryAt(status *StatusPayload, at time.Time) {
	if status == nil {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	now := at.UnixMilli()

	s.trendHistoryMu.Lock()
	defer s.trendHistoryMu.Unlock()

	if len(s.trendHistory) > 0 {
		last := s.trendHistory[len(s.trendHistory)-1]
		if now-last.Timestamp < trendHistoryMinIntervalMs {
			return
		}
	}

	entry := TrendHistoryEntry{
		Timestamp:       now,
		GovIssues:       status.Governor.Issues,
		GovPrs:          status.Governor.PRs,
		GovTotal:        status.Governor.Issues + status.Governor.PRs,
		GovHold:         status.Hold.Total,
		BeadsWorkers:    status.Beads.Workers,
		BeadsSupervisor: status.Beads.Supervisor,
	}
	if status.YourTurn != nil {
		entry.YourTurnRootIssues = intPtr(status.YourTurn.RootIssues)
		entry.YourTurnRootPrs = intPtr(status.YourTurn.RootPRs)
	}
	if overviewKPISnapshotComplete(status) {
		s.attachOverviewKPI(&entry, status, at)
	}
	if len(status.Repos) > 0 {
		repos := make(map[string]TrendRepoSnap, len(status.Repos))
		for _, r := range status.Repos {
			repos[r.Name] = TrendRepoSnap{Issues: r.Issues, PRs: r.PRs}
		}
		entry.Repos = repos
	}
	if status.SystemResources != nil {
		entry.System = &TrendSystemSnap{
			DiskPct: status.SystemResources.DiskPct,
			MemPct:  status.SystemResources.MemPct,
			CpuPct:  status.SystemResources.CpuPct,
		}
	}

	s.trendHistory = append(s.trendHistory, entry)
	if len(s.trendHistory) > trendHistoryMaxEntries {
		s.trendHistory = s.trendHistory[len(s.trendHistory)-trendHistoryMaxEntries:]
	}
}

func overviewKPISnapshotComplete(status *StatusPayload) bool {
	if status == nil || status.OverviewKPIIncomplete {
		return false
	}
	for _, repo := range status.Repos {
		if repo.CountsIncomplete || repo.CountsStale {
			return false
		}
	}
	return true
}

func (s *Server) attachOverviewKPI(e *TrendHistoryEntry, status *StatusPayload, now time.Time) {
	if e == nil || status == nil {
		return
	}
	e.OverviewKPI = true
	// The tiles are the Actionable-now partition's terms, so the samples read
	// the same classification the equation does (hivecommons/hive#11507).
	part := overviewPartitionOf(status, s.autoMergeLabel())
	for _, r := range status.Repos {
		e.OverviewOpenIssues += r.Issues
		e.OverviewOpenPRs += r.PRs
	}
	e.OverviewActionable = part.issues.actionable + part.prs.actionable
	e.OverviewYourTurn = part.issues.yourTurn + part.prs.yourTurn
	e.OverviewWaiting = part.issues.waiting + part.prs.waiting
	e.OverviewHeld = part.issues.held + part.prs.held
	e.OverviewBlocked = part.prs.blocked
	e.OverviewOutside = max(0, e.OverviewOpenIssues+e.OverviewOpenPRs-e.OverviewActionable-e.OverviewYourTurn-e.OverviewWaiting-e.OverviewHeld-e.OverviewBlocked)
	e.OverviewCardSamples = s.overviewCardSamples(status, now)
	if status.OverviewCoverage != nil && status.OverviewCoverage.Status == "" {
		e.OverviewCoverageOK = true
		e.OverviewCoverage = status.OverviewCoverage.Coverage
	}
}

// TrendHistory returns a copy of the trend history.
func (s *Server) TrendHistory() []TrendHistoryEntry {
	s.trendHistoryMu.RLock()
	defer s.trendHistoryMu.RUnlock()
	out := make([]TrendHistoryEntry, len(s.trendHistory))
	copy(out, s.trendHistory)
	return out
}

// OverviewKPIHistoryEntry is the compact payload for /api/overview/history.
// Overview fields are pointers so real zero samples are serialized while old
// trend-history rows from before KPI sampling omit unavailable KPI data.
type OverviewKPIHistoryEntry struct {
	Timestamp          int64 `json:"t"`
	OverviewOpenIssues *int  `json:"overviewOpenIssues,omitempty"`
	OverviewOpenPRs    *int  `json:"overviewOpenPrs,omitempty"`
	OverviewActionable *int  `json:"overviewActionable,omitempty"`
	OverviewHeld       *int  `json:"overviewHeld,omitempty"`
	OverviewYourTurn   *int  `json:"overviewYourTurn,omitempty"`
	OverviewWaiting    *int  `json:"overviewWaiting,omitempty"`
	OverviewBlocked    *int  `json:"overviewBlocked,omitempty"`
	OverviewOutside    *int  `json:"overviewOutside,omitempty"`
	OverviewCoverage   *int  `json:"overviewCoverage,omitempty"`

	OverviewCardSamples // the Overview card's tiles; absent before the card
}

// OverviewKPIHistory returns the recent overview KPI samples downsampled to a
// sparkline-sized payload. sinceUnixMs <= 0 reads from the beginning.
func (s *Server) OverviewKPIHistory(sinceUnixMs int64) []OverviewKPIHistoryEntry {
	return overviewKPIHistoryPayload(downsampleOverviewKPIHistory(s.TrendHistory(), sinceUnixMs, overviewKPIHistoryMaxPoints))
}

func overviewKPIHistoryPayload(entries []TrendHistoryEntry) []OverviewKPIHistoryEntry {
	out := make([]OverviewKPIHistoryEntry, 0, len(entries))
	for _, e := range entries {
		row := OverviewKPIHistoryEntry{Timestamp: e.Timestamp}
		if e.OverviewKPI || e.OverviewOpenIssues != 0 || e.OverviewOpenPRs != 0 || e.OverviewActionable != 0 || e.OverviewHeld != 0 || e.OverviewYourTurn != 0 || e.OverviewWaiting != 0 || e.OverviewBlocked != 0 || e.OverviewOutside != 0 {
			row.OverviewOpenIssues = intPtr(e.OverviewOpenIssues)
			row.OverviewOpenPRs = intPtr(e.OverviewOpenPRs)
			row.OverviewActionable = intPtr(e.OverviewActionable)
			row.OverviewHeld = intPtr(e.OverviewHeld)
			row.OverviewYourTurn = intPtr(e.OverviewYourTurn)
			row.OverviewWaiting = intPtr(e.OverviewWaiting)
			row.OverviewBlocked = intPtr(e.OverviewBlocked)
			row.OverviewOutside = intPtr(e.OverviewOutside)
		}
		if e.OverviewCoverageOK {
			row.OverviewCoverage = intPtr(e.OverviewCoverage)
		}
		row.OverviewCardSamples = e.OverviewCardSamples
		out = append(out, row)
	}
	return out
}

func intPtr(v int) *int {
	return &v
}

func downsampleOverviewKPIHistory(entries []TrendHistoryEntry, sinceUnixMs int64, maxPoints int) []TrendHistoryEntry {
	filtered := make([]TrendHistoryEntry, 0, len(entries))
	for _, e := range entries {
		if sinceUnixMs > 0 && e.Timestamp < sinceUnixMs {
			continue
		}
		filtered = append(filtered, e)
	}
	if maxPoints <= 0 || len(filtered) <= maxPoints {
		return filtered
	}
	out := make([]TrendHistoryEntry, 0, maxPoints)
	for i := 0; i < maxPoints; i++ {
		idx := i * (len(filtered) - 1) / (maxPoints - 1)
		out = append(out, filtered[idx])
	}
	return out
}

// SeedTrendHistory restores persisted trend history on startup.
func (s *Server) SeedTrendHistory(entries []TrendHistoryEntry) {
	s.trendHistoryMu.Lock()
	defer s.trendHistoryMu.Unlock()
	if len(entries) > trendHistoryMaxEntries {
		entries = entries[len(entries)-trendHistoryMaxEntries:]
	}
	s.trendHistory = entries
}

// SetAdvisoryDigest stores the latest advisory digest and puts it into the
// served status, which the governor publishes before it builds the digest
// (hivecommons/hive#27873). Copy-on-write, as RefreshAgentSnapshot. The status
// is sent again under its sequence number, which a client applies, so an open
// page does not keep the previous digest until the next cycle.
func (s *Server) SetAdvisoryDigest(digest any) {
	s.advisoryMu.Lock()
	s.advisoryDigest = digest
	s.advisoryMu.Unlock()
	s.statusMu.Lock()
	if s.status == nil {
		s.statusMu.Unlock()
		return
	}
	patched := *s.status
	patched.AdvisoryDigest = digest
	s.status = &patched
	s.statusMu.Unlock()
	s.broadcastStatus(&patched)
}

// GetAdvisoryDigest returns the latest advisory digest.
func (s *Server) GetAdvisoryDigest() any {
	s.advisoryMu.RLock()
	defer s.advisoryMu.RUnlock()
	return s.advisoryDigest
}

// RecordAdvisoryPost marks that the spoke SUCCESSFULLY posted/updated the
// advisory digest just now, carrying the finding count that went out. It clears
// any prior error, since a fresh success means the advisory path is healthy
// again. Called only from the digest-posting path — a hive with no advisory
// agents never reaches it, so its advisoryLastPostedAt stays zero and the hub
// reads it as UNKNOWN (never a false stale alarm).
func (s *Server) RecordAdvisoryPost(findings int) {
	s.advisoryMu.Lock()
	defer s.advisoryMu.Unlock()
	s.advisoryLastPostedAt = time.Now()
	s.advisoryLastFindings = findings
	s.advisoryLastError = ""
}

// RecordAdvisoryOverflow records how many findings the top-N cap withheld from
// the digest just posted. Kept separate from RecordAdvisoryPost so the
// long-standing "a post happened, with this many findings" contract (and every
// caller of it) is untouched; a hive that never caps simply reports 0.
func (s *Server) RecordAdvisoryOverflow(n int) {
	s.advisoryMu.Lock()
	defer s.advisoryMu.Unlock()
	s.advisoryLastOverflow = n
}

// AdvisoryCounts returns the finding count that went out in the last posted
// digest and how many further findings the cap withheld.
func (s *Server) AdvisoryCounts() (findings, overflow int) {
	s.advisoryMu.RLock()
	defer s.advisoryMu.RUnlock()
	return s.advisoryLastFindings, s.advisoryLastOverflow
}

// RecordAdvisoryError records that a digest post ATTEMPT failed, with a
// log-safe error string (the same one the spoke logs — never key material). It
// does NOT advance advisoryLastPostedAt: the last SUCCESSFUL post time must
// keep ageing so the hub still sees the digest going stale, while the error
// gives the operator the specific cause (403 issues:write, rate limit, …).
func (s *Server) RecordAdvisoryError(errMsg string) {
	s.advisoryMu.Lock()
	defer s.advisoryMu.Unlock()
	s.advisoryLastError = errMsg
}

// AdvisoryState returns the last successful advisory-post time (zero if the
// spoke has never posted one), the finding count that went out then, and the
// most recent post error ("" when the last attempt succeeded). The heartbeat
// builder reports these so the hub can flag a stale advisory digest.
//
// An inference-backend AUTH failure is folded into lastError so an advisory
// digest that cannot be produced BECAUSE every inference call is 401'ing trips
// the hub's staleness gate 3a IMMEDIATELY (with the auth cause) instead of
// waiting 90 minutes for the last-post time to age out. This is deliberately
// gated on the hive being an advisory PARTICIPANT — advisoryLastPostedAt
// non-zero, i.e. it has successfully posted at least once — so a pure PR/merge
// hive with no advisory agents (which never posts, so the hub reads it as
// UNKNOWN) is never false-alarmed by an inference-auth blip on some other path.
// A real advisory-post error already recorded takes precedence, since it is the
// more specific cause; the inference-auth fold only fills an otherwise-empty
// error. It self-clears the moment inference recovers, because the provider
// stops reporting the signal.
//
// Bead-store LOAD failures fold the same way (fma incident: /data/beads dirs
// group-owned by a foreign gid locked the server out at startup, so every
// digest built empty and the advisory silently aged for 3 days while the
// agents kept writing findings). Gated on participation like the inference
// fold, and outranked by both a real post error and the inference cause —
// which are more specific. Self-clears on a restart that loads all stores.
func (s *Server) AdvisoryState() (lastPostedAt time.Time, lastFindings int, lastError string) {
	s.advisoryMu.RLock()
	postedAt, findings, errMsg := s.advisoryLastPostedAt, s.advisoryLastFindings, s.advisoryLastError
	s.advisoryMu.RUnlock()

	if errMsg == "" && !postedAt.IsZero() {
		if infErr, _ := InferenceAuthError(); infErr != "" {
			errMsg = infErr
		} else if s.deps != nil && s.deps.BeadStoreLoadFailures > 0 {
			errMsg = fmt.Sprintf("%d bead store(s) failed to load at startup (check /data/beads ownership) — advisory digest is built from the stores that DID load", s.deps.BeadStoreLoadFailures)
		}
	}
	return postedAt, findings, errMsg
}

// InferenceAuthState returns the spoke's current inference-backend auth-failure
// signal — a non-empty, log-safe cause string and the time it first latched
// while every inference call is being rejected (a stale gateway key), empty
// otherwise. The heartbeat builder reports it as a DEDICATED field so the hub
// can raise an "inference auth failing" alert whose ROOT cause an operator sees
// directly, distinct from a GitHub-post advisory staleness. Unlike the
// AdvisoryState fold, this is NOT gated on advisory participation: a hive whose
// inference key is dead is broken whether or not it also posts advisories, and
// the hub-side alert is the right place to surface that. Self-clears when
// inference recovers.
func (s *Server) InferenceAuthState() (errMsg string, since time.Time) {
	return InferenceAuthError()
}

// HealthSummary returns a deep-health summary with individual check results for heartbeats.
// agentCLIUnauthenticated reports whether an agent's CLI backend lacks working
// credentials — the exact signal the agent panel uses to render its AUTH/Login
// button: the pane poller saw a login prompt (proc.NeedsLogin), or the
// shared-credential probe registered via SetBackendAuthProvider (wired to
// agent.Manager.BackendAuthAvailable in main.go) reports the backend's auth
// state as known-and-unavailable. Backend resolution mirrors buildAgents:
// BackendOverride wins over the configured backend. For backends the probe
// cannot introspect (known=false) this returns false — an unknown auth state
// must not reclassify a genuinely crashed agent out of "down".
// healthAgentStatuses returns the agent snapshots the health check classifies.
// A test seam mirroring SetBackendAuthProvider: AllStatuses returns value
// snapshots, so tests cannot stage states (running-at-login-prompt) by
// mutating manager internals — they override this instead. nil ⇒ live manager.
var healthAgentStatuses func() map[string]*crux.Process

func agentCLIUnauthenticated(proc *crux.Process, authFn func(backend string) (available, known bool)) bool {
	if proc.NeedsLogin {
		return true
	}
	backend := proc.Config.Backend
	if proc.BackendOverride != "" {
		backend = proc.BackendOverride
	}
	if backend == "bob" && proc.StartFailureClass == string(crux.StartFailureCredentialRejected) {
		return true
	}
	// METHOD GATE. An inference backend (litellm/vllm/llm-d) authenticates with
	// an API key supplied by config — there is no interactive login and so no
	// "needs login" state an operator could act on. Checking this BEFORE the
	// probe stops a shared-credential miss from flagging an inference-backed
	// agent that is running fine. See pkg/agent/authprobe.go for the full
	// precedence rule.
	if config.IsInferenceBackend(backend) {
		return false
	}
	// POSITIVE EVIDENCE beats absence-of-file: a running agent that the pane
	// poller has NOT seen at a login prompt is working (the same signal deep
	// health folds into `pass`), so a missing credentials file must not
	// reclassify it. Only a non-running agent falls through to the probe. This
	// is what stopped the empty shared credential path (per-agent-UID layout)
	// from reporting healthy agents as needing login.
	if proc.State == crux.StateRunning {
		return false
	}
	if authFn == nil {
		return false
	}
	available, known := authFn(backend)
	return known && !available
}

func agentProviderAuthBlocked(proc *crux.Process, now time.Time) bool {
	return proc != nil &&
		strings.EqualFold(strings.TrimSpace(proc.ProviderErrorClass), "auth") &&
		!proc.ProviderErrorBackoffUntil.IsZero() &&
		now.Before(proc.ProviderErrorBackoffUntil)
}

func (s *Server) HealthSummary() map[string]any {
	s.statusMu.RLock()
	status := s.status
	ready := s.status != nil && s.ready
	s.statusMu.RUnlock()
	return s.healthSummaryFor(status, ready)
}

func (s *Server) healthGovernorMode() string {
	if s == nil || s.deps == nil || s.deps.Governor == nil {
		return ""
	}
	return string(s.deps.Governor.GetState().Mode)
}

func (s *Server) agentIdleByDesign(name string, proc *crux.Process, currentMode string, onDemandFromPack map[string]bool) string {
	if s == nil || s.deps == nil || s.deps.Config == nil || proc == nil {
		return ""
	}
	onDemand := proc.Config.OnDemand
	if ac, ok := s.deps.Config.Agents[name]; ok {
		onDemand = ac.OnDemand
	}
	if onDemand || onDemandFromPack[name] {
		return "on-demand"
	}
	if s.agentExplicitlyOffSchedule(name, currentMode) {
		return "off-schedule"
	}
	return ""
}

func (s *Server) agentExplicitlyOffSchedule(name, currentMode string) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return false
	}
	cad := s.deps.Config.CadenceValueForMode(name, strings.ToLower(strings.TrimSpace(currentMode)))
	return cad != "" && cad.IsPaused()
}

func (s *Server) zeroTokenHealth(ts *tokens.AggregateSummary) (status, detail string) {
	detail = "zero consumed — no model calls recorded"
	if s == nil || s.deps == nil {
		return "warn", detail
	}
	if s.allAgentsPaused() {
		return "skip", "zero consumed — all agents paused"
	}
	if s.noAgentsDue() {
		return "skip", "zero consumed — no agents due in the current governor mode"
	}
	if diag := s.deps.Tokens.Diagnostics(); diag.LastScanError != "" {
		return "warn", "zero consumed — token parser/sink error: " + diag.LastScanError
	} else if diag.LastClaudeScanError != "" {
		return "warn", "zero consumed — Claude token parser error: " + diag.LastClaudeScanError
	} else if diag.LastCopilotScanError != "" {
		return "warn", "zero consumed — Copilot token parser error: " + diag.LastCopilotScanError
	} else if diag.LastBobScanError != "" {
		return "warn", "zero consumed — Bob token parser error: " + diag.LastBobScanError
	} else if diag.LastGeminiScanError != "" {
		return "warn", "zero consumed - Gemini token parser error: " + diag.LastGeminiScanError
	} else if diag.LiveCaptureEnabled && ts != nil && ts.SessionCount > 0 {
		return "warn", "zero consumed — sessions still open or live-capture has not accounted usage yet"
	}
	if ts != nil && ts.SessionCount > 0 {
		return "warn", "zero consumed — sessions made no model calls"
	}
	if s.hasRunningMeteredAgentWithoutLiveCapture() {
		return "warn", "zero consumed — token sink or live metering disabled/misconfigured"
	}
	return "warn", detail
}

func (s *Server) allAgentsPaused() bool {
	if s == nil || s.deps == nil || s.deps.AgentMgr == nil {
		return false
	}
	statuses := s.deps.AgentMgr.AllStatuses()
	if healthAgentStatuses != nil {
		statuses = healthAgentStatuses()
	}
	seen := false
	for name, proc := range statuses {
		if proc == nil || agentDisabledInConfig(s.deps.Config, name, proc) {
			continue
		}
		seen = true
		if !proc.Paused && proc.State != crux.StatePaused {
			return false
		}
	}
	return seen
}

func (s *Server) noAgentsDue() bool {
	if s == nil || s.deps == nil || s.deps.AgentMgr == nil || s.deps.Config == nil {
		return false
	}
	statuses := s.deps.AgentMgr.AllStatuses()
	if healthAgentStatuses != nil {
		statuses = healthAgentStatuses()
	}
	currentMode := s.healthGovernorMode()
	onDemandFromPack := config.OnDemandAgentsFromPacks()
	seen := false
	for name, proc := range statuses {
		if proc == nil || agentDisabledInConfig(s.deps.Config, name, proc) || proc.Paused || proc.State == crux.StatePaused {
			continue
		}
		if proc.State == crux.StateRunning {
			return false
		}
		seen = true
		onDemand := proc.Config.OnDemand
		if ac, ok := s.deps.Config.Agents[name]; ok {
			onDemand = ac.OnDemand
		}
		if !onDemand && !onDemandFromPack[name] && !s.agentExplicitlyOffSchedule(name, currentMode) {
			return false
		}
	}
	return seen
}

func (s *Server) hasRunningMeteredAgentWithoutLiveCapture() bool {
	if s == nil || s.deps == nil || s.deps.AgentMgr == nil || s.deps.Tokens == nil {
		return false
	}
	if s.deps.Tokens.Diagnostics().LiveCaptureEnabled {
		return false
	}
	statuses := s.deps.AgentMgr.AllStatuses()
	if healthAgentStatuses != nil {
		statuses = healthAgentStatuses()
	}
	for _, proc := range statuses {
		if proc == nil || proc.State != crux.StateRunning {
			continue
		}
		backend := strings.ToLower(strings.TrimSpace(proc.BackendOverride))
		if backend == "" {
			backend = strings.ToLower(strings.TrimSpace(proc.Config.Backend))
		}
		switch backend {
		case "copilot", "inference", "litellm", "vllm", "llm-d":
			return true
		}
	}
	return false
}

// healthSummaryFor computes the deep-health checks against an explicit status
// payload and readiness verdict, so UpdateStatus can embed a snapshot judged
// against the payload it is ABOUT to install — judging s.status there would
// report a false "ready: fail" on the first beat after boot, before any
// payload has been assigned. Callers must not hold statusMu (the readiness
// and queue inputs are passed in instead of read here).
func (s *Server) healthSummaryFor(status *StatusPayload, ready bool) map[string]any {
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
	checks := []check{}
	fails := 0
	warns := 0

	// 1. Readiness
	if ready {
		checks = append(checks, check{Name: "ready", Status: "pass"})
	} else {
		checks = append(checks, check{Name: "ready", Status: "fail", Detail: "not ready"})
		fails++
	}

	// 2. GitHub auth — config truth first (see githubAppNotInstalled and
	// githubAppCredsUndelivered).
	if s.githubAppNotInstalled() {
		checks = append(checks, check{Name: "github_auth", Status: "fail", Detail: "GitHub App not installed — no installation for this org", Onboarding: true, GuideStep: GuideStepGitHubApp})
		fails++
	} else if detail := s.githubAppCredsUndelivered(); detail != "" {
		checks = append(checks, check{Name: "github_auth", Status: "fail", Detail: detail, Onboarding: true, GuideStep: GuideStepGitHubApp})
		fails++
	} else if s.deps != nil && s.deps.GHAppAuth != nil {
		// Bounded by forgeProbeBudget: past it the last cached result is
		// reported so an unreachable forge cannot eat the heartbeat budget.
		probe := s.probeGitHubToken()
		staleNote := ""
		if probe.TimedOut {
			staleNote = fmt.Sprintf(" (cached — forge probe exceeded %s)", forgeProbeBudget)
		}
		if !probe.Known {
			checks = append(checks, check{Name: "github_auth", Status: "warn", Detail: fmt.Sprintf("forge probe exceeded %s — GitHub host may be unreachable", forgeProbeBudget)})
			warns++
		} else if err := probe.Err; err != nil {
			// Surface the underlying error, not a bare "token error": this
			// detail travels to the hub and into the dashboard tooltip, and a
			// swallowed error string is exactly what left past github_auth flaps
			// undiagnosable. Token() now serves a still-valid cached token
			// through a transient mint blip, so reaching here means no usable
			// token remains — a genuine, sustained auth failure worth showing.
			checks = append(checks, check{Name: "github_auth", Status: "fail", Detail: "token error: " + err.Error() + staleNote})
			fails++
		} else {
			checks = append(checks, check{Name: "github_auth", Status: "pass", Detail: strings.TrimSpace(staleNote)})
		}
	} else if s.deps != nil && s.deps.GHClient != nil {
		// See the /health counterpart above: pass with a scope-specific detail.
		detail := "token"
		if s.deps.GHTokenScopes.Status == github.ScopeStatusMissing {
			detail = "token — " + s.deps.GHTokenScopes.Detail
		}
		checks = append(checks, check{Name: "github_auth", Status: "pass", Detail: detail})
	} else if s.allReposOffGitHub() {
		checks = append(checks, check{Name: "github_auth", Status: "pass", Detail: githubAuthNotApplicableDetail})
	} else {
		checks = append(checks, check{Name: "github_auth", Status: "fail", Detail: "no auth"})
		fails++
	}

	// Required-check drift (hivecommons/pluk): branch protection names a
	// context no workflow publishes, so the required check can never appear.
	// One row per affected repo, naming the exact pair and the fix. This
	// surface rides the authenticated status payload, so it may carry the
	// per-repo detail the public /api/health/deep aggregate omits. An
	// unreadable protection answer is a row too, marked "unknown" exactly as
	// the deep endpoint marks it — never drift, and never a warn.
	for _, f := range checkdrift.Findings() {
		if f.Unknown {
			checks = append(checks, check{Name: "required_check_drift:" + f.Repo, Status: "unknown", Detail: f.Summary()})
			continue
		}
		detail := f.Summary()
		for _, m := range f.Mismatches {
			detail += ". " + m.Recommendation
		}
		checks = append(checks, check{Name: "required_check_drift:" + f.Repo, Status: "warn", Detail: detail})
		warns++
	}

	if status != nil && status.RepoTargetMisconfigured {
		checks = append(checks, check{Name: "repo_target", Status: "warn", Detail: status.RepoTargetIssue, Onboarding: true, GuideStep: GuideStepRepos})
		warns++
	}

	// 3. Agents
	if s.deps != nil && s.deps.AgentMgr != nil {
		grace, bootAge := s.inHealthGrace()
		const staleOutputThreshold = 30 * time.Minute
		running := 0
		paused := 0
		disabled := 0
		stalled := 0
		unsubstituted := 0
		down := 0
		idle := 0
		needLogin := 0
		providerAuth := 0
		// The names behind the counts. "1 down" alone is unactionable — the
		// operator's next question is always WHICH one, and the answer was
		// dropped right here where it was known.
		var downNames, stalledNames, needLoginNames, idleNames, providerAuthNames []string
		authFn := getBackendAuthFn()
		statuses := s.deps.AgentMgr.AllStatuses()
		if healthAgentStatuses != nil {
			statuses = healthAgentStatuses()
		}
		currentMode := s.healthGovernorMode()
		onDemandFromPack := config.OnDemandAgentsFromPacks()
		now := time.Now()
		for name, proc := range statuses {
			if proc.Paused {
				paused++
				continue
			}
			if !agentDisabledInConfig(s.deps.Config, name, proc) && agentProviderAuthBlocked(proc, now) {
				providerAuth++
				providerAuthNames = append(providerAuthNames, name)
			}
			if proc.State == crux.StateRunning {
				if detail := agentDeliveryFailure(proc, s.deps.Config); detail != "" {
					down++
					downNames = append(downNames, fmt.Sprintf("%s (%s)", name, detail))
					continue
				}
				// A RUNNING agent sitting at a login prompt is alive but cannot
				// work — the pane poller has literally seen "/login" on its
				// terminal (proc.NeedsLogin). Counting it as running rendered a
				// wedged agent healthy (green dot, Health OK) while its pane
				// begged for authentication. Only the pane-poller signal moves a
				// running agent here: the shared-credential probe can lag a
				// just-completed login, and a running agent that is actually
				// working must never be reclassified by a stale probe.
				if !grace && proc.NeedsLogin {
					needLogin++
					needLoginNames = append(needLoginNames, name)
					continue
				}
				running++
				if !grace && proc.LastKickMessage != "" {
					for _, v := range []string{"${ISSUE_LIST}", "${PR_LIST}", "${HIVE_REPO}", "${KNOWLEDGE}"} {
						if strings.Contains(proc.LastKickMessage, v) {
							unsubstituted++
							break
						}
					}
				}
				if !grace && proc.OutputBuffer != nil && proc.OutputBuffer.Count() == 0 && proc.LastKick != nil {
					if time.Since(*proc.LastKick) > staleOutputThreshold {
						stalled++
						stalledNames = append(stalledNames, name)
					}
				}
			} else if !grace {
				// Disabled in config is a deliberate off-state, not a fault:
				// nothing starts the agent, so "down" would be a permanent
				// false alarm on any hive that switched an agent off. Counted
				// separately (like paused) so the detail line still says the
				// agent is not running, without failing the check.
				if agentDisabledInConfig(s.deps.Config, name, proc) {
					disabled++
					continue
				}
				if reason := s.agentIdleByDesign(name, proc, currentMode, onDemandFromPack); reason != "" {
					idle++
					idleNames = append(idleNames, fmt.Sprintf("%s (%s)", name, reason))
					continue
				}
				// A non-running agent whose CLI has no credentials is not
				// crashed — it is waiting for a human to click Login on the
				// agent panel. Bucket it separately so the operator reads an
				// owner-actionable "need login" instead of chasing a "down"
				// agent that will keep exiting until someone authenticates.
				if agentCLIUnauthenticated(proc, authFn) {
					needLogin++
					needLoginNames = append(needLoginNames, name)
				} else {
					down++
					downNames = append(downNames, name)
				}
			}
		}
		// Map iteration order is random; sorted names keep the detail line
		// stable across beats so the hub does not see a "changed" status that
		// is really the same agents in a different order.
		sort.Strings(downNames)
		sort.Strings(idleNames)
		sort.Strings(stalledNames)
		sort.Strings(needLoginNames)
		sort.Strings(providerAuthNames)
		detail := fmt.Sprintf("%d running", running)
		if paused > 0 {
			detail += fmt.Sprintf(", %d paused", paused)
		}
		if disabled > 0 {
			detail += fmt.Sprintf(", %d disabled", disabled)
		}
		if idle > 0 {
			detail += fmt.Sprintf(", %d idle: %s", idle, strings.Join(idleNames, ", "))
		}
		if down > 0 {
			detail += fmt.Sprintf(", %d down: %s", down, strings.Join(downNames, ", "))
		}
		if needLogin > 0 {
			verb := "need"
			if needLogin == 1 {
				verb = "needs"
			}
			detail += fmt.Sprintf(", %d %s login: %s", needLogin, verb, strings.Join(needLoginNames, ", "))
		}
		st := "pass"
		// need-login keeps the same fail semantics as down: the agent still
		// cannot work, and the hub row must keep surfacing it until a human
		// clicks Login — the detail line tells them which kind of broken it is.
		if down > 0 || needLogin > 0 {
			st = "fail"
			fails++
		}
		// During the boot-grace window the transient conditions above (agents
		// still launching, running-at-login-prompt, CLI not re-authenticated)
		// have been suppressed from the down/need-login counts, so the check
		// reads "pass" instead of the false "degraded" that scared operators
		// after a legitimate pod roll. Make the suppression observable rather
		// than silent: an operator reading the health JSON must see that grace
		// is the reason it is not degraded, and that it will flip to a real
		// verdict once the window elapses if the condition persists.
		if grace {
			detail += fmt.Sprintf(" — within boot grace (agents re-authenticating), age=%s", bootAge.Round(time.Second))
		}
		checks = append(checks, check{Name: "agents", Status: st, Detail: detail})

		if providerAuth > 0 {
			checks = append(checks, check{Name: "agent_auth", Status: "fail", Detail: fmt.Sprintf("%d blocked by inference auth: %s", providerAuth, strings.Join(providerAuthNames, ", "))})
			fails++
		} else {
			checks = append(checks, check{Name: "agent_auth", Status: "pass"})
		}

		if stalled > 0 {
			checks = append(checks, check{Name: "stall_detection", Status: "warn", Detail: fmt.Sprintf("%d stalled (no output 30+ min): %s", stalled, strings.Join(stalledNames, ", "))})
			warns++
		} else {
			checks = append(checks, check{Name: "stall_detection", Status: "pass"})
		}

		if unsubstituted > 0 {
			checks = append(checks, check{Name: "template_vars", Status: "warn", Detail: fmt.Sprintf("%d with raw ${VARS}", unsubstituted)})
			warns++
		}

		refused := []string{}
		for name, proc := range s.deps.AgentMgr.AllStatuses() {
			if proc.KickRefused {
				refused = append(refused, name)
			}
		}
		if len(refused) > 0 {
			checks = append(checks, check{Name: kickRefusalCheck, Status: "warn", Detail: fmt.Sprintf("%s refused kick", strings.Join(refused, ", ")), DocsURL: kickRefusalDocsURL(kickRefusalCheck)})
			warns++
		}
	}

	// 4. Governor
	if s.deps != nil && s.deps.Governor != nil {
		state := s.deps.Governor.GetState()
		checks = append(checks, check{Name: "governor", Status: "pass", Detail: string(state.Mode)})
	}

	// 5. Contribute
	if s.contributeHub != nil {
		active := s.contributeHub.ActiveCount()
		checks = append(checks, check{Name: "contribute", Status: "pass", Detail: fmt.Sprintf("%d active", active)})
	}

	// 6. Token consumption
	if s.deps != nil && s.deps.Tokens != nil {
		ts := s.deps.Tokens.Summary()
		if ts != nil {
			if ts.TotalTokens == 0 {
				st, detail := s.zeroTokenHealth(ts)
				checks = append(checks, check{Name: "tokens", Status: st, Detail: detail})
				if st == "warn" {
					warns++
				}
			} else {
				checks = append(checks, check{Name: "tokens", Status: "pass", Detail: fmt.Sprintf("%d total", ts.TotalTokens)})
			}
		}
	}

	// 7. Data volume headroom (#9869). A filling /data used to go unreported
	// until kubelet evicted the pod; this check is what the hub alert surface
	// (failingHealthChecks) and the dashboard tooltip see first. Omitted when
	// /data cannot be read: an absent mount is not a full one.
	if usage, ok := currentDataDiskUsage(); ok {
		st, detail := dataDiskHealth(usage)
		checks = append(checks, check{Name: healthCheckDataDisk, Status: st, Detail: detail})
		switch st {
		case "fail":
			fails++
		case "warn":
			warns++
		}
	}

	// State lock files held elsewhere or replaced as stale (#26101). Counted,
	// so the header pill shows it.
	if st, detail, _, ok := fileLockHealth(time.Now()); ok {
		checks = append(checks, check{Name: healthCheckFileLocks, Status: st, Detail: detail})
		if st == "fail" {
			fails++
		} else {
			warns++
		}
	}

	// Per-agent UID isolation (#11713): a hive that should isolate agents but
	// booted on the shared dev UID fails here so the hub raises its
	// health-check-failing alert with the remedy in the detail.
	if st, detail, ok := s.uidIsolationCheck(); ok {
		checks = append(checks, check{Name: healthCheckUIDIsolation, Status: st, Detail: detail})
		if st == "fail" {
			fails++
		}
	}

	// Reviewer App identity fell back to the author App (#20153). Warn only.
	if st, detail, ok := reviewerIdentityCheck(); ok {
		checks = append(checks, check{Name: healthCheckReviewerIdentity, Status: st, Detail: detail})
		warns++
	}

	// Slot-placeholder project.org with a bare repo (#11846).
	if st, detail, ok := s.projectOrgCheck(); ok {
		checks = append(checks, check{Name: healthCheckProjectOrg, Status: st, Detail: detail})
		fails++
	}

	// Webhook receiver cause (see health_webhooks.go): listed, but it does not
	// count toward warns, so it never changes the summary verdict that drives
	// the header pill and DeepHealth — the hive works on polling.
	if st, detail, _ := s.webhookHealthCheck(); st != "" {
		checks = append(checks, check{Name: healthCheckWebhooks, Status: st, Detail: detail})
	}

	// Chat and notification delivery (#26056); see health_notification_delivery.go.
	if st, detail, ok := notificationDeliveryCheck(); ok {
		checks = append(checks, check{Name: healthCheckNotificationDelivery, Status: st, Detail: detail})
		switch st {
		case "fail":
			fails++
		case "warn":
			warns++
		}
	}

	// 8. Queue
	if status != nil {
		total := 0
		for _, repo := range status.Repos {
			total += len(repo.ActionableIssues)
		}
		checks = append(checks, check{Name: "queue", Status: "pass", Detail: fmt.Sprintf("%d actionable", total)})
	}

	overall := "ok"
	if fails > 2 {
		overall = "critical"
	} else if fails > 0 {
		overall = "degraded"
	} else if warns > 0 {
		overall = "warning"
	}

	return map[string]any{
		"status": overall,
		"fails":  fails,
		"warns":  warns,
		"checks": checks,
	}
}

// Release-line branch names for the drift surface (#6960), duplicated here so
// the dashboard's nil-provider fallback can name the lines without importing
// the hub package's unexported branch constants.
const (
	releaseLineEdgeBranch   = "v5"
	releaseLineStableBranch = "v4"
)

// FrontendReleaseLineLag reports how far the edge release line (v5) sits behind
// the stable default branch (v4) for the dashboard drift surface (#6960).
// Known=false means the lag could not be measured (tips unresolved or the
// compare failed) and MUST render as "unknown" — never a healthy zero.
type FrontendReleaseLineLag struct {
	EdgeBranch   string `json:"edgeBranch"`
	StableBranch string `json:"stableBranch"`
	EdgeSHA      string `json:"edgeSHA,omitempty"`
	StableSHA    string `json:"stableSHA,omitempty"`
	BehindBy     int    `json:"behindBy"`
	Known        bool   `json:"known"`
	Threshold    int    `json:"threshold"`
	Exceeded     bool   `json:"exceeded"`
}

// FrontendRequestWatcher reports issue-request watcher activity since process
// start (hivecommons/hive#24287).
type FrontendRequestWatcher struct {
	// Consolidated counts agent findings folded into an open twin instead of
	// filed; each one is also an agent_issue_folded row in /api/audit.
	Consolidated int64 `json:"consolidated"`
}
