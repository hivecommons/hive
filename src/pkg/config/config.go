package config

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/writeback"
)

// saveMu serializes all Config.Save() calls process-wide. Multiple goroutines
// persist config concurrently — the mutex-guarded pause callback, the async
// dashboard PersistFunc, the ACMM-level saver, HTTP mutation handlers. Each
// does yaml.Marshal(c) + write. Without serialization, two Save() calls race:
// the one that finishes writing LAST wins the file, and if it marshaled a
// staler snapshot (e.g. before a later pause committed to c.Agents), that
// pause is silently lost. Pausing 7 agents in quick succession reliably left
// only the last 1-2 on the PVC. Serializing every Save() closes the race.
//
// Releasing it after a successful write tells the after-save observer (see
// SetAfterSaveObserver), so every saver that takes it is covered without
// each one having to remember to.
var saveMu saveLock

// saveLock is saveMu's type: a mutex whose Unlock reports a config write
// that succeeded while it was held.
type saveLock struct {
	mu sync.Mutex
	// saved records a successful write since Lock; guarded by mu.
	saved bool
}

func (l *saveLock) Lock() { l.mu.Lock() }

// Unlock releases the lock, then runs the after-save observer if a write
// succeeded while it was held. The observer runs with the lock free, so it
// may read the config or save again.
func (l *saveLock) Unlock() {
	saved := l.saved
	l.saved = false
	l.mu.Unlock()
	if saved {
		notifyAfterSaveObserver()
	}
}

// saveSeq counts the config file writes this process has started. A reload
// that cannot be applied yet records it when it is parked; a different value
// when it is finally applied means some other saver rewrote hive.yaml from the
// pre-reload config in between (hivecommons/hive#17467).
var saveSeq atomic.Uint64

// SaveSeq reports the number of config file writes started by this process:
// every Config.Save, SetAgentPausedAndSave and ReconcilePausedAndSave that
// reached the write stage, from any goroutine.
func SaveSeq() uint64 { return saveSeq.Load() }

var (
	saveObserverMu sync.Mutex
	saveObserver   func()
)

// SetSaveObserver registers a callback invoked immediately before a valid
// Config.Save begins writing files. The main process uses this to arm the
// config watcher with SkipNext for every programmatic save, so the fsnotify
// event from the primary config write does not reload a stale snapshot over
// the already-correct in-memory config. Passing nil clears the observer.
func SetSaveObserver(fn func()) {
	saveObserverMu.Lock()
	defer saveObserverMu.Unlock()
	saveObserver = fn
}

func notifySaveObserver() {
	saveObserverMu.Lock()
	fn := saveObserver
	saveObserverMu.Unlock()
	if fn != nil {
		fn()
	}
}

var afterSaveObserver func() // guarded by saveObserverMu

// SetAfterSaveObserver registers a callback invoked after a config save has
// written the config and released the save lock, on the saving goroutine.
// Every saver serialized by the save lock reports here (Save and the
// SetXAndSave helpers), so an in-process change that was persisted reaches
// it whoever made it. A refused or failed save does not. The main process
// uses this to republish the copy of the config its background sweeps run
// on. Passing nil clears the observer.
func SetAfterSaveObserver(fn func()) {
	saveObserverMu.Lock()
	defer saveObserverMu.Unlock()
	afterSaveObserver = fn
}

func notifyAfterSaveObserver() {
	saveObserverMu.Lock()
	fn := afterSaveObserver
	saveObserverMu.Unlock()
	if fn != nil {
		fn()
	}
}

// dashboardAuthTokenFile is the mounted Secret key used by hosted spokes when
// the token is not injected as an env var. Tests redirect it to a hermetic path.
var dashboardAuthTokenFile = "/secrets/dashboard-token"

type Config struct {
	Project  ProjectConfig  `yaml:"project"`
	Policies PoliciesConfig `yaml:"policies"`
	// AgentRuntimeConfig groups the keys the agent runtime (Crux,
	// hivecommons/hive#13536) owns. It is inlined so the YAML shape is
	// unchanged: `agents:`, `backends:`, ... stay top-level.
	AgentRuntimeConfig `yaml:",inline"`
	Governor           GovernorConfig      `yaml:"governor"`
	GitHub             GitHubConfig        `yaml:"github"`
	GitLab             GitLabConfig        `yaml:"gitlab,omitempty"`
	Gitea              GiteaConfig         `yaml:"gitea,omitempty"`
	Forgejo            ForgejoConfig       `yaml:"forgejo,omitempty"`
	Notifications      NotificationsConfig `yaml:"notifications"`
	Dashboard          DashboardConfig     `yaml:"dashboard"`
	Data               DataConfig          `yaml:"data"`
	// Tokens groups token-accounting knobs (ADR-0027). Every block is off by
	// default; see TokensConfig.
	Tokens     TokensConfig     `yaml:"tokens,omitempty" json:"tokens,omitempty"`
	Deployment DeploymentConfig `yaml:"deployment,omitempty" json:"deployment,omitempty"`
	Knowledge  KnowledgeConfig  `yaml:"knowledge"`
	// Inbox routes voice-recorder items (Plaud, Wispr Flow) to spek RFCs or
	// dibs from the dashboard Inbox.
	Inbox InboxConfig `yaml:"inbox,omitempty" json:"inbox,omitempty"`
	Hub   HubConfig   `yaml:"hub"`
	// Issues tunes issue lifecycle automation. Zero value keeps the safe
	// defaults: close issues after their fix PR merges, and backfill hourly.
	Issues IssuesConfig `yaml:"issues,omitempty" json:"issues,omitempty"`
	Fleet  FleetConfig  `yaml:"fleet,omitempty" json:"fleet,omitempty"`
	// Dedupe tunes the dedupe lane's follow-through on its checklists.
	Dedupe     DedupeLaneConfig `yaml:"dedupe,omitempty" json:"dedupe,omitempty"`
	Contribute ContributeConfig `yaml:"contribute,omitempty" json:"contribute,omitempty"`
	// Workflow gates the workflow-model engine (hivecommons/hive#17620).
	// Off by default: every repository derives stages with the built-in
	// derivers exactly as before. On, repositories bound to a workflow
	// model derive through it; unbound repositories are unchanged.
	Workflow  WorkflowConfig `yaml:"workflow,omitempty" json:"workflow,omitempty"`
	HiveID    string         `yaml:"hive_id"`
	ACMMLevel *int           `yaml:"acmm_level,omitempty" json:"acmm_level"`
	// ModelRoles is the named model-roles map (#9722): a small set of names,
	// each naming a backend, a model and a reasoning effort, referenced as
	// "@<role>" wherever hive asks for a model (today: agents' model and the
	// advisor block). Default empty → nothing changes.
	ModelRoles map[string]ModelRole `yaml:"model_roles,omitempty" json:"model_roles,omitempty"`
	// Advisor is the fleet-wide advisor lane block (#9722): a turn-synchronous
	// second model that reviews each finished turn of an advised agent and can
	// object before the agent's next step. Opt-in; per-agent overrides live on
	// AgentConfig.Advisor.
	Advisor AdvisorConfig `yaml:"advisor,omitempty" json:"advisor,omitempty"`
	// AdvisoryEngine is the default-off, shadow-only advisory engine over
	// Model Gateways (hivecommons/hive#18464 phase 1). See
	// advisory_engine_config.go.
	AdvisoryEngine AdvisoryEngineConfig `yaml:"advisory_engine,omitempty" json:"advisory_engine,omitzero"`
	Variables      VariablesConfig      `yaml:"variables,omitempty"`
	// OTel configures standards-based OTLP trace export. It is the preferred
	// operator-facing block; Tracing is retained as a legacy alias.
	OTel    OTelConfig `yaml:"otel,omitempty" json:"otel,omitempty"`
	Tracing OTelConfig `yaml:"tracing,omitempty"`
	// Debug holds process-level diagnostics knobs (pprof listener). See
	// docs/operator-reference.md "Runtime diagnostics".
	Debug DebugConfig `yaml:"debug,omitempty" json:"debug,omitempty"`
	// Network holds outbound-connectivity knobs: the optional upstream HTTP
	// forward proxy that selected hosts (e.g. an enterprise GitHub reachable
	// only via a corporate proxy) are chained through. Env overrides and
	// HTTPS_PROXY fallback: see crux/upstreamproxy.Resolve.
	Network NetworkConfig `yaml:"network,omitempty" json:"network,omitempty"`
	// Rossoctl is the per-hive, default-off switch for the opt-in Rossoctl
	// (moca) runtime backend. Read at boot; see rossoctl_config.go.
	Rossoctl RossoctlConfig `yaml:"rossoctl,omitempty" json:"rossoctl,omitempty"`
	// Triggers is an additive list of CEL-based declarative agent triggers.
	// Default empty → existing label/governor triggering is unchanged.
	Triggers []TriggerRule `yaml:"triggers,omitempty" json:"triggers,omitempty"`
	// Hooks is an additive list of operator-declared state-triggered hooks
	// (RFC #4001): `on: <transition>` → `action: <vetted action>`. Default
	// empty → no hooks fire and behavior is byte-identical to before.
	//
	// This list is OPERATOR-ONLY by construction: it is config, so writing it
	// requires the same authz and carries the same layer provenance as any
	// other config write, and there is deliberately no runtime registration
	// API. Nothing agent-writable can reach it — an agent able to register
	// hooks on its own transitions would have an escalation path.
	Hooks      []HookRule       `yaml:"hooks,omitempty" json:"hooks,omitempty"`
	Mint       MintConfig       `yaml:"mint,omitempty"`
	Ioscan     IoscanConfig     `yaml:"ioscan,omitempty" json:"ioscan,omitempty"`
	Classifier ClassifierConfig `yaml:"classifier,omitempty" json:"classifier,omitempty"`
	Planning   PlanningConfig   `yaml:"planning,omitempty" json:"planning,omitempty"`
	Quality    QualityConfig    `yaml:"quality,omitempty" json:"quality,omitempty"`
	Persona    PersonaConfig    `yaml:"persona,omitempty" json:"persona,omitempty"`
	Intent     IntentConfig     `yaml:"intent,omitempty" json:"intent,omitempty"`
	// Sentinel flags PRs that look like security overrides, privilege
	// escalation or codebase damage, from any author. Default on; see
	// SentinelConfig.
	Sentinel SentinelConfig `yaml:"sentinel,omitempty" json:"sentinel,omitempty"`

	// SessionTaint is the observe-only session taint recorder (#18987). Off by
	// default; see SessionTaintConfig.
	SessionTaint SessionTaintConfig `yaml:"session_taint,omitempty" json:"session_taint,omitempty"`
	// Security holds the hive-wide security knobs that are not one agent's
	// or one sweep's; see SecurityConfig.
	Security SecurityConfig `yaml:"security,omitempty" json:"security,omitempty"`
	// Evidence controls the review evidence bundles the review relay writes
	// (hivecommons/hive#11060). Default on, unsigned; see EvidenceConfig.
	Evidence EvidenceConfig `yaml:"evidence,omitempty" json:"evidence,omitempty"`
	// Benchmarks governs the anonymized per-PR records this hive contributes
	// to hivecommons/benchmarks (hivecommons/hive#17694); see BenchmarksConfig.
	Benchmarks BenchmarksConfig `yaml:"benchmarks,omitempty" json:"benchmarks,omitempty"`
	// Compliance selects framework profiles; see ComplianceConfig.
	Compliance ComplianceConfig `yaml:"compliance,omitempty" json:"compliance,omitempty"`
	Escalation EscalationConfig `yaml:"escalation,omitempty" json:"escalation,omitempty"`
	// Jev configures the shared Jev (TypeSafe AI typed-decision model) client
	// that agents with jev_mode: assist reach through the hive's local decision
	// endpoint (hivecommons/hive#8939). Zero value: OpenRouter-hosted
	// typesafe/jev-1.13, key from JEV_API_KEY or the connected OpenRouter
	// gateway. No agent has the tool unless its own jev_mode says so.
	Jev JevConfig `yaml:"jev,omitempty" json:"jev,omitempty"`
	// Runs tunes long-running runs and the opt-in Spektacular stage runner
	// (hivecommons/hive#8303). Zero value: runner off, default retry budget.
	Runs  RunsConfig  `yaml:"runs,omitempty" json:"runs,omitempty"`
	Retro RetroConfig `yaml:"retro,omitempty" json:"retro,omitempty"`
	// Meetings turns on hive as a live meeting participant through Quorum
	// (hivecommons/hive#18284). Zero value: off, no Quorum process.
	Meetings MeetingsConfig `yaml:"meetings,omitempty" json:"meetings,omitempty"`
	Swarm    SwarmConfig    `yaml:"swarm,omitempty" json:"swarm,omitempty"`
	Autonomy AutonomyConfig `yaml:"autonomy,omitempty" json:"autonomy,omitempty"`
	Review   ReviewConfig   `yaml:"review,omitempty" json:"review,omitempty"`
	// ReviewFeedback holds the owner's preferences for capturing rules that
	// reviewers state on the hive's own PRs (hivecommons/hive#19135). Nil:
	// every preference falls back to its env var, then its default. Read and
	// written through ReviewRulesSettingsSnapshot / SetReviewRulesSettings.
	ReviewFeedback *ReviewFeedbackConfig `yaml:"review_feedback,omitempty" json:"review_feedback,omitempty"`
	AutoMerge      AutoMergeConfig       `yaml:"auto_merge,omitempty" json:"auto_merge,omitempty"`
	// Decisions tunes how decisions on needs-human items are recorded; its
	// `delegate` block gates the activity monitor's "Let hive decide"
	// action (default on).
	Decisions DecisionsConfig `yaml:"decisions,omitempty" json:"decisions,omitempty"`
	// Writeback is the unsolicited GitHub write-back containment gate
	// (per-kind ACMM floor + review opt-in label, per-repo mode, backfill
	// guard). Zero value = all three knobs on with the default matrix.
	Writeback writeback.Config `yaml:"writeback,omitempty" json:"writeback,omitempty"`
	// Chat tunes the dashboard Hive Chat panel; its `grounded_answers`
	// block gates the model-backed answer path (default on).
	Chat ChatConfig `yaml:"chat,omitempty" json:"chat,omitempty"`
	// Customers gates the Customers section and its people store (default
	// on). Nothing it stores leaves the hive.
	Customers CustomersConfig `yaml:"customers,omitempty" json:"customers,omitempty"`
	// Ask is the optional Ask AI help panel (#19177): docs questions answered
	// server side by Kapa.ai, directly or through the hub relay. Default on in
	// hub mode for a hosted hive with a hub link and a hive id; default off and
	// inert everywhere else. See src/docs/design/dashboard-ask-ai-help.md.
	Ask AskConfig `yaml:"ask,omitempty" json:"ask,omitempty"`
	// Intake is the inbound issue intake (#25186): an operator files a
	// GitHub issue by typing an idea into a chat channel. Off by default;
	// its Discord transport opens no connection unless enabled and fully
	// configured. See src/docs/issue-intake.md.
	Intake IntakeConfig `yaml:"intake,omitempty" json:"intake,omitempty"`
	// DuplicateSweep gates the cross-PR duplicate suggestion pass
	// (hivecommons/hive#7469 capability B). Default off → zero behaviour
	// change and no GitHub traffic.
	DuplicateSweep DuplicateSweepConfig `yaml:"duplicate_sweep,omitempty" json:"duplicate_sweep,omitempty"`
	// GoodFirstIssue is hive-curated `good first issue` advertising for
	// contributors who bring their own coding agent. Default off.
	GoodFirstIssue GoodFirstIssueConfig `yaml:"good_first_issue,omitempty" json:"good_first_issue,omitempty"`
	// SupersessionSweep tunes the superseded-PR sweep. Closing human-authored
	// PRs is opt-in (hivecommons/hive#11418); the default only comments.
	SupersessionSweep SupersessionSweepConfig `yaml:"supersession_sweep,omitempty" json:"supersession_sweep,omitempty"`
	// SharedCIRerun gates re-running failed jobs on PRs stamped
	// `<!-- hive-shared-ci-<n> -->` once incident #n closes
	// (hivecommons/hive#12253). Default on.
	SharedCIRerun SharedCIRerunConfig `yaml:"shared_ci_rerun,omitempty" json:"shared_ci_rerun,omitempty"`
	// Consolidator configures the consolidator's inbound half: recognizing
	// stack PRs a repository maintainer assembled to carry several open
	// constituent PRs through the merge queue together
	// (hivecommons/hive#22620). The outbound half (dispatch-time work
	// bundling, scheduler/workbundle.go) needs no settings. Default on.
	Consolidator ConsolidatorConfig `yaml:"consolidator,omitempty" json:"consolidator,omitempty"`
	// SharedCIIssues files one `[shared-ci]` tracking issue when a check
	// fails on several open PRs in a repository (or trips the red-main
	// breaker) and no incident is open for it yet. Default on.
	SharedCIIssues SharedCIIssuesConfig `yaml:"shared_ci_issues,omitempty" json:"shared_ci_issues,omitzero"`
	// Search controls the portfolio search indexer (hivecommons/hive#14635).
	// Default off.
	Search  SearchConfig  `yaml:"search,omitempty" json:"search,omitempty"`
	Scanner ScannerConfig `yaml:"scanner,omitempty" json:"scanner,omitempty"`
	// UpstreamWatch declares per-repo upstreams and filters for the fork
	// upstream watch (hivecommons/hive#9966). Default off.
	UpstreamWatch UpstreamWatchConfig `yaml:"upstream_watch,omitempty" json:"upstream_watch,omitempty"`
	// Repos holds per-repository overrides keyed by the bare name from
	// project.repos or "owner/repo" (hivecommons/hive#18495). Absent means
	// every repo inherits the hive-wide values. See RepoSettings.
	Repos map[string]RepoSettings `yaml:"repos,omitempty" json:"repos,omitempty"`
	// CodeScanning turns open GitHub code scanning alerts into grouped hive
	// issues (src/docs/code-scanning.md). Default off, opt-in per repo.
	CodeScanning CodeScanningConfig `yaml:"code_scanning,omitempty" json:"code_scanning,omitempty"`
	// Convergence toggles the convergence-driven admission surfaces
	// (kubestellar/hive#3845 follow-ons). Default off → zero behaviour change.
	Convergence              ConvergenceConfig              `yaml:"convergence,omitempty" json:"convergence,omitempty"`
	IntegrationOrchestration IntegrationOrchestrationConfig `yaml:"integration_orchestration,omitempty" json:"integration_orchestration"`
	// SLA holds the Delivery SLA span targets the dashboard Overview colours
	// against (see sla.go). Unset fields use the defaults.
	SLA SLAConfig `yaml:"sla,omitempty" json:"sla,omitempty"`
	// WriteSurface configures the audited GitHub write surface
	// (hivecommons/hive#9587): per-lane allowlists of the relay operations an
	// agent may ask the hive to perform, and the lanes whose direct GitHub
	// writes the proxy refuses (enforce, #9772). Default empty -> every agent
	// keeps every operation and every direct write path it has today.
	WriteSurface WriteSurfaceConfig `yaml:"write_surface,omitempty" json:"write_surface,omitempty"`
	// ReadSurface lists the lanes whose issue and open pull request
	// enumeration the GitHub proxy refuses (hivecommons/hive#26696,
	// hivecommons/hive#27104). Default empty -> every read an agent
	// has today keeps working.
	ReadSurface ReadSurfaceConfig `yaml:"read_surface,omitempty" json:"read_surface,omitempty"`
	// Publication is the audit campaign's authorized issue publisher opt-in
	// (hivecommons/hive#8353). Default off → nothing is ever filed.
	Publication PublicationConfig `yaml:"publication,omitempty" json:"publication,omitempty"`
	// ReleaseSentinel is the opt-in bounded repair loop for failed release CI
	// (hivecommons/hive#9585). Default off → nothing is watched or dispatched.
	ReleaseSentinel ReleaseSentinelConfig `yaml:"release_sentinel,omitempty" json:"release_sentinel,omitempty"`
	// Nous tunes the experimentation agent integration (RFC #11585). Every
	// field has a default; an absent key changes nothing.
	Nous NousConfig `yaml:"nous,omitempty" json:"nous,omitempty"`
	// SelfExperiments gates the background-only Hive-self experiment
	// scheduler (hivecommons/hive#12397). Default off → no tick runs.
	SelfExperiments SelfExperimentsConfig `yaml:"self_experiments,omitempty" json:"self_experiments,omitempty"`
	// ForgeState configures the per-repo GitHub state cache
	// (hivecommons/hive#13373). Default off → nothing constructs it.
	ForgeState ForgeStateConfig `yaml:"forgestate,omitempty" json:"forgestate,omitempty"`
	// Classification mirrors the Go-consumed subset of hive-project.yaml's
	// `classification:` block (currently review_bots, hivecommons/hive#7360).
	// Default empty → the review-thread reconciler is off.
	Classification ClassificationConfig `yaml:"classification,omitempty" json:"classification,omitempty"`
	// TaskMCP configures the task-scoped MCP endpoint. Remote contributor
	// exposure is opt-in; with remote_enabled false the endpoint remains usable
	// only through the existing dashboard/contribute auth path.
	TaskMCP TaskMCPConfig `yaml:"task_mcp,omitempty" json:"task_mcp,omitempty"`
	// AdminMCP holds the owner's switch for the HTTP admin MCP endpoint's
	// write tools (Settings → Channels). Default empty → the
	// HIVE_ADMIN_MCP_ENABLE_WRITES environment variable decides, as before.
	AdminMCP AdminMCPConfig `yaml:"admin_mcp,omitempty" json:"admin_mcp,omitzero"`
	// ConfigGuard is the `config:` block: how the config itself is loaded
	// (hivecommons/hive#16438). See ConfigGuardConfig in gate_regression.go.
	ConfigGuard ConfigGuardConfig `yaml:"config,omitempty" json:"config,omitempty"`
	// RemovedAgents are agent names an operator deliberately deleted. It is a
	// TOMBSTONE list, and it exists because deletion had no durable record
	// anywhere: the delete handlers dropped the agent from the in-memory map
	// and re-saved the overlay, but an agent lives in THREE places — the
	// ConfigMap seed, /data/agent-configs/<name>.yaml, and the dashboard
	// overlay — and Load() UNIONS all three via MergeAgentOverrides, which
	// only ever adds. So the next config reload (fsnotify, observed ~36s after
	// the delete on a live hive) re-materialized the agent, and even after
	// that the next ApplyPack re-created it from the ACMM pack. That is the
	// reported "I deleted brainstorm and guide and they always come back".
	//
	// A tombstone is scoped to the agent NAME and persists indefinitely,
	// including across ACMM level changes. The alternative — clearing
	// tombstones on a level change so a higher pack can reintroduce the agent
	// — was rejected: an operator who deletes `guide` is expressing "I do not
	// want this agent", not "I do not want it at this level", and silently
	// resurrecting it during an unrelated level bump is the same class of
	// silent revert as the bug itself. Re-adding the agent explicitly (the
	// Governor grid's add, the agent CRUD create, or an import) clears the
	// tombstone, which is the one unambiguous signal that the operator changed
	// their mind. A genuinely NEW pack agent — one never deleted here — is
	// unaffected and is still added on a level increase.
	RemovedAgents []string `yaml:"removed_agents,omitempty" json:"removed_agents,omitempty"`

	SourcePath string `yaml:"-" json:"-"`
	// disk is the content hash of each layer file this config was loaded
	// from or last saved to; Save refuses to overwrite a file whose content
	// changed since (hivecommons/hive#19561). See disk_state.go.
	disk *diskLayers
	// overlayCarry holds the dashboard overlay content this config could
	// not load (unknown or unparseable blocks, or an unparseable file) so
	// saving the overlay keeps it instead of erasing it
	// (hivecommons/hive#19740). See overlay_carry.go.
	overlayCarry *overlayCarryState
	// LaunchCmdDegradations lists the base-config agents whose launch_cmd the
	// loader dropped because it contradicted the agent's backend, so the
	// dashboard can raise a banner for each. Runtime-only; see
	// DegradeContradictingLaunchCmds.
	LaunchCmdDegradations []LaunchCmdDegradation `yaml:"-" json:"-"`
	// droppedReservedAgents records that dropReservedAgents removed an agent.
	droppedReservedAgents bool
	// AgentFilePauses maps each agent held paused by `paused: true` in its
	// per-agent file (/data/agent-configs/<name>.yaml) to that file's path,
	// so boot can tell the owner WHICH layer paused it instead of an opaque
	// "persisted pause state" (hivecommons/hive#20628). Runtime-only; set by
	// the per-agent file carry in LoadWithDashboardOverlay and cleared when a
	// resume clears the file.
	AgentFilePauses map[string]string `yaml:"-" json:"-"`
	// ModelIDNormalizations lists the claude/copilot agents whose Claude
	// model id the loader rewrote to their backend's naming convention, so
	// the dashboard can warn for each. Runtime-only; see
	// NormalizeModelIDConventions.
	ModelIDNormalizations []ModelIDNormalization `yaml:"-" json:"-"`
	// GateRegressions lists the safety gates a previous runtime overlay
	// carried that this config lacks or weakens, as detected at boot
	// (hivecommons/hive#16438). Runtime-only; served in /api/status as
	// config.gate_regressions. See DetectPriorOverlayGateRegressions.
	GateRegressions []GateRegression `yaml:"-" json:"-"`
	// ReviewerAutoscaleActive is the reviewer autoscaler's current target
	// replica count for the autoscaled lane (hivecommons/hive#14685).
	// Runtime-only: it is never persisted, is carried across config reloads
	// by the caller, and zero means "use the declared replicas". Written
	// via SetReviewerAutoscaleActive.
	ReviewerAutoscaleActive int `yaml:"-" json:"-"`
	// ReviewerAutoscaleActiveAgent is the base agent ReviewerAutoscaleActive
	// was set for. Runtime-only and carried with it. ExpandAgentReplicas
	// honours the count only for this agent, so a lane that has just become
	// the autoscaled one never inherits another lane's size.
	ReviewerAutoscaleActiveAgent string `yaml:"-" json:"-"`
	// ScannerAutoscaleActive is the scanner autoscaler's current target
	// replica count for the scanner lane (hivecommons/hive#21236).
	// Runtime-only, like ReviewerAutoscaleActive. Written via
	// SetScannerAutoscaleActive.
	ScannerAutoscaleActive int `yaml:"-" json:"-"`
	// archivedRepos holds the repos GitHub last reported as archived, keyed
	// by repoPauseKey with the time first seen. Runtime-only, guarded by
	// repoPauseMu and replaced rather than mutated; ReplaceFromReload and
	// Snapshot carry it over. See repo_archived.go.
	archivedRepos map[string]time.Time
}

// WorkflowConfig is the `workflow:` block (hivecommons/hive#17620).
type WorkflowConfig struct {
	// Enabled is the hive-wide emergency stop (hivecommons/hive#28680).
	// Binding a repository turns its workflow on for that repository; an
	// explicit false stops every bound workflow at once and the built-in
	// engine derives their stages, as before a binding. nil means on.
	//
	// nil is never read as on for a hive that already had bindings while
	// the switch was off: before #28680 a missing key meant off, so the
	// loader pins it to false there (PinWorkflowEnabled), and the first
	// binding on a hive with no value writes true. Read it through
	// IsEnabled.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// LabelGC lets the stage engine delete a bound model's labels from a
	// repository once the repository is unbound or rebound to a model that
	// no longer declares them (RFC phase 4 follow-up). Only labels the hive
	// itself provisioned, outside the built-in stage family and worn by no
	// open issue or PR, are ever deleted; each deletion is audited as
	// workflow_label_removed. nil means true; false leaves every label in
	// place and logs what would have gone.
	LabelGC *bool `yaml:"label_gc,omitempty" json:"label_gc,omitempty"`
	// StickyLabelRemoval keeps a bound model's whose-turn label off an item
	// once a person removes it, until the item's workflow state changes or a
	// new commit lands (hivecommons/hive#20979). The setting is a boolean
	// with no mode: the override clears on whichever of those two happens
	// first. nil means true; false makes the stage engine re-add a removed
	// label on its next pass. Applied live.
	StickyLabelRemoval *bool `yaml:"sticky_label_removal,omitempty" json:"sticky_label_removal,omitempty"`
	// FollowUpActions permits a bound workflow's compiled bookkeeping list
	// to run. nil means true; false keeps the journal and log output but
	// makes every action a dry run.
	FollowUpActions *bool `yaml:"follow_up_actions,omitempty" json:"follow_up_actions,omitempty"`
	// UnboundPath runs repositories with no workflow of their own beside
	// the workflow path, as before hivecommons/hive#28655. nil means true.
	// false runs them through the built-in hive-default bundle, the way a
	// bound repository runs its workflow. Needs Enabled; applied live.
	UnboundPath *bool `yaml:"unbound_path,omitempty" json:"unbound_path,omitempty"`
	// PerWorkflow sets label_gc, sticky_label_removal and handoff_retry for
	// one workflow, keyed by the bound model's name (the part before
	// @version). A setting a workflow leaves out takes the hive's value
	// above (hivecommons/hive#28680).
	PerWorkflow map[string]WorkflowOverrides `yaml:"per_workflow,omitempty" json:"per_workflow,omitempty"`
	// Marketplace configures the spoke's view of the hub workflow catalogue
	// (hivecommons/hive#17620 phase 7).
	Marketplace MarketplaceConfig `yaml:"marketplace,omitempty" json:"marketplace,omitempty"`
	// Dispatch maps a bound model's agent profiles to hive agents
	// (workflow_dispatch.go).
	Dispatch WorkflowDispatchConfig `yaml:"dispatch,omitempty" json:"dispatch,omitzero"`
	// Tasks configures executable task workflows (workflow_tasks.go,
	// hivecommons/hive#20642). Off by default.
	Tasks WorkflowTasksConfig `yaml:"tasks,omitempty" json:"tasks,omitzero"`
}

// WorkflowOverrides is one workflow's entry under workflow.per_workflow:
// each nil field takes the hive's value (hivecommons/hive#28680).
type WorkflowOverrides struct {
	// LabelGC is workflow.label_gc for the labels this workflow
	// provisioned.
	LabelGC *bool `yaml:"label_gc,omitempty" json:"label_gc,omitempty"`
	// StickyLabelRemoval is workflow.sticky_label_removal for items this
	// workflow derives.
	StickyLabelRemoval *bool `yaml:"sticky_label_removal,omitempty" json:"sticky_label_removal,omitempty"`
	// FollowUpActions is workflow.follow_up_actions for this workflow.
	FollowUpActions *bool `yaml:"follow_up_actions,omitempty" json:"follow_up_actions,omitempty"`
	// HandoffRetry is workflow.dispatch.handoff_retry for this workflow's
	// hand-offs; a zero field takes the hive's value for that field.
	HandoffRetry *WorkflowHandoffRetryConfig `yaml:"handoff_retry,omitempty" json:"handoff_retry,omitempty"`
}

// IsEnabled is the effective workflow.enabled: true unless the emergency
// stop is set (see Enabled for how a missing value is pinned at load).
func (c WorkflowConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// SetEnabled writes workflow.enabled explicitly: false is the emergency
// stop.
func (c *WorkflowConfig) SetEnabled(on bool) {
	c.Enabled = &on
}

// Stopped reports whether workflow.enabled is explicitly false: the
// hive-wide emergency stop is on.
func (c WorkflowConfig) Stopped() bool {
	return c.Enabled != nil && !*c.Enabled
}

// override returns workflow's per_workflow entry (the zero value when it has
// none). workflow may be a bare name or name@version.
func (c WorkflowConfig) override(workflow string) WorkflowOverrides {
	name, _, _ := strings.Cut(strings.TrimSpace(workflow), "@")
	if name == "" || c.PerWorkflow == nil {
		return WorkflowOverrides{}
	}
	return c.PerWorkflow[name]
}

// LabelGCEnabled is the effective hive-wide workflow.label_gc (default true).
func (c WorkflowConfig) LabelGCEnabled() bool {
	return c.LabelGC == nil || *c.LabelGC
}

// LabelGCEnabledFor is workflow.label_gc for the labels workflow
// provisioned: its per_workflow value, else the hive's.
func (c WorkflowConfig) LabelGCEnabledFor(workflow string) bool {
	if o := c.override(workflow); o.LabelGC != nil {
		return *o.LabelGC
	}
	return c.LabelGCEnabled()
}

// StickyLabelRemovalEnabled is the effective hive-wide
// workflow.sticky_label_removal (default true).
func (c WorkflowConfig) StickyLabelRemovalEnabled() bool {
	return c.StickyLabelRemoval == nil || *c.StickyLabelRemoval
}

// StickyLabelRemovalEnabledFor is workflow.sticky_label_removal for items
// workflow derives: its per_workflow value, else the hive's.
func (c WorkflowConfig) StickyLabelRemovalEnabledFor(workflow string) bool {
	if o := c.override(workflow); o.StickyLabelRemoval != nil {
		return *o.StickyLabelRemoval
	}
	return c.StickyLabelRemovalEnabled()
}

// FollowUpActionsEnabled is the effective hive-wide
// workflow.follow_up_actions switch (default true).
func (c WorkflowConfig) FollowUpActionsEnabled() bool {
	return c.FollowUpActions == nil || *c.FollowUpActions
}

// FollowUpActionsEnabledFor applies one workflow's rollback switch before
// falling back to the hive-wide value.
func (c WorkflowConfig) FollowUpActionsEnabledFor(workflow string) bool {
	if o := c.override(workflow); o.FollowUpActions != nil {
		return *o.FollowUpActions
	}
	return c.FollowUpActionsEnabled()
}

// UnboundPathEnabled is the effective workflow.unbound_path (default true).
func (c WorkflowConfig) UnboundPathEnabled() bool {
	return c.UnboundPath == nil || *c.UnboundPath
}

// BaseAgentName returns the declared/base agent name for name. For ordinary
// agents it returns name; for materialized replicas (scanner-2) it returns the
// source agent (scanner).
func (c *Config) BaseAgentName(name string) string {
	if c == nil || c.Agents == nil {
		return name
	}
	if ac, ok := c.Agents[name]; ok && ac.ReplicaOf != "" {
		return ac.ReplicaOf
	}
	return name
}

func replicaAgentName(base string, index int) string {
	if index <= 1 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, index)
}

func normalizeReplicaCount(n int) int {
	if n == 0 {
		return 1
	}
	return n
}

// ExpandAgentReplicas materializes each declared agent's replicas setting into
// the existing name-keyed machinery: base, base-2, ..., base-N. Derived agents
// are marked with ReplicaOf and are stripped again when the config is saved.
func (c *Config) ExpandAgentReplicas() error {
	if c == nil || c.Agents == nil {
		return nil
	}
	// The band clamps below read the stamped cap; a hand-built Config (tests,
	// staged edits) resolves the configured max_agent_replicas here too.
	c.StampReplicaCaps()
	replicaCap := c.MaxAgentReplicasCap()
	baseAgents := make(map[string]AgentConfig, len(c.Agents))
	for name, agent := range c.Agents {
		if agent.ReplicaOf != "" {
			continue
		}
		baseAgents[name] = agent
	}
	for name, agent := range c.Agents {
		if agent.ReplicaOf != "" {
			delete(c.Agents, name)
		}
	}
	reviewerLane := ""
	if c.Review.Reviewers.Autoscale.Enabled {
		reviewerLane = c.ReviewerAutoscaleAgent()
	}
	scannerLane := ""
	if c.Scanner.Autoscale.Enabled {
		scannerLane = c.ScannerAutoscaleAgent()
	}
	effectiveReplicas := func(name string, agent AgentConfig) int {
		if reviewerLane != "" && name == reviewerLane {
			return c.reviewerAutoscaleReplicaCount(name, agent.Replicas)
		}
		if scannerLane != "" && name == scannerLane {
			return c.scannerAutoscaleReplicaCount(agent.Replicas)
		}
		return normalizeReplicaCount(agent.Replicas)
	}
	c.dropStrayReplicaOverlays(baseAgents, effectiveReplicas)
	derivedNames := map[string]string{}
	for name, agent := range baseAgents {
		replicas := normalizeReplicaCount(agent.Replicas)
		if replicas < 1 || replicas > replicaCap {
			return fmt.Errorf("agent %s: replicas must be between 1 and %d", name, replicaCap)
		}
		replicas = effectiveReplicas(name, agent)
		for i := 2; i <= replicas; i++ {
			derived := replicaAgentName(name, i)
			if existing, ok := baseAgents[derived]; ok && existing.ReplicaOf == "" {
				return fmt.Errorf("agent %s: replicas:%d would create %s, but an agent with that name already exists", name, replicas, derived)
			}
			derivedNames[derived] = name
		}
	}
	heads, err := reviewHeadAgentNames(baseAgents, replicaCap)
	if err != nil {
		return err
	}
	for derived, base := range heads {
		if _, ok := baseAgents[derived]; ok {
			return fmt.Errorf("agent %s: review_heads would create %s, but an agent with that name already exists", base, derived)
		}
		if other, ok := derivedNames[derived]; ok {
			return fmt.Errorf("agent %s: review_heads would create %s, which agent %s's replicas also create", base, derived, other)
		}
	}
	for name, agent := range baseAgents {
		replicas := effectiveReplicas(name, agent)
		agent.Replicas = normalizeReplicaCount(agent.Replicas)
		agent.ReplicaOf = ""
		agent.ReplicaIndex = 1
		agent.ReplicaCount = replicas
		agent.SetLoadState(name, agent.SourceFile())
		c.Agents[name] = agent
		for i := 2; i <= replicas; i++ {
			derivedName := replicaAgentName(name, i)
			derived := agent
			derived.SetLoadState(derivedName, derived.SourceFile())
			derived.ID = derivedName
			derived.BeadsDir = fmt.Sprintf("/data/beads/%s", derivedName)
			derived.Role = agent.Role
			derived.ReplicaOf = name
			derived.ReplicaIndex = i
			derived.ReplicaCount = replicas
			c.Agents[derivedName] = derived
		}
		for _, h := range expandReviewHeads(name, agent) {
			c.Agents[h.Name()] = h
		}
	}
	for name, agent := range c.Agents {
		if agent.ReplicaOf == "" {
			continue
		}
		if _, ok := baseAgents[agent.ReplicaOf]; !ok {
			delete(c.Agents, name)
		}
	}
	return nil
}

// dropStrayReplicaOverlays removes from baseAgents (and c.Agents) every
// per-agent overlay whose name is a replica that another base agent's
// replicas setting derives: reviewer-2.yaml next to reviewer.replicas: 2
// (#18137). Such a file is a serialized derived replica — ReplicaOf is not
// persisted, so it loads as a base agent — and the collision used to fail
// ExpandAgentReplicas, which exits the process before the dashboard binds and
// crash-loops the hive with no supported way back in (same shape as #6024).
//
// Only overlay-sourced entries are dropped; a colliding agent declared in the
// main config is still an error, because nothing in it can be a stale copy.
// Dropping the file changes nothing that runs: the replica it names is
// re-derived from the base agent below. Every drop is logged at ERROR naming
// the file so the operator can delete it.
func (c *Config) dropStrayReplicaOverlays(baseAgents map[string]AgentConfig, effectiveReplicas func(string, AgentConfig) int) {
	replicaCap := c.MaxAgentReplicasCap()
	for name, agent := range baseAgents {
		if n := normalizeReplicaCount(agent.Replicas); n < 1 || n > replicaCap {
			continue // reported by the caller's range check
		}
		replicas := effectiveReplicas(name, agent)
		for i := 2; i <= replicas; i++ {
			derived := replicaAgentName(name, i)
			stray, ok := baseAgents[derived]
			if !ok || stray.ReplicaOf != "" || stray.SourceFile() == "" {
				continue
			}
			slog.Default().Error("config: ignored per-agent overlay file for a derived replica - the replica is re-derived from its base agent; delete the file (#18137)",
				"hive_id", c.HiveID,
				"agent", derived,
				"replica_of", name,
				"file", stray.SourceFile(),
			)
			delete(baseAgents, derived)
			delete(c.Agents, derived)
		}
	}
}

// MarshalYAML persists only declared agents. Runtime-derived replicas are
// re-created by ExpandAgentReplicas on the next load so they never collide with
// their base agent's replicas setting after a save.
func (c Config) MarshalYAML() (interface{}, error) {
	type plain Config
	out := plain(c)
	if c.Agents != nil {
		out.Agents = make(map[string]AgentConfig, len(c.Agents))
		for name, agent := range c.Agents {
			if agent.ReplicaOf != "" {
				continue
			}
			agent.ReplicaIndex = 0
			agent.ReplicaCount = 0
			out.Agents[name] = agent
		}
	}
	return marshalConfigYAMLWithAgentCap(c, out)
}

func (c *Config) EnabledAgents() map[string]AgentConfig {
	result := make(map[string]AgentConfig)
	for name, agent := range c.Agents {
		if agent.Enabled {
			if agent.SessionRecycle == nil && !c.AgentsSessionRecycle.IsZero() {
				fleet := c.AgentsSessionRecycle
				agent.SessionRecycle = &fleet
			}
			if agent.CLIMemory == nil && !c.AgentsCLIMemory.IsZero() {
				fleet := c.AgentsCLIMemory
				agent.CLIMemory = &fleet
			}
			result[name] = agent
		}
	}
	return result
}

// ResolveAgent finds an agent by name or ID and returns its YAML key (name).
// Returns the key and true if found, empty string and false otherwise.
func (c *Config) ResolveAgent(nameOrID string) (string, bool) {
	if _, ok := c.Agents[nameOrID]; ok {
		return nameOrID, true
	}
	for name, agent := range c.Agents {
		if agent.ID == nameOrID {
			return name, true
		}
	}
	return "", false
}

// AgentByID returns the agent config with the given ID.
func (c *Config) AgentByID(id string) (AgentConfig, bool) {
	for _, agent := range c.Agents {
		if agent.ID == id {
			return agent, true
		}
	}
	return AgentConfig{}, false
}
