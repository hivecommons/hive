package dashboard

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/taskmcp"
	"github.com/hivecommons/hive/crux/toolapprove"
	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/celtrigger"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	convergenceaudit "github.com/hivecommons/hive/pkg/convergence/audit"
	"github.com/hivecommons/hive/pkg/convergence/mutation"
	"github.com/hivecommons/hive/pkg/convergence/outcome"
	"github.com/hivecommons/hive/pkg/convergence/proof"
	"github.com/hivecommons/hive/pkg/dashboard/collect"
	"github.com/hivecommons/hive/pkg/dashboard/scalehist"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/hivestate"
	"github.com/hivecommons/hive/pkg/hooks"
	"github.com/hivecommons/hive/pkg/inbox"
	"github.com/hivecommons/hive/pkg/knowledge"
	"github.com/hivecommons/hive/pkg/mention"
	"github.com/hivecommons/hive/pkg/nous"
	"github.com/hivecommons/hive/pkg/prnotice"
	"github.com/hivecommons/hive/pkg/repoagents"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/review/eventdispatch"
	"github.com/hivecommons/hive/pkg/rotation"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/skinlib"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/tokens"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/checksfile"
	"github.com/hivecommons/hive/pkg/workflowmodel/ingest/cluster"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

type ChatOutbound struct {
	Seq      uint64 `json:"seq"`
	Text     string `json:"text"`
	Role     string `json:"role"`
	AuthorID string `json:"author_id,omitempty"`
}

// ChatPoll mirrors dashchat.Poll for GET /api/chat/messages: the retained
// entries newer than the client's cursor plus the metadata that makes the
// cursor safe across restarts and ring eviction (hivecommons/hive#9135).
type ChatPoll struct {
	Messages []ChatOutbound `json:"messages"`
	Next     uint64         `json:"next"`
	Epoch    string         `json:"epoch"`
	Gap      bool           `json:"gap,omitempty"`
}

type Dependencies struct {
	Config *config.Config
	// OwnerLogin reports whether a login is one of this hive's owners for the
	// delegated-decision PR context (Input.OwnerAuthor). The composition root
	// wires the same grace-aware check the stage-label policy uses, so a login
	// the hub's list dropped moments ago still counts as an owner
	// (hivecommons/hive#25018). Nil falls back to dashboard.authorized_users.
	OwnerLogin func(login string) bool
	// MergeLaneTrustsAuthor reports whether a merge lane trusts pull requests
	// by author in repo, by the lanes' own rule
	// (automerge.Engine.MergeLaneTrustsAuthor). It makes no GitHub call. Nil
	// leaves the board the lanes' per-head notes only.
	MergeLaneTrustsAuthor func(repo, author string) bool
	// WorkflowStore serves the workflow-model library (hivecommons/hive#17620).
	// Nil disables the /api/workflows endpoints.
	WorkflowStore *wfstore.Store
	// SkinLibrary is the installed-skin store behind the marketplace install,
	// rollback and auto-update routes (RFC #22969 S-38). Nil disables them.
	SkinLibrary *skinlib.Store
	// ClankerScaleHistory is the per-group 24-hour Clanker scale series
	// behind the "All agents" sparklines (hivecommons/hive#28700), mirrored
	// to the /data PVC so the history survives a restart. Nil (as in tests
	// and stripped-down servers) serves an empty history: no groups.
	ClankerScaleHistory *scalehist.Store
	// WorkflowRepoFiles fetches a repository's default-branch CI definition
	// files (repo-relative slash path -> contents) and the ref read, for
	// POST /api/workflows/ingest. Nil disables ingest from a repository.
	WorkflowRepoFiles func(ctx context.Context, repo string) (files map[string][]byte, ref string, err error)
	// WorkflowItemSnapshot reads one issue or PR head-level for
	// POST /api/workflows/{name}/{version}/simulate (RFC #17620 phase 3c)
	// so the operator can simulate a real item. Nil disables the fetch; the
	// handler then answers 422 and the form still accepts hand-set facts.
	WorkflowItemSnapshot func(ctx context.Context, repo string, number int) (ghpkg.WorkflowItemSnapshot, error)
	// WorkflowPostMerge observes the post-merge runs (Main CI, Release,
	// Deploy) of the model's bound pipelines for merged PRs of repo, so a
	// simulated merged PR's pipeline.status is the observed one, not
	// always unknown (hivecommons/hive#18356). Nil leaves pr.pipeline
	// unknown.
	WorkflowPostMerge func(ctx context.Context, repo string, m *workflowmodel.Model, defaultBranch string, prs []workflowmodel.MergedPR) (map[int]*stageengine.PostMergeFacts, error)
	// WorkflowRepoFile fetches one default-branch file (a written process
	// spec) for POST /api/workflows/ingest/spec {repo, path}. Nil disables
	// repo-path spec ingest.
	WorkflowRepoFile func(ctx context.Context, repo, path string) (string, error)
	// WorkflowProvisionLabels creates (or recolours) one bound repository's
	// stage and model labels now, for PUT /api/workflows/enabled turning
	// derivation on. Nil leaves provisioning to the next sweep pass.
	WorkflowProvisionLabels func(ctx context.Context, repo string) error
	// WorkflowDispatchPrepare prepares the owner's "Send to <profile>" for
	// POST /api/workflows/dispatch (cncf/techdocs#395): reads the item,
	// resolves its model state, the agent and the agent claim, and renders
	// the prompt. Nil answers 503.
	WorkflowDispatchPrepare workflowDispatchPrepareFunc
	// WorkflowDispatchHandoffs lists the hand-offs an agent declined or did
	// not act on and whose item still waits in that state
	// (hivecommons/hive#18749), for the workflow row on Settings → Repos
	// and the item's Activity Monitor row. Nil lists none.
	WorkflowDispatchHandoffs func() []WorkflowDispatchHandoff
	// WorkflowEmitChecks proposes a newly bound model's declared checks to
	// the repository as .hive/workflows/checks.yml through the checks PR
	// (hivecommons/hive#18355), for PUT /api/workflows/bindings. Nil leaves
	// the file unemitted.
	WorkflowEmitChecks func(ctx context.Context, repo string, m *workflowmodel.Model) (checksfile.Result, error)
	// WorkflowClusterRunner runs kubectl for POST /api/workflows/ingest/cluster
	// (RFC #17620 phase 6). Nil means no kube access is configured on this
	// spoke and the route answers 422.
	WorkflowClusterRunner cluster.Runner
	// WorkflowSpecLLM is the reviewer-gateway turn behind the optional LLM
	// refinement of POST /api/workflows/ingest/spec. It is the only LLM use
	// in the workflow-model stack; nil or an unconfigured gateway disables
	// it and the route reports spec.llm=false in capabilities.
	WorkflowSpecLLM delegatedecision.TurnRunner
	// AgentMgr is the agent runtime (hivecommons/hive#13536). The dashboard
	// programs against the crux.Runtime surface, not *agent.Manager; tests that
	// need manager-only seams unwrap it with agentManager.
	AgentMgr crux.Runtime
	// AgentLiveness reports whether a hive agent is still there, for the
	// claim liveness reaper (claims_reaper.go). "Still there" follows the
	// reaper's contract, not the process table: running, idle between kicks
	// (a sandboxed agent has no process while it waits) and paused all count
	// as alive; only stopped, failed and not-defined are gone. A KindAgent
	// claim names its agent in HolderID and has no socket behind it, so the
	// agent's state is the only proof its holder still exists. A wiring that
	// answered "running RIGHT NOW" instead would reintroduce the defect this
	// seam was cut for (#25097: reaping an agent between kicks). Nil falls
	// back to AgentMgr.GetStatusFast; with neither, agent claims are left to
	// their own TTL (unknown is not a verdict), which is also the safe
	// default for a hive that runs no agent runtime.
	AgentLiveness func(name string) bool
	// TaskMCPActiveLaunches is the optional narrow dashboard seam for the
	// manager's active hub-launched agent scopes. Nil falls back to AgentMgr.
	TaskMCPActiveLaunches func() []taskmcp.LaunchScope
	Governor              *governor.Governor
	GHClient              *ghpkg.Client
	GHAppAuth             *ghpkg.AppAuth
	// PRNoticeStore returns the durable operator-notice store the delivery
	// engine owns, for the PR notification preference and follow routes
	// (hivecommons/hive#25216). A func, not a pointer: the engine is built
	// after the dashboard's dependencies are assembled, and a config reload
	// rewrites it. Nil, or a nil return, answers those routes 503.
	PRNoticeStore func() *prnotice.Store
	// Sessions is the interactive-session runtime behind /api/sessions
	// (dashboard.sessions.enabled). Nil keeps the feature unavailable.
	Sessions SessionRuntime
	// CruxRuntimeHealth reports the agent runtime's reachability for
	// /api/health (hivecommons/hive#14138 stage 4) and, once an outage has
	// outlived the readiness grace window, for /api/readyz
	// (hivecommons/hive#28024). nil (in-process, or a test without a runtime)
	// leaves the field out of the body and readiness unchanged.
	CruxRuntimeHealth func() CruxRuntimeHealth
	// MutationLedgerStats reports the mutation claim ledger's load for
	// /api/health (hivecommons/hive#26208). nil, or a nil answer (the
	// boundary is not wired), leaves the block out of the body.
	MutationLedgerStats func() any
	// KickOutcomes is the durable per-kick outcome record behind
	// GET /api/kick-outcomes (hivecommons/hive#18916). Nil answers 503.
	KickOutcomes KickOutcomeSource
	// ContributeIssueGate reads and classifies a live issue on its own forge.
	ContributeIssueGate func(ctx context.Context, repo string, number int) (ghpkg.IssueAssignGate, error)
	// ForgejoHiveLogin resolves the hive's own Forgejo login for repo through
	// the forgejo login binding (GET /user with the hive's token, #20059). A
	// Forgejo contributor credential acting as that login is refused. Nil
	// falls back to the forgejo login setting; with neither, no credential is handed out.
	ForgejoHiveLogin func(ctx context.Context, repo string) (string, error)
	// ForgejoContributorCheck verifies a Forgejo contributor credential's
	// identity and scope before it is handed out (the composition root wires
	// forge.VerifyForgejoContributorCredential). Nil refuses every Forgejo
	// contributor credential.
	ForgejoContributorCheck func(context.Context, ForgejoContributorCredentialCheck) error
	RepoHoldForge           func(repo string) RepoHoldForge
	// GHTokenScopes is the boot-time PAT scope probe result (see
	// ghpkg.CheckTokenScopes). It is set only on the token-auth path; the App
	// path leaves it at ScopeStatusSkipped because Apps carry permissions, not
	// OAuth scopes. github_auth reports it as a DETAIL on an otherwise-passing
	// check: a narrow token still authenticates, so failing the check would
	// misreport the fault — what is broken is a capability, not the auth.
	GHTokenScopes ghpkg.ScopeResult
	// StageEngineStatus reports the ADR-0025 central stage engine's mode and
	// counters for /api/status.stageEngine. nil leaves the block out of
	// /api/status.
	StageEngineStatus func() stageengine.Status
	// ReviewerAutoscaleStatus reports the reviewer-lane autoscaler
	// (hivecommons/hive#14685) for /api/status.reviewerAutoscale. nil, or a
	// Status with Enabled=false, leaves the block out.
	ReviewerAutoscaleStatus func() autoscale.Status
	// ScannerAutoscaleStatus reports the scanner-lane autoscaler
	// (hivecommons/hive#21236) for /api/status.scannerAutoscale. nil, or a
	// Status with Enabled=false, leaves the block out.
	ScannerAutoscaleStatus func() autoscale.Status
	Tokens                 *tokens.Collector
	Knowledge              *knowledge.KnowledgeAPI
	Nous                   *NousState
	Scheduler              SchedulerControl
	MetricsCollector       *MetricsCollector
	// KnowledgePrimer builds, publishes and reports the scheduler's kick
	// primer — the one thing knowledge.enabled actually gates (#9231). Nil
	// (bare test deps) means the toggle can only persist the flag, so it
	// answers restart_required.
	KnowledgePrimer KnowledgePrimerControl
	// KnowledgeConnectors is the running connector syncer; nil when none is
	// wired. Read it through Server.knowledgeConnectors: a dashboard edit
	// can replace it at runtime (#18091).
	KnowledgeConnectors KnowledgeConnectorRuntime
	// ReloadKnowledgeConnectors applies a saved knowledge.connectors list to
	// the running hive without a restart (#18091): it builds the syncer when
	// none is running, else reconfigures it in place. It returns the runtime
	// to serve, nil when none is needed. Nil (bare test deps) keeps the
	// pre-#18091 behaviour where a new connector needs a restart.
	ReloadKnowledgeConnectors func(entries []config.KnowledgeConnector) (KnowledgeConnectorRuntime, error)
	// KnowledgePublish is the running knowledge.publish mirror; nil when
	// publishing is not configured or failed to start.
	KnowledgePublish KnowledgePublishRuntime
	// Inbox is the voice-source triage service; nil when no voice
	// connector is configured.
	Inbox *inbox.Service
	// RotationMgr is the provider-rotation headroom reporter (RFC #3958). Nil
	// when rotation is disabled; the headroom endpoint then reports
	// enabled=false.
	RotationMgr rotation.HeadroomReporter
	// HeadroomPublisher is the publish-only headroom source used when rotation
	// is disabled but contributor quota readings are still being probed.
	HeadroomPublisher rotation.HeadroomReporter
	// FleetStats is the spoke's fleet-stat contribution collector (PRs
	// merged/rejected over the trailing 90-day window, cached, refreshed on a
	// 30-minute timer). The ACMM advisor derives its baseline merge-success
	// rate from this cache (#3972), so wiring the SAME collector the heartbeat
	// already uses keeps the advisor read-only and adds zero GitHub traffic.
	// Nil is safe: Snapshot() on a nil collector reports ready=false and the
	// advisor leaves the signal at its conservative zero.
	FleetStats *collect.FleetStatsCollector
	Activity   *collect.ActivityCollector
	// RepoCost caches the /api/repo-cost interval join on a ticker (see
	// repo_cost_collector.go), mirroring Activity's caching of
	// /api/repo-activity. Nil is safe: handleRepoCost falls back to computing
	// inline (used by tests that construct a bare Dependencies).
	RepoCost *collect.RepoCostCollector
	// LaunchCost caches the /api/launch-cost join (#12128). Nil is safe:
	// handleLaunchCost falls back to computing inline from Tokens.
	LaunchCost      *collect.LaunchCostCollector
	BeadSynthesizer *knowledge.BeadSynthesizer
	BeadStores      map[string]*beads.Store
	// ChatResponder handles dashboard Hive Chat free-text messages that are
	// not satisfied by local deterministic intents. Nil means no responder is
	// configured, so /api/chat must return a visible unavailable message rather
	// than leaving the browser waiting.
	ChatResponder func(ctx context.Context, query string, history []any) (string, error)
	// DelegateDecider runs the owner-delegate decider turn behind "Let hive
	// decide" for items the rules leave at the reversible default
	// (decisions.delegate.llm.enabled). Nil keeps the rules-first decider
	// alone.
	DelegateDecider delegatedecision.TurnRunner
	// ChatGrounder runs the read-only grounding turn behind Hive Chat's
	// grounded answers (chat.grounded_answers.enabled, api_chat_grounded.go):
	// the question plus a compact hive-state snapshot in, the answer out.
	// Nil means no inference backend is wired, so chat falls back to the
	// deterministic handlers / command usage.
	ChatGrounder delegatedecision.TurnRunner
	// BeadStoreLoadFailures counts configured bead stores that failed to open at
	// startup and were therefore LEFT OUT of BeadStores entirely. The dependency
	// admission gate (contribute_admission_deps.go) needs this because it cannot
	// otherwise tell a hive with three stores from a hive with four where one
	// would not load: the map looks identical, so a dependent whose blocking bead
	// lived in the dropped store reads as "declared nothing" and is admitted.
	// Only the producer knows a store is missing, so only the producer can say so.
	BeadStoreLoadFailures int
	Logger                *slog.Logger
	AuditLedger           *mutation.Ledger
	AuditJournal          *mutation.Journal
	AuditProofs           *proof.Store
	AuditPublisher        convergenceaudit.FindingPublisher
	AuditPublisherFunc    func() convergenceaudit.FindingPublisher
	AuditOutcomes         *outcome.Ledger
	AuditOutcomesFunc     func() *outcome.Ledger
	Ctx                   context.Context
	RefreshFunc           func()
	PersistFunc           func()
	SkipReloadFunc        func()
	ReInitFunc            func()
	EnumerateFunc         func()
	// OnACMMLevelChanged is called after an in-process runtime level change
	// has been persisted/applied. Nil means no live component needs to react.
	OnACMMLevelChanged func(prev, next int)
	// IoscanConfigApplied is called after PUT /api/config/governor/security
	// has changed an ioscan setting, so the owner of the scheduler can rebuild
	// the semantic classifier from the new values without a restart. Nil means
	// nothing caches.
	IoscanConfigApplied func()
	// ReviewConfigApplied is called after PUT /api/config/review has mutated
	// Config.Review, so the owner of any component that caches review
	// settings at boot (the GitHub client's revise allowlist and perspective
	// set, and the review-thread reconciler's classification.review_bots,
	// whose min_priority the same PUT edits) can push the new values into
	// it. Nil means nothing caches.
	ReviewConfigApplied func(config.ReviewConfig)
	// ChannelsConfigApplied is called after PUT /api/config/channels has
	// mutated the inbound-trigger sections (github.mentions, github.actions,
	// escalation sinks), so the mention poller can start or stop and the
	// escalation dispatcher can rebuild its sinks without a restart. Nil
	// means nothing hot-reloads; the tab then shows the restart note.
	ChannelsConfigApplied func()
	// ApplyReferenceRepos is called by PUT /api/config/reference-repos with
	// the validated list BEFORE it is stored: it verifies each write-mode
	// entry's credential the way boot does and installs the result on the
	// GitHub proxy, so the allow-list changes without a restart. A non-nil
	// error refuses the edit with that message and nothing changes. Nil (no
	// proxy, most tests) skips the check, matching boot, which only verifies
	// credentials when a proxy is wired (hivecommons/hive#18136).
	ApplyReferenceRepos func(ctx context.Context, refs []config.ReferenceRepo) error
	// RemergeDerivedReferenceRepos is called after PUT /api/config/reference-repos
	// has persisted the hand-written list: it puts the derived entries of the
	// last pass (hivecommons/hive#18139) back into Config.Project.ReferenceRepos
	// in memory, as the config reload hook does, so the kick and /api/status
	// keep showing them. Nil (no deriver, most tests) leaves the list as saved.
	RemergeDerivedReferenceRepos func()
	// OwnerIdentity is the store behind /api/github-owner-identity
	// (hivecommons/hive#18197): the hive owner's GitHub account, consented
	// once on this dashboard, that write-tier reference repos are written as.
	// Nil (most tests, a hive without a secrets dir) answers 503 on those
	// routes.
	OwnerIdentity *ghpkg.OwnerIdentityStore
	// OwnerIdentityChanged is called after the owner connects, reconnects or
	// disconnects their account, so the reference-repo policies re-resolve
	// without a restart. Nil skips.
	OwnerIdentityChanged func()
	// VerifyGitHubToken checks a candidate PAT for PUT /api/github-token
	// (hivecommons/hive#19633) against the configured api_url before anything
	// changes: GET /user, read access to every project repo, and the boot
	// scope check for the current ACMM level. It returns the token's login,
	// or an error that names the failed step (never token material). Nil
	// answers 503 on that route.
	VerifyGitHubToken func(ctx context.Context, token string) (login string, err error)
	// ApplyGitHubToken is called after a verified PAT has been persisted: it
	// builds a PAT client for it and adopts it the way a config reload does
	// (adoptGitHubClient, then the agent token refresh), so agents and relays
	// use the new token without a restart. Nil answers 503 on that route.
	ApplyGitHubToken func(token string)
	// RepoAgents holds the agent definitions discovered under managed repos'
	// .hive/agents/ that wait for an owner's approval (hivecommons/hive#18491).
	// Nil (most tests, a hive without a GitHub client) reports the feature
	// off on GET /api/agents/discovered and answers 503 on its mutations.
	RepoAgents *repoagents.Discoverer
	// CheckRemoteWriteIdentity is called by
	// PUT /api/config/reference-repos/write-identity with the requested
	// project.remote_write_identity BEFORE it is stored: it resolves the
	// hand-written reference repos under that setting the way boot does, so a
	// value that would stop the next boot with exit 22 is refused with that
	// message (hivecommons/hive#18516). Nil (no proxy, most tests) skips.
	CheckRemoteWriteIdentity func(ctx context.Context, setting string) error
	// RemoteWriteIdentityChanged is called after that PUT has persisted the
	// setting: it re-resolves the reference repos so the proxy, the kick and
	// /api/status use the new identity at once. Nil skips.
	RemoteWriteIdentityChanged func()
	// RescanReposFunc re-enumerates every watched repository's open issues
	// and pull requests against the forge, enriches PR CI status, applies the
	// duplicate-PR claim guard and republishes the dashboard status snapshot
	// — the read-only half of the governor eval cycle, with none of its side
	// effects (no mode change, no agent kicks, no advisory posting). It backs
	// the REPOSITORIES "Rescan" button, which must be safe to press at any
	// time. Nil (the shape most tests construct) makes POST /api/repos/rescan
	// answer 503 rather than pretending to have scanned.
	RescanReposFunc   func(ctx context.Context) (*ghpkg.ActionableResult, error)
	AdvisoryResetFunc func(newPrimaryRepo string)
	ReinitGitHubFunc  func(appID, installationID int64, keyFile string) error
	// ResolveAppKeyFileFunc resolves which App private key the process would
	// actually sign with, given the configured key_file and app_id — the SAME
	// resolution the boot and heartbeat-apply paths use (config value, then
	// $GH_APP_KEY_FILE, then the per-app-id delivered file, then the generic
	// fallbacks). Hub-delivered keys deliberately leave key_file empty, so any
	// handler that gates on the raw config value alone dead-ends on exactly the
	// fleet-standard hosted-spoke configuration (#2459).
	ResolveAppKeyFileFunc func(configured string, appID int64) string
	// IssueClaimed reports whether an open PR — hive-authored OR from an
	// external contributor — already claims to fix the given issue
	// (kubestellar/hive#3768). It is backed by the governor's duplicate-PR
	// claim ledger, which parses `Fixes #N` / `Closes #N` references (a
	// branch-name heuristic, and since #3980 non-closing `Refs #N` references
	// as weak claims) out of every open PR each eval cycle and persists them
	// across restarts. The contribute selectTask consults it so an issue with a
	// fix already in flight is never offered to another contributor — including
	// one whose PR deliberately did not claim to close it.
	// repo is tried in the same spelling the ledger keys on (the config repo
	// form); a nil func means "no claim data" and disables the check.
	IssueClaimed func(repo string, number int) (ghpkg.IssueClaim, bool)
	// IssueStateLabels reads one issue's CURRENT labels and whether it is
	// still open, for the release rule that must not act on a stale
	// enumeration (hivecommons/hive#24247). A PR-held claim is released only
	// when the issue closed or every covering PR merged and the issue is not
	// hive/partially-addressed, so the sweep needs the labels as they are
	// now. ok=false means the read failed or no client is wired: unknown is
	// not a verdict, and the claim is kept. Nil disables the release sweep
	// (claims then run to their own TTL).
	IssueStateLabels func(repo string, number int) (labels []string, open, ok bool)
	// IssueReopenedAt reports the post-merge reopen instant that voided the
	// merged PR claim on (repo, number), if any (hivecommons/hive#24084).
	// Used as a restart/crash-window backstop so a persisted completion
	// cooldown from before the reopen cannot survive across a hub restart.
	IssueReopenedAt func(repo string, number int) (time.Time, bool)
	// OpenPRLinkingIssue is the live companion to IssueClaimed
	// (hivecommons/hive#14799): it asks the forge — one cached open-PR
	// listing per repo per sweep — whether an OPEN pull request already
	// links the issue with a closing keyword, labels the issue
	// `has-open-pr` and logs the refusal. The ledger IssueClaimed reads is
	// refreshed by the eval cycle, so a PR a person opened by hand stayed
	// invisible to the contribute lane until the next scan and the issue was
	// dispatched again in that window. labels are the issue's current labels
	// so the label write is idempotent. Nil disables the live check; the
	// client honours the scanner open-PR switch itself.
	OpenPRLinkingIssue func(repo string, number int, labels []string) (ghpkg.OpenPRLink, bool)
	// ContributorHold asks the forge whether the contributor lane must hold
	// off an issue for a reason that lives on GitHub rather than in the
	// enumerated envelope: today the owner grace window
	// (governor.claims.contributor_grace_s, hivecommons/hive#18898), an issue
	// an owner, maintainer or this hive filed moments ago. createdAt is the
	// enumerated issue's creation time so the hook can answer "" for an old
	// issue without a forge read. A non-empty return is the refusal reason.
	// Nil disables the check.
	ContributorHold func(repo string, number int, createdAt time.Time) string

	// Watsonx / OpenRouter are the LLM-provider gateway views (#5565 slice 3):
	// narrow consumer-defined interfaces over pkg/watsonx and pkg/openrouter,
	// with concrete adapters constructed in cmd/hive. Nil is safe — the
	// affected routes then answer with explicit errors instead of panicking.
	Watsonx    WatsonxGateway
	OpenRouter OpenRouterGateway
	// NewLinearAgent constructs the Linear agent service bundle
	// (pkg/linearagent) behind the LinearAgentGateway interface; the dashboard
	// calls it lazily, once, passing its kick/session-agent callbacks. Nil
	// means Linear integration is unavailable (bare test servers).
	NewLinearAgent func(LinearAgentPorts) LinearAgentGateway
	// MentionWebhook is the public GitHub mention webhook accelerator. It is
	// HMAC-verified by pkg/mention and only triggers a poll cycle.
	MentionWebhook http.Handler
	// MentionEvent receives every delivery to the main GitHub App webhook
	// that passed signature verification and names a managed repo, so one
	// App webhook also drives the mention pipeline (hivecommons/hive#21459).
	// It reports whether a mention poll was scheduled. Never called with an
	// unverified payload. Nil installs no receiver.
	MentionEvent func(event string, body []byte) bool
	// MentionStore is shared by GitHub mention polling and Actions dispatch so
	// run_id/run_attempt dedupe is transport-independent.
	MentionStore *mention.Store
	// ActionDispatch hooks let tests drive the Actions dispatch endpoint without
	// constructing a full agent manager. Production leaves them nil.
	ActionDispatchKick   func(agentName, message, source string) error
	ActionDispatchAgents func() []mention.AgentInfo
	ActionsJWKSFetcher   func(ctx context.Context, url string) ([]byte, error)
	ActionsClock         func() time.Time
	DashboardChatSubmit  func(user, role, text string) (uint64, error)
	DashboardChatPoll    func(since uint64) ChatPoll
	// LinearStoredViewerID reports the persisted Linear install's viewer id
	// ("" when none) plus the store path, for the assigned_only validation
	// message. Nil disables the check's install probe.
	LinearStoredViewerID func() (viewerID, storePath string)

	// ApprovalDesk is the single tool-approval decision point (RFC #4000). Nil
	// when `tool_approval.enabled` is false — the default — in which case every
	// legacy gate stays authoritative and the Approvals panel renders as "not
	// enabled". Never construct a desk here as a fallback: a nil desk IS the
	// signal that the feature is off.
	ApprovalDesk *toolapprove.Desk
	// ApprovalInbox is the durable operator-lane queue backing the desk. Nil
	// exactly when ApprovalDesk is nil (both come from toolapprove.DeskFromConfig).
	ApprovalInbox *toolapprove.Inbox
	// RecordIssueClaim writes one claim into the same ledger IssueClaimed
	// reads (hivecommons/hive#7871). The contribute hub calls it after
	// verifying, against GitHub, that a PR or commit a no_work_needed verdict
	// cited really does settle the issue — so a fix that landed WITHOUT
	// referencing the issue suppresses it the same way a referencing PR would.
	// A nil func disables recording; verdicts are still honoured by the
	// hub's own (activity-voidable) verdict ledger exactly as before.
	RecordIssueClaim func(ghpkg.IssueClaim) error
	// IssueChurn reports how many pull requests the same ledger has observed
	// against an issue and how they ended (hivecommons/hive#7995). The
	// contribute admission path consults it so an issue that has already
	// absorbed several merged or abandoned PRs without settling is withheld
	// for a maintainer instead of being offered for another cycle of the same.
	// repo is tried in the same spellings as IssueClaimed; a nil func means
	// "no churn data" and disables the guard.
	IssueChurn func(repo string, number int) (ghpkg.IssueChurn, bool)
	// IsRFC reports an RFC issue by title and labels, and RFCTitles lists the
	// RFC issues the hive watches by "owner/name#number"
	// (hivecommons/hive#28299). With both nil the work flow chart offers no
	// RFC filter.
	IsRFC     func(title string, labels []string) bool
	RFCTitles func() map[string]string
	// IssueClaims is the worker-claim ledger (hivecommons/hive#8380): who is
	// actively working an issue right now — a human session, a hub-kicked
	// agent, a relay contributor, or an external author — ranked so a higher
	// kind takes the issue over and the displaced holder is told to stop.
	// Distinct from IssueClaimed (open-PR claims, rebuilt each scan). Nil
	// disables recording, enforcement and the /api/claims routes.
	IssueClaims *claims.Ledger
	HookFire    func(context.Context, hooks.Payload)
	CELTrigger  func(context.Context, celtrigger.NormalizedEvent, string)
	// RunBurndown optionally projects cheap convergence progress for one run
	// detail page. It is intentionally absent from the list path; sources may
	// need to inspect a graph or in-memory campaign state for the requested key.
	RunBurndown func(context.Context, string) (*RunBurndown, error)
	// RunFanout optionally fans an approved multi-repo plan out into
	// implementation waves. Nil is the default/off state.
	RunFanout func(context.Context, string, []string) ([]string, error)
	// WavefrontComplete records a completed Wavefront run-stage item. Nil means
	// wavefront completion is not wired.
	WavefrontComplete func(context.Context, string, string, string, time.Time) error
	// WavefrontUnknown records a stale in-flight Wavefront item whose owner did
	// not return after a restart/crash. Nil means unknown transitions are off.
	WavefrontUnknown func(context.Context, string, string, time.Time) error
	// ExternalExec reports which external-execution engines are compiled
	// into this binary (#8361). cmd/hive backs it with the extwork registry;
	// nil means none, and the Features panel says so.
	ExternalExec ExternalExecution
	// QuestionAutoclose is the live question auto-close schedule (#9584),
	// read only by GET /api/config/governor/question-autoclose/schedule;
	// every write to governor.question_autoclose goes through Config like
	// any other setting. cmd/hive adapts questionclose.Manager to this
	// consumer-defined interface so pkg/dashboard does not import it. Nil in
	// bare test Dependencies.
	QuestionAutoclose QuestionAutocloseSchedule

	// ReviewEvents queues webhook-triggered review dispatch
	// (hivecommons/hive#11091). Nil leaves reviews on the cadence path.
	ReviewEvents *eventdispatch.Dispatcher
	// WebhookWake asks the governor loop for an early, debounced eval cycle
	// after a verified GitHub webhook invalidated cached PR or issue state.
	// reason names the delivery ("pull_request_review org/repo#12"). Nil
	// leaves invalidated items waiting for the next cadence tick.
	WebhookWake func(reason string)
	// SweepNudge asks the automerge lanes for an early pass over one PR
	// (repo is "owner/name"). The operator row actions that leave a
	// durable mark for the sweep (Adopt now) call it so the pass runs now
	// rather than on cadence. Nil leaves the mark for the next sweep.
	SweepNudge func(repo string, number int)
	// BasePreparation reads durable preparation tickets, never merge readiness.
	BasePreparation func(repo, base string) (automerge.BasePreparationSnapshot, error)
	// MergeTrainStacks lists the durable merge-train stack ledgers
	// (hivecommons/hive#26342): one per repository and base that has a stack,
	// with the refs being tested and the running totals. Read-only, like
	// BasePreparation. Nil means no reader (bare test Dependencies); the
	// tracker then reports no stacks.
	MergeTrainStacks func() ([]automerge.MergeTrainStackLedger, error)
	// ApplyWebhookItems hands the targeted re-reads a webhook delivery
	// caused (webhook_tracker_refresh.go) to the governor so its cached
	// actionable snapshot is patched for those items only; the wake cycle
	// then plans from the patched snapshot without re-listing. Nil leaves
	// the governor's snapshot to the reconcile pass.
	ApplyWebhookItems func(snaps []ghpkg.WebhookItemSnapshot)
	// WithNewerPRs returns the given listing with the pull requests webhook
	// deliveries have re-read since (github.WithNewerPRs), so the review queue
	// does not wait for the evaluation cycle to end. Nil serves the last
	// cycle's listing.
	WithNewerPRs func(last *ghpkg.ActionableResult) *ghpkg.ActionableResult
	// WebhookDelivery receives every verified GitHub delivery for a managed
	// repo after the PR caches applied it: the forgestate cache patches the
	// named item and the automerge lanes schedule a pass for the affected
	// PRs (hivecommons/hive#13377). nil installs no receiver.
	WebhookDelivery func(event, deliveryID string, payload []byte, res ghpkg.WebhookEventResult)
	// EvalLoop reports the governor loop's live pacing (poll vs webhook mode
	// and the last early wake) for /api/status. Nil omits the fields.
	EvalLoop func() EvalLoopStatus
	// SentinelPREvent evaluates one PR with the sentinel after a verified
	// `pull_request` opened/synchronize/reopened delivery named it (#13379);
	// repo is the configured slug. It must not block the webhook response.
	// Nil leaves PRs to the sentinel's reconcile cadence.
	SentinelPREvent func(repo string, number int)
	// ClankerPREvent evaluates one PR with the clanker-requested policy after
	// a verified `pull_request` opened/reopened delivery named it
	// (hivecommons/hive#23935); repo is the repository slug and sender the
	// delivery actor. It must not block the webhook response and reports
	// whether the PR was queued (false: already pending or queue full). Nil
	// leaves PRs to the governor poll's backstop.
	ClankerPREvent func(repo string, number int, event, sender string) bool
	// CIFailureKick reacts to one webhook CI-failure signal on a
	// hive-authored PR: attributes it to the owning agent and, when the
	// agent is enabled, unpaused, governor-eligible and outside the per-head
	// cooldown, kicks it now with the fix-before-new section. It must not
	// block the webhook response. Nil leaves the signal to the sweep.
	CIFailureKick func(sig ghpkg.CIFailureSignal) CIFailureKickOutcome
	// ProjectsV2ItemEvent applies a verified `projects_v2_item` delivery to
	// the GitHub Projects work source cache as a targeted patch (#13379).
	// These deliveries are organization-scoped and carry no repository. Nil
	// leaves the project list to its reconcile cadence.
	ProjectsV2ItemEvent func(payload []byte) WebhookPatchOutcome
	// ReloadConfigFromDiskFunc replaces the in-memory config with what is on
	// disk. The settings write guard calls it after a save that did not
	// land, so the next read shows the stored value rather than the one that
	// was asked for (#27678). Nil means nothing is reloaded.
	ReloadConfigFromDiskFunc func() error
	// settingsWrite is the settings write guard's record of the guarded
	// requests in flight (settings_write_guard.go), made on first use. A
	// pointer, so a copied Dependencies shares it and copies no lock.
	settingsWrite *settingsWriteRuntime
}

// WebhookPatchOutcome is what a targeted webhook patch did, for the
// delivery response and the log line.
type WebhookPatchOutcome struct {
	Applied bool   `json:"applied"`
	Detail  string `json:"detail,omitempty"`
}

// EvalLoopStatus is the governor loop's pacing block served by /api/status:
// Mode is "webhook" while healthy GitHub webhooks stretch the base tick to
// governor.eval_interval_webhook_s and "poll" otherwise; LastWakeReason and
// LastWakeAt name the most recent webhook-triggered early cycle.
type EvalLoopStatus struct {
	Mode      string `json:"evalMode"`
	IntervalS int    `json:"evalIntervalS,omitempty"`
	// ListingStartedAt is when the last listing cycle started and ListingGap
	// the time between the last two starts (zero before the second). Read by
	// the tracker's freshness limits, not served.
	ListingStartedAt time.Time     `json:"-"`
	ListingGap       time.Duration `json:"-"`
	LastWakeReason   string        `json:"lastWakeReason,omitempty"`
	LastWakeAt       *time.Time    `json:"lastWakeAt,omitempty"`
	WebhookWakes     int           `json:"webhookWakes,omitempty"`
	// CachedCycles counts eval cycles that planned from the cached snapshot
	// (webhook and re-kick wakes) instead of re-listing; WebhookPatches
	// counts items webhook re-reads upserted into that snapshot.
	CachedCycles   int `json:"cachedCycles,omitempty"`
	WebhookPatches int `json:"webhookPatches,omitempty"`
	// APIBudgetPacing is the API budget pacing state
	// (governor.api_budget_pacing): whether the loop interval is being
	// stretched to make the GitHub budget last until the reset, by how much,
	// and why. IntervalS above is already the paced interval.
	APIBudgetPacing *ghpkg.APIBudgetPacing `json:"api_budget_pacing,omitempty"`
}

// NousScopeRepo is the only experiment scope the Experiment Lab supports.
// Governor-scope experiments are out of scope for the lab.
const NousScopeRepo = "repo"

type NousState struct {
	Mode string `json:"mode"`
	// Scope is always NousScopeRepo; it is kept as a field for state
	// compatibility with the experiment loop's status publishing.
	Scope        string                   `json:"scope"`
	Phase        string                   `json:"phase"`
	Status       map[string]interface{}   `json:"status"`
	Ledger       []map[string]interface{} `json:"ledger"`
	Principles   []NousPrinciple          `json:"principles"`
	Config       map[string]interface{}   `json:"config"`
	GatePending  map[string]interface{}   `json:"gate_pending,omitempty"`
	GateResponse map[string]interface{}   `json:"gate_response,omitempty"`
	SnapshotDir  string                   `json:"-"`
	// PersistPanel, when set, receives the operator-set panel state (Mode,
	// Scope, Config) after every mutating /api/nous call so it survives a
	// restart (#11694); cmd/hive wires it to pkg/nousstore. Nil keeps the
	// pre-#11694 in-memory-only behaviour.
	PersistPanel func(NousPanelSnapshot) error `json:"-"`
	// GateStore, when set, is the durable gate protocol store (#11696):
	// GatePending mirrors its pending gate and gate decisions are recorded
	// through it. Nil keeps the pre-#11696 in-memory-only behaviour.
	GateStore NousGateStore `json:"-"`
	// GateNotify, when set, is called once per newly pending gate id with
	// a title and message (cmd/hive wires the notifier). Nil disables pings.
	GateNotify func(title, message string) `json:"-"`
	// GateLogger receives gate protocol warnings; nil silences them.
	GateLogger *slog.Logger `json:"-"`
	// KnowledgeStore, when set, serves the ledger and principles live
	// (#11697): the read handlers refresh Ledger/Principles from it on
	// every request. Nil keeps the boot-snapshot behaviour.
	KnowledgeStore NousKnowledgeStore `json:"-"`
	// Verdict is the campaign's final recommendation, nil until there is
	// one (#11699). It is served inside /api/nous/status as "verdict" and
	// is never acted on automatically; see POST /api/nous/promote.
	Verdict *NousVerdict `json:"verdict,omitempty"`
	// Promotions are the owner promotions recorded so far (all campaigns).
	Promotions []NousPromotion `json:"promotions,omitempty"`
	// VerdictStore, when set, serves Verdict live (cmd/hive wires the
	// engine's Verdict face). Nil leaves Verdict as set in memory.
	VerdictStore NousVerdictStore `json:"-"`
	// PromotionStore, when set, is the durable promotion record (#11699);
	// Promotions mirrors it. Nil keeps promotions in memory only.
	PromotionStore NousPromotionStore `json:"-"`
	// ResetStore, when set, performs the on-disk part of POST
	// /api/nous/reset (RFC #11585); cmd/hive wires pkg/nousstore. Nil
	// answers the endpoint with 404.
	ResetStore NousResetStore `json:"-"`
	// ArtifactSync, when set, triggers one immediate pass of the optional
	// GitHub artifact mirror (#11701) and returns its result for the
	// response body; cmd/hive wires it to pkg/nousartifacts only when
	// nous.artifact_repo is configured. Nil means the mirror is disabled
	// and POST /api/nous/artifacts/sync answers 404.
	ArtifactSync func(ctx context.Context) (interface{}, error) `json:"-"`
	// Now is the clock for decision timestamps; nil means time.Now.
	// GovernorDir is where the external experiment loop writes ledger.json,
	// principles.json and its state (/var/run/nous/governor). Empty means
	// the loop's activity cannot be observed (#12541).
	GovernorDir string `json:"-"`
	// CampaignFile is the per-campaign baseline store (pkg/nous). Empty
	// means "<dir of SnapshotDir>/campaigns.json"; with no SnapshotDir
	// either, campaigns are disabled and the baseline is global.
	CampaignFile string `json:"-"`
	// Now is the clock for decision timestamps; nil means time.Now.
	Now func() time.Time `json:"-"`
	Mu  sync.Mutex       `json:"-"`

	gateNotifyMu     sync.Mutex
	lastNotifiedGate string

	stateOnce  sync.Once
	stateStore *hivestate.Store

	campaignOnce  sync.Once
	campaignStore *nous.Store
}

// NousPrinciple is one learned principle as served by GET /api/nous/principles.
// Type and Status follow the shared schema (NousPrincipleType*,
// NousPrincipleStatus*); Source is the writer's raw category, kept for
// provenance.
type NousPrinciple struct {
	ID         string  `json:"id"`
	Text       string  `json:"text"`
	Confidence float64 `json:"confidence"`
	Source     string  `json:"source"`
	Type       string  `json:"type"`
	Status     string  `json:"status"`
}

// NousBaselineTarget is how many hive-state snapshots a campaign's baseline
// needs: one every governor evaluation cycle (NousBaselinePerHour at the
// default 15-minute interval) for NousBaselineDays — 4 × 24 × 7 = 672, about
// one week of observations, so the baseline sees every weekday and weekend
// regime once.
const (
	NousBaselinePerHour = 4
	NousBaselineDays    = 7
	NousBaselineTarget  = NousBaselinePerHour * 24 * NousBaselineDays
)

// NousBaselineTargetExplainer is the plain-language meaning of
// NousBaselineTarget shown next to every "N / 672" in the Experiment Lab.
const NousBaselineTargetExplainer = "≈ 7 days of observations (4/hour)"

// NousPrinciplesExplainer says what the "Principles" tile counts and how the
// number grows (#12532): principles are not a prerequisite for starting an
// experiment, so a new lab legitimately shows 0.
const NousPrinciplesExplainer = "Principles are durable lessons the lab distils from judged experiments (principles.json). A new lab starts at 0 and the count grows as experiments conclude; none are needed to start an experiment."

// Per-campaign lifecycle stages (#12532). They are derived on every status
// read from the campaign's baseline, the lab mode and the experiment rows
// attributed to the campaign, so the card always says what happens next.
const (
	NousStageBaseline  = "baseline"  // collecting baseline snapshots
	NousStageReady     = "ready"     // baseline complete, no proposals yet
	NousStageProposed  = "proposed"  // a proposal awaits operator review
	NousStageRunning   = "running"   // an experiment is in flight
	NousStageConcluded = "concluded" // archived, or every experiment judged
	NousStagePaused    = "paused"
)

// NousActionGenerateProposals is the single primary card action offered
// when a campaign's baseline is complete but the lab is still in observe
// mode: it flips the trust-ladder mode to suggest so the experiment loop
// may design proposals for review.
const NousActionGenerateProposals = "generate_proposals"

// NousLoopIdleCycles is how many governor evaluation cycles may pass without
// any file write under NousState.GovernorDir before the Experiment Lab says
// the external experiment loop is not running on this hive (#12541). The
// hive designs no proposals itself, so a ready card in suggest/evolve mode
// would otherwise wait forever. 24 cycles is 2 h at the default 300 s
// interval.
const NousLoopIdleCycles = 24

// ExperimentLoopLastWrite returns the newest modification time of the files
// directly under GovernorDir — the directory the hive reads the external
// experiment loop's output from — or the zero time when nothing was ever
// written there.
func (ns *NousState) ExperimentLoopLastWrite() time.Time {
	var last time.Time
	if ns == nil || ns.GovernorDir == "" {
		return last
	}
	entries, err := os.ReadDir(ns.GovernorDir)
	if err != nil {
		return last
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if mt := info.ModTime(); mt.After(last) {
			last = mt
		}
	}
	return last.UTC()
}

// NousSnapshotRetention bounds the snapshots kept on disk: the newest
// 4x baseline target, so baseline_pct stays at 100 while old files go
// (hivecommons/hive#12030).
const NousSnapshotRetention = 4 * NousBaselineTarget

// NousBaselinePct reports baseline-collection progress as a percentage,
// bounded to 0..100. the count is bounded by NousSnapshotRetention, but "percent complete" should not (hivecommons/hive#10026).
func NousBaselinePct(count int) float64 {
	if count <= 0 {
		return 0
	}
	pct := float64(count) * 100 / NousBaselineTarget
	if pct > 100 {
		return 100
	}
	return pct
}

// NousSnapshot is one per-eval-cycle hive state record. The series now lives
// in pkg/hivestate (#12339); the alias keeps existing callers compiling.
type NousSnapshot = hivestate.Snapshot

// HiveState returns the hive state time series backed by SnapshotDir, or nil
// when no directory is configured. Collection is independent of Nous mode.
func (ns *NousState) HiveState() *hivestate.Store {
	if ns == nil || ns.SnapshotDir == "" {
		return nil
	}
	ns.stateOnce.Do(func() { ns.stateStore = hivestate.NewStore(ns.SnapshotDir) })
	return ns.stateStore
}

func (ns *NousState) RecordSnapshot(govState governor.State, actionable *ghpkg.ActionableResult, agentsKicked []string, agentStatuses map[string]*crux.Process, tokenSummary *tokens.AggregateSummary) error {
	store := ns.HiveState()
	if store == nil {
		return nil
	}

	snap := NousSnapshot{
		Timestamp:    time.Now().UTC().Format(time.RFC3339),
		Mode:         string(govState.Mode),
		QueueIssues:  govState.QueueIssues,
		QueuePRs:     govState.QueuePRs,
		QueueHold:    govState.QueueHold,
		AgentsKicked: agentsKicked,
		AgentStates:  make(map[string]string),
	}
	if actionable != nil {
		snap.SLAViolations = actionable.Issues.SLAViolations
	}
	for name, proc := range agentStatuses {
		snap.AgentStates[name] = string(proc.State)
	}
	if tokenSummary != nil {
		snap.TotalTokens = tokenSummary.TotalTokens
	}

	err := store.Record(snap)
	ns.refreshStatus()
	return err
}

func (ns *NousState) refreshStatus() {
	ns.Mu.Lock()
	defer ns.Mu.Unlock()

	count := 0
	if entries, err := os.ReadDir(ns.SnapshotDir); err == nil {
		count = len(entries) - pruneNousSnapshots(ns.SnapshotDir, entries, NousSnapshotRetention)
	}

	if count > 0 && ns.Phase == "collecting" {
		ns.Phase = "observing"
	}

	// snapshots/snapshotCount stay the whole observation history; the
	// baseline percentage is scoped to the active campaign (#12501).
	baselineCount := count
	if c, ok := ns.ActiveCampaign(); ok {
		baselineCount = ns.CampaignSnapshots(c)
	}
	ns.Status["snapshots"] = count
	ns.Status["snapshotCount"] = count
	ns.Status["baseline_pct"] = NousBaselinePct(baselineCount)
	ns.Status["baseline_target"] = NousBaselineTarget
	ns.Status["snapshotTarget"] = NousBaselineTarget
	ns.Status["phase"] = ns.Phase
	ns.Status["principleCount"] = len(ns.Principles)
}

// pruneNousSnapshots removes the oldest snapshot files beyond keep and
// returns how many were removed. entries is the name-sorted ReadDir listing;
// snapshot names are fixed-width unix milliseconds, so name order is age order.
func pruneNousSnapshots(dir string, entries []os.DirEntry, keep int) int {
	removed := 0
	for i := 0; i < len(entries)-keep; i++ {
		if entries[i].IsDir() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entries[i].Name())); err == nil {
			removed++
		}
	}
	return removed
}

type SchedulerControl interface {
	BuildAgentMessage(agentName string, issues []ghpkg.Issue, actionable *ghpkg.ActionableResult) string
	BuildAgentMessageFromLastActionable(agentName string) string
	// BuildAgentGuidanceForTask is the role's guidance without the resident
	// agent's work lists or session steps, for a contributor working one
	// assigned task in that role: knowledge primed from that issue, and the
	// AGENTS.md of the task's repository. It reads no queue, classifies
	// nothing and records no kick summary.
	BuildAgentGuidanceForTask(agentName string, task ghpkg.Issue) string
	FirstScanDone() bool
	DeferKickUntilFirstScan(agentName string, deliver func(msg string))
	GetLastActionable() *ghpkg.ActionableResult
	GetLaneDepths() map[string]int
	// ResolveTemplate / TemplateExists report kick_template provenance for
	// the prompt editor and the general-settings guard (#7390).
	ResolveTemplate(agentName string) scheduler.TemplateResolution
	TemplateExists(templateName string) (source string, ok bool)
	// ForContributor drops in-pod-only PR commands from a rendered kick
	// (#21713).
	ForContributor(kick string) string
	// ForContributorGuidance is ForContributor for a role-guidance prompt.
	ForContributorGuidance(kick string) string
}

// KnowledgePrimerStatus reports whether kicks are primed with knowledge
// (#9231). It is what the dashboard's knowledge "enabled" state means: the
// KnowledgeAPI object exists regardless of knowledge.enabled (the bead
// synthesizer and vault browsing need it), so its existence says nothing
// about whether any kick receives ${KNOWLEDGE}.
type KnowledgePrimerStatus struct {
	// Registered is true when the scheduler holds a primer, i.e. kicks
	// carry a knowledge section.
	Registered bool `json:"registered"`
	// Sources lists what the registered primer queries; empty when not
	// registered.
	Sources []knowledge.PrimerSource `json:"sources"`
	// RestartRequired is set when the running process cannot fully apply
	// knowledge.enabled live; RestartReason says what waits for a restart.
	RestartRequired bool   `json:"restart_required"`
	RestartReason   string `json:"restart_reason,omitempty"`
}

// KnowledgePrimerControl is implemented by the process that owns the
// scheduler and the connected knowledge stores (cmd/hive).
type KnowledgePrimerControl interface {
	// SetKnowledgePrimer builds a primer from the configured layers,
	// registers every connected store with it and publishes it to the
	// scheduler (enabled), or unregisters it (disabled).
	SetKnowledgePrimer(enabled bool) KnowledgePrimerStatus
	// KnowledgePrimerStatus reports the current primer registration.
	KnowledgePrimerStatus() KnowledgePrimerStatus
}

// ForgejoContributorCredentialCheck is what the hub asks the Forgejo
// contributor credential check about one freshly minted credential.
type ForgejoContributorCredentialCheck struct {
	// BaseURL is the Forgejo instance root the credential is for.
	BaseURL string
	// Token is the minted credential.
	Token string
	// Repo is the owner/repo it was minted for.
	Repo string
	// HiveLogin is the hive's own Forgejo login.
	HiveLogin string
	// ContributorLogin is the integration contributor_login.
	ContributorLogin string
	// ProbeRepos are repositories the credential must not be able to write.
	ProbeRepos []string
}
