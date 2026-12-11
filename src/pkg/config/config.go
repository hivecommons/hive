package config

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"math"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/keystore"
	"github.com/hivecommons/hive/crux/upstreamproxy"
	"github.com/hivecommons/hive/pkg/attention"
	"github.com/hivecommons/hive/pkg/authorkind"
	dashboardtheme "github.com/hivecommons/hive/pkg/dashboard/theme"
	"github.com/hivecommons/hive/pkg/ioscan"
	"github.com/hivecommons/hive/pkg/modelfamily"
	"github.com/hivecommons/hive/pkg/resolve"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/writeback"
	"gopkg.in/yaml.v3"
)

// saveMu serializes all Config.Save() calls process-wide. Multiple goroutines
// persist config concurrently — the mutex-guarded pause callback, the async
// dashboard PersistFunc, the ACMM-level saver, HTTP mutation handlers. Each
// does yaml.Marshal(c) + write. Without serialization, two Save() calls race:
// the one that finishes writing LAST wins the file, and if it marshaled a
// staler snapshot (e.g. before a later pause committed to c.Agents), that
// pause is silently lost. Pausing 7 agents in quick succession reliably left
// only the last 1-2 on the PVC. Serializing every Save() closes the race.
var saveMu sync.Mutex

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
	// Dedupe tunes the dedupe lane's follow-through on its checklists.
	Dedupe     DedupeLaneConfig `yaml:"dedupe,omitempty" json:"dedupe,omitempty"`
	Contribute ContributeConfig `yaml:"contribute,omitempty" json:"contribute,omitempty"`
	// Workflow gates the workflow-model engine (hivecommons/hive#17620).
	// Off by default: every repository derives stages with the built-in
	// derivers exactly as before. On, repositories bound to a workflow
	// model derive through it; unbound repositories are unchanged.
	Workflow  WorkflowConfig  `yaml:"workflow,omitempty" json:"workflow,omitempty"`
	HiveID    string          `yaml:"hive_id"`
	ACMMLevel *int            `yaml:"acmm_level,omitempty" json:"acmm_level"`
	Variables VariablesConfig `yaml:"variables,omitempty"`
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
	Retro      RetroConfig      `yaml:"retro,omitempty" json:"retro,omitempty"`
	// Jev configures the shared Jev (TypeSafe AI typed-decision model) client
	// that agents with jev_mode: assist reach through the hive's local decision
	// endpoint (hivecommons/hive#8939). Zero value: OpenRouter-hosted
	// typesafe/jev-1.13, key from JEV_API_KEY or the connected OpenRouter
	// gateway. No agent has the tool unless its own jev_mode says so.
	Jev JevConfig `yaml:"jev,omitempty" json:"jev,omitempty"`
	// Runs tunes long-running runs and the opt-in Spektacular stage runner
	// (hivecommons/hive#8303). Zero value: runner off, default retry budget.
	Runs RunsConfig `yaml:"runs,omitempty" json:"runs,omitempty"`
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
	// Scanner tunes the pre-dispatch guards every automated claim producer
	// runs before an issue is handed out (hivecommons/hive#14799).
	Scanner ScannerConfig `yaml:"scanner,omitempty" json:"scanner,omitempty"`
	// UpstreamWatch declares per-repo upstreams and filters for the fork
	// upstream watch (hivecommons/hive#9966). Default off.
	UpstreamWatch UpstreamWatchConfig `yaml:"upstream_watch,omitempty" json:"upstream_watch,omitempty"`
	// Repos holds per-repository overrides keyed by the bare name from
	// project.repos or "owner/repo" (hivecommons/hive#18495). Absent means
	// every repo inherits the hive-wide values. See RepoSettings.
	Repos map[string]RepoSettings `yaml:"repos,omitempty" json:"repos,omitempty"`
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
	// Publication is the audit campaign's authorized issue publisher opt-in
	// (hivecommons/hive#8353). Default off → nothing is ever filed.
	Publication PublicationConfig `yaml:"publication,omitempty" json:"publication,omitempty"`
	// ReleaseSentinel is the opt-in bounded repair loop for failed release CI
	// (hivecommons/hive#9585). Default off → nothing is watched or dispatched.
	ReleaseSentinel ReleaseSentinelConfig `yaml:"release_sentinel,omitempty" json:"release_sentinel,omitempty"`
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
	// ScannerAutoscaleActive is the scanner autoscaler's current target
	// replica count for the scanner lane (hivecommons/hive#21236).
	// Runtime-only, like ReviewerAutoscaleActive. Written via
	// SetScannerAutoscaleActive.
	ScannerAutoscaleActive int `yaml:"-" json:"-"`
}

// WorkflowConfig is the `workflow:` block (hivecommons/hive#17620).
type WorkflowConfig struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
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

// LabelGCEnabled is the effective workflow.label_gc (default true).
func (c WorkflowConfig) LabelGCEnabled() bool {
	return c.LabelGC == nil || *c.LabelGC
}

// StickyLabelRemovalEnabled is the effective workflow.sticky_label_removal
// (default true).
func (c WorkflowConfig) StickyLabelRemovalEnabled() bool {
	return c.StickyLabelRemoval == nil || *c.StickyLabelRemoval
}

// MarketplaceConfig is the `workflow.marketplace:` block. The spoke proxies
// the hub catalogue index, imports bundles from it and publishes library
// entries to it.
type MarketplaceConfig struct {
	// Enabled defaults to true; set false to hide the Marketplace view and
	// return 404 from the proxy routes.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// URL is the hub base URL serving /api/marketplace/*. Empty means the
	// configured hub.url (which itself defaults to the public hub).
	URL string `yaml:"url,omitempty" json:"url,omitempty"`
	// RefreshInterval bounds how long the spoke serves a cached index
	// before revalidating with the hub (If-None-Match). Zero means the
	// default of 15 minutes.
	RefreshInterval time.Duration `yaml:"refresh_interval,omitempty" json:"refresh_interval,omitempty"`
}

// DefaultMarketplaceRefreshInterval is the spoke-side index cache TTL.
const DefaultMarketplaceRefreshInterval = 15 * time.Minute

// MarketplaceEnabled reports the effective workflow.marketplace.enabled.
func (m MarketplaceConfig) MarketplaceEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

// EffectiveRefreshInterval returns refresh_interval or its default.
func (m MarketplaceConfig) EffectiveRefreshInterval() time.Duration {
	if m.RefreshInterval <= 0 {
		return DefaultMarketplaceRefreshInterval
	}
	return m.RefreshInterval
}

// MarketplaceURL resolves the hub base URL for marketplace calls: the
// explicit workflow.marketplace.url, else hub.url.
func (c *Config) MarketplaceURL() string {
	if c == nil {
		return ""
	}
	if u := strings.TrimSpace(c.Workflow.Marketplace.URL); u != "" {
		return strings.TrimRight(u, "/")
	}
	return strings.TrimRight(strings.TrimSpace(c.Hub.URL), "/")
}

// UnmarshalYAML accepts the operator-facing agents.github_api_hourly_cap
// scalar alongside the existing agents.<name> map entries. The Agents field
// remains a plain map everywhere else in the codebase.
func (c *Config) UnmarshalYAML(value *yaml.Node) error {
	type plain Config
	node := cloneYAMLNode(value)
	var recycle SessionRecycleConfig
	var cliMemory CLIMemoryConfig
	if agents := mappingValueNode(&node, "agents"); agents != nil && agents.Kind == yaml.MappingNode {
		for i := 0; i < len(agents.Content)-1; {
			switch agents.Content[i].Value {
			case "github_api_hourly_cap":
				var cap int
				if err := agents.Content[i+1].Decode(&cap); err != nil {
					return fmt.Errorf("agents.github_api_hourly_cap: %w", err)
				}
				c.AgentsGitHubAPIHourlyCap = cap
				c.AgentsGitHubAPIHourlyCapSet = true
				agents.Content = append(agents.Content[:i], agents.Content[i+2:]...)
			case "session_recycle":
				if err := agents.Content[i+1].Decode(&recycle); err != nil {
					return fmt.Errorf("agents.session_recycle: %w", err)
				}
				agents.Content = append(agents.Content[:i], agents.Content[i+2:]...)
			case "cli_memory":
				if err := agents.Content[i+1].Decode(&cliMemory); err != nil {
					return fmt.Errorf("agents.cli_memory: %w", err)
				}
				agents.Content = append(agents.Content[:i], agents.Content[i+2:]...)
			default:
				i += 2
			}
		}
	}
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	cap, capSet := c.AgentsGitHubAPIHourlyCap, c.AgentsGitHubAPIHourlyCapSet
	*c = Config(decoded)
	c.AgentsGitHubAPIHourlyCap = cap
	c.AgentsGitHubAPIHourlyCapSet = capSet
	c.AgentsSessionRecycle = recycle
	c.AgentsCLIMemory = cliMemory
	if governor := mappingValueNode(&node, "governor"); governor != nil {
		if stall := mappingValueNode(governor, "merge_train_stall_warn_s"); stall != nil && stall.Tag != "!!null" {
			c.Governor.mergeTrainStallWarnSet = true
		}
	}
	// runs.spektacular.recheck is retired: accept the block, ignore it, and
	// let WarnDeprecatedSpektacularRecheck say so once.
	if runs := mappingValueNode(&node, "runs"); runs != nil {
		if spek := mappingValueNode(runs, "spektacular"); spek != nil && mappingValueNode(spek, "recheck") != nil {
			c.Runs.Spektacular.deprecatedRecheckSet = true
		}
	}
	return nil
}

func cloneYAMLNode(in *yaml.Node) yaml.Node {
	if in == nil {
		return yaml.Node{}
	}
	out := *in
	if len(in.Content) > 0 {
		out.Content = make([]*yaml.Node, len(in.Content))
		for i, child := range in.Content {
			clone := cloneYAMLNode(child)
			out.Content[i] = &clone
		}
	}
	return out
}

func mappingValueNode(node *yaml.Node, key string) *yaml.Node {
	node = mappingNode(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(node.Content)-1; i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func mappingNode(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		return node.Content[0]
	}
	return node
}

func (c *Config) AgentGitHubAPIHourlyCap(agentName string) int {
	if c == nil {
		return DefaultAgentsGitHubAPIHourlyCap
	}
	if c.AgentsGitHubAPIHourlyCap == 0 && !c.AgentsGitHubAPIHourlyCapSet {
		return DefaultAgentsGitHubAPIHourlyCap
	}
	if a, ok := c.Agents[agentName]; ok && a.GitHubAPIHourlyCap != nil {
		return *a.GitHubAPIHourlyCap
	}
	return c.AgentsGitHubAPIHourlyCap
}

func (c *Config) GitHubAgentReserveFloor() int {
	if c == nil || c.GitHub.AgentReserveFloor == 0 {
		return DefaultGitHubAgentReserveFloor
	}
	return c.GitHub.AgentReserveFloor
}

// DefaultOTelServiceName is the OTLP resource service.name used when the
// operator does not set otel.service_name.
const DefaultOTelServiceName = "hive"

// OTelConfig configures OpenTelemetry trace export. It is additive and OFF by
// default: a config with no `otel:` block (or enabled:false) yields a
// zero-overhead no-op tracer. When enabled, spans are exported over OTLP/HTTP
// to Endpoint (or the standard OTEL_EXPORTER_OTLP_ENDPOINT env var when
// Endpoint is empty).
type OTelConfig struct {
	// Enabled turns OTLP trace export on. Default false — the zero value keeps
	// every existing config a no-op with no exporter and no network activity.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Endpoint is the OTLP/HTTP collector endpoint (host:port or full URL).
	// When empty, the exporter falls back to OTEL_EXPORTER_OTLP_ENDPOINT.
	Endpoint string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	// Headers are optional static OTLP/HTTP headers, commonly used for collector
	// authentication. Values should come from env interpolation, not literals.
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	// ServiceName is recorded as resource service.name. Empty defaults to "hive".
	ServiceName string `yaml:"service_name,omitempty" json:"service_name,omitempty"`
	// Insecure disables TLS for OTLP/HTTP. Leave false for https collectors.
	Insecure bool `yaml:"insecure,omitempty" json:"insecure,omitempty"`
	// SampleRatio is the head-based sampling ratio in [0.0, 1.0]. The zero
	// value is treated as "sample everything" (1.0) so an operator who only
	// sets enabled:true gets full traces; set explicitly to sample less.
	SampleRatio float64 `yaml:"sample_ratio,omitempty" json:"sample_ratio,omitempty"`
}

// ServiceNameOrDefault returns a valid resource service.name.
func (o OTelConfig) ServiceNameOrDefault() string {
	if name := strings.TrimSpace(o.ServiceName); name != "" {
		return name
	}
	return DefaultOTelServiceName
}

const (
	// DefaultPprofAddr is where the net/http/pprof listener binds when
	// debug.pprof_addr is unset. Loopback only: the profiles leak source paths
	// and heap contents, so they are reached via `kubectl port-forward` or an
	// in-container curl, never over the pod network.
	DefaultPprofAddr = "127.0.0.1:6060"
	// PprofAddrOff is the debug.pprof_addr sentinel that disables the listener.
	PprofAddrOff = "off"
)

// DebugConfig is the optional `debug:` block for process-level diagnostics
// (hivecommons/hive#14681).
type DebugConfig struct {
	// PprofAddr is the host:port the net/http/pprof listener binds to. Empty
	// means DefaultPprofAddr; "off" disables it. The host must be a loopback
	// address — any other host is rejected at startup and falls back to the
	// default with a logged warning, so a typo can never expose profiles.
	PprofAddr string `yaml:"pprof_addr,omitempty" json:"pprof_addr,omitempty"`
}

// EffectivePprofAddr resolves PprofAddr to the address to bind, or "" when
// the listener is disabled.
func (d DebugConfig) EffectivePprofAddr() string {
	addr := strings.TrimSpace(d.PprofAddr)
	switch {
	case addr == "":
		return DefaultPprofAddr
	case strings.EqualFold(addr, PprofAddrOff):
		return ""
	}
	return addr
}

// IsZero reports whether the block contains no operator-provided settings.
func (o OTelConfig) IsZero() bool {
	return !o.Enabled && o.Endpoint == "" && len(o.Headers) == 0 && o.ServiceName == "" && !o.Insecure && o.SampleRatio == 0
}

// EffectiveOTel returns the preferred otel block, falling back to the legacy
// tracing block so existing configs continue to work unchanged.
func (c *Config) EffectiveOTel() OTelConfig {
	if c == nil {
		return OTelConfig{}
	}
	if !c.OTel.IsZero() {
		return c.OTel
	}
	return c.Tracing
}

// TriggerRule is one CEL-based declarative agent trigger. When Expr (a CEL
// expression over the normalized event, exposed as `event`) evaluates true for
// an incoming event, Agent is kicked. Priority orders competing rules (higher
// first). This is additive: an empty Triggers list preserves the existing
// label/governor triggering behavior. Evaluation is handled by pkg/celtrigger,
// which fails closed on malformed expressions.
type TriggerRule struct {
	Name     string `yaml:"name" json:"name"`
	Expr     string `yaml:"expr" json:"expr"`
	Agent    string `yaml:"agent" json:"agent"`
	Priority int    `yaml:"priority,omitempty" json:"priority,omitempty"`
}

// HookRule is one operator-declared state-triggered hook (RFC #4001). When the
// transition named by On durably commits — and the optional When predicate
// matches — Action is performed with Params.
//
// The transition and action vocabularies are CLOSED sets owned by pkg/hooks,
// and validation FAILS CLOSED: an unknown transition or action rejects the
// whole hook list rather than skipping the rule, so an operator never ends up
// with a hook they believe is armed and which silently never fires.
//
// There is deliberately no `exec`/`script` action. Hooks may observe and
// notify freely, but every mutating action goes through an existing audited
// API. Arbitrary code execution on a state transition is a separate RFC with
// its own sandbox story.
type HookRule struct {
	// Name identifies the hook in logs and audit entries. Required, unique.
	Name string `yaml:"name" json:"name"`
	// On is the transition to attach to, e.g. "review_rejected". Must be in
	// the pkg/hooks transition catalog.
	On string `yaml:"on" json:"on"`
	// Action is the vetted action: notify, pause, annotate, enqueue-approval.
	Action string `yaml:"action" json:"action"`
	// Params carries action-specific settings (notify's title/message/
	// priority, pause's agent/reason, annotate's note, enqueue-approval's
	// kind/summary).
	Params map[string]string `yaml:"params,omitempty" json:"params,omitempty"`
	// When is an optional CEL predicate over the transition payload, exposed
	// as `t` (e.g. `t.agent == "reviewer"`). Empty means always fire. Compiled
	// by the same fail-closed engine as `triggers:`.
	When string `yaml:"when,omitempty" json:"when,omitempty"`
	// RateLimitPerMinute caps firings of this hook. Zero uses the package
	// default; there is no unlimited setting, so a flapping transition cannot
	// become a notification storm.
	RateLimitPerMinute int `yaml:"rate_limit_per_minute,omitempty" json:"rate_limit_per_minute,omitempty"`
}

// MintDefaultMaxTTLSeconds and MintHardCapTTLSeconds mirror pkg/mint's
// DefaultMaxTTL and HardCapTTL in seconds so consumers that may not import
// pkg/mint (the dashboard import ratchet keeps pkg/dashboard off it) can
// validate and describe MintConfig.MaxTTLSeconds. pkg/mint's parity test pins
// them to the real constants.
const (
	MintDefaultMaxTTLSeconds = 15 * 60
	MintHardCapTTLSeconds    = 60 * 60
)

// DefaultSessionRetentionDays mirrors pkg/sessionprune.DefaultRetentionDays
// for the same reason; pkg/sessionprune's parity test pins it.
const DefaultSessionRetentionDays = 7

// MintConfig configures the OIDC token mint service (pkg/mint). It is additive
// and DISABLED by default: an absent `mint:` block, or Enabled=false, leaves
// existing behavior byte-identical. When enabled, the mint issues short-lived
// scoped JWTs (a Workload Identity Federation broker) that downstream cloud/
// registry WIF providers can trust via Issuer + JWKS.
type MintConfig struct {
	// Enabled turns the mint service on. Default false (deny).
	Enabled bool `yaml:"enabled,omitempty"`
	// KeyPath is the PEM path of the signing key. If the file is absent the
	// mint generates one and persists it with 0600 perms. Required when enabled.
	KeyPath string `yaml:"key_path,omitempty"`
	// Issuer is the `iss` claim and the identity WIF providers are configured to
	// trust (typically the mint's public URL). Required when enabled.
	Issuer string `yaml:"issuer,omitempty"`
	// MaxTTLSeconds bounds a minted token's lifetime. 0 uses the package default
	// (15m). The value is clamped to the package hard cap (1h) regardless.
	MaxTTLSeconds int `yaml:"max_ttl_seconds,omitempty"`
}

// IoscanConfig gates the pkg/ioscan input/output security scanner (prompt-
// injection + secret/dangerous-directive detection). It is additive and, per
// audit rec #7 (F11, CWE-693), now ENABLED by default: untrusted external text
// (issue/PR titles, labels, bodies) is scanned before it is injected into an
// agent kick, and only text the input block policy trips (Critical, or High-
// severity injection) is redacted/annotated — benign text passes through
// byte-identically. The scanner is pure (no I/O, no network) and enforcement
// fails safe: a scan is only ever advisory to the caller, never a reason to
// crash a kick. Defaulting on is therefore safe — a running hive sees no change
// for ordinary titles, only genuine injection payloads are withheld.
type IoscanConfig struct {
	// Enabled turns input/output scanning on. Pointer so an omitted `enabled:`
	// key (nil) is distinguishable from an explicit false: nil DEFAULTS ON
	// (fail-safe — scan by default), while an operator can still opt out with an
	// explicit `enabled: false`. Read via IsEnabled(), never dereferenced raw.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// FailMode controls what the kick path does with Critical injection
	// findings. "open" redacts the offending text and continues the kick;
	// "closed" blocks the kick and records an ioscan_fail_closed audit entry.
	// Empty (nil) is not a fixed default: it resolves per ACMM level via the
	// packs — closed at L5/L6 (where agents can merge), open at L1-L4 — while an
	// explicit "open"/"closed" overrides that in either direction. Read via
	// FailClosedAtLevel(), never compared raw. The tradeoff of closed-by-default
	// at L5+ is that every Critical false-positive stalls the queue item until
	// an operator intervenes.
	FailMode string `yaml:"fail_mode,omitempty" json:"fail_mode,omitempty"`
	// Canaries plants per-kick exfiltration markers in agent prompts and scans
	// agent-visible egress for leaks. Pointer so an omitted `canaries:` key
	// (nil) is distinguishable from an explicit false: nil DEFAULTS ON now that
	// CanaryRegistry.Scan is encoding-aware (#6701, #6720) and no longer misses
	// encoded egress (#6686), while an operator can still opt out with an
	// explicit `canaries: false`. Read via CanariesEnabled(), never dereferenced
	// raw.
	Canaries *bool `yaml:"canaries,omitempty" json:"canaries,omitempty"`
	// BlockAt is the per-surface severity at which an injection or dangerous
	// finding in text by an UNTRUSTED author is withheld from the kick
	// (hivecommons/hive#6685). Keys are ioscan surfaces (issue_body, comment,
	// pr_body, review); values are low/medium/high/critical. A surface left
	// out sits at the default, medium, so any rule that fires withholds the
	// text. Text by a trusted author (the hive's own identities, repo owners
	// and members) always uses the high line regardless of this map. Read via
	// Policy(), which also validates the keys and values.
	BlockAt map[string]string `yaml:"block_at,omitempty" json:"block_at,omitempty"`
	// Classifier controls the LLM-judge semantic prompt-injection classifier
	// that scores text the deterministic rules let through. Its enabled and
	// fail_mode defaults follow the ACMM level (see IoscanClassifierConfig).
	Classifier IoscanClassifierConfig `yaml:"classifier,omitempty" json:"classifier,omitempty"`
	// SourceMemoryDays is how many days an untrusted author and the issue/PR
	// thread stay flagged after their text tripped a High or Critical
	// injection block (hivecommons/hive#19440). Text from a flagged source
	// always goes to the classifier, fail-closed whatever classifier.fail_mode
	// says, and is withheld when no classifier is installed. Pointer so an
	// omitted key (nil) takes the default, 30 days, while an explicit 0
	// turns the memory off. Read via SourceMemoryDaysOrDefault().
	SourceMemoryDays *int `yaml:"source_memory_days,omitempty" json:"source_memory_days,omitempty"`
}

// SourceMemoryDaysOrDefault returns the configured source-memory window in
// days; zero means off.
func (c IoscanConfig) SourceMemoryDaysOrDefault() int {
	if c.SourceMemoryDays == nil {
		return ioscan.DefaultSourceMemoryDays
	}
	if *c.SourceMemoryDays < 0 {
		return 0
	}
	return *c.SourceMemoryDays
}

// IoscanClassifierConfig controls the model-based semantic injection
// classifier that runs after deterministic ioscan redaction.
//
// Enabled is a pointer so an omitted key follows the ACMM pack: on at L4-L6,
// off at L1-L3 and when no level is set. FailMode ("open" or "closed") says
// what happens when the classifier cannot answer (endpoint error, timeout,
// unparseable reply): open passes the rule-cleaned text on, closed withholds
// it. Omitted, it follows ioscan.fail_mode and so the pack: closed at L5-L6.
// Read both via EnabledAtLevel / FailClosedAtLevel, never raw.
//
// Backend names a subscription CLI (e.g. "claude") that runs the classifier
// tool-less instead of the OpenAI-compatible HTTP endpoint; empty keeps the
// HTTP path. Boot refuses a backend ioscan.SupportsToolless rejects. With a
// CLI backend, CLIBudgetPerEval replaces the per-pass budget and
// CLIDailyQuota caps calls per UTC day; zero uses the defaults. Read them
// via CLIBudgetPerEvalOrDefault / CLIDailyQuotaOrDefault. With the HTTP
// endpoint, EndpointCallsPerEval is the per-pass limit instead; read it via
// EndpointCallsPerEvalOrDefault. Both per-pass limits count classifier calls
// (one per untrusted string), not money: text past the limit passes on
// unclassified with a budget_exhausted skip (hivecommons/hive#20763).
type IoscanClassifierConfig struct {
	Enabled          *bool  `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	FailMode         string `yaml:"fail_mode,omitempty" json:"fail_mode,omitempty"`
	Model            string `yaml:"model,omitempty" json:"model,omitempty"`
	Backend          string `yaml:"backend,omitempty" json:"backend,omitempty"`
	CLIBudgetPerEval int    `yaml:"cli_budget_per_eval,omitempty" json:"cli_budget_per_eval,omitempty"`
	CLIDailyQuota    int    `yaml:"cli_daily_quota,omitempty" json:"cli_daily_quota,omitempty"`
	// EndpointCallsPerEval is the classifier call limit per scheduler pass
	// when the classifier uses a model endpoint; zero uses
	// ioscan.DefaultEndpointClassifierCallsPerEval.
	EndpointCallsPerEval int `yaml:"endpoint_calls_per_eval,omitempty" json:"endpoint_calls_per_eval,omitempty"`
	// TimeoutS is the model endpoint request timeout in seconds (1 to
	// ioscan.MaxClassifierTimeoutSeconds); zero uses
	// ioscan.DefaultClassifierTimeoutSeconds. Read it via TimeoutOrDefault
	// (hivecommons/hive#20784).
	TimeoutS       int     `yaml:"timeout_s,omitempty" json:"timeout_s,omitempty"`
	WarnThreshold  float64 `yaml:"warn_threshold,omitempty" json:"warn_threshold,omitempty"`
	BlockThreshold float64 `yaml:"block_threshold,omitempty" json:"block_threshold,omitempty"`
}

// EnabledAtLevel reports whether the classifier runs for a hive at the given
// ACMM level. An explicit enabled wins; otherwise the pack decides.
func (c IoscanClassifierConfig) EnabledAtLevel(level int) bool {
	if c.Enabled != nil {
		return *c.Enabled
	}
	return IoscanClassifierForLevel(level)
}

// CLIBackend returns the configured classifier CLI backend, trimmed; empty
// means the HTTP endpoint path.
func (c IoscanClassifierConfig) CLIBackend() string {
	return strings.TrimSpace(c.Backend)
}

// CLIBudgetPerEvalOrDefault returns the per-pass classifier budget used with
// a CLI backend.
func (c IoscanClassifierConfig) CLIBudgetPerEvalOrDefault() int {
	if c.CLIBudgetPerEval > 0 {
		return c.CLIBudgetPerEval
	}
	return ioscan.DefaultCLIClassifierBudgetPerEval
}

// EndpointCallsPerEvalOrDefault returns the per-pass classifier call limit
// used with a model endpoint.
func (c IoscanClassifierConfig) EndpointCallsPerEvalOrDefault() int {
	if c.EndpointCallsPerEval > 0 {
		return c.EndpointCallsPerEval
	}
	return ioscan.DefaultEndpointClassifierCallsPerEval
}

// TimeoutSecondsOrDefault returns the model endpoint request timeout in
// seconds.
func (c IoscanClassifierConfig) TimeoutSecondsOrDefault() int {
	if c.TimeoutS > 0 {
		return c.TimeoutS
	}
	return ioscan.DefaultClassifierTimeoutSeconds
}

// TimeoutOrDefault returns the model endpoint request timeout.
func (c IoscanClassifierConfig) TimeoutOrDefault() time.Duration {
	return time.Duration(c.TimeoutSecondsOrDefault()) * time.Second
}

// CLIDailyQuotaOrDefault returns the per-UTC-day call quota used with a CLI
// backend.
func (c IoscanClassifierConfig) CLIDailyQuotaOrDefault() int {
	if c.CLIDailyQuota > 0 {
		return c.CLIDailyQuota
	}
	return ioscan.DefaultCLIClassifierDailyQuota
}

// ValidateCLI rejects CLI budget and quota values, and an endpoint call
// limit or request timeout, that cannot be honoured.
// The backend name itself is checked at boot, which refuses it with a log
// line rather than failing config load.
func (c IoscanClassifierConfig) ValidateCLI() error {
	if c.CLIBudgetPerEval < 0 || c.CLIBudgetPerEval > ioscan.DefaultClassifierBudgetPerEval {
		return fmt.Errorf("ioscan.classifier.cli_budget_per_eval: %d is not between 0 and %d", c.CLIBudgetPerEval, ioscan.DefaultClassifierBudgetPerEval)
	}
	if c.CLIDailyQuota < 0 {
		return fmt.Errorf("ioscan.classifier.cli_daily_quota: %d is negative", c.CLIDailyQuota)
	}
	if c.EndpointCallsPerEval < 0 || c.EndpointCallsPerEval > ioscan.MaxEndpointClassifierCallsPerEval {
		return fmt.Errorf("ioscan.classifier.endpoint_calls_per_eval: %d is not between 0 and %d", c.EndpointCallsPerEval, ioscan.MaxEndpointClassifierCallsPerEval)
	}
	// Zero means unset (the default); otherwise 1 to the maximum.
	if c.TimeoutS < 0 || c.TimeoutS > ioscan.MaxClassifierTimeoutSeconds {
		return fmt.Errorf("ioscan.classifier.timeout_s: %d is not between 1 and %d (0 uses the default, %d)", c.TimeoutS, ioscan.MaxClassifierTimeoutSeconds, ioscan.DefaultClassifierTimeoutSeconds)
	}
	return nil
}

// ClassifierEnabledAtLevel reports whether ioscan as a whole and the
// classifier are both on for the given ACMM level.
func (c IoscanConfig) ClassifierEnabledAtLevel(level int) bool {
	return c.IsEnabled() && c.Classifier.EnabledAtLevel(level)
}

// ClassifierFailClosedAtLevel reports whether a classifier that cannot
// answer withholds the text (closed) or passes it on (open). An explicit
// classifier.fail_mode wins; otherwise it follows FailClosedAtLevel, so an
// explicit ioscan.fail_mode and then the ACMM pack decide.
func (c IoscanConfig) ClassifierFailClosedAtLevel(level int) bool {
	if strings.EqualFold(c.Classifier.FailMode, ioscanFailModeClosed) {
		return true
	}
	if strings.EqualFold(c.Classifier.FailMode, ioscanFailModeOpen) {
		return false
	}
	return c.FailClosedAtLevel(level)
}

// IsEnabled reports whether input/output scanning is active. Absent (nil)
// defaults to true (fail-safe): scanning is on unless an operator explicitly
// sets `enabled: false`.
func (c IoscanConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

const ioscanFailModeClosed = "closed"

const ioscanFailModeOpen = "open"

// FailClosed reports whether an explicit fail_mode setting selects closed. It
// ignores the ACMM-level default entirely (an empty FailMode is never closed
// here), so callers that need the effective, level-aware behavior must use
// FailClosedAtLevel instead. It is retained for the config-serialization and
// explicit-override paths that only care about what the operator literally set.
func (c IoscanConfig) FailClosed() bool {
	return strings.EqualFold(c.FailMode, ioscanFailModeClosed)
}

// FailClosedAtLevel reports whether Critical injection findings should block the
// whole kick (fail-closed) instead of only redacting the offending untrusted
// text (fail-open), for a hive at the given ACMM level. An explicit
// fail_mode ("open" or "closed") always wins. When unset, the default is
// resolved from the ACMM pack for the level: closed at L5/L6 (the levels where
// agents can merge), open at L1-L4. The cost of the L5+ closed default is that
// a Critical false-positive stalls the kick until an operator clears it.
func (c IoscanConfig) FailClosedAtLevel(level int) bool {
	if strings.EqualFold(c.FailMode, ioscanFailModeClosed) {
		return true
	}
	if strings.EqualFold(c.FailMode, ioscanFailModeOpen) {
		return false
	}
	if c.FailMode != "" {
		return false
	}
	return strings.EqualFold(IoscanFailModeForLevel(level), ioscanFailModeClosed)
}

// Policy resolves block_at into the ioscan severity matrix. An empty map is
// the shipped default (medium on every surface for untrusted authors).
func (c IoscanConfig) Policy() (ioscan.Policy, error) {
	return ioscan.ParsePolicy(c.BlockAt)
}

// CanariesEnabled reports whether per-kick exfiltration canaries are active.
// Absent (nil) defaults to true now that the egress scan is encoding-aware
// (#6701, #6720); an operator opts out with an explicit `canaries: false`.
func (c IoscanConfig) CanariesEnabled() bool {
	return c.Canaries == nil || *c.Canaries
}

// PlanningConfig gates the Phase 4 planning entry points that fire automatically
// (as opposed to the explicit dashboard "Plan this issue" click, which is always
// available). Today that is the `plan`/`epic` label trigger: an actionable issue
// carrying one of those labels auto-mints an epic and requests decomposition.
type PlanningConfig struct {
	// PlanFromLabel enables the label trigger. Pointer so an omitted key is
	// distinguishable from an explicit false. Omitted and false are both OFF:
	// Hive never auto-detects epics. Even an explicit true is a no-op below L5,
	// because the architect that decomposes the minted epics is not scheduled
	// there.
	PlanFromLabel *bool `yaml:"plan_from_label,omitempty" json:"plan_from_label,omitempty"`
	// MirrorToIssue, when true, posts an approved plan's task checklist as a
	// comment on the epic's source GitHub issue, so people who never open the
	// dashboard can see what the plan is and how far along it is
	// (hivecommons/hive#8011). Off by default: it writes to the issue thread.
	MirrorToIssue bool `yaml:"mirror_to_issue,omitempty" json:"mirror_to_issue,omitempty"`

	// PlanLabels are the issue labels that mean "break this down" (Gate 2
	// only — same as the dashboard 📋 button). Matched case-insensitively.
	// Default DefaultPlanLabel; the previous `plan`/`epic` defaults collided
	// with repos that use `Epic` as taxonomy (RFC hivecommons/hive#7993 §7).
	PlanLabels []string `yaml:"plan_labels,omitempty" json:"plan_labels,omitempty"`
	// DesignLabels are the issue labels that mean "design first": the
	// architect posts a design on the issue, a human approves it
	// (DesignApprovedLabel), THEN it is broken down (Gate 1 → Gate 2).
	// Default DefaultDesignLabel.
	DesignLabels []string `yaml:"design_labels,omitempty" json:"design_labels,omitempty"`
	// DesignApprovedLabel is the label a human applies to approve a posted
	// design. Default DefaultDesignApprovedLabel. Applying a label needs triage
	// on the repo, which is the trust boundary the RFC settled on.
	DesignApprovedLabel string `yaml:"design_approved_label,omitempty" json:"design_approved_label,omitempty"`
	// MaxDesignRevisions caps how many times the architect is asked to revise
	// a design (a human re-applies the design label to request a revision);
	// past it the epic waits on a human. 0 = DefaultMaxDesignRevisions.
	MaxDesignRevisions int `yaml:"max_design_revisions,omitempty" json:"max_design_revisions,omitempty"`
	// MaxConcurrentDesigns caps how many designs may be in flight (posted, not
	// yet approved) at once so labeling a backlog does not starve the
	// architect's other work. 0 = DefaultMaxConcurrentDesigns.
	MaxConcurrentDesigns int `yaml:"max_concurrent_designs,omitempty" json:"max_concurrent_designs,omitempty"`
}

// Defaults for the planning label trigger (RFC hivecommons/hive#7993). The
// trigger labels are deliberately prefixed so they cannot collide with a
// repo's own `epic`/`plan` taxonomy.
const (
	DefaultPlanLabel            = "hive-plan"
	DefaultDesignLabel          = "hive-design"
	DefaultDesignApprovedLabel  = "design-approved"
	DefaultMaxDesignRevisions   = 3
	DefaultMaxConcurrentDesigns = 3
)

// PlanLabelsOrDefault returns the configured plan labels or the default set.
func (p PlanningConfig) PlanLabelsOrDefault() []string {
	if len(p.PlanLabels) > 0 {
		return p.PlanLabels
	}
	return []string{DefaultPlanLabel}
}

// DesignLabelsOrDefault returns the configured design labels or the default set.
func (p PlanningConfig) DesignLabelsOrDefault() []string {
	if len(p.DesignLabels) > 0 {
		return p.DesignLabels
	}
	return []string{DefaultDesignLabel}
}

// DesignApprovedLabelOrDefault returns the approval label or its default.
func (p PlanningConfig) DesignApprovedLabelOrDefault() string {
	if p.DesignApprovedLabel != "" {
		return p.DesignApprovedLabel
	}
	return DefaultDesignApprovedLabel
}

// MaxDesignRevisionsOrDefault returns the revision cap or its default.
func (p PlanningConfig) MaxDesignRevisionsOrDefault() int {
	if p.MaxDesignRevisions > 0 {
		return p.MaxDesignRevisions
	}
	return DefaultMaxDesignRevisions
}

// MaxConcurrentDesignsOrDefault returns the concurrency cap or its default.
func (p PlanningConfig) MaxConcurrentDesignsOrDefault() int {
	if p.MaxConcurrentDesigns > 0 {
		return p.MaxConcurrentDesigns
	}
	return DefaultMaxConcurrentDesigns
}

// RetroConfig gates the post-completion retro lane. It is off by
// default: an absent `retro:` block or `enabled: false` yields zero behavior
// change. When enabled, the lane periodically scans done/closed beads that have
// a closed/merged PR association, reconstructs a compact trajectory from local
// ledgers, and files rule-based findings as advisory beads. analysis_model is
// additionally opt-in; when empty, no model is called and only deterministic
// phase-1 behavior runs.
type RetroConfig struct {
	Enabled             bool   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	ScanIntervalS       int    `yaml:"scan_interval_s,omitempty" json:"scan_interval_s,omitempty"`
	MaxFixAttempts      int    `yaml:"max_fix_attempts,omitempty" json:"max_fix_attempts,omitempty"`
	MaxKicks            int    `yaml:"max_kicks,omitempty" json:"max_kicks,omitempty"`
	LongStallDays       int    `yaml:"long_stall_days,omitempty" json:"long_stall_days,omitempty"`
	RecentClosedWindowS int    `yaml:"recent_closed_window_s,omitempty" json:"recent_closed_window_s,omitempty"`
	AnalysisModel       string `yaml:"analysis_model,omitempty" json:"analysis_model,omitempty"`
}

const (
	DefaultAutonomyPromoteAfter = 3
	DefaultAutonomyDemoteOn     = "rollback"
	DefaultAutonomyCooldownDays = 7
	MaxACMMLevel                = 6
	MinACMMLevel                = 1
)

type AutonomyConfig struct {
	AutoPromote  bool   `yaml:"auto_promote,omitempty" json:"auto_promote,omitempty"`
	AutoDemote   bool   `yaml:"auto_demote,omitempty" json:"auto_demote,omitempty"`
	PromoteAfter int    `yaml:"promote_after,omitempty" json:"promote_after,omitempty"`
	DemoteOn     string `yaml:"demote_on,omitempty" json:"demote_on,omitempty"`
	MaxLevel     int    `yaml:"max_level,omitempty" json:"max_level,omitempty"`
	CooldownDays int    `yaml:"cooldown_days,omitempty" json:"cooldown_days,omitempty"`
}

// AutonomyDemoteOnValues lists the canonical (lower-case) values accepted for
// autonomy.demote_on, in the order the Settings dialog presents them.
func AutonomyDemoteOnValues() []string {
	return []string{"rollback", "rework", "either"}
}

// CanonicalAutonomyDemoteOn trims and lower-cases v and reports whether the
// result is a recognised autonomy.demote_on value. The empty string is
// accepted and means "use the default".
func CanonicalAutonomyDemoteOn(v string) (string, bool) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return "", true
	}
	for _, known := range AutonomyDemoteOnValues() {
		if v == known {
			return v, true
		}
	}
	return v, false
}

func (a AutonomyConfig) EffectivePromoteAfter() int {
	if a.PromoteAfter > 0 {
		return a.PromoteAfter
	}
	return DefaultAutonomyPromoteAfter
}

func (a AutonomyConfig) EffectiveDemoteOn() string {
	if strings.TrimSpace(a.DemoteOn) != "" {
		return strings.ToLower(strings.TrimSpace(a.DemoteOn))
	}
	return DefaultAutonomyDemoteOn
}

func (a AutonomyConfig) EffectiveCooldownDays() int {
	if a.CooldownDays > 0 {
		return a.CooldownDays
	}
	return DefaultAutonomyCooldownDays
}

func (a AutonomyConfig) EffectiveMaxLevel(hiveCeiling int) int {
	maxLevel := a.MaxLevel
	if maxLevel <= 0 {
		maxLevel = MaxACMMLevel
	}
	if hiveCeiling > 0 && maxLevel > hiveCeiling {
		maxLevel = hiveCeiling
	}
	if maxLevel > MaxACMMLevel {
		maxLevel = MaxACMMLevel
	}
	if maxLevel < MinACMMLevel {
		maxLevel = MinACMMLevel
	}
	return maxLevel
}

// planFromLabelMinACMM is the lowest ACMM level at which the label trigger fires
// when explicitly enabled (it is never on by default). It matches planning.PlanningMinACMMLevel: the architect agent that
// decomposes the minted epics only has a cadence at L5 (4h) and L6 (15m), so
// below L5 a minted epic would sit in decompose_pending forever. It is duplicated
// here (rather than imported) to avoid a config→planning import cycle.
const planFromLabelMinACMM = 5

// PlanFromLabelEnabled reports whether the label trigger should fire, given the
// hive's ACMM level. The trigger is OFF by default and must be explicitly
// enabled (`plan_from_label: true`): the label path hands the issue (title,
// labels and URL — the architect reads the body itself) to the architect's kick
// prompt with no per-kick review, so a maintainer merely labeling an attacker's
// issue would otherwise auto-fire attacker-controlled text into the
// highest-autonomy agent. Making it opt-in forces an operator to
// consciously accept that. When explicitly enabled, planning's own
// PlanIssuesFromLabels still applies a hard L5+ no-op (the architect that
// decomposes epics only has a cadence at L5/L6), so enabling it below L5 is
// inert — defense in depth that cannot be overridden away.
func (p PlanningConfig) PlanFromLabelEnabled(acmmLevel int) bool {
	if p.PlanFromLabel != nil {
		return *p.PlanFromLabel && acmmLevel >= planFromLabelMinACMM
	}
	return false
}

// ClassifierConfig makes the tier-classification keyword lists (pkg/classify)
// config-driven and dashboard-visible, mirroring how per-agent lane_keywords
// drive lane routing. Both fields are optional: when a list is empty, the
// classifier keeps its built-in default for that tier, so an absent
// `classifier:` block is byte-for-byte the old hardcoded behavior. Wired via
// classify.SetTierKeywords from cmd/hive.
type ClassifierConfig struct {
	// SimpleKeywords are title substrings that classify an issue as Tier
	// "Simple" (→ haiku). Empty keeps the built-in default set.
	SimpleKeywords []string `yaml:"simple_keywords,omitempty" json:"simple_keywords,omitempty"`
	// ComplexSignals are title substrings that classify an issue as Tier
	// "Complex" (→ opus). Empty keeps the built-in default set.
	ComplexSignals []string `yaml:"complex_signals,omitempty" json:"complex_signals,omitempty"`
}

// IntentConfig controls intent-verification reporting and merge-gate
// enforcement. The zero value is report-only with built-in path patterns, so an
// absent intent: block preserves existing merge eligibility behavior.
type IntentConfig struct {
	Enforce bool `yaml:"enforce,omitempty" json:"enforce,omitempty"`
	// Shadow evaluates the intent gate as if enforce were on without acting
	// on it, recording shadow.intent.would_have_blocked on the evidence
	// bundle. It never blocks a merge and is ignored when Enforce is on.
	Shadow                bool     `yaml:"shadow,omitempty" json:"shadow,omitempty"`
	AlignmentModel        string   `yaml:"alignment_model,omitempty" json:"alignment_model,omitempty"`
	TestPathPatterns      []string `yaml:"test_path_patterns,omitempty" json:"test_path_patterns,omitempty"`
	DocsPathPatterns      []string `yaml:"docs_path_patterns,omitempty" json:"docs_path_patterns,omitempty"`
	GuardrailPathPatterns []string `yaml:"guardrail_path_patterns,omitempty" json:"guardrail_path_patterns,omitempty"`
	FeatureSignals        []string `yaml:"feature_signals,omitempty" json:"feature_signals,omitempty"`
}

// VariablesConfig declares operator-defined ${VAR} substitutions and the trust
// policy for resolvers that execute code or do network I/O. It drives the
// pluggable resolve engine (pkg/resolve) used by both config-load and per-kick
// template substitution. Absent (the default) means env-only substitution,
// byte-identical to hive's legacy behavior.
type VariablesConfig struct {
	// Security gates script/http resolvers. Honored ONLY from the trusted config
	// seed — the dashboard overlay's Security block is discarded on load so a
	// user-editable overlay can never enable code execution or network access.
	Security VarSecurityConfig `yaml:"security,omitempty"`
	// Defs maps a variable name (used as ${name}) to its definition.
	Defs map[string]VarDef `yaml:"defs,omitempty"`
}

// VarSecurityConfig is the resolver trust model. Defaults are deny.
type VarSecurityConfig struct {
	AllowExec     bool     `yaml:"allow_exec,omitempty"`
	AllowHTTP     bool     `yaml:"allow_http,omitempty"`
	HTTPAllowlist []string `yaml:"http_allowlist,omitempty"`
	ExecTimeoutS  int      `yaml:"exec_timeout_s,omitempty"`
	HTTPTimeoutS  int      `yaml:"http_timeout_s,omitempty"`

	// AllowGitHubPrompt gates the GitHub-repo prompt-source feature (agents may
	// source their kick prompt from a repo). Like AllowExec/AllowHTTP it is honored
	// ONLY from the trusted config seed — the dashboard overlay's Security block is
	// discarded on load, so a user-editable overlay can never enable this or widen
	// the allowlist. Default false (deny).
	AllowGitHubPrompt bool `yaml:"allow_github_prompt,omitempty"`
	// GitHubPromptAllowlist is the set of "owner/repo" slugs an agent's
	// prompt_source may read from. Required (non-empty) for the feature to work:
	// an empty allowlist denies all repos even when AllowGitHubPrompt is true. This
	// bounds the blast radius to repos the operator explicitly trusts, so the
	// feature cannot be used to read every repo the App happens to be installed on.
	GitHubPromptAllowlist []string `yaml:"github_prompt_allowlist,omitempty"`
	// OwnerGitHubPromptRepos is the owner-approved subset of the hive's own
	// managed repos that prompt_source and definition_source may read from,
	// each approved on its own from the dashboard (hivecommons/hive#18490).
	// Unlike GitHubPromptAllowlist it needs no AllowGitHubPrompt, and an entry
	// counts only while the repo is still in project.repos. Written only by the
	// owner-only dashboard endpoint through Save; the overlay cannot set it.
	// See owner_prompt_repos.go.
	OwnerGitHubPromptRepos []OwnerPromptRepo `yaml:"owner_github_prompt_repos,omitempty"`
}

type ProjectConfig struct {
	Org         string   `yaml:"org"`
	Name        string   `yaml:"name"`
	Repos       []string `yaml:"repos"`
	AIAuthor    string   `yaml:"ai_author"`
	PrimaryRepo string   `yaml:"primary_repo"`
	OpenPRs     *bool    `yaml:"open_prs,omitempty"`
	// PlainTextAgentFooter omits emoji from agent attribution footers.
	PlainTextAgentFooter bool `yaml:"plain_text_agent_footer,omitempty" json:"plain_text_agent_footer,omitempty"`
	// Forge selects the source forge for this project: "github" (default) or
	// "gitlab". It is additive — an absent value means GitHub, so existing
	// GitHub-only configs are unaffected. Use ForgeKind() to read it with the
	// default applied.
	Forge string `yaml:"forge,omitempty"`
	// IssueFilter controls admission by label, reporter, and agent proposal
	// markers. The require_labels allow-list is optional; the proposal gate
	// defaults to strategist/outreach markers. See IssueFilterConfig.
	IssueFilter IssueFilterConfig `yaml:"issue_filter,omitempty"`
	// AgentIssueDecisionPolicy is "resolve" (default) or "escalate". Resolve
	// keeps Hive-authored issues actionable when the only parking reason is a
	// non-risk engineering choice (sequencing, naming, numbering, config shape,
	// or approach A vs B). Risk questions still park at stage/085. Unset and
	// an explicit "resolve" differ in one case: a park that comes only from
	// the Summary "What I need from you" wording (no --needs-decision) is
	// lifted only when "resolve" is set explicitly (hivecommons/hive#22304).
	AgentIssueDecisionPolicy string `yaml:"agent_issue_decision_policy,omitempty" json:"agent_issue_decision_policy,omitempty"`
	// CheckoutsDir is a host-local directory holding one checkout per monitored
	// repo, as "<CheckoutsDir>/<repo name>" — the bare name from Repos, without
	// the org. It is how an operator supplies the per-repo checkout root the
	// AGENTS.md convention needs (kubestellar/hive#5227): Hive agents work over
	// the API and keep no clones of their own, so without this there is no local
	// path for the scheduler to read a repo's AGENTS.md from.
	//
	// Optional and additive. Empty (the default) means no checkout root, which
	// is exactly the previous behavior — AGENTS.md injection stays a no-op. A
	// directory that is absent or holds no AGENTS.md is also a no-op; nothing
	// here can fail a kick. See CheckoutRootFor.
	CheckoutsDir string `yaml:"checkouts_dir,omitempty"`

	// AgentsMdMaxBytes caps the rendered AGENTS.md block prepended to a kick
	// (#12129). The block is cut at heading boundaries — whole sections are
	// kept or dropped, never clipped mid-rule — and when anything is dropped
	// the kick carries a one-line warning naming the omitted sections and the
	// scheduler logs it. Zero means the agentsmd default (32768, or
	// HIVE_AGENTS_MD_MAX_BYTES when set); values below 2048 are raised to
	// 2048 and values above the 262144 hard ceiling are lowered to it.
	// repos.<repo>.agents_md_max_bytes overrides this per repo (#18495).
	AgentsMdMaxBytes int `yaml:"agents_md_max_bytes,omitempty"`

	// Style is the hive-wide house style: a short list of how-to-change rules
	// prepended to every kick on every backend. A managed repo's HIVE_STYLE.md
	// overrides it; when both this and StyleFile are empty the built-in text
	// applies. Inline text wins over StyleFile. See docs/house-style.md.
	Style string `yaml:"style,omitempty"`
	// StyleFile is a path on the hive host holding the hive-wide house style;
	// used when Style is empty.
	StyleFile string `yaml:"style_file,omitempty"`
	// StyleMaxBytes caps each house-style candidate; a larger file is skipped
	// (not clipped) and the next source applies. Zero means 4096; values below
	// 512 are raised to 512.
	StyleMaxBytes int `yaml:"style_max_bytes,omitempty"`

	// PausedRepos is the per-repo agent pause: the repos in Repos that are
	// currently quiet. It is a RUN-STATE, and deliberately a SEPARATE list
	// rather than a field on a per-repo object, because #6111 (per-repo ACMM
	// levels) proposes turning Repos from []string into objects — this feature
	// must neither depend on that decision nor pre-empt it. A repo listed here
	// stays in Repos: it keeps its dashboard card and its ACMM eval, and only
	// agent activity stops. See RepoPause in repo_pause.go.
	//
	// Optional and additive. Absent — the state of every existing config —
	// means nothing is paused and the hive behaves exactly as before.
	PausedRepos []RepoPause `yaml:"paused_repos,omitempty"`
	// ReferenceRepos are repositories agents may STUDY but do not manage
	// (hivecommons/hive#18015): explicit owner/name entries, read-only by
	// default, with a rare per-entry opt-in for opening issues/PRs. They are
	// NOT in Repos: no work is enumerated from them, no ACMM eval runs on
	// them, and writes to them are refused unless opted in. See
	// reference_repos.go.
	ReferenceRepos []ReferenceRepo `yaml:"reference_repos,omitempty" json:"reference_repos,omitempty"`
	// RemoteWriteIdentity picks which GitHub identity the hive writes to its
	// write-tier reference repos as (hivecommons/hive#18196 follow-up):
	// "bot" (the default when empty) posts as the hive's GitHub App on a
	// granted repo whose owner installed that App themselves and as the hive
	// owner's connected account elsewhere; "bot_only" posts as the App where
	// it is installed and is read-only elsewhere; "owner" always posts as the
	// hive owner's connected account. See remote_write_identity.go.
	RemoteWriteIdentity string `yaml:"remote_write_identity,omitempty" json:"remote_write_identity,omitempty"`
	// RepoPolicies stores optional per-repository policy overrides keyed by
	// repo name. project.repos remains the watched-repo identity list; this
	// sidecar list lets existing string-list configs keep round-tripping.
	RepoPolicies []RepoPolicy `yaml:"repo_policies,omitempty" json:"repo_policies,omitempty"`
	// WorkflowBindings assigns stored workflow models to repositories
	// (hivecommons/hive#17620). Unbound repositories use hive-default.
	WorkflowBindings []WorkflowBinding `yaml:"workflow_bindings,omitempty" json:"workflow_bindings,omitempty"`
	// WritingGuide is the hive owner's instruction for how the issues, PRs and
	// reviews its agents write should READ — length, structure, register — as
	// free text (hivecommons/hive#7667). It is rendered into every default
	// policy template that files an issue or PR, as ${WRITING_GUIDE},
	// immediately before the body template the agent is told to fill in. That
	// position is the point: a style rule in AGENTS.md arrives as background
	// knowledge and loses to the template that sits in the prompt, so the rule
	// has to sit next to the template. Review prompts built in Go receive the
	// same rendered section.
	//
	// Empty (the default) renders nothing, so a hive that never sets it gets
	// byte-identical prompts. See WritingGuideSection.
	WritingGuide string `yaml:"writing_guide,omitempty"`

	// LabelDrivenApprovalLabels, LabelDrivenTrustOrgMembers and
	// LabelDrivenTrustedBots configure label-driven approval
	// (hivecommons/hive#11313) on repos that set
	// project.repo_policies[].label_driven. They have no effect on any other
	// repo. See LabelDrivenApprovalLabels / LabelDrivenTrust in repo_policy.go.
	LabelDrivenApprovalLabels  []string `yaml:"label_driven_approval_labels,omitempty" json:"label_driven_approval_labels,omitempty"`
	LabelDrivenTrustOrgMembers *bool    `yaml:"label_driven_trust_org_members,omitempty" json:"label_driven_trust_org_members,omitempty"`
	LabelDrivenTrustedBots     []string `yaml:"label_driven_trusted_bots,omitempty" json:"label_driven_trusted_bots,omitempty"`
	// LabelDrivenSupersedeParkActors are automation logins (a lifecycle bot
	// such as github-actions[bot]) whose park labels a later trusted
	// acceptance removes on label-driven repos (hivecommons/hive#13605).
	// Empty (the default) keeps Hive from removing any park label it did not
	// add. Per-repo override: repo_policies[].label_driven_supersede_park_actors.
	LabelDrivenSupersedeParkActors []string `yaml:"label_driven_supersede_park_actors,omitempty" json:"label_driven_supersede_park_actors,omitempty"`
}

const (
	ProjectAgentIssueDecisionResolve  = "resolve"
	ProjectAgentIssueDecisionEscalate = "escalate"
)

func (p ProjectConfig) EffectiveAgentIssueDecisionPolicy() string {
	if strings.EqualFold(strings.TrimSpace(p.AgentIssueDecisionPolicy), ProjectAgentIssueDecisionEscalate) {
		return ProjectAgentIssueDecisionEscalate
	}
	return ProjectAgentIssueDecisionResolve
}

const MaxWritingGuideBytes = 64 * 1024

func ValidateWritingGuide(v string) error {
	if len([]byte(v)) > MaxWritingGuideBytes {
		return fmt.Errorf("project.writing_guide is %d bytes, over the %d byte limit", len([]byte(v)), MaxWritingGuideBytes)
	}
	return nil
}

// WritingGuideSection renders project.writing_guide as the prompt paragraph
// ${WRITING_GUIDE} expands to, or "" when no guide is set (hivecommons/hive#7667).
//
// The header names the guide's authority (the hive owner), its scope (every
// issue body, PR body and review comment the agent writes in this session —
// the variable appears once per template, ahead of the first body template, and
// the later ones in the same policy are covered by this sentence) and its
// limit: it governs how the body reads (wording, plainness, length, tone),
// never what the policy requires it to contain or the order the template puts
// it in. The body template stays authoritative: every section, field and piece
// of evidence appears in the template's order, and the guide never drops,
// renames or reorders a section. The one structural thing a guide may do is
// ask for a high-level summary, which goes above the template's first section
// as an addition. The earlier wording listed "structure" as the guide's while
// also pinning every template section, so an agent given a summary-first guide
// could not tell whether a summary was allowed and left it out
// (hivecommons/hive#9747). Agents then wrote that summary, and the title, for
// a reader who already knew the code, because the preamble asked only for the
// summary's placement and never for its audience; it now names the audience —
// the opening paragraph and the title must make sense to a newcomer (what the
// thing is, what changed, why it matters), with the technical detail left to
// the sections below (hivecommons/hive#9926). The quality policy demands evidence and a guide may
// ask for evidence under a fold; the limit is what keeps those from reading as
// a contradiction.
func (p *ProjectConfig) WritingGuideSection() string {
	guide := strings.TrimSpace(p.WritingGuide)
	if guide == "" {
		return ""
	}
	return "WRITING GUIDE (set by this hive's owner in project.writing_guide). Every issue body, PR body and review comment you write in this session MUST follow it. " +
		"It governs how the body reads — wording, plainness, length, tone — not what it contains or the order the template puts it in: keep every section, field and piece of evidence the template below asks for, in the template's order, and never drop, rename or reorder a template section. " +
		"If the guide asks for a summary or overview, write it at the top, before the template's first section, as an addition; the template's sections still follow in full below it. " +
		"Write that opening paragraph and the title for a newcomer who does not know this codebase: say what the thing is, what the problem or change is, and why it matters to a user, in plain words, with no internal names, file paths or jargon left unexplained. " +
		"The technical detail then follows unchanged in the template's sections below, and this preamble outranks the style of any example or past issue/PR you were shown.\n\n" +
		guide + "\n"
}

const (
	// ForgeGitHub is the default forge kind (GitHub / GHE).
	ForgeGitHub = "github"
	// ForgeGitLab selects the GitLab forge (gitlab.com or self-managed).
	ForgeGitLab = "gitlab"
	// ForgeGitea selects the Gitea forge (self-managed).
	ForgeGitea = "gitea"
	// ForgeForgejo selects the Forgejo forge (self-managed or Codeberg).
	ForgeForgejo = "forgejo"
)

// ForgeKind returns the configured forge kind, defaulting to ForgeGitHub when
// unset so existing GitHub-only configs keep working unchanged.
func (p *ProjectConfig) ForgeKind() string {
	if p.Forge == "" {
		return ForgeGitHub
	}
	return p.Forge
}

// CheckoutRootFor returns the host-local checkout root for one monitored repo,
// or "" when none is configured. repo may be a bare name ("hive") or an
// org-qualified slug ("hivecommons/hive"); only the name portion is used, since
// CheckoutsDir is keyed by bare repo name.
//
// Returning "" is the no-op case and is deliberately the default: a hive that
// never sets checkouts_dir behaves exactly as it did before this existed.
func (p *ProjectConfig) CheckoutRootFor(repo string) string {
	dir := strings.TrimSpace(p.CheckoutsDir)
	name := strings.TrimSpace(repo)
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	if dir == "" || name == "" {
		return ""
	}
	// Refuse a name that would escape CheckoutsDir. A repo name comes from
	// config rather than from a forge, but this is a filesystem path built from
	// a string and the guard costs nothing.
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return ""
	}
	return filepath.Join(dir, name)
}

// PRsAllowed returns whether agents may open pull requests. Defaults to true.
func (p *ProjectConfig) PRsAllowed() bool {
	if p.OpenPRs != nil {
		return *p.OpenPRs
	}
	return true
}

type PoliciesConfig struct {
	Repo         string        `yaml:"repo"`
	Branch       string        `yaml:"branch"`
	Path         string        `yaml:"path"`
	PollInterval time.Duration `yaml:"poll_interval"`
	LocalDir     string        `yaml:"local_dir"`
}

// ValidExplainModes are the accepted explain_mode values. "" means "inherit the
// hive-wide default"; it is valid on an agent but is not a mode in itself.
var ValidExplainModes = map[string]bool{
	"":               true,
	ExplainModeOff:   true,
	ExplainModeBrief: true,
	ExplainModeFull:  true,
}

// ValidateExplainMode reports whether v is an accepted explain_mode value.
func ValidateExplainMode(v string) bool { return ValidExplainModes[v] }

// Explain-mode default sources reported by ExplainModeDefaultSource. Both are
// safe to show in the dashboard and to log.
const (
	// ExplainModeSourceConfig means governor.explain_mode set the default.
	ExplainModeSourceConfig = "config"
	// ExplainModeSourceEnv means the ExplainModeEnvVar environment variable
	// set the default because governor.explain_mode is unset.
	ExplainModeSourceEnv = "env:" + ExplainModeEnvVar
)

// ResolveExplainModeDefault returns the hive-wide default explain mode applied
// to agents that leave explain_mode unset.
//
// Governor config wins over the environment, with the env var kept as the
// fallback for hives that already set it — the same precedence, and for the
// same reason, as the backup encryption key (see BackupConfig.ResolveKey).
// HIVE_EXPLAIN_MODE is set on the DEPLOYMENT, and a hosted spoke owner has no
// deployment-env access, so a knob that lives only in the environment is
// unreachable for exactly the operators who go looking for it and find nothing
// (#4712). Putting it in governor config puts it in the dashboard's Settings →
// Governor form, next to the other hive-wide agent defaults.
//
// An unrecognized value in either place resolves to off, matching
// resolveExplainMode's rule that a typo degrades to today's behaviour rather
// than to a mode nobody asked for.
func (g GovernorConfig) ResolveExplainModeDefault() string {
	mode, _ := g.resolveExplainModeDefault()
	return mode
}

// ExplainModeDefaultSource reports WHERE the hive-wide default came from —
// ExplainModeSourceConfig, ExplainModeSourceEnv, or "" when neither sets one
// (so agents fall through to off). The dashboard shows this so an operator can
// tell a default they set from one the deployment set for them, which is the
// question that produced #4712 in the first place.
func (g GovernorConfig) ExplainModeDefaultSource() string {
	_, source := g.resolveExplainModeDefault()
	return source
}

func (g GovernorConfig) resolveExplainModeDefault() (mode, source string) {
	if v := strings.TrimSpace(g.ExplainMode); v != "" {
		return normalizeExplainMode(v), ExplainModeSourceConfig
	}
	if v := strings.TrimSpace(os.Getenv(ExplainModeEnvVar)); v != "" {
		return normalizeExplainMode(v), ExplainModeSourceEnv
	}
	return ExplainModeOff, ""
}

// normalizeExplainMode maps any value to one the kick path can act on,
// collapsing typos and unknown modes to off.
func normalizeExplainMode(v string) string {
	switch v {
	case ExplainModeBrief, ExplainModeFull:
		return v
	default:
		return ExplainModeOff
	}
}

// ValidCavemanModes are the accepted caveman_mode values. "" means "caveman
// disabled"; it is valid on an agent but is not a mode in itself.
var ValidCavemanModes = map[string]bool{
	"":       true,
	"lite":   true,
	"full":   true,
	"ultra":  true,
	"wenyan": true,
}

// ValidateCavemanMode reports whether v is an accepted caveman_mode value.
func ValidateCavemanMode(v string) bool { return ValidCavemanModes[v] }

// ValidJevModes are the accepted jev_mode values. "" is the same as "off".
var ValidJevModes = map[string]bool{
	"":            true,
	JevModeOff:    true,
	JevModeAssist: true,
}

// ValidateJevMode reports whether v is an accepted jev_mode value.
func ValidateJevMode(v string) bool { return ValidJevModes[v] }

// JevAssistEnabled reports whether the named agent has jev_mode: assist. It
// reads the live config so a dashboard toggle takes effect on the agent's
// next decision call, mirroring IsRepoPaused / AgentServesRepo.
func (c *Config) JevAssistEnabled(agent string) bool {
	if c == nil {
		return false
	}
	a, ok := c.Agents[agent]
	return ok && a.JevEnabled()
}

// ValidateKickTemplateName gates the SHAPE of a kick_template value: it is a
// bare file name that the scheduler looks up under the policy directories and
// the embedded defaults, never a path. Empty is fine (convention lookup). A
// value carrying a path separator or ".." is refused at load/save time — the
// scheduler joins it under /data/policies and the cloned examples dir, so a
// path would read outside them. Whether the NAME resolves to a file is a
// separate, softer question (a template can legitimately be created later by
// the prompt editor), answered with a warning by
// scheduler.WarnDanglingKickTemplates and shown in the prompt editor
// (hivecommons/hive#7390).
// MaxBobSessionLabelLen bounds bob reporting labels:
// governor.bob.session_prefix + <agent> and agents.<name>.bob.session_label.
const MaxBobSessionLabelLen = 64

// MaxBobDisplayNameLen bounds the legacy agents.<name>.bob_display_name alias.
const MaxBobDisplayNameLen = MaxBobSessionLabelLen

// ValidateBobSessionLabel checks an optional bob reporting label component.
// Empty is valid. Non-empty values must be at most MaxBobSessionLabelLen bytes
// of ASCII letters, digits, '-', '_' or '.', so the label is safe in env vars,
// file names, Bob --instance-id, and report keys.
func ValidateBobSessionLabel(field, v string) error {
	if v == "" {
		return nil
	}
	if len(v) > MaxBobSessionLabelLen {
		return fmt.Errorf("%s %q is longer than %d characters", field, v, MaxBobSessionLabelLen)
	}
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
		default:
			return fmt.Errorf("%s %q contains %q (allowed: letters, digits, '-', '_', '.')", field, v, r)
		}
	}
	return nil
}

// ValidateBobDisplayName checks the legacy flat bob reporting label.
func ValidateBobDisplayName(v string) error {
	return ValidateBobSessionLabel("bob_display_name", v)
}

func ValidateKickTemplateName(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	if strings.ContainsAny(v, `/\`) || strings.Contains(v, "..") {
		return fmt.Errorf("invalid kick_template %q: must be a bare file name such as scanner-holdgated.md, not a path", v)
	}
	return nil
}

// ReviewModelSelection is the outcome of ReviewModelsConfig.Select: the
// backend/model a review should run with, and whether that came from the
// configured fallback rather than the pool. Skip is the "skip" fallback with
// no eligible pool entry: no model, and the review is not dispatched.
// RequiresHuman is the "requires_human" fallback in the same situation: the
// pinned model is returned so the caller can still name it, but the review
// should be marked for a person instead of dispatched as independent.
type ReviewModelSelection struct {
	Backend string
	Model   string
	// Effort is the chosen pool entry's reasoning effort; empty under a
	// fallback, which runs the reviewer's own model as launched.
	Effort        string
	Fallback      bool
	Skip          bool
	RequiresHuman bool
}

// SelectReviewModel picks the first pool entry of r that is not excluded
// against the PR's author model, exactly as the cadence kick's `review_with=`
// annotation does. pinnedBackend/pinnedModel are the reviewer agent's own
// launch backend and model, returned under the "pinned" (default) fallback.
// Author and candidate models are compared normalized (modelfamily.Normalize),
// and family on the vendor prefix (modelfamily.Family). An empty pool with no
// exclusions configured still returns the pinned model as a fallback, so a
// caller that wants "no instruction" must check Configured() first.
//
// A package function rather than a method because ReviewModelsConfig is
// defined in the stdlib-only pkg/crux/config leaf and the model-family
// normalizer lives on the Hive side (hivecommons/hive#13536).
func SelectReviewModel(r ReviewModelsConfig, authorModel, pinnedBackend, pinnedModel string) ReviewModelSelection {
	author := modelfamily.Normalize(authorModel)
	authorFamily := modelfamily.Family(author)
	for _, entry := range r.Pool {
		candidate := modelfamily.Normalize(entry.Model)
		if r.ExcludeAuthorModelEnabled() && candidate == author {
			continue
		}
		if r.ExcludeAuthorFamily && modelfamily.Family(candidate) == authorFamily {
			continue
		}
		return ReviewModelSelection{Backend: strings.TrimSpace(entry.Backend), Model: strings.TrimSpace(entry.Model), Effort: strings.TrimSpace(entry.Effort)}
	}
	switch r.EffectiveFallback() {
	case ReviewModelsFallbackSkip:
		return ReviewModelSelection{Fallback: true, Skip: true}
	case ReviewModelsFallbackRequiresHuman:
		return ReviewModelSelection{Backend: strings.TrimSpace(pinnedBackend), Model: strings.TrimSpace(pinnedModel), Fallback: true, RequiresHuman: true}
	default:
		return ReviewModelSelection{Backend: strings.TrimSpace(pinnedBackend), Model: strings.TrimSpace(pinnedModel), Fallback: true}
	}
}

func ValidateReviewModelsFallback(v string) bool {
	switch strings.TrimSpace(v) {
	case "", ReviewModelsFallbackPinned, ReviewModelsFallbackSkip, ReviewModelsFallbackRequiresHuman:
		return true
	default:
		return false
	}
}

const cadenceTargetSeparator = "|"

// CadenceTargetKey returns the persisted governor cadence/last-kick key for an
// agent, optionally scoped to a repo. Empty repo preserves the legacy agent key.
func CadenceTargetKey(agent, repo string) string {
	if repo == "" {
		return agent
	}
	return agent + cadenceTargetSeparator + repo
}

// SplitCadenceTargetKey separates a governor cadence/last-kick key into agent
// and repo. Keys without a repo are the legacy aggregate shape.
func SplitCadenceTargetKey(key string) (agent, repo string) {
	agent, repo, ok := strings.Cut(key, cadenceTargetSeparator)
	if !ok {
		return key, ""
	}
	return agent, repo
}

// AgentSandboxGateWarnings reports the sandbox misconfigurations that the
// two-gate opt-in otherwise makes SILENT. Empty means nothing to say.
//
// SandboxEnabled (above) requires BOTH agent_sandbox.enabled AND a per-agent
// sandbox.enabled: true. That second gate is deliberate — a sandboxed agent
// runs a completely different execution model (no tmux CLI at all; every kick
// is a podman run against the primary repo), and startSandboxKickLocked in
// pkg/agent has NO fallback to tmux: an agent flipped on without a resolvable
// image fails every kick outright. So the gate is not something to quietly
// collapse.
//
// What it must not do is stay invisible. The dashboard's Security tab writes
// only the GLOBAL flag (handleGovernorSecurity), and it is the only sandbox
// control the UI offers — so an owner can turn "agent sandbox" on, be told the
// setting was updated, and have every agent keep running unconfined. The
// response's own sandboxedAgents field stays 0 and nothing explains why.
//
// #4918 is what that silence costs. An agent doing correct work on an assigned
// third-party repo ran that repo's test suite, a hook escaped its stubs, and
// `rpm-ostree kargs` reached the operator's real deployment. An operator who
// had flipped the sandbox toggle on would reasonably believe they were covered.
//
// These are WARNINGS, not validation errors: every state described here is a
// legal config, and refusing to boot on it would turn a diagnostic into an
// outage.
func AgentSandboxGateWarnings(cfg *Config) []string {
	return AgentSandboxGateReport(cfg).Warnings
}

// AgentSandboxGateReport is AgentSandboxGateWarnings plus the preflight
// findings kept apart per runtime, so callers can attribute them to the agents
// on that runtime without parsing strings. Warnings is the same flat list.
func AgentSandboxGateReport(cfg *Config) SandboxGateReport {
	if cfg == nil || !cfg.AgentSandbox.Enabled {
		// The sandbox is off globally. That is the documented default and the
		// posture the docs describe; it is not a misconfiguration.
		return SandboxGateReport{}
	}

	var noPullSecrets, badPullSecrets, hostnamePinned []string
	var optedIn, noImage, noClaim, noGateway, noDigest, badRuntime []string
	var openshellBlocks []SandboxOpenShellConfig
	var substrateBlocks []SandboxSubstrateConfig
	for name, a := range cfg.Agents {
		if !a.SandboxEnabled(cfg.AgentSandbox) {
			continue
		}
		optedIn = append(optedIn, name)
		if strings.TrimSpace(a.SandboxImage(cfg.AgentSandbox)) == "" {
			noImage = append(noImage, name)
		}
		if a.SandboxRuntime(cfg.AgentSandbox) == SandboxRuntimeJob {
			job := a.SandboxJob(cfg.AgentSandbox)
			if _, pinned := job.NodeSelector["kubernetes.io/hostname"]; pinned {
				hostnamePinned = append(hostnamePinned, name)
			}
			if err := ValidateImagePullSecrets(job.ImagePullSecrets); err != nil {
				badPullSecrets = append(badPullSecrets, name)
			} else if strings.TrimSpace(job.ServiceAccount) != "" && len(job.ImagePullSecrets) == 0 {
				noPullSecrets = append(noPullSecrets, name)
			}
		}
		switch rt := a.SandboxRuntime(cfg.AgentSandbox); {
		case !ValidSandboxRuntimes[rt]:
			badRuntime = append(badRuntime, name+"="+rt)
		case rt == SandboxRuntimeJob && !a.SandboxJob(cfg.AgentSandbox).CopiesWorkspace() && strings.TrimSpace(a.SandboxJob(cfg.AgentSandbox).WorkspaceClaim) == "":
			noClaim = append(noClaim, name)
		case rt == SandboxRuntimeOpenShell:
			os := a.SandboxOpenShell(cfg.AgentSandbox)
			if strings.TrimSpace(os.GatewayURL) == "" {
				noGateway = append(noGateway, name)
			}
			if strings.TrimSpace(os.WorkspaceClaim) == "" {
				noClaim = append(noClaim, name)
			}
			if strings.TrimSpace(os.GatewayURL) != "" {
				openshellBlocks = append(openshellBlocks, os)
			}
		case rt == SandboxRuntimeSubstrate:
			sb := a.SandboxSubstrate(cfg.AgentSandbox)
			// Substrate refuses tag-only images; the agent image is usually a
			// tag, so the substrate block must carry the digest-pinned one.
			if !strings.Contains(sb.Image, "@sha256:") {
				noDigest = append(noDigest, name)
			}
			substrateBlocks = append(substrateBlocks, sb)
		}
	}
	sort.Strings(optedIn)
	sort.Strings(noImage)
	sort.Strings(noClaim)
	sort.Strings(noGateway)
	sort.Strings(noDigest)
	sort.Strings(badRuntime)
	sort.Strings(noPullSecrets)
	sort.Strings(badPullSecrets)
	sort.Strings(hostnamePinned)

	var out []string
	if len(optedIn) == 0 {
		out = append(out, fmt.Sprintf(
			"agent_sandbox.enabled is true but NO agent is opted in, so the sandbox is inert and all %d agent(s) still run unconfined on the tmux path — "+
				"the per-agent gate is separate: set `sandbox: {enabled: true}` on each agent that should be sandboxed (#4918)",
			len(cfg.Agents)))
		return SandboxGateReport{Warnings: out}
	}
	if len(noImage) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s are sandbox-opted-in but resolve no sandbox image; sandboxed kicks have no tmux fallback and will fail outright — "+
				"set agent_sandbox.image (or the per-agent sandbox.image)",
			strings.Join(noImage, ", ")))
	}
	if len(badRuntime) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s name a sandbox runtime hive does not have; sandboxed kicks will fail outright — "+
				"sandbox.runtime must be one of %q (#6311)",
			strings.Join(badRuntime, ", "), sortedRuntimeNames()))
	}
	if len(noClaim) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s use the job or openshell sandbox runtime but resolve no workspace_claim; the sandbox has no way to see the workspace and every kick will fail — "+
				"set agent_sandbox.job.workspace_claim / agent_sandbox.openshell.workspace_claim (or the per-agent one) to the PVC hive's data lives on (#6311)",
			strings.Join(noClaim, ", ")))
	}
	if len(badPullSecrets) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s have an invalid sandbox.job.image_pull_secrets (names only, at most %d); sandboxed kicks will be refused (#18819)",
			strings.Join(badPullSecrets, ", "), MaxJobImagePullSecrets))
	}
	if len(noPullSecrets) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s run Jobs under sandbox.job.service_account with no sandbox.job.image_pull_secrets; hive reads that service account's imagePullSecrets only when its Role grants `get serviceaccounts`, and without it a private-registry sandbox image fails ImagePullBackOff (see the launcher warning) — set sandbox.job.image_pull_secrets to the registry Secret names (#18819)",
			strings.Join(noPullSecrets, ", ")))
	}
	if len(hostnamePinned) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s pin sandbox.job.node_selector kubernetes.io/hostname to a single node; if it is cordoned or down the Job may remain Pending until its deadline — consider node affinity instead (#18809)",
			strings.Join(hostnamePinned, ", ")))
	}
	if len(noGateway) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s use the openshell sandbox runtime but resolve no openshell.gateway_url; every kick will fail — "+
				"set agent_sandbox.openshell.gateway_url (or the per-agent sandbox.openshell.gateway_url) to the OpenShell gateway's gRPC address (ADR-0026)",
			strings.Join(noGateway, ", ")))
	}
	if len(noDigest) > 0 {
		out = append(out, fmt.Sprintf(
			"agent(s) %s use the substrate sandbox runtime but resolve no digest-pinned substrate.image; Substrate refuses tag-only images and every kick will fail — "+
				"set agent_sandbox.substrate.image (or the per-agent sandbox.substrate.image) to the sandbox image's …@sha256:… reference (ADR-0026 phase 2)",
			strings.Join(noDigest, ", ")))
	}
	if len(optedIn) < len(cfg.Agents) {
		out = append(out, fmt.Sprintf(
			"agent_sandbox.enabled is true but only %d of %d agent(s) are opted in (%s); the rest still run unconfined on the tmux path (#4918)",
			len(optedIn), len(cfg.Agents), strings.Join(optedIn, ", ")))
	}
	// Last, because it may reach the network (bounded and cached): the static
	// warnings above must not wait on a gateway.
	openshellWarnings := cruxconfig.OpenShellPreflightWarnings(openshellBlocks)
	substrateWarnings := cruxconfig.SubstratePreflightWarnings(substrateBlocks)
	out = append(out, openshellWarnings...)
	out = append(out, substrateWarnings...)
	return SandboxGateReport{Warnings: out, OpenShell: openshellWarnings, Substrate: substrateWarnings}
}

// CadenceIsOperatorOwned reports whether an operator explicitly set the
// cadence for agent in the given governor mode, which makes it immune to pack
// reconciliation — the same contract ModelIsOperatorOwned provides for models.
func (g *GovernorConfig) CadenceIsOperatorOwned(mode, agent string) bool {
	return g.CadenceOwners[mode][agent] == FieldOwnerOperator
}

// ClaimCadenceOwnership marks the (mode, agent) cadence as operator-owned so
// no subsequent pack apply reconciles it back to the pack default.
func (g *GovernorConfig) ClaimCadenceOwnership(mode, agent string) {
	if g.CadenceOwners == nil {
		g.CadenceOwners = make(map[string]map[string]string)
	}
	if g.CadenceOwners[mode] == nil {
		g.CadenceOwners[mode] = make(map[string]string)
	}
	g.CadenceOwners[mode][agent] = FieldOwnerOperator
}

// ReleaseCadenceOwnership drops the ownership marker for (mode, agent). Called
// when the cadence entry itself is removed (e.g. the agent left the roster) so
// a stale claim cannot outlive the value it protected.
func (g *GovernorConfig) ReleaseCadenceOwnership(mode, agent string) {
	owners, ok := g.CadenceOwners[mode]
	if !ok {
		return
	}
	delete(owners, agent)
	if len(owners) == 0 {
		delete(g.CadenceOwners, mode)
	}
}

type GovernorConfig struct {
	// CI is governor.ci (hivecommons/hive#16603); see GovernorCIConfig.
	CI                   GovernorCIConfig      `yaml:"ci,omitempty" json:"ci,omitempty"`
	Modes                map[string]ModeConfig `yaml:"modes"`
	EvalIntervalS        int                   `yaml:"eval_interval_s"`
	EvalIntervalMaxS     int                   `yaml:"eval_interval_max_s,omitempty"`
	EvalIntervalWebhookS int                   `yaml:"eval_interval_webhook_s,omitempty"`
	// WebhookWakeDebounceS is how long the governor loop waits after a
	// cache-invalidating GitHub webhook before running an early eval cycle,
	// so a burst of deliveries (push + check fan-out) coalesces into one
	// cycle. WebhookWakeMinGapS is the minimum gap between two
	// webhook-triggered cycles. Both default at Load; see
	// docs/operator-reference.md "Webhook-driven PR cache invalidation".
	WebhookWakeDebounceS int `yaml:"webhook_wake_debounce_s,omitempty"`
	WebhookWakeMinGapS   int `yaml:"webhook_wake_min_gap_s,omitempty"`
	// CIFailureWebhookKick (default true) lets a check_run / check_suite /
	// status failure delivery kick the owning agent (or nudge the
	// contributor lane) at once instead of waiting for the next sweep.
	// CIFailureKickCooldownS (default 600) bounds webhook-triggered kicks
	// to one per PR head in that window. See docs/operator-reference.md
	// "Webhook-driven CI failure reaction".
	CIFailureWebhookKick   *bool `yaml:"ci_failure_webhook_kick,omitempty"`
	CIFailureKickCooldownS int   `yaml:"ci_failure_kick_cooldown_s,omitempty"`
	// MaxOpenHivePRs (hivecommons/hive#21371) withholds the governor kicks of
	// non-reviewer agents while the open hive-authored PR count is at or above
	// it, so filing converges on the review lane's merge rate. 0 or unset
	// (the default) turns the gate off.
	MaxOpenHivePRs int `yaml:"max_open_hive_prs,omitempty" json:"max_open_hive_prs,omitempty"`
	// ReleaseFeeds is the release-feed watcher (hivecommons/hive#18494): per
	// agent, the upstream feeds whose new versions kick that agent with a
	// ${NEW_RELEASES} block. Nil (the default) means off. See
	// docs/release-feeds.md.
	ReleaseFeeds *ReleaseFeedsConfig `yaml:"release_feeds,omitempty" json:"ReleaseFeeds,omitempty"`
	// MergeTrainStallWarnS is how long, in seconds, a merge train's head
	// may sit without progressing before the Activity Monitor marks the
	// train stalled on the queued rows' chips and the dashboard writes one
	// activity-log warning per hour (default DefaultMergeTrainStallWarnS;
	// explicit zero disables warnings; hivecommons/hive#15395).
	MergeTrainStallWarnS   int  `yaml:"merge_train_stall_warn_s,omitempty"`
	mergeTrainStallWarnSet bool `yaml:"-" json:"-"`
	// MergeGateSelfSatisfyEnabled is the kill switch for the Prow merge-gate
	// self-satisfaction pass (P0-1): nil means on, false disables it
	// everywhere.
	MergeGateSelfSatisfyEnabled *bool `yaml:"merge_gate_self_satisfy_enabled,omitempty" json:"merge_gate_self_satisfy_enabled,omitempty"`
	// MergeGateSelfSatisfySoak is how long a PR (and its current head) must
	// have existed before the pass may apply `lgtm`+`approved`. nil means
	// DefaultMergeGateSelfSatisfySoak; 0 explicitly disables the pass.
	MergeGateSelfSatisfySoak *time.Duration `yaml:"merge_gate_self_satisfy_soak,omitempty" json:"merge_gate_self_satisfy_soak,omitempty"`
	// MergeGateSelfSatisfyMaxPerPass caps how many PRs one sweep pass
	// labels. 0 or unset means DefaultMergeGateSelfSatisfyMaxPerPass.
	MergeGateSelfSatisfyMaxPerPass int `yaml:"merge_gate_self_satisfy_max_per_pass,omitempty" json:"merge_gate_self_satisfy_max_per_pass,omitempty"`
	ConserveIntervalMultiplier     int `yaml:"conserve_interval_multiplier,omitempty"`
	OptionalSweepEveryNCycles      int `yaml:"optional_sweep_every_n_cycles,omitempty"`
	// ExplainMode is the hive-wide default explain mode for agents that leave
	// their own explain_mode unset. "" means "no hive default configured", in
	// which case ExplainModeEnvVar is consulted and then off — see
	// ResolveExplainModeDefault for the full precedence and why the setting
	// lives here and not only in the environment (#4712).
	//
	// Valid values: "" | off | brief | full — the same set as the per-agent
	// field, validated by ValidateExplainMode.
	ExplainMode string        `yaml:"explain_mode,omitempty"`
	Labels      LabelsConfig  `yaml:"labels"`
	Sensing     SensingConfig `yaml:"sensing"`
	// AgentRuntimeGovernorConfig groups the governor-nested keys the agent
	// runtime owns (watchdog, engines, gateways, trajectory, rotation).
	// Inlined so the YAML shape is unchanged (hivecommons/hive#13536).
	AgentRuntimeGovernorConfig `yaml:",inline"`
	Health                     HealthConfig  `yaml:"health"`
	Budget                     BudgetConfig  `yaml:"budget"`
	Logging                    LoggingConfig `yaml:"logging"`
	// Backup holds the location of the self-service backup encryption key.
	// It records a PATH only, never the key value: hosted spoke owners have no
	// deployment-env access, so the key has to be settable through this
	// (governor) config surface rather than only through HIVE_BACKUP_KEY.
	Backup BackupConfig `yaml:"backup,omitempty" json:"backup,omitempty"`
	Replan ReplanConfig `yaml:"replan"`
	// Reroute is governor.reroute: the operator's "Reroute to another
	// clanker" row action (re-dispatching a returned PR's follow-up work to
	// another online contributor clanker).
	Reroute RerouteConfig `yaml:"reroute,omitempty" json:"reroute,omitempty"`
	// AttributionTrailer controls the VISIBLE invocation-attribution line
	// ("— hive: agent=… backend=… model=…") appended at creation time to the
	// body of PRs the hive opens for agents (the PR-request watcher) and issues
	// the hive itself creates. It is a *bool so absent (nil) is distinct from an
	// explicit false: default is ON (see AttributionTrailerEnabled), matching
	// the github.app_authored_prs convention. It gates ONLY the visible trailer
	// — the audit-log entry for every such creation is written unconditionally,
	// so turning this off never removes the operator's ability to answer "which
	// backend/model produced this PR?".
	AttributionTrailer *bool `yaml:"attribution_trailer,omitempty"`

	// ThresholdScaling selects how the DEFAULT mode thresholds scale with the
	// number of repos this hive watches (#3498). An explicit
	// governor.modes.<mode>.threshold is never scaled — it always wins.
	//
	// Valid values: "" (= linear) | linear | sqrt | none.
	// See EffectiveThreshold for the resolution rules and why linear is the
	// default.
	ThresholdScaling string `yaml:"threshold_scaling,omitempty" json:"threshold_scaling,omitempty"`

	// CoverageTarget is the test-coverage goal, in percent (1–100), that the
	// quality card, the ci-maintainer pct-bar, the agent coverage preamble, and
	// the ACMM advisor's L6 coverage gate measure against. 0 means
	// unset and resolves to DefaultCoverageTarget — see EffectiveCoverageTarget.
	CoverageTarget int `yaml:"coverage_target,omitempty" json:"coverage_target,omitempty"`

	// FirstTimerWelcome is the one-time comment the hive leaves on a
	// first-time contributor's PR inviting them to run their own hive
	// (see pkg/config/first_timer_welcome.go). Default ON.
	FirstTimerWelcome FirstTimerWelcomeConfig `yaml:"first_timer_welcome,omitempty" json:"first_timer_welcome,omitempty"`

	// CadenceOwners records WHO last set each governor mode cadence, keyed
	// mode → agent → owner (FieldOwnerOperator). It is the cadence analogue of
	// AgentConfig.ModelOwner/BackendOwner (#5558): a pack could never stomp an
	// operator's model, but could always stomp their cadence — the asymmetry
	// behind #5632, where every steady-state ApplyPack silently reverted
	// operator-set cadences to the pack defaults. Only operator claims are
	// recorded; an absent entry means "pack-owned (or pre-dating this field)",
	// which keeps existing hives on today's behavior until an operator
	// actually edits a cadence.
	//
	// Unlike ThresholdsSource this IS per-entry: cadences cannot invert a mode
	// ladder the way thresholds can, and per-entry is exactly the granularity
	// the Governor grid edits at. It lives here, not in ModeConfig, because
	// ModeConfig's flat YAML map treats every non-`threshold` key as an agent
	// cadence.
	CadenceOwners map[string]map[string]string `yaml:"cadence_owners,omitempty" json:"cadence_owners,omitempty"`

	// CadenceScope selects whether governor mode is resolved from the whole
	// hive queue (aggregate, the historical behavior) or separately for each
	// successfully scanned repo. Repo-scoped mode resolution compares each
	// repo's own actionable queue depth to the base thresholds, so repo-count
	// threshold scaling does not apply in that scope.
	//
	// Valid values: "" (= aggregate) | aggregate | per_repo.
	CadenceScope string `yaml:"cadence_scope,omitempty" json:"cadence_scope,omitempty"`

	// ThresholdsSource records WHERE the explicit thresholds in Modes came
	// from, so "explicit always wins" can apply to the values an operator
	// typed without also applying to the ones an ACMM pack seeded (#4037).
	//
	// Only ThresholdSourcePack is meaningful; empty means "operator-set, or
	// pre-dating this field", which is the safe reading for every hive that
	// already exists — see EffectiveThreshold for why that direction was
	// chosen over defaulting the other way.
	//
	// It is a WHOLE-SET marker rather than one per mode. Per-mode provenance
	// was the obvious shape and it is a trap: an operator who hand-tunes only
	// `surge` would leave `busy` and `quiet` still scaling, and a scaled
	// busy on a 39-repo hive (5 x 39 = 195) sitting above an unscaled surge of
	// 30 INVERTS the mode ladder. Treating the thresholds as one set means the
	// moment an operator edits any of them, all three become theirs verbatim,
	// which cannot invert. It also keeps `threshold_source` out of ModeConfig's
	// flat YAML map, where every non-`threshold` key is an agent cadence.
	ThresholdsSource string `yaml:"thresholds_source,omitempty" json:"thresholds_source,omitempty"`

	// Advisory tunes the advisory digest experience: how many findings the
	// digest shows, and how long a finding may go un-reconfirmed before the
	// hive retires it. See AdvisoryConfig.
	Advisory AdvisoryConfig `yaml:"advisory,omitempty" json:"advisory,omitempty"`

	// AutoCloseSuperseded lets the hive close its OWN pull requests as
	// superseded without asking a person: when every issue a hive-authored
	// PR closes is already closed, at least one of them by a different
	// merged PR, and the PR is conflicting (or adds nothing that merged PR
	// did not), the hive labels it hive/superseded, comments naming the
	// superseding PR and closes it — in the automerge sweep before the
	// review swarm is dispatched, on close-on-merge of the superseding PR,
	// and in the supersession sweep when GitHub refuses the rebase. A
	// person's PR is never closed by this rule; it keeps the notice and
	// the stage/085 decision park. Default on (hivecommons/hive#14965).
	AutoCloseSuperseded *bool `yaml:"auto_close_superseded,omitempty" json:"auto_close_superseded,omitempty"`

	// Review tunes what the governor does with the review swarm's verdicts
	// on the hive's own PRs. See GovernorReviewConfig.
	Review GovernorReviewConfig `yaml:"review,omitempty" json:"review,omitempty"`

	// Hotspot* tune the merge-hotspot advisor, which scores files that
	// concurrent PRs keep touching (from merge-train file lists and
	// rebase-conflict records the hive already holds — no extra GitHub
	// polling) and files one modularize issue per hotspot for the
	// ci-maintainer lane through the writeback gate. Zero means the
	// default; see Hotspot*() accessors. Set hotspot_enabled: false to
	// keep GET /api/hotspots reporting but never file an issue.
	HotspotEnabled     *bool `yaml:"hotspot_enabled,omitempty" json:"hotspot_enabled,omitempty"`
	HotspotWindowDays  int   `yaml:"hotspot_window_days,omitempty" json:"hotspot_window_days,omitempty"`
	HotspotMinPRs      int   `yaml:"hotspot_min_prs,omitempty" json:"hotspot_min_prs,omitempty"`
	HotspotMinOverlaps int   `yaml:"hotspot_min_overlaps,omitempty" json:"hotspot_min_overlaps,omitempty"`
	HotspotMinLines    int   `yaml:"hotspot_min_lines,omitempty" json:"hotspot_min_lines,omitempty"`
	HotspotRefileDays  int   `yaml:"hotspot_refile_days,omitempty" json:"hotspot_refile_days,omitempty"`
	// HotspotMaxOpen caps the modularize issues open at once per repo; the
	// advisor files the next-ranked hotspot only when one closes.
	// HotspotMaxPerPass caps new issues per advisor pass.
	HotspotMaxOpen    int `yaml:"hotspot_max_open,omitempty" json:"hotspot_max_open,omitempty"`
	HotspotMaxPerPass int `yaml:"hotspot_max_per_pass,omitempty" json:"hotspot_max_per_pass,omitempty"`

	// ProjectObservability configures what the telemetry and operations agents
	// recommend for the MANAGED PROJECT. It is deliberately separate from
	// Config.OTel/Tracing, which export Hive's own telemetry.
	ProjectObservability ProjectObservabilityConfig `yaml:"project_observability,omitempty" json:"project_observability,omitempty"`

	// WorkSource selects where hive reads work items (Step 01 of the loop).
	// Absent or type="" defaults to GitHub Issues — backward-compatible for
	// all existing hives.
	WorkSource WorkSourceConfig `yaml:"work_source,omitempty" json:"work_source,omitempty"`

	// ACMM tunes the dashboard's ACMM evaluation surface — today only where
	// the "Open Issue" buttons file gap issues (GitHub, or the work source).
	// Zero value = GitHub, the historical behavior. See ACMMConfig.
	ACMM ACMMConfig `yaml:"acmm,omitempty" json:"acmm,omitempty"`

	// FleetReport controls spoke self-reporting to hivecommons/hive. The default
	// is dry-run: operators must explicitly set file_upstream=true before any
	// report leaves the hive.
	FleetReport FleetReportConfig `yaml:"fleet_report,omitempty" json:"fleet_report,omitempty"`

	// Claims configures issue claims (hivecommons/hive#8380): the visible,
	// expiring marker on an issue that says someone is already working it,
	// covering the window before a PR exists. Zero value = off; see
	// ClaimsConfig.
	Claims ClaimsConfig `yaml:"claims,omitempty" json:"claims,omitempty"`
	// QuestionAutoclose closes answered question issues (#9584). Default off.
	QuestionAutoclose QuestionAutocloseConfig `yaml:"question_autoclose,omitempty" json:"question_autoclose,omitempty"`
	// ReviewGate configures the swarm-review gate the self-merge lane
	// evaluates on the App's own PRs before merging (hivecommons/hive#12592).
	// Zero value = shadow: record what the gate would have held, merge as
	// before. See ReviewGateConfig.
	ReviewGate ReviewGateConfig `yaml:"review_gate,omitempty" json:"review_gate,omitempty"`
}

// Review gate modes (GovernorConfig.ReviewGate.Mode, hivecommons/hive#12592).
const (
	// ReviewGateModeOff does not evaluate the gate on the self-merge lane
	// (review.require_approval / review.shadow still apply).
	ReviewGateModeOff = "off"
	// ReviewGateModeShadow evaluates the gate and records
	// shadow.review_gate.would_have_held on the evidence bundle, never
	// withholding a merge. The default.
	ReviewGateModeShadow = "shadow"
	// ReviewGateModeEnforce withholds the self-merge until the swarm has
	// approved the head (aggregate approve in review-verdicts.json).
	ReviewGateModeEnforce = "enforce"
)

// ReviewGateConfig is governor.review_gate. The effective mode on the
// self-merge lane is the strictest of Mode, review.require_approval
// (enforce) and review.shadow (shadow); no knob weakens another.
type ReviewGateConfig struct {
	// Mode is off | shadow | enforce; "" means shadow.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
}

// ValidReviewGateModes are the accepted governor.review_gate.mode values.
var ValidReviewGateModes = map[string]bool{
	"":                    true,
	ReviewGateModeOff:     true,
	ReviewGateModeShadow:  true,
	ReviewGateModeEnforce: true,
}

// ModeOrDefault returns the configured mode with the shadow default applied.
func (r ReviewGateConfig) ModeOrDefault() string {
	switch r.Mode {
	case ReviewGateModeOff, ReviewGateModeEnforce:
		return r.Mode
	default:
		return ReviewGateModeShadow
	}
}

// FleetReportConfig controls upstream fleet self-reporting
// (hivecommons/hive#11868).
type FleetReportConfig struct {
	// FileUpstream is the legacy explicit opt-in to create/comment on the
	// report repo. Kept for existing hive.yaml files; Enabled supersedes it.
	FileUpstream bool `yaml:"file_upstream,omitempty" json:"file_upstream,omitempty"`
	// Enabled is the tri-state switch. nil = default: ON for hub-managed
	// (hosted) spokes, which run under the shared GitHub App that is
	// installed on the report repo, and OFF (dry-run preview) for
	// self-hosted hives, whose operators must opt in because filing leaves
	// the hive. An explicit false wins over file_upstream.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repo is the owner/name the reports are filed on. Empty =
	// hivecommons/hive.
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
	// MaxPerDay caps NEW issues this hive may open per 24h. 0 = default 5.
	// Joining an existing issue does not count against it.
	MaxPerDay int `yaml:"max_per_day,omitempty" json:"max_per_day,omitempty"`
	// IncludeRepos controls whether a self-report names the repositories
	// this hive watches (project.repos) and the owners derived from them
	// (#12338). nil = true. The report repo is public and hive.yaml does not
	// record repo visibility, so operators whose project.repos include
	// private repositories set this to false; the fields then render as "—".
	IncludeRepos *bool `yaml:"include_repos,omitempty" json:"include_repos,omitempty"`
	// IncludeOwners controls whether a self-report names the GitHub
	// login(s) of this hive's owner(s) (authorized users with the owner
	// role, the device-flow operator) so maintainers can see WHO is
	// affected. nil = true. false renders "(anonymous)" instead.
	IncludeOwners *bool `yaml:"include_owners,omitempty" json:"include_owners,omitempty"`
}

// IncludesRepos resolves include_repos: nil defaults to true.
func (f FleetReportConfig) IncludesRepos() bool {
	return f.IncludeRepos == nil || *f.IncludeRepos
}

// IncludesOwners resolves include_owners: nil defaults to true.
func (f FleetReportConfig) IncludesOwners() bool {
	return f.IncludeOwners == nil || *f.IncludeOwners
}

// OwnerLogins returns the AuthorizedUsers entries that hold the owner role
// (the first entry without an explicit role, plus any ":owner" entry), in
// their raw identity form ("alice", "github:alice"); non-GitHub identities
// are included as-is and filtered by the caller.
func (d DashboardConfig) OwnerLogins() []string {
	var out []string
	for i, entry := range d.AuthorizedUsers {
		name, role := splitAuthorizedEntry(entry)
		if name == "" {
			continue
		}
		if role == "" && i == 0 {
			role = RoleOwner
		}
		if role == RoleOwner {
			out = append(out, name)
		}
	}
	return out
}

// DefaultFleetReportRepo is where self-reports land unless overridden.
const DefaultFleetReportRepo = "hivecommons/hive"

// defaultFleetReportMaxPerDay is the new-issue cap when max_per_day is unset.
const defaultFleetReportMaxPerDay = 5

// DryRun is the legacy accessor: dry-run unless file_upstream is set. It
// ignores the hosted default; callers that know whether the hive is
// hub-managed should use FilesUpstream.
func (f FleetReportConfig) DryRun() bool { return !f.FilesUpstream(false) }

// FilesUpstream resolves the tri-state: explicit enabled wins, then the legacy
// file_upstream opt-in, then the hosted default.
func (f FleetReportConfig) FilesUpstream(hubManaged bool) bool {
	if f.Enabled != nil {
		return *f.Enabled
	}
	return f.FileUpstream || hubManaged
}

// EffectiveRepo returns the report repo, applying the default.
func (f FleetReportConfig) EffectiveRepo() string {
	if r := strings.TrimSpace(f.Repo); r != "" {
		return r
	}
	return DefaultFleetReportRepo
}

// EffectiveMaxPerDay returns the new-issue daily cap, applying the default.
func (f FleetReportConfig) EffectiveMaxPerDay() int {
	if f.MaxPerDay > 0 {
		return f.MaxPerDay
	}
	return defaultFleetReportMaxPerDay
}

// WorkSourceConfig selects where hive reads work items (Step 01 of the loop).
// Absent or type="" defaults to GitHub Issues — backward-compatible for all
// existing hives.
type WorkSourceConfig struct {
	// Type selects the work source: "" | "github" | "github_projects" | "linear" | "jira"
	Type string `yaml:"type" json:"type"`
	// RunStages appends pending long-running run stages as non-issue-shaped work
	// items. Default false preserves byte-identical ListIssues output.
	RunStages bool `yaml:"run_stages,omitempty" json:"run_stages,omitempty"`
	// GitHubProjects configures the GitHub Projects v2 adapter.
	GitHubProjects GitHubProjectsSourceConfig `yaml:"github_projects,omitempty" json:"github_projects,omitempty"`
	// Linear configures the Linear GraphQL adapter.
	Linear LinearSourceConfig `yaml:"linear,omitempty" json:"linear,omitempty"`
	// Jira configures the Jira Cloud or Jira Data Center REST adapter.
	Jira JiraSourceConfig `yaml:"jira,omitempty" json:"jira,omitempty"`
	// Wavefront appends the ready nodes of an imported, versioned migration
	// graph (Crustify/Wavefront) as run-stage work items. Default disabled
	// preserves byte-identical ListIssues output.
	Wavefront WavefrontSourceConfig `yaml:"wavefront,omitempty" json:"wavefront,omitempty"`
}

// WavefrontSourceConfig configures the additive Wavefront migration-graph work
// source (hivecommons/hive#8362). Wavefront stays authoritative for its
// semantic graph: Hive reads the graph, lists its ready nodes, and records
// receipts when a node completes. It never re-derives the graph with an LLM.
type WavefrontSourceConfig struct {
	// Enabled turns the source on. Default false: nothing is read or listed.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Path is a local JSON file holding the versioned migration graph. Exactly
	// one of Path or URL must be set when Enabled is true.
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
	// URL is an HTTP(S) endpoint that serves the same JSON document.
	URL string `yaml:"url,omitempty" json:"url,omitempty"`
	// Repo is the owner/name repository the migration happens against. It
	// scopes every node key ("owner/name!<graph>:<node>").
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
	// ReceiptsDir is where node-completion receipts are written. Empty means
	// receipts are kept only in memory for the life of the process.
	ReceiptsDir string `yaml:"receipts_dir,omitempty" json:"receipts_dir,omitempty"`
}

// Validate checks the Wavefront source block. A disabled block is always valid
// so an operator can stage settings before switching the source on.
func (w WavefrontSourceConfig) Validate() error {
	if !w.Enabled {
		return nil
	}
	graphPath := strings.TrimSpace(w.Path)
	endpoint := strings.TrimSpace(w.URL)
	switch {
	case graphPath == "" && endpoint == "":
		return fmt.Errorf("work_source.wavefront: one of path or url is required when enabled")
	case graphPath != "" && endpoint != "":
		return fmt.Errorf("work_source.wavefront: path and url are mutually exclusive")
	}
	if endpoint != "" && !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		return fmt.Errorf("work_source.wavefront: url must start with http:// or https://")
	}
	if strings.TrimSpace(w.Repo) == "" {
		return fmt.Errorf("work_source.wavefront: repo (owner/name) is required when enabled")
	}
	return nil
}

// IsZero reports whether no work source has been configured at all: no type
// and no adapter-specific settings. Used by the dashboard-overlay reload to
// decide whether the overlay carries an operator-set work source.
func (w WorkSourceConfig) IsZero() bool {
	return w.Type == "" &&
		!w.RunStages &&
		reflect.DeepEqual(w.GitHubProjects, GitHubProjectsSourceConfig{}) &&
		reflect.DeepEqual(w.Linear, LinearSourceConfig{}) &&
		reflect.DeepEqual(w.Jira, JiraSourceConfig{}) &&
		reflect.DeepEqual(w.Wavefront, WavefrontSourceConfig{})
}

// GitHubProjectsSourceConfig configures the GitHub Projects v2 work source.
type GitHubProjectsSourceConfig struct {
	ProjectNumber  int      `yaml:"project_number" json:"project_number"`
	Org            string   `yaml:"org,omitempty" json:"org,omitempty"`
	States         []string `yaml:"states,omitempty" json:"states,omitempty"`
	PriorityField  string   `yaml:"priority_field,omitempty" json:"priority_field,omitempty"`
	IterationField string   `yaml:"iteration_field,omitempty" json:"iteration_field,omitempty"`
	DefaultRepo    string   `yaml:"default_repo,omitempty" json:"default_repo,omitempty"`
}

// LinearSourceConfig configures the Linear GraphQL work source.
type LinearSourceConfig struct {
	APIKey     string                   `yaml:"api_key,omitempty" json:"api_key,omitempty"`
	Teams      []LinearTeamSourceConfig `yaml:"teams,omitempty" json:"teams,omitempty"`
	HoldLabels []string                 `yaml:"hold_labels,omitempty" json:"hold_labels,omitempty"`
	// AssignedOnly narrows enumeration to issues assigned/delegated to the
	// installed Linear agent app (RFC #4492 Part 2, component E). Opt-in and
	// fail-closed: it requires the agent to be connected (the app user id is
	// learned at install time), and worksource construction errors when it is
	// set without an install rather than silently enumerating everything.
	AssignedOnly bool `yaml:"assigned_only,omitempty" json:"assigned_only,omitempty"`
	// SessionAgent names the hive agent that receives Linear agent sessions
	// (delegations and mentions). When empty and exactly one agent is
	// configured, that agent is used; otherwise session events are
	// acknowledged with an error activity naming the missing config.
	SessionAgent string `yaml:"session_agent,omitempty" json:"session_agent,omitempty"`
}

// LinearTeamSourceConfig maps one Linear team to the GitHub repo agents work in.
type LinearTeamSourceConfig struct {
	Key      string                      `yaml:"key" json:"key"`
	Repo     string                      `yaml:"repo" json:"repo"`
	States   []string                    `yaml:"states,omitempty" json:"states,omitempty"`
	Projects []LinearProjectSourceConfig `yaml:"projects,omitempty" json:"projects,omitempty"`
	Cycles   string                      `yaml:"cycles,omitempty" json:"cycles,omitempty"`
}

type LinearProjectSourceConfig struct {
	Name string `yaml:"name" json:"name"`
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
}

// JiraSourceConfig configures the Jira Cloud or Jira Data Center work source.
type JiraSourceConfig struct {
	Deployment         string   `yaml:"deployment,omitempty" json:"deployment,omitempty"`
	BaseURL            string   `yaml:"base_url" json:"base_url"`
	Email              string   `yaml:"email" json:"email"`
	Username           string   `yaml:"username,omitempty" json:"username,omitempty"`
	APIToken           string   `yaml:"api_token,omitempty" json:"api_token,omitempty"`
	Password           string   `yaml:"password,omitempty" json:"password,omitempty"`
	CABundle           string   `yaml:"ca_bundle,omitempty" json:"ca_bundle,omitempty"`
	InsecureSkipVerify bool     `yaml:"insecure_skip_verify,omitempty" json:"insecure_skip_verify,omitempty"`
	ClientCert         string   `yaml:"client_cert,omitempty" json:"client_cert,omitempty"`
	ClientKey          string   `yaml:"client_key,omitempty" json:"client_key,omitempty"`
	ProjectKeys        []string `yaml:"project_keys,omitempty" json:"project_keys,omitempty"`
	JQL                string   `yaml:"jql,omitempty" json:"jql,omitempty"`
	Repo               string   `yaml:"repo,omitempty" json:"repo,omitempty"`
	HoldLabels         []string `yaml:"hold_labels,omitempty" json:"hold_labels,omitempty"`
}

// ProjectObservabilityBackendRef names references an agent may place in managed
// project configuration. Values are identifiers only: EndpointEnv is an
// environment-variable NAME and CredentialSecret is a Kubernetes-style
// "secret-name/key" reference, never a literal endpoint or credential.
type ProjectObservabilityBackendRef struct {
	EndpointEnv      string `yaml:"endpoint_env,omitempty" json:"endpoint_env,omitempty"`
	CredentialSecret string `yaml:"credential_secret,omitempty" json:"credential_secret,omitempty"`
}

// ProjectObservabilityConfig is the operator-confirmed target stack for the
// managed project's telemetry and operations agents. Empty means detect and
// report only; it never authorizes an exporter to send data off-box.
type ProjectObservabilityConfig struct {
	OpenSource []string                                  `yaml:"open_source,omitempty" json:"open_source,omitempty"`
	KubeNative []string                                  `yaml:"kube_native,omitempty" json:"kube_native,omitempty"`
	Commercial []string                                  `yaml:"commercial,omitempty" json:"commercial,omitempty"`
	References map[string]ProjectObservabilityBackendRef `yaml:"references,omitempty" json:"references,omitempty"`
}

// PromptSection renders the confirmed managed-project targets without exposing
// any secret values. The result is injected only into the telemetry and
// operations policy templates through ${PROJECT_OBSERVABILITY}.
func (p ProjectObservabilityConfig) PromptSection() string {
	var b strings.Builder
	b.WriteString("MANAGED-PROJECT OBSERVABILITY TARGETS (operator-confirmed):\n")
	writeFamily := func(label string, values []string) {
		if len(values) == 0 {
			b.WriteString("  " + label + ": (none configured)\n")
			return
		}
		b.WriteString("  " + label + ": " + strings.Join(values, ", ") + "\n")
	}
	writeFamily("open source", p.OpenSource)
	writeFamily("kube-native", p.KubeNative)
	writeFamily("commercial", p.Commercial)
	if len(p.OpenSource)+len(p.KubeNative)+len(p.Commercial) == 0 {
		b.WriteString("  No backend is confirmed. Detect the existing stack and report recommendations only; do not add an exporter or external data flow.\n")
	}
	if len(p.References) > 0 {
		b.WriteString("  safe references (names only):\n")
		keys := make([]string, 0, len(p.References))
		for name := range p.References {
			keys = append(keys, name)
		}
		sort.Strings(keys)
		for _, name := range keys {
			ref := p.References[name]
			parts := make([]string, 0, 2)
			if ref.EndpointEnv != "" {
				parts = append(parts, "endpoint env="+ref.EndpointEnv)
			}
			if ref.CredentialSecret != "" {
				parts = append(parts, "credential secret="+ref.CredentialSecret)
			}
			if len(parts) > 0 {
				b.WriteString("    " + name + ": " + strings.Join(parts, ", ") + "\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// AdvisoryConfig controls the advisory digest's size and the lifecycle of the
// beads behind it.
//
// Two operator complaints motivate it: advisory beads never closed once filed,
// so healed findings accumulated in the digest forever; and every finding was
// rendered, so a repo owner opening the digest met dozens of items with no
// indication of which few mattered.
type AdvisoryConfig struct {
	// MaxFindings caps how many findings the digest renders, chosen by severity
	// then recency across all agents.
	//
	// 0 means UNSET and resolves to defaultAdvisoryMaxFindings on load — a
	// plain int cannot tell "the operator asked for zero" from "the key is
	// absent", and defaulting is the behavior an untouched hive must get. The
	// way to lift the cap is therefore ShowAll, not max_findings: 0, which
	// would silently revert to 10 on the next config reload.
	MaxFindings int `yaml:"max_findings" json:"max_findings"`
	// ShowAll bypasses MaxFindings entirely — the opt-in for owners who want
	// the full list, and the ONLY supported way to render an uncapped digest.
	ShowAll bool `yaml:"show_all" json:"show_all"`
	// StalenessDays is how long an open advisory bead may go without being
	// re-reported before the hive auto-closes it. Default
	// defaultAdvisoryStalenessDays.
	StalenessDays int `yaml:"staleness_days" json:"staleness_days"`
	// PRAutoClose retires an advisory finding when a merged PR's title is
	// close enough to the finding's title. *bool so absent is distinct from an
	// explicit false; default true.
	PRAutoClose *bool `yaml:"pr_autoclose,omitempty" json:"pr_autoclose,omitempty"`
	// UpdateIntervalS throttles how often, in seconds, the digest comment on
	// the pinned advisory issue is refreshed (#4820). 0 (or absent) means
	// UNSET and keeps today's behavior: a post attempt every governor eval
	// cycle (~60s at the default cadence). Operators raise it to reduce
	// GitHub API writes and notification churn on watched repos.
	//
	// The raw value is stored as written so hive.yaml round-trips byte-for-
	// byte; consumers resolve it through UpdateInterval, which clamps into
	// [MinAdvisoryUpdateIntervalS, MaxAdvisoryUpdateIntervalS]. The max
	// exists for the hub's wedged-digest alarm: its staleness threshold
	// (90 min) must stay comfortably above every healthy configured cadence
	// so a user-lengthened interval never false-alarms as a wedge — pinned by
	// TestAdvisoryStaleThresholdCoversMaxUpdateInterval in pkg/hub.
	UpdateIntervalS int `yaml:"update_interval_s,omitempty" json:"update_interval_s,omitempty"`
	// DigestMinInterval is the minimum time between two writes of a CHANGED
	// digest to the same pinned comment (hivecommons/hive#17435). The
	// update_interval_s throttle above paces post ATTEMPTS; this one bounds
	// how often a materially different body may actually be written, so a
	// digest whose live counts drift every eval cycle is rewritten at most
	// once per window instead of every ~5 minutes. An unchanged digest never
	// writes regardless. The baseline is the existing comment's updated_at
	// on GitHub, so a restart does not repost inside the window. A Go
	// duration; empty resolves to DefaultAdvisoryDigestMinInterval, "0" or a
	// negative value disables the gate.
	DigestMinInterval string `yaml:"digest_min_interval,omitempty" json:"digest_min_interval,omitempty"`
	// PostRetryBackoffS is how long, in seconds, the digest write is paused
	// after GitHub refuses it with 403 "Resource not accessible by
	// integration" (#11791). That refusal is not transient — the comment is
	// foreign-authored, the repo left the installation, or it was transferred
	// to another owner — so retrying every eval cycle only burns API quota
	// and re-logs the same error. 0 (or absent) means UNSET and resolves to
	// DefaultAdvisoryPostRetryBackoffS, overridable by the
	// AdvisoryPostRetryBackoffEnvVar environment variable; a negative value
	// disables the backoff. The hub health row keeps the last error for the
	// whole window, so nothing is hidden by waiting.
	PostRetryBackoffS int `yaml:"post_retry_backoff_s,omitempty" json:"post_retry_backoff_s,omitempty"`
	// Target selects where the digest comment lives: AdvisoryTargetGitHub
	// (the pinned advisory issue on the primary repo — the default, and the
	// only behavior before this key existed) or AdvisoryTargetLinear (one
	// comment on the Linear issue named by LinearIssue, rewritten each cycle
	// with the same body the GitHub comment would get). Empty means UNSET
	// and resolves to GitHub through ResolvedTarget; an unknown value fails
	// closed at post time rather than silently falling back to GitHub.
	Target string `yaml:"target,omitempty" json:"target,omitempty"`
	// LinearIssue is the Linear issue identifier (e.g. "ONB-123") that hosts
	// the digest when Target is AdvisoryTargetLinear. Required for that
	// target: an empty value logs an error naming this key and skips the
	// post — the digest is never redirected to GitHub without being asked.
	// Authentication reuses governor.work_source.linear.api_key.
	LinearIssue string `yaml:"linear_issue,omitempty" json:"linear_issue,omitempty"`
	// PerRepo opts a multi-repo hive into one Hive Advisory Report in EVERY
	// monitored repo (#18448), not just project.primary_repo. Off by default:
	// the one report in the primary repo covers all repos (#18568). When on,
	// each other repo in project.repos gets exactly one report, found by its
	// title plus the hive/advisory label or the hive marker before anything is
	// created, so a restart never files a second one; a report a human closed
	// stays closed. Turning it off stops updating those reports but leaves
	// them in place. *bool so absent is distinct from an explicit false:
	// absent falls back to AdvisoryPerRepoEnvVar, then off. Resolve it
	// through PerRepoEnabled.
	PerRepo *bool `yaml:"per_repo,omitempty" json:"per_repo,omitempty"`
	// QueueHealth tunes the owner-advice queue-health rules (#9103): the
	// thresholds at which the weekly advice tells the owner to reduce the
	// blocked PR queue, clear the human gate, and so on. Every field is a
	// whole number and zero/absent means the shipped default (see
	// hiveadvisor.DefaultThresholds), so hive.yaml round-trips without the
	// key until an operator tunes one.
	QueueHealth AdvisoryQueueHealthConfig `yaml:"queue_health,omitempty" json:"queue_health,omitempty"`
}

// AdvisoryQueueHealthConfig holds the queue-health rule thresholds. The
// *_pct keys are percentages of the relevant Overview total; the defaults are
// starting points to calibrate against real hives, not settled policy.
type AdvisoryQueueHealthConfig struct {
	// BlockedPRPct: Blocked PRs at or above this share of open PRs fire
	// "Reduce the blocked PR queue". Default 50.
	BlockedPRPct int `yaml:"blocked_pr_pct,omitempty" json:"blocked_pr_pct,omitempty"`
	// NeedsHumanPRPct: Needs-human PRs at or above this share of open PRs
	// fire "Clear the human gate on PRs". Default 25.
	NeedsHumanPRPct int `yaml:"needs_human_pr_pct,omitempty" json:"needs_human_pr_pct,omitempty"`
	// NeedsHumanIssuePct: Needs-human issues at or above this share of open
	// issues fire "Unblock the human queue". Default 30.
	NeedsHumanIssuePct int `yaml:"needs_human_issue_pct,omitempty" json:"needs_human_issue_pct,omitempty"`
	// StaleBlockedPRs: this many Blocked PRs past dashboard.issue_bands.stale_days
	// fire "Review stale PRs". Default 10.
	StaleBlockedPRs int `yaml:"stale_blocked_prs,omitempty" json:"stale_blocked_prs,omitempty"`
	// LaneSharePct: one agent lane producing at least this share of Blocked
	// PRs fires "Throttle lane X". Default 50.
	LaneSharePct int `yaml:"lane_share_pct,omitempty" json:"lane_share_pct,omitempty"`
	// CheckSharePct: one check failing on at least this share of CI-blocked
	// PRs fires "Fix check X first". Default 50.
	CheckSharePct int `yaml:"check_share_pct,omitempty" json:"check_share_pct,omitempty"`
}

// Advisory digest targets accepted by AdvisoryConfig.Target.
const (
	AdvisoryTargetGitHub = "github"
	AdvisoryTargetLinear = "linear"
)

// ResolvedTarget returns Target with the unset default applied: an empty
// string is GitHub, because that is what every hive did before the key
// existed. Any other value is returned trimmed and lower-cased so a caller
// can reject what it does not recognize instead of guessing.
func (a AdvisoryConfig) ResolvedTarget() string {
	t := strings.ToLower(strings.TrimSpace(a.Target))
	if t == "" {
		return AdvisoryTargetGitHub
	}
	return t
}

// PRAutoCloseEnabled resolves AdvisoryConfig.PRAutoClose with its default (on).
func (a AdvisoryConfig) PRAutoCloseEnabled() bool {
	return a.PRAutoClose == nil || *a.PRAutoClose
}

// AdvisoryPerRepoEnvVar overrides the default of governor.advisory.per_repo
// when the key is absent from hive.yaml: a strconv.ParseBool value ("true",
// "1", "false", ...). An explicit per_repo in hive.yaml or a dashboard edit
// always wins.
const AdvisoryPerRepoEnvVar = "HIVE_ADVISORY_PER_REPO"

// PerRepoEnabled resolves AdvisoryConfig.PerRepo: an explicit value wins,
// otherwise AdvisoryPerRepoEnvVar, otherwise off (one report, in the primary
// repo). An unparseable env value is ignored and resolves to off.
func (a AdvisoryConfig) PerRepoEnabled() bool {
	if a.PerRepo != nil {
		return *a.PerRepo
	}
	if v := strings.TrimSpace(os.Getenv(AdvisoryPerRepoEnvVar)); v != "" {
		if on, err := strconv.ParseBool(v); err == nil {
			return on
		}
	}
	return false
}

// AutoCloseSupersededEnabled resolves GovernorConfig.AutoCloseSuperseded
// with its default (on).
func (g GovernorConfig) AutoCloseSupersededEnabled() bool {
	return g.AutoCloseSuperseded == nil || *g.AutoCloseSuperseded
}

// GovernorReviewConfig is governor.review: how the governor treats the
// review swarm's verdicts on hive-authored PRs.
type GovernorReviewConfig struct {
	// AutoDecideQuestions lets the hive answer a reviewer's scope or
	// follow-up QUESTION on its own green, finding-free PR through the
	// delegated-decision path instead of parking the PR at stage/085 for a
	// person (hivecommons/docs#618: "this is auto-merge material, not
	// needs-human"). Policy sign-off asks — workflow edits from a fork,
	// secrets / permissions / OWNERS / security paths, auto_merge or
	// human_merge_paths changes, an explicit owner-only guard in the ask —
	// still park. At most one auto-decision per head; a new push re-asks.
	// Default on. See review.ClassifyDecisionQuestion for the two classes.
	AutoDecideQuestions *bool `yaml:"auto_decide_questions,omitempty" json:"auto_decide_questions,omitempty"`
}

// AutoDecideQuestionsEnabled resolves GovernorReviewConfig.AutoDecideQuestions
// with its default (on).
func (r GovernorReviewConfig) AutoDecideQuestionsEnabled() bool {
	return r.AutoDecideQuestions == nil || *r.AutoDecideQuestions
}

// Defaults for the merge-hotspot advisor (GovernorConfig.Hotspot*).
const (
	DefaultHotspotWindowDays  = 7
	DefaultHotspotMinPRs      = 6
	DefaultHotspotMinOverlaps = 3
	DefaultHotspotMinLines    = 800
	DefaultHotspotRefileDays  = 30
	DefaultHotspotMaxOpen     = 2
	DefaultHotspotMaxPerPass  = 1
)

// HotspotIssuesEnabled resolves GovernorConfig.HotspotEnabled (default on).
func (g GovernorConfig) HotspotIssuesEnabled() bool {
	return g.HotspotEnabled == nil || *g.HotspotEnabled
}

func hotspotOrDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// HotspotWindowDaysOrDefault resolves governor.hotspot_window_days.
func (g GovernorConfig) HotspotWindowDaysOrDefault() int {
	return hotspotOrDefault(g.HotspotWindowDays, DefaultHotspotWindowDays)
}

// HotspotMinPRsOrDefault resolves governor.hotspot_min_prs.
func (g GovernorConfig) HotspotMinPRsOrDefault() int {
	return hotspotOrDefault(g.HotspotMinPRs, DefaultHotspotMinPRs)
}

// HotspotMinOverlapsOrDefault resolves governor.hotspot_min_overlaps.
func (g GovernorConfig) HotspotMinOverlapsOrDefault() int {
	return hotspotOrDefault(g.HotspotMinOverlaps, DefaultHotspotMinOverlaps)
}

// HotspotMinLinesOrDefault resolves governor.hotspot_min_lines.
func (g GovernorConfig) HotspotMinLinesOrDefault() int {
	return hotspotOrDefault(g.HotspotMinLines, DefaultHotspotMinLines)
}

// HotspotRefileDaysOrDefault resolves governor.hotspot_refile_days.
func (g GovernorConfig) HotspotRefileDaysOrDefault() int {
	return hotspotOrDefault(g.HotspotRefileDays, DefaultHotspotRefileDays)
}

// HotspotMaxOpenOrDefault resolves governor.hotspot_max_open.
func (g GovernorConfig) HotspotMaxOpenOrDefault() int {
	return hotspotOrDefault(g.HotspotMaxOpen, DefaultHotspotMaxOpen)
}

// HotspotMaxPerPassOrDefault resolves governor.hotspot_max_per_pass.
func (g GovernorConfig) HotspotMaxPerPassOrDefault() int {
	return hotspotOrDefault(g.HotspotMaxPerPass, DefaultHotspotMaxPerPass)
}

// Bounds for AdvisoryConfig.UpdateIntervalS. Exported because the dashboard
// PUT validates against them and pkg/hub pins the invariant that its
// advisory-staleness threshold exceeds the maximum allowed posting cadence
// (so a healthy slow digest never reads as wedged).
const (
	// MinAdvisoryUpdateIntervalS floors a configured interval at 30s: below
	// the ~60s eval cycle the throttle is meaningless, and a typo like 3
	// would silently disable the setting.
	MinAdvisoryUpdateIntervalS = 30
	// MaxAdvisoryUpdateIntervalS caps the interval at one hour. The hub flags
	// a digest as wedged when its last successful post is older than 90
	// minutes; capping the healthy cadence at 60 minutes keeps every allowed
	// interval comfortably inside that threshold.
	MaxAdvisoryUpdateIntervalS = 3600
)

// UpdateInterval resolves UpdateIntervalS to the effective posting throttle.
// 0 means no throttle — post every eval cycle, exactly the pre-#4820 behavior
// — and a set value is clamped into [MinAdvisoryUpdateIntervalS,
// MaxAdvisoryUpdateIntervalS]. Negative values are treated as unset rather
// than clamped up, so garbage cannot silently slow a hive down.
func (a AdvisoryConfig) UpdateInterval() time.Duration {
	if a.UpdateIntervalS <= 0 {
		return 0
	}
	s := a.UpdateIntervalS
	if s < MinAdvisoryUpdateIntervalS {
		s = MinAdvisoryUpdateIntervalS
	}
	if s > MaxAdvisoryUpdateIntervalS {
		s = MaxAdvisoryUpdateIntervalS
	}
	return time.Duration(s) * time.Second
}

// DefaultAdvisoryDigestMinInterval is governor.advisory.digest_min_interval's
// default: a changed digest is rewritten at most hourly.
const DefaultAdvisoryDigestMinInterval = time.Hour

// EffectiveDigestMinInterval resolves DigestMinInterval: empty or unparseable
// → DefaultAdvisoryDigestMinInterval; an explicit zero or negative duration →
// 0, which disables the gate so an operator can restore per-cycle rewrites
// deliberately.
func (a AdvisoryConfig) EffectiveDigestMinInterval() time.Duration {
	raw := strings.TrimSpace(a.DigestMinInterval)
	if raw == "" {
		return DefaultAdvisoryDigestMinInterval
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return DefaultAdvisoryDigestMinInterval
	}
	if d <= 0 {
		return 0
	}
	return d
}

const (
	// DefaultAdvisoryPostRetryBackoffS is the default pause after a
	// write-forbidden digest post: one hour, matching the longest healthy
	// update_interval_s so the pause never looks different from a slow
	// cadence to the hub's wedged-digest alarm.
	DefaultAdvisoryPostRetryBackoffS = 3600
	// AdvisoryPostRetryBackoffEnvVar overrides DefaultAdvisoryPostRetryBackoffS
	// (seconds) when governor.advisory.post_retry_backoff_s is unset.
	AdvisoryPostRetryBackoffEnvVar = "HIVE_ADVISORY_POST_RETRY_BACKOFF_S"
)

// PostRetryBackoff resolves PostRetryBackoffS: a positive value wins, 0/absent
// falls back to AdvisoryPostRetryBackoffEnvVar and then
// DefaultAdvisoryPostRetryBackoffS, and a negative value disables the backoff
// (returns 0) so an operator can restore per-cycle retries deliberately.
func (a AdvisoryConfig) PostRetryBackoff() time.Duration {
	if a.PostRetryBackoffS < 0 {
		return 0
	}
	if a.PostRetryBackoffS > 0 {
		return time.Duration(a.PostRetryBackoffS) * time.Second
	}
	if v := strings.TrimSpace(os.Getenv(AdvisoryPostRetryBackoffEnvVar)); v != "" {
		if s, err := strconv.Atoi(v); err == nil {
			if s < 0 {
				return 0
			}
			return time.Duration(s) * time.Second
		}
	}
	return DefaultAdvisoryPostRetryBackoffS * time.Second
}

// Default governor mode thresholds, in queue items (actionable issues + open
// PRs). These are the per-repo BASE values: a hive watching one repo surges at
// 20 items, and EffectiveThreshold scales them for hives watching more.
//
// They live here rather than in pkg/governor because two callers need the same
// answer — the governor, which decides the mode, and the dashboard gauge, which
// tells the operator which numbers produced it. Those were independently
// duplicated constants before #3498; scaling one and not the other would have
// made the gauge disagree with the governor it describes.
const (
	DefaultThresholdSurge = 20
	DefaultThresholdBusy  = 10
	DefaultThresholdQuiet = 2
)

// ValidCadenceScopes are the accepted cadence_scope values. "" means "unset",
// which resolves to aggregate.
var ValidCadenceScopes = map[string]bool{
	"":                    true,
	CadenceScopeAggregate: true,
	CadenceScopePerRepo:   true,
}

// ValidateCadenceScope reports whether v is an accepted cadence mode scope.
func ValidateCadenceScope(v string) bool { return ValidCadenceScopes[v] }

// CadenceScopeMode returns the configured cadence mode scope with its default
// applied. Unset means aggregate to preserve the historical one-mode cadence
// behavior for existing hives.
func (g GovernorConfig) CadenceScopeMode() string {
	switch g.CadenceScope {
	case CadenceScopePerRepo:
		return CadenceScopePerRepo
	default:
		return CadenceScopeAggregate
	}
}

const (
	// ThresholdScalingLinear multiplies the base threshold by the repo count.
	// This is the default, and it is exactly equivalent to comparing PER-REPO
	// queue pressure against the base thresholds — the mode ladder then means
	// the same thing on a 3-repo hive as on a 39-repo one. The issue considered
	// normalizing the queue instead (queue / repos) and rejected it because it
	// changes the number the dashboard displays; scaling the thresholds reaches
	// the same outcome while leaving the displayed queue depth alone.
	ThresholdScalingLinear = "linear"
	// ThresholdScalingSqrt multiplies by ceil(sqrt(repos)) instead — a gentler
	// curve for hives whose queue depth does not grow linearly with repo count
	// (many small, quiet repos alongside a few busy ones). It reaches SURGE
	// sooner than linear does.
	ThresholdScalingSqrt = "sqrt"
	// ThresholdScalingNone disables scaling: the base thresholds are used as
	// absolute queue depths, which is the behavior from before #3498.
	ThresholdScalingNone = "none"
)

// ThresholdSourcePack marks GovernorConfig.Modes thresholds as seeded by an
// ACMM pack rather than typed by an operator (#4037). It is written only by the
// pack-apply paths and cleared by the operator threshold-write path.
const ThresholdSourcePack = "pack"

// ThresholdsArePackSeeded reports whether the explicit thresholds in Modes were
// written by a pack apply. Anything other than ThresholdSourcePack — including
// the empty value every pre-#4037 hive has — reads as operator-owned.
func (g GovernorConfig) ThresholdsArePackSeeded() bool {
	return g.ThresholdsSource == ThresholdSourcePack
}

// ValidThresholdScalings are the accepted threshold_scaling values. "" means
// "unset", which resolves to linear.
var ValidThresholdScalings = map[string]bool{
	"":                     true,
	ThresholdScalingLinear: true,
	ThresholdScalingSqrt:   true,
	ThresholdScalingNone:   true,
}

// DefaultCoverageTarget is the coverage goal (percent) used when
// governor.coverage_target is unset: the hivecommons/hive project's own gate.
const DefaultCoverageTarget = 91

// ValidateCoverageTarget reports whether v is an accepted coverage goal: 0
// (unset, resolves to the default) or a percentage in 1..100.
func ValidateCoverageTarget(v int) bool {
	return v == 0 || (v >= 1 && v <= 100)
}

// EffectiveCoverageTarget returns the configured coverage goal, falling back to
// DefaultCoverageTarget when unset or out of range. Resolved lazily (rather
// than via applyDefaults) so a nil-safe caller always gets a usable percentage.
func (g GovernorConfig) EffectiveCoverageTarget() int {
	if g.CoverageTarget >= 1 && g.CoverageTarget <= 100 {
		return g.CoverageTarget
	}
	return DefaultCoverageTarget
}

// ValidateThresholdScaling reports whether v is an accepted scaling curve.
func ValidateThresholdScaling(v string) bool { return ValidThresholdScalings[v] }

// ThresholdScalingMode returns the configured scaling curve with its default
// applied. Unset means linear: the whole point of #3498 is that a hive which
// says nothing gets thresholds matched to its size.
//
// An unrecognized value also resolves to linear rather than silently disabling
// scaling — config load rejects bad values outright, so reaching this with one
// means the value came from a path that skipped validation, and defaulting to
// the documented behavior beats defaulting to "off" for reasons nobody can see.
func (g GovernorConfig) ThresholdScalingMode() string {
	switch g.ThresholdScaling {
	case ThresholdScalingSqrt:
		return ThresholdScalingSqrt
	case ThresholdScalingNone:
		return ThresholdScalingNone
	default:
		return ThresholdScalingLinear
	}
}

// ScaleThreshold applies a scaling curve to a base threshold for a hive
// watching repoCount repos.
//
// repoCount is clamped to at least 1, so a hive with no repos: list — or one
// that watches a single repo via primary_repo — gets the unscaled base rather
// than a threshold of zero, which would put every non-empty queue in SURGE.
func ScaleThreshold(base, repoCount int, scaling string) int {
	if base <= 0 {
		return base
	}
	if repoCount < 1 {
		repoCount = 1
	}
	switch scaling {
	case ThresholdScalingNone:
		return base
	case ThresholdScalingSqrt:
		return base * int(math.Ceil(math.Sqrt(float64(repoCount))))
	default:
		return base * repoCount
	}
}

// EffectiveThreshold resolves the queue depth at which modeName engages, for a
// hive watching repoCount repos.
//
// Resolution, in order:
//
//  1. An OPERATOR-SET explicit governor.modes.<mode>.threshold greater than
//     zero wins and is returned UNSCALED. An operator who hand-tuned a number
//     meant that number, and #3498 is explicit that hand-tuned hives see no
//     behavior change: scaling a hand-tuner's `surge: 300` on a 39-repo hive
//     would produce 11700.
//  2. A PACK-SEEDED explicit threshold (governor.thresholds_source: pack) is
//     treated as the per-repo BASE and scaled, exactly like the built-in
//     defaults (#4037). This is what makes scaling reach a pack-applied hive —
//     the normal path — while keeping each level's own tuning, since L3's
//     15/10/3 and L4-L6's 10/5/2 stay distinct bases rather than collapsing
//     onto one default.
//  3. Otherwise the base default for surge/busy/quiet, scaled by repo count.
//  4. Any other mode name has no threshold (0). computeMode only ladders over
//     surge/busy/quiet — idle is the fallthrough — so a threshold on `idle` or
//     on a custom mode has never been consulted.
//
// A threshold of exactly zero in config counts as UNSET, matching the existing
// thresholdFor behavior: mode entries frequently exist only to carry cadences,
// and a literal zero would put every non-empty queue in that mode.
//
// WHY AN ABSENT MARKER MEANS "OPERATOR-SET". Every hive that applied a pack
// before #4037 has seeded thresholds and no marker, and reading those as
// pack-seeded would multiply them by the repo count the first time the new code
// ran — a silent, potentially large mode-ladder change on upgrade. Reading them
// as operator-owned instead keeps those hives exactly as they are; re-applying
// the level stamps the marker and turns scaling on as an explicit, operator-
// initiated act. Fail-quiet on upgrade, opt-in to the new behavior.
func (g GovernorConfig) EffectiveThreshold(modeName string, repoCount int) int {
	packSeeded := g.ThresholdsArePackSeeded()
	if mode, ok := g.Modes[modeName]; ok && mode.Threshold > 0 && !packSeeded {
		return mode.Threshold
	}

	var base int
	switch modeName {
	case "surge":
		base = DefaultThresholdSurge
	case "busy":
		base = DefaultThresholdBusy
	case "quiet":
		base = DefaultThresholdQuiet
	default:
		// Unknown mode: no threshold, and a pack-seeded value on it is still
		// not a threshold the ladder consults.
		return 0
	}

	// A pack-seeded value replaces the built-in base for this mode, then scales
	// the same way. A pack that seeds only some modes leaves the rest on the
	// built-in bases, which is the behavior the packs already rely on.
	if packSeeded {
		if mode, ok := g.Modes[modeName]; ok && mode.Threshold > 0 {
			base = mode.Threshold
		}
	}

	return ScaleThreshold(base, repoCount, g.ThresholdScalingMode())
}

// RepoCount returns the number of repos this hive watches, for threshold
// scaling. A hive with an empty repos: list still watches at least its primary
// repo, so the floor is 1.
func (p ProjectConfig) RepoCount() int {
	if n := len(p.Repos); n > 0 {
		return n
	}
	return 1
}

// AttributionTrailerEnabled reports whether the visible attribution trailer on
// hive-created PRs/issues is on for this hive. Default ON: a hive that says
// nothing gets the trailer; set `governor.attribution_trailer: false` to hide
// it. The audit-log entry for each creation is unconditional and is NOT gated
// by this.
func (g *GovernorConfig) AttributionTrailerEnabled() bool {
	return g.AttributionTrailer == nil || *g.AttributionTrailer
}

// ResolveLiteLLMInferenceKey resolves the API key an agent should present when
// its inference routes through the legacy "litellm" backend. It MUST agree with
// the key the entitlement/probe path validates (dashboard gateways.go/cost.go/
// openrouter.go, which use ResolveGateway(name).ResolveAPIKey()) — otherwise a
// key rotation performed via the Model Gateways tab updates only the gateway key
// file, entitlement passes, but inference keeps sending the stale legacy key and
// 401s.
//
// Resolution rule:
//   - When an EXPLICIT `gateways:` block is configured, resolve the key from the
//     gateway matching this backend (its own api_key_file — the file the Model
//     Gateways tab writes), exactly as entitlement does. One source, no drift.
//   - When NO explicit gateways are configured, fall back to the legacy
//     Governor.LiteLLM resolver, which consults the k8s Secret mount and PVC copy
//     in addition to api_key_file. The synthetic gateway from ResolvedGateways
//     lacks that multi-location fallback, so we must not use it here — preserving
//     today's behavior for classic single-`litellm:`-block hives.
//
// backend is the agent's backend name (typically "litellm"); it selects which
// explicit gateway to consult.
func (g GovernorConfig) ResolveLiteLLMInferenceKey(backend string) string {
	key, _ := g.ResolveLiteLLMInferenceKeyWithSource(backend)
	return key
}

// ResolveLiteLLMInferenceKeyWithSource is ResolveLiteLLMInferenceKey plus the
// log-safe source ("file:<path>" / "env:<NAME>") the key came from. The
// inference proxy re-runs it at request time so a rotated key is picked up
// without a restart (hive#18532).
func (g GovernorConfig) ResolveLiteLLMInferenceKeyWithSource(backend string) (string, string) {
	if len(g.Gateways) > 0 {
		if gw := g.ResolveGateway(backend); gw != nil {
			return gw.ResolveAPIKeyWithSource()
		}
	}
	return g.LiteLLM.ResolveAPIKeyWithSource()
}

// ReplanConfig governs the Phase 3 stall-replan lane: a periodic check that
// finds approved plans whose sub-tasks have stopped progressing and re-kicks the
// architect to revise them, bounded by a per-plan replan cap. It runs off the
// governor tick on its own cadence (like the trajectory lane). On by default; it
// is a no-op when there are no approved plans, so "on" is always safe.
type ReplanConfig struct {
	// Enabled turns the stall-replan lane on. Pointer so an omitted key defaults
	// to enabled, while an explicit "false" disables it.
	Enabled *bool `yaml:"enabled"`
	// IntervalS is how often (seconds) the lane scans for stalled plans. It runs
	// off the governor tick, so the effective floor is the governor eval
	// interval. 0 → default (30m).
	IntervalS int `yaml:"interval_s"`
	// StallThresholdS is how long (seconds) a plan may go without any child
	// progressing before it is considered stalled. 0 → default (6h).
	StallThresholdS int `yaml:"stall_threshold_s"`
	// MaxReplans caps replans per plan before the lane stops and escalates to a
	// human. 0 → default (5).
	MaxReplans int `yaml:"max_replans"`
}

// IsEnabled reports whether the stall-replan lane is on. Default is ON: a nil
// Enabled (key omitted) counts as enabled, only an explicit false disables it.
func (r ReplanConfig) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// ResolveReviewer returns the reviewer endpoint, API key, and model, falling
// back to the governor LiteLLM block for any field the trajectory block leaves
// empty. This is what lets the reviewer target a LiteLLM gateway, a vLLM
// server, or an llm-d front interchangeably: it only needs an
// OpenAI-compatible /v1/chat/completions URL. The key value is resolved from
// a file or env var and is never stored in hive.yaml.
func (g *GovernorConfig) ResolveReviewer() (endpoint, apiKey, model string) {
	t := g.Trajectory
	endpoint = strings.TrimRight(strings.TrimSpace(t.Endpoint), "/")
	if endpoint == "" {
		endpoint = g.LiteLLM.ResolveEndpoint()
	}
	apiKey = resolveKeyFromFileThenEnv(t.APIKeyFile, t.APIKeyEnv)
	if apiKey == "" {
		apiKey = g.LiteLLM.ResolveAPIKey()
	}
	model = strings.TrimSpace(t.Model)
	if model == "" {
		model = g.LiteLLM.DefaultModel
	}
	return endpoint, apiKey, model
}

// ReviewerReady reports whether the reviewer has both an endpoint and a model
// resolved — i.e. whether enabling the lane will actually run reviews. The UI
// uses this to distinguish "on and running" from "on but not configured", so
// a safety control never silently no-ops while showing as enabled.
func (g *GovernorConfig) ReviewerReady() bool {
	endpoint, _, model := g.ResolveReviewer()
	return endpoint != "" && model != ""
}

// resolveKeyFromFileThenEnv reads a secret from a file path, then an env var
// NAME, returning "" if neither yields a value. Mirrors the LiteLLM/inference
// resolution order without pulling in defaults.
func resolveKeyFromFileThenEnv(file, env string) string {
	if k, _ := readKeyFile(file); k != "" {
		return k
	}
	if env != "" {
		if k := os.Getenv(env); k != "" {
			return k
		}
	}
	return ""
}

// readKeyFile reads a single-value key file through the keystore, so a file
// sealed at rest (hivecommons/hive#18214, for example the durable Copilot
// token at /data/copilot-user-token) yields its plaintext, never the
// envelope. A raw os.ReadFile here sent the sealed envelope as the bearer
// token, which the knowledge advisor's endpoint refused on every call.
// problem is a log-safe description when the file is configured and present
// but unusable; it never carries file content. A missing file or an empty
// path is no problem: resolution falls through to the env var.
func readKeyFile(file string) (key, problem string) {
	if file == "" {
		return "", ""
	}
	k, err := keystore.ReadString(context.Background(), file)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", ""
	case err != nil:
		return "", fmt.Sprintf("key file %s cannot be read: %v", file, err)
	case keystore.IsEnvelopeString(k):
		// ReadString opens envelopes; one that survived is not usable.
		return "", fmt.Sprintf("key file %s still holds a sealed keystore envelope", file)
	}
	return k, ""
}

// Discovery-auth defaults for the self-hosted inference backends. Like
// LiteLLM, hive.yaml stores only the env var NAME and/or key FILE PATH —
// never the key value itself (Config.Save() writes the expanded config
// back to disk, so a key value in YAML would be persisted in plaintext).
const (
	// DefaultVLLMAPIKeyEnv is the env var consulted for the vLLM model
	// discovery API key when governor.vllm.api_key_env is not set.
	DefaultVLLMAPIKeyEnv = "HIVE_VLLM_API_KEY"
	// DefaultLLMDAPIKeyEnv is the env var consulted for the llm-d model
	// discovery API key when governor.llm-d.api_key_env is not set.
	DefaultLLMDAPIKeyEnv = "HIVE_LLMD_API_KEY"
)

type LoggingConfig struct {
	Dir        string `yaml:"dir"`
	MaxSizeMB  int    `yaml:"max_size_mb"`
	MaxAgeDays int    `yaml:"max_age_days"`
	MaxBackups int    `yaml:"max_backups"`
	Compress   bool   `yaml:"compress"`
	Level      string `yaml:"level"`
	// KickLogSource selects what per-kick agent logs (archives and the live
	// full log) are built from: KickLogSourceScrollback (tmux capture, the
	// default), KickLogSourceTranscript (the backend CLI's own transcript) or
	// KickLogSourceAuto. Empty or unknown means scrollback; KickLogSourceEnvVar
	// overrides it for one process. See kick_log_source.go.
	KickLogSource string `yaml:"kick_log_source,omitempty" json:"kick_log_source,omitempty"`
}

type LabelsConfig struct {
	Exempt []string `yaml:"exempt"`
	// AutoMerge is the label a merger/owner queue action applies to a PR.
	// Configurable because the label has to live in someone else's
	// repository, where the local convention already exists: Prow-style
	// projects have used `lgtm` for exactly this decision for years, and a
	// hive that hard-codes its own name either collides with that or forces
	// every managed repo to grow a second label meaning the same thing.
	// Defaults to DefaultAutoMergeLabel. With Prow's commit binding, Hive
	// binds `lgtm` via the `prow/lgtm` status; alternatively choose a
	// distinct label such as `hive/auto-merge`.
	AutoMerge string `yaml:"automerge"`
	// Stage configures the hive-owned stage/NN-* pipeline labels
	// (hivecommons/hive#12429; docs/labels-and-control-signals.md).
	Stage StageLabelsConfig `yaml:"stage"`
	// Author names the hive-owned `author/<kind>` authorship labels
	// (hivecommons/hive#12581). The trust axis (`role/<tier>`) is not
	// renameable.
	Author AuthorLabelsConfig `yaml:"author"`
	// ReadyForReview is the gate label the hive applies when its work on a
	// PR is done and a maintainer must review it (the ACMM level gate at
	// L3-L5). Defaults to DefaultReadyForReviewLabel. The hive never
	// applies `hold` itself (hivecommons/hive#18468): a person's `hold`
	// means hands-off. Blank or `hold` keeps the default.
	ReadyForReview string `yaml:"ready_for_review,omitempty"`
	// DecisionNeeded is the gate label the hive applies when it is blocked
	// on a human decision (reporter trust, self-authorization, the hold
	// guard, an owner-only delegated decision). Defaults to
	// DefaultDecisionNeededLabel. Blank or `hold` keeps the default.
	DecisionNeeded string `yaml:"decision_needed,omitempty"`
	// PriorityOrder ranks human-filed issues inside the actionable tier
	// (tier 0: any HIVE_ACTIONABLE_PRIORITY_LABELS label), highest priority
	// first; issues carrying none of these labels follow, oldest first
	// (hivecommons/hive#21461). Absent uses
	// github.DefaultActionablePriorityOrder (priority/critical-urgent, then
	// priority/important-soon); an explicit empty list turns the ordering
	// off. It does not admit issues to tier 0 on its own. Ignored (with a
	// boot warning) when Priority is set (hivecommons/hive#22215).
	PriorityOrder []string `yaml:"priority_order,omitempty"`
	// Priority maps GitHub labels onto the normalised priority scale
	// (urgent/high/medium/low/none) shared with the Jira and Projects work
	// sources, and replaces both legacy surfaces: the mapped labels are the
	// tier-0 membership, and inside tier 0 issues are ordered by mapped
	// priority (urgent first, then config order), then oldest first
	// (hivecommons/hive#22215). Absent keeps the legacy behaviour: the
	// mapping is seeded from HIVE_ACTIONABLE_PRIORITY_LABELS (membership)
	// and PriorityOrder (ranking). An explicit empty list turns the
	// ranking off while membership keeps its legacy source, exactly as
	// priority_order: [] does. Labels mapped to none stay in tier 0
	// unranked. When this key and a legacy surface are both set the legacy
	// one is ignored and a boot warning is logged.
	Priority []LabelPriorityConfig `yaml:"priority,omitempty"`
}

// LabelPriorityConfig is one governor.labels.priority entry: a label and
// the normalised priority (urgent/high/medium/low/none) an issue carrying
// it resolves to (hivecommons/hive#22215).
type LabelPriorityConfig struct {
	Label    string `yaml:"label" json:"label"`
	Priority string `yaml:"priority" json:"priority"`
}

// Default hive gate label names (hivecommons/hive#18468); they match
// github.DefaultReadyForReviewLabel / github.DefaultDecisionNeededLabel.
const (
	DefaultReadyForReviewLabel = "ready-for-review"
	DefaultDecisionNeededLabel = "decision-needed"
)

// ReadyForReviewLabelOrDefault returns governor.labels.ready_for_review or
// its default. `hold` is never returned: the hive must not apply it.
func (c LabelsConfig) ReadyForReviewLabelOrDefault() string {
	return gateLabelOrDefault(c.ReadyForReview, DefaultReadyForReviewLabel)
}

// DecisionNeededLabelOrDefault returns governor.labels.decision_needed or
// its default. `hold` is never returned: the hive must not apply it.
func (c LabelsConfig) DecisionNeededLabelOrDefault() string {
	return gateLabelOrDefault(c.DecisionNeeded, DefaultDecisionNeededLabel)
}

func gateLabelOrDefault(v, def string) string {
	v = strings.TrimSpace(v)
	if v == "" || strings.EqualFold(v, "hold") {
		return def
	}
	return v
}

// AuthorLabelsConfig is governor.labels.author: the label names for the
// three authorship kinds pkg/authorkind detects. Each defaults to
// `author/<kind>`; a configured name must keep the `author/` prefix so the
// stage reconciler still owns it, and the three must differ.
type AuthorLabelsConfig struct {
	// Human is the label for a PR a person pushed themselves (default author/human).
	Human string `yaml:"human,omitempty"`
	// Clanker is the label for a PR a contributor's own hive authored under
	// that contributor's login (default author/clanker).
	Clanker string `yaml:"clanker,omitempty"`
	// Hive is the label for a PR this repo's own hive authored (default author/hive).
	Hive string `yaml:"hive,omitempty"`
}

// Names returns the effective label names (defaults filled in).
func (c AuthorLabelsConfig) Names() authorkind.Names {
	return authorkind.Names{Human: c.Human, Clanker: c.Clanker, Hive: c.Hive}.Normalize()
}

// Validate rejects names outside the author/ family, duplicates, and names
// that collide with the retired `author/<tier>` role spellings the
// reconciler removes.
func (c AuthorLabelsConfig) Validate() error {
	n := c.Names()
	seen := map[string]string{}
	for key, name := range map[string]string{"human": n.Human, "clanker": n.Clanker, "hive": n.Hive} {
		if !strings.HasPrefix(name, authorkind.Prefix) || len(name) == len(authorkind.Prefix) {
			return fmt.Errorf("governor.labels.author.%s %q must start with %q", key, name, authorkind.Prefix)
		}
		switch strings.TrimPrefix(name, authorkind.Prefix) {
		case "trusted", "contributor", "newcomer", "untrusted":
			return fmt.Errorf("governor.labels.author.%s %q is a retired role spelling; role labels live under role/", key, name)
		}
		if other, dup := seen[name]; dup {
			return fmt.Errorf("governor.labels.author.%s and .%s both use %q", other, key, name)
		}
		seen[name] = key
	}
	return nil
}

// StageLabelsConfig is governor.labels.stage: the hive-owned stage/NN-*,
// author/* and stage/stalled|regressed label families.
type StageLabelsConfig struct {
	// Enabled turns the stage reconciler on. nil = true.
	Enabled *bool `yaml:"enabled"`
	// Dwell overrides the expected time an item may sit in a stage before
	// it is marked stage/stalled, keyed by stage slug (e.g. "review-pending":
	// "1h"). Unset slugs keep the built-in table default; "0" means never.
	Dwell map[string]string `yaml:"dwell,omitempty"`
	// ContributorNudge configures the comment + relay interrupt the hive
	// sends a contributor whose PR entered stage/072-returned-to-contributor
	// (hivecommons/hive#12436).
	ContributorNudge ContributorNudgeConfig `yaml:"contributor_nudge"`
	// PresenceWindow is how recent a relay heartbeat must be for the
	// contributor to count as online (default 15m). Online contributors get
	// the fix-pr relay interrupt immediately; offline ones only the comment.
	PresenceWindow string `yaml:"presence_window,omitempty"`
	// ContributorGraceOnline is how long after the nudge an ONLINE
	// contributor (relay heartbeat within presence_window) has to push a new
	// head before the hive adopts the PR (default 2h).
	ContributorGraceOnline string `yaml:"contributor_grace_online,omitempty"`
	// ContributorGraceOffline is the same grace for an offline or external
	// author who only got the GitHub comment (default 15m): an online
	// clanker keeps its claim; an offline one gets fifteen minutes.
	ContributorGraceOffline string `yaml:"contributor_grace_offline,omitempty"`
	// Adoption configures stage/074-adopted-by-hive: the hive supersedes a
	// contributor PR that is still red after the grace with an App PR that
	// preserves the author's commits, and the scanner finishes it.
	Adoption StageAdoptionConfig `yaml:"adoption"`
	// Stalled configures the stage/stalled health marker.
	Stalled StageStalledConfig `yaml:"stalled"`
	// DCO configures the hive-owned `dco` / `no-dco` labels and the
	// "missing sign-off returns the PR to its author" rule
	// (hivecommons/hive#12542).
	DCO StageDCOConfig `yaml:"dco"`
	// Engine configures the central stage engine (ADR-0025,
	// hivecommons/hive#12999) every stage write goes through.
	Engine StageEngineConfig `yaml:"engine"`
}

// StageEngineConfig is governor.labels.stage.engine (ADR-0025).
type StageEngineConfig struct {
	// Mode is shadow or enforce (default enforce). enforce: the engine's
	// derivation is written. shadow: the engine derives and counts but
	// writes nothing, so every stage label stays as found (a pause). Read
	// on every sweep, so a change applies on the next pass without a
	// restart. The pre-PR-F value off (legacy pass-through) is rejected at
	// load: the legacy derivation path it selected no longer exists.
	Mode string `yaml:"mode,omitempty"`
}

// DefaultStageEngineMode is what an unset governor.labels.stage.engine.mode
// yields: enforce, since the ADR-0025 rollout gates held on hive's own spoke
// (48 h shadow with zero mismatches, then 48 h clean enforce). Set the key to
// shadow to pause stage writes.
const DefaultStageEngineMode = stageengine.ModeEnforce

// EffectiveMode parses Mode. Unset yields DefaultStageEngineMode; an
// unparsable value yields shadow, so a typo never silently enforces.
func (c StageEngineConfig) EffectiveMode() stageengine.Mode {
	if strings.TrimSpace(c.Mode) == "" {
		return DefaultStageEngineMode
	}
	m, err := stageengine.ParseMode(c.Mode)
	if err != nil {
		return stageengine.ModeShadow
	}
	return m
}

// Validate rejects a mode outside shadow|enforce.
func (c StageEngineConfig) Validate() error {
	if _, err := stageengine.ParseMode(c.Mode); err != nil {
		return fmt.Errorf("governor.labels.stage.engine.mode: %w", err)
	}
	return nil
}

// StageDCOConfig is governor.labels.stage.dco.
type StageDCOConfig struct {
	// Required says, per repo, whether a missing Signed-off-by sends the PR
	// to stage/071 (human) / 072 (clanker), 070 when self-authored, at once. Keys are "owner/repo", a
	// bare repo name, or "*"; values true/false override detection. A repo
	// not listed is required only when the hive DETECTS a DCO gate on it: a
	// `dco`/`DCO` context in the branch's required checks or reported on the
	// PR head (the DCO App or Prow's plugin). The labels themselves are
	// written on every managed repo regardless; only the stage routing and
	// the nudge ask are gated.
	Required map[string]bool `yaml:"required,omitempty"`
}

// RequiredFor resolves the per-repo override for display ("owner/repo"):
// exact key, then bare repo, then "*". ok is false when no key matches.
func (c StageDCOConfig) RequiredFor(display string) (required, ok bool) {
	if len(c.Required) == 0 {
		return false, false
	}
	display = strings.ToLower(strings.TrimSpace(display))
	bare := display
	if i := strings.LastIndex(display, "/"); i >= 0 {
		bare = display[i+1:]
	}
	for _, key := range []string{display, bare, "*"} {
		for k, v := range c.Required {
			if strings.ToLower(strings.TrimSpace(k)) == key {
				return v, true
			}
		}
	}
	return false, false
}

// StageStalledConfig is governor.labels.stage.stalled.
type StageStalledConfig struct {
	// RequireQuiet (nil = true) measures the stage dwell from the last
	// outside activity (head push, comment, review, CI change, label change
	// by anyone but the hive) so stage/stalled means "nobody is working
	// this". false measures from entering the stage. Either way the marker
	// is never applied while the item waits on the hive (checks running,
	// reviewer verdict pending) — hivecommons/hive#12534.
	RequireQuiet *bool `yaml:"require_quiet"`
}

// IsRequireQuiet reports whether stalled requires a quiet dwell (default on).
func (c StageStalledConfig) IsRequireQuiet() bool { return c.RequireQuiet == nil || *c.RequireQuiet }

// StageAdoptionConfig is governor.labels.stage.adoption.
type StageAdoptionConfig struct {
	// Enabled turns adoption on. nil = true. Off, PRs stay in 072 and only
	// stall.
	Enabled *bool `yaml:"enabled"`
	// AfterOffline is how long the author's relay must have been offline
	// (no heartbeat within presence_window) after the 072 nudge before the
	// hive adopts a clanker PR (default 15m). Applies to authors with a
	// contributor profile on this hive.
	AfterOffline string `yaml:"after_offline,omitempty"`
	// AfterUnregistered is the wait after the 072 nudge, with no new head,
	// before the hive adopts a clanker PR whose author has NO contributor
	// profile on this hive (another hive posted it; default 15m — no
	// presence reads as offline).
	AfterUnregistered string `yaml:"after_unregistered,omitempty"`
	// OfflineGrace is the stage-stalled escape for an adoption attempt that
	// opened nothing (the supersede's replay onto the base failed) while
	// the author's clanker is still offline or unregistered: once the head
	// has sat that long since the attempt (or the clanker's last heartbeat,
	// whichever is later) it re-enters adoption instead of staying at
	// 072/085 for a contributor who cannot act (default 30m;
	// hivecommons/hive#15307).
	OfflineGrace string `yaml:"offline_grace,omitempty"`
	// RebaseAttemptTimeout is how long one fixer rebase attempt on an
	// adopted (or otherwise hive-owned) conflicting PR may wait for the
	// fixer's push before it counts as failed and the next attempt is
	// dispatched; past the attempt cap an in-place adoption re-homes to a
	// hive-owned superseding PR at once (default 15m;
	// hivecommons/hive#16023).
	RebaseAttemptTimeout string `yaml:"rebase_attempt_timeout,omitempty"`
	// InPlace lets the hive adopt by pushing to the PR's own branch when
	// GitHub allows it (same-repo head or maintainer_can_modify) instead of
	// opening a superseding App PR. nil = true.
	InPlace *bool `yaml:"in_place,omitempty"`
	// StrictAttribution makes in-place adoption fail closed on changed heads:
	// only commits GitHub links to the App bot keep ownership (the stage store
	// remembers those heads so a re-observed SHA is not re-fetched, but it is
	// not an independent evidence source). nil = true; first-deploy/old-session
	// safety is handled by the stage store until any App-linked head has been
	// recorded for the repo.
	StrictAttribution *bool `yaml:"strict_attribution,omitempty"`
	// AutoMerge lets the contributor lane merge an in-place-adopted PR under
	// the hive's own authority once the hive-authored gates pass (CI green
	// on the adopted head, reviewer verdict, DCO, diff fences, soak), without
	// requiring the original author's trust tier. nil = true. Off, an
	// adopted PR by an untrusted contributor waits for a human /lgtm.
	AutoMerge *bool `yaml:"auto_merge,omitempty"`
	// MaintainerPolicy says what adoption does when the PR's author holds
	// admin or maintain on the repository (hivecommons/hive#14524):
	// AdoptionMaintainerPolicyAdopt (default) ignores the role — a
	// clanker PR whose hive disconnected is adopted like any other;
	// AdoptionMaintainerPolicyAsk never adopts on its own but parks the
	// question with the owner (an Adopt action in the activity monitor);
	// AdoptionMaintainerPolicyNever is the pre-#14524 rule: the hive never
	// takes a maintainer's PR over and releases any adoption of one.
	MaintainerPolicy string `yaml:"maintainer_policy,omitempty"`
	// CloseSuperseded says when a supersede adoption closes a clanker- or
	// hive-authored original once the hive's copy carries its commits
	// (hivecommons/hive#15526 sat open as "Adopted → #15574 · superseded"
	// because the write-back gate wanted a repo opt-in label the
	// contributor_adopt kind requires on items the hive did not author):
	// AdoptionCloseSupersededOnAdopt (default) closes it in the adopting
	// pass by policy — an agent's PR the hive re-authored is one logical PR,
	// so no opt-in label is asked for; AdoptionCloseSupersededOnMerge keeps
	// it open until the copy merges. Human-authored originals are not
	// governed here: they close in the adopting pass only when they carry
	// a writeback opt-in label (writeback.kinds.contributor_adopt), else
	// when the copy merges.
	CloseSuperseded string `yaml:"close_superseded,omitempty"`
	// Supersede tunes supersede-mode adoption (the hive-authored copy from
	// hive/adopt-<n>).
	Supersede StageAdoptionSupersedeConfig `yaml:"supersede,omitempty"`
}

// Values for governor.labels.stage.adoption.close_superseded.
const (
	AdoptionCloseSupersededOnAdopt = "on_adopt"
	AdoptionCloseSupersededOnMerge = "on_merge"
	DefaultAdoptionCloseSuperseded = AdoptionCloseSupersededOnAdopt
)

// AdoptionCloseSupersededValues lists the accepted close_superseded values.
var AdoptionCloseSupersededValues = []string{AdoptionCloseSupersededOnAdopt, AdoptionCloseSupersededOnMerge}

// EffectiveCloseSuperseded normalises CloseSuperseded; empty or unknown
// reads as the default (on_adopt).
func (c StageAdoptionConfig) EffectiveCloseSuperseded() string {
	v := strings.ToLower(strings.TrimSpace(c.CloseSuperseded))
	for _, p := range AdoptionCloseSupersededValues {
		if v == p {
			return p
		}
	}
	return DefaultAdoptionCloseSuperseded
}

// StageAdoptionSupersedeConfig is governor.labels.stage.adoption.supersede.
type StageAdoptionSupersedeConfig struct {
	// CloseFirst closes the original PR as soon as the hive's copy is open
	// (hivecommons/hive#15135): one `hive/superseded` note names the copy,
	// and the hive reopens the original if the copy is closed unmerged, its
	// required checks stay red across two heads, or the adoption branch
	// cannot be pushed. nil = true. False keeps the pre-#15135 behaviour:
	// the original stays open at 074 until the copy merges.
	CloseFirst *bool `yaml:"close_first,omitempty"`
}

// CloseFirstEnabled reports whether a supersede adoption closes the
// original as soon as the copy exists (default on).
func (c StageAdoptionSupersedeConfig) CloseFirstEnabled() bool {
	return c.CloseFirst == nil || *c.CloseFirst
}

// Values for governor.labels.stage.adoption.maintainer_policy.
const (
	AdoptionMaintainerPolicyAdopt = "adopt"
	AdoptionMaintainerPolicyAsk   = "ask"
	AdoptionMaintainerPolicyNever = "never"
	// DefaultAdoptionMaintainerPolicy: clanker PRs are adoptable on
	// disconnect regardless of the author's repository role (owner
	// decision 2026-10-28, hivecommons/hive#14524).
	DefaultAdoptionMaintainerPolicy = AdoptionMaintainerPolicyAdopt
)

// AdoptionMaintainerPolicies lists the accepted values, default first.
var AdoptionMaintainerPolicies = []string{AdoptionMaintainerPolicyAdopt, AdoptionMaintainerPolicyAsk, AdoptionMaintainerPolicyNever}

// EffectiveMaintainerPolicy normalises MaintainerPolicy; empty or unknown
// reads as the default (adopt).
func (c StageAdoptionConfig) EffectiveMaintainerPolicy() string {
	v := strings.ToLower(strings.TrimSpace(c.MaintainerPolicy))
	for _, p := range AdoptionMaintainerPolicies {
		if v == p {
			return p
		}
	}
	return DefaultAdoptionMaintainerPolicy
}

// IsEnabled reports whether adoption runs (default on).
func (c StageAdoptionConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// AutoMergeEnabled reports whether an in-place-adopted head may merge under
// the hive's own authority (default on).
func (c StageAdoptionConfig) AutoMergeEnabled() bool { return c.AutoMerge == nil || *c.AutoMerge }

// InPlaceEnabled reports whether in-place adoption is allowed (default on).
func (c StageAdoptionConfig) InPlaceEnabled() bool { return c.InPlace == nil || *c.InPlace }

// StrictAttributionEnabled reports whether changed in-place adoption heads
// require hive-controlled evidence (default on).
func (c StageAdoptionConfig) StrictAttributionEnabled() bool {
	return c.StrictAttribution == nil || *c.StrictAttribution
}

// Defaults for the offline-adoption waits (stage 074, hivecommons/hive#12436).
const (
	DefaultAdoptAfterOffline         = 15 * time.Minute
	DefaultAdoptAfterUnregistered    = 15 * time.Minute
	DefaultAdoptOfflineGrace         = 30 * time.Minute
	DefaultAdoptRebaseAttemptTimeout = 15 * time.Minute
)

// EffectiveRebaseAttemptTimeout parses RebaseAttemptTimeout (default 15m).
func (c StageAdoptionConfig) EffectiveRebaseAttemptTimeout() time.Duration {
	return parseDurationOr(c.RebaseAttemptTimeout, DefaultAdoptRebaseAttemptTimeout)
}

// EffectiveOfflineGrace parses OfflineGrace (default 30m).
func (c StageAdoptionConfig) EffectiveOfflineGrace() time.Duration {
	return parseDurationOr(c.OfflineGrace, DefaultAdoptOfflineGrace)
}

// EffectiveAfterOffline parses AfterOffline (default 15m).
func (c StageAdoptionConfig) EffectiveAfterOffline() time.Duration {
	return parseDurationOr(c.AfterOffline, DefaultAdoptAfterOffline)
}

// EffectiveAfterUnregistered parses AfterUnregistered (default 15m).
func (c StageAdoptionConfig) EffectiveAfterUnregistered() time.Duration {
	return parseDurationOr(c.AfterUnregistered, DefaultAdoptAfterUnregistered)
}

// RerouteConfig is governor.reroute.
type RerouteConfig struct {
	// PickupTimeout is how long a rerouted PR's work may sit in the target
	// clanker's queue before the hive gives up on the reroute and falls
	// back to Adopt now (default 30m). Go duration syntax ("30m", "1h").
	PickupTimeout string `yaml:"pickup_timeout,omitempty" json:"pickup_timeout,omitempty"`
}

// DefaultReroutePickupTimeout is governor.reroute.pickup_timeout's default.
const DefaultReroutePickupTimeout = 30 * time.Minute

// EffectivePickupTimeout parses PickupTimeout (default 30m).
func (c RerouteConfig) EffectivePickupTimeout() time.Duration {
	return parseDurationOr(c.PickupTimeout, DefaultReroutePickupTimeout)
}

// Default graces before a red contributor PR is adopted (stage 074).
const (
	DefaultContributorGraceOnline  = 2 * time.Hour
	DefaultContributorGraceOffline = 15 * time.Minute
)

// EffectiveContributorGraceOnline parses ContributorGraceOnline (default 2h).
func (s StageLabelsConfig) EffectiveContributorGraceOnline() time.Duration {
	return parseDurationOr(s.ContributorGraceOnline, DefaultContributorGraceOnline)
}

// EffectiveContributorGraceOffline parses ContributorGraceOffline (default 15m).
func (s StageLabelsConfig) EffectiveContributorGraceOffline() time.Duration {
	return parseDurationOr(s.ContributorGraceOffline, DefaultContributorGraceOffline)
}

// ContributorNudgeConfig is governor.labels.stage.contributor_nudge.
type ContributorNudgeConfig struct {
	// Enabled turns the nudge on. nil = true.
	Enabled *bool `yaml:"enabled"`
	// RenudgeInterval is how long after the first nudge the hive nudges once
	// more (the documented cap is 2 nudges per PR and reason class). Unset
	// defers to auto_merge.nudge_repeat_after (default 72h).
	RenudgeInterval string `yaml:"renudge_interval,omitempty"`
	// CIFailureCooldown is how long after a CI-failure nudge a changed
	// failing-check set on a new head is folded into the PR's one nudge
	// comment instead of counting as a fresh nudge
	// (hivecommons/hive#17328). Default DefaultContributorNudgeCIFailureCooldown (6h).
	CIFailureCooldown string `yaml:"ci_failure_cooldown,omitempty"`
}

// DefaultContributorNudgeCIFailureCooldown is
// governor.labels.stage.contributor_nudge.ci_failure_cooldown's default.
const DefaultContributorNudgeCIFailureCooldown = 6 * time.Hour

// EffectiveCIFailureCooldown parses CIFailureCooldown with the 6h default.
func (c ContributorNudgeConfig) EffectiveCIFailureCooldown() time.Duration {
	return parseDurationOr(c.CIFailureCooldown, DefaultContributorNudgeCIFailureCooldown)
}

// IsEnabled reports whether the contributor nudge runs (default on).
func (c ContributorNudgeConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// DefaultPresenceWindow is governor.labels.stage.presence_window's default.
const DefaultPresenceWindow = 15 * time.Minute

// EffectiveRenudgeInterval parses RenudgeInterval; unset/invalid returns 0
// (the caller falls back to auto_merge.nudge_repeat_after).
func (c ContributorNudgeConfig) EffectiveRenudgeInterval() time.Duration {
	return parseDurationOr(c.RenudgeInterval, 0)
}

// EffectivePresenceWindow parses PresenceWindow with the 15m default.
func (s StageLabelsConfig) EffectivePresenceWindow() time.Duration {
	return parseDurationOr(s.PresenceWindow, DefaultPresenceWindow)
}

// parseDurationOr parses a config duration string; empty, unparsable or
// non-positive values return def.
func parseDurationOr(raw string, def time.Duration) time.Duration {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return def
	}
	return d
}

// IsEnabled reports whether the stage reconciler runs (default on).
func (s StageLabelsConfig) IsEnabled() bool {
	return s.Enabled == nil || *s.Enabled
}

// stageSlugs starts with the shared vocabulary so validation does not depend
// on another package registering the table as an import side effect.
var stageSlugs []string

// RegisterStageSlugs overrides the known stage slugs.
func RegisterStageSlugs(slugs []string) { stageSlugs = append([]string(nil), slugs...) }

// KnownStageSlugs returns a copy of the registered stage slugs.
func KnownStageSlugs() []string { return append([]string(nil), stageSlugs...) }

// KnownStageSlug reports whether slug is a registered stage slug. When no
// table has been registered every slug is accepted.
func KnownStageSlug(slug string) bool {
	if len(stageSlugs) == 0 {
		return true
	}
	for _, s := range stageSlugs {
		if s == slug {
			return true
		}
	}
	return false
}

// DwellOverrides parses Dwell into durations, skipping unparsable entries.
func (s StageLabelsConfig) DwellOverrides() map[string]time.Duration {
	if len(s.Dwell) == 0 {
		return nil
	}
	out := make(map[string]time.Duration, len(s.Dwell))
	for slug, raw := range s.Dwell {
		d, err := time.ParseDuration(strings.TrimSpace(raw))
		if err != nil || d < 0 {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(slug))] = d
	}
	return out
}

type SensingConfig struct {
	GHRatePatterns     []string `yaml:"gh_rate_patterns"`
	CLIExcludePatterns []string `yaml:"cli_exclude_patterns"`
	LoginPatterns      []string `yaml:"login_patterns"`
	TTLSeconds         int      `yaml:"ttl_seconds"`
	PullbackSeconds    int      `yaml:"pullback_seconds"`
}

// defaultLoginPatterns is the built-in login-detector pattern set (#3959):
// every entry matches a CLI's own login CHROME, never ordinary English, so an
// agent is not paused for merely reading or discussing an auth error. It is a
// named var (not an inline literal in applyDefaults) so persistence can
// recognize "this list IS the default" and skip writing it — see
// redactedForPersist, which is what keeps the default set from being
// materialized into saved configs and pinned there forever (#4041).
var defaultLoginPatterns = []string{
	// claude: exact prompt strings from Claude Code's login screens.
	"Please run /login",
	"Not logged in",
	// gh / copilot / gemini: the commands their CLIs tell the user to run.
	"gh auth login",
	"claude login",
	// "copilot auth login" is the Copilot CLI's full logged-out instruction.
	// The bare 2-word fragment "copilot auth" false-positived: it also matched
	// `copilot auth status` (an auth CHECK) and incidental doc/comment mentions
	// (e.g. bin/copilot-models.mjs), pausing logged-IN agents — a live quality
	// agent flapped on `(?i)copilot auth` for days (restart_count 83). Tightening
	// to the full command matches the specificity of its `gh auth login` /
	// `gemini auth login` siblings and still catches genuine Copilot logouts.
	"copilot auth login",
	"gemini auth login",
	// bob: its API-key entry prompts.
	"Enter Bob-Shell API Key",
	"Paste your API key here",
}

// legacyDefaultLoginPatterns is the pre-#3959 default login-detector list,
// frozen verbatim (values AND order) as it shipped from the day the field
// existed until da9f6ff2. It exists only for migration: every hive that saved
// its config in that window has this exact list materialized as explicit
// values (Save() marshals defaults along with everything else), which
// permanently defeated the #3959 defaults fix because defaults only apply to
// an empty list (#4041). Never extend or reorder it — a byte-identical match
// is the evidence that the list carries no operator intent.
var legacyDefaultLoginPatterns = []string{
	"please log in",
	"authentication required",
	"not logged in",
	"login required",
	"session expired",
	"token expired",
	"unauthorized.*401",
	"gh auth login",
	"claude login",
	"copilot auth",
}

// IsLegacyDefaultLoginPatterns reports whether list is byte-identical (same
// entries, same order) to the pre-#3959 default login-pattern set. Exported
// because cmd/hive's legacy state-overrides migration replays a persisted
// sensing_login list over the loaded config, which is the same materialized-
// defaults hazard applyDefaults migrates in the config file itself (#4041).
func IsLegacyDefaultLoginPatterns(list []string) bool {
	return stringSlicesEqual(list, legacyDefaultLoginPatterns)
}

// stringSlicesEqual is an exact element-wise comparison (no normalization —
// migration must only ever fire on a byte-identical match).
func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// HealthConfig holds the governor's health-related settings.
//
// It used to carry HealthcheckInterval and RestartCooldown as well. Both were
// DEAD (#7251): parsed, defaulted, validated, persisted and rendered in
// Settings, but never read by any runtime loop. An operator lowering
// "Healthcheck Interval" to 60s expecting faster detection got no change at
// all, while the cadence that actually governs liveness sweeps lived further
// down the same tab under "Agent Watchdog". Restart cooldowns likewise come
// from hard-coded constants in pkg/agent (tokenRestartCooldownSec,
// tlsErrorRestartCooldownSec) and the watchdog's own backoff ladder.
//
// They are removed rather than wired up: the watchdog (RFC #4665) is the real
// liveness system, and a second, half-implemented one beside it is worse than
// none. DeprecatedHealthcheckInterval survives only to carry an operator's
// explicit value forward into the watchdog probe interval — see
// migrateDeprecatedHealthSettings.
type HealthConfig struct {
	// DeprecatedHealthcheckInterval is read ONLY to migrate an explicitly
	// configured value into governor.watchdog.probe_interval_s. It is cleared
	// once migrated, so it does not survive a config re-save.
	//
	// Deprecated: set governor.watchdog.probe_interval_s instead.
	DeprecatedHealthcheckInterval int `yaml:"healthcheck_interval,omitempty"`
	// ModelLock stops the governor from automatically changing an agent's
	// model under budget pressure. This is a BUDGET behaviour, not a health
	// one, and the Settings UI now presents it on the Budget tab beside the
	// downgrade it disables; the config key is unchanged.
	ModelLock bool `yaml:"model_lock"`
}

type BudgetConfig struct {
	TotalTokens int64                       `yaml:"total_tokens"`
	USD         float64                     `yaml:"usd,omitempty" json:"usd,omitempty"`
	PeriodDays  int                         `yaml:"period_days"`
	CriticalPct int                         `yaml:"critical_pct"`
	Coins       map[string]CoinBudgetConfig `yaml:"coins,omitempty"`
}

type CoinBudgetConfig struct {
	TokensPerCoin float64 `yaml:"tokens_per_coin,omitempty" json:"tokens_per_coin,omitempty"`
	USDPerCoin    float64 `yaml:"usd_per_coin,omitempty" json:"usd_per_coin,omitempty"`
	Label         string  `yaml:"label,omitempty" json:"label,omitempty"`
	Budget        float64 `yaml:"budget,omitempty" json:"budget,omitempty"`
}

const (
	// DefaultBobTokensPerCoin and DefaultBobUSDPerCoin are operator-supplied
	// fallback values for Bob-account coin math. They are defaults only, not a
	// public authoritative Bob rate; operators should confirm their own account
	// conversion with their Bob team.
	DefaultBobTokensPerCoin = 500000
	DefaultBobUSDPerCoin    = 0.50
	DefaultBobCoinLabel     = "BC"

	BobTokensPerCoinEnvVar = "HIVE_BOB_TOKENS_PER_COIN"
	BobUSDPerCoinEnvVar    = "HIVE_BOB_USD_PER_COIN"
	BobCoinBudgetEnvVar    = "HIVE_BOB_COIN_BUDGET"
	BobUSDBudgetEnvVar     = "HIVE_BOB_USD_BUDGET"
)

func (b BudgetConfig) CoinConfig(backend string) (CoinBudgetConfig, bool) {
	if b.Coins == nil {
		return CoinBudgetConfig{}, false
	}
	key := strings.ToLower(strings.TrimSpace(backend))
	cc, ok := b.Coins[key]
	if !ok {
		for name, candidate := range b.Coins {
			if strings.EqualFold(strings.TrimSpace(name), key) {
				cc, ok = candidate, true
				break
			}
		}
		if !ok {
			return CoinBudgetConfig{}, false
		}
	}
	return cc, cc.TokensPerCoin > 0
}

func (c CoinBudgetConfig) TokensToCoins(tokens int64) float64 {
	if c.TokensPerCoin <= 0 || tokens <= 0 {
		return 0
	}
	return float64(tokens) / c.TokensPerCoin
}

func (c CoinBudgetConfig) CoinsToUSD(coins float64) float64 {
	if c.USDPerCoin <= 0 || coins <= 0 {
		return 0
	}
	return coins * c.USDPerCoin
}

func (c CoinBudgetConfig) USDToCoins(usd float64) float64 {
	if c.USDPerCoin <= 0 || usd <= 0 {
		return 0
	}
	return usd / c.USDPerCoin
}

func (c CoinBudgetConfig) LabelOrDefault() string {
	if strings.TrimSpace(c.Label) != "" {
		return strings.TrimSpace(c.Label)
	}
	return DefaultBobCoinLabel
}

// MinUsableBudgetTokens is the sanity floor for governor.budget.total_tokens.
// A fleet audit (#5508) found LIVE spokes configured with limits of 5, 50 and
// 1000 tokens — unit mistakes where the operator meant 5M/50M. A single model
// call consumes more than any of those, so the budget gate closes on the first
// kick and the spoke sits permanently budget-exhausted, doing no work, while
// the fleet view shows only a generic quiet hive.
//
// The floor is a plausibility test, not a policy minimum: it separates "a
// small budget" from "a value that cannot fund one call". Zero is exempt
// everywhere — total_tokens: 0 is the documented way to disable budget
// tracking entirely and must keep working.
const MinUsableBudgetTokens int64 = 100_000

// BudgetLimitBelowFloor reports whether a configured token limit is a likely
// unit mistake: positive, but too small to fund a single model call. Zero
// (budget tracking disabled) and negative values are NOT below-floor — zero is
// a legitimate mode and negatives are rejected by the normal range checks.
func BudgetLimitBelowFloor(totalTokens int64) bool {
	return totalTokens > 0 && totalTokens < MinUsableBudgetTokens
}

// SuggestBudgetUnitMistake renders the "did you mean" hint for a below-floor
// limit — "50" almost always means "50M". Returns "" when the value is not
// below the floor, so callers can use it as both the test and the message.
func SuggestBudgetUnitMistake(totalTokens int64) string {
	if !BudgetLimitBelowFloor(totalTokens) {
		return ""
	}
	return fmt.Sprintf("limit of %d tokens is below any usable budget (floor %d) — did you mean %dM?",
		totalTokens, MinUsableBudgetTokens, totalTokens)
}

type ModeConfig struct {
	Threshold int                `yaml:"threshold"`
	Cadences  map[string]Cadence `yaml:"cadences"`
}

// UnmarshalYAML implements custom unmarshaling for ModeConfig.
// The YAML format has threshold and agent cadences as sibling keys:
//
//	idle:
//	  threshold: 0
//	  scanner: 15m
//	  ci-maintainer: 15m
//
// This method separates "threshold" into the Threshold field and collects
// all other keys into the Cadences map.
func (m *ModeConfig) UnmarshalYAML(value *yaml.Node) error {
	var raw map[string]Cadence
	if err := value.Decode(&raw); err != nil {
		return err
	}

	m.Cadences = make(map[string]Cadence)

	const thresholdKey = "threshold"
	if v, ok := raw[thresholdKey]; ok {
		var t int
		if _, err := fmt.Sscanf(v.Interval(), "%d", &t); err != nil {
			return fmt.Errorf("invalid threshold value %q: %w", v.Interval(), err)
		}
		m.Threshold = t
	}

	for k, v := range raw {
		if k == thresholdKey {
			continue
		}
		m.Cadences[k] = v
	}

	return nil
}

// MarshalYAML produces the flat format expected by UnmarshalYAML:
// threshold as a sibling key alongside agent cadences.
func (m ModeConfig) MarshalYAML() (interface{}, error) {
	out := make(map[string]interface{})
	out["threshold"] = m.Threshold
	for k, v := range m.Cadences {
		out[k] = v
	}
	return out, nil
}

// GitHubIdentities lists optional GitHub App identities that act beside the
// author App (github.app_id). Phase 1 of #20153 defines only the reviewer
// identity; nothing reads it yet, so setting it changes no behaviour.
type GitHubIdentities struct {
	// Reviewer is a second, least-privilege App that posts reviews so they do
	// not come from the same bot that authored the PR. Its APPROVE is always
	// posted as COMMENT, and merge stays on the author App.
	Reviewer *GitHubAppIdentity `yaml:"reviewer,omitempty" json:"reviewer,omitempty"`
}

// GitHubAppIdentity names one GitHub App installation.
type GitHubAppIdentity struct {
	AppID          int64 `yaml:"app_id" json:"app_id"`
	InstallationID int64 `yaml:"installation_id" json:"installation_id"`
	// KeyFile is optional; empty means the per-app-id lookup
	// (gh-app-key-<app_id>.pem, see pkg/appkey).
	KeyFile string `yaml:"key_file,omitempty" json:"key_file,omitempty"`
	// AppSlug is optional; it gives the "<slug>[bot]" login.
	AppSlug string `yaml:"app_slug,omitempty" json:"app_slug,omitempty"`
	// AllowApprove is NOT a setting. A reviewer APPROVE is always posted as
	// COMMENT (maintainer decision on #20153). The field exists only so the
	// loader can see the key and refuse it, instead of the YAML decoder
	// silently dropping it.
	AllowApprove interface{} `yaml:"allow_approve,omitempty" json:"-"`
}

type GitHubConfig struct {
	// SharedUIDReadToken opts shared-UID agents into per-agent read-only App
	// token caches. Default off; agents sharing a UID can read each other's
	// caches. Requires App auth; writes continue through the relays.
	SharedUIDReadToken bool `yaml:"shared_uid_read_token,omitempty" json:"shared_uid_read_token,omitempty"`

	AppID              int64  `yaml:"app_id"`
	InstallationID     int64  `yaml:"installation_id"`
	DocsInstallationID int64  `yaml:"docs_installation_id"`
	KeyFile            string `yaml:"key_file"`
	Token              string `yaml:"token"`
	// Identities holds optional extra GitHub App identities beside the author
	// App above. Absent by default; see GitHubIdentities (#20153).
	Identities *GitHubIdentities `yaml:"identities,omitempty" json:"identities,omitempty"`
	// AdditionalBotLogins lists other App-bot accounts (e.g. a second hive's
	// "<slug>[bot]") whose issues count as hive-filed for twin, fold and
	// rejected-twin dedupe. Also the only identity source for PAT-auth hives.
	AdditionalBotLogins []string `yaml:"additional_bot_logins,omitempty" json:"additional_bot_logins,omitempty"`
	// AgentReserveFloor keeps agents from draining the shared App installation
	// core bucket below the daemon's merge/scan reserve.
	AgentReserveFloor int    `yaml:"agent_reserve_floor,omitempty" json:"agent_reserve_floor,omitempty"`
	OAuthClientID     string `yaml:"oauth_client_id"`
	// PRDetailTTLS bounds reuse of per-PR detail GETs whose head SHA and
	// updated_at still match the cheap /pulls list payload. Zero uses the
	// 30-minute default; HIVE_GITHUB_PR_DETAIL_TTL overrides it for tests.
	PRDetailTTLS int `yaml:"pr_detail_ttl_s,omitempty"`
	// GraphQLPRBatch replaces per-PR detail/check-run fan-out during scans with
	// one paginated GraphQL query per repository. Default ON (nil == true).
	GraphQLPRBatch *bool `yaml:"graphql_pr_batch,omitempty" json:"graphql_pr_batch,omitempty"`
	// GraphQLPRBatchPageSize controls the pullRequests(first:) page size.
	// Zero uses DefaultGraphQLPRBatchPageSize.
	GraphQLPRBatchPageSize int `yaml:"graphql_pr_batch_page_size,omitempty" json:"graphql_pr_batch_page_size,omitempty"`
	// Forge_ names the GitHub instance this hive's App and repos live on, as a
	// bare host: "github.com" or "github.ibm.com". It is the SINGLE
	// AUTHORITATIVE identity field — app_id, app_slug, api_url and base_url are
	// all derivable from it (see Forge, ResolvedAppID, forgeIdentities).
	//
	// Read it through the Forge() method, never directly: Forge() applies the
	// dual-read fallback that keeps a not-yet-backfilled spoke resolving exactly
	// as it does today. The trailing underscore exists solely because the method
	// owns the good name; the YAML key is a clean `forge`.
	//
	// Empty is valid during the migration window and means "infer from the URL
	// fields". Once the fleet is backfilled it becomes mandatory — per the
	// owner: explicitly defined on every spoke on every cluster, no empties, no
	// inheritance. The implicit empty is what disguised the 2026-07-31 damage.
	Forge_ string `yaml:"forge,omitempty"`
	// AppSlug is the GitHub App URL slug for the install link.
	// For public GitHub: "hivecommons-hive". For GHE: your app's slug.
	AppSlug string `yaml:"app_slug"`
	// APIURL is the GitHub API base URL. Defaults to DefaultGitHubAPIURL.
	// For GitHub Enterprise, set to e.g. "https://github.ibm.com/api/v3".
	APIURL string `yaml:"api_url"`
	// UnreachableThreshold is how many consecutive failed governor ticks mark
	// GitHub unreachable on the dashboard. Zero uses the default (3);
	// HIVE_GITHUB_UNREACHABLE_THRESHOLD overrides it.
	UnreachableThreshold int `yaml:"unreachable_threshold,omitempty" json:"unreachable_threshold,omitempty"`
	// APIReserve is the core REST quota floor where Hive sheds optional work.
	APIReserve int `yaml:"api_reserve,omitempty"`
	// APICritical is the lower core REST quota floor where Hive enters critical mode.
	APICritical int `yaml:"api_critical,omitempty"`
	// ETagCacheMaxMB bounds the memory (MiB of gzip-compressed bodies) the
	// shared GitHub conditional-request (ETag / 304) cache may hold. Zero
	// uses DefaultGitHubETagCacheMaxMB; HIVE_GITHUB_ETAG_CACHE_MAX_MB
	// overrides the file. A full cache evicts bodies other pollers are about
	// to revalidate, turning free 304s back into charged fetches.
	ETagCacheMaxMB int `yaml:"etag_cache_max_mb,omitempty" json:"etag_cache_max_mb,omitempty"`
	// ETagCacheMaxEntries bounds how many responses the ETag cache holds
	// regardless of size. Zero uses DefaultGitHubETagCacheMaxEntries;
	// HIVE_GITHUB_ETAG_CACHE_MAX_ENTRIES overrides the file.
	ETagCacheMaxEntries int `yaml:"etag_cache_max_entries,omitempty" json:"etag_cache_max_entries,omitempty"`
	// BaseURL is the GitHub web base URL. Defaults to DefaultGitHubBaseURL.
	// For GitHub Enterprise, set to e.g. "https://github.ibm.com".
	BaseURL string `yaml:"base_url"`
	// AppAuthoredPRs controls App-bot authorship: when enabled AND ai_author is
	// empty, agents author PRs/commits as the GitHub App bot ("<slug>[bot]") via
	// the App installation token, instead of the Copilot-login user.
	//
	// It is a *bool so absent (nil) is distinct from an explicit false. Default is
	// ON (see AppAuthoredPRsEnabled): App-bot authorship is now the fleet norm, so
	// a hive that says nothing gets it. Set `app_authored_prs: false` to opt a
	// specific hive OUT. This only affects write-capable hives — the token is
	// injected solely for agents whose tier CanPush() and only when a real App is
	// installed (m.appAuth != nil), so an App-less or advisory hive is unaffected.
	AppAuthoredPRs *bool `yaml:"app_authored_prs,omitempty"`
	// AppSignedCommits makes every agent-opened PR carry commits that GitHub
	// itself signed. Agents commit with plain git in their pane and cannot sign:
	// a GitHub App has no account to hold a GPG or SSH key. GitHub does sign
	// commits created through the createCommitOnBranch GraphQL mutation and
	// marks them Verified, so when this is on the PR-request watcher — the one
	// server-side choke point every agent PR passes through — re-authors the
	// head branch through that mutation with the App installation token before
	// opening the PR: one commit, signed by GitHub, authored by "<slug>[bot]",
	// carrying the agents' original messages (DCO trailers included). Without
	// it a `required_signatures` ruleset on the base branch blocks every agent
	// PR from merging no matter who approves it.
	//
	// Opt-in (nil == false) — it rewrites the agent's branch. Only meaningful
	// with an installed App; PAT-authenticated hives ignore it. Falls back to the
	// plain push, with a WARN and a reason in the request's result file, for
	// changes the mutation cannot express (file modes, symlinks, submodules) or
	// that are too large — the PR still opens, just unsigned.
	AppSignedCommits *bool `yaml:"app_signed_commits,omitempty"`
	// SelfAuthorizationHold controls the #5117 self-authorization hold: when
	// enabled, an App-authored PR whose only tracked rationale is an
	// unacknowledged hive-filed issue receives `hold` plus an explanatory
	// notice. Default ON (nil == true) so existing hives keep the current
	// governance behavior. Set `self_authorization_hold: false` or
	// HIVE_SELF_AUTHORIZATION_HOLD=false to disable it for a hive.
	SelfAuthorizationHold *bool `yaml:"self_authorization_hold,omitempty" json:"self_authorization_hold,omitempty"`
	// selfAuthorizationHoldEnvOverride is set by HIVE_SELF_AUTHORIZATION_HOLD
	// and intentionally never serialized: process env must remain the effective
	// override even if the dashboard updates the persisted YAML field at runtime.
	selfAuthorizationHoldEnvOverride *bool `yaml:"-" json:"-"`
	// ReporterTrustHold controls the #9665 reporter-trust hold: when active, an
	// App-authored PR whose rationale traces to an issue filed by a reporter
	// project.issue_filter.reporter_trust does not trust, without any configured
	// untrusted_require_labels acceptance label, receives `hold` at EVERY
	// ACMM level, including L6, plus an explanatory notice. A human
	// removes it; the App never auto-releases it. nil follows
	// reporter_trust.enabled so switching the gate on covers both halves;
	// an explicit value or HIVE_REPORTER_TRUST_HOLD decides on its own.
	ReporterTrustHold *bool `yaml:"reporter_trust_hold,omitempty" json:"reporter_trust_hold,omitempty"`
	// reporterTrustHoldEnvOverride is set by HIVE_REPORTER_TRUST_HOLD and never
	// serialized, for the same reason as selfAuthorizationHoldEnvOverride.
	reporterTrustHoldEnvOverride *bool `yaml:"-" json:"-"`
	// Notifications governs how loudly the hive's own PR bookkeeping reaches
	// people. Every new issue comment and every review submission emails
	// the author and every watcher; editing an existing comment does not.
	// See GitHubNotificationsConfig.
	Notifications GitHubNotificationsConfig `yaml:"notifications,omitempty" json:"notifications,omitempty"`
	// Attention is an opt-in, single-admitter condition episode ledger.
	Attention attention.Config `yaml:"attention,omitempty" json:"attention,omitempty"`
	// OAuthBaseURLOverride and OAuthAPIURLOverride redirect the DEVICE-FLOW LOGIN
	// endpoints away from public github.com. They are a TEST SEAM ONLY — see the
	// comment on OAuthBaseURL(). They carry the `-` yaml tag so they can never be
	// set from a hive.yaml, on the hub, or over the config API: only Go code in a
	// test can assign them.
	OAuthBaseURLOverride string `yaml:"-"`
	OAuthAPIURLOverride  string `yaml:"-"`
}

// PlaceholderAppID is the sentinel `github.app_id` written into a hive's config
// when the hive is provisioned BEFORE its real GitHub App exists — a pooled
// "available-*" placeholder, or a hive whose owner has not installed the App
// yet. Config validation requires either github.token or github.app_id, so the
// seed cannot leave app_id empty; this value fills the slot without ever naming
// a real App.
//
// It is NOT a valid GitHub App ID and must never be handed to
// github.NewAppAuth. Every test for "is a GitHub App configured?" must use
// GitHubConfig.HasApp() rather than a bare `AppID != 0` — the sentinel is
// non-zero, so a bare zero-test reports a placeholder as a real App. That is
// exactly the bug that put hosted hives into permanent CrashLoopBackOff: the
// moment installation_id became non-zero (the owner installed the App), the
// spoke committed to App auth, failed to read a PEM that was never provisioned,
// and exited before the HTTP listener bound — invisible from the dashboard.
const PlaceholderAppID int64 = 999999999

// PlaceholderOrgPrefixes are the project.org prefixes a pooled hosted slot
// carries before it is claimed: the pool replenisher seeds "available-<id>",
// and older slots carry the legacy "placeholder" form. An unclaimed slot is
// NOT org-less — the hub templates this synthetic org into the spoke
// hive.yaml — so every "is this hive onboarded yet?" test must consult this
// list rather than only checking for an empty org (#17593).
var PlaceholderOrgPrefixes = []string{"available-", "placeholder"}

// IsPlaceholderOrg reports whether org is the synthetic project.org of an
// unclaimed pool slot (case-insensitive, surrounding whitespace ignored). An
// empty org is NOT a placeholder; callers that also treat "no org at all" as
// unclaimed must test for that separately.
func IsPlaceholderOrg(org string) bool {
	org = strings.ToLower(strings.TrimSpace(org))
	if org == "" {
		return false
	}
	for _, pre := range PlaceholderOrgPrefixes {
		if strings.HasPrefix(org, pre) {
			return true
		}
	}
	return false
}

const (
	// DefaultGitHubPRDetailTTL is the default freshness window for cached
	// GET /repos/{owner}/{repo}/pulls/{number} detail responses.
	DefaultGitHubPRDetailTTL      = 30 * time.Minute
	GitHubPRDetailTTLEnv          = "HIVE_GITHUB_PR_DETAIL_TTL"
	DefaultGraphQLPRBatchPageSize = 50
)

// GitHub ETag response cache bounds (github.etag_cache_max_mb /
// github.etag_cache_max_entries). The defaults were raised from 64 MiB /
// 4096 entries: a busy multi-repo hive filled 64 MiB within hours and the
// evictions pushed its hourly REST usage back toward the installation limit.
// Bodies are stored gzip-compressed, so a MiB holds several MiB of JSON.
const (
	DefaultGitHubETagCacheMaxMB      = 128
	MaxGitHubETagCacheMaxMB          = 2048
	DefaultGitHubETagCacheMaxEntries = 8192
	MaxGitHubETagCacheMaxEntries     = 1 << 20
	GitHubETagCacheMaxMBEnv          = "HIVE_GITHUB_ETAG_CACHE_MAX_MB"
	GitHubETagCacheMaxEntriesEnv     = "HIVE_GITHUB_ETAG_CACHE_MAX_ENTRIES"
)

// EffectiveETagCacheMaxBytes is the ETag cache byte bound in bytes: the
// configured MiB, or the default when unset.
func (g GitHubConfig) EffectiveETagCacheMaxBytes() int {
	mb := g.ETagCacheMaxMB
	if mb <= 0 {
		mb = DefaultGitHubETagCacheMaxMB
	}
	return mb << 20
}

// EffectiveETagCacheMaxEntries is the ETag cache entry bound, or the default
// when unset.
func (g GitHubConfig) EffectiveETagCacheMaxEntries() int {
	if g.ETagCacheMaxEntries <= 0 {
		return DefaultGitHubETagCacheMaxEntries
	}
	return g.ETagCacheMaxEntries
}

// ValidateETagCacheLimits applies the bounds config.Validate enforces at boot
// to a (possibly partial) edit, so the Settings dialog cannot save a value the
// next start would reject.
func ValidateETagCacheLimits(maxMB, maxEntries int) error {
	if maxMB < 0 || maxMB > MaxGitHubETagCacheMaxMB {
		return fmt.Errorf("github.etag_cache_max_mb must be between 1 and %d, or 0 for the default (%d)", MaxGitHubETagCacheMaxMB, DefaultGitHubETagCacheMaxMB)
	}
	if maxEntries < 0 || maxEntries > MaxGitHubETagCacheMaxEntries {
		return fmt.Errorf("github.etag_cache_max_entries must be between 1 and %d, or 0 for the default (%d)", MaxGitHubETagCacheMaxEntries, DefaultGitHubETagCacheMaxEntries)
	}
	return nil
}

func (g GitHubConfig) PRDetailTTL() time.Duration {
	if raw := strings.TrimSpace(os.Getenv(GitHubPRDetailTTLEnv)); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			return d
		}
		if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
			return time.Duration(secs) * time.Second
		}
	}
	if g.PRDetailTTLS > 0 {
		return time.Duration(g.PRDetailTTLS) * time.Second
	}
	return DefaultGitHubPRDetailTTL
}

func (g GitHubConfig) GraphQLPRBatchEnabled() bool {
	return g.GraphQLPRBatch == nil || *g.GraphQLPRBatch
}

func (g GitHubConfig) EffectiveGraphQLPRBatchPageSize() int {
	return NormalizeGraphQLPRBatchPageSize(g.GraphQLPRBatchPageSize)
}

func NormalizeGraphQLPRBatchPageSize(n int) int {
	if n <= 0 {
		return DefaultGraphQLPRBatchPageSize
	}
	if n > 100 {
		return 100
	}
	return n
}

const (
	// DefaultGitHubAPIURL is the default GitHub API endpoint (public github.com).
	DefaultGitHubAPIURL = "https://api.github.com"
	// DefaultGitHubBaseURL is the default GitHub web URL (public github.com).
	DefaultGitHubBaseURL = "https://github.com"
	// LegacyGitHubAppSlug is the previous public Hive GitHub App slug. Hosted
	// hives may still have it in runtime YAML; public github.com resolutions
	// normalize it to DefaultGitHubAppSlug.
	LegacyGitHubAppSlug = "kubestellar-hive"
	// DefaultGitHubAppSlug is the current public Hive GitHub App slug.
	DefaultGitHubAppSlug = "hivecommons-hive"
	// DefaultOAuthClientID is the PUBLIC github.com Hive App client ID used for
	// device-flow login. Login is always github.com (see OAuthBaseURL), so this
	// is the correct client for every hive — including GHE hives, whose users
	// still sign in with a github.com identity. No secret; safe to hardcode.
	DefaultOAuthClientID = "Ov23ligE2p0gjXg6xAUf"
)

// GitLabConfig configures the GitLab forge (used when project.forge == "gitlab").
// It is entirely additive: a config that never mentions gitlab is unaffected,
// and the zero value points at public gitlab.com.
//
// The token itself is NOT stored here. Following Hive's no-hardcoded-secrets
// rule, TokenEnv names the environment variable to read the GitLab access token
// from at runtime (default GITLAB_TOKEN); the secret is never written to config.
type GitLabConfig struct {
	// URL is the GitLab instance root, e.g. "https://gitlab.com" (default) or a
	// self-managed instance "https://gitlab.example.com". The "/api/v4" path is
	// appended by the client.
	URL string `yaml:"gitlab_url,omitempty"`
	// ForgeTokens names where the GitLab access token is read from: the env
	// var token_env (default DefaultGitLabTokenEnv) or the file
	// token_file, which must sit under an allowed secret dir. The token value
	// is never persisted in config.
	cruxconfig.ForgeTokens `yaml:",inline"`
	// OAuthClientID is the client id of the GitLab OAuth application used for
	// dashboard sign-in (hivecommons/hive#22087). Not a secret: GitLab shows
	// it on the application page and it is only ever paired with the client
	// secret, which is read from an env var. Empty (the default) turns the
	// GitLab login provider off.
	OAuthClientID string `yaml:"oauth_client_id,omitempty"`
	// OAuthClientSecretEnv names the env var holding the GitLab OAuth
	// application's client secret (default DefaultGitLabOAuthSecretEnv). The
	// value is never persisted in config.
	OAuthClientSecretEnv string `yaml:"oauth_client_secret_env,omitempty"`
	// WebhookSecretEnv names the env var holding the shared secret GitLab
	// sends back in the X-Gitlab-Token header on every webhook delivery
	// (default DefaultGitLabWebhookSecretEnv). The value is never persisted
	// in config.
	WebhookSecretEnv string `yaml:"webhook_secret_env,omitempty"`
}

const (
	// DefaultGitLabURL is the public GitLab SaaS instance root.
	DefaultGitLabURL = "https://gitlab.com"
	// DefaultGitLabTokenEnv is the default env var name for the GitLab token.
	DefaultGitLabTokenEnv = "GITLAB_TOKEN"
	// DefaultGitLabOAuthSecretEnv is the default env var name for the GitLab
	// OAuth application's client secret.
	DefaultGitLabOAuthSecretEnv = "GITLAB_OAUTH_CLIENT_SECRET" // #nosec G101 -- the env var name, not a credential.
	// DefaultGitLabWebhookSecretEnv is the default env var name for the
	// GitLab webhook secret.
	DefaultGitLabWebhookSecretEnv = "GITLAB_WEBHOOK_SECRET" // #nosec G101 -- the env var name, not a credential.
)

// InstanceURL returns the configured GitLab instance root, defaulting to
// DefaultGitLabURL when unset.
func (g GitLabConfig) InstanceURL() string {
	if g.URL == "" {
		return DefaultGitLabURL
	}
	return g.URL
}

// Credentials returns the GitLab block's token sources.
func (g GitLabConfig) Credentials() cruxconfig.ForgeCredentials {
	return cruxconfig.ForgeCredentials{DefaultEnv: DefaultGitLabTokenEnv, Tokens: g.ForgeTokens}
}

// OAuthClientSecret returns the GitLab OAuth application's client secret from
// the env var OAuthClientSecretEnv names (default DefaultGitLabOAuthSecretEnv),
// or "" when it is unset. The value never enters config or logs.
func (g GitLabConfig) OAuthClientSecret() string {
	name := strings.TrimSpace(g.OAuthClientSecretEnv)
	if name == "" {
		name = DefaultGitLabOAuthSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// WebhookSecret returns the GitLab webhook secret from the env var
// WebhookSecretEnv names (default DefaultGitLabWebhookSecretEnv), or "" when
// it is unset. The receiver fails closed on "" (hivecommons/hive#22087).
func (g GitLabConfig) WebhookSecret() string {
	name := strings.TrimSpace(g.WebhookSecretEnv)
	if name == "" {
		name = DefaultGitLabWebhookSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// GiteaConfig configures the Gitea forge (used when project.forge ==
// "gitea"). Like GitLabConfig it is entirely additive: a config that never
// mentions gitea is unaffected.
//
// Gitea has no single public SaaS host, so URL has no default and must be set
// when the Gitea forge is selected. Following Hive's no-hardcoded-secrets rule,
// the token itself is NOT stored here: TokenEnv names the environment variable
// to read the Gitea access token from at runtime (default GITEA_TOKEN).
type GiteaConfig struct {
	// URL is the Gitea instance root, e.g. "https://gitea.example.com". The "/api/v1" path is appended by
	// the client. There is no default; it must be supplied for the Gitea forge.
	URL string `yaml:"gitea_url,omitempty"`
	// ForgeTokens names where the Gitea access token is read from: the env
	// var token_env (default DefaultGiteaTokenEnv) or the file
	// token_file, which must sit under an allowed secret dir. The token value
	// is never persisted in config.
	cruxconfig.ForgeTokens `yaml:",inline"`
	// OAuthClientID is the client id of the Gitea OAuth application used for
	// dashboard sign-in (hivecommons/hive#22087). Not a secret. Empty (the
	// default) turns the Gitea login provider off.
	OAuthClientID string `yaml:"oauth_client_id,omitempty"`
	// OAuthClientSecretEnv names the env var holding the Gitea OAuth
	// application's client secret (default DefaultGiteaOAuthSecretEnv). The
	// value is never persisted in config.
	OAuthClientSecretEnv string `yaml:"oauth_client_secret_env,omitempty"`
	// WebhookSecretEnv names the env var holding the secret Gitea uses to
	// HMAC-sign webhook deliveries (X-Gitea-Signature, default
	// DefaultGiteaWebhookSecretEnv). The value is never persisted in config.
	WebhookSecretEnv string `yaml:"webhook_secret_env,omitempty"`
}

const (
	// DefaultGiteaTokenEnv is the default env var name for the Gitea token.
	DefaultGiteaTokenEnv = "GITEA_TOKEN"
	// DefaultGiteaOAuthSecretEnv is the default env var name for the Gitea
	// OAuth application's client secret.
	DefaultGiteaOAuthSecretEnv = "GITEA_OAUTH_CLIENT_SECRET" // #nosec G101 -- the env var name, not a credential.
	// DefaultGiteaWebhookSecretEnv is the default env var name for the Gitea
	// webhook secret.
	DefaultGiteaWebhookSecretEnv = "GITEA_WEBHOOK_SECRET" // #nosec G101 -- the env var name, not a credential.
)

// InstanceURL returns the configured Gitea instance root. Unlike GitLab there is
// no public default, so this returns whatever was configured (possibly empty);
// selecting the Gitea forge with an empty URL is a configuration error surfaced
// at client construction.
func (g GiteaConfig) InstanceURL() string {
	return g.URL
}

// Credentials returns the Gitea block's token sources.
func (g GiteaConfig) Credentials() cruxconfig.ForgeCredentials {
	return cruxconfig.ForgeCredentials{DefaultEnv: DefaultGiteaTokenEnv, Tokens: g.ForgeTokens}
}

// OAuthClientSecret returns the Gitea OAuth application's client secret from
// the env var OAuthClientSecretEnv names (default DefaultGiteaOAuthSecretEnv),
// or "" when it is unset. The value never enters config or logs.
func (g GiteaConfig) OAuthClientSecret() string {
	name := strings.TrimSpace(g.OAuthClientSecretEnv)
	if name == "" {
		name = DefaultGiteaOAuthSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// WebhookSecret returns the Gitea webhook secret from the env var
// WebhookSecretEnv names (default DefaultGiteaWebhookSecretEnv), or "" when
// it is unset. The receiver fails closed on "" (hivecommons/hive#22087).
func (g GiteaConfig) WebhookSecret() string {
	name := strings.TrimSpace(g.WebhookSecretEnv)
	if name == "" {
		name = DefaultGiteaWebhookSecretEnv
	}
	return strings.TrimSpace(os.Getenv(name))
}

// ForgejoConfig configures the Forgejo forge (used when project.forge ==
// "forgejo"). It mirrors GiteaConfig: URL has no default, and the token itself
// is never stored here, only the name of the environment variable that holds it
// (default FORGEJO_TOKEN).
type ForgejoConfig struct {
	// URL is the Forgejo instance root, e.g. "https://codeberg.org". The
	// "/api/v1" path is appended by the client. There is no default.
	URL string `yaml:"forgejo_url,omitempty"`
	// ForgeTokens names where the Forgejo access token is read from: the env
	// var token_env (default DefaultForgejoTokenEnv) or the file
	// token_file, which must sit under an allowed secret dir. The token value
	// is never persisted in config.
	cruxconfig.ForgeTokens `yaml:",inline"`
	// Integration, when set, makes git clone and push on Forgejo repos use a
	// short-lived JWT per token tier, signed by an operator-held key, instead
	// of the access token. See ForgejoIntegrationConfig.
	Integration *ForgejoIntegrationConfig `yaml:"integration,omitempty" json:"Integration,omitempty"`
	// Login is the hive's own Forgejo username. Optional and not a secret: set
	// it when the access token is limited to specific repositories, because
	// such a token cannot read the token's own user through GET /user
	// (#19994). The sweeps then use this login to recognize the hive's own
	// pull requests and issues without that lookup.
	Login string `yaml:"login,omitempty" json:"Login,omitempty"`
}

const (
	// DefaultForgejoTokenEnv is the default env var name for the Forgejo token.
	DefaultForgejoTokenEnv = "FORGEJO_TOKEN" // #nosec G101 -- the env var name, not a credential.
)

// InstanceURL returns the configured Forgejo instance root (possibly empty).
func (g ForgejoConfig) InstanceURL() string {
	return g.URL
}

// Credentials returns the Forgejo block's token sources.
func (g ForgejoConfig) Credentials() cruxconfig.ForgeCredentials {
	return cruxconfig.ForgeCredentials{DefaultEnv: DefaultForgejoTokenEnv, Tokens: g.ForgeTokens}
}

// ─────────────────────────────────────────────────────────────────────────
// FORGE IDENTITY CONSTANTS
//
// A "forge" is the GitHub instance a hive's App and repos live on. Every
// identity value below is derived from the forge — never written independently
// — so the mixed states that broke seven hives on 2026-07-31 (a GHE app_id
// beside an empty, therefore-public api_url) cannot be constructed.
//
// These are the SPOKE-side well-known defaults. The hub carries the
// authoritative per-cluster registration in clusters.json, which may name a
// different App on either forge; these values are what a spoke falls back to
// when the hub has pushed nothing.
// ─────────────────────────────────────────────────────────────────────────
const (
	// ForgePublic is the canonical host label for public github.com. It is a
	// HOSTNAME, not a URL and not a sentinel word — unlike the hub's legacy
	// "public" request sentinel, it is directly comparable to HostLabel().
	ForgePublic = "github.com"

	// ForgeGHEIBM is the IBM GitHub Enterprise host. It is the only GHE forge
	// the fleet currently runs on; naming it as a constant keeps the derivation
	// table literal-free and makes a second GHE forge a one-line addition.
	ForgeGHEIBM = "github.ibm.com"
)

// forgeIdentity is the complete, indivisible identity set for one forge. The
// four fields move together or not at all — that atomicity is the entire point
// of deriving them from a single `forge` value.
type forgeIdentity struct {
	AppID   int64
	AppSlug string
	APIURL  string
	BaseURL string
}

// Forge identity values.
//
// PublicGitHubAppID/PublicGitHubAppSlug and the Enterprise* set are declared
// once, in provenance.go, alongside the rules that validate them — a second
// declaration of the same literal is exactly the drift those rules exist to
// catch. The GHEIBM* names below are aliases so the derivation table reads in
// forge terms without duplicating any value.
const (
	// GHEIBMAppID is the github.ibm.com Hive App's numeric ID.
	GHEIBMAppID = EnterpriseGitHubAppID
	// GHEIBMAppSlug is the github.ibm.com Hive App's URL slug. A GHE instance
	// hosts its own App registration and it is NOT named "kubestellar-hive";
	// falling back to the public slug builds an install link that 404s.
	GHEIBMAppSlug = EnterpriseGitHubAppSlug
	// GHEIBMBaseURL is the github.ibm.com web base URL.
	GHEIBMBaseURL = EnterpriseGitHubBaseURL
	// GHEIBMAPIURL is the github.ibm.com REST API root. GHE serves its API
	// under /api/v3 rather than on a separate api.* hostname.
	GHEIBMAPIURL = EnterpriseGitHubAPIURL
)

// forgeIdentities is the derivation table: forge host -> its complete identity
// set. This is the single source of truth that replaces four independently
// writable fields. Adding a forge means adding a row here; there is no way to
// express a half-identity.
var forgeIdentities = map[string]forgeIdentity{
	ForgePublic: {
		AppID:   PublicGitHubAppID,
		AppSlug: PublicGitHubAppSlug,
		// Empty, not DefaultGitHubAPIURL/DefaultGitHubBaseURL: the public forge's
		// canonical on-disk representation has ALWAYS been the empty string, and
		// ResolvedAPIURL/ResolvedBaseURL already map empty -> the public default.
		// Storing the URLs literally here would make the migration a visible
		// rewrite of every healthy public spoke's config rather than a no-op.
		APIURL:  "",
		BaseURL: "",
	},
	ForgeGHEIBM: {
		AppID:   GHEIBMAppID,
		AppSlug: GHEIBMAppSlug,
		APIURL:  GHEIBMAPIURL,
		BaseURL: GHEIBMBaseURL,
	},
}

// KnownForge reports whether host names a forge with a known identity set.
// An unknown forge is not an error — a hive may legitimately run against a
// third GHE instance the table does not name — but its identity cannot be
// DERIVED, so explicit fields remain load-bearing there.
func KnownForge(host string) bool {
	_, ok := forgeIdentities[normalizeForgeHost(host)]
	return ok
}

// normalizeForgeHost reduces any spelling of a forge — bare host, web URL, API
// URL, mixed case, trailing slash — to its canonical bare-host label.
func normalizeForgeHost(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimSuffix(strings.Trim(s, "/"), "/api/v3")
	host := strings.SplitN(s, "/", 2)[0]
	if host == "" || host == "api.github.com" {
		return ForgePublic
	}
	return host
}

// Forge returns the forge this hive's App and repos live on, as a bare host
// label ("github.com", "github.ibm.com").
//
// PRECEDENCE — and this is the whole design in three lines:
//
//  1. An explicit `forge:` wins. It is the single authoritative field.
//  2. Otherwise infer from the legacy URL fields via HostLabel()/IsGHE().
//  3. Empty everything means public github.com, as it always has.
//
// Step 2 is the DUAL-READ WINDOW. Until every spoke carries `forge:`, a spoke
// that has not been backfilled must resolve exactly as it does today — so this
// never returns anything a pre-migration hive would not already have resolved.
func (g GitHubConfig) Forge() string {
	if f := strings.TrimSpace(g.Forge_); f != "" {
		return normalizeForgeHost(f)
	}
	return normalizeForgeHost(g.HostLabel())
}

// ResolvedAppID returns the GitHub App ID for this hive, completing the
// resolver set alongside ResolvedAPIURL/ResolvedBaseURL/ResolvedAppSlug.
//
// An explicitly configured app_id wins — including the placeholder sentinel,
// which callers detect with IsPlaceholderApp() and must keep seeing. Only when
// app_id is unset is it derived from the forge, which is what lets a hive be
// described by `forge:` alone.
func (g GitHubConfig) ResolvedAppID() int64 {
	if g.AppID != 0 {
		return g.AppID
	}
	if id, ok := forgeIdentities[g.Forge()]; ok {
		return id.AppID
	}
	return 0
}

// ForgeIdentityMismatches reports every identity field that CONTRADICTS this
// hive's forge. Empty means the identity set is coherent.
//
// This is the check that would have caught the 2026-07-31 incident at the
// write boundary. It differs from IdentitySetIssues in the way that matters:
// IdentitySetIssues compares the four fields against EACH OTHER, so it is blind
// whenever the pushed value is the only GHE-looking field present (a GHE app_id
// beside a public slug and empty URLs produces no disagreement at all — verified).
// This compares each field against the DECLARED forge, which is an external
// anchor the pusher does not control.
//
// A field that is empty is not a mismatch: empty means "derive me".
func (g GitHubConfig) ForgeIdentityMismatches() []string {
	forge := g.Forge()
	want, known := forgeIdentities[forge]
	if !known {
		// A forge outside the table has no derivable identity to compare
		// against. Reporting mismatches here would flag every legitimate
		// third-forge hive; saying nothing keeps explicit fields authoritative
		// exactly where they still need to be.
		return nil
	}
	var out []string
	// app_id is compared only when a REAL App is configured. The placeholder
	// sentinel means "no App yet" and legitimately appears on both forges.
	if g.AppID != 0 && !g.IsPlaceholderApp() && g.AppID != want.AppID {
		out = append(out, fmt.Sprintf(
			"app_id %d does not belong to forge %s (expected %d) — an App ID from another forge returns 404 Integration not found on token creation",
			g.AppID, forge, want.AppID))
	}
	if s := g.NormalizedAppSlug(); s != "" && !strings.EqualFold(s, want.AppSlug) {
		out = append(out, fmt.Sprintf(
			"app_slug %q does not belong to forge %s (expected %q) — the App install link would 404",
			strings.TrimSpace(g.AppSlug), forge, want.AppSlug))
	}
	if u := strings.TrimSpace(g.APIURL); u != "" && normalizeForgeHost(u) != forge {
		out = append(out, fmt.Sprintf(
			"api_url %q names forge %s, not %s", u, normalizeForgeHost(u), forge))
	}
	if u := strings.TrimSpace(g.BaseURL); u != "" && normalizeForgeHost(u) != forge {
		out = append(out, fmt.Sprintf(
			"base_url %q names forge %s, not %s", u, normalizeForgeHost(u), forge))
	}
	return out
}

// IsPlaceholderApp reports whether app_id is the "no real App yet" sentinel.
func (g GitHubConfig) IsPlaceholderApp() bool {
	return g.AppID == PlaceholderAppID
}

// HasApp reports whether a REAL GitHub App is configured — a non-zero app_id
// that is not the placeholder sentinel. This is the only correct presence test
// for App auth; `AppID != 0` treats a placeholder as real.
//
// It deliberately says nothing about installation_id or the key file: those are
// separate readiness conditions (see HasUsableApp) that a hive can acquire
// later, over the heartbeat or the config API.
func (g GitHubConfig) HasApp() bool {
	return g.AppID != 0 && !g.IsPlaceholderApp()
}

// HasUsableApp reports whether App auth can actually be attempted: a real
// app_id AND an installation to mint tokens against. The key file is resolved
// separately (config value, then $GH_APP_KEY_FILE, then the on-disk fallbacks),
// so it is not part of this test.
func (g GitHubConfig) HasUsableApp() bool {
	return g.HasApp() && g.InstallationID != 0
}

// ConfiguredButUninstalled reports the half-configured state that must NEVER
// read as healthy: a real App is named but there is no installation to mint
// tokens against. Every token this hive will ever hold is App-minted, so this
// state means auth is a countdown — any client still working is riding a
// cached token that cannot be renewed. Callers use this to raise the install
// banner and fail github_auth from CONFIG truth, not from whether a residual
// token still breathes.
func (g GitHubConfig) ConfiguredButUninstalled() bool {
	return g.HasApp() && g.InstallationID == 0
}

// ResolvedAPIURL returns the configured API URL or the default for github.com.
func (g GitHubConfig) ResolvedAPIURL() string {
	if g.APIURL != "" {
		return g.APIURL
	}
	return DefaultGitHubAPIURL
}

// ResolvedBaseURL returns the base URL of the GitHub the hive's App/repos live
// on, as a full "https://host" URL. It prefers an explicit base_url, but falls
// back to the host of api_url when base_url is blank — pooled/placeholder GHE
// hives legitimately carry base_url: "" with api_url: https://github.ibm.com/api/v3,
// and resolving those to github.com breaks App-host-derived URLs (notably the
// App install link, which would point at github.com/apps/... instead of the GHE
// github.ibm.com/github-apps/... path). This mirrors HostLabel()'s base-or-api
// derivation. Login/device-flow paths deliberately do NOT use this — see
// OAuthBaseURL, which is always public github.com.
func (g GitHubConfig) ResolvedBaseURL() string {
	if g.BaseURL != "" {
		return g.BaseURL
	}
	// base_url blank: derive from api_url's host if it points at a GHE instance.
	if host := g.HostLabel(); host != DefaultGitHubBaseURL[len("https://"):] {
		return "https://" + host
	}
	return DefaultGitHubBaseURL
}

// IsGHE returns true if the hive's App/repos live on a GitHub Enterprise instance
// rather than public github.com. It looks at BOTH base_url and api_url (via
// HostLabel), so a hive carrying only a GHE api_url (base_url: "") is still
// correctly recognized as GHE — matching ResolvedBaseURL and HostLabel.
func (g GitHubConfig) IsGHE() bool {
	return g.HostLabel() != DefaultGitHubBaseURL[len("https://"):]
}

// HostLabel returns the bare GitHub hostname this hive's App/repos live on:
// "github.com" for public GitHub, or the GHE hostname (e.g. "github.ibm.com").
//
// It is the DEFINITIVE host for display and reporting, and deliberately looks at
// BOTH base_url and api_url. Many hives (notably pooled placeholders) carry an
// empty base_url but a GHE api_url (api_url: https://github.ibm.com/api/v3,
// base_url: "") — reporting the host from base_url alone renders those as
// github.com and under-counts GHE hives in the spokes table. Preferring base_url
// when set, then falling back to the api_url's host, makes the reported host
// match the GitHub the hive actually talks to.
func (g GitHubConfig) HostLabel() string {
	pick := g.BaseURL
	if pick == "" {
		pick = g.APIURL
	}
	pick = strings.TrimSpace(pick)
	pick = strings.TrimPrefix(pick, "https://")
	pick = strings.TrimPrefix(pick, "http://")
	pick = strings.TrimSuffix(strings.Trim(pick, "/"), "/api/v3")
	host := strings.SplitN(pick, "/", 2)[0]
	if host == "" || strings.EqualFold(host, "api.github.com") {
		return DefaultGitHubBaseURL[len("https://"):] // "github.com"
	}
	return host
}

// OAuthBaseURL and OAuthAPIURL are the hosts used for DEVICE-FLOW LOGIN and
// user-identity token validation. They are ALWAYS public github.com, decoupled
// from the App/repo host (ResolvedBaseURL/ResolvedAPIURL, which may be GHE).
//
// Why the split: the Hive login OAuth app (oauth_client_id, default the public
// "Ov23ligE2p0gjXg6xAUf") is a github.com app, and every user signs in with a
// github.com identity — even on a hive whose REPOS and GitHub App live on GHE.
// Pointing the device-flow endpoints at a GHE host (as ResolvedBaseURL does for
// a GHE hive) makes GitHub return "Not Found" and the dashboard shows "could not
// verify GitHub identity". Login must therefore use these fixed public hosts;
// only the App-token / repo-API paths follow the per-hive (possibly GHE) host.
// The oauth_*_url_override fields exist ONLY as a test seam. They are
// deliberately absent from every production config: a hive that sets them would
// send its users' device-flow login to a non-github.com host, which is exactly
// the misconfiguration the split above prevents. Tests point them at an
// httptest server so the login path can be exercised without touching the real
// github.com endpoints — see TestMain in pkg/dashboard, which additionally
// hard-fails any test that leaves them unset and would otherwise dial out.
func (g GitHubConfig) OAuthBaseURL() string {
	if g.OAuthBaseURLOverride != "" {
		return g.OAuthBaseURLOverride
	}
	return DefaultGitHubBaseURL
}

func (g GitHubConfig) OAuthAPIURL() string {
	if g.OAuthAPIURLOverride != "" {
		return g.OAuthAPIURLOverride
	}
	return DefaultGitHubAPIURL
}

// OAuthClientIDResolved returns the client ID for device-flow login: the
// configured oauth_client_id, or the public github.com default. Because login
// is always github.com, the default is correct for every hive — a GHE hive must
// not fall back to a GHE client ID here, or device flow against github.com fails
// with an unknown-client error. A hive that has explicitly set oauth_client_id
// to a github.com app keeps that; the default only fills a blank.
func (g GitHubConfig) OAuthClientIDResolved() string {
	if g.OAuthClientID != "" {
		return g.OAuthClientID
	}
	return DefaultOAuthClientID
}

// ResolvedAppSlug returns the app slug for this hive: the configured value,
// else the slug DERIVED from the forge, else the public default.
//
// The forge step is what stops a GHE hive that names only `forge:` from falling
// back to "kubestellar-hive" — a slug that names no App on GHE and builds an
// install link that 404s. That 404 is the failure this whole design exists to
// make unrepresentable, so the derivation belongs here rather than at call sites.
func (g GitHubConfig) ResolvedAppSlug() string {
	if g.AppSlug != "" {
		return g.NormalizedAppSlug()
	}
	if id, ok := forgeIdentities[g.Forge()]; ok && id.AppSlug != "" {
		return id.AppSlug
	}
	return DefaultGitHubAppSlug
}

// NormalizedAppSlug returns AppSlug after applying slug migrations for THIS
// hive's forge.
//
// THE FORGE IS THE SOURCE OF TRUTH, NEVER app_id. An app_id is an opaque number
// that carries no forge information on its own, so letting it select the
// normalization rule is how a public-forge hive carrying the enterprise App ID
// had its slug rewritten to the enterprise slug: the second rule overwrote the
// first because both matched. Reading the forge once, from Forge(), makes that
// mixed state impossible to "normalize" into a coherent-looking wrong answer —
// it stays visibly wrong (and is refused by ForgeIdentityMismatches).
//
// Public github.com applies the public migration. The known enterprise host
// applies the enterprise migration. Any other forge (a third GHE instance) keeps
// its explicit slug untouched, exactly as before.
func (g GitHubConfig) NormalizedAppSlug() string {
	slug := strings.TrimSpace(g.AppSlug)
	if slug == "" {
		return ""
	}
	forge := normalizeForgeHost(g.Forge())
	switch {
	case forge == ForgePublic:
		return NormalizePublicGitHubAppSlug(slug)
	case forge == normalizeForgeHost(EnterpriseGitHubBaseURL):
		return NormalizeEnterpriseGitHubAppSlug(slug)
	}
	return slug
}

// NormalizePublicGitHubAppSlug maps the legacy public github.com Hive App slug
// to the current slug while preserving any non-legacy slug.
func NormalizePublicGitHubAppSlug(slug string) string {
	slug = strings.TrimSpace(slug)
	if strings.EqualFold(slug, LegacyGitHubAppSlug) {
		return DefaultGitHubAppSlug
	}
	return slug
}

// NormalizeEnterpriseGitHubAppSlug maps the legacy github.ibm.com Hive App slug
// to the current slug while preserving any non-legacy slug.
func NormalizeEnterpriseGitHubAppSlug(slug string) string {
	slug = strings.TrimSpace(slug)
	if strings.EqualFold(slug, LegacyEnterpriseGitHubAppSlug) {
		return EnterpriseGitHubAppSlug
	}
	return slug
}

// forgeOfKnownAppSlug maps a KNOWN Hive/Visual Hive App slug to the forge that
// registered it, or "" for any other slug.
//
// It is the slug-side companion to ForgeOfAppID, and exists for the same
// reason: the install link is built from a slug, so a slug that positively
// belongs to another forge's App registry must be refused even when the app_id
// is absent or stale. Unknown slugs are never a mismatch — a per-instance App
// (katamari-hive, acme-ghe) is a legitimate deployment.
func forgeOfKnownAppSlug(slug string) string {
	switch {
	case strings.EqualFold(slug, PublicGitHubAppSlug),
		strings.EqualFold(slug, LegacyGitHubAppSlug),
		strings.EqualFold(slug, VizHivePublicAppSlug):
		return ForgePublic
	case strings.EqualFold(slug, EnterpriseGitHubAppSlug),
		strings.EqualFold(slug, LegacyEnterpriseGitHubAppSlug),
		strings.EqualFold(slug, VizHiveEnterpriseAppSlug):
		return normalizeForgeHost(EnterpriseGitHubBaseURL)
	}
	return ""
}

// ForgeOfAppSlug is the exported form of forgeOfKnownAppSlug, for callers in
// pkg/hub that must refuse a slug belonging to another forge's App registry.
// Same contract: "" for an unrecognised slug, and unknown is never a mismatch.
func ForgeOfAppSlug(slug string) string { return forgeOfKnownAppSlug(slug) }

// AppInstallMismatch reports why this hive's App identity cannot be used to
// build a GitHub App install link, or "" when it can.
//
// The install link names an App registry: github.com/apps/<slug> on public
// GitHub, <host>/github-apps/<slug> on Enterprise. Those registries are
// separate, so a link built from an App registered on the OTHER host sends the
// user to a page that cannot list their repos — the exact live failure where a
// github.com org was shown a github.ibm.com install URL. When the resolved
// app_id or slug positively belongs to a different forge than the link's base,
// there is no correct URL to emit; callers must render "not available" rather
// than a plausible wrong link.
//
// Unknown App IDs and slugs are not mismatches (third forge, self-hosted).
func (g GitHubConfig) AppInstallMismatch() string {
	forge := normalizeForgeHost(g.Forge())
	// An explicit `forge:` and populated forge URLs must agree. If they do not,
	// no single forge is authoritative enough to build a link from. Empty URLs
	// are silence, not disagreement, and are resolved from the explicit forge
	// by AppInstallURL.
	if strings.TrimSpace(g.Forge_) != "" && (strings.TrimSpace(g.BaseURL) != "" || strings.TrimSpace(g.APIURL) != "") {
		if urlForge := normalizeForgeHost(g.HostLabel()); urlForge != forge {
			return "forge " + forge + " does not match api_url/base_url forge " + urlForge +
				" — the App install link would point at the wrong registry"
		}
	}
	if appForge := ForgeOfAppID(g.ResolvedAppID()); appForge != "" && normalizeForgeHost(appForge) != forge {
		return "app_id " + strconv.FormatInt(g.ResolvedAppID(), 10) + " does not belong to forge " + forge +
			" (it is the App on " + appForge + ") — the App install link would 404"
	}
	if slug := g.ResolvedAppSlug(); slug != "" {
		if slugForge := forgeOfKnownAppSlug(slug); slugForge != "" && normalizeForgeHost(slugForge) != forge {
			return "app_slug " + strconv.Quote(slug) + " does not belong to forge " + forge +
				" (it is the App on " + slugForge + ") — the App install link would 404"
		}
	}
	return ""
}

// BotLogin returns the GitHub App bot login ("<app-slug>[bot]") when a GitHub
// App is configured (AppID set), or "" otherwise. This is the account that
// actually authors PRs and commits when the hive authenticates as an
// installation rather than a personal token.
func (g GitHubConfig) BotLogin() string {
	// Only a REAL, installed App has a bot that can author anything. A bare
	// `AppID != 0` also passes for the placeholder sentinel (PlaceholderAppID)
	// and for a real app_id that was never installed (installation_id: 0) —
	// neither can mint a token or author a PR, so neither has a bot login. Using
	// HasUsableApp() keeps EffectiveAIAuthor() empty for those, so the UI shows
	// "-" (no author) rather than a phantom "<slug>[bot]" for an App-less hive.
	if !g.HasUsableApp() {
		return ""
	}
	return g.ResolvedAppSlug() + "[bot]"
}

// ReviewerIdentity returns the opt-in reviewer App identity
// (github.identities.reviewer). It reports true only when the reviewer has
// both app_id and installation_id set AND the author App is usable
// (HasUsableApp): the reviewer identity never stands in for a missing author
// App. Absent identities return the zero value and false.
func (g GitHubConfig) ReviewerIdentity() (GitHubAppIdentity, bool) {
	if g.Identities == nil || g.Identities.Reviewer == nil {
		return GitHubAppIdentity{}, false
	}
	r := *g.Identities.Reviewer
	if r.AppID <= 0 || r.InstallationID <= 0 || !g.HasUsableApp() {
		return GitHubAppIdentity{}, false
	}
	r.KeyFile = strings.TrimSpace(r.KeyFile)
	r.AppSlug = strings.TrimSpace(r.AppSlug)
	r.AllowApprove = nil
	return r, true
}

// ReviewerBotLogin returns the reviewer App's bot login ("<slug>[bot]"), or
// "" when no usable reviewer identity is configured or its app_slug is unset.
func (g GitHubConfig) ReviewerBotLogin() string {
	r, ok := g.ReviewerIdentity()
	if !ok || r.AppSlug == "" {
		return ""
	}
	return r.AppSlug + "[bot]"
}

// EffectiveAIAuthor returns the GitHub identity agents should author PRs and
// commits as. An explicitly configured project.ai_author always wins. When
// ai_author is empty, the result depends on the opt-in github.app_authored_prs
// flag: if set, agents author as the GitHub App bot ("<slug>[bot]") — deriving
// the bot login here rather than persisting it into ai_author keeps App-bot mode
// durable across restarts (clearing ai_author is enough; nothing writes the bot
// name back into config). If the flag is NOT set, this returns "" exactly as
// before, so a hive that has not opted in behaves identically on upgrade.
func (c *Config) EffectiveAIAuthor() string {
	if c.Project.AIAuthor != "" {
		return c.Project.AIAuthor
	}
	if c.GitHubAppAuthoredPRsEnabled() {
		return c.GitHub.BotLogin()
	}
	return ""
}

// AppAuthoredPRsEnabled reports whether App-bot authorship is on for this hive.
// The default is ON (nil == true): App-bot authorship is the fleet norm, so a
// hive that never set app_authored_prs gets it. Only an explicit
// `app_authored_prs: false` disables it. Note this is only the INTENT — the
// token is still injected solely for CanPush() tiers with a real App installed,
// so an App-less or advisory hive never actually writes regardless of this flag.
func (g GitHubConfig) AppAuthoredPRsEnabled() bool {
	if g.AppAuthoredPRs == nil {
		return true
	}
	return *g.AppAuthoredPRs
}

// AppInstallURL returns the full URL to install the GitHub App.
// For GHE: {base_url}/github-apps/{slug}/installations/new
// For github.com: https://github.com/apps/{slug}/installations/new
//
// It returns "" for a GitHub Enterprise host whose App slug is neither
// configured nor derivable from the forge-identity table.
//
// # WHY EMPTY RATHER THAN A BEST-EFFORT URL
//
// DefaultGitHubAppSlug names the App registered on PUBLIC
// github.com. GitHub Enterprise hosts a SEPARATE App registry, and an enterprise
// registration is rarely given the same slug — so falling back to the default on
// a GHE host emits a link to an App that provably does not exist there, and the
// user lands on a GitHub 404. That is strictly worse than no link: a dead link
// reads as "this product is broken", and it sent a real user to
// github.ibm.com/github-apps/kubestellar-hive/installations/new.
//
// A KNOWN forge is different: forgeIdentities records the slug of the App
// actually registered on that host, so deriving from the table can never build
// the public-slug 404 above. This matters after a "Reset Forge App": the raw
// app_slug/base_url go blank while the resolved identity (what the Forge App
// tab displays) still names github.ibm.com — and returning "" here suppressed
// the install banner on exactly the hive that needed it (vllmd-13).
//
// For a GHE host OUTSIDE the table the empty string remains the honest answer
// — "this host's App slug was never recorded" — and callers render it as a
// legible message naming the missing config instead of a button that 404s.
// Public github.com keeps the default, where it is correct by construction.
func (g GitHubConfig) AppInstallURL() string {
	// A cross-forge identity has NO correct install URL. Return "" rather than
	// a link into the wrong registry; callers render the mismatch message from
	// AppInstallMismatch(). This is the live bug this guard exists for: a
	// github.com hive handed the github.ibm.com App produced
	// github.ibm.com/github-apps/.../installations/new, whose picker cannot see
	// any github.com repo.
	if msg := g.AppInstallMismatch(); msg != "" {
		return ""
	}
	forge := normalizeForgeHost(g.Forge())
	base := strings.TrimRight(g.ResolvedBaseURL(), "/")
	if forge != ForgePublic {
		// The forge came from an explicit `forge:` with no URL fields: derive
		// the base from it rather than letting ResolvedBaseURL fall back to
		// github.com.
		if strings.TrimSpace(g.BaseURL) == "" && strings.TrimSpace(g.APIURL) == "" {
			base = "https://" + forge
		}
		// An explicit slug wins; otherwise only the forge-identity table may
		// supply one — never DefaultGitHubAppSlug, which names no App here.
		slug := strings.TrimSpace(g.AppSlug)
		slug = NormalizeEnterpriseGitHubAppSlug(slug)
		if slug == "" {
			if id, ok := forgeIdentities[forge]; ok {
				slug = id.AppSlug
			}
		}
		if slug == "" {
			return ""
		}
		return base + "/github-apps/" + slug + "/installations/new"
	}
	return base + "/apps/" + g.ResolvedAppSlug() + "/installations/new"
}

type NotificationsConfig struct {
	Ntfy           *NtfyConfig           `yaml:"ntfy,omitempty"`
	Slack          *SlackConfig          `yaml:"slack,omitempty"`
	Discord        *DiscordConfig        `yaml:"discord,omitempty"`
	GitHubActivity *GitHubActivityConfig `yaml:"github_activity,omitempty"`
	Events         []string              `yaml:"events,omitempty" json:"events,omitempty"`
}

type NtfyConfig struct {
	Server string `yaml:"server"`
	Topic  string `yaml:"topic"`
}

type SlackConfig struct {
	Webhook string `yaml:"webhook"`
}

// DiscordRFCChannelIDEnvVar overrides notifications.discord.rfc_channel_id.
const DiscordRFCChannelIDEnvVar = "HIVE_DISCORD_RFC_CHANNEL_ID"

// Values for notifications.discord.rfc_format.
const (
	// RFCFormatLine posts one line per RFC transition (the default).
	RFCFormatLine = "line"
	// RFCFormatCard posts a rich card per RFC; it requires rfc_announcer.
	RFCFormatCard = "card"
)

// RFCFormatValid reports whether RFCFormat names a known format (or is
// unset).
func (d DiscordConfig) RFCFormatValid() bool {
	switch strings.ToLower(strings.TrimSpace(d.RFCFormat)) {
	case "", RFCFormatLine, RFCFormatCard:
		return true
	}
	return false
}

// RFCFormatMode returns the effective RFC format: RFCFormatCard when set,
// otherwise RFCFormatLine.
func (d DiscordConfig) RFCFormatMode() string {
	if strings.EqualFold(strings.TrimSpace(d.RFCFormat), RFCFormatCard) {
		return RFCFormatCard
	}
	return RFCFormatLine
}

type DiscordConfig struct {
	Webhook        string `yaml:"webhook"`
	FactoryWebhook string `yaml:"factory_webhook,omitempty"`
	// RequestsWebhookURL posts new hosted-hive provision requests to the
	// community request channel. Secret; do not expose over JSON/status APIs.
	RequestsWebhookURL string `yaml:"requests_webhook_url,omitempty" json:"-"`
	BotToken           string `yaml:"bot_token"`
	ChannelID          string `yaml:"channel_id"`
	// RFCChannelID is the channel that receives RFC lifecycle notices (an
	// RFC issue opened, closed, or taken off hold; pkg/rfcnotify). Posted
	// with BotToken; needs no ChannelID and does not start the command bot.
	// Empty (the default) disables the notices. The env var
	// HIVE_DISCORD_RFC_CHANNEL_ID overrides it.
	RFCChannelID string `yaml:"rfc_channel_id,omitempty" json:"rfc_channel_id,omitempty"`
	// RFCFormat picks how RFC notices render: "" or "line" (the default,
	// one line per transition) or "card". Card rendering lands later; today
	// "card" only switches on the rich-mode announcer gate.
	RFCFormat string `yaml:"rfc_format,omitempty" json:"rfc_format,omitempty"`
	// RFCThreads opts into one Discord thread per RFC (rich mode). Off by
	// default.
	RFCThreads bool `yaml:"rfc_threads,omitempty" json:"rfc_threads,omitempty"`
	// RFCAnnouncer designates this hive as the one announcer for
	// RFCChannelID. A rich mode (RFCFormat "card" or RFCThreads) posts
	// nothing without it, so several hives sharing a channel do not race.
	// Line mode ignores it.
	RFCAnnouncer bool `yaml:"rfc_announcer,omitempty" json:"rfc_announcer,omitempty"`
	// RFCBacklinkComment opts into a GitHub comment on the RFC linking its
	// Discord thread. Parsed now; the behaviour lands with threads.
	RFCBacklinkComment bool `yaml:"rfc_backlink_comment,omitempty" json:"rfc_backlink_comment,omitempty"`
	// RFCIncludePrivate authorizes posting RFCs from private repositories
	// (titles and links) to RFCChannelID. Off by default: a private-repo
	// RFC, or one whose visibility cannot be resolved, is not posted in
	// any mode.
	RFCIncludePrivate bool `yaml:"rfc_include_private,omitempty" json:"rfc_include_private,omitempty"`
	// AllowedUsers is an allowlist of Discord user IDs permitted to issue bot
	// COMMANDS (!kick, !pause, agent actions — anything that drives an agent).
	// SECURITY: without it, any member of the guild who can post in the channel
	// can inject prompts into the agents. When empty, command handling is
	// DISABLED (fail closed) — the bot still posts status but accepts no
	// commands — so an operator must opt in by listing the trusted user IDs.
	AllowedUsers []string `yaml:"allowed_users,omitempty"`
}

// GitHubActivityConfig gates the hub's org-wide GitHub issue/PR activity feed.
// The feed is default-off. When enabled, the hub polls org repos, diffs issue
// and PR state, and posts concise lines to notifications.discord.factory_webhook.
type GitHubActivityConfig struct {
	Enabled          bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Org              string   `yaml:"org,omitempty" json:"org,omitempty"`
	APIURL           string   `yaml:"api_url,omitempty" json:"api_url,omitempty"`
	PollIntervalS    int      `yaml:"poll_interval_s,omitempty" json:"poll_interval_s,omitempty"`
	Repos            []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	Events           []string `yaml:"events,omitempty" json:"events,omitempty"`
	AllowAuthors     []string `yaml:"allow_authors,omitempty" json:"allow_authors,omitempty"`
	DenyAuthors      []string `yaml:"deny_authors,omitempty" json:"deny_authors,omitempty"`
	FilterBots       *bool    `yaml:"filter_bots,omitempty" json:"filter_bots,omitempty"`
	FilterDependabot *bool    `yaml:"filter_dependabot,omitempty" json:"filter_dependabot,omitempty"`
}

func (g GitHubActivityConfig) EffectiveOrg(projectOrg string) string {
	if strings.TrimSpace(g.Org) != "" {
		return strings.TrimSpace(g.Org)
	}
	return strings.TrimSpace(projectOrg)
}

func (g GitHubActivityConfig) BotsFiltered() bool {
	return g.FilterBots == nil || *g.FilterBots
}

func (g GitHubActivityConfig) DependabotFiltered() bool {
	return g.FilterDependabot == nil || *g.FilterDependabot
}

// ContributeAnnouncement is the operator-set message surfaced to contributors on
// /contribute, the SSE stream, and connected relays. Text is plain, server-
// sanitised display text; Level is "info" or "warning"; ExpiresAt is optional
// RFC3339. ID is minted by the dashboard whenever Text changes so per-viewer
// dismissals reset for a new announcement.
type ContributeAnnouncement struct {
	ID        string `yaml:"id,omitempty" json:"id,omitempty"`
	Text      string `yaml:"text,omitempty" json:"text,omitempty"`
	Level     string `yaml:"level,omitempty" json:"level,omitempty"`
	ExpiresAt string `yaml:"expires_at,omitempty" json:"expires_at,omitempty"`
	// SetBy is the GitHub login of the person who last changed the text.
	SetBy string `yaml:"set_by,omitempty" json:"set_by,omitempty"`
}

// ContributeConfig groups operator-facing settings for contributor surfaces that
// are not admission/queue controls.
type ContributeConfig struct {
	// TokenMaxAge bounds registration tokens (Go duration; default 2160h / 90 days).
	TokenMaxAge string `yaml:"token_max_age,omitempty" json:"token_max_age,omitempty"`
	// TokenIdleMax optionally expires unused registration tokens (default off).
	TokenIdleMax string               `yaml:"token_idle_max,omitempty" json:"token_idle_max,omitempty"`
	HelpLinks    []ContributeHelpLink `yaml:"help_links,omitempty" json:"help_links,omitempty"`
	// MaxParallelFixes caps how many red-PR fix sessions the hive dispatches
	// to one contributor at a time, regardless of what their relay advertises
	// (hivecommons/hive#12436). 0/unset = DefaultMaxParallelFixes. A relay
	// that advertises no parallel capability always gets capacity 1.
	MaxParallelFixes int `yaml:"max_parallel_fixes,omitempty" json:"max_parallel_fixes,omitempty"`
	// MinFocusWindow is the minimum uninterrupted time a preempted primary
	// task runs after resuming before the hive may preempt it again
	// (default 30m). Only applies to relays without parallel sessions.
	MinFocusWindow string `yaml:"min_focus_window,omitempty" json:"min_focus_window,omitempty"`
}

// DefaultMaxParallelFixes is contribute.max_parallel_fixes's default.
const DefaultMaxParallelFixes = 2

// DefaultMinFocusWindow is contribute.min_focus_window's default.
const DefaultMinFocusWindow = 30 * time.Minute

// EffectiveMaxParallelFixes returns the server-side ceiling on per-contributor
// fix sessions.
func (c ContributeConfig) EffectiveMaxParallelFixes() int {
	if c.MaxParallelFixes <= 0 {
		return DefaultMaxParallelFixes
	}
	return c.MaxParallelFixes
}

// EffectiveMinFocusWindow parses MinFocusWindow with the 30m default.
func (c ContributeConfig) EffectiveMinFocusWindow() time.Duration {
	return parseDurationOr(c.MinFocusWindow, DefaultMinFocusWindow)
}

type ContributeHelpLink struct {
	Label string `yaml:"label" json:"label"`
	URL   string `yaml:"url" json:"url"`
}

// NetworkConfig groups outbound-connectivity settings.
type NetworkConfig struct {
	UpstreamProxy UpstreamProxyConfig `yaml:"upstream_proxy,omitempty" json:"upstream_proxy,omitempty"`
	// TunnelEgress is the opt-in operator destination policy for the egress
	// the proxy does not inspect (#21081). Unset keeps today's behaviour.
	TunnelEgress TunnelEgressConfig `yaml:"tunnel_egress,omitempty" json:"tunnel_egress,omitempty"`
}

// TunnelEgressConfig is the OPT-IN allow/deny policy for destinations the
// proxy reaches without inspecting the traffic: CONNECT tunnels, transparent
// TLS passthrough and plain-HTTP forwards (#21081). Both lists empty (the
// default) is exactly the behaviour without the block: every globally
// routable destination stays reachable. Patterns use the upstream_proxy.hosts
// grammar (exact host, "*.domain", ".domain", IP literal, CIDR, or "*") and
// match the host the agent named or the address it resolved to. Deny wins;
// a non-empty Allow refuses everything it does not match. Read at boot.
type TunnelEgressConfig struct {
	Allow []string `yaml:"allow,omitempty" json:"allow,omitempty"`
	Deny  []string `yaml:"deny,omitempty" json:"deny,omitempty"`
}

// Validate rejects a pattern the proxy could not parse, so a typo in a
// security policy stops the config from loading instead of being dropped.
func (c TunnelEgressConfig) Validate() error {
	if _, err := upstreamproxy.ParseHostPatterns(c.Allow); err != nil {
		return fmt.Errorf("network.tunnel_egress.allow: %w", err)
	}
	if _, err := upstreamproxy.ParseHostPatterns(c.Deny); err != nil {
		return fmt.Errorf("network.tunnel_egress.deny: %w", err)
	}
	return nil
}

// UpstreamProxyConfig names a corporate HTTP forward proxy and the hosts
// whose TLS egress (control-plane GitHub clients, in-process git, and every
// agent :443 flow intercepted by the MITM proxy) must be chained through it
// with CONNECT. Env mapping: HIVE_UPSTREAM_PROXY_URL, HIVE_UPSTREAM_PROXY_HOSTS
// (comma-separated), HIVE_NO_PROXY; when none of these nor the file block is
// set, standard HTTPS_PROXY/HTTP_PROXY/NO_PROXY apply to all hosts.
type UpstreamProxyConfig struct {
	// URL is the proxy, e.g. http://proxy.corp.example:3128 (userinfo is
	// sent as Proxy-Authorization: Basic).
	URL string `yaml:"url,omitempty" json:"url,omitempty"`
	// Hosts restricts chaining to matching hosts: exact ("ghe.corp.example"),
	// wildcard ("*.ghe.corp.example", subdomains only), dotted suffix
	// (".corp.example"), IP, CIDR, or "*". Empty means every host not in
	// NoProxy.
	Hosts []string `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	// NoProxy lists hosts (same grammar) that are always dialled directly.
	NoProxy []string `yaml:"no_proxy,omitempty" json:"no_proxy,omitempty"`
}

// UpstreamProxy converts the file block into the selector package's input.
func (c UpstreamProxyConfig) UpstreamProxy() upstreamproxy.Config {
	return upstreamproxy.Config{URL: c.URL, Hosts: c.Hosts, NoProxy: c.NoProxy}
}

type HubConfig struct {
	Enabled             bool   `yaml:"enabled"`
	URL                 string `yaml:"url"`
	IsPublic            bool   `yaml:"is_public"`
	SnapshotURL         string `yaml:"snapshot_url"`
	DashboardURL        string `yaml:"dashboard_url"`
	HiveType            string `yaml:"hive_type"`
	ClusterID           string `yaml:"cluster_id"`
	AutoSnapshot        bool   `yaml:"auto_snapshot"`
	AutoUpgrade         bool   `yaml:"auto_upgrade"`
	AutoUpgradeMode     string `yaml:"auto_upgrade_mode,omitempty"`
	ContributeSuspended bool   `yaml:"contribute_suspended"`
	// UpgradeDrainTimeoutS bounds how long a hub-instructed self-upgrade waits
	// for in-flight agent kicks to finish (new kicks are withheld meanwhile)
	// before exiting anyway. 0/unset uses the default (45 min); a negative
	// value disables draining. Resolve with EffectiveUpgradeDrainTimeout.
	UpgradeDrainTimeoutS int `yaml:"upgrade_drain_timeout_s,omitempty" json:"upgrade_drain_timeout_s,omitempty"`
	// TaskStatusPush controls the separate task-status push loop, not the core
	// heartbeat or hub-managed upgrade/config delivery. Nil defaults to true.
	// HIVE_HUB_TASK_STATUS_PUSH overrides it; resolve with TaskStatusPushEnabled.
	TaskStatusPush *bool `yaml:"task_status_push,omitempty" json:"task_status_push,omitempty"`
	// HeartbeatOmit lists sensitive-identifier classes withheld from the hub
	// heartbeat and task-status push: repos, users, task_titles,
	// dashboard_urls. Upgrade/config delivery is unaffected. See
	// docs/telemetry.md and HeartbeatOmitClasses.
	HeartbeatOmit []string `yaml:"heartbeat_omit,omitempty" json:"heartbeat_omit,omitempty"`
	// Activity configures the bounded activity digest published to the hub
	// with the heartbeat (#15963). See HubActivityConfig and ActivityEnabled.
	Activity HubActivityConfig `yaml:"activity,omitempty" json:"activity,omitempty"`
	// ContributeWallEnabled opts a hive into the public contributor wall on
	// /contribute. Default false so no deployment gets a public posting surface
	// without an operator decision.
	ContributeWallEnabled bool `yaml:"contribute_wall_enabled,omitempty"`
	// ContributeWallRetentionDays bounds persisted contributor-wall posts on the
	// hub data volume. 0/unset resolves to the dashboard's 90-day default.
	ContributeWallRetentionDays int `yaml:"contribute_wall_retention_days,omitempty"`
	// NPSEnabled opts this hive's dashboard into the NPS feedback prompt, whose
	// responses are forwarded to the hub (issue #9610). A POINTER so an absent
	// value means "use the default": ON for hub-provisioned hosted spokes, OFF
	// for every self-hosted or standalone install, because the hive never sends
	// data off-box without an explicit operator opt-in. HIVE_NPS_ENABLED
	// overrides it. Resolve with NPSFeedbackEnabled(), never the raw field.
	NPSEnabled *bool `yaml:"nps_enabled,omitempty"`
	// NPSRelayURL is the base URL of the hivecommons NPS relay (issue #9619).
	// A standalone spoke (NPS enabled, no hub link) registers a self-generated
	// Ed25519 key at <url>/register and POSTs signed responses here; a hub
	// pulls from <url>/pending and acks at <url>/ack. Empty (the default)
	// disables the relay path entirely. HIVE_NPS_RELAY_URL overrides it.
	// Resolve with EffectiveNPSRelayURL(), never the raw field.
	NPSRelayURL string `yaml:"nps_relay_url,omitempty"`
	// NPSRelayPullSecret is the hub's credential for pulling and acking relay
	// entries (issue #9619). Hub-only and a secret: never logged, and excluded
	// from JSON. HIVE_NPS_RELAY_PULL_SECRET overrides it.
	NPSRelayPullSecret string `yaml:"nps_relay_pull_secret,omitempty" json:"-"`
	// Notifications contains hub-only notification sinks. Secrets below this
	// node are intentionally excluded from JSON/status output.
	Notifications HubNotificationsConfig `yaml:"notifications,omitempty" json:"-"`
	// Contribute title/author/label filters use a single list plus a mode:
	//   - FilterModeAllow ("allow"): allowlist — an item passes ONLY if it
	//     matches the list (a non-empty list is required for the filter to gate;
	//     an empty allow list means "no items pass" is intentionally avoided —
	//     see passesContributeFilter, where an empty allow list is treated as
	//     "filter off" so a half-configured filter never silently blocks all).
	//   - FilterModeDeny ("deny", default): denylist — an item is skipped if it
	//     matches the list; everything else passes.
	// The *DenyTitles/*DenyAuthors/*DenyLabels fields hold the LIST for each
	// filter regardless of mode (names kept for backward compatibility with
	// existing on-disk config; the mode decides allow vs deny). ContributeAllowLabels
	// is retained only for one-time migration into DenyLabels+LabelsMode.
	ContributeTitlesMode  string   `yaml:"contribute_titles_mode,omitempty"`
	ContributeAuthorsMode string   `yaml:"contribute_authors_mode,omitempty"`
	ContributeLabelsMode  string   `yaml:"contribute_labels_mode,omitempty"`
	ContributeAllowLabels []string `yaml:"contribute_allow_labels"`
	ContributeDenyLabels  []string `yaml:"contribute_deny_labels"`
	// ContributeNeedsDecisionLabel is applied by contributor relays when an agent
	// concludes an issue is waiting on a maintainer decision. Nil means the default
	// needs-decision label; an explicit empty string disables relay labelling and
	// does not add a decision label to the skip set.
	ContributeNeedsDecisionLabel *string `yaml:"contribute_needs_decision_label,omitempty"`
	// ContributeAuditShareRequest is the relay audit level this hive ASKS
	// contributors to share with it (hivecommons/hive#13458): "lifecycle",
	// "commands" or "reasoning". It is advertised on auth_ok and on the
	// /contribute page so a contributor sees it before deciding; it is a
	// request only — nothing is uploaded unless the contributor opts in with
	// `hivectl hives set <name> --share-audit`, and a contributor who does not
	// is admitted exactly as before. Empty (the default) requests nothing.
	ContributeAuditShareRequest string `yaml:"contribute_audit_share_request,omitempty"`
	// ContributeSkipLabels is the hive-wide "not contributor work" label set.
	// Matching is case-insensitive and uses path.Match-style glob patterns (not
	// substring matching), so "discussion" matches that label and
	// "wayfinder:*" matches "wayfinder:grilling". The effective set defaults to
	// DefaultContributeSkipLabels and always includes "blocked" as the historical
	// floor, even if an operator-supplied list omits it.
	ContributeSkipLabels          []string `yaml:"contribute_skip_labels,omitempty"`
	ContributeDenyTitles          []string `yaml:"contribute_deny_titles"`
	ContributeDenyAuthors         []string `yaml:"contribute_deny_authors"`
	ContributeAllowModels         []string `yaml:"contribute_allow_models"`
	ContributeRejectUnknownModels bool     `yaml:"contribute_reject_unknown_models"`
	// ContributeMinReasoningEffort is the contributor reasoning-effort floor:
	// a relay whose reported reasoning_effort ranks below it on
	// ReasoningEffortLadder (minimal < low < medium < high < xhigh < max) is
	// rejected at connect time. Empty means no floor. The comparison is
	// per-backend (ReasoningEffortMeetsFloor), so a floor above a backend's
	// highest level is satisfied by that backend's highest level.
	ContributeMinReasoningEffort string `yaml:"contribute_min_reasoning_effort,omitempty"`
	// ContributeRejectUnknownEffort decides how a relay whose effort cannot be
	// ranked (empty, unrecognised, or invalid for its backend) is treated when
	// a floor is set: rejected when true, admitted when false — the effort
	// analogue of ContributeRejectUnknownModels.
	ContributeRejectUnknownEffort bool `yaml:"contribute_reject_unknown_effort,omitempty"`
	// ContributeRepoFilters are optional, full owner/name keyed admission
	// filters layered on top of the hive-wide title/author/label filters.
	ContributeRepoFilters map[string]ContributeRepoFilter `yaml:"contribute_repo_filters,omitempty" json:"contribute_repo_filters,omitempty"`
	// ContributeUmbrella decides which issues are umbrella, tracker or
	// owner-only work that a contributor relay is never handed, with a
	// per-repo override map (hivecommons/hive#19078). See ContributeUmbrella.
	ContributeUmbrella ContributeUmbrella `yaml:"contribute_umbrella,omitempty" json:"contribute_umbrella,omitempty"`
	// ContributeSkipAssignedToOthers, when true, makes the /contribute queue
	// skip any issue that is already assigned to someone OTHER than the
	// contributor requesting work. An issue assigned to the contributor
	// themselves (or unassigned) is still eligible. Default false preserves the
	// prior behavior of handing out issues regardless of assignment (#2357).
	ContributeSkipAssignedToOthers bool `yaml:"contribute_skip_assigned_to_others"`
	// ContributeCooldownEnabled toggles the POST-COMPLETION cooldown that keeps a
	// just-worked issue out of the /contribute queue for a while (see
	// contribute_ws.go markTaskCompleted / isTaskInCooldown). It is a POINTER so
	// that an absent value (older on-disk config that predates this toggle) means
	// "unset" and defaults to ENABLED — the prior, backward-compatible behavior.
	// A non-nil false explicitly DISABLES cooldown gating (no completed issue is
	// ever excluded from the queue for cooldown; failure quarantine is unaffected
	// and stays on). Use IsContributeCooldownEnabled() to resolve the effective
	// value rather than reading the pointer directly.
	ContributeCooldownEnabled *bool `yaml:"contribute_cooldown_enabled,omitempty"`
	// ContributeCooldownHours is the WITH-PR completion cooldown period in hours —
	// the operator-tunable replacement for the hardcoded default of
	// contributeCooldownDefaultHours (168h / one week). 0 or unset means "use the
	// default"; any positive value is clamped to
	// [contributeCooldownMinHours, contributeCooldownMaxHours] in Normalize.
	// Resolve with ContributeCooldownHoursOrDefault(), never by reading the raw
	// field (which may legitimately be 0 == default). The short NO-PR cooldown is
	// left as its own const and is not tuned here (the operator specifically asked
	// for the week-long period to be adjustable).
	ContributeCooldownHours int `yaml:"contribute_cooldown_hours,omitempty"`
	// ContributeCloseAlreadyDone is a deprecated compatibility key. Verified
	// already-done PR evidence now runs the normal issue close path; human-filed
	// bugs close by default unless they explicitly opted into reporter confirmation.
	ContributeCloseAlreadyDone *bool `yaml:"contribute_close_already_done,omitempty"`
	// ContributeAlreadyDoneLabel is applied to issues a contributor found already
	// resolved. It is also in the default contribute skip label set, so labelled
	// issues stay out of the offer queue until a maintainer removes it.
	ContributeAlreadyDoneLabel string `yaml:"contribute_already_done_label,omitempty"`
	// ContributeAlreadyDoneHoldDays is the longer offer suppression for
	// an "already done" verdict while the label/comment path is pending or if
	// cited evidence cannot be verified. It is
	// deliberately separate from ContributeCooldownHours so operators can shorten
	// ordinary task cooldowns without re-offering likely-settled issues daily.
	ContributeAlreadyDoneHoldDays int `yaml:"contribute_already_done_hold_days,omitempty"`
	// Deprecated: use contribute_already_done_hold_days. Kept so existing
	// experimental configs from the partial #8477 branch continue to load.
	ContributeAlreadyDoneUnverifiedHoldDays int `yaml:"contribute_already_done_unverified_hold_days,omitempty"`
	// ContributeQueueOrder is the OPERATOR PRIORITY OVERRIDE for the ready-work
	// queue: an ordered list of "owner/repo#number" keys the operator dragged to
	// the front on the Operations tab. When set, these issues are OFFERED FIRST —
	// both in the queue display (ReadyQueue) and in selectTask's candidate ordering
	// — in exactly this order; everything else follows in the established default
	// order. It only reorders OFFER PRIORITY: a key here that is filtered out by
	// admission / cooldown / disabled-repo / in-flight rules is still excluded, and
	// a stale key (no longer actionable) is simply skipped. Persisted through the
	// same Config.Hub.* mechanism as the other admission settings so it survives
	// restart, and edited only through the authenticated PUT /api/contribute/queue/order
	// endpoint (owner/read-write only).
	ContributeQueueOrder []string `yaml:"contribute_queue_order,omitempty"`
	// ContributeQueueHold is the OPERATOR HOLD set for the ready-work queue: an
	// unordered list of "owner/repo#number" keys the operator parked from the
	// Operations tab. A held issue is NEVER offered — it is excluded from BOTH the
	// queue display's offer-eligible set (ReadyQueue) and selectTask's candidate
	// selection — and it stays parked INDEFINITELY until the operator Resumes it.
	// This is DISTINCT from cooldown (time-based, self-clearing): a hold is a
	// manual, persistent operator decision. Held rows remain VISIBLE on the
	// Operations tab (rendered greyed with an "on hold" badge) so the operator can
	// always see and Resume them. Persisted through the same Config.Hub.* mechanism
	// as ContributeQueueOrder so it survives restart, and edited only through the
	// authenticated POST /api/contribute/queue/hold endpoint (owner/read-write only).
	ContributeQueueHold []string `yaml:"contribute_queue_hold,omitempty"`
	// ContributeQueueHoldReasons is an OPTIONAL parallel map (canonical
	// "owner/repo#number" key -> short operator note) annotating why an issue in
	// ContributeQueueHold was parked. It is a companion to — not a replacement for —
	// ContributeQueueHold: the []string set above remains the authoritative source of
	// truth for WHICH issues are held (every admission check reads it); this map only
	// carries the human-facing REASON, surfaced in the on-hold badge tooltip. A hold
	// with no reason simply has no entry here (the badge falls back to its generic
	// text), so holding without a note works exactly as before. Kept as a parallel
	// map, rather than folding the reason into ContributeQueueHold, so the many
	// read sites of the []string set stay untouched. Written only by the same
	// authenticated POST /api/contribute/queue/hold endpoint that maintains the set,
	// and pruned to the held keys on every write so it never leaks stale reasons.
	ContributeQueueHoldReasons map[string]string `yaml:"contribute_queue_hold_reasons,omitempty"`
	// ContributeRequireExplicitAccept gates HOW a contributor's scoped GitHub
	// credential is delivered relative to task acceptance (kubestellar/hive#2537).
	// The credential is ALWAYS delivered only AFTER an acceptance decision — it no
	// longer travels bundled in the task_assign message. This toggle only chooses
	// WHO makes that decision:
	//   - nil / false (DEFAULT): trusted-source AUTO-ACCEPT. A task that already
	//     passed admission (the title/author/label filters, disabled-repo/tier
	//     gates, cooldown, and the per-tier trust gate in selectTask) is
	//     auto-accepted the instant it is assigned, and the scoped credential is
	//     delivered immediately after — no human in the loop. This keeps an
	//     unattended fleet running exactly as before: the only observable change is
	//     that the credential arrives in a distinct message right after task_assign
	//     rather than inside it.
	//   - true: EXPLICIT (manual/human) acceptance. The hub withholds the credential
	//     until the client sends a task_accepted for the assigned task; a task that
	//     is never accepted (declined, timed out, or reconnected away) never
	//     receives a credential. This is the opt-in "mandatory acceptance" mode for
	//     operators who want a wait state.
	// A POINTER so an absent value (older on-disk config) resolves to the
	// backward-compatible auto-accept default via IsContributeRequireExplicitAccept().
	ContributeRequireExplicitAccept *bool `yaml:"contribute_require_explicit_accept,omitempty"`
	// ContributeDelegatableRoles is the hive-wide allow-list of spoke agent roles
	// a contributor relay may request via HIVE_AGENT_ROLE / auth_response.role.
	// Empty means the safe default set: scanner, quality, outreach. Privileged roles
	// (ci-maintainer, sec-check, architect) must be explicitly listed here AND
	// granted on the contributor profile; supervisor is never delegatable.
	ContributeDelegatableRoles []string               `yaml:"contribute_delegatable_roles,omitempty"`
	ContributeAnnouncement     ContributeAnnouncement `yaml:"contribute_announcement,omitempty" json:"contribute_announcement,omitempty"`
	DisabledRepos              []string               `yaml:"disabled_repos"`
	DisabledTiers              []string               `yaml:"disabled_tiers"`
	TierLimits                 map[string]TierRate    `yaml:"tier_limits"`
	SnapshotIntervalMin        int                    `yaml:"snapshot_interval_min"`
}

type HubNotificationsConfig struct {
	Discord HubDiscordNotificationsConfig `yaml:"discord,omitempty" json:"-"`
}

type HubDiscordNotificationsConfig struct {
	RequestsWebhookURL string `yaml:"requests_webhook_url,omitempty" json:"-"`
}

// Contribute completion-cooldown defaults and clamp bounds. These live in the
// config package because both the resolver methods below and the Normalize path
// reference them; the dashboard keeps its own equal DEFAULT const
// (completedTaskCooldownHours) as the runtime fallback for hubs built without a
// Config (e.g. direct-in-test construction).
const (
	// contributeCooldownDefaultHours is the with-PR completion cooldown used when
	// ContributeCooldownHours is unset/0 — one week, matching the historical
	// hardcoded default.
	contributeCooldownDefaultHours = 168
	// contributeCooldownMinHours / contributeCooldownMaxHours clamp an
	// operator-supplied period to a sane range (one hour .. one year) so a stray
	// value cannot park an issue effectively forever or disable the cooldown by
	// rounding to zero.
	contributeCooldownMinHours        = 1
	contributeCooldownMaxHours        = 8760
	contributeAlreadyDoneLabelDefault = DefaultContributeAlreadyDoneLabel
	contributeAlreadyDoneDefaultDays  = DefaultContributeAlreadyDoneHoldDays
	contributeAlreadyDoneMinDays      = 1
	contributeAlreadyDoneMaxDays      = 365
)

// IsContributeCooldownEnabled resolves the effective on/off state of the
// post-completion cooldown. A nil pointer (unset, older config) defaults to
// ENABLED for backward compatibility; an explicit false disables it.
func (h HubConfig) IsContributeCooldownEnabled() bool {
	return h.ContributeCooldownEnabled == nil || *h.ContributeCooldownEnabled
}

// IsContributeCloseAlreadyDone resolves the deprecated verified already-done
// auto-close toggle for older callers. New close decisions no longer read it.
func (h HubConfig) IsContributeCloseAlreadyDone() bool {
	return h.ContributeCloseAlreadyDone != nil && *h.ContributeCloseAlreadyDone
}

// ContributeAlreadyDoneLabelOrDefault resolves the label that marks issues a
// contributor found already resolved.
func (h HubConfig) ContributeAlreadyDoneLabelOrDefault() string {
	if label := strings.TrimSpace(h.ContributeAlreadyDoneLabel); label != "" {
		return label
	}
	return contributeAlreadyDoneLabelDefault
}

// IsContributeRequireExplicitAccept resolves the effective acceptance mode for
// contributor credential delivery (kubestellar/hive#2537). A nil pointer (unset,
// older config) resolves to FALSE — trusted-source auto-accept — so an existing
// deployment keeps handing credentials to admitted tasks without a wait state; an
// explicit true opts into mandatory (human/manual) acceptance where the credential
// is withheld until the client accepts the assigned task.
func (h HubConfig) IsContributeRequireExplicitAccept() bool {
	return h.ContributeRequireExplicitAccept != nil && *h.ContributeRequireExplicitAccept
}

const ContributeSkipLabelsEnvVar = "HIVE_CONTRIBUTE_SKIP_LABELS"

var defaultContributeSkipLabels = []string{
	"blocked",
	contributeAlreadyDoneLabelDefault,
	"tracking",
	"epic",
	"discussion",
	"question",
	DefaultNeedsDecisionLabel,
	LegacyNeedsDecisionLabel,
	"needs-triage",
}

// DefaultContributeSkipLabels returns the default hive-wide "not contributor
// work" label patterns. Callers receive a copy so tests and UI code cannot
// mutate the process-wide defaults.
func DefaultContributeSkipLabels() []string {
	out := make([]string, len(defaultContributeSkipLabels))
	copy(out, defaultContributeSkipLabels)
	return out
}

func parseContributeSkipLabels(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if label := strings.TrimSpace(part); label != "" {
			out = append(out, label)
		}
	}
	return out
}

func normalizeContributeSkipLabels(labels []string, needsDecisionLabel string) []string {
	if len(labels) == 0 {
		labels = DefaultContributeSkipLabels()
	}
	out := make([]string, 0, len(labels)+1)
	seen := map[string]struct{}{}
	add := func(label string) {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			return
		}
		if _, ok := seen[label]; ok {
			return
		}
		seen[label] = struct{}{}
		out = append(out, label)
	}
	for _, label := range labels {
		add(label)
	}
	add(blockedWorkflowSkipLabel)
	add(needsDecisionLabel)
	return out
}

const (
	blockedWorkflowSkipLabel  = "blocked"
	defaultNeedsDecisionLabel = DefaultNeedsDecisionLabel
)

// ContributeNeedsDecisionLabelOrDefault resolves the label relays should apply
// to issues that are waiting on a maintainer decision. An explicit empty string
// disables label application; unset config uses the default label.
func (h HubConfig) ContributeNeedsDecisionLabelOrDefault() string {
	if h.ContributeNeedsDecisionLabel == nil {
		return defaultNeedsDecisionLabel
	}
	return strings.TrimSpace(*h.ContributeNeedsDecisionLabel)
}

// RelayAuditShareLevels are the relay audit levels a contributor may share
// with a hive, lowest first (hivecommons/hive#13458). Each is a strict superset
// of the one before it; they mirror the relay's local capture levels minus
// "off", which shares nothing.
var RelayAuditShareLevels = []string{"lifecycle", "commands", "reasoning"}

// NormalizeRelayAuditShareLevel returns the canonical spelling of a relay audit
// share level, or "" when v is empty or not one of RelayAuditShareLevels.
func NormalizeRelayAuditShareLevel(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	for _, l := range RelayAuditShareLevels {
		if v == l {
			return l
		}
	}
	return ""
}

// ContributeAuditShareRequestOrNone resolves the share level this hive requests
// from contributors. An unset or unrecognised value requests nothing ("").
func (h HubConfig) ContributeAuditShareRequestOrNone() string {
	return NormalizeRelayAuditShareLevel(h.ContributeAuditShareRequest)
}

// ContributeSkipLabelPatterns resolves the effective hive-wide "not contributor
// work" label patterns. It applies the default plus the historical
// blocked-label and already-done-label floors defensively so tests and direct
// HubConfig literals behave like loaded config.
func (h HubConfig) ContributeSkipLabelPatterns() []string {
	labels := h.ContributeSkipLabels
	if len(labels) == 0 {
		labels = DefaultContributeSkipLabels()
	}
	labels = append(append([]string{}, labels...), h.ContributeAlreadyDoneLabelOrDefault())
	return normalizeContributeSkipLabels(labels, h.ContributeNeedsDecisionLabelOrDefault())
}

// MatchContributeSkipLabel returns the issue label that matches the configured
// contributor-skip set. Patterns are case-insensitive and use path.Match-style
// glob syntax; invalid patterns fall back to exact case-insensitive matching so
// a typo cannot broaden the skip set.
func (h HubConfig) MatchContributeSkipLabel(labels []string) (string, bool) {
	patterns := h.ContributeSkipLabelPatterns()
	for _, label := range labels {
		trimmed := strings.TrimSpace(label)
		if trimmed == "" {
			continue
		}
		candidate := strings.ToLower(trimmed)
		for _, pattern := range patterns {
			matched, err := path.Match(pattern, candidate)
			if err != nil {
				matched = candidate == strings.ToLower(strings.TrimSpace(pattern))
			}
			if matched {
				return trimmed, true
			}
		}
	}
	return "", false
}

var defaultContributeDelegatableRoles = []string{"scanner", "quality", "outreach"}

// ContributeDelegatableRoleSet resolves the hive-wide allow-list of spoke roles
// a clanker may claim. Empty config preserves the safe v1 default; supervisor is
// deliberately removed even if an operator lists it because it manages the fleet.
func (h HubConfig) ContributeDelegatableRoleSet() map[string]bool {
	out := make(map[string]bool, len(defaultContributeDelegatableRoles)+len(h.ContributeDelegatableRoles))
	for _, role := range defaultContributeDelegatableRoles {
		out[role] = true
	}
	roles := h.ContributeDelegatableRoles
	for _, role := range roles {
		role = strings.ToLower(strings.TrimSpace(role))
		if role == "" || role == "supervisor" {
			continue
		}
		out[role] = true
	}
	return out
}

// IsContributeRoleDelegatable reports whether role is enabled hive-wide for
// clanker delegation. It does not make any per-contributor or trust-tier decision.
func (h HubConfig) IsContributeRoleDelegatable(role string) bool {
	return h.ContributeDelegatableRoleSet()[strings.ToLower(strings.TrimSpace(role))]
}

// ContributeCooldownHoursOrDefault resolves the with-PR cooldown PERIOD in
// hours. A value <= 0 (unset) yields the default (contributeCooldownDefaultHours);
// a positive value is returned as-is (Normalize has already clamped any stored
// value to the valid range, and this method re-clamps defensively for callers
// that build a Hub without running Normalize, e.g. tests).
func (h HubConfig) ContributeCooldownHoursOrDefault() int {
	if h.ContributeCooldownHours <= 0 {
		return contributeCooldownDefaultHours
	}
	if h.ContributeCooldownHours < contributeCooldownMinHours {
		return contributeCooldownMinHours
	}
	if h.ContributeCooldownHours > contributeCooldownMaxHours {
		return contributeCooldownMaxHours
	}
	return h.ContributeCooldownHours
}

// ContributeAlreadyDoneHoldDaysOrDefault resolves the longer hold for
// already-done verdicts.
func (h HubConfig) ContributeAlreadyDoneHoldDaysOrDefault() int {
	days := h.ContributeAlreadyDoneHoldDays
	if days <= 0 {
		days = h.ContributeAlreadyDoneUnverifiedHoldDays
	}
	if days <= 0 {
		return contributeAlreadyDoneDefaultDays
	}
	if days < contributeAlreadyDoneMinDays {
		return contributeAlreadyDoneMinDays
	}
	if days > contributeAlreadyDoneMaxDays {
		return contributeAlreadyDoneMaxDays
	}
	return days
}

type TierRate struct {
	MaxPerHour    int `yaml:"max_per_hour" json:"max_per_hour"`
	MaxPerDay     int `yaml:"max_per_day" json:"max_per_day"`
	MaxConcurrent int `yaml:"max_concurrent" json:"max_concurrent"`
}

type DashboardConfig struct {
	Port               int    `yaml:"port"`
	AuthToken          string `yaml:"auth_token"`
	AgentPollIntervalS int    `yaml:"agent_poll_interval_s"`
	// ExperimentLab opts the in-dashboard Experiment Lab/Nous UI back in
	// while it is hidden by default for rework.
	ExperimentLab bool `yaml:"experiment_lab,omitempty" json:"experiment_lab,omitempty"`
	// StrategyLab is the pre-rename alias of ExperimentLab (RFC #11585 part
	// 2, #11695). It is read ONLY so an operator's explicit
	// dashboard.strategy_lab: true keeps working for one release; applyDefaults
	// folds it into ExperimentLab via migrateDeprecatedStrategyLab and clears
	// it so a re-save writes the documented key.
	//
	// Deprecated: set dashboard.experiment_lab instead.
	StrategyLab bool `yaml:"strategy_lab,omitempty" json:"strategy_lab,omitempty"`
	// SubscriptionGaugeHeader also shows the owner the plan usage gauge (a
	// row per provider) as a chip in the dashboard header; the gauge is on the
	// Overview by default and needs no config. It is display-only: it reads
	// the usage readings hive already makes (provider rotation or the default
	// publish-only manager) and never starts, stops or changes any
	// measurement, rotation or agent.
	SubscriptionGaugeHeader bool `yaml:"subscription_gauge_header,omitempty" json:"subscription_gauge_header,omitempty"`
	// Matrix is the default-off Code activity source configuration.
	// The dashboard.matrix name is deprecated but retained for compatibility.
	Matrix MatrixConfig `yaml:"matrix,omitempty" json:"matrix,omitempty"`
	// SnapshotFrameAncestors is the explicit set of HTTPS origins allowed to
	// embed the public, read-only /snapshot document. Empty keeps the historical
	// fail-closed framing policy (X-Frame-Options: DENY plus CSP
	// frame-ancestors 'none'). Wildcards and paths are deliberately rejected so
	// the configured value is a small, auditable origin allowlist.
	SnapshotFrameAncestors []string `yaml:"snapshot_frame_ancestors,omitempty" json:"snapshot_frame_ancestors,omitempty"`
	// AuthorizedUsers is the allowlist of GitHub usernames permitted to log in
	// to a direct-route (non-hub-proxied) spoke via the device flow. The first
	// entry is treated as the owner (read-write); the rest are granted viewers
	// (read-only) unless an explicit "username:role" suffix is given. On the
	// hub-proxied path, nginx injects X-Hive-User/X-Hive-Role and this list is
	// consulted only by the read-only Access tab, NOT for gating logins.
	// Populated on both hub-proxied hosted hives (for the Access view + hub
	// Manage Access) and standalone direct-route spokes (for device-flow authz).
	AuthorizedUsers []string `yaml:"authorized_users"`
	// AuthorizedUserNames is an OPTIONAL, purely cosmetic map from an
	// AuthorizedUsers entry's raw identity key (the same string before any
	// ":role" suffix, e.g. "ibmid:5500087VJB" or a plain GitHub login) to a
	// human-readable display name. It rides alongside AuthorizedUsers — never
	// inside it — so the identity key used for allowlist matching and grants
	// (AuthorizedRole, IsDirectRouteAuthzEnabled) is completely unaffected by
	// this field's presence, absence, or content. Delivered by the hub in the
	// same heartbeat beat as AuthorizedUsers (mirrors it 1:1) so the read-only
	// Access tab can render "Jane Doe" instead of a raw IBMid/Google/Microsoft
	// subject. A key with no entry here (or an empty value) simply has no known
	// human name yet — the UI falls back to the raw key. omitempty/nil-safe:
	// existing configs and hubs that never send this round-trip unchanged.
	AuthorizedUserNames map[string]string `yaml:"authorized_user_names,omitempty"`
	// HubProxied is true when this hive sits behind the hub's nginx auth-proxy,
	// which authenticates every request and injects trusted X-Hive-User/X-Hive-Role
	// headers (hub-reachable-cluster hosted hives). When true the hive TRUSTS those headers and
	// keeps the shared-token path enabled even if AuthorizedUsers is non-empty —
	// nginx is the gate, and the allowlist is informational (Access tab) only.
	//
	// When false (the default) a non-empty AuthorizedUsers list means this is a
	// STANDALONE direct-route spoke with no nginx in front (the heartbeat-only cluster), so it must
	// strip client-supplied identity headers and enforce per-user device-flow
	// authz itself. Decoupling these two meanings fixes hub-proxied hives being
	// wrongly forced into direct-route mode (which broke their dashboard link and
	// snapshot preview) the moment they were granted an authorized_users list.
	HubProxied bool `yaml:"hub_proxied"`
	// GitHubSignIn turns the GitHub device-flow sign-in on or off (#19618).
	// Nil (the default) keeps it on. False removes the "Sign in with GitHub"
	// button from the login page, shows a "Sign in through the hub" link in
	// its place, and makes /api/gh-user-auth/start and /poll refuse, so
	// `hivectl login` against this hive stops working too. Resolve with
	// GitHubSignInEnabled, never the raw field.
	GitHubSignIn *bool `yaml:"github_sign_in,omitempty" json:"github_sign_in,omitempty"`
	// HubSignInURL is the browser-facing hub origin used for the "Sign in
	// through the hub" link when GitHubSignIn is false. Empty falls back to
	// hub.url; set it when hub.url is an in-cluster address a browser cannot
	// reach. Only http and https URLs are used. Resolve with
	// Config.HubSignInLink.
	HubSignInURL string `yaml:"hub_sign_in_url,omitempty" json:"hub_sign_in_url,omitempty"`
	// PublicURL is the externally reachable origin of THIS dashboard
	// (scheme + host[:port], no path), used to build OAuth redirect URIs —
	// the Linear agent install and the OpenRouter funding flow — when it
	// differs from the host the request arrived on. Precedence when a
	// callback URL is built: dashboard.public_url, then hub.dashboard_url
	// (kept for hub-hosted spokes, whose hub already knows their public
	// name), then the X-Forwarded-Proto/X-Forwarded-Host/Host of the request.
	// Set it on a hub-less hive whose dashboard is private but whose OAuth
	// callback path is published on a different public hostname, or behind
	// an ingress that rewrites the Host header on the way in (Traefik with a
	// fixed upstream Host, a Cloudflare Tunnel "HTTP Host Header"): with
	// nothing configured, the install leg and the callback leg can derive
	// different origins and the provider rejects the code exchange with
	// "redirect_uri is invalid". Validated at load time by
	// ValidateDashboardPublicURL.
	PublicURL string `yaml:"public_url,omitempty" json:"public_url,omitempty"`
	// KioskCTAURL and KioskCTAText are the destination and copy of the
	// call-to-action badge every `?kiosk=1` view shows bottom-right (#16236,
	// pkg/webassets/kioskcta). Empty takes the hosted-hive request page and
	// its default line. Read once at dashboard start-up, like branding.
	KioskCTAURL  string `yaml:"kiosk_cta_url,omitempty" json:"kiosk_cta_url,omitempty"`
	KioskCTAText string `yaml:"kiosk_cta_text,omitempty" json:"kiosk_cta_text,omitempty"`
	// Theme names the built-in dashboard theme id ("hive" by default) or
	// "custom" when theme_overrides supplies the complete operator palette.
	Theme string `yaml:"theme,omitempty" json:"theme,omitempty"`
	// ThemeOverrides are layered on the selected built-in theme and are mutable
	// through the owner-only dashboard appearance API.
	ThemeOverrides dashboardtheme.Overrides `yaml:"theme_overrides,omitempty" json:"theme_overrides,omitempty"`
	// IssueBands configures the Repositories card's display-only issue taxonomy.
	// It is intentionally separate from governor/project eligibility labels:
	// queue policy decides what agents may work; these labels only decide which
	// visual band and badges an operator sees on the dashboard.
	IssueBands DashboardIssueBandsConfig `yaml:"issue_bands,omitempty" json:"issue_bands,omitempty"`
	// StageTracker tunes the Hive activity monitor's server-side payload cache
	// (hivecommons/hive#12682).
	StageTracker DashboardStageTrackerConfig `yaml:"stage_tracker,omitempty" json:"stage_tracker,omitempty"`
	// Sessions configures the interactive Sessions terminals (default off).
	Sessions DashboardSessionsConfig `yaml:"sessions,omitempty" json:"sessions,omitempty"`
	// EffectiveModels is the minimum sample before a model is ranked (#21606).
	EffectiveModels DashboardEffectiveModelsConfig `yaml:"effective_models,omitempty" json:"effective_models,omitempty"`
	// AttributeLabelActions posts one comment, kept up to date under a
	// hidden marker, on an issue or PR whose labels the dashboard changed
	// for a person (hold added/released, triage accepted, needs-human or
	// sentinel label lifted by an approval), naming the signed-in user.
	// GitHub records the Hive App as the actor of those label writes, so
	// without it the history reads as automation overriding a person
	// (hivecommons/hive#19852). Default true.
	AttributeLabelActions *bool `yaml:"attribute_label_actions,omitempty" json:"attribute_label_actions,omitempty"`
}

// DashboardStageTrackerConfig is dashboard.stage_tracker.
type DashboardStageTrackerConfig struct {
	// CacheTTLS is how long, in seconds, GET /api/stage-tracker serves the
	// payload it last built from the status snapshot before rebuilding. The
	// endpoint never calls GitHub either way; the TTL only bounds how often
	// the in-memory snapshot is re-read. 0 means governor.eval_interval_s.
	CacheTTLS int `yaml:"cache_ttl_s,omitempty" json:"cache_ttl_s,omitempty"`
	// WebhookRefresh lets a verified GitHub webhook delivery re-read just the
	// PR or issue it named (one GET) and patch that row of the activity
	// monitor at once, instead of waiting for the next eval cycle to
	// re-enumerate the repository. Default true.
	WebhookRefresh *bool `yaml:"webhook_refresh,omitempty" json:"webhook_refresh,omitempty"`
	// WebhookRefreshDebounceMS is how long, in milliseconds, deliveries for
	// the same item are coalesced before that one read is made, so a check
	// fan-out costs one GET. 0 means the default (2000).
	WebhookRefreshDebounceMS int `yaml:"webhook_refresh_debounce_ms,omitempty" json:"webhook_refresh_debounce_ms,omitempty"`
	// WebhookRefreshReplayWindowS is how long, in seconds, a webhook re-read
	// is remembered and re-applied to every status snapshot the governor
	// publishes afterwards, so a cycle that enumerated the repository before
	// the item closed cannot bring the row back when it publishes minutes
	// later. Must cover the longest eval cycle. 0 means the default (1800).
	WebhookRefreshReplayWindowS int `yaml:"webhook_refresh_replay_window_s,omitempty" json:"webhook_refresh_replay_window_s,omitempty"`
	// ClosedSweepIntervalS is how often, in seconds, the tracker asks GitHub
	// for the repository's items closed since its last look (one list call
	// per repo) and drops any it still shows as open: the backstop for a
	// webhook delivery that never arrived or whose confirming read was
	// refused. Each status publish starts a sweep when one is due. 0
	// means the default (300); a negative value disables it.
	ClosedSweepIntervalS int `yaml:"closed_sweep_interval_s,omitempty" json:"closed_sweep_interval_s,omitempty"`
	// WaitingPushStaleH is how many hours a PR row in the CI / Review
	// column may wait for its author to push before the waiting-on pill's
	// age takes the muted-stale tone (hivecommons/hive#15784). 0 means the
	// default (4); a negative value never marks the wait stale.
	WaitingPushStaleH int `yaml:"waiting_push_stale_h,omitempty" json:"waiting_push_stale_h,omitempty"`
	// CIActivityStaleM is how many minutes a head's CI snapshot may claim a
	// check still running or queued before the tracker re-lists the head's
	// check runs on its next build, whatever the batch cache or ETag says
	// (hivecommons/hive#17508). 0 means the default (10); a negative value
	// disables the re-list.
	CIActivityStaleM int `yaml:"ci_activity_stale_m,omitempty" json:"ci_activity_stale_m,omitempty"`
	// ToastInfoS is how many seconds the activity monitor's informational
	// toasts (action results, waiting-on-human nudges, the merge banner)
	// stay up before dismissing themselves (hivecommons/hive#15813).
	// 0 means the default (15); values are clamped to 3..120.
	ToastInfoS int `yaml:"toast_info_s,omitempty" json:"toast_info_s,omitempty"`
	// ToastErrorS is the same for error toasts. 0 means the default (30);
	// values are clamped to 3..120.
	ToastErrorS int `yaml:"toast_error_s,omitempty" json:"toast_error_s,omitempty"`
	// MergedHoldS is how many seconds the activity monitor keeps a row at
	// "Merging · merge landed" after the payload dropped it, bridging the
	// gap until the SPA has the merged fact (hivecommons/hive#15808). The
	// celebration launches as soon as that fact arrives, so this is a
	// ceiling, not a delay. 0 means the default (8); values under 3 read
	// as 3.
	MergedHoldS int `yaml:"merged_hold_s,omitempty" json:"merged_hold_s,omitempty"`
}

// Defaults and bounds for dashboard.stage_tracker.toast_info_s and
// toast_error_s. The bounds are shared with the settings modal's number
// fields and the PUT validation so every path agrees on what is legal.
const (
	DefaultStageTrackerToastInfoS  = 15
	DefaultStageTrackerToastErrorS = 30
	MinStageTrackerToastS          = 3
	MaxStageTrackerToastS          = 120
)

// stageTrackerToastSeconds applies the shared default/clamp rule for a
// toast duration knob.
func stageTrackerToastSeconds(configured, def int) int {
	if configured == 0 {
		return def
	}
	return min(max(configured, MinStageTrackerToastS), MaxStageTrackerToastS)
}

// StageTrackerToastInfo is the effective dashboard.stage_tracker.toast_info_s
// as a duration.
func (c *Config) StageTrackerToastInfo() time.Duration {
	if c == nil {
		return DefaultStageTrackerToastInfoS * time.Second
	}
	return time.Duration(stageTrackerToastSeconds(c.Dashboard.StageTracker.ToastInfoS, DefaultStageTrackerToastInfoS)) * time.Second
}

// StageTrackerToastError is the effective
// dashboard.stage_tracker.toast_error_s as a duration.
func (c *Config) StageTrackerToastError() time.Duration {
	if c == nil {
		return DefaultStageTrackerToastErrorS * time.Second
	}
	return time.Duration(stageTrackerToastSeconds(c.Dashboard.StageTracker.ToastErrorS, DefaultStageTrackerToastErrorS)) * time.Second
}

// defaultStageTrackerMergedHold is the default
// dashboard.stage_tracker.merged_hold_s; minStageTrackerMergedHold its floor.
const (
	defaultStageTrackerMergedHold = 8 * time.Second
	minStageTrackerMergedHold     = 3 * time.Second
)

// StageTrackerMergedHold is the effective dashboard.stage_tracker.merged_hold_s
// as a duration: the default when unset, never under the floor.
func (c *Config) StageTrackerMergedHold() time.Duration {
	if c == nil || c.Dashboard.StageTracker.MergedHoldS == 0 {
		return defaultStageTrackerMergedHold
	}
	d := time.Duration(c.Dashboard.StageTracker.MergedHoldS) * time.Second
	if d < minStageTrackerMergedHold {
		return minStageTrackerMergedHold
	}
	return d
}

// defaultStageTrackerWaitingPushStale is the default
// dashboard.stage_tracker.waiting_push_stale_h.
const defaultStageTrackerWaitingPushStale = 4 * time.Hour

// StageTrackerWaitingPushStale is the effective
// dashboard.stage_tracker.waiting_push_stale_h as a duration; 0 means a
// wait is never marked stale.
func (c *Config) StageTrackerWaitingPushStale() time.Duration {
	if c == nil || c.Dashboard.StageTracker.WaitingPushStaleH == 0 {
		return defaultStageTrackerWaitingPushStale
	}
	if c.Dashboard.StageTracker.WaitingPushStaleH < 0 {
		return 0
	}
	return time.Duration(c.Dashboard.StageTracker.WaitingPushStaleH) * time.Hour
}

// defaultStageTrackerClosedSweepInterval is the default
// dashboard.stage_tracker.closed_sweep_interval_s.
const defaultStageTrackerClosedSweepInterval = 5 * time.Minute

// StageTrackerClosedSweepInterval is the effective
// dashboard.stage_tracker.closed_sweep_interval_s as a duration; 0 means
// the sweep is disabled.
func (c *Config) StageTrackerClosedSweepInterval() time.Duration {
	if c == nil || c.Dashboard.StageTracker.ClosedSweepIntervalS == 0 {
		return defaultStageTrackerClosedSweepInterval
	}
	if c.Dashboard.StageTracker.ClosedSweepIntervalS < 0 {
		return 0
	}
	return time.Duration(c.Dashboard.StageTracker.ClosedSweepIntervalS) * time.Second
}

// defaultStageTrackerWebhookRefreshDebounce is the default
// dashboard.stage_tracker.webhook_refresh_debounce_ms.
const defaultStageTrackerWebhookRefreshDebounce = 2000 * time.Millisecond

// defaultStageTrackerWebhookRefreshReplayWindow is the default
// dashboard.stage_tracker.webhook_refresh_replay_window_s: the governor's
// capped eval interval, so a snapshot enumerated at the start of the longest
// cycle still has its webhook patches re-applied when it publishes.
const defaultStageTrackerWebhookRefreshReplayWindow = 30 * time.Minute

// StageTrackerWebhookRefreshReplayWindow is the effective
// dashboard.stage_tracker.webhook_refresh_replay_window_s as a duration.
func (c *Config) StageTrackerWebhookRefreshReplayWindow() time.Duration {
	if c != nil && c.Dashboard.StageTracker.WebhookRefreshReplayWindowS > 0 {
		return time.Duration(c.Dashboard.StageTracker.WebhookRefreshReplayWindowS) * time.Second
	}
	return defaultStageTrackerWebhookRefreshReplayWindow
}

// StageTrackerWebhookRefresh is the effective
// dashboard.stage_tracker.webhook_refresh (default true).
func (c *Config) StageTrackerWebhookRefresh() bool {
	if c == nil || c.Dashboard.StageTracker.WebhookRefresh == nil {
		return true
	}
	return *c.Dashboard.StageTracker.WebhookRefresh
}

// StageTrackerWebhookRefreshDebounce is the effective
// dashboard.stage_tracker.webhook_refresh_debounce_ms as a duration.
func (c *Config) StageTrackerWebhookRefreshDebounce() time.Duration {
	if c != nil && c.Dashboard.StageTracker.WebhookRefreshDebounceMS > 0 {
		return time.Duration(c.Dashboard.StageTracker.WebhookRefreshDebounceMS) * time.Millisecond
	}
	return defaultStageTrackerWebhookRefreshDebounce
}

// defaultStageTrackerCIActivityStale is dashboard.stage_tracker.ci_activity_stale_m's default.
const defaultStageTrackerCIActivityStale = 10 * time.Minute

// StageTrackerCIActivityStale is the effective
// dashboard.stage_tracker.ci_activity_stale_m as a duration: how old a CI
// snapshot that still claims a check running or queued may be before the
// tracker re-lists the head's check runs. 0 disables the re-list.
func (c *Config) StageTrackerCIActivityStale() time.Duration {
	if c == nil || c.Dashboard.StageTracker.CIActivityStaleM == 0 {
		return defaultStageTrackerCIActivityStale
	}
	if c.Dashboard.StageTracker.CIActivityStaleM < 0 {
		return 0
	}
	return time.Duration(c.Dashboard.StageTracker.CIActivityStaleM) * time.Minute
}

// StageTrackerCacheTTL is the effective dashboard.stage_tracker.cache_ttl_s:
// the configured value, else the governor eval interval, else its default.
func (c *Config) StageTrackerCacheTTL() time.Duration {
	if c != nil && c.Dashboard.StageTracker.CacheTTLS > 0 {
		return time.Duration(c.Dashboard.StageTracker.CacheTTLS) * time.Second
	}
	if c != nil && c.Governor.EvalIntervalS > 0 {
		return time.Duration(c.Governor.EvalIntervalS) * time.Second
	}
	return time.Duration(defaultEvalIntervalS) * time.Second
}

// WebhookWakeDebounce and WebhookWakeMinGap are the effective
// governor.webhook_wake_debounce_s / governor.webhook_wake_min_gap_s, with
// the Load defaults substituted for a zero (or nil-config) value.
func (c *Config) WebhookWakeDebounce() time.Duration {
	if c != nil && c.Governor.WebhookWakeDebounceS > 0 {
		return time.Duration(c.Governor.WebhookWakeDebounceS) * time.Second
	}
	return DefaultWebhookWakeDebounceS * time.Second
}

func (c *Config) WebhookWakeMinGap() time.Duration {
	if c != nil && c.Governor.WebhookWakeMinGapS > 0 {
		return time.Duration(c.Governor.WebhookWakeMinGapS) * time.Second
	}
	return DefaultWebhookWakeMinGapS * time.Second
}

// CIFailureWebhookKick is the effective governor.ci_failure_webhook_kick
// (default true).
func (c *Config) CIFailureWebhookKick() bool {
	if c == nil || c.Governor.CIFailureWebhookKick == nil {
		return true
	}
	return *c.Governor.CIFailureWebhookKick
}

// CIFailureKickCooldown is the effective governor.ci_failure_kick_cooldown_s
// as a duration (default 10 minutes).
func (c *Config) CIFailureKickCooldown() time.Duration {
	if c != nil && c.Governor.CIFailureKickCooldownS > 0 {
		return time.Duration(c.Governor.CIFailureKickCooldownS) * time.Second
	}
	return DefaultCIFailureKickCooldownS * time.Second
}

// SetMergeTrainStallWarnS records an explicit value, including zero to disable warnings.
func (c *Config) SetMergeTrainStallWarnS(seconds int) {
	c.Governor.MergeTrainStallWarnS = seconds
	c.Governor.mergeTrainStallWarnSet = true
}

// MergeTrainStallWarn is the effective governor.merge_train_stall_warn_s as
// a duration (default one hour; explicit zero disables warnings).
func (c *Config) MergeTrainStallWarn() time.Duration {
	if c != nil && (c.Governor.mergeTrainStallWarnSet || c.Governor.MergeTrainStallWarnS > 0) {
		return time.Duration(c.Governor.MergeTrainStallWarnS) * time.Second
	}
	return DefaultMergeTrainStallWarnS * time.Second
}

// DefaultMergeGateSelfSatisfySoak is how long a PR and its head must exist
// before the Prow merge-gate self-satisfaction pass may label it.
const DefaultMergeGateSelfSatisfySoak = 15 * time.Minute

// DefaultMergeGateSelfSatisfyMaxPerPass caps the PRs one pass labels.
const DefaultMergeGateSelfSatisfyMaxPerPass = 3

// MergeGateSelfSatisfy returns the effective Prow merge-gate
// self-satisfaction policy: whether the pass runs, its soak and its per-pass
// cap. The pass defaults ON; an explicit
// governor.merge_gate_self_satisfy_enabled: false or a soak of 0 disables it.
func (c *Config) MergeGateSelfSatisfy() (enabled bool, soak time.Duration, maxPerPass int) {
	soak = DefaultMergeGateSelfSatisfySoak
	maxPerPass = DefaultMergeGateSelfSatisfyMaxPerPass
	if c == nil {
		return false, soak, maxPerPass
	}
	enabled = true
	if c.Governor.MergeGateSelfSatisfyEnabled != nil {
		enabled = *c.Governor.MergeGateSelfSatisfyEnabled
	}
	if c.Governor.MergeGateSelfSatisfySoak != nil {
		soak = *c.Governor.MergeGateSelfSatisfySoak
	}
	if c.Governor.MergeGateSelfSatisfyMaxPerPass > 0 {
		maxPerPass = c.Governor.MergeGateSelfSatisfyMaxPerPass
	}
	if soak <= 0 {
		enabled = false
	}
	return enabled, soak, maxPerPass
}

type DashboardIssueBandsConfig struct {
	WaitingLabels []string `yaml:"waiting_labels,omitempty" json:"waiting_labels,omitempty"`
	DoneLabels    []string `yaml:"done_labels,omitempty" json:"done_labels,omitempty"`
	StaleDays     int      `yaml:"stale_days,omitempty" json:"stale_days,omitempty"`
}

// ValidateDashboardPublicURL validates and normalizes dashboard.public_url:
// an absolute http(s) URL naming an origin only — no path, query, fragment or
// credentials — returned with any trailing slash removed. Empty is valid and
// means "unset".
func ValidateDashboardPublicURL(raw string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	u, err := url.Parse(v)
	if err != nil {
		return "", fmt.Errorf("dashboard.public_url %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("dashboard.public_url %q: must be an absolute http:// or https:// URL", raw)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("dashboard.public_url %q: missing host", raw)
	}
	if u.User != nil {
		return "", fmt.Errorf("dashboard.public_url %q: credentials are not allowed", raw)
	}
	if strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return "", fmt.Errorf("dashboard.public_url %q: must be an origin only (scheme://host[:port]) with no path, query or fragment", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// ValidateSnapshotURL validates and normalizes hub.snapshot_url:
// an absolute http(s) URL with an optional path, returning the URL with any
// trailing slash trimmed when the path is otherwise root/empty. Query,
// fragment and credentials are not allowed. Empty is valid and means "unset".
func ValidateSnapshotURL(raw string) (string, error) {
	return validateSnapshotURL(raw, false)
}

// legacySnapshotURLWarned records raw legacy URLs already warned about, so
// repeated Validate calls (dashboard saves, reloads) do not re-log the warning.
var (
	legacySnapshotURLWarnedMu sync.Mutex
	legacySnapshotURLWarned   = map[string]struct{}{}
)

// Loading tolerates legacy query/fragment values accepted by hub registration,
// while dashboard writes continue to enforce the stricter URL shape.
func validateSnapshotURL(raw string, allowLegacyQueryFragment bool) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	// Errors echo a redacted form only: query strings and userinfo may carry secrets.
	shown := redactSnapshotURL(v)
	u, err := url.Parse(v)
	if err != nil {
		// *url.Error.Error() embeds the raw URL, so unwrap to the bare cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("hub.snapshot_url %q: %w", shown, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("hub.snapshot_url %q: must be an absolute http:// or https:// URL", shown)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("hub.snapshot_url %q: missing host", shown)
	}
	if u.User != nil {
		return "", fmt.Errorf("hub.snapshot_url %q: credentials are not allowed", shown)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		if !allowLegacyQueryFragment {
			return "", fmt.Errorf("hub.snapshot_url %q: query and fragment are not allowed", shown)
		}
		// Do not log the URL: legacy query strings may contain credentials.
		legacySnapshotURLWarnedMu.Lock()
		_, seen := legacySnapshotURLWarned[v]
		legacySnapshotURLWarned[v] = struct{}{}
		legacySnapshotURLWarnedMu.Unlock()
		if !seen {
			log.Printf("[config] warning: hub.snapshot_url contains a legacy query or fragment; remove it before updating this field through the dashboard")
		}
		// Preserve path and suffix semantics rather than normalizing a legacy URL.
		return u.String(), nil
	}
	if u.Path == "" || u.Path == "/" {
		return u.Scheme + "://" + u.Host, nil
	}
	// Rebuild from parsed parts so a bare trailing "#" (which url.Parse
	// reports as an empty fragment) and an uppercase scheme do not survive.
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/"), nil
}

// redactSnapshotURL returns raw with any query/fragment suffix and any
// userinfo masked, so validation errors can name the value without echoing
// secrets. It works on the raw text so it is safe to use even when parsing
// failed.
func redactSnapshotURL(raw string) string {
	v := raw
	if i := strings.IndexAny(v, "?#"); i >= 0 {
		v = v[:i+1] + "[redacted]"
	}
	start := 0
	if s := strings.Index(v, "://"); s >= 0 {
		start = s + len("://")
	}
	authEnd := len(v)
	if slash := strings.Index(v[start:], "/"); slash >= 0 {
		authEnd = start + slash
	}
	if at := strings.LastIndex(v[start:authEnd], "@"); at >= 0 {
		v = v[:start] + "[redacted]@" + v[start+at+1:]
	}
	return v
}

var snapshotFrameAncestorHostPattern = regexp.MustCompile(`(?i)^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*\.?$`)

// ValidateSnapshotFrameAncestors validates and normalizes the /snapshot framing
// allowlist. Only exact HTTPS origins are accepted: scheme + host with optional
// port, and no path, query, fragment, credentials, or wildcard hostnames.
func ValidateSnapshotFrameAncestors(origins []string) ([]string, error) {
	normalized := make([]string, 0, len(origins))
	seen := map[string]struct{}{}
	for _, raw := range origins {
		origin := strings.TrimSpace(raw)
		if origin == "" {
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, fmt.Errorf("snapshot_frame_ancestors entry %q must be an https origin", raw)
		}
		if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.Hostname(), "*") {
			return nil, fmt.Errorf("snapshot_frame_ancestors entry %q must be an exact https origin with no path, credentials, query, fragment, or wildcard", raw)
		}
		if !validSnapshotFrameAncestorHost(u.Hostname()) {
			return nil, fmt.Errorf("snapshot_frame_ancestors entry %q has an invalid host", raw)
		}
		if port := u.Port(); port != "" {
			n, err := strconv.Atoi(port)
			if err != nil || n < 1 || n > 65535 {
				return nil, fmt.Errorf("snapshot_frame_ancestors entry %q has an invalid port", raw)
			}
		}
		origin = "https://" + u.Host
		if _, ok := seen[origin]; ok {
			continue
		}
		seen[origin] = struct{}{}
		normalized = append(normalized, origin)
	}
	return normalized, nil
}

func validSnapshotFrameAncestorHost(host string) bool {
	if host == "" {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return true
	}
	return snapshotFrameAncestorHostPattern.MatchString(host)
}

// SnapshotFrameAncestorsCSP returns the CSP source list for /snapshot framing.
func (d DashboardConfig) SnapshotFrameAncestorsCSP() string {
	if len(d.SnapshotFrameAncestors) == 0 {
		return "'none'"
	}
	return strings.Join(d.SnapshotFrameAncestors, " ")
}

// Role strings used for direct-route spoke authorization. These mirror the
// roles the hub injects via X-Hive-Role on the proxied path so the read-only
// gating in the dashboard behaves identically on both paths.
const (
	RoleOwner = "owner"
	RoleRead  = "read"
	// RoleReadWrite is granted by the hub's Manage Access screen (see the role
	// validation in hub.handleAccessAdd, which accepts read / read-write /
	// owner). It was missing here, so splitAuthorizedEntry treated
	// "user:read-write" as an unknown suffix and folded the whole string into
	// the username — the allowlist then contained a user literally named
	// "cbrooker27:read-write", no lookup could ever match, and every login was
	// rejected as unauthorized despite the grant being present and correct.
	RoleReadWrite = "read-write"
	// RoleMerger can do everything read-write can, plus approve/queue other
	// people's PRs for Hive's auto-merge-on-green sweep. Both the dashboard
	// queue endpoint and the sweep enforce the "never your own PR" rule
	// server-side.
	RoleMerger = "merger"
)

// DefaultAutoMergeLabel is the label applied when a hive does not configure
// `governor.labels.automerge`. `lgtm` is the long-standing Prow/Kubernetes
// convention for "a second person signed off on this", which is exactly the
// decision the merger tier records, so a managed repository usually already
// has it and already understands it.
const DefaultAutoMergeLabel = "lgtm"

var roleRanks = map[string]int{
	RoleRead:      1,
	RoleReadWrite: 2,
	RoleMerger:    3,
	RoleOwner:     4,
}

// ValidRole reports whether role is one of the hive access tiers.
func ValidRole(role string) bool {
	_, ok := roleRanks[strings.ToLower(strings.TrimSpace(role))]
	return ok
}

// RoleAtLeast reports whether role includes all capabilities of tier.
func RoleAtLeast(role, tier string) bool {
	roleRank, okRole := roleRanks[strings.ToLower(strings.TrimSpace(role))]
	tierRank, okTier := roleRanks[strings.ToLower(strings.TrimSpace(tier))]
	return okRole && okTier && roleRank >= tierRank
}

// AuthorizedRole resolves a username against the spoke's authorized-users
// allowlist and returns the user's role and whether they are authorized.
//
// Each entry is either "username" or "username:role" (role = "owner" or "read").
// An entry without an explicit role defaults to "owner" for the first entry
// (the hive owner) and "read" for the rest (granted viewers). Matching is
// case-insensitive because GitHub usernames are case-insensitive, and tolerant
// of the hub's canonical identity form: a bare login and its "github:<login>"
// wire form denote the SAME user (the hub's legacy shim), so an allowlist entry
// in either form matches a session username in either form. Without this, a
// hub-delivered "github:alice:owner" entry silently failed to authorize the
// device-flow login "alice" — one more variant of the recurring
// "granted owner still gets 'owner access required'" class.
func (d DashboardConfig) AuthorizedRole(username string) (string, bool) {
	if username == "" {
		return "", false
	}
	want := identityMatchKey(username)
	for i, entry := range d.AuthorizedUsers {
		name, role := splitAuthorizedEntry(entry)
		if name == "" {
			continue
		}
		if identityMatchKey(name) != want {
			continue
		}
		if role == "" {
			if i == 0 {
				role = RoleOwner
			} else {
				role = RoleRead
			}
		}
		return role, true
	}
	return "", false
}

// identityMatchKey normalizes an identity string for allowlist comparison:
// lower-cased (GitHub logins are case-insensitive, and the pre-existing
// allowlist match always folded case), with the legacy-GitHub provider prefix
// stripped so "github:alice" and "alice" compare equal. Other providers'
// prefixes ("ibmid:", "google:", ...) are kept — those subjects are only ever
// delivered and presented in their full canonical form.
func identityMatchKey(id string) string {
	key := strings.ToLower(strings.TrimSpace(id))
	return strings.TrimPrefix(key, "github:")
}

// IsDirectRouteAuthzEnabled reports whether this hive must enforce per-user
// authorization on device-flow logins ITSELF because there is no hub nginx in
// front of it. True only for a STANDALONE spoke: it has an authorized-users
// allowlist AND is not hub-proxied.
//
// A hub-proxied hive (HubProxied=true) can also carry an allowlist — for the
// read-only Access tab and the hub's Manage Access screen — but nginx is the
// gate there, so it must NOT flip into direct-route mode (which would strip the
// trusted X-Hive-User/X-Hive-Role headers nginx injects and disable the shared
// token, breaking the dashboard link and the snapshot preview).
func (d DashboardConfig) IsDirectRouteAuthzEnabled() bool {
	return !d.HubProxied && len(d.AuthorizedUsers) > 0
}

// GitHubSignInEnabled reports whether the GitHub device-flow sign-in is
// offered and served. An unset dashboard.github_sign_in means yes.
func (d DashboardConfig) GitHubSignInEnabled() bool {
	return d.GitHubSignIn == nil || *d.GitHubSignIn
}

// LabelActionAttributionEnabled reports whether a dashboard label action
// leaves its attribution comment. An unset
// dashboard.attribute_label_actions means yes.
func (d DashboardConfig) LabelActionAttributionEnabled() bool {
	return d.AttributeLabelActions == nil || *d.AttributeLabelActions
}

// HubURLEnvVar overrides hub.url at runtime. Hosted spokes are provisioned
// with it (the hub's public URL) and often leave hub.url empty in hive.yaml.
const HubURLEnvVar = "HIVE_HUB_URL"

// HubSignInLink returns the browser URL that signs a person in to this hive
// through its hub: <hub>/api/saas/hives/<hive_id>/open, where <hub> is
// dashboard.hub_sign_in_url, else HIVE_HUB_URL, else hub.url (the same
// precedence the hub heartbeat uses). It returns "" when either part is
// missing or the hub origin is not an http(s) URL.
func (c *Config) HubSignInLink() string {
	if c == nil {
		return ""
	}
	hiveID := strings.TrimSpace(c.HiveID)
	base := strings.TrimSpace(c.Dashboard.HubSignInURL)
	if base == "" {
		base = strings.TrimSpace(os.Getenv(HubURLEnvVar))
	}
	if base == "" {
		base = strings.TrimSpace(c.Hub.URL)
	}
	if hiveID == "" || base == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return strings.TrimRight(base, "/") + "/api/saas/hives/" + url.PathEscape(hiveID) + "/open"
}

// splitAuthorizedEntry parses a "username" or "username:role" allowlist entry.
func splitAuthorizedEntry(entry string) (name, role string) {
	entry = strings.TrimSpace(entry)
	if idx := strings.LastIndex(entry, ":"); idx >= 0 {
		name = strings.TrimSpace(entry[:idx])
		role = strings.ToLower(strings.TrimSpace(entry[idx+1:]))
		if !ValidRole(role) {
			// Unknown role suffix — treat the whole thing as a bare username so
			// a stray colon can never silently downgrade or escalate access.
			return strings.TrimSpace(entry), ""
		}
		return name, role
	}
	return entry, ""
}

// Load reads hive.yaml, then applies config.env overrides if present.
// Precedence: hive.yaml < config.env < explicit env vars (via ${} interpolation).
func Load(path string) (*Config, error) {
	return LoadWithOverrides(path, "")
}

func LoadForHub(path string) (*Config, error) {
	return loadWithOverrides(path, "", ValidateOptions{RequireAgents: false})
}

// LoadWithOverrides reads hive.yaml and applies a config.env override file.
// If envPath is empty, it looks for config.env next to hive.yaml, then at
// /etc/hive/config.env. Pass "-" to skip config.env entirely.
func LoadWithOverrides(path, envPath string) (*Config, error) {
	return loadWithOverrides(path, envPath, ValidateOptions{RequireAgents: true})
}

func loadWithOverrides(path, envPath string, validateOpts ValidateOptions) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}

	expanded := expandEnvVars(string(data))

	var cfg Config
	if err := yaml.Unmarshal([]byte(expanded), &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	if err := cfg.openPersistedSecrets(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}

	if envPath != "-" {
		if envPath == "" {
			envPath = findConfigEnv(path)
		}
		if envPath != "" {
			if err := cfg.applyConfigEnv(envPath); err != nil {
				return nil, fmt.Errorf("applying config.env %s: %w", envPath, err)
			}
		}
	}

	cfg.SourcePath = path
	cfg.recordLayerSum(path, sumBytes(data))
	cfg.applyBootstrapEnv()
	cfg.applyDefaults()

	// Merge per-agent overlay files from the agents directory.
	if cfg.Data.AgentsDir != "" {
		overlays, err := LoadAgentOverrides(cfg.Data.AgentsDir)
		if err != nil {
			return nil, fmt.Errorf("loading agent overlays: %w", err)
		}
		overlays = cfg.RejectInvalidAgentOverlays(overlays)
		cfg.MergeAgentOverrides(overlays)
		// Re-apply defaults for overlay agents.
		for name, o := range overlays {
			cfg.ApplyAgentDefaults(name)
			if o.Paused {
				cfg.recordAgentFilePause(name)
			}
		}
	}

	// A rejected overlay above "fell back to base config" — which is no help
	// when the base entry carries the same stale launch_cmd. Drop it here
	// rather than let validation exit the process.
	cfg.DegradeContradictingLaunchCmds()
	cfg.dropReservedAgents()
	// A claude or copilot agent carrying the other CLI's spelling of its
	// Claude model id is rejected by its CLI; rewrite it.
	cfg.NormalizeModelIDConventions()

	if err := cfg.ApplyAgentSpecRepoScopes(); err != nil {
		return nil, fmt.Errorf("applying agent spec repo scopes: %w", err)
	}

	if err := cfg.ExpandAgentReplicas(); err != nil {
		return nil, fmt.Errorf("expanding agent replicas: %w", err)
	}

	if err := cfg.validateWithOptions(validateOpts); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	return &cfg, nil
}

// LoadWithDashboardOverlay loads the config from path, then — in Kubernetes
// mode — re-applies the dashboard overlay's agent configs on top, mirroring
// the entrypoint's boot-time seed+overlay merge.
//
// Why this exists: the ConfigMap seed at path carries only provision-time
// agent fields. Runtime reconciliation (ApplyPack raising a hive's ACMM level
// updates kick_template/mode/model) is persisted to the dashboard overlay, NOT
// the seed. The entrypoint merges the overlay over the seed once at boot, but a
// live ConfigMap remount rewrites the seed back to its stale values and fires
// the config watcher. If the watcher reloaded the raw seed it would silently
// revert every reconciled agent field (observed: a hive raised to L5 dropped
// its scanner back to the L2/L3 advisory template at runtime). Applying the
// overlay here keeps the reload consistent with boot.
func LoadWithDashboardOverlay(path string) (*Config, error) {
	return loadWithDashboardOverlay(path, ValidateOptions{RequireAgents: true})
}

func LoadWithDashboardOverlayForHub(path string) (*Config, error) {
	return loadWithDashboardOverlay(path, ValidateOptions{RequireAgents: false})
}

func loadWithDashboardOverlay(path string, validateOpts ValidateOptions) (*Config, error) {
	cfg, err := loadWithOverrides(path, "", validateOpts)
	if err != nil {
		return nil, err
	}
	if !IsKubernetesPod() {
		return cfg, nil
	}
	data, err := os.ReadFile(DashboardOverlayFile)
	if err != nil {
		// No overlay (or unreadable) — the seed is authoritative, as at boot.
		return cfg, nil
	}
	// The overlay's agents and blocks win over the config file below, so a
	// hand edit to it must be protected from the next save the same way as
	// an edit to the config file (hivecommons/hive#19561).
	overlayFileSum := sumBytes(data)
	cfg.recordLayerSum(DashboardOverlayFile, overlayFileSum)
	// Decoded key by key (#19740): a block that is unknown or does not parse
	// is logged and kept for the next save instead of costing the whole
	// overlay. A file that is not YAML at all falls back to the seed, as
	// before, but is no longer overwritten by the next save.
	// The config file as loadWithOverrides read it: the overlay is expanded
	// with its resolver policy and compared against it. A read failure here
	// (the file vanished since) leaves nothing to compare, so nothing is
	// carried generically on this load.
	primaryData, perr := os.ReadFile(path)
	if perr != nil {
		primaryData = nil
	}
	decoded, derr := decodeDashboardOverlay(data, primaryData)
	if derr != nil {
		logOverlayOnce("file", data, "[config] WARNING: dashboard overlay %s is not valid YAML (%v); none of it is loaded, and saves leave the file as it is until it is fixed", DashboardOverlayFile, derr)
		cfg.overlayCarry = &overlayCarryState{keepWhole: &overlayFileSum}
		return cfg, nil // malformed overlay: fall back to seed, don't fail the reload
	}
	cfg.overlayCarry = decoded.carry
	overlay := decoded.cfg
	// Tombstones live in the dashboard overlay because that is the only agent
	// source the dashboard can write. Adopt them BEFORE the fullness guard below
	// so a short/empty overlay (one that has no agents yet, or only carries the
	// removed_agents list) still yields the tombstone. Previously this ran AFTER
	// the guard, so on a reload the guard's early return dropped RemovedAgents to
	// empty; the ~2-min saver then rewrote every layer tombstone-free and the
	// deleted agents reappeared on an interval (#2439). Merge already skips and
	// prunes tombstoned agents, so adopting them early is safe even when we bail.
	if !overlay.OTel.IsZero() {
		cfg.OTel = overlay.OTel
		cfg.Tracing = overlay.OTel
	} else if !overlay.Tracing.IsZero() {
		cfg.Tracing = overlay.Tracing
		cfg.OTel = mergeOTelOverride(cfg.OTel, overlay.Tracing)
	}
	// Governor work source: the dashboard's PUT /api/config/governor/work-source
	// writes the whole config to the overlay, but the reload only adopted
	// OTel/Tracing, RemovedAgents and Agents from it — so a work source set
	// from the dashboard was lost on every pod restart and GET returned
	// type "" again. Adopt it here, BEFORE the fullness guard, so a short
	// overlay (no agents yet) still carries it. The whole block is copied so
	// per-adapter settings (teams, hold labels, assigned_only, …) survive with
	// the type. Nothing here touches overlay.Variables — see the security
	// invariant at the end of this function.
	if !overlay.Governor.WorkSource.IsZero() {
		cfg.Governor.WorkSource = overlay.Governor.WorkSource
	}
	// Operator-owned governor cadences (#5632): PUT /api/config/agent/{name}/
	// cadences persists to the overlay, but this reload used to rebuild
	// Governor.Modes from the seed alone — so a ConfigMap remount dropped both
	// the operator's cadence AND its ownership marker from memory, and the next
	// pack apply saw nothing to respect. Adopt them BEFORE the fullness guard,
	// like WorkSource, so a short overlay still carries them.
	adoptOperatorCadenceOverrides(cfg, &overlay)
	// Review gate and agent sandbox (#18804): the dashboard saves both into
	// the overlay (the Config marshals whole), but this reload used to rebuild
	// them from the seed alone, so a reload that starts from the seed (the
	// read-only ConfigMap mount on a first boot or reprovision, config-check,
	// a watcher reload of the seed path) silently dropped
	// review.combined_perspectives, review.require_labels,
	// review.perspectives_source and agent_sandbox.image/job.*, the same shape
	// as #5632 and the work source. Adopt each block whole when the overlay
	// carries it, BEFORE the fullness guard so a short overlay still wins; an
	// overlay that says nothing leaves the seed's block untouched. This is the
	// same overlay-wins rule the entrypoint's boot merge applies to every
	// block. Variables stays seed-only (see the invariant below).
	if !reflect.DeepEqual(overlay.Review, ReviewConfig{}) {
		cfg.Review = overlay.Review
	}
	if !reflect.DeepEqual(overlay.AgentSandbox, cruxconfig.AgentSandboxConfig{}) {
		cfg.AgentSandbox = overlay.AgentSandbox
	}
	// Per-repo open-PRs modes: Settings → Repos saves them into the
	// overlay, so a reload from the seed must carry them (same shape as
	// #18804 and #19740). Only the open_prs field of each repo policy is
	// adopted; BEFORE the fullness guard so a short overlay still wins.
	adoptOverlayRepoOpenPRs(cfg, &overlay)
	// Every other block (ask, chat, customers, …): carried generically so a
	// hand edit or a dashboard save to any block survives the reload and the
	// next persist (#19740). BEFORE the fullness guard, like the blocks
	// above. Env and config.env overrides are re-applied afterwards so they
	// still win over an adopted block, as they win over the config file.
	if primaryData != nil && adoptOverlayBlocksGeneric(cfg, path, primaryData, decoded, validateOpts) {
		// Adopted blocks replace the loaded ones whole; fill their defaults
		// the way the load filled the config file's.
		cfg.applyDefaults()
		if envPath := findConfigEnv(path); envPath != "" {
			if err := cfg.applyConfigEnv(envPath); err != nil {
				return nil, fmt.Errorf("applying config.env %s: %w", envPath, err)
			}
		}
		cfg.applyBootstrapEnv()
	}
	if len(overlay.RemovedAgents) > 0 {
		cfg.RemovedAgents = overlay.RemovedAgents
		cfg.PruneRemovedAgents()
		// Observability (#2439): this runs on boot AND on every ~2-min config reload,
		// so keep it at DEBUG. It confirms the reload adopted the overlay's tombstones
		// BEFORE the fullness guard below — the exact ordering whose absence let the
		// deleted agents reappear on an interval.
		slog.Default().Debug("reload: adopted removed-agents from overlay",
			"hive_id", cfg.HiveID,
			"count", len(cfg.RemovedAgents),
			"agents", cfg.RemovedAgents,
		)
	}
	// Guard: the overlay must look like a full hive config (same check the
	// entrypoint and validateSaveGuard apply) before we trust its agents.
	if overlay.Project.Org == "" || len(overlay.Agents) == 0 {
		return cfg, cfg.validateJobAffinities()
	}
	// Overlay agents win — they carry the reconciled pack-behavior fields.
	//
	// `converse` is not one of those fields, and a dashboard entry that is
	// SILENT on it must not revoke it (#7503). Converse is a pointer precisely
	// so "unset" and "explicitly false" stay distinguishable across this
	// overlay; no pack seeds it, and the dashboard API writes it to BOTH this
	// overlay and the per-agent file, so an explicit value here is always a
	// real decision. A nil here means the dashboard never had an opinion —
	// yet MergeAgentOverrides replaces the whole entry, so the per-agent
	// file's `converse: true` (the documented layer for agent fields, and the
	// one that outranks this overlay) was dropped on every boot and reload.
	// Carry the lower layer's value forward when, and only when, the overlay
	// says nothing; an explicit false still wins.
	//
	// headless_turns (#19902) has the same shape: no pack seeds it, and the
	// dashboard's General section writes it to this overlay, the config file
	// and the per-agent file together. A hand edit to the config file's
	// agents.<name> block was dropped on every boot because the overlay's
	// older entry for the agent, silent on the key, replaced it whole. It is a
	// pointer for the same reason as converse: an overlay `false` (the
	// dashboard's off) must beat a seed `true` the dashboard cannot rewrite,
	// so only a nil overlay value takes the lower layer's.
	//
	// max_context_tokens and auto_compact_window_tokens (#19913) are ints, so
	// "unset" is 0: a non-zero lower-layer value is carried only when the
	// overlay entry is silent (0). An overlay value always wins.
	for name, oa := range overlay.Agents {
		base, ok := cfg.Agents[name]
		if !ok {
			continue
		}
		changed := false
		if oa.Converse == nil && base.Converse != nil {
			oa.Converse = base.Converse
			changed = true
		}
		if oa.HeadlessTurns == nil && base.HeadlessTurns != nil {
			oa.HeadlessTurns = base.HeadlessTurns
			changed = true
		}
		if oa.MaxContextTokens == 0 && base.MaxContextTokens > 0 {
			oa.MaxContextTokens = base.MaxContextTokens
			changed = true
		}
		if oa.AutoCompactWindowTokens == 0 && base.AutoCompactWindowTokens > 0 {
			oa.AutoCompactWindowTokens = base.AutoCompactWindowTokens
			changed = true
		}
		if changed {
			overlay.Agents[name] = oa
		}
	}
	agents := cfg.RejectInvalidAgentOverlays(overlay.Agents)
	cfg.MergeAgentOverrides(agents)
	for name := range agents {
		cfg.ApplyAgentDefaults(name)
	}
	// Per-agent files (/data/agent-configs/<name>.yaml) are the higher layer
	// (config-layering.md), but the whole-entry replacement above buried them
	// under the overlay's older copy of the same agent, so an operator's
	// `paused: true` or `sandbox:` block in the agent file never took effect
	// while the overlay and runtime config still said otherwise (#18804). Carry
	// those operator-owned fields forward from the file, and `headless_turns`
	// with them (#19902), which was missing from this list so the documented
	// per-agent file never switched an agent on a Kubernetes spoke. Not the
	// whole entry: an explicit overlay `converse: false` deliberately beats
	// the file (#7503), and pack-reconciled fields live in the overlay.
	// `paused: false` in a file is indistinguishable from unset, so only a
	// pause is carried; a resume clears the file's pause through
	// SetAgentPausedAndSave (#20628: before that, a dashboard resume wrote
	// only hive.yaml and the overlay, so the file re-paused the agent on
	// every restart and the owner saw it "pause itself"). `headless_turns` is a pointer, so the file's explicit value,
	// true or false, is carried and an absent key leaves the overlay's.
	// `max_context_tokens` and `auto_compact_window_tokens` (#19913) are
	// carried the same way when the file sets them (non-zero), so a gateway
	// that reports no window can be given one in the documented agent file;
	// a compaction window the validator would reject is not carried.
	if cfg.Data.AgentsDir != "" {
		if files, ferr := LoadAgentOverrides(cfg.Data.AgentsDir); ferr == nil {
			for name, fa := range files {
				a, ok := cfg.Agents[name]
				if !ok || cfg.IsAgentRemoved(name) {
					continue
				}
				if fa.Paused {
					a.Paused = true
					a.PauseOwner = fa.PauseOwner
					cfg.recordAgentFilePause(name)
				}
				if fa.Sandbox != nil {
					a.Sandbox = fa.Sandbox
				}
				if fa.HeadlessTurns != nil {
					a.HeadlessTurns = fa.HeadlessTurns
				}
				if fa.MaxContextTokens > 0 {
					a.MaxContextTokens = fa.MaxContextTokens
				}
				if fa.AutoCompactWindowTokens > 0 && ValidateAutoCompactWindowTokens(fa.AutoCompactWindowTokens) == nil {
					a.AutoCompactWindowTokens = fa.AutoCompactWindowTokens
				}
				cfg.Agents[name] = a
			}
		}
	}
	if err := cfg.ApplyAgentSpecRepoScopes(); err != nil {
		return cfg, err
	}
	if err := cfg.ExpandAgentReplicas(); err != nil {
		return cfg, err
	}
	// Security invariant: cfg.Variables (resolver defs + the exec/http trust
	// policy) comes ONLY from the seed loaded above — the overlay's Variables
	// block is intentionally NOT merged. The dashboard overlay is user-writable,
	// so honoring its resolver policy would let a compromised overlay enable
	// script/http execution. Keep this true if overlay merging is ever expanded.
	return cfg, cfg.validateJobAffinities()
}

// adoptOperatorCadenceOverrides re-applies the dashboard overlay's
// OPERATOR-OWNED governor cadences (and their ownership markers) on top of the
// seed's governor config. Only entries the overlay marks FieldOwnerOperator
// are copied — pack-seeded cadences keep following the seed, so this cannot
// carry a stale pack value forward. Nothing here touches overlay.Variables or
// any other security-sensitive block (see the invariant at the end of
// LoadWithDashboardOverlay).
func adoptOperatorCadenceOverrides(cfg *Config, overlay *Config) {
	for modeName, owners := range overlay.Governor.CadenceOwners {
		overlayMode, hasMode := overlay.Governor.Modes[modeName]
		if !hasMode {
			continue
		}
		for agentName, owner := range owners {
			if owner != FieldOwnerOperator {
				continue
			}
			cadence, hasCadence := overlayMode.Cadences[agentName]
			if !hasCadence {
				continue
			}
			if cfg.Governor.Modes == nil {
				cfg.Governor.Modes = make(map[string]ModeConfig)
			}
			mode := cfg.Governor.Modes[modeName]
			if mode.Cadences == nil {
				mode.Cadences = make(map[string]Cadence)
			}
			mode.Cadences[agentName] = cadence
			cfg.Governor.Modes[modeName] = mode
			cfg.Governor.ClaimCadenceOwnership(modeName, agentName)
		}
	}
}

// findConfigEnv returns the path to a config.env file, or "" if none found.
func findConfigEnv(yamlPath string) string {
	candidates := []string{
		strings.TrimSuffix(yamlPath, "hive.yaml") + "config.env",
		"/etc/hive/config.env",
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// ParseEnvFile reads a flat KEY=VALUE file (# comments, blank lines skipped).
func ParseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only fd; nothing to lose on close error

	result := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		result[key] = val
	}
	return result, scanner.Err()
}

// applyConfigEnv merges flat KEY=VALUE overrides into the loaded config.
func (c *Config) applyConfigEnv(path string) error {
	env, err := ParseEnvFile(path)
	if err != nil {
		return err
	}

	if v, ok := env["PROJECT_ORG"]; ok {
		c.Project.Org = v
	}
	if v, ok := env["PROJECT_NAME"]; ok {
		c.Project.Name = v
	}
	if v, ok := env["PROJECT_REPOS"]; ok {
		c.Project.Repos = strings.Fields(v)
	}
	if v, ok := env["PROJECT_AI_AUTHOR"]; ok {
		c.Project.AIAuthor = v
	}
	if v, ok := env["PROJECT_PRIMARY_REPO"]; ok {
		c.Project.PrimaryRepo = v
	}
	if v, ok := env["PROJECT_OPEN_PRS"]; ok {
		b := v == "true" || v == "1" || v == "yes"
		c.Project.OpenPRs = &b
	}
	if v, ok := env["AGENTS_ENABLED"]; ok {
		for _, name := range strings.Fields(v) {
			if agent, exists := c.Agents[name]; exists {
				agent.Enabled = true
				c.Agents[name] = agent
			}
		}
	}
	if v, ok := env["DASHBOARD_PORT"]; ok {
		var port int
		if _, err := fmt.Sscanf(v, "%d", &port); err == nil && port > 0 {
			c.Dashboard.Port = port
		}
	}
	if v, ok := env["DASHBOARD_AUTH_TOKEN"]; ok {
		c.Dashboard.AuthToken = v
	}
	if c.Dashboard.AuthToken == "" {
		if v, ok := env["HIVE_DASHBOARD_TOKEN"]; ok {
			c.Dashboard.AuthToken = v
		}
	}
	if c.Dashboard.AuthToken == "" {
		c.Dashboard.AuthToken = readDashboardAuthTokenFile()
	}

	return nil
}

func (c *Config) applyBootstrapEnv() {
	if repo := os.Getenv("HIVE_REPO"); repo != "" {
		parts := strings.SplitN(repo, "/", 2)
		if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
			if c.Project.Org == "" {
				c.Project.Org = parts[0]
			}
			if len(c.Project.Repos) == 0 {
				c.Project.Repos = []string{parts[1]}
			}
			if c.Project.PrimaryRepo == "" {
				c.Project.PrimaryRepo = parts[1]
			}
		}
	}
	// K8s deployments pass the auth token as an OS env var from a Secret.
	// applyConfigEnv only reads file-based config.env, so without this
	// the token is silently ignored and the dashboard is unauthenticated.
	if c.Dashboard.AuthToken == "" {
		if v := os.Getenv("DASHBOARD_AUTH_TOKEN"); v != "" {
			c.Dashboard.AuthToken = v
		}
	}
	if c.Dashboard.AuthToken == "" {
		if v := os.Getenv("HIVE_DASHBOARD_TOKEN"); v != "" {
			c.Dashboard.AuthToken = v
		}
	}
	if c.Dashboard.AuthToken == "" {
		c.Dashboard.AuthToken = readDashboardAuthTokenFile()
	}
	// K8s-provisioned spokes receive their per-hive authorized GitHub users as a
	// comma-separated env var (owner first). This is what lets a direct-route
	// spoke reject unauthorized device-flow logins without the hub proxy.
	if len(c.Dashboard.AuthorizedUsers) == 0 {
		if v := os.Getenv("HIVE_AUTHORIZED_USERS"); v != "" {
			c.Dashboard.AuthorizedUsers = parseAuthorizedUsers(v)
		}
	}
	if v := strings.TrimSpace(os.Getenv(DiscordRFCChannelIDEnvVar)); v != "" {
		if c.Notifications.Discord == nil {
			c.Notifications.Discord = &DiscordConfig{}
		}
		c.Notifications.Discord.RFCChannelID = v
	}
	if v := os.Getenv("HIVE_SELF_AUTHORIZATION_HOLD"); strings.TrimSpace(v) != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			c.GitHub.SelfAuthorizationHold = &b
			c.GitHub.selfAuthorizationHoldEnvOverride = &b
		}
	}
	if v := os.Getenv("HIVE_REPORTER_TRUST_HOLD"); strings.TrimSpace(v) != "" {
		if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
			c.GitHub.ReporterTrustHold = &b
			c.GitHub.reporterTrustHoldEnvOverride = &b
		}
	}
	if v := strings.TrimSpace(os.Getenv(ContributeSkipLabelsEnvVar)); v != "" {
		c.Hub.ContributeSkipLabels = parseContributeSkipLabels(v)
	}
	// Operators size the ETag cache per deployment from the environment; a
	// value that fails to parse is ignored so a typo cannot stop the boot,
	// and an out-of-range one is caught by Validate like a file value.
	if v := strings.TrimSpace(os.Getenv(GitHubETagCacheMaxMBEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.GitHub.ETagCacheMaxMB = n
		}
	}
	if v := strings.TrimSpace(os.Getenv(GitHubETagCacheMaxEntriesEnv)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.GitHub.ETagCacheMaxEntries = n
		}
	}
	c.Issues.applyEnv(os.Getenv)
}

func readDashboardAuthTokenFile() string {
	path := strings.TrimSpace(os.Getenv("DASHBOARD_AUTH_TOKEN_FILE"))
	if path == "" {
		path = dashboardAuthTokenFile
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// parseAuthorizedUsers splits a comma-separated authorized-users list, trimming
// whitespace and dropping empty entries. Order is preserved so the first entry
// remains the owner.
func parseAuthorizedUsers(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if u := strings.TrimSpace(p); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// expandEnvVars substitutes ${VAR} references in the raw config text. It runs
// BEFORE the YAML is parsed, so to honor an operator `variables:` block it
// first bootstrap-parses just that block from the same text, builds a
// config-scoped resolve.Registry, and delegates. With no `variables:` block the
// registry is env-only and the result is byte-identical to the legacy behavior
// (${NAME} -> os.LookupEnv(NAME), unset left literal).
func expandEnvVars(s string) string {
	reg := configRegistryFromText(s)
	return reg.Expand(context.Background(), s, resolve.ScopeConfig, nil)
}

// bootstrapVariables is a minimal view of hive.yaml used to read the
// `variables:` block before the whole document is expanded/parsed. Unknown keys
// are ignored by yaml.Unmarshal, so this is cheap and tolerant.
type bootstrapVariables struct {
	Variables VariablesConfig `yaml:"variables"`
}

// configRegistryFromText bootstrap-parses the variables block from raw config
// text and returns a config-scoped resolve.Registry. On any parse failure it
// falls back to an env-only registry (legacy behavior), never an error — config
// expansion must not fail the load.
func configRegistryFromText(raw string) *resolve.Registry {
	var bv bootstrapVariables
	if err := yaml.Unmarshal([]byte(raw), &bv); err != nil {
		return resolve.EnvOnly()
	}
	if len(bv.Variables.Defs) == 0 {
		// No custom variables — env-only, byte-identical to legacy.
		return resolve.EnvOnly()
	}
	specs, pol := bv.Variables.toResolveSpecs()
	return resolve.Build(specs, pol, nil)
}

// toResolveSpecs translates the config-level variables block into the
// resolve package's VarSpec list and Policy.
func (v VariablesConfig) toResolveSpecs() ([]resolve.VarSpec, resolve.Policy) {
	specs := make([]resolve.VarSpec, 0, len(v.Defs))
	for name, def := range v.Defs {
		spec := resolve.VarSpec{
			Name:    name,
			Type:    def.Type,
			Scope:   resolve.Scope(def.Scope),
			Value:   def.Value,
			Env:     def.Env,
			Command: def.Command,
			URL:     def.URL,
			Headers: def.Headers,
		}
		if def.Default != nil {
			spec.HasDefault = true
			spec.Default = *def.Default
		}
		specs = append(specs, spec)
	}
	pol := resolve.Policy{
		AllowExec:     v.Security.AllowExec,
		AllowHTTP:     v.Security.AllowHTTP,
		HTTPAllowlist: v.Security.HTTPAllowlist,
		ExecTimeoutS:  v.Security.ExecTimeoutS,
		HTTPTimeoutS:  v.Security.HTTPTimeoutS,
	}
	return specs, pol
}

// ResolveRegistry builds a resolve.Registry from this config's `variables:`
// block, for use at per-kick template substitution sites (scheduler, dashboard
// preview). With no variables configured it returns an env-only registry whose
// Expand — in template scope, where the runtime built-ins win and there is no
// env fallback — reproduces the previous strings.NewReplacer output exactly.
// Pass a logger to surface disabled/invalid resolver diagnostics; nil is fine.
func (c *Config) ResolveRegistry(logger *slog.Logger) *resolve.Registry {
	if len(c.Variables.Defs) == 0 {
		return resolve.EnvOnly()
	}
	specs, pol := c.Variables.toResolveSpecs()
	return resolve.Build(specs, pol, logger)
}

// AgentVarTypeAllowed reports whether a per-agent variable of the given type is
// honoured. Only static and env (and the empty type, which infers one of the
// two) are: script/http stay hive-level and seed-only.
func AgentVarTypeAllowed(typ string) bool {
	switch typ {
	case "", "static", "env":
		return true
	}
	return false
}

// EffectiveVariableDefs returns the variable definitions that apply to
// agentName's kick prompt: the hive-level variables.defs with the agent's own
// `variables:` merged over them (agent wins on a name clash). Per-agent defs
// with an invalid name or a type other than static/env are ignored here even
// if they slipped past validation, and any script/http-only fields are
// stripped, so a per-agent entry can never introduce a code-executing or
// network-reaching resolver. With no per-agent defs the hive-level map is
// returned unchanged.
func (c *Config) EffectiveVariableDefs(agentName string) map[string]VarDef {
	ac, ok := c.Agents[agentName]
	if !ok || len(ac.Variables) == 0 {
		return c.Variables.Defs
	}
	out := make(map[string]VarDef, len(c.Variables.Defs)+len(ac.Variables))
	for name, def := range c.Variables.Defs {
		out[name] = def
	}
	for name, def := range ac.Variables {
		if !ValidVariableName(name) || !AgentVarTypeAllowed(def.Type) {
			continue
		}
		def.Command, def.URL, def.Headers = nil, "", nil
		out[name] = def
	}
	return out
}

// ResolveRegistryForAgent is ResolveRegistry for one agent's kick prompt: the
// registry is built from EffectiveVariableDefs(agentName), so per-agent
// variables override hive-level ones. The trust policy is always the
// hive-level (seed-only) variables.security block. An unknown agent, or one
// with no per-agent variables, gets exactly ResolveRegistry's registry.
func (c *Config) ResolveRegistryForAgent(agentName string, logger *slog.Logger) *resolve.Registry {
	defs := c.EffectiveVariableDefs(agentName)
	if len(defs) == 0 {
		return resolve.EnvOnly()
	}
	specs, pol := VariablesConfig{Security: c.Variables.Security, Defs: defs}.toResolveSpecs()
	return resolve.Build(specs, pol, logger)
}

// GitHubPromptAllowed reports whether an agent's prompt_source pointing at the
// given "owner/repo" slug is permitted to be fetched. This mirrors the seed-only
// gating used for exec/http resolvers: it consults c.Variables.Security, which
// LoadWithDashboardOverlay guarantees comes ONLY from the trusted config seed
// (the dashboard overlay's Variables block is never merged). The seed path
// needs the feature explicitly enabled AND the slug on the seed-declared
// allowlist, so a user-writable overlay can never widen the set of readable repos.
//
// It also admits a repo the hive owner approved from the dashboard
// (OwnerPromptRepoAllowed, hivecommons/hive#18490): one of the hive's own
// managed repos, approved individually and persisted through Save. That path
// is bounded to project.repos, so it cannot widen the set beyond repos the
// hive already manages. Callers (the prompt, definition and perspectives
// resolvers, and repo-discovered agents) should keep using this function.
func (c *Config) GitHubPromptAllowed(slug string) bool {
	if slug == "" {
		return false
	}
	return c.SeedGitHubPromptAllowed(slug) || c.OwnerPromptRepoAllowed(slug)
}

// GitHubDefinitionAllowed reports whether an agent's definition_source pointing
// at the given "owner/repo" slug is permitted to be fetched. A live whole-agent
// definition is at least as trusted as a live prompt (it re-applies more fields),
// so it reuses the SAME seed-only gate as GitHubPromptAllowed: the feature flag
// and repo allowlist come only from the trusted config seed, never the
// user-writable dashboard overlay (LoadWithDashboardOverlay never merges the
// overlay's Variables block). A compromised overlay therefore can neither widen
// the set of readable repos nor point a live definition at an arbitrary repo.
func (c *Config) GitHubDefinitionAllowed(slug string) bool {
	return c.GitHubPromptAllowed(slug)
}

// DefaultGitHubAPIReserve and DefaultGitHubAPICritical are the values a zero
// github.api_reserve / github.api_critical means, both at Load (applyDefaults)
// and in Validate; runtime editors substitute the same values so a cleared
// field restores the default instead of failing the boot-time bound.
const (
	DefaultGitHubAPIReserve  = 800
	DefaultGitHubAPICritical = 250
)

// DefaultEvalIntervalMaxS, DefaultEvalIntervalWebhookS,
// DefaultConserveIntervalMultiplier and DefaultOptionalSweepEveryNCycles are
// what a zero governor eval-loop knob becomes at Load (applyDefaults);
// runtime editors substitute the same values so a cleared field restores the
// default.
const (
	DefaultEvalIntervalMaxS           = 1800
	DefaultEvalIntervalWebhookS       = 900
	DefaultWebhookWakeDebounceS       = 10
	DefaultWebhookWakeMinGapS         = 30
	DefaultCIFailureKickCooldownS     = 600
	DefaultMergeTrainStallWarnS       = 3600
	DefaultConserveIntervalMultiplier = 2
	DefaultOptionalSweepEveryNCycles  = 1
)

const (
	MaxAgentReplicas = 5

	defaultDashboardPort          = 3002
	defaultAgentPollIntervalS     = 10
	defaultEvalIntervalS          = 300
	defaultEvalIntervalMaxS       = DefaultEvalIntervalMaxS
	defaultEvalIntervalWebhookS   = DefaultEvalIntervalWebhookS
	defaultConserveIntervalMult   = DefaultConserveIntervalMultiplier
	defaultOptionalSweepEveryN    = DefaultOptionalSweepEveryNCycles
	defaultGitHubAPIReserve       = DefaultGitHubAPIReserve
	defaultGitHubAPICritical      = DefaultGitHubAPICritical
	defaultPollIntervalMins       = 5
	defaultKnowledgeMaxFacts      = DefaultKnowledgePrimerMaxFacts
	defaultKnowledgeMaxBytes      = DefaultKnowledgePrimerMaxBytes
	defaultKnowledgeEngine        = "llm-wiki"
	defaultCuratorSchedule        = DefaultCuratorSchedule
	defaultPromoteThreshold       = DefaultCuratorAutoPromoteThreshold
	defaultSensingTTLSeconds      = 900
	defaultSensingPullbackSeconds = 900
	defaultBudgetPeriodDays       = 7
	defaultBudgetCriticalPct      = 90
	defaultLogMaxSizeMB           = 50
	defaultLogMaxAgeDays          = 7
	defaultLogMaxBackups          = 10
	defaultLogLevel               = "info"

	// defaultAdvisoryMaxFindings is the digest's default top-N cap. Ten fits
	// in a screenful, which is the point: the digest is a "what should I look
	// at next" list, not an inventory.
	defaultAdvisoryMaxFindings = 10
	// defaultAdvisoryStalenessDays is how long an advisory bead survives
	// without being re-reported. Advisory agents re-scan far more often than
	// weekly, so a finding untouched for a week is one no agent still sees.
	defaultAdvisoryStalenessDays = 7
)

func (c *Config) applyCoinBudgetDefaults() {
	if c.Governor.Budget.Coins == nil {
		c.Governor.Budget.Coins = map[string]CoinBudgetConfig{}
	}
	bobKey := "bob"
	for key := range c.Governor.Budget.Coins {
		if strings.EqualFold(strings.TrimSpace(key), bobKey) {
			bobKey = key
			break
		}
	}
	bob := c.Governor.Budget.Coins[bobKey]
	if bob.TokensPerCoin == 0 {
		bob.TokensPerCoin = DefaultBobTokensPerCoin
	}
	if bob.USDPerCoin == 0 {
		bob.USDPerCoin = DefaultBobUSDPerCoin
	}
	if strings.TrimSpace(bob.Label) == "" {
		bob.Label = DefaultBobCoinLabel
	}
	if v := strings.TrimSpace(os.Getenv(BobTokensPerCoinEnvVar)); v != "" {
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			bob.TokensPerCoin = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv(BobUSDPerCoinEnvVar)); v != "" {
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			bob.USDPerCoin = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv(BobCoinBudgetEnvVar)); v != "" {
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			bob.Budget = parsed
		}
	}
	if v := strings.TrimSpace(os.Getenv(BobUSDBudgetEnvVar)); v != "" {
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			c.Governor.Budget.USD = parsed
		}
	}
	if bobKey != "bob" {
		delete(c.Governor.Budget.Coins, bobKey)
	}
	c.Governor.Budget.Coins["bob"] = bob
}

func (c *Config) applyDefaults() {
	if !c.AgentsGitHubAPIHourlyCapSet {
		c.AgentsGitHubAPIHourlyCap = DefaultAgentsGitHubAPIHourlyCap
	}
	if c.GitHub.AgentReserveFloor == 0 {
		c.GitHub.AgentReserveFloor = DefaultGitHubAgentReserveFloor
	}
	c.applyUpstreamWatchDefaults()
	// Runs before any review default so the pointer is settled on every load
	// path (boot, reload, dashboard save) and Save() persists the explicit
	// value, after which this is a no-op for the life of the hive.
	c.MigrateReviewFixHumanPRs()
	c.ImplyReviewFanOut()
	c.WarnDeprecatedReviewAllAuthors()
	c.WarnDeprecatedSpektacularRecheck()
	// Repo targets are built as org + "/" + repo, so an entry that already
	// carries the org resolves to "org/org/repo" and every agent fails. Strip a
	// matching org prefix off both primary_repo and every repos entry on load.
	// primary_repo has been normalized here for a long time; repos was not,
	// which is why live configs are seen with a correct bare primary_repo next
	// to an org-qualified repos list. A mismatched org is deliberately left
	// alone so ValidateRepoTargets still rejects it rather than silently
	// retargeting the hive at a repository the owner never named.
	if c.Project.PrimaryRepo != "" && c.Project.Org != "" {
		c.Project.PrimaryRepo, _ = NormalizeRepoForOrg(c.Project.Org, c.Project.PrimaryRepo)
	}
	if len(c.Project.Repos) > 0 && c.Project.Org != "" {
		c.Project.Repos, _ = NormalizeProjectRepos(c.Project.Org, c.Project.Repos)
	}
	if len(c.Hub.DisabledRepos) > 0 {
		c.Hub.DisabledRepos, _ = NormalizeDisabledReposForRepos(c.Project.Org, c.Project.Repos, c.Hub.DisabledRepos)
	}
	c.GitHub.AppSlug = c.GitHub.NormalizedAppSlug()
	if c.Dashboard.Port == 0 {
		c.Dashboard.Port = defaultDashboardPort
	}
	if c.Dashboard.AgentPollIntervalS == 0 {
		c.Dashboard.AgentPollIntervalS = defaultAgentPollIntervalS
	}
	if normalized, err := ValidateSnapshotFrameAncestors(c.Dashboard.SnapshotFrameAncestors); err == nil {
		c.Dashboard.SnapshotFrameAncestors = normalized
	}
	if c.Governor.EvalIntervalS == 0 {
		c.Governor.EvalIntervalS = defaultEvalIntervalS
	}
	if c.Governor.EvalIntervalMaxS == 0 {
		c.Governor.EvalIntervalMaxS = defaultEvalIntervalMaxS
	}
	if c.Governor.EvalIntervalWebhookS == 0 {
		c.Governor.EvalIntervalWebhookS = defaultEvalIntervalWebhookS
	}
	if c.Governor.WebhookWakeDebounceS == 0 {
		c.Governor.WebhookWakeDebounceS = DefaultWebhookWakeDebounceS
	}
	if c.Governor.WebhookWakeMinGapS == 0 {
		c.Governor.WebhookWakeMinGapS = DefaultWebhookWakeMinGapS
	}
	if c.Governor.ConserveIntervalMultiplier == 0 {
		c.Governor.ConserveIntervalMultiplier = defaultConserveIntervalMult
	}
	if c.Governor.OptionalSweepEveryNCycles == 0 {
		c.Governor.OptionalSweepEveryNCycles = defaultOptionalSweepEveryN
	}
	if c.GitHub.APIReserve == 0 {
		c.GitHub.APIReserve = defaultGitHubAPIReserve
	}
	if c.GitHub.APICritical == 0 {
		c.GitHub.APICritical = defaultGitHubAPICritical
	}
	if c.Governor.Trajectory.IsEnabled() {
		if c.Governor.Trajectory.OnDivergence == "" {
			c.Governor.Trajectory.OnDivergence = "pause"
		}
	}
	if c.Policies.PollInterval == 0 {
		c.Policies.PollInterval = time.Duration(defaultPollIntervalMins) * time.Minute
	}
	if c.Data.MetricsDir == "" {
		c.Data.MetricsDir = "/data/metrics"
	}
	if c.Data.LogsDir == "" {
		c.Data.LogsDir = "/data/logs"
	}
	if c.Data.ClaudeSessionsDir == "" {
		c.Data.ClaudeSessionsDir = "/data/home/.claude/projects"
	}
	if c.Data.CopilotSessionsDir == "" {
		c.Data.CopilotSessionsDir = "/data/home/.copilot/session-state"
	}
	if c.Data.BobSessionsDir == "" {
		c.Data.BobSessionsDir = "/data/home/.bob"
	}
	if c.Data.AgentsDir == "" {
		c.Data.AgentsDir = DefaultAgentOverlayDir
	}
	if c.Hub.URL == "" {
		c.Hub.URL = "https://hive.hivecommons.dev"
		c.Hub.IsPublic = true
	}
	for name, agent := range c.Agents {
		agent.SetLoadState(name, agent.SourceFile())
		if agent.ID == "" {
			agent.ID = name
		}
		if agent.Replicas == 0 {
			agent.Replicas = 1
		}
		if agent.BeadsDir == "" {
			agent.BeadsDir = fmt.Sprintf("/data/beads/%s", name)
		}
		// Default to enabled unless the user explicitly set enabled: false.
		if !agent.Enabled && !agent.EnabledExplicitlySet() {
			agent.Enabled = true
		}
		if !agent.ClearOnKickExplicitlySet() {
			agent.ClearOnKick = true
		}
		if agent.Role == "" {
			agent.Role = name
		}
		applyKnownAgentDefaults(name, &agent)
		c.Agents[name] = agent
	}

	if len(c.Hub.ContributeDenyTitles) == 0 {
		c.Hub.ContributeDenyTitles = []string{
			"*dependency dashboard*",
			"*renovate dashboard*",
			"epic:*",
			"epic(*",
		}
	}
	if len(c.Hub.ContributeDenyAuthors) == 0 {
		c.Hub.ContributeDenyAuthors = []string{
			"renovate[bot]",
			"dependabot[bot]",
			"mergeraptor[bot]",
		}
	}

	c.Hub.ContributeSkipLabels = c.Hub.ContributeSkipLabelPatterns()

	// Contribute filter modes: default to deny (the pre-mode behavior — the
	// *Deny* lists were always deny lists). Normalize any stored value.
	c.Hub.ContributeTitlesMode = NormalizeFilterMode(c.Hub.ContributeTitlesMode)
	c.Hub.ContributeAuthorsMode = NormalizeFilterMode(c.Hub.ContributeAuthorsMode)
	c.Hub.ContributeLabelsMode = NormalizeFilterMode(c.Hub.ContributeLabelsMode)
	c.Hub.NormalizeContributeRepoFilters()
	if floor, err := NormalizeContributeMinReasoningEffort(c.Hub.ContributeMinReasoningEffort); err != nil {
		log.Printf("WARNING: hub.%v — ignoring the floor", err)
		c.Hub.ContributeMinReasoningEffort = ""
	} else {
		c.Hub.ContributeMinReasoningEffort = floor
	}

	// Contribute completion-cooldown period: leave 0 (== "use default") alone, but
	// clamp any explicitly-set value to [min,max] so a stray input cannot park an
	// issue effectively forever or round down to disable the cooldown.
	if c.Hub.ContributeCooldownHours != 0 {
		if c.Hub.ContributeCooldownHours < contributeCooldownMinHours {
			c.Hub.ContributeCooldownHours = contributeCooldownMinHours
		} else if c.Hub.ContributeCooldownHours > contributeCooldownMaxHours {
			c.Hub.ContributeCooldownHours = contributeCooldownMaxHours
		}
	}
	if c.Hub.ContributeWallRetentionDays < 0 {
		c.Hub.ContributeWallRetentionDays = 0
	} else if c.Hub.ContributeWallRetentionDays > MaxContributeWallRetentionDays {
		c.Hub.ContributeWallRetentionDays = MaxContributeWallRetentionDays
	}
	if c.Hub.ContributeAlreadyDoneLabel != "" {
		c.Hub.ContributeAlreadyDoneLabel = strings.TrimSpace(c.Hub.ContributeAlreadyDoneLabel)
	}
	if c.Hub.ContributeAlreadyDoneHoldDays != 0 {
		if c.Hub.ContributeAlreadyDoneHoldDays < contributeAlreadyDoneMinDays {
			c.Hub.ContributeAlreadyDoneHoldDays = contributeAlreadyDoneMinDays
		} else if c.Hub.ContributeAlreadyDoneHoldDays > contributeAlreadyDoneMaxDays {
			c.Hub.ContributeAlreadyDoneHoldDays = contributeAlreadyDoneMaxDays
		}
	}
	if c.Hub.ContributeAlreadyDoneUnverifiedHoldDays != 0 {
		if c.Hub.ContributeAlreadyDoneUnverifiedHoldDays < contributeAlreadyDoneMinDays {
			c.Hub.ContributeAlreadyDoneUnverifiedHoldDays = contributeAlreadyDoneMinDays
		} else if c.Hub.ContributeAlreadyDoneUnverifiedHoldDays > contributeAlreadyDoneMaxDays {
			c.Hub.ContributeAlreadyDoneUnverifiedHoldDays = contributeAlreadyDoneMaxDays
		}
	}

	// One-time migration of the old dual label lists into the single list+mode.
	// If a legacy allow list was set (and no new label list/mode has been chosen
	// yet), adopt it as an allow filter. Otherwise the deny list (if any) stands.
	// After migration the allow list is cleared so it isn't re-applied.
	if len(c.Hub.ContributeAllowLabels) > 0 && len(c.Hub.ContributeDenyLabels) == 0 &&
		c.Hub.ContributeLabelsMode == FilterModeDeny {
		c.Hub.ContributeDenyLabels = c.Hub.ContributeAllowLabels
		c.Hub.ContributeLabelsMode = FilterModeAllow
		c.Hub.ContributeAllowLabels = nil
	}

	defaultTierLimits := map[string]TierRate{
		"newcomer":    {MaxPerHour: 3, MaxPerDay: 10, MaxConcurrent: 1},
		"contributor": {MaxPerHour: 10, MaxPerDay: 50, MaxConcurrent: 2},
		"trusted":     {MaxPerHour: 30, MaxPerDay: 200, MaxConcurrent: 5},
		"merger":      {MaxPerHour: 30, MaxPerDay: 200, MaxConcurrent: 5},
		"advisor":     {MaxPerHour: 0, MaxPerDay: 0, MaxConcurrent: 0},
	}
	if c.Hub.TierLimits == nil {
		c.Hub.TierLimits = map[string]TierRate{}
	}
	for tier, limits := range defaultTierLimits {
		if _, ok := c.Hub.TierLimits[tier]; !ok {
			c.Hub.TierLimits[tier] = limits
		}
	}

	if len(c.Governor.Labels.Exempt) == 0 {
		c.Governor.Labels.Exempt = []string{
			"nightly-tests", "LFX", "meta-tracker",
			"auto-qa-tuning-report", "adopters",
			"changes-requested", "waiting-on-author",
		}
	}
	if strings.TrimSpace(c.Governor.Labels.AutoMerge) == "" {
		c.Governor.Labels.AutoMerge = DefaultAutoMergeLabel
	}
	if len(c.Governor.Sensing.GHRatePatterns) == 0 {
		c.Governor.Sensing.GHRatePatterns = []string{
			"API rate limit exceeded",
			"secondary rate limit",
			"403.*rate limit",
			"You have exceeded a secondary rate",
			"retry-after:[[:space:]]*[0-9]",
			"gh: Resource not accessible",
			"abuse detection mechanism",
		}
	}
	if len(c.Governor.Sensing.CLIExcludePatterns) == 0 {
		c.Governor.Sensing.CLIExcludePatterns = []string{
			"You.re out of extra usage",
			"out of extra usage",
			"extra usage.*resets",
			"resets [0-9]+(:[0-9]+)?[aApP][mM]",
		}
	}
	// #4041: hives that saved their config while the pre-#3959 defaults were
	// in effect have that generic list MATERIALIZED as explicit values in
	// their persisted config (Save() marshals the whole struct, defaults
	// included), and "defaults only apply to an empty list" meant the #3959
	// fix could never reach them — a live hosted hive's quality agent flapped
	// on `(?i)copilot auth` for days with restart_count 83. A list that is
	// byte-identical to the old default set expresses no operator intent, so
	// treat it as "default": drop it and let the corrected defaults apply. A
	// list that differs in ANY way is an operator's, and stays verbatim.
	if IsLegacyDefaultLoginPatterns(c.Governor.Sensing.LoginPatterns) {
		log.Printf("[config] migrating login_patterns: persisted list matches the pre-#3959 defaults verbatim — dropping it so the corrected defaults apply (customized lists are never touched)")
		c.Governor.Sensing.LoginPatterns = nil
	}
	if len(c.Governor.Sensing.LoginPatterns) == 0 {
		// Each pattern must match the CLI's own login CHROME, never ordinary
		// English. The login-detector matches these against the agent's PANE —
		// which contains the issue bodies, PR diffs and CI logs the agent is
		// READING — so generic phrases pause an agent for merely discussing an
		// auth error. The previous defaults ("authentication required",
		// "unauthorized.*401", "session expired", "login required", "please
		// log in", "token expired") did exactly that on a live hive: a
		// ci-maintainer reading CI logs full of 401s and a supervisor
		// summarising issues across 39 repos were paused repeatedly, and the
		// two HIGHEST-cadence agents are hit hardest because the detector runs
		// at kick time, so exposure scales with kick frequency. Reproduced on
		// demand by typing "authentication required" into a healthy agent's
		// input box (unsubmitted — just rendered on the pane) and kicking it.
		c.Governor.Sensing.LoginPatterns = append([]string(nil), defaultLoginPatterns...)
	}
	if c.Governor.Sensing.TTLSeconds == 0 {
		c.Governor.Sensing.TTLSeconds = defaultSensingTTLSeconds
	}
	if c.Governor.Sensing.PullbackSeconds == 0 {
		c.Governor.Sensing.PullbackSeconds = defaultSensingPullbackSeconds
	}
	c.migrateDeprecatedHealthSettings()
	c.migrateDeprecatedStrategyLab()
	if c.Governor.Budget.PeriodDays == 0 {
		c.Governor.Budget.PeriodDays = defaultBudgetPeriodDays
	}
	if c.Governor.Budget.CriticalPct == 0 {
		c.Governor.Budget.CriticalPct = defaultBudgetCriticalPct
	}
	c.applyCoinBudgetDefaults()
	// WARN, NEVER REJECT, on the load path (#5508). Three spokes are live
	// right now with below-floor limits. If load REFUSED them they would fail
	// to start on the next restart — converting a starving hive into a dead
	// one, which is strictly worse than the bug being fixed. The operator can
	// only correct the value through a hive that boots.
	//
	// Rejection belongs solely to the dashboard SAVE path, where a human is
	// present to read the message and fix the number. Do not "make validation
	// consistent" by promoting this to an error; the asymmetry is the fix.
	// TestBelowFloorBudgetStillLoads pins it.
	if msg := SuggestBudgetUnitMistake(c.Governor.Budget.TotalTokens); msg != "" {
		log.Printf("WARNING: governor.budget.total_tokens: %s "+
			"— agents will exhaust this budget on their first model call and stop working; "+
			"config loaded unchanged, correct it in the dashboard (Governor → Budget)", msg)
	}
	if c.Governor.Logging.Dir == "" {
		c.Governor.Logging.Dir = c.Data.LogsDir
	}
	if c.Governor.Logging.MaxSizeMB == 0 {
		c.Governor.Logging.MaxSizeMB = defaultLogMaxSizeMB
	}
	if c.Governor.Logging.MaxAgeDays == 0 {
		c.Governor.Logging.MaxAgeDays = defaultLogMaxAgeDays
	}
	if c.Governor.Logging.MaxBackups == 0 {
		c.Governor.Logging.MaxBackups = defaultLogMaxBackups
	}
	if !c.Governor.Logging.Compress {
		c.Governor.Logging.Compress = true
	}
	if c.Governor.Logging.Level == "" {
		c.Governor.Logging.Level = defaultLogLevel
	}
	if c.Governor.Advisory.MaxFindings == 0 {
		c.Governor.Advisory.MaxFindings = defaultAdvisoryMaxFindings
	}
	if c.Governor.Advisory.StalenessDays == 0 {
		c.Governor.Advisory.StalenessDays = defaultAdvisoryStalenessDays
	}
	if c.Governor.Advisory.PRAutoClose == nil {
		on := true
		c.Governor.Advisory.PRAutoClose = &on
	}
	if c.Governor.AutoCloseSuperseded == nil {
		on := true
		c.Governor.AutoCloseSuperseded = &on
	}

	if c.Knowledge.Enabled {
		if c.Knowledge.Engine == "" {
			c.Knowledge.Engine = defaultKnowledgeEngine
		}
		if c.Knowledge.Primer.MaxFacts == 0 {
			c.Knowledge.Primer.MaxFacts = defaultKnowledgeMaxFacts
		}
		if c.Knowledge.Primer.MaxBytes == 0 {
			c.Knowledge.Primer.MaxBytes = defaultKnowledgeMaxBytes
		}
		if c.Knowledge.AdvisorMaxPerKick == 0 {
			c.Knowledge.AdvisorMaxPerKick = DefaultKnowledgeAdvisorMaxPerKick
		}
		if c.Knowledge.Primer.MergeStrategy == "" {
			c.Knowledge.Primer.MergeStrategy = DefaultKnowledgePrimerMergeStrategy
		}
		if len(c.Knowledge.Primer.Priority) == 0 {
			c.Knowledge.Primer.Priority = []string{"regression", "gotcha", "test_scaffold", "pattern", "decision"}
		}
		// Schedule is only defaulted when the curator has been explicitly
		// enabled. Defaulting it unconditionally (the pre-#5430 behaviour) was
		// harmless while nothing read the field, but now that it drives a
		// promotion loop a blanket default would hand every hive a cadence it
		// never asked for. The Enabled gate is the real guard; leaving Schedule
		// empty on disabled hives keeps the config honest about what will run.
		if c.Knowledge.Curator.IsEnabled() && c.Knowledge.Curator.Schedule == "" {
			c.Knowledge.Curator.Schedule = defaultCuratorSchedule
		}
		if c.Knowledge.Curator.AutoPromoteThreshold == 0 {
			c.Knowledge.Curator.AutoPromoteThreshold = defaultPromoteThreshold
		}
		if c.Knowledge.BeadSynthesizer.Schedule == "" {
			c.Knowledge.BeadSynthesizer.Schedule = DefaultBeadSynthSchedule
		}
		if c.Knowledge.BeadSynthesizer.MinConfidence == 0 {
			c.Knowledge.BeadSynthesizer.MinConfidence = DefaultBeadSynthMinConfidence
		}
		if c.Knowledge.BeadSynthesizer.TargetLayer == "" {
			c.Knowledge.BeadSynthesizer.TargetLayer = DefaultBeadSynthTargetLayer
		}
		if c.Knowledge.BeadSynthesizer.MaxFactsPerCycle == 0 {
			c.Knowledge.BeadSynthesizer.MaxFactsPerCycle = DefaultBeadSynthMaxFactsPerCycle
		}
		if c.Knowledge.BeadSynthesizer.MaxAPICallsPerCycle == 0 {
			c.Knowledge.BeadSynthesizer.MaxAPICallsPerCycle = DefaultBeadSynthMaxAPICallsPerCycle
		}
		c.Knowledge.BeadSynthesizer.Publish = c.Knowledge.BeadSynthesizer.Publish.WithDefaults()
		if c.Knowledge.BeadSynthesizer.VaultPath == "" {
			c.Knowledge.BeadSynthesizer.VaultPath = DefaultBeadSynthVaultPath
		}
	}
}

// applyKnownAgentDefaults populates metadata fields for well-known agent names
// when those fields are not explicitly set in YAML. This bridges existing configs.
func applyKnownAgentDefaults(name string, agent *AgentConfig) {
	type knownAgent struct {
		Emoji          string
		Color          string
		Aliases        []string
		LaneKeywords   []string
		DetectKeywords []string
		BeadRole       string
		SortOrder      int
		IncludeRepos   bool
	}

	known := map[string]knownAgent{
		"scanner": {
			Emoji: "🔍", Color: "#3498db", Aliases: []string{"sc"},
			LaneKeywords:   []string{"bug", "triage", "typo", "fix"},
			DetectKeywords: []string{"scanner", "triage", "issue", "bug"},
			BeadRole:       "worker", SortOrder: 20, IncludeRepos: true,
		},
		"ci-maintainer": {
			Emoji: "🔧", Color: "#2ecc71", Aliases: []string{"ci"},
			LaneKeywords:   []string{"workflow-failure", "ci-failure", "nightly", "coverage", "regression", "ga4", "analytics"},
			DetectKeywords: []string{"ci-maintainer", "review", "ci", "coverage", "ga4"},
			BeadRole:       "worker", SortOrder: 30, IncludeRepos: true,
		},
		"architect": {
			Emoji: "🏗", Color: "#9b59b6", Aliases: []string{"ar"},
			LaneKeywords:   []string{"rfc", "architecture", "refactor", "redesign", "migration", "breaking change", "protocol", "api design"},
			DetectKeywords: []string{"architect", "rfc", "refactor"},
			BeadRole:       "worker", SortOrder: 40, IncludeRepos: true,
		},
		"outreach": {
			Emoji: "🌐", Color: "#e67e22", Aliases: []string{"ou"},
			LaneKeywords:   []string{"adopters", "outreach", "community", "engagement"},
			DetectKeywords: []string{"outreach", "adopters", "community"},
			BeadRole:       "worker", SortOrder: 50, IncludeRepos: false,
		},
		"supervisor": {
			Emoji: "👑", Color: "#e74c3c", Aliases: []string{"su"},
			DetectKeywords: []string{"supervisor", "sweep", "monitor"},
			// No repo list: the supervisor has no GitHub access and the
			// AUTHORIZED REPOS block tells its reader to clone and implement
			// (hivecommons/hive#20038).
			BeadRole: "supervisor", SortOrder: 10, IncludeRepos: false,
		},
		"sec-check": {
			Emoji: "🛡", Color: "#1abc9c", Aliases: []string{"se"},
			DetectKeywords: []string{"security", "sec-check", "vulnerability"},
			BeadRole:       "worker", SortOrder: 60, IncludeRepos: true,
		},
		"telemetry": {
			Emoji: "📡", Color: "#00a8cc", Aliases: []string{"tm"},
			LaneKeywords:   []string{"observability", "opentelemetry", "prometheus", "grafana", "tracing", "metrics", "structured-logging", "servicemonitor", "podmonitor"},
			DetectKeywords: []string{"telemetry", "observability", "opentelemetry", "prometheus"},
			BeadRole:       "worker", SortOrder: 65, IncludeRepos: true,
		},
		"operations": {
			Emoji: "🚨", Color: "#d35400", Aliases: []string{"op"},
			LaneKeywords:   []string{"healthz", "readyz", "readiness", "slo-", "sli-", "service-level-objective", "service-level-indicator", "error-budget", "runbook", "incident-response", "rollback", "alerting"},
			DetectKeywords: []string{"operations", "operability", "healthz", "runbook"},
			BeadRole:       "worker", SortOrder: 66, IncludeRepos: true,
		},
		"quality": {
			Emoji: "🧪", Color: "#3498db", Aliases: []string{"te", "qa"},
			LaneKeywords:   []string{"test-gap", "test-strategy", "test-coverage", "test-scaffold", "untested", "missing-tests"},
			DetectKeywords: []string{"quality", "test", "coverage"},
			BeadRole:       "worker", SortOrder: 35, IncludeRepos: true,
		},
		"strategist": {
			Emoji: "🧠", Color: "#f39c12", Aliases: []string{"sg"},
			DetectKeywords: []string{"strategist", "strategy"},
			BeadRole:       "worker", SortOrder: 70, IncludeRepos: true,
		},
		"guide": {
			Emoji: "📖", Color: "#8e44ad", Aliases: []string{"gu"},
			LaneKeywords:   []string{"docs", "documentation", "readme", "guide", "tutorial", "onboarding"},
			DetectKeywords: []string{"guide", "docs", "documentation"},
			BeadRole:       "worker", SortOrder: 45, IncludeRepos: true,
		},
	}

	k, ok := known[name]
	if !ok {
		return
	}

	if agent.Emoji == "" {
		agent.Emoji = k.Emoji
	}
	if agent.Color == "" {
		agent.Color = k.Color
	}
	if len(agent.Aliases) == 0 && len(k.Aliases) > 0 {
		agent.Aliases = k.Aliases
	}
	if len(agent.LaneKeywords) == 0 && len(k.LaneKeywords) > 0 {
		agent.LaneKeywords = k.LaneKeywords
	}
	if len(agent.DetectKeywords) == 0 && len(k.DetectKeywords) > 0 {
		agent.DetectKeywords = k.DetectKeywords
	}
	if agent.BeadRole == "" {
		agent.BeadRole = k.BeadRole
	}
	if agent.SortOrder == 0 {
		agent.SortOrder = k.SortOrder
	}
	if agent.IncludeRepos == nil {
		v := k.IncludeRepos
		agent.IncludeRepos = &v
	}
}

func LaunchCmdDeclaredBackend(cmd string) string {
	bin := LaunchCmdExecutable(cmd)
	if bin == "" {
		return ""
	}
	if bin == "agent-launch.sh" {
		fields := strings.Fields(strings.TrimSpace(cmd))
		i := 0
		for i < len(fields) && strings.Contains(fields[i], "=") && !strings.HasPrefix(fields[i], "-") {
			i++
		}
		for j := i + 1; j < len(fields); j++ {
			if fields[j] == "--backend" && j+1 < len(fields) {
				return fields[j+1]
			}
		}
		return ""
	}
	if IsCLIBackend(bin) || IsInferenceBackend(bin) {
		return bin
	}
	return ""
}

// LaunchCmdExecutable returns the command's first executable basename after
// leading KEY=value environment assignments. Unknown wrappers still have no
// declared backend, but callers that need to block configured gateway names can
// compare this token against GovernorConfig.ResolveGateway.
func LaunchCmdExecutable(cmd string) string {
	fields := strings.Fields(strings.TrimSpace(cmd))
	if len(fields) == 0 {
		return ""
	}
	i := 0
	for i < len(fields) && strings.Contains(fields[i], "=") && !strings.HasPrefix(fields[i], "-") {
		i++
	}
	if i >= len(fields) {
		return ""
	}
	bin := filepath.Base(fields[i])
	return bin
}

func (g GovernorConfig) ValidateLaunchCmdBackend(backend, launchCmd string) error {
	declared := LaunchCmdDeclaredBackend(launchCmd)
	if declared == "" || backend == "" {
		if backend != "" {
			if bin := LaunchCmdExecutable(launchCmd); bin != "" && g.isGatewayName(bin) {
				return fmt.Errorf("backend %q routes through the claude CLI but launch_cmd %q launches gateway %q — clear launch_cmd or point it at claude",
					backend, launchCmd, bin)
			}
		}
		return nil
	}
	if IsCLIBackend(backend) {
		if strings.EqualFold(declared, backend) {
			return nil
		}
		return fmt.Errorf("backend %q contradicts launch_cmd %q (it launches %q): the agent would be launched as %s but health-checked and diagnosed as %s, then relaunched as \"hung\" forever — set backend to %s or fix launch_cmd",
			backend, launchCmd, declared, declared, backend, declared)
	}
	if IsInferenceBackend(backend) || g.isGatewayName(backend) {
		if declared == "claude" {
			return nil
		}
		return fmt.Errorf("backend %q routes through the claude CLI but launch_cmd %q launches %q — clear launch_cmd or point it at claude",
			backend, launchCmd, declared)
	}
	if strings.EqualFold(declared, backend) {
		return nil
	}
	return nil
}

// ReconcileLaunchCmdForBackend returns the launch_cmd an agent should keep
// once its backend is set to backend, and whether that means dropping the
// one it had. backend is the operator-owned field; launch_cmd is derived from
// it (the dashboard fills the default per backend when it is empty), so when
// the two disagree — judged by the same ValidateLaunchCmdBackend gate the
// loader applies — launch_cmd is the stale half and is cleared. A launch_cmd
// that already agrees with the new backend, or has no opinion (an unknown
// wrapper script), is kept untouched.
//
// Every path that changes an agent's backend must call this before
// persisting. The dashboard "switch backend" control did not, and persisted a
// `backend: codex` next to a `launch_cmd: /usr/bin/bob …`; the running
// process kept its in-memory state so nothing failed until the next restart,
// when the loader rejected the config and the hive crash-looped for 18 hours.
func (g GovernorConfig) ReconcileLaunchCmdForBackend(backend, launchCmd string) (string, bool) {
	if strings.TrimSpace(launchCmd) == "" {
		return launchCmd, false
	}
	if g.ValidateLaunchCmdBackend(backend, launchCmd) == nil {
		return launchCmd, false
	}
	return "", true
}

// ClearInvalidInferenceLaunchCmds removes persisted launch_cmd values that
// launch an inference backend or configured gateway binary. Those backends are
// model routes; the process must be the claude CLI.
func (g GovernorConfig) ClearInvalidInferenceLaunchCmds(agents map[string]AgentConfig) []string {
	var cleared []string
	for name, agent := range agents {
		bin := LaunchCmdExecutable(agent.LaunchCmd)
		if bin == "" {
			continue
		}
		if IsInferenceBackend(bin) || g.isGatewayName(bin) {
			agent.LaunchCmd = ""
			agents[name] = agent
			cleared = append(cleared, name)
		}
	}
	sort.Strings(cleared)
	return cleared
}

// agentSourceLabel renders an agent's name for a validation error, naming the
// per-agent overlay file it came from when there is one (#6024).
//
// "agent supervisor" alone is ambiguous: hive.yaml, the ConfigMap seed, the
// dashboard overlay and /data/agent-configs/<name>.yaml all land in the same
// agent map, so an operator reading the crash message has no way to know which
// file to edit - and the overlay directory is the one they are least likely to
// look in. "agent supervisor (from /data/agent-configs/supervisor.yaml)" turns
// an 8-hour hunt into a single edit.
func agentSourceLabel(name, sourceFile string) string {
	if sourceFile == "" {
		return name
	}
	return fmt.Sprintf("%s (from %s)", name, sourceFile)
}

// isGatewayName reports whether backend names a configured model gateway,
// matched case-insensitively to mirror ResolveGateway.
func (g GovernorConfig) isGatewayName(backend string) bool {
	for _, gw := range g.ResolvedGateways() {
		if gw.Name != "" && strings.EqualFold(gw.Name, backend) {
			return true
		}
	}
	return false
}

func (c *Config) validate() error {
	return c.validateWithOptions(ValidateOptions{RequireAgents: true})
}

func (c *Config) validateWithOptions(opts ValidateOptions) error {
	return c.ValidateWithOptions(opts)
}

func validateChannels(agentName string, channels []ChannelConfig) error {
	return ValidateChannels(agentName, channels)
}

// ValidateChannels rejects any channel declaration whose type has no trigger
// runtime. Only ChannelTypeKick is valid: the webhook/discord/schedule/bead
// runtime (pkg/channels) was never wired into the binary and was removed
// (#5591). Accepting those types would silently suppress governor kicks (see
// UsesGovernorKick) with no runtime left to fire the declared trigger,
// leaving the agent permanently dormant. Exported so config writers such as
// the dashboard channels endpoint can fail fast before persisting.
func ValidateChannels(agentName string, channels []ChannelConfig) error {
	for i, ch := range channels {
		if ch.Type != ChannelTypeKick {
			return fmt.Errorf("agent %s: channel[%d]: type %q has no trigger runtime (only %q is supported; the webhook/discord/schedule/bead runtime was removed, see #5591) — declaring it would leave the agent permanently unkicked", agentName, i, ch.Type, ChannelTypeKick)
		}
	}
	return nil
}

func validateTools(agentName string, tools *ToolsConfig) error {
	if tools == nil {
		return nil
	}
	validPresets := map[string]bool{"": true, "advisory": true, "issues-only": true, "issues-prs": true, "full": true}
	if !validPresets[tools.Preset] {
		return fmt.Errorf("agent %s: tools.preset %q is invalid (must be advisory, issues-only, issues-prs, or full)", agentName, tools.Preset)
	}
	validActions := map[string]bool{"allow": true, "deny": true}
	for i, rule := range tools.Rules {
		if rule.Pattern == "" {
			return fmt.Errorf("agent %s: tools.rules[%d]: pattern is required", agentName, i)
		}
		if !validActions[rule.Action] {
			return fmt.Errorf("agent %s: tools.rules[%d]: action must be allow or deny, got %q", agentName, i, rule.Action)
		}
	}
	return nil
}

func validateConnections(agentName string, conns []ConnectionConfig) error {
	validTypes := map[string]bool{"mcp": true, "api": true, "knowledge": true}
	seen := map[string]bool{}
	for i, conn := range conns {
		if conn.Name == "" {
			return fmt.Errorf("agent %s: connections[%d]: name is required", agentName, i)
		}
		if seen[conn.Name] {
			return fmt.Errorf("agent %s: connections[%d]: duplicate name %q", agentName, i, conn.Name)
		}
		seen[conn.Name] = true
		if !validTypes[conn.Type] {
			return fmt.Errorf("agent %s: connections[%d]: invalid type %q (must be mcp, api, or knowledge)", agentName, i, conn.Type)
		}
		if (conn.Type == "mcp" || conn.Type == "api") && conn.URI == "" {
			return fmt.Errorf("agent %s: connections[%d]: %s requires a uri", agentName, i, conn.Type)
		}
		if conn.Auth != nil {
			validAuthTypes := map[string]bool{"env": true, "file": true}
			if !validAuthTypes[conn.Auth.Type] {
				return fmt.Errorf("agent %s: connections[%d]: auth.type must be env or file, got %q", agentName, i, conn.Auth.Type)
			}
			if conn.Auth.Type == "env" && conn.Auth.EnvVar == "" {
				return fmt.Errorf("agent %s: connections[%d]: auth.env_var is required when auth.type is env", agentName, i)
			}
			if conn.Auth.Type == "file" && conn.Auth.File == "" {
				return fmt.Errorf("agent %s: connections[%d]: auth.file is required when auth.type is file", agentName, i)
			}
		}
	}
	return nil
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
			return c.reviewerAutoscaleReplicaCount(agent.Replicas)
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
		if replicas < 1 || replicas > MaxAgentReplicas {
			return fmt.Errorf("agent %s: replicas must be between 1 and %d", name, MaxAgentReplicas)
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
	heads, err := reviewHeadAgentNames(baseAgents)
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
	for name, agent := range baseAgents {
		if n := normalizeReplicaCount(agent.Replicas); n < 1 || n > MaxAgentReplicas {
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
	var node yaml.Node
	if err := node.Encode(out); err != nil {
		return nil, err
	}
	root := mappingNode(&node)
	if root == nil {
		return out, nil
	}
	if c.Governor.mergeTrainStallWarnSet && c.Governor.MergeTrainStallWarnS == 0 {
		if governor := mappingValueNode(root, "governor"); governor != nil {
			governor.Content = append(governor.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "merge_train_stall_warn_s"},
				&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "0"})
		}
	}
	agents := mappingValueNode(root, "agents")
	if agents == nil {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "agents"}, &yaml.Node{Kind: yaml.MappingNode})
		agents = root.Content[len(root.Content)-1]
	}
	if c.AgentsGitHubAPIHourlyCapSet && agents.Kind == yaml.MappingNode {
		agents.Content = append([]*yaml.Node{
			{Kind: yaml.ScalarNode, Value: "github_api_hourly_cap"},
			{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(c.AgentsGitHubAPIHourlyCap)},
		}, agents.Content...)
	}
	if !c.AgentsSessionRecycle.IsZero() && agents.Kind == yaml.MappingNode {
		var recycleNode yaml.Node
		if err := recycleNode.Encode(c.AgentsSessionRecycle); err != nil {
			return nil, err
		}
		agents.Content = append(agents.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "session_recycle"},
			&recycleNode)
	}
	if !c.AgentsCLIMemory.IsZero() && agents.Kind == yaml.MappingNode {
		var memNode yaml.Node
		if err := memNode.Encode(c.AgentsCLIMemory); err != nil {
			return nil, err
		}
		agents.Content = append(agents.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: "cli_memory"},
			&memNode)
	}
	return &node, nil
}

// EnabledAgents returns the enabled agents with fleet-level defaults that
// the agent manager needs resolved onto each definition: an agent without
// its own session_recycle block carries the agents.session_recycle value
// (#14842), likewise agents.cli_memory (hivecommons/hive#17032), so the
// manager never has to reach back into Config.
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

// validateSaveGuard checks that essential fields are present before allowing
// a config write. This prevents docker compose down -v (or similar) from
// causing Save() to overwrite hive.yaml with an empty/minimal config that
// would crash-loop on next startup.
func (c *Config) validateSaveGuard() error {
	if c.Project.Org == "" {
		log.Printf("WARNING: config.Save() blocked — project.org is empty, would corrupt hive.yaml")
		return fmt.Errorf("project.org is empty")
	}
	// Zero agents is a legitimate state when the operator deliberately deleted
	// them all: #2361's tombstones (RemovedAgents) are the durable record of
	// that intent. Blocking the save here would make the last deletion
	// unpersistable — the in-memory roster empties, the write is refused, and
	// the next reload restores the agents from the seed, silently undoing the
	// operator's action. That is precisely the "they always come back" bug
	// #2361 fixed, reintroduced through the save path.
	//
	// An empty roster with NO tombstones is still refused: that is the
	// truncated/uninitialised case this guard exists to catch. The two states
	// are distinguishable, so distinguish them rather than rejecting both.
	if len(c.Agents) == 0 && len(c.RemovedAgents) == 0 {
		log.Printf("WARNING: config.Save() blocked — no agents configured and no tombstones, would corrupt hive.yaml")
		return fmt.Errorf("no agents configured")
	}
	// The loader drops an agent with a reserved name, so persisting one would
	// silently lose it at the next boot.
	for name := range c.Agents {
		if err := ValidateAgentNameNotReserved(name); err != nil {
			log.Printf("WARNING: config.Save() blocked — %v", err)
			return err
		}
	}
	// A backend/launch_cmd contradiction written here is a config the loader
	// will reject on the next boot. Refuse it now, while the caller can still
	// report the error, instead of persisting a crash-loop.
	if err := c.ValidateAgentLaunchCmds(); err != nil {
		log.Printf("WARNING: config.Save() blocked — %v", err)
		return err
	}
	return nil
}

// ValidateAgentLaunchCmds runs the backend/launch_cmd gate over every agent.
// It is the write-side twin of the loader's check: the dashboard's
// persistence paths (Save, SaveAgentFile) call it so a contradiction is
// refused at save time rather than discovered as a fatal error at boot.
func (c *Config) ValidateAgentLaunchCmds() error {
	names := make([]string, 0, len(c.Agents))
	for name := range c.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		agent := c.Agents[name]
		if err := c.Governor.ValidateLaunchCmdBackend(agent.Backend, agent.LaunchCmd); err != nil {
			return fmt.Errorf("agent %s: %w", agentSourceLabel(name, agent.SourceFile()), err)
		}
	}
	return nil
}

// Save marshals the current config back to its source YAML file using an
// inode-preserving write (open → truncate → write → sync). This is critical
// for Docker bind-mounted files: an atomic rename (temp + rename) replaces
// the inode, which silently breaks the bind mount — the host file is never
// updated, so changes are lost on container restart.
//
// As a safety measure, Save refuses to write if essential fields are missing
// (project.org, at least one agent). This prevents an empty or minimal config
// from overwriting the bind-mounted hive.yaml — a scenario that causes
// crash-loops on the next startup ("project.org is required").
func (c *Config) Save() error {
	saveMu.Lock()
	defer saveMu.Unlock()
	return c.saveLocked()
}

// SetAgentPausedAndSave atomically updates one agent's Paused field and
// persists the config, all under saveMu. This is the pause-callback path
// (AgentMgr.Pause/Resume). Doing the c.Agents read-modify-write and the Save
// under the SAME lock as every other saver eliminates both the map-mutation
// race (two goroutines writing c.Agents) and the file-level lost-write race.
// Returns whether a change was made (false when already at the target state).
//
// A resume also clears `paused: true` from the agent's per-agent file
// (/data/agent-configs/<name>.yaml). That file is the higher layer and its
// pause is carried over every other layer at load, so leaving it set made a
// resume last only until the next restart: the agent came back paused as
// "persisted pause state" with no visible cause (hivecommons/hive#20628).
// The file is cleared even when the in-memory flag is already false, so a
// stale file pause is repaired by the next resume.
func (c *Config) SetAgentPausedAndSave(name string, paused bool) (bool, error) {
	saveMu.Lock()
	defer saveMu.Unlock()
	ac, ok := c.Agents[name]
	if !ok {
		return false, nil
	}
	var fileErr error
	if !paused && ac.ReplicaOf == "" {
		fileErr = c.clearAgentFilePauseLocked(name)
	}
	if ac.Paused == paused {
		return false, fileErr
	}
	ac.Paused = paused
	c.Agents[name] = ac
	return true, errors.Join(fileErr, c.saveLocked())
}

// ClearAgentFilePauseFor clears a `paused: true` from name's per-agent file
// without changing the in-memory pause, under saveMu. It is the dashboard's
// repair path for a resume of an agent that is already running: Resume is
// not called then, but a stale file pause would still re-pause the agent at
// the next restart (hivecommons/hive#20628).
func (c *Config) ClearAgentFilePauseFor(name string) error {
	saveMu.Lock()
	defer saveMu.Unlock()
	if ac, ok := c.Agents[name]; !ok || ac.ReplicaOf != "" {
		return nil
	}
	return c.clearAgentFilePauseLocked(name)
}

// recordAgentFilePause notes that name is held paused by its per-agent file,
// for AgentFilePauses. A tombstoned or unknown agent is not recorded.
func (c *Config) recordAgentFilePause(name string) {
	if _, ok := c.Agents[name]; !ok || c.IsAgentRemoved(name) || c.Data.AgentsDir == "" {
		return
	}
	if c.AgentFilePauses == nil {
		c.AgentFilePauses = map[string]string{}
	}
	c.AgentFilePauses[name] = filepath.Join(c.Data.AgentsDir, name+".yaml")
}

// clearAgentFilePauseLocked clears a `paused: true` from name's per-agent
// file, if the config has an agents dir and the file sets one. Caller holds
// saveMu.
func (c *Config) clearAgentFilePauseLocked(name string) error {
	dir := c.Data.AgentsDir
	if dir == "" {
		return nil
	}
	cleared, err := ClearAgentFilePause(dir, name)
	if err != nil {
		return fmt.Errorf("clearing paused in per-agent file for %s: %w", name, err)
	}
	if cleared {
		delete(c.AgentFilePauses, name)
		log.Printf("[config] resume of agent %s cleared paused: true from %s", name, filepath.Join(dir, name+".yaml"))
	}
	return nil
}

// ReconcilePausedAndSave sets each named agent's Paused field to the given
// live value and persists, all under saveMu. This is the async PersistFunc
// path (persistState): it carries the authoritative live paused set from the
// agent manager, so its write is a correcting one rather than a stale snapshot
// that could clobber a concurrent pause. Serializing it with SetAgentPausedAndSave
// under saveMu is what closes the race that dropped pauses when many agents
// were paused in quick succession.
func (c *Config) ReconcilePausedAndSave(livePaused map[string]bool) error {
	saveMu.Lock()
	defer saveMu.Unlock()
	for name, paused := range livePaused {
		if ac, ok := c.Agents[name]; ok && ac.Paused != paused {
			ac.Paused = paused
			c.Agents[name] = ac
		}
	}
	return c.saveLocked()
}

// saveLocked performs the actual marshal-and-write. Callers MUST hold saveMu.
func (c *Config) saveLocked() error {
	if c.SourcePath == "" {
		return fmt.Errorf("config has no source path")
	}
	if err := c.validateSaveGuard(); err != nil {
		return fmt.Errorf("refusing to save invalid config: %w", err)
	}
	data, err := yaml.Marshal(c.redactedForPersist())
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	// hivecommons/hive#19561: a layer file someone else rewrote since this
	// config last loaded or saved it holds an edit memory does not have yet.
	// Writing now would revert it, so write nothing and let the reload win.
	if err := c.refuseSaveIfChangedLocked(); err != nil {
		return err
	}

	saveSeq.Add(1)
	notifySaveObserver()

	// Write the dashboard overlay before touching the watched primary config.
	// The fsnotify watcher reloads from LoadWithDashboardOverlay(c.SourcePath)
	// after the primary write has been quiet for debounceDelay. On slow PVCs,
	// writing the overlay last allowed that reload to see the previous overlay
	// and resurrect old whole-agent entries (kick_template/mode/model) over the
	// freshly reconciled in-memory config. Installing the atomic overlay first
	// means any reload triggered by the primary write observes the same agent
	// layer this Save is about to persist.
	// The overlay records the hash of the config file content this save
	// writes, so a later load can tell an edit of the config file from a
	// boot-time copy of the same content (hivecommons/hive#20066).
	dataSum := sumBytes(data)
	overlayErr := c.saveDashboardOverlayFor(&dataSum)

	// Replace the primary config atomically (temp file + fsync + rename onto
	// the resolved target) — see writeFileAtomic for why that is safe on the
	// #17468 symlink and still works on single-file Docker bind mounts.
	//
	// #17862: the previous O_WRONLY|O_TRUNC in-place write could be killed
	// between truncate and write (liveness probe on a crash-looping hive),
	// leaving a 0-byte runtime config that the entrypoint skipped in favour
	// of a months-stale hive.yaml.bak. Pinned by TestSaveSurvivesKillMidWrite.
	//
	// #3961: a source-path failure must NOT abort the save. On deployments
	// that mount the config read-only (a ConfigMap mounted straight at
	// /etc/hive/hive.yaml — the issue's k3s case), this write can NEVER
	// succeed, and returning here would skip the remaining durable layer.
	// The dashboard overlay has already been attempted so a watcher reload
	// cannot beat it; the PVC runtime config is still written below. Together
	// those are the layers that survive a pod restart (runtime is the K8s
	// recovery copy and Docker/LXC boot input; the dashboard overlay is the
	// K8s first-boot/reprovision merge input). Record the source failure, keep
	// writing the runtime layer, and report success iff the state will actually
	// survive a restart.
	//
	// The process write is recorded before the write so the watcher, which
	// may see the rename before this returns, knows it for our own.
	recordProcessWrite(c.SourcePath, dataSum)
	var srcErr error
	if err := writeFileAtomic(c.SourcePath, data, sourceConfigMode(c.SourcePath)); err != nil {
		srcErr = fmt.Errorf("writing config: %w", err)
	} else {
		c.recordLayerSum(c.SourcePath, dataSum)
	}

	// Persist the runtime config to the PVC. In K8s this is the boot input
	// after first boot (#2392): the entrypoint boots from it and the seed +
	// overlay merge runs only when it is absent. On hosted spokes
	// SourcePath already links to it (#17468), so this write is the same
	// file a second time; it still matters on the restart right after
	// first boot and on legacy-.bak-only spokes, where the config path is
	// a plain copy. In Docker/LXC it IS the boot-time source of truth,
	// since there is no ConfigMap and no overlay there. The entrypoint
	// decides which applies.
	//
	// Always written under the new name. The legacy file is never written,
	// renamed or removed here — see RuntimeConfigFileLegacy.
	runtimePath := RuntimeConfigFile
	var runtimeErr error
	// 0600, not 0644: the marshaled config carries dashboard.auth_token (and
	// github.token in PAT mode), and /data is world-traversable on hive
	// hosts, so a group/world-readable runtime config hands the dashboard
	// owner credential to every unprivileged agent user (#5331).
	recordProcessWrite(runtimePath, dataSum)
	if guardLivePVCPathUnderTest(runtimePath, defaultRuntimeConfigFile, "RuntimeConfigFile") {
		// Not written, so not persisted: keep the primary-path error visible.
		runtimeErr = errLivePVCPathGuarded
	} else if err := writeFileAtomic(runtimePath, data, 0o600); err != nil {
		// Common cause: init container created the file as root, runtime user
		// can't overwrite. Remove and retry so runtime state is not silently lost.
		_ = os.Remove(runtimePath) // best-effort; the retry's own error is what's recorded below
		if retryErr := writeFileAtomic(runtimePath, data, 0o600); retryErr != nil {
			runtimeErr = retryErr
			log.Printf("[config] warning: failed to write PVC runtime config to %s (even after remove): %v", runtimePath, retryErr)
		} else {
			log.Printf("[config] PVC runtime config written to %s (recovered from permission error)", runtimePath)
		}
	} else {
		log.Printf("[config] PVC runtime config written to %s", runtimePath)
	}

	if srcErr == nil {
		return nil
	}
	// The primary config path failed — a read-only mount, not a transient
	// error, in every observed case. When the boot-durable layers were both
	// written (the overlay write is a no-op outside Kubernetes), the state
	// WILL survive a restart, so this save has done its job: say so once per
	// failure mode instead of letting every caller raise a false
	// "will be lost on restart" alert on every save.
	if runtimeErr == nil && overlayErr == nil {
		log.Printf("[config] primary config path %s is not writable (%v) — state persisted to the PVC layers instead and will survive restarts (see RuntimeConfigFile)", c.SourcePath, srcErr)
		return nil
	}
	return srcErr
}

// sourceConfigMode returns the mode Save should give the primary config
// path: the existing file's permission bits when it exists (an operator may
// have tightened them), else the historical 0644 default.
func sourceConfigMode(path string) os.FileMode {
	if fi, err := os.Stat(path); err == nil {
		return fi.Mode().Perm()
	}
	return 0o644
}

// RuntimeConfigFile is where Save() persists the full runtime config on the
// PVC. Its role differs by environment, which is exactly why the old
// hive.yaml.bak name was misleading enough to cost debugging time:
//
//   - Kubernetes: the boot INPUT after first boot. The entrypoint boots from
//     it when present (no seed merge); only with none does it merge the
//     overlay over the ConfigMap seed, and writes the result here.
//   - Docker/LXC: a live boot INPUT and the source of truth. There is no
//     ConfigMap and no overlay, so the entrypoint restores this file over
//     the config path on every boot. It is the only reason a dashboard save
//     survives a container recreation — see saveDashboardOverlay, which
//     early-returns outside Kubernetes for that reason.
//
// ".runtime" is accurate for both; ".bak" implied "the restorable backup",
// which understated that it is the boot input in both environments.
// A package var (not const) only so tests can point it at a temp dir; it
// never changes at runtime in production (same convention as
// DashboardOverlayFile below).
var RuntimeConfigFile = defaultRuntimeConfigFile

const defaultRuntimeConfigFile = "/data/hive.yaml.runtime"

// RuntimeConfigFileLegacy is the pre-rename name of RuntimeConfigFile.
//
// It is READ as a fallback and never written by Save: ~51 live hives carry
// only this file, and on Docker/LXC it is the single copy of their live
// configuration. Readers prefer RuntimeConfigFile and fall back to this one.
// The entrypoint refreshes it from a good RuntimeConfigFile on every clean
// boot (#17862) — a fallback frozen at the Aug 2026 rename booted a
// months-old level/roster when a kill mid-save truncated the runtime file.
//
// Removable one release after every live hive has written the new name.
const RuntimeConfigFileLegacy = "/data/hive.yaml.bak"

// ResolvedConfigPath is path with symlinks resolved, or path itself when it
// cannot be resolved. On hosted spokes /etc/hive/hive.yaml links to
// RuntimeConfigFile (#17468), so this names the file a boot actually read.
func ResolvedConfigPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// PersistedConfigPath names the file whose content survives a restart and is
// the next boot's input — the one an operator must edit. That is
// RuntimeConfigFile whenever the hive has one (every container deployment
// after its first boot), else the legacy name the entrypoint falls back to;
// otherwise the loaded config path, resolved, is the only copy (a bare binary
// on a host).
func PersistedConfigPath(sourcePath string) string {
	for _, p := range []string{RuntimeConfigFile, RuntimeConfigFileLegacy} {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
			return p
		}
	}
	return ResolvedConfigPath(sourcePath)
}

// DashboardOverlayFile is where Save() persists a secret-free copy of the
// dashboard-edited config on the PVC in Kubernetes mode. Before #2402 the
// copy-config init container re-seeded /etc/hive/hive.yaml from the
// ConfigMap on every pod boot, so without this overlay every dashboard save
// (LiteLLM endpoint, notifications, agent tweaks, ...) silently vanished on
// the next restart or upgrade. Since #2402 the runtime config is the boot
// input once it exists (and since #17468 the config path links to it), so
// the overlay is consumed only on a boot with no runtime config — first
// boot or a reprovision onto a fresh PVC — where the entrypoint merges it
// over the ConfigMap seed; the ConfigMap stays authoritative there for the
// hub/admin-managed keys (acmm_level, hub.is_public).
//
// A package var (not const) only so tests can point it at a temp dir; it
// never changes at runtime in production.
var DashboardOverlayFile = defaultDashboardOverlayFile

const defaultDashboardOverlayFile = "/data/hive.yaml.dashboard"

// guardLivePVCPathUnderTest reports whether a Save running inside a `go test`
// binary would write to the PRODUCTION PVC path (the package var still holds
// its default) and must therefore skip it. On a CI runner /data does not
// exist and the write fails harmlessly; on a hive host it exists and is
// writable, so a test config (org "testorg", github.app_id 0, a t.TempDir
// agents_dir) lands in the live hive's runtime config and dashboard overlay
// and is what the hive boots from on its next restart. That is exactly what
// happened when a live hive pod ran the test suite inside r05x:
// the hive came back as testorg/testrepo with its GitHub App wiped. Tests
// that exercise these files redirect the var to a temp dir, which disables
// the guard for them.
var errLivePVCPathGuarded = errors.New("live PVC config path not written from a test binary")

func guardLivePVCPathUnderTest(current, production, label string) bool {
	if !testing.Testing() || current != production {
		return false
	}
	log.Printf("[config] test binary: refusing to write the live %s at %s — point config.%s at a temp dir to exercise it", label, current, label)
	return true
}

// DefaultAgentOverlayDir is the directory Load falls back to for per-agent
// overlay files (<agent>.yaml) when data.agents_dir is not set in the config.
// On a live hive host it holds the real roster, which Load merges over
// whatever the caller passed in — so tests that exercise Load with fixture
// YAML must not see it.
//
// A package var (not const) only so tests can point it at a temp dir; it
// never changes at runtime in production (same convention as
// RuntimeConfigFile and DashboardOverlayFile above).
var DefaultAgentOverlayDir = "/data/agent-configs"

// saTokenFile is the Kubernetes serviceaccount token path IsKubernetesPod
// probes. It is a var (not a const) only so tests can point it at a
// non-existent path and stay hermetic on hosts that really are pods;
// production always uses the fixed in-cluster path.
var saTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// SetSATokenFileForTest points IsKubernetesPod's serviceaccount-token probe
// at path and returns a restore func. Out-of-package tests that need the
// non-Kubernetes branch call this with a non-existent path (alongside
// clearing KUBERNETES_SERVICE_HOST) so they stay hermetic on hosts that
// really are pods — in-cluster CI runners and dev hives.
func SetSATokenFileForTest(path string) func() {
	orig := saTokenFile
	saTokenFile = path
	return func() { saTokenFile = orig }
}

// IsKubernetesPod reports whether the process is running inside a
// Kubernetes pod (mirrors the entrypoint's IS_KUBERNETES detection).
func IsKubernetesPod() bool {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true
	}
	_, err := os.Stat(saTokenFile)
	return err == nil
}

// saveDashboardOverlay writes the secret-free PVC overlay in Kubernetes
// mode. Failures are logged, never fatal — but they ARE returned (#3961):
// when the primary config path is unwritable (read-only ConfigMap mount)
// the overlay and the runtime config are the only layers that survive a pod
// restart, so saveLocked needs to know whether this write landed before it
// can report the save as durable. Outside Kubernetes it returns nil (the
// overlay is not part of the boot path there).
//
// The write MUST be atomic (temp file + rename), unlike saveLocked()'s
// inode-preserving write to the bind-mounted primary config. DashboardOverlayFile
// lives on the PVC (not a bind mount), so rename is safe here, and it is the
// only way to avoid a truncated/partial overlay if the pod is killed mid-write
// (a redeploy sends SIGTERM/SIGKILL at an arbitrary instant). A truncate-in-place
// write (os.WriteFile) can leave the file cut off partway through — GitHubConfig
// marshals AFTER Agents/Project in the Config struct field order (see the
// struct tags above), so a truncated overlay can silently keep valid
// project/agents blocks while losing app_id/installation_id/key_file entirely.
// The entrypoint's merge script only sanity-checks project.org and agents
// before trusting the overlay wholesale, so that truncated-but-plausible file
// would pass the guard and revert a dashboard-installed GitHub App to the
// placeholder ConfigMap seed on the next restart — exactly the durability bug
// this atomic write prevents.
func (c *Config) saveDashboardOverlay() error {
	return c.saveDashboardOverlayFor(nil)
}

// saveDashboardOverlayFor is saveDashboardOverlay with the hash of the config
// file content written by the same save. When base is set, the overlay's
// first line records it (overlayBaseHeader), and the next load lets the
// overlay's blocks win only while the config file still has that content
// (hivecommons/hive#20066). A nil base writes no header, so the next load
// keeps the config file's blocks.
func (c *Config) saveDashboardOverlayFor(base *contentSum) error {
	if !IsKubernetesPod() {
		// Docker/LXC mode: RuntimeConfigFile is already the boot-time
		// source of truth there, so dashboard saves persist without an
		// overlay.
		return nil
	}
	if guardLivePVCPathUnderTest(DashboardOverlayFile, defaultDashboardOverlayFile, "DashboardOverlayFile") {
		return errLivePVCPathGuarded
	}
	// #19740: an overlay that was not valid YAML when this config loaded it
	// is an operator's edit in progress. Overwriting it would erase that edit
	// silently, so leave it until it is fixed (the fix changes its content,
	// the #19561 guard then reloads it). The runtime config still carries
	// this save, and it is the boot input whenever it exists.
	if c.overlayKeptWhole() {
		// The overlay's header goes stale while it is held, because this
		// save still writes the config file. Remember the content so the
		// load after the operator's fix still treats the overlay as the
		// latest edit (hivecommons/hive#20066).
		if base != nil {
			recordOverlayHeldWrite(*base)
		}
		if data, rerr := os.ReadFile(DashboardOverlayFile); rerr == nil {
			logOverlayOnce("file-save", data, "[config] WARNING: dashboard overlay %s is not valid YAML; this save leaves it as it is (fix or remove the file to let saves update it)", DashboardOverlayFile)
		}
		return nil
	}
	data, err := c.dashboardOverlayBytes()
	if err != nil {
		log.Printf("[config] warning: failed to marshal dashboard overlay: %v", err)
		return err
	}
	if base != nil {
		data = append(overlayBaseHeader(*base), data...)
	}
	tmpPath := DashboardOverlayFile + ".tmp"
	// 0600, not 0644: dashboardOverlayBytes only folds the dashboard auth
	// token back to its env form when it matches a bootstrap env var — a
	// dashboard-minted token is persisted verbatim, so the overlay is not
	// reliably secret-free (#5331).
	const overlayFileMode = 0o600
	f, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, overlayFileMode)
	if err != nil {
		log.Printf("[config] warning: failed to open dashboard overlay temp file %s (dashboard saves will not survive pod restarts): %v", tmpPath, err)
		return err
	}
	// OpenFile's mode only applies on create; a leftover 0644 tmp file from a
	// crash before this fix would otherwise carry its old bits through the
	// rename. Best-effort: the rename below installs whatever mode f has.
	_ = f.Chmod(overlayFileMode)
	if _, err := f.Write(data); err != nil {
		_ = f.Close() // best-effort cleanup; the write error is what's returned
		log.Printf("[config] warning: failed to write dashboard overlay temp file %s (dashboard saves will not survive pod restarts): %v", tmpPath, err)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close() // best-effort cleanup; the sync error is what's returned
		log.Printf("[config] warning: failed to fsync dashboard overlay temp file %s (dashboard saves will not survive pod restarts): %v", tmpPath, err)
		return err
	}
	if err := f.Close(); err != nil {
		log.Printf("[config] warning: failed to close dashboard overlay temp file %s (dashboard saves will not survive pod restarts): %v", tmpPath, err)
		return err
	}
	overlaySum := sumBytes(data)
	recordProcessWrite(DashboardOverlayFile, overlaySum)
	if err := os.Rename(tmpPath, DashboardOverlayFile); err != nil {
		log.Printf("[config] warning: failed to rename dashboard overlay into place %s (dashboard saves will not survive pod restarts): %v", DashboardOverlayFile, err)
		return err
	}
	c.recordLayerSum(DashboardOverlayFile, overlaySum)
	clearOverlayHeldWrites()
	log.Printf("[config] dashboard overlay written to %s (merged over the ConfigMap seed at next boot)", DashboardOverlayFile)
	return nil
}

// dashboardOverlayBytes marshals the config with env-derived secret VALUES
// collapsed back to their env-var forms, so the PVC overlay stays
// secret-free. Load() re-expands ${VAR} references and applyBootstrapEnv
// re-fills the dashboard auth token from the pod env, so nothing is lost.
func (c *Config) dashboardOverlayBytes() ([]byte, error) {
	// Shallow copy: top-level fields are struct values, so mutating the
	// copy's GitHub/Dashboard sections leaves the live config untouched
	// (the shared Agents map is not modified).
	cp := *c
	if tok := os.Getenv("HIVE_GITHUB_TOKEN"); tok != "" && cp.GitHub.Token == tok {
		cp.GitHub.Token = "${HIVE_GITHUB_TOKEN}"
	}
	for _, env := range []string{"DASHBOARD_AUTH_TOKEN", "HIVE_DASHBOARD_TOKEN"} {
		if v := os.Getenv(env); v != "" && cp.Dashboard.AuthToken == v {
			cp.Dashboard.AuthToken = ""
			break
		}
	}
	if cp.Dashboard.AuthToken != "" {
		if v := readDashboardAuthTokenFile(); v != "" && cp.Dashboard.AuthToken == v {
			cp.Dashboard.AuthToken = ""
		}
	}
	cp = *cp.redactedForPersist()
	data, err := yaml.Marshal(&cp)
	if err != nil || c.overlayCarry == nil {
		return data, err
	}
	// #19740: blocks the overlay carried that this config could not load
	// (unknown keys, values that do not parse) go back in as written.
	return spliceOverlayBlocks(data, c.overlayCarry.preserved)
}

func (c *Config) redactedForPersist() *Config {
	if c == nil {
		return nil
	}
	cp := *c
	cp.OTel.Headers = envRedactedHeaders(cp.OTel.Headers)
	cp.Tracing.Headers = envRedactedHeaders(cp.Tracing.Headers)
	// Work-source credentials are persisted verbatim. The dashboard PUT stores
	// the operator's literal `${LINEAR_API_KEY}` reference (API saves are not
	// env-expanded) and worksource.FromConfig resolves it at the point of use,
	// so the reference round-trips through the overlay unchanged. Do NOT try
	// to "fold" a value back into ${VAR} by scanning the environment: any env
	// value that is a substring of the key (CI's ACCEPT_EULA=Y rewrote the
	// trailing Y of the literal reference) corrupts it.
	// #4041: never write the built-in login-pattern defaults as explicit
	// values. applyDefaults fills LoginPatterns on load, so by save time the
	// in-memory list always LOOKS explicit; marshaling it pins today's
	// defaults into the persisted config, where "defaults only apply to an
	// empty list" freezes them forever — exactly how every pre-#3959 hive
	// ended up stuck with the false-positive-prone generic list. A list equal
	// to the current defaults expresses no operator intent: persist it as
	// absent so future default fixes reach existing hives. An operator-
	// customized list differs from the defaults and is persisted verbatim.
	if stringSlicesEqual(cp.Governor.Sensing.LoginPatterns, defaultLoginPatterns) {
		cp.Governor.Sensing.LoginPatterns = nil
	}
	// hivecommons/hive#18159: a reference repo derived from an accepted
	// request issue lives in memory only. yaml:"-" hides its provenance, but
	// the entry itself would still marshal as a plain repo and outlive the
	// grant in the overlay or runtime config (#18137), so the derived entries
	// are dropped from the persisted copy here, on every save path.
	cp.Project.ReferenceRepos = HandWrittenReferenceRepos(cp.Project.ReferenceRepos)
	// hivecommons/hive#18214: the PAT is the one credential VALUE this file
	// carries (every other secret is a path). With a keystore provider active
	// it is persisted as an envelope string; the YAML shape is unchanged and
	// openPersistedSecrets reverses it on load. In legacy mode the value is
	// written as before.
	if sealed, err := keystore.SealActive(context.Background(), cp.GitHub.Token, githubTokenAAD); err == nil {
		cp.GitHub.Token = sealed
	} else {
		log.Printf("[config] warning: github.token could not be sealed for persistence; it is written as it was: %v", err)
	}
	return &cp
}

// GitHubTokenSealable reports whether Save would persist token as a
// keystore envelope rather than plaintext: a provider is active and sealing
// succeeds. False means the value would be written as it is (legacy mode, or
// a seal failure), so the caller can protect the file that carries it
// (hivecommons/hive#19633).
func GitHubTokenSealable(token string) bool {
	if token == "" {
		return false
	}
	sealed, err := keystore.SealActive(context.Background(), token, githubTokenAAD)
	return err == nil && sealed != token
}

// githubTokenAAD binds the persisted github.token envelope to its slot, so an
// envelope lifted from a secret file cannot be pasted in as the PAT.
var githubTokenAAD = []byte("config:github.token")

// openPersistedSecrets reverses redactedForPersist's sealing after the YAML
// is parsed: a github.token envelope is opened with the active provider; a
// plaintext value (a hand-written config, or one saved in legacy mode) is left
// as is. An envelope this process cannot open is a load error naming the cure
// rather than a silently empty token, because an empty PAT would make a PAT
// hive fail every GitHub call with a far less actionable 401.
func (c *Config) openPersistedSecrets() error {
	token, _, _, err := keystore.OpenActive(context.Background(), c.GitHub.Token, githubTokenAAD)
	if err != nil {
		return fmt.Errorf("github.token is sealed at rest and cannot be opened with the current keystore (%w); "+
			"set %s to the key material it was sealed with, or %s=none only if the value is to be re-entered",
			err, keystore.EnvSecretsKeyPrevious, keystore.EnvProviderName)
	}
	c.GitHub.Token = token
	return nil
}

func mergeOTelOverride(base, override OTelConfig) OTelConfig {
	merged := base
	if override.Enabled {
		merged.Enabled = true
	}
	if override.Endpoint != "" {
		merged.Endpoint = override.Endpoint
	}
	if len(override.Headers) > 0 {
		merged.Headers = override.Headers
	}
	if override.ServiceName != "" {
		merged.ServiceName = override.ServiceName
	}
	if override.Insecure {
		merged.Insecure = true
	}
	if override.SampleRatio != 0 {
		merged.SampleRatio = override.SampleRatio
	}
	return merged
}

func envRedactedHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return headers
	}
	out := make(map[string]string, len(headers))
	for k, value := range headers {
		out[k] = redactEnvExpandedValue(value)
	}
	return out
}

func redactEnvExpandedValue(value string) string {
	type envValue struct {
		name  string
		value string
	}
	values := make([]envValue, 0)
	for _, pair := range os.Environ() {
		name, val, ok := strings.Cut(pair, "=")
		if !ok || val == "" {
			continue
		}
		values = append(values, envValue{name: name, value: val})
	}
	sort.SliceStable(values, func(i, j int) bool {
		return len(values[i].value) > len(values[j].value)
	})

	redacted := value
	for _, item := range values {
		redacted = strings.ReplaceAll(redacted, item.value, "${"+item.name+"}")
	}
	return redacted
}

// MatchesAny returns true if text matches any pattern in the list.
func MatchesAny(text string, patterns []string) bool {
	for _, p := range patterns {
		if WildcardMatch(text, p) {
			return true
		}
	}
	return false
}

// Contribute filter modes for title/author/label gating.
const (
	// FilterModeDeny (the default) skips items that MATCH the list; everything
	// else passes.
	FilterModeDeny = "deny"
	// FilterModeAllow passes ONLY items that MATCH the list; everything else is
	// skipped. An EMPTY allow list is treated as "filter off" (see
	// FilterPasses) so a half-configured allow filter never silently blocks
	// every item.
	FilterModeAllow = "allow"
)

// NormalizeFilterMode returns a valid mode, defaulting to deny for empty/unknown
// values (backward compatible: existing config has no mode field, and its lists
// were always deny lists).
func NormalizeFilterMode(mode string) string {
	if mode == FilterModeAllow {
		return FilterModeAllow
	}
	return FilterModeDeny
}

// FilterPasses reports whether a single value (an issue/PR title, author, or one
// of its labels) passes a mode+list filter.
//
//   - deny  mode: pass unless value matches the list.
//   - allow mode: pass only if value matches the list; BUT an empty allow list
//     means "not configured" → pass (never block everything on an empty list).
//
// Patterns use the same wildcard/regex syntax as MatchesAny.
func FilterPasses(value string, list []string, mode string) bool {
	switch NormalizeFilterMode(mode) {
	case FilterModeAllow:
		if len(list) == 0 {
			return true // allow filter not configured → don't gate
		}
		return MatchesAny(value, list)
	default: // deny
		return !MatchesAny(value, list)
	}
}

// LabelsFilterPasses applies a label filter across ALL of an item's labels.
//
//   - deny  mode: pass unless ANY label matches the deny list.
//   - allow mode: pass only if AT LEAST ONE label matches the allow list; an
//     empty allow list means "not configured" → pass.
//
// This is the label-specific counterpart to FilterPasses (labels are a set, not
// a single scalar, so the allow/deny quantifiers differ).
func LabelsFilterPasses(labels []string, list []string, mode string) bool {
	switch NormalizeFilterMode(mode) {
	case FilterModeAllow:
		if len(list) == 0 {
			return true // allow filter not configured → don't gate
		}
		for _, l := range labels {
			if MatchesAny(l, list) {
				return true
			}
		}
		return false
	default: // deny
		for _, l := range labels {
			if MatchesAny(l, list) {
				return false
			}
		}
		return true
	}
}

// EscalationConfig tunes the fix-loop circuit breaker (pkg/escalation): after
// Threshold distinct failed fix attempts on the same agent-authored PR, the
// hub stops dispatching further fixes and escalates to a human with the raw
// CI failure evidence.
type EscalationConfig struct {
	// Disabled turns the breaker off entirely (the zero value keeps it on —
	// escalation is a safety net and must be opt-out, not opt-in).
	Disabled bool `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	// Threshold is the distinct-red-attempt count that triggers escalation.
	// Zero means DefaultEscalationThreshold.
	Threshold int `yaml:"threshold,omitempty" json:"threshold,omitempty"`
	// StaleHoldAfter is how long an open PR may sit behind a hold label
	// (StaleHoldLabels) with every check green before the hive raises it to
	// a person, once per head: a notification plus a blocked lifecycle
	// event. A Go duration ("2h", "90m"); empty means DefaultStaleHoldAfter;
	// "off" or "0" disables it. The HIVE_STALE_HOLD_AFTER environment
	// variable overrides it.
	StaleHoldAfter string `yaml:"stale_hold_after,omitempty" json:"stale_hold_after,omitempty"`
	// StaleHoldLabels are the hold labels the stale-hold signal and the
	// release-when-green label act on, matched exactly and
	// case-insensitively. Empty means DefaultStaleHoldLabels.
	StaleHoldLabels []string `yaml:"stale_hold_labels,omitempty" json:"stale_hold_labels,omitempty"`
	// ReleaseWhenGreenLabel is the opt-in label that asks the hive to remove
	// a PR's StaleHoldLabels, and then this label, once every check on the
	// head is green. A hold without it is never removed by the hive, and
	// nothing else (no lgtm, no approval) is added. Empty means
	// DefaultReleaseWhenGreenLabel; "off" disables releases.
	ReleaseWhenGreenLabel string `yaml:"release_when_green_label,omitempty" json:"release_when_green_label,omitempty"`
}

// ReviewConfig gates the optional structured review-swarm merge gate. The zero
// value preserves existing behavior: merge eligibility does not require a
// review-verdicts.json aggregate approval unless an operator opts in.
type ReviewConfig struct {
	RequireApproval bool `yaml:"require_approval,omitempty" json:"require_approval,omitempty"`
	// Shadow evaluates the approval gate without enforcing it, recording
	// shadow.review_gate.would_have_held on the evidence bundle. It never
	// blocks a merge and never weakens an enabled require_approval.
	Shadow             bool     `yaml:"shadow,omitempty" json:"shadow,omitempty"`
	FanOut             bool     `yaml:"fan_out,omitempty" json:"fan_out,omitempty"`
	MaxParallelReviews int      `yaml:"max_parallel_reviews,omitempty" json:"max_parallel_reviews,omitempty"`
	ReviewerAgents     []string `yaml:"reviewer_agents,omitempty" json:"reviewer_agents,omitempty"`
	FixerAgent         string   `yaml:"fixer_agent,omitempty" json:"fixer_agent,omitempty"`
	// FixerFallbackAgents opts into routing repairs around an undeliverable
	// fixer, in list order. Empty preserves the historical delivery behavior.
	FixerFallbackAgents []string `yaml:"fixer_fallback_agents,omitempty" json:"fixer_fallback_agents,omitempty"`
	// FixerFallbackAfterUndeliverable is the consecutive refusal threshold;
	// zero uses 3, only when FixerFallbackAgents is non-empty.
	FixerFallbackAfterUndeliverable int `yaml:"fixer_fallback_after_undeliverable,omitempty" json:"fixer_fallback_after_undeliverable,omitempty"`
	// PostComments tells review-swarm reviewers to publish their verdict as a
	// PR comment via the `hive-review` relay, in addition to returning the
	// JSON aggregate. Opt-in: the zero value keeps the verdict internal, which
	// is the only safe default because on a hive WITHOUT auto-merge the
	// aggregate has no consumer and the reviewer is silent by construction.
	// Turning this on is what makes a review reach the human who has to decide.
	PostComments bool `yaml:"post_comments,omitempty" json:"post_comments,omitempty"`
	// EventDriven and EventDebounceS control webhook-triggered review
	// dispatch (hivecommons/hive#11091); see review_dispatch.go.
	EventDriven    *bool `yaml:"event_driven,omitempty" json:"event_driven,omitempty"`
	EventDebounceS int   `yaml:"event_debounce_s,omitempty" json:"event_debounce_s,omitempty"`
	// SpareCIPending decides whether an otherwise idle review slot may go to
	// a PR head whose CI is still running (hivecommons/hive#21829): always
	// (unset), never, or when_headroom_above:<pct>; see
	// review_spare_ci_pending.go.
	SpareCIPending SpareCIPending `yaml:"spare_ci_pending,omitempty" json:"spare_ci_pending,omitempty"`
	// AnalysisFactCheck is the independent fact-check pass for analysis and
	// report PRs (hivecommons/hive#19074); see review_factcheck.go. Off by
	// default.
	AnalysisFactCheck AnalysisFactCheckConfig `yaml:"analysis_factcheck,omitempty" json:"analysis_factcheck,omitempty"`
	// MaxPerspectivesPerPR caps how many review perspectives one PR may be
	// given, as a LIFETIME budget per head SHA — not a per-cycle limit. It
	// exists because parallel review slots are a fixed budget spent in PR
	// order: without a cap, the first PR in a deep queue absorbs every slot
	// for its own perspectives, so adding reviewers buys more opinions on one
	// PR instead of coverage across many. Capping it spends the same budget
	// breadth-first.
	//
	// Coverage IS traded away deliberately, and that is the point. A
	// per-cycle cap could not bound anything a publishing reviewer does to a
	// PR: the perspectives skipped this cycle stayed "missing" next cycle and
	// were dispatched then, so a 5-perspective default still arrived as 5
	// separate comments on the same PR, one per cadence interval. Setting
	// this to 1 is what makes "the hive left one review comment on this PR"
	// true. See hivecommons/hive#7562.
	//
	// The budget is keyed on the head SHA, so pushing new commits earns a
	// fresh budget — a rewritten PR is reviewed again, an untouched one is
	// not. Zero means no cap, which stays the default, so this only changes
	// a hive that opts in because its queue is too deep to review in depth.
	MaxPerspectivesPerPR int `yaml:"max_perspectives_per_pr,omitempty" json:"max_perspectives_per_pr,omitempty"`
	// Perspectives selects which review perspectives run against each PR, in
	// dispatch order. Empty means the built-in set.
	//
	// It is a per-hive editorial choice, not a behavioural invariant: a fleet
	// governing infrastructure repos wants security on every PR, a docs fleet
	// wants docs-currency and little else. It may also name a perspective this
	// hive invented, which is defined by giving it focus text in
	// PerspectivePrompts. A name that is neither built in nor described there
	// fails config load rather than being dropped — a typo'd "sekurity" that
	// silently disappeared would read as enabled everywhere it is displayed
	// while nothing reviewed it.
	Perspectives []string `yaml:"perspectives,omitempty" json:"perspectives,omitempty"`
	// PerspectivePrompts is what each perspective is told to look for, keyed by
	// perspective name. It overrides the built-in focus line and is how a
	// hive-defined perspective is described at all.
	//
	// This is the editorial half of the setting above. A repo with its own
	// conventions wants the style perspective told what those conventions ARE
	// rather than left to infer them from the tree; a hive can only get that
	// by writing it down. An entry that is blank means "use the built-in".
	PerspectivePrompts map[string]string `yaml:"perspective_prompts,omitempty" json:"perspective_prompts,omitempty"`
	// PerspectivesSource live-links the perspective names and focus text to a
	// kind: ReviewPerspectives file in a GitHub repo (hivecommons/hive#17975),
	// so maintainers can change the set through ordinary PRs. When it is set
	// and resolved it wins over Perspectives/PerspectivePrompts, which remain
	// the fallback. A partially filled source (no owner, repo or path) is
	// treated as unset, matching DefinitionSourceConfig.IsSet. Only names and
	// focus are sourced: combined_perspectives, plan_match and
	// max_perspectives_per_pr stay operator-owned.
	PerspectivesSource *DefinitionSourceConfig `yaml:"perspectives_source,omitempty" json:"perspectives_source,omitempty"`
	// LinkedPerspectives is the set most recently resolved from
	// PerspectivesSource. It is runtime-only and never persisted, so a fetched
	// document can never be written back into the overlay. Read the effective
	// set through EffectivePerspectives, never this field directly.
	LinkedPerspectives *LinkedPerspectives `yaml:"-" json:"-"`
	// PerspectiveModels pins the backend/model one perspective's swarm review
	// runs with, keyed by perspective name. An entry replaces the reviewer
	// agent's review_models pool for that perspective only; the agent's
	// exclude_author_model / exclude_author_family / fallback settings still
	// apply to it, so a pinned model that matches the author's family is
	// still refused when exclude_author_family is on. Perspectives not named
	// here use the agent's pool as usual. Empty by default.
	PerspectiveModels map[string]ReviewModelPoolEntry `yaml:"perspective_models,omitempty" json:"perspective_models,omitempty"`
	// CombinedPerspectives reviews every perspective in ONE agent session that
	// leaves ONE comment, instead of one session and one comment per
	// perspective.
	//
	// Breadth and quiet used to be in direct conflict: covering five
	// perspectives meant five comments on one PR, and MaxPerspectivesPerPR
	// bought quiet by never running four of the five. Combining them removes
	// the trade — one comment however many perspectives are covered, and the
	// expensive part of a review (reading the diff and the surrounding tree)
	// is done once instead of five times. The verdicts stay separate, so any
	// single perspective can still withhold approval.
	//
	// Recommended on, but deliberately NOT default-on (hivecommons/hive#12126,
	// decision recorded here and in docs/review-swarm.md): a plain bool's
	// zero value is the dashboard toggle's "off", the relay derives its
	// per-head review quota from this flag, combined dispatch sends one
	// reviewer (not the fan-out set), and a single schema slip in a combined
	// verdict discards every perspective at once. Flipping the zero value
	// would change all of that under running hives mid-cycle. Operators opt
	// in explicitly; the example config and docs promote it.
	CombinedPerspectives bool `yaml:"combined_perspectives,omitempty" json:"combined_perspectives,omitempty"`
	// MaxReviewsPerHead caps how many top-level hive reviews one PR head may
	// receive before the relay refuses further ones (revisions and thread
	// replies excepted). 0 derives the cap: 1 with combined_perspectives, one
	// per perspective otherwise. Negative disables the backstop.
	MaxReviewsPerHead int `yaml:"max_reviews_per_head,omitempty" json:"max_reviews_per_head,omitempty"`
	// AllAuthors is accepted for backwards compatibility and does nothing.
	// Every open PR is reviewed regardless of who opened it — hive agent,
	// human, clanker, dependabot or any other bot — whenever review is on
	// (require_approval and fan_out); there is no author-class opt-out below
	// that switch (hivecommons/hive#12974). A set value is logged once as
	// deprecated by WarnDeprecatedReviewAllAuthors. The field stays so that
	// MigrateReviewFixHumanPRs can still read the legacy pairing.
	//
	// Deprecated: review dispatch no longer filters by author.
	AllAuthors bool `yaml:"all_authors,omitempty" json:"all_authors,omitempty"`
	// FixHumanPRs once let the review-fix kick push commits onto PRs that
	// this hive's agents did NOT open: a contributor's fork branch (through
	// "allow edits by maintainers"), a maintainer's branch in the upstream
	// repo, or another bot's PR (hivecommons/hive#8421). It no longer does:
	// the pushed commit is signed off by the hive, not the PR author, and the
	// squash sign-off gate rejects it as bot-signoff, a red only the author
	// can clear (hivecommons/hive#12897). A changes_requested verdict on such
	// a PR stops at the published review, with the fix proposed there as a
	// suggestion or patch block, whichever way this is set. On still makes
	// the review-thread reconciler answer review-bot threads on those PRs,
	// again with suggestions rather than pushes. AllAuthors never implies it.
	//
	// Pointer so "never set" is distinguishable from an explicit false: a hive
	// that already ran with all_authors on was pushing fixes to every PR, and
	// an upgrade must not silently stop that. MigrateReviewFixHumanPRs turns a
	// nil into an explicit true on such a hive, once, and logs it; an explicit
	// false is never overwritten. Read via FixHumanPRsEnabled(), never
	// dereferenced raw.
	FixHumanPRs *bool `yaml:"fix_human_prs,omitempty" json:"fix_human_prs,omitempty"`
	// ContributorPRs gates owner-authorized maintenance actions on
	// contributor PRs that this hive's own lanes authored through a fork.
	// Zero value is deliberately off: only an owner who opts in may let Hive
	// ask GitHub to sync a fork PR branch with the base branch.
	ContributorPRs ContributorPRsConfig `yaml:"contributor_prs,omitempty" json:"contributor_prs,omitempty"`
	// AcknowledgeNoFindings makes a clean review leave a one-line record
	// instead of nothing. Silence keeps a PR uncluttered but is
	// indistinguishable from a reviewer that never ran, so where review
	// coverage itself is the thing being demonstrated, a reviewed-and-clean
	// PR should say so. Requires PostComments.
	AcknowledgeNoFindings bool `yaml:"acknowledge_no_findings,omitempty" json:"acknowledge_no_findings,omitempty"`
	// ReviseRepos allowlists repos where the reviewer revises its own previous
	// review in place instead of posting a second one. Editing a review does
	// not notify anyone, so correcting a verdict the hive got wrong costs the
	// maintainers nothing; posting again costs every subscriber a
	// notification. Empty means no repo may be revised, which is the right
	// default: silently rewriting what a maintainer already read is a power
	// worth granting deliberately, per repo.
	ReviseRepos []string `yaml:"revise_repos,omitempty" json:"revise_repos,omitempty"`
	// ReviseVerdictsBefore (RFC3339) re-opens PRs whose verdict was recorded
	// before this instant, even though their head SHA has not moved. It exists
	// for the case where the reviewer itself was wrong rather than the PR:
	// dispatch normally skips any PR that already has a verdict for its head
	// SHA, which is correct while the reviewer is trustworthy and a trap once
	// a reviewer-side defect is found. Without it, verdicts produced by a
	// known-broken reviewer stay frozen until someone happens to push a
	// commit.
	//
	// The cutoff is self-limiting: a re-review records a fresh timestamp that
	// is necessarily after it, so each PR is revisited at most once per bump.
	// Only repos in ReviseRepos are eligible, so this cannot re-post anywhere
	// the hive has not been granted the quieter in-place path.
	ReviseVerdictsBefore string `yaml:"revise_verdicts_before,omitempty" json:"revise_verdicts_before,omitempty"`
	// PendingTTL is how long a dispatched review may go without a verdict
	// before its dispatch record expires and the perspectives are asked
	// again (Go duration string, default DefaultPendingReviewTTL). A reviewer
	// kick turn that dies — model timeout, proxy read timeout, pod restart —
	// posts no verdict, and before this the pending record made every
	// perspective look covered until someone pushed a new commit
	// (hivecommons/hive#12045). "0" or unset means the default; a negative
	// value disables expiry.
	PendingTTL string `yaml:"pending_ttl,omitempty" json:"pending_ttl,omitempty"`
	// PendingFixTTL is how long a dispatched review fix may go without a new
	// head before its pending row expires and the next bounded attempt is
	// dispatched (Go duration string, default DefaultPendingFixTTL;
	// hivecommons/hive#14604). "0" or unset means the default; a negative
	// value disables expiry.
	PendingFixTTL string `yaml:"pending_fix_ttl,omitempty" json:"pending_fix_ttl,omitempty"`
	// MaxRedispatch caps how many times one PR head's pending reviews may
	// expire before the planner stops re-kicking and records a requires_human
	// hold (reason prefix review-dispatch-exhausted). 0 means
	// DefaultMaxRedispatch.
	MaxRedispatch int `yaml:"max_redispatch,omitempty" json:"max_redispatch,omitempty"`
	// HeadMaxRetries caps how many times one head's review of a perspective
	// may be re-sent when it posts no verdict (agents.<name>.review_heads,
	// hivecommons/hive#13542). 0 means max_redispatch applies.
	HeadMaxRetries int `yaml:"head_max_retries,omitempty" json:"head_max_retries,omitempty"`
	// BotAuthors lists PR author logins whose PRs are reviewed with
	// BotAuthorModel instead of the reviewer's usual model. Entries match
	// case-insensitively; a leading `*` matches any login with that suffix
	// (`*[bot]`). The hive's own GitHub App login never matches. Unset means
	// DefaultReviewBotAuthors.
	BotAuthors []string `yaml:"bot_authors,omitempty" json:"bot_authors,omitempty"`
	// BotAuthorModel is the model (or backend/model) a review of a
	// BotAuthors PR runs with. Empty (the default) leaves the route off. The
	// reviewer agent's engine must be able to run the model.
	BotAuthorModel string `yaml:"bot_author_model,omitempty" json:"bot_author_model,omitempty"`
	// BotAuthorFullReviewPaths are path globs (`**` spans directories) that
	// keep a bot-authored PR on the full-strength model when it touches any of
	// them. Unset means DefaultReviewBotAuthorFullReviewPaths.
	BotAuthorFullReviewPaths []string `yaml:"bot_author_full_review_paths,omitempty" json:"bot_author_full_review_paths,omitempty"`
	// DeltaRereview scopes a re-review to what changed since the head the
	// hive last judged. When a PR already carries a verdict for an earlier
	// head SHA, the new head's kick carries that verdict and its findings
	// and tells the reviewer to read `git diff <prev_head>..<new_head>` plus
	// re-check the flagged items, not the whole PR again. Re-reviews were
	// 53% of one hosted hive's reviewer spend over two weeks (Oct 13-27
	// 2026). nil means on; `delta_rereview: false` turns it off. First
	// reviews, a prior `reject`, and a prior `changes_requested` whose
	// findings are older than delta_max_age stay full reviews.
	DeltaRereview *bool `yaml:"delta_rereview,omitempty" json:"delta_rereview,omitempty"`
	// DeltaTrivialLines is the delta size (added plus deleted lines) under
	// which a re-review skips the model call: when the diff between the
	// reviewed head and the new head is empty, or the previous verdict was
	// approve and the diff touches only files it had no finding in and is
	// smaller than this, the previous verdict is re-stamped onto the new head
	// with a note. A changes_requested or requires_human verdict is
	// re-stamped only onto an identical tree. 0 means
	// DefaultReviewDeltaTrivialLines; negative disables the skip.
	DeltaTrivialLines int `yaml:"delta_trivial_lines,omitempty" json:"delta_trivial_lines,omitempty"`
	// DeltaMaxAge is how old a `changes_requested` verdict with findings may
	// be and still anchor a delta re-review (Go duration string). Older than
	// this the new head gets a full review, since the flagged code and the
	// reviewer's memory of it have both moved on. Empty means
	// DefaultReviewDeltaMaxAge.
	DeltaMaxAge string `yaml:"delta_max_age,omitempty" json:"delta_max_age,omitempty"`
	// Evidence configures the facts the hive gathers before a review: the
	// repository's own rule documents, named operator rules, and dependency
	// vulnerability and release-age data (hivecommons/hive#19069). Per-repo
	// overrides live at repos.<repo>.review_preflight.
	Preflight ReviewPreflightConfig `yaml:"preflight,omitempty" json:"preflight,omitempty"`
	// HumanDecisionLabel names an EXISTING repo label to apply when the review
	// swarm holds a PR for a human. The review comment's in-body marker is
	// always the primary signal and never depends on this: a label makes the
	// holds filterable from the PR list, which a comment buried in a thread
	// cannot do, but a queue is triaged by people reading comments.
	//
	// The label is never created. A hive reviews other people's repos, so
	// inventing a label there would edit someone else's taxonomy uninvited.
	// If the name is empty, misspelled, or absent from the repo, labeling is
	// skipped and the marker still lands — a typo must degrade to today's
	// behaviour, never suppress a review.
	//
	// There is deliberately NO default and no built-in name. Label taxonomies
	// are per-project: the name that means "a person must decide" in one org
	// does not exist in another, so shipping a default would be a name that
	// resolves nowhere for most hives while looking configured. Each hive
	// names a label its own governed repos already maintain.
	HumanDecisionLabel string `yaml:"human_decision_label,omitempty" json:"human_decision_label,omitempty"`
	// SelfAuthoredDecisionPolicy controls maintainer-call review markers on
	// Hive-authored PRs. "resolve" (default) treats every decision question
	// as advisory and approves unless it matches a review.DecisionRiskClass
	// (permissions/credentials, security, sensitive paths, data loss,
	// merge/trust policy, external side effects, licensing, unverifiable) or
	// carries `<!-- hive-decision-risk: high -->`; "escalate" preserves the
	// old behavior where every decision question parks the PR.
	SelfAuthoredDecisionPolicy string `yaml:"self_authored_decision_policy,omitempty" json:"self_authored_decision_policy,omitempty"`
	// ConfidenceScore appends a one-line 0–5 mergeability score to each review
	// comment the hive posts (hivecommons/hive#8182): "**Confidence: 4/5**
	// (safe) — 1 medium finding". The score is derived from the verdicts and
	// finding severities the perspectives reported, never asked of the model,
	// so it means the same thing on every PR. It is always recorded in the
	// verdict artifact; this only controls whether the comment shows it. Off
	// by default: a review surface a repo did not ask for is noise, and the
	// verdict marker already routes the decision.
	ConfidenceScore bool `yaml:"confidence_score,omitempty" json:"confidence_score,omitempty"`
	// PriorityLabels mirrors each open PR's place in the PR review queue onto
	// exactly one review-priority/high|normal|low label (hivecommons/hive#9590;
	// option 2 of src/docs/review-queue-triage.md), so the order shows up in
	// plain `gh` searches and outside tools. The governor applies it
	// mechanically from the computed rank; no agent, and never the PR's
	// author, writes it. Like HumanDecisionLabel the labels are never created:
	// a repo that does not already have them is skipped. Off by default: a
	// label on every PR is churn a repo must ask for.
	PriorityLabels bool `yaml:"priority_labels,omitempty" json:"priority_labels,omitempty"`
	// RequireLabels is the PR-side approval allow-list, the review
	// counterpart of project.issue_filter.require_labels. Non-empty: a PR is
	// reviewed by the hive only if it carries AT LEAST ONE of these labels
	// (case-insensitive exact match). It is enforced in two places so a
	// prompt cannot route around it: the reviewer kick lists and the review
	// dispatch planner never offer an unlabelled PR, and the hive-review
	// relay refuses to post on one. Absent/empty keeps today's behaviour —
	// every open PR is reviewable — so no existing hive goes quiet on
	// upgrade. The label is never created: name one the governed repos
	// already maintain. Operator-added hold/exempt labels still exclude a PR
	// that also carries an approval label.
	RequireLabels []string `yaml:"require_labels,omitempty" json:"require_labels,omitempty"`
	// VerdictLabels mirrors the review swarm's state for each PR's current
	// head onto exactly one label (hivecommons/hive#13833): reviewing while
	// the head's review is pending, then the settled verdict. Independent of
	// the automerge engine's stage labels, so a hive with repo auto-merge
	// off still shows the outcome on the PR. Like HumanDecisionLabel the
	// labels are never created; a repo without them is skipped. Labels are
	// informational and never block.
	VerdictLabels ReviewVerdictLabelsConfig `yaml:"verdict_labels,omitempty" json:"verdict_labels,omitzero"`
	// OutOfScopeBacklogDisabled opts out of filing cited out-of-scope review
	// findings as follow-up issues. Default is enabled: the review can stay
	// narrow without losing real adjacent defects.
	OutOfScopeBacklogDisabled bool `yaml:"out_of_scope_backlog_disabled,omitempty" json:"out_of_scope_backlog_disabled,omitempty"`
	// MaxOutOfScopeBacklogIssues caps how many backlog issues one PR review may
	// file. Zero uses github.DefaultReviewBacklogIssueCap.
	MaxOutOfScopeBacklogIssues int `yaml:"max_out_of_scope_backlog_issues,omitempty" json:"max_out_of_scope_backlog_issues,omitempty"`
	// Recommendations maintains a single, continuously-updated issue per
	// repository that answers "what should I merge next?" for a human working
	// the queue by hand.
	Recommendations RecommendationsConfig `yaml:"recommendations,omitempty" json:"recommendations,omitempty"`
	// PlanMatch gates the plan_match review perspective
	// (hivecommons/hive#8317), which scores a PR against the approved plan
	// wave its Hive-Run / Hive-Plan trailers name.
	PlanMatch PlanMatchConfig `yaml:"plan_match,omitempty" json:"plan_match,omitempty"`
	// FinalReview is the opt-in final_review perspective
	// (hivecommons/hive#21582): one pass, optionally on a stronger model at a
	// higher effort, that runs only after every other perspective approved
	// the head and whose approval merge eligibility then requires. See
	// FinalReviewConfig.
	FinalReview FinalReviewConfig `yaml:"final_review,omitempty" json:"final_review,omitzero"`
	// Severity is the blocking line for review findings
	// (hivecommons/hive#11088). See ReviewSeverityConfig.
	Severity ReviewSeverityConfig `yaml:"severity,omitempty" json:"severity,omitempty"`
	// Backlog is where findings below the blocking line are filed
	// (hivecommons/hive#11088). See ReviewBacklogConfig.
	Backlog ReviewBacklogConfig `yaml:"backlog,omitempty" json:"backlog,omitempty"`
	// Reviewers configures the reviewer agents themselves; see
	// ReviewersConfig and review.reviewers.autoscale (hivecommons/hive#14685).
	Reviewers ReviewersConfig `yaml:"reviewers,omitempty" json:"reviewers,omitzero"`
}

// LinkedPerspectives is a review perspective set resolved from
// ReviewConfig.PerspectivesSource. It is already validated by the resolver;
// pkg/config deliberately does not import pkg/review to re-check it.
type LinkedPerspectives struct {
	Names []string
	Focus map[string]string
	// Source is the provenance shown to operators, e.g. owner/repo/path@ref.
	Source string
	// Warning carries the last resolve failure while an older, still-valid set
	// stays in effect. Empty when the latest document was applied.
	Warning string
}

// EffectivePerspectives returns the perspective names and focus text every
// consumer should use: the linked set when PerspectivesSource is set and has
// resolved, otherwise the inline Perspectives and PerspectivePrompts. With no
// source configured the result is exactly the inline values, unchanged.
func (r ReviewConfig) EffectivePerspectives() (names []string, focus map[string]string) {
	if r.PerspectivesSource.IsSet() && r.LinkedPerspectives != nil {
		return r.LinkedPerspectives.Names, r.LinkedPerspectives.Focus
	}
	return r.Perspectives, r.PerspectivePrompts
}

// PlanMatchConfig is the switch for the plan_match review perspective
// (hivecommons/hive#8317). Off by default: the perspective only earns its cost
// on a hive whose implementation PRs carry run trailers and whose plans live
// in its bead stores. When on, plan_match is appended to the hive's review
// perspective set; a PR without a run trailer gets a not-applicable report
// that neither helps nor hurts its confidence score.
type PlanMatchConfig struct {
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// FinalReviewConfig is review.final_review (hivecommons/hive#21582). Off by
// default. When Enabled, the built-in final_review perspective joins the
// hive's review perspective set with two differences from any other one:
//
//   - the swarm does not dispatch it until every other perspective has
//     approved the current head (and body), so it runs at most once per
//     head, only on a head that is otherwise approved, and never on a
//     schedule of its own; and
//   - the aggregate is approve only once final_review has approved too, so
//     with review.require_approval merge eligibility waits on it.
//
// A final_review verdict that requests changes goes to the fixer like any
// other; the fixed head is reviewed by the regular perspectives first, and
// final_review runs again only once they approve it.
//
// Backend/Model/Effort pin the model the final pass runs with, the same way
// a review.perspective_models entry does (and they take precedence over a
// perspective_models entry for final_review). Model empty runs it on the
// reviewer's own pool or model. The focus text is the built-in one unless
// review.perspective_prompts.final_review overrides it.
type FinalReviewConfig struct {
	Enabled bool   `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Backend string `yaml:"backend,omitempty" json:"backend,omitempty"`
	Model   string `yaml:"model,omitempty" json:"model,omitempty"`
	Effort  string `yaml:"effort,omitempty" json:"effort,omitempty"`
}

// FinalReviewPerspective is the perspective name review.final_review adds.
// pkg/review defines the same constant (PerspectiveFinalReview); pkg/config
// cannot import it.
const FinalReviewPerspective = "final_review"

// EffectivePerspectiveModels is review.perspective_models with the
// review.final_review pin applied: when final review is on and names a
// model, its entry replaces any perspective_models entry for final_review.
// The result is a copy; the configured map is never modified.
func (r ReviewConfig) EffectivePerspectiveModels() map[string]ReviewModelPoolEntry {
	f := r.FinalReview
	if !f.Enabled || strings.TrimSpace(f.Model) == "" {
		return r.PerspectiveModels
	}
	out := make(map[string]ReviewModelPoolEntry, len(r.PerspectiveModels)+1)
	for k, v := range r.PerspectiveModels {
		out[k] = v
	}
	out[FinalReviewPerspective] = ReviewModelPoolEntry{
		Backend: strings.TrimSpace(f.Backend),
		Model:   strings.TrimSpace(f.Model),
		Effort:  strings.TrimSpace(f.Effort),
	}
	return out
}

// ContributorPRsConfig is the owner-only gate for lane-authored contributor
// PRs. It is separate from fix_human_prs: that legacy setting is retained for
// audit/UI continuity, while this one only authorizes GitHub's update-branch
// API for fork PRs whose authoring pointer belongs to this hive.
type ContributorPRsConfig struct {
	// BaseSync enables automatic update-branch attempts for fork PRs that are
	// behind or dirty and have "allow edits by maintainers" on. Default off.
	BaseSync bool `yaml:"base_sync,omitempty" json:"base_sync,omitempty"`
}

// DuplicateSweepConfig gates the cross-PR duplicate sweep
// (hivecommons/hive#7469, capability B): a periodic pass that clusters open
// PRs by changed-file set and suggests which one to keep.
//
// TWO knobs, both zero-valued off, because they authorize different things.
// Enabled turns the clustering on — that alone only reads, logs and audits,
// which is the dry run an operator should read before the hive speaks on
// contributors' PRs. PostComments is the separate grant that lets it write.
// Neither one ever closes, labels, approves or merges: changed-file identity
// is a candidate generator whose false positives (three dependency bumps
// sharing one manifest; three unrelated fixes to one busy file) are
// indistinguishable from true positives at this layer, so the product is a
// suggestion a human acts on, and there is no code path that acts on it here.
type DuplicateSweepConfig struct {
	// Enabled turns the sweep on in report-only mode.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// PostComments additionally authorizes the suggestion comment. It has no
	// effect unless Enabled is also set — a hive that has not opted into the
	// scan cannot be made to comment by this key alone.
	PostComments bool `yaml:"post_comments,omitempty" json:"post_comments,omitempty"`
	// MaxComments caps comments written per pass. Zero means
	// github.DefaultDuplicateSweepMaxComments.
	MaxComments int `yaml:"max_comments,omitempty" json:"max_comments,omitempty"`
	// MaxPRsPerRepo caps how many open PRs are fingerprinted per repo per
	// pass — the sweep's API budget. Zero means
	// github.DefaultDuplicateSweepMaxPRsPerRepo.
	MaxPRsPerRepo int `yaml:"max_prs_per_repo,omitempty" json:"max_prs_per_repo,omitempty"`
	// BotAuthors are extra logins to treat as a regenerating bot in addition
	// to accounts whose login ends in "[bot]". A bot series gets one summary
	// comment on the newest PR instead of one comment per PR.
	BotAuthors []string `yaml:"bot_authors,omitempty" json:"bot_authors,omitempty"`
}

// SupersessionSweepConfig tunes the supersession sweep
// (github.SweepSupersededOpenPRs), which finds open PRs whose claimed issue was
// already closed by a different merged PR (hivecommons/hive#11418).
//
// Hive-authored PRs are closed at ACMM L6 regardless of this block. A
// human-authored PR is only ever commented on unless CloseContributorPRs is
// set; with it set (and the repo at L6) the sweep closes the PR once every
// file it touches was also touched by the merged PR, it is size/XS–size/M,
// the author has no unresolved review threads, and GracePeriod has passed
// since the notice with no human reply.
type SupersessionSweepConfig struct {
	// CloseContributorPRs authorizes closing superseded human-authored PRs
	// after the grace window. Default off.
	CloseContributorPRs bool `yaml:"close_contributor_prs,omitempty" json:"close_contributor_prs,omitempty"`
	// GracePeriod is how long a human-authored PR stays open after the
	// supersession notice. Non-positive means
	// github.DefaultSupersessionGracePeriod (24h).
	GracePeriod time.Duration `yaml:"grace_period,omitempty" json:"grace_period,omitempty"`
}

// SharedCIRerunConfig gates the shared-CI rerun sweep
// (github.SweepSharedCIReruns): when a `[shared-ci]` incident issue closes,
// Hive re-runs the failed jobs of every open PR stamped with that incident's
// `<!-- hive-shared-ci-<n> -->` marker, once per PR per incident.
type SharedCIRerunConfig struct {
	// Enabled is *bool so unset means on; set `shared_ci_rerun.enabled: false`
	// to disable.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

// IsEnabled reports whether the sweep runs; unset means on.
func (c SharedCIRerunConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// ScannerConfig tunes the pre-dispatch guards (hivecommons/hive#14799).
type ScannerConfig struct {
	// Autoscale lets the scanner lane grow and shrink with its unclaimed
	// stage/010-actionable backlog instead of running a fixed replica count
	// (hivecommons/hive#21236). Off by default.
	Autoscale ScannerAutoscaleConfig `yaml:"autoscale,omitempty" json:"autoscale,omitzero"`
	// SkipIssuesWithOpenPR refuses every automated claim on an issue that an
	// OPEN pull request already links with a closing keyword (`Fixes #N`,
	// `Closes #N`, `Resolves #N`), checked live against the forge rather
	// than against the eval cycle's claim ledger — the ledger lagged a
	// just-opened human PR by one cycle, and the issue was dispatched again
	// in that window. The issue is labelled `has-open-pr` and the refusal
	// is logged as `claim skipped: open PR already linked`. *bool so unset
	// means on; set `scanner.skip_issues_with_open_pr: false` to disable.
	SkipIssuesWithOpenPR *bool `yaml:"skip_issues_with_open_pr,omitempty" json:"skip_issues_with_open_pr,omitempty"`
}

// IsSkipIssuesWithOpenPR reports whether the open-PR guard runs; unset means on.
func (c ScannerConfig) IsSkipIssuesWithOpenPR() bool {
	return c.SkipIssuesWithOpenPR == nil || *c.SkipIssuesWithOpenPR
}

// AutoMergeConfig gates the App-self-merge sweep (SweepSelfAuthoredAutoMerges).
// Prow structurally forbids self-approval on a PR's own author, so a PR the
// Forge App itself opens can never collect the lgtm+approved labels tide
// requires — nobody but the App authored it, and the App cannot review its
// own work. The sweep is Hive's only route to landing such a PR: it merges
// directly over the GitHub REST API (squash), bypassing tide entirely,
// exactly as the existing human-queue sweep already does for tide-pending/
// unstable states (see mergeableFromState). This block controls ONLY that
// self-authored path; the human "Approved ... for Hive auto-merge" queue
// (governor.labels.automerge) is untouched and still requires a distinct
// human queuer.
type AutoMergeConfig struct {
	// SelfAuthored enables SweepSelfAuthoredAutoMerges: the App merges its own
	// open, CI-green PRs without a human queue-approval review, at every
	// intent tier (including Tier3, which normally requires HumanApproval —
	// see intent.Evaluate). *bool so "unset" is distinguishable from an
	// explicit false: default is ON, matching the operator intent that the
	// App should never be blocked behind a review it is structurally unable
	// to obtain for its own PRs. Set `auto_merge.self_authored: false` to
	// disable and fall back to fully manual merges for App PRs.
	SelfAuthored *bool `yaml:"self_authored,omitempty" json:"self_authored,omitempty"`
	// MaxMerges caps merges per sweep pass, shared semantics with
	// AutoMergeSweepOptions.MaxMerges for the human queue sweep. Zero means
	// DefaultAutoMergeSweepMaxMerges.
	MaxMerges int `yaml:"max_merges,omitempty" json:"max_merges,omitempty"`
	// MinHeadAge is the minimum age of a PR head before automerge may trust an
	// unknown required-check set. It closes the post-push window where slow
	// GitHub Actions check-runs have not registered yet. Non-positive values
	// use DefaultAutoMergeMinHeadAge.
	MinHeadAge time.Duration `yaml:"min_head_age,omitempty" json:"min_head_age,omitempty"`
	// NudgeRepeatAfter is how long a contributor PR must stay red for the
	// same reason class before the hive rewrites its one
	// `hive:contributor-nudge` comment a second (and last) time
	// (hivecommons/hive#17067). Default DefaultNudgeRepeatAfter (72h);
	// governor.labels.stage.contributor_nudge.renudge_interval, when set,
	// takes precedence for backwards compatibility.
	NudgeRepeatAfter string `yaml:"nudge_repeat_after,omitempty" json:"nudge_repeat_after,omitempty"`
	// RequiredChecks is the default operator-declared list of status-check
	// contexts/check-run names that the self-merge sweep's commitGreen must
	// gate on for repos without an auto_merge.repos.<repo>.required_checks
	// override, e.g. ["build-gate"]. This is the scope-free alternative to
	// asking GitHub's branch-protection API (Repositories.GetRequiredStatusChecks)
	// which one, and only one, of these checks are actually required: older Hive
	// App installations often lacked administration:read, so that call failed
	// closed to the coarser isMetaCheck/isIgnorableCICheck allowlist — which
	// still blocked on non-required checks like "Detect untested files"
	// (cancelled) or "Analyze (python)" (CodeQL failure). Declaring the
	// branch's actual required set here removes the dependency on that API for
	// naming required checks.
	//
	// Unset/empty means "not config-declared" (RequiredCheckSet returns
	// requiredKnown=false) — callers then fall back to the branch-protection
	// API, and if that also cannot determine the set, to the allowlist. There
	// is deliberately no hardcoded default here: the required-checks set is
	// per-repo (e.g. console's main branch requires only "build-gate"), so
	// heterogeneous hives should prefer `auto_merge.repos.<repo>.required_checks`
	// and leave this as a default only.
	RequiredChecks []string `yaml:"required_checks,omitempty" json:"required_checks,omitempty"`
	// Repos carries per-repository auto-merge overrides. Keys may be bare repo
	// names from project.repos ("console") or fully qualified owner/repo names
	// ("kubestellar/console").
	Repos map[string]AutoMergeRepoConfig `yaml:"repos,omitempty" json:"repos,omitempty"`
	// AllowUnprotectedBase is deprecated and no longer changes merge-request
	// behavior. It remains in the schema so existing configs keep loading; the
	// watcher now merges into any protected or unprotected branch the App can
	// write, subject to the positive CI-evidence gate below.
	AllowUnprotectedBase []string `yaml:"allow_unprotected_base,omitempty" json:"allow_unprotected_base,omitempty"`
	// NoCIOK is the explicit per-repo exception list for repositories that have
	// no CI by design. A listed repo may downgrade the merge-request relay's
	// "zero statuses + zero check runs + zero workflow runs" verdict from
	// unverified to green. Red or pending evidence still refuses/waits.
	NoCIOK []string `yaml:"no_ci_ok,omitempty" json:"no_ci_ok,omitempty"`
	// TrustedBotAuthors lists bot logins whose open PRs the self-authored
	// automerge sweep treats like the App's own: merged once mergeable and
	// CI-green through the identical gates (required checks, hold/exempt
	// labels, intent tier, approval desk, head re-verify). Without this the
	// sweep skipped every non-App PR as "not-app-authored" and a dependency
	// bot burst (26 dependabot PRs in one morning on kubestellar/console) sat
	// green for hours waiting on an agent's capped quick-merge window.
	//
	// nil/unset means DefaultTrustedBotAuthors. An explicit empty list
	// (`trusted_bot_authors: []`) disables the lane. Matched case-insensitively
	// by exact login, e.g. "dependabot[bot]".
	TrustedBotAuthors []string `yaml:"trusted_bot_authors,omitempty" json:"trusted_bot_authors,omitempty"`
	// TrustedBotSkipReview makes the review swarm's verdict advisory for PRs
	// authored by a TrustedBotAuthors login. The trusted-bot lane's contract
	// is "safety is established by CI": a dependency bump a reviewer routed
	// to requires_human must not park at "needs a person" when its required
	// checks are green. nil/unset means true; set false to let a
	// requires_human / changes_requested swarm verdict hold trusted-bot PRs
	// exactly like the App's own.
	TrustedBotSkipReview *bool `yaml:"trusted_bot_skip_review,omitempty" json:"trusted_bot_skip_review,omitempty"`
	// BotTakeover lets the sweep re-author a trusted `github-actions[bot]` PR
	// whose required `pull_request` checks can never run because the bot
	// opened it with a workflow GITHUB_TOKEN (#12003). The App pushes the
	// same change as one signed-off commit to `hive/takeover-<n>`, opens a PR
	// that supersedes the bot PR, and closes the bot PR. It applies only when
	// github-actions[bot] is in TrustedBotAuthors.
	BotTakeover BotTakeoverAutoMergeConfig `yaml:"bot_takeover,omitempty" json:"bot_takeover,omitempty"`
	// TrustedAuthors enables a separate, default-off sweep for human-authored
	// PRs whose AUTHOR already holds merge authority. Unlike the App
	// self-authored lane, this never bypasses to create new authority: the
	// author must be in authorized_users at the configured role, and by default
	// GitHub must also report push/maintain/admin permission on the repository.
	TrustedAuthors TrustedAuthorAutoMergeConfig `yaml:"trusted_authors,omitempty" json:"trusted_authors,omitempty"`
	// ContributorLane merges PRs that THIS hive's contributor lane produced
	// for a contributor it dispatched (the linked issue carries the hive's
	// own `hive:claim kind=contributor` marker naming the PR author and this
	// hive) once CI is green, the reviewer verdict approves and the head has
	// soaked. Default ON: the maintainer already trusted the hive to hand the
	// work out, so a green hive-produced PR waiting for a manual `/lgtm` is
	// the stall the lane exists to remove (#11756, #11840 sat green for hours
	// as `untrusted-author-role` / `not-app-authored`). The claim alone only
	// proves a lease, so the tier also requires the marker's contributor to
	// hold an operator-granted tier (require_tiers) and a GitHub login proven
	// against GitHub (#12041); everyone else's PRs wait for a human.
	ContributorLane ContributorLaneAutoMergeConfig `yaml:"contributor_lane,omitempty" json:"contributor_lane,omitempty"`
	// ContributorTier controls automatic contributor trust ratchets used by
	// the contributor lane.
	ContributorTier ContributorTierAutoMergeConfig `yaml:"contributor_tier,omitempty" json:"contributor_tier,omitempty"`
	// ForkPRs governs the two automatic actions Hive takes on a pull request
	// whose head lives in a fork: releasing Prow's presubmits with the
	// `ok-to-test` label, and re-homing a PR whose only failure is the
	// structural fork-head refusal of `native-queue-policy`. Both default ON;
	// `auto_merge.fork_prs.*.enabled: false` turns either off, and the
	// process-wide `HIVE_FORK_PR_AUTOMATION=0` kill switch turns both off.
	ForkPRs ForkPRAutomationConfig `yaml:"fork_prs,omitempty" json:"fork_prs,omitempty"`
	// HumanMergePaths maps owner/repo to glob patterns (same syntax as
	// intent.guardrail_path_patterns) for paths a person must merge. Unset
	// means no such paths. This key only declares the paths; enforcement
	// lives in the merge sweeps.
	HumanMergePaths map[string][]string `yaml:"human_merge_paths,omitempty" json:"human_merge_paths,omitempty"`
	// DecisionGate holds credential, keystore, auth and secret paths (and
	// sentinel-flagged PRs) for a person's decision on the head before any
	// automerge lane merges them. Default on; see DecisionGateConfig.
	DecisionGate DecisionGateConfig `yaml:"decision_gate,omitempty" json:"decision_gate,omitempty"`

	// HumanMergePinOnly holds the opt-in pin-only exception, enforced by the
	// automerge sweep and /approve gates (#16266), and the hive-merge relay
	// (#16265).
	HumanMergePinOnly map[string]PinOnlyException `yaml:"human_merge_pin_only,omitempty" json:"human_merge_pin_only,omitempty"`
	// HumanMergeTitlePrefixes lists title prefixes (matched after trimming
	// the title) that mark a PR as one the owner merges by hand; no lane and
	// no merge train merges it (hivecommons/hive#15442). Unset means the
	// breaking-change sign, ["⚠️", "⚠"] (U+26A0 with and without VS16); an
	// explicit empty list switches the title half of the rule off.
	HumanMergeTitlePrefixes []string `yaml:"human_merge_title_prefixes,omitempty" json:"human_merge_title_prefixes,omitempty"`
	// HumanMergeLabels lists labels (case-insensitive) with the same effect.
	// Unset means ["needs-owner-merge"]; an explicit empty list switches the
	// label half of the rule off.
	HumanMergeLabels []string `yaml:"human_merge_labels,omitempty" json:"human_merge_labels,omitempty"`
	// RequireCurrentBase lists owner/repo names whose automerge sweeps only
	// merge a PR head that already contains the current base branch tip
	// (hivecommons/hive#13634). A head that is green but was tested against
	// an older base is updated (GitHub update-branch, a merge commit) and
	// merged once CI is green on the new head, so a semantic conflict with
	// anything merged since shows up as red CI instead of a broken base.
	//
	// This list is the explicit per-repo "on" and its STRICT form: a listed
	// repo never falls back to merging an un-updated head, even when the App
	// cannot update the branch (fork head without maintainer edits, branch
	// protection or a missing contents:write). It wins over SkipCurrentBase
	// and RequireCurrentBaseDefault. The dashboard's per-repo override
	// ("Merge only on current base: inherit / on / off") writes this list and
	// SkipCurrentBase (hivecommons/hive#15335).
	RequireCurrentBase []string `yaml:"require_current_base,omitempty" json:"require_current_base,omitempty"`
	// RequireCurrentBaseDefault is the hive-wide default of the gate above
	// for repos in neither RequireCurrentBase nor SkipCurrentBase. nil/unset
	// means OFF (hivecommons/hive#15335: the owner kept the fleet default off
	// — the merge train already update-branches overlapping siblings — and
	// soaks the gate per repo first). The Features dialog toggle "Merge only
	// on current base" writes it. A repo gated only by this default merges a
	// behind head the App cannot update as tested, with one WARN per PR, so
	// turning the default on does not park every fork PR.
	RequireCurrentBaseDefault *bool `yaml:"require_current_base_default,omitempty" json:"require_current_base_default,omitempty"`
	// SkipCurrentBase lists owner/repo names explicitly opted OUT of the
	// current-base gate: a green head there merges even if the base has
	// moved, whatever RequireCurrentBaseDefault says. A RequireCurrentBase
	// entry for the same repo wins over this list.
	SkipCurrentBase []string `yaml:"skip_current_base,omitempty" json:"skip_current_base,omitempty"`
	// MergeForwardTrustedHuman lists owner/repo names where a role/trusted
	// author/human PR that GitHub reports as conflicting ("dirty") gets the
	// base merged into its same-repo head branch as a new App-authored,
	// signed-off merge commit; no human commit is rewritten. A real conflict
	// leaves the branch untouched and posts one note naming the files both
	// sides changed. Fork heads are never written. Empty (the default) keeps
	// the PR parked for its author.
	MergeForwardTrustedHuman []string `yaml:"merge_forward_trusted_human,omitempty" json:"merge_forward_trusted_human,omitempty"`
	// SquashOnly lists owner/repo names whose policy forbids merge commits.
	// Elsewhere a role/trusted PR whose head mixes the contributor's commits
	// with hive commits, each signed off by its own author, is merged with a
	// merge commit (`merge-method/merge`) instead of being parked for a
	// person, because a squash would misattribute the hive's sign-off. In a
	// squash-only repo the lane keeps the squash convention and the PR goes
	// back to its author (or, adopted, to stage/085 naming this policy).
	SquashOnly []string `yaml:"squash_only,omitempty" json:"squash_only,omitempty"`
	// CreditIssueAuthors puts `Co-authored-by: <issue author>` on the commit
	// the hive's merge lands for every human who opened an issue the PR
	// closes (`Fixes|Closes|Resolves #N`), minus the PR author, skipping
	// bots, and never duplicating a trailer the branch already carries
	// (hivecommons/hive#14581). The credit is additive — the PR author
	// still authors the squash, every Signed-off-by is kept — and reaches
	// the PRs external clankers open, which bypass the hive's own
	// open-time attribution. nil/unset means ON; `credit_issue_authors:
	// false` sends the merge with GitHub's default message as before.
	CreditIssueAuthors *bool `yaml:"credit_issue_authors,omitempty" json:"credit_issue_authors,omitempty"`
	// MergeTrain orders approved PRs on the same base whose changed files
	// overlap: one front merges at a time, the siblings wait as
	// "queued-behind" (stage 080, never a human stage) and are updated or
	// rebased right after the front lands instead of each going
	// `conflicting` with nothing owning the repair
	// (hivecommons/hive#15117). Default ON.
	MergeTrain MergeTrainAutoMergeConfig `yaml:"merge_train,omitempty" json:"merge_train,omitempty"`
	// NativeMergeQueue lets the sweep lanes enqueue an eligible PR into
	// GitHub's native merge queue instead of merging it directly when the
	// base branch requires one (hivecommons/hive#15198). Default OFF and
	// opt-in per repo: a hive that never sets it keeps the pre-queue
	// behaviour, including the `merge-queue-required` park.
	NativeMergeQueue NativeMergeQueueAutoMergeConfig `yaml:"native_merge_queue,omitempty" json:"native_merge_queue,omitempty"`
	// HiveSuperseding is the owner's rule for the hive's own superseding
	// copies of other PRs (@clubanderson: "if a pr is superseded by a pr
	// that a hive agent creates, it should auto merge"). Default ON.
	HiveSuperseding HiveSupersedingAutoMergeConfig `yaml:"hive_superseding,omitempty" json:"hive_superseding,omitempty"`
	// PRGate lets the hive publish the PR-contents merge gate as commit
	// statuses itself, for repositories whose required `verify PR contents`
	// check comes from a pull_request_target workflow GitHub is about to
	// block by default (hivecommons/hive#19038). Default OFF with an explicit
	// repository scope: nothing is posted unless a mode is set AND the
	// repository is listed.
	PRGate PRGateConfig `yaml:"pr_gate,omitempty" json:"pr_gate,omitempty"`
}

// PR gate modes (auto_merge.pr_gate.mode).
const (
	PRGateModeOff     = "off"
	PRGateModeShadow  = "shadow"
	PRGateModeEnforce = "enforce"
)

// PRGateConfig is auto_merge.pr_gate.*.
type PRGateConfig struct {
	// Mode is "off" (default), "shadow" (post only the shadow-named status
	// `verify PR contents (hive)` and compare it with the workflow result) or
	// "enforce" (post the real required context names). Empty means off.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`
	// Repos is the explicit scope (owner/repo, case-insensitive). Empty means
	// no repository: there is deliberately no "every repository" default.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
}

// ModeFor returns the configured mode for repo (owner/repo): off unless the
// repository is listed and the mode is a known non-off value.
func (g PRGateConfig) ModeFor(repo string) string {
	mode := strings.ToLower(strings.TrimSpace(g.Mode))
	if mode != PRGateModeShadow && mode != PRGateModeEnforce {
		return PRGateModeOff
	}
	if !repoListSet(g.Repos)[strings.ToLower(strings.TrimSpace(repo))] {
		return PRGateModeOff
	}
	return mode
}

// Validate rejects an unknown mode and an active mode with no repository.
func (g PRGateConfig) Validate() error {
	switch strings.ToLower(strings.TrimSpace(g.Mode)) {
	case "", PRGateModeOff:
		return nil
	case PRGateModeShadow, PRGateModeEnforce:
		if len(repoListSet(g.Repos)) == 0 {
			return fmt.Errorf("auto_merge.pr_gate.mode %q needs auto_merge.pr_gate.repos (owner/repo) listing where it applies", g.Mode)
		}
		return nil
	}
	return fmt.Errorf("auto_merge.pr_gate.mode must be off, shadow or enforce, got %q", g.Mode)
}

// NativeMergeQueueAutoMergeConfig is auto_merge.native_merge_queue.*.
type NativeMergeQueueAutoMergeConfig struct {
	// Enabled turns the native-queue hand-off on. Default off.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repos restricts the hand-off to these repositories (owner/repo,
	// case-insensitive). Empty means every watched repository once Enabled.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// Bases further restricts hand-off to exact owner/repo#base pairs.
	// Repository names are case-insensitive; branch names are case-sensitive.
	// Empty preserves the original all-queue-bases behaviour for YAML users.
	Bases []string `yaml:"bases,omitempty" json:"bases,omitempty"`
	// SkipCurrentBaseGate lets a queue-enabled base bypass the
	// auto_merge.require_current_base gate and the behind update-branch,
	// because the merge group re-tests the merged result and a new head
	// would drop the PR from the queue. Default off: the gate stays in
	// force on queue bases exactly as on any other base.
	SkipCurrentBaseGate bool `yaml:"skip_current_base_gate,omitempty" json:"skip_current_base_gate,omitempty"`
	// ProbeTTL bounds how long a base branch's "has a merge queue" answer
	// is reused before it is re-read from GraphQL. 0/unset means
	// DefaultNativeMergeQueueProbeTTL.
	ProbeTTL time.Duration `yaml:"probe_ttl,omitempty" json:"probe_ttl,omitempty"`
}

// DefaultNativeMergeQueueProbeTTL is how long a base branch's merge-queue
// probe is cached when auto_merge.native_merge_queue.probe_ttl is unset.
const DefaultNativeMergeQueueProbeTTL = 30 * time.Minute

// RepoSet is auto_merge.native_merge_queue.repos as a lower-cased membership
// map; nil means the allow-list is empty (every repo once Enabled).
func (n NativeMergeQueueAutoMergeConfig) RepoSet() map[string]bool {
	return repoListSet(n.Repos)
}

// BaseSet preserves branch case while normalizing repository identity.
func (n NativeMergeQueueAutoMergeConfig) BaseSet() map[string]bool {
	if len(n.Bases) == 0 {
		return nil
	}
	set := make(map[string]bool, len(n.Bases))
	for _, scope := range n.Bases {
		repo, base, ok := strings.Cut(strings.TrimSpace(scope), "#")
		if ok && repo != "" && base != "" {
			set[strings.ToLower(repo)+"#"+base] = true
		}
	}
	return set
}

// EnabledFor reports whether repo (owner/repo, matched case-insensitively)
// may hand PRs to a native merge queue: Enabled and either no allow-list or
// listed in it.
func (n NativeMergeQueueAutoMergeConfig) EnabledFor(repo string) bool {
	if !n.Enabled {
		return false
	}
	set := n.RepoSet()
	if len(set) == 0 {
		return true
	}
	return set[strings.ToLower(strings.TrimSpace(repo))]
}

// EffectiveProbeTTL is probe_ttl with the default applied.
func (n NativeMergeQueueAutoMergeConfig) EffectiveProbeTTL() time.Duration {
	if n.ProbeTTL <= 0 {
		return DefaultNativeMergeQueueProbeTTL
	}
	return n.ProbeTTL
}

// HiveSupersedingAutoMergeConfig is auto_merge.hive_superseding.*.
type HiveSupersedingAutoMergeConfig struct {
	// AutoMerge: a PR the hive App authored that declares "Supersedes #N"
	// auto-merges with no operator decision. A reviewer's requires_human
	// — a risk-class question or a security-sensitive finding included —
	// is routed to the fixer and re-reviewed like any other finding; the
	// PR parks at stage 085 only for a sentinel finding nobody has
	// acknowledged or an emergent hard-stop (fix attempts exhausted, a
	// hold, CI red after fixes, an unresolvable base conflict). nil/unset
	// means ON; `auto_merge: false` restores the ordinary hive-authored
	// routing, where such findings wait for a person.
	AutoMerge *bool `yaml:"auto_merge,omitempty" json:"auto_merge,omitempty"`
}

// AutoMergeEnabled reports the auto_merge.hive_superseding.auto_merge
// switch; unset is on.
func (h HiveSupersedingAutoMergeConfig) AutoMergeEnabled() bool {
	return h.AutoMerge == nil || *h.AutoMerge
}

// MergeTrainAutoMergeConfig is auto_merge.merge_train.*.
type MergeTrainAutoMergeConfig struct {
	// Enabled turns the train on. nil/unset means ON; `enabled: false`
	// restores the independent per-PR evaluation.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxRebaseAttempts bounds how many rebase-resolve tasks the train
	// asks for on one PR behind one front before it parks the PR for a
	// person (stage 085). 0/unset means DefaultMergeTrainMaxRebaseAttempts.
	MaxRebaseAttempts int `yaml:"max_rebase_attempts,omitempty" json:"max_rebase_attempts,omitempty"`
}

// DefaultMergeTrainMaxRebaseAttempts is the merge train's rebase loop guard.
const DefaultMergeTrainMaxRebaseAttempts = 2

// IsEnabled reports the auto_merge.merge_train.enabled switch; unset is on.
func (m MergeTrainAutoMergeConfig) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

// EffectiveMaxRebaseAttempts is max_rebase_attempts with the default applied.
func (m MergeTrainAutoMergeConfig) EffectiveMaxRebaseAttempts() int {
	if m.MaxRebaseAttempts <= 0 {
		return DefaultMergeTrainMaxRebaseAttempts
	}
	return m.MaxRebaseAttempts
}

// DefaultNudgeRepeatAfter is auto_merge.nudge_repeat_after's default: a
// contributor PR red for the same reason class is re-nudged once after 72h.
const DefaultNudgeRepeatAfter = 72 * time.Hour

// EffectiveNudgeRepeatAfter parses NudgeRepeatAfter (default 72h).
func (a AutoMergeConfig) EffectiveNudgeRepeatAfter() time.Duration {
	return parseDurationOr(a.NudgeRepeatAfter, DefaultNudgeRepeatAfter)
}

// CreditIssueAuthorsEnabled reports the auto_merge.credit_issue_authors
// switch; unset is on.
func (a AutoMergeConfig) CreditIssueAuthorsEnabled() bool {
	return a.CreditIssueAuthors == nil || *a.CreditIssueAuthors
}

// AutoMergeRepoConfig carries per-repository auto-merge overrides.
type AutoMergeRepoConfig struct {
	// RequiredChecks overrides auto_merge.required_checks for this repository.
	// An explicit empty list means the repo declares no required checks; an
	// omitted field falls back to the global default.
	RequiredChecks []string `yaml:"required_checks,omitempty" json:"required_checks,omitempty"`
}

// BotTakeoverAutoMergeConfig is auto_merge.bot_takeover.*.
type BotTakeoverAutoMergeConfig struct {
	// Enabled turns the takeover on. nil/unset means ON; an explicit
	// `enabled: false` disables it.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
}

func (b BotTakeoverAutoMergeConfig) IsEnabled() bool {
	return b.Enabled == nil || *b.Enabled
}

type TrustedAuthorAutoMergeConfig struct {
	Enabled                 bool     `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Repos                   []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	RequireRole             string   `yaml:"require_role,omitempty" json:"require_role,omitempty"`
	RequireGitHubPermission *bool    `yaml:"require_github_permission,omitempty" json:"require_github_permission,omitempty"`
	ExcludeLabels           []string `yaml:"exclude_labels,omitempty" json:"exclude_labels,omitempty"`
}

// ContributorLaneAutoMergeConfig is the policy for the contributor-lane
// auto-merge tier (auto_merge.contributor_lane.*). Every field is optional;
// the zero value is the default-on policy described on each field.
type ContributorLaneAutoMergeConfig struct {
	// Enabled turns the tier on. nil/unset means ON (see
	// AutoMergeConfig.ContributorLane for why the default is on); an explicit
	// `enabled: false` disables it.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// SoakMinutes is how long the head SHA must stay unchanged and green
	// before the tier merges. 0/unset means DefaultContributorLaneSoakMinutes.
	SoakMinutes int `yaml:"soak_minutes,omitempty" json:"soak_minutes,omitempty"`
	// RequireReviewerVerdict requires an approving aggregate reviewer verdict
	// for the current head whenever a reviewer agent is enabled. nil/unset
	// means ON. A hive with no reviewer agent satisfies the gate vacuously.
	RequireReviewerVerdict *bool `yaml:"require_reviewer_verdict,omitempty" json:"require_reviewer_verdict,omitempty"`
	// Repos restricts the tier to these repositories (bare name or
	// owner/repo). Empty means every watched repository.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// ExcludeLabels keeps a PR out of the tier. nil means
	// DefaultContributorLaneExcludeLabels.
	ExcludeLabels []string `yaml:"exclude_labels,omitempty" json:"exclude_labels,omitempty"`
	// RequireTiers lists the contributor trust tiers whose claimed PRs the
	// tier may merge; the tier= stamped on the hive:claim marker must be one
	// of them. nil/empty means DefaultContributorLaneRequireTiers. Only
	// operator-granted tiers are accepted (ContributorLaneGrantableTiers):
	// newcomer and contributor are reached by self-registration and
	// automatic promotion, so they never confer unattended merge.
	RequireTiers []string `yaml:"require_tiers,omitempty" json:"require_tiers,omitempty"`
	// RegistryTiersSufficient admits a PR whose author holds a RequireTiers
	// tier in this hive's contributor registry (the operator-set trust tier
	// on the contributor profile) without a linked issue or hive:claim
	// marker. nil/unset means ON. With it off, only the claim-marker path
	// admits a PR, so a trusted contributor's PR that references rather
	// than closes its issue, or was claimed outside the relay, waits for a
	// human (`contributor-lane:no-linked-issue` / `no-claim`).
	RegistryTiersSufficient *bool `yaml:"registry_tiers_sufficient,omitempty" json:"registry_tiers_sufficient,omitempty"`
	// AutoPromotionScope is where the clean-merged-PR ratchet
	// (auto_merge.contributor_tier.auto_promote_after_merged) counts an
	// author's merges. `hive` (default) counts clean merged PRs across every
	// repository this hive manages: trust in a contributor is a property of
	// the person, and the small satellite repos of a multi-repo hive never
	// reach a per-repo threshold on their own. `repo` counts only the PR's
	// own repository (the pre-#14517 behaviour). Revert and sentinel-alert
	// evidence is applied per PR in either scope.
	AutoPromotionScope string `yaml:"auto_promotion_scope,omitempty" json:"auto_promotion_scope,omitempty"`
	// ApproveHeldRunsForRegistryTrusted lets the contributor lane approve
	// `pull_request` workflow runs GitHub holds for approval
	// (`action_required`) on a PR whose author the registry path admitted at
	// a RequireTiers tier, once per head, when the only thing between the PR
	// and merge is a required check those held runs would produce. Authors
	// admitted by claim marker, auto-promotion or association are never
	// approved for. nil/unset means ON. Needs the App's Actions: Read and
	// write permission; without it the approve call fails and the lane keeps
	// waiting for a person.
	ApproveHeldRunsForRegistryTrusted *bool `yaml:"approve_held_runs_for_registry_trusted,omitempty" json:"approve_held_runs_for_registry_trusted,omitempty"`
	// OwnerApprovalReleasesWorkflowFence lets a hive owner / trusted
	// merger's explicit approval on the current head — a GitHub APPROVED
	// review, or a dashboard / `/hive decision approve` — release the
	// contributor lane's workflow-path fence, so the lane merges a PR that
	// edits `.github/workflows/**` or `.github/actions/**` itself once the
	// other gates are clear (hivecommons/hive#14664). Approval on an earlier
	// head does not count. nil/unset means ON. Merging such a PR needs the
	// App's Workflows: Read and write permission; without it the lane marks
	// the PR hive:unauthorized and parks it for a person's merge click.
	// false keeps every workflow-path PR a person's merge.
	OwnerApprovalReleasesWorkflowFence *bool `yaml:"owner_approval_releases_workflow_fence,omitempty" json:"owner_approval_releases_workflow_fence,omitempty"`
}

// DefaultForkOKToTestMinAge is how long a fork PR must exist before Hive
// releases Prow's presubmits with `ok-to-test` when no age is configured.
const DefaultForkOKToTestMinAge = 5 * time.Minute

// DefaultForkRehomeMaxPerPass caps automatic fork-PR re-homes per sweep pass
// when no cap is configured.
const DefaultForkRehomeMaxPerPass = 1

// ForkPRAutomationConfig is auto_merge.fork_prs.*: the two automatic actions
// Hive may take on a pull request whose head lives in a fork. Both default
// ON and both are independently switchable; HIVE_FORK_PR_AUTOMATION=0 is the
// process-wide kill switch for the pair.
type ForkPRAutomationConfig struct {
	// OKToTest releases Prow's presubmits on a non-draft, non-held fork PR
	// by applying the `ok-to-test` label once per head SHA.
	OKToTest ForkOKToTestConfig `yaml:"ok_to_test,omitempty" json:"ok_to_test,omitempty"`
	// Rehome re-homes a fork PR whose only failing check is the structural
	// fork-head refusal of `native-queue-policy` onto a same-repository
	// branch, preserving the contributor's commits and sign-off.
	Rehome ForkRehomeConfig `yaml:"rehome,omitempty" json:"rehome,omitempty"`
}

// ForkOKToTestConfig is auto_merge.fork_prs.ok_to_test.*.
type ForkOKToTestConfig struct {
	// Enabled turns the label on. nil/unset means ON.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MinAgeMinutes is the soak before a fork PR is labelled. 0/unset means
	// DefaultForkOKToTestMinAge. Negative values also mean the default.
	MinAgeMinutes int `yaml:"min_age_minutes,omitempty" json:"min_age_minutes,omitempty"`
	// Repos restricts the label to these repositories (bare name or
	// owner/repo). Empty means every watched repository.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
}

// IsEnabled reports whether ok-to-test labelling is on (default ON).
func (c ForkOKToTestConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// EffectiveMinAge returns the configured soak, or DefaultForkOKToTestMinAge.
func (c ForkOKToTestConfig) EffectiveMinAge() time.Duration {
	if c.MinAgeMinutes <= 0 {
		return DefaultForkOKToTestMinAge
	}
	return time.Duration(c.MinAgeMinutes) * time.Minute
}

// RepoSet normalizes Repos to a lower-cased set of bare and owner/repo names.
func (c ForkOKToTestConfig) RepoSet() map[string]bool {
	if len(c.Repos) == 0 {
		return nil
	}
	out := make(map[string]bool, len(c.Repos))
	for _, repo := range c.Repos {
		repo = strings.ToLower(strings.TrimSpace(repo))
		if repo == "" {
			continue
		}
		out[repo] = true
		if _, name, ok := strings.Cut(repo, "/"); ok && name != "" {
			out[name] = true
		}
	}
	return out
}

// ForkRehomeConfig is auto_merge.fork_prs.rehome.*.
type ForkRehomeConfig struct {
	// Enabled turns automatic re-homing on. nil/unset means ON.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxPerPass caps re-homes per sweep pass. 0/unset means
	// DefaultForkRehomeMaxPerPass.
	MaxPerPass int `yaml:"max_per_pass,omitempty" json:"max_per_pass,omitempty"`
}

// IsEnabled reports whether automatic re-homing is on (default ON).
func (c ForkRehomeConfig) IsEnabled() bool { return c.Enabled == nil || *c.Enabled }

// EffectiveMaxPerPass returns the configured cap, or
// DefaultForkRehomeMaxPerPass, and never a negative value.
func (c ForkRehomeConfig) EffectiveMaxPerPass() int {
	if c.MaxPerPass <= 0 {
		return DefaultForkRehomeMaxPerPass
	}
	return c.MaxPerPass
}

// Contributor-lane auto-promotion scopes
// (auto_merge.contributor_lane.auto_promotion_scope).
const (
	ContributorLaneAutoPromotionScopeHive = "hive"
	ContributorLaneAutoPromotionScopeRepo = "repo"
)

// ContributorLaneAutoPromotionScopes lists the accepted
// auto_promotion_scope values.
var ContributorLaneAutoPromotionScopes = []string{ContributorLaneAutoPromotionScopeHive, ContributorLaneAutoPromotionScopeRepo}

// EffectiveAutoPromotionScope returns the normalized auto_promotion_scope,
// defaulting to ContributorLaneAutoPromotionScopeHive.
func (c ContributorLaneAutoMergeConfig) EffectiveAutoPromotionScope() string {
	scope := strings.ToLower(strings.TrimSpace(c.AutoPromotionScope))
	if scope == "" {
		return ContributorLaneAutoPromotionScopeHive
	}
	return scope
}

// ContributorTierAutoMergeConfig is auto_merge.contributor_tier.*.
type ContributorTierAutoMergeConfig struct {
	// AutoPromoteAfterMerged lets the contributor lane conservatively treat a
	// contributor as trusted after this many recently merged PRs by the same
	// author in the repository, provided that window has no reverts or sentinel
	// alerts — including reverts of those PRs merged by someone else — and
	// the author is not `revoked` in the contributor registry. 0/unset means
	// DefaultContributorTierAutoPromoteAfterMerged;
	// negative disables the ratchet.
	AutoPromoteAfterMerged int `yaml:"auto_promote_after_merged,omitempty" json:"auto_promote_after_merged,omitempty"`
}

// DefaultContributorTierAutoPromoteAfterMerged is the clean merged-PR count
// needed before the contributor lane trusts a contributor automatically.
const DefaultContributorTierAutoPromoteAfterMerged = 5

func (c ContributorTierAutoMergeConfig) EffectiveAutoPromoteAfterMerged() int {
	if c.AutoPromoteAfterMerged < 0 {
		return 0
	}
	if c.AutoPromoteAfterMerged == 0 {
		return DefaultContributorTierAutoPromoteAfterMerged
	}
	return c.AutoPromoteAfterMerged
}

// DefaultContributorLaneRequireTiers is the contributor-lane tier allow-list
// when auto_merge.contributor_lane.require_tiers is unset.
var DefaultContributorLaneRequireTiers = []string{"trusted", "merger"}

// ContributorLaneGrantableTiers are the contributor trust tiers only an
// operator can grant, and so the only values require_tiers accepts.
var ContributorLaneGrantableTiers = []string{"trusted", "merger", "advisor"}

// DefaultContributorLaneSoakMinutes is the contributor-lane soak when
// auto_merge.contributor_lane.soak_minutes is unset: thirty minutes of
// unchanged, green head gives a maintainer who does want to look a window
// without parking reviewed work for hours.
const DefaultContributorLaneSoakMinutes = 30

// DefaultContributorLaneExcludeLabels is the contributor-lane exclude set when
// auto_merge.contributor_lane.exclude_labels is unset.
var DefaultContributorLaneExcludeLabels = []string{"hold", "do-not-merge", "needs-human", "blocked", "needs-rebase"}

func (c ContributorLaneAutoMergeConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

func (c ContributorLaneAutoMergeConfig) EffectiveSoakMinutes() int {
	if c.SoakMinutes <= 0 {
		return DefaultContributorLaneSoakMinutes
	}
	return c.SoakMinutes
}

func (c ContributorLaneAutoMergeConfig) EffectiveRequireReviewerVerdict() bool {
	return c.RequireReviewerVerdict == nil || *c.RequireReviewerVerdict
}

// EffectiveRegistryTiersSufficient reports whether a RequireTiers tier in
// the contributor registry admits a PR without a claim marker (default on).
func (c ContributorLaneAutoMergeConfig) EffectiveRegistryTiersSufficient() bool {
	return c.RegistryTiersSufficient == nil || *c.RegistryTiersSufficient
}

// EffectiveApproveHeldRunsForRegistryTrusted reports whether the contributor
// lane may approve held workflow runs for registry-admitted authors (default on).
func (c ContributorLaneAutoMergeConfig) EffectiveApproveHeldRunsForRegistryTrusted() bool {
	return c.ApproveHeldRunsForRegistryTrusted == nil || *c.ApproveHeldRunsForRegistryTrusted
}

// EffectiveOwnerApprovalReleasesWorkflowFence reports whether a trusted
// merger's explicit approval on the current head lets the contributor lane
// merge a workflow-path PR (default on).
func (c ContributorLaneAutoMergeConfig) EffectiveOwnerApprovalReleasesWorkflowFence() bool {
	return c.OwnerApprovalReleasesWorkflowFence == nil || *c.OwnerApprovalReleasesWorkflowFence
}

func (c ContributorLaneAutoMergeConfig) RepoSet() map[string]bool {
	return repoListSet(c.Repos)
}

func (c ContributorLaneAutoMergeConfig) ExcludeLabelSet() map[string]bool {
	labels := c.ExcludeLabels
	if labels == nil {
		labels = DefaultContributorLaneExcludeLabels
	}
	set := make(map[string]bool, len(labels))
	for _, label := range labels {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			continue
		}
		set[label] = true
	}
	return set
}

// RequireTierSet returns the normalized require_tiers set, falling back to
// DefaultContributorLaneRequireTiers when none is configured.
func (c ContributorLaneAutoMergeConfig) RequireTierSet() map[string]bool {
	tiers := c.RequireTiers
	set := make(map[string]bool, len(tiers))
	for _, tier := range tiers {
		tier = strings.ToLower(strings.TrimSpace(tier))
		if tier != "" {
			set[tier] = true
		}
	}
	if len(set) == 0 {
		for _, tier := range DefaultContributorLaneRequireTiers {
			set[tier] = true
		}
	}
	return set
}

// EffectiveRequireTiers returns RequireTierSet as a sorted list for display.
func (c ContributorLaneAutoMergeConfig) EffectiveRequireTiers() []string {
	set := c.RequireTierSet()
	out := make([]string, 0, len(set))
	for tier := range set {
		out = append(out, tier)
	}
	sort.Strings(out)
	return out
}

// IsContributorLaneGrantableTier reports whether tier is one an operator
// must grant (see ContributorLaneGrantableTiers).
func IsContributorLaneGrantableTier(tier string) bool {
	tier = strings.ToLower(strings.TrimSpace(tier))
	for _, t := range ContributorLaneGrantableTiers {
		if tier == t {
			return true
		}
	}
	return false
}

func (c ContributorLaneAutoMergeConfig) Validate() error {
	if c.SoakMinutes < 0 {
		return fmt.Errorf("auto_merge.contributor_lane.soak_minutes must be 0 (default 30) or greater, got %d", c.SoakMinutes)
	}
	for _, tier := range c.RequireTiers {
		if !IsContributorLaneGrantableTier(tier) {
			return fmt.Errorf("auto_merge.contributor_lane.require_tiers: %q is not an operator-granted tier (allowed: %s)", tier, strings.Join(ContributorLaneGrantableTiers, ", "))
		}
	}
	if scope := c.EffectiveAutoPromotionScope(); scope != ContributorLaneAutoPromotionScopeHive && scope != ContributorLaneAutoPromotionScopeRepo {
		return fmt.Errorf("auto_merge.contributor_lane.auto_promotion_scope: %q is not valid (allowed: %s)", c.AutoPromotionScope, strings.Join(ContributorLaneAutoPromotionScopes, ", "))
	}
	return nil
}

func (c ContributorTierAutoMergeConfig) Validate() error {
	return nil
}

// DefaultAutoMergeMinHeadAge is the fail-closed post-push quiet period used
// when auto_merge.min_head_age is unset.
const DefaultAutoMergeMinHeadAge = 3 * time.Minute

// DefaultTrustedBotAuthors is the TrustedBotAuthors value when the operator
// declares none. Only dependabot: its PRs are single-dependency bumps whose
// safety is entirely established by the repo's own CI, which the sweep gates on.
var DefaultTrustedBotAuthors = []string{"dependabot[bot]"}

// KnownBotAuthors are dependency/maintenance bots the dashboard offers as
// one-click toggles for TrustedBotAuthors. Only DefaultTrustedBotAuthors are on
// by default; the rest are listed so an operator can enable them without
// having to know the exact login spelling.
var KnownBotAuthors = []string{
	"dependabot[bot]",
	"renovate[bot]",
	"mergeraptor[bot]",
	"pre-commit-ci[bot]",
	"github-actions[bot]",
}

var DefaultTrustedAuthorExcludeLabels = []string{"hold", "do-not-merge", "needs-human"}

// TrustedBotAuthorSet returns the lower-cased membership set of bot logins the
// self-authored sweep may merge. nil TrustedBotAuthors → DefaultTrustedBotAuthors;
// an explicit empty list → empty set (lane disabled).
func (a AutoMergeConfig) TrustedBotAuthorSet() map[string]bool {
	src := a.TrustedBotAuthors
	if src == nil {
		src = DefaultTrustedBotAuthors
	}
	set := make(map[string]bool, len(src))
	for _, login := range src {
		login = strings.ToLower(strings.TrimSpace(login))
		if login == "" {
			continue
		}
		set[login] = true
	}
	return set
}

// TrustedBotSkipsReview reports whether the review swarm's verdict is
// advisory for trusted-bot lane PRs (auto_merge.trusted_bot_skip_review,
// default true).
func (a AutoMergeConfig) TrustedBotSkipsReview() bool {
	return a.TrustedBotSkipReview == nil || *a.TrustedBotSkipReview
}

func (t TrustedAuthorAutoMergeConfig) EffectiveRequireRole() string {
	role := strings.ToLower(strings.TrimSpace(t.RequireRole))
	if role == "" {
		return RoleMerger
	}
	return role
}

func (t TrustedAuthorAutoMergeConfig) EffectiveRequireGitHubPermission() bool {
	return t.RequireGitHubPermission == nil || *t.RequireGitHubPermission
}

func (t TrustedAuthorAutoMergeConfig) RepoSet() map[string]bool {
	return repoListSet(t.Repos)
}

func (t TrustedAuthorAutoMergeConfig) ExcludeLabelSet() map[string]bool {
	labels := t.ExcludeLabels
	if labels == nil {
		labels = DefaultTrustedAuthorExcludeLabels
	}
	set := make(map[string]bool, len(labels))
	for _, label := range labels {
		label = strings.ToLower(strings.TrimSpace(label))
		if label == "" {
			continue
		}
		set[label] = true
	}
	return set
}

func (t TrustedAuthorAutoMergeConfig) Validate() error {
	if !t.Enabled {
		return nil
	}
	role := t.EffectiveRequireRole()
	if role != RoleMerger && role != RoleOwner {
		return fmt.Errorf("auto_merge.trusted_authors.require_role must be %q or %q, got %q", RoleMerger, RoleOwner, t.RequireRole)
	}
	return nil
}

func (a AutoMergeConfig) AllowUnprotectedBaseSet() map[string]bool {
	return repoListSet(a.AllowUnprotectedBase)
}

func (a AutoMergeConfig) NoCIOKSet() map[string]bool {
	return repoListSet(a.NoCIOK)
}

// HumanMergePathsFor returns the human-merge path patterns configured for repo
// (owner/repo, matched case-insensitively), or nil when none are set.
func (a AutoMergeConfig) HumanMergePathsFor(repo string) []string {
	repo = strings.TrimSpace(repo)
	for k, patterns := range a.HumanMergePaths {
		if strings.EqualFold(strings.TrimSpace(k), repo) && len(patterns) > 0 {
			return patterns
		}
	}
	return nil
}

// HumanMergeTitlePrefixesEffective returns auto_merge.human_merge_title_prefixes
// with the default applied when the key is unset (nil). An explicit empty
// list stays empty.
func (a AutoMergeConfig) HumanMergeTitlePrefixesEffective() []string {
	if a.HumanMergeTitlePrefixes == nil {
		return append([]string(nil), prstage.DefaultHumanMergeTitlePrefixes...)
	}
	return append(make([]string, 0, len(a.HumanMergeTitlePrefixes)), a.HumanMergeTitlePrefixes...)
}

// HumanMergeLabelsEffective returns auto_merge.human_merge_labels with the
// default applied when the key is unset (nil). An explicit empty list stays
// empty.
func (a AutoMergeConfig) HumanMergeLabelsEffective() []string {
	if a.HumanMergeLabels == nil {
		return append([]string(nil), prstage.DefaultHumanMergeLabels...)
	}
	return append(make([]string, 0, len(a.HumanMergeLabels)), a.HumanMergeLabels...)
}

// HumanMergeRule is the configured human-merge rule the automerge lanes
// and the dashboard share.
func (a AutoMergeConfig) HumanMergeRule() prstage.HumanMergeRule {
	return prstage.HumanMergeRule{TitlePrefixes: a.HumanMergeTitlePrefixesEffective(), Labels: a.HumanMergeLabelsEffective()}
}

// RequireCurrentBaseFor reports whether the automerge lanes must see a head
// that contains the current base tip before merging into repo (owner/repo,
// matched case-insensitively). Resolution order: an explicit
// auto_merge.require_current_base entry (on, strict), then
// auto_merge.skip_current_base (off), then
// auto_merge.require_current_base_default (unset means off).
func (a AutoMergeConfig) RequireCurrentBaseFor(repo string) bool {
	key := strings.ToLower(strings.TrimSpace(repo))
	if key == "" {
		return false
	}
	if v := a.CurrentBaseOverrideFor(key); v != nil {
		return *v
	}
	return a.CurrentBaseDefaultEnabled()
}

// CurrentBaseDefaultEnabled reports auto_merge.require_current_base_default
// with its unset value resolved (off).
func (a AutoMergeConfig) CurrentBaseDefaultEnabled() bool {
	return a.RequireCurrentBaseDefault != nil && *a.RequireCurrentBaseDefault
}

// CurrentBaseOverrideFor returns the explicit per-repo setting of the
// current-base gate: true when repo is in auto_merge.require_current_base,
// false when it is in auto_merge.skip_current_base (and not in the former),
// nil when the repo inherits the hive-wide default.
func (a AutoMergeConfig) CurrentBaseOverrideFor(repo string) *bool {
	key := strings.ToLower(strings.TrimSpace(repo))
	if key == "" {
		return nil
	}
	if repoListSet(a.RequireCurrentBase)[key] {
		v := true
		return &v
	}
	if repoListSet(a.SkipCurrentBase)[key] {
		v := false
		return &v
	}
	return nil
}

// SetCurrentBaseOverride records the dashboard's per-repo tri-state for the
// current-base gate: true adds repo to require_current_base, false adds it
// to skip_current_base, nil removes it from both so it inherits the default.
// The repo is removed from the other list in every case, so a repo is never
// in both. repo should be owner/repo; matching is case-insensitive.
func (a *AutoMergeConfig) SetCurrentBaseOverride(repo string, value *bool) {
	if a == nil {
		return
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return
	}
	drop := func(list []string) []string {
		out := list[:0:0]
		for _, r := range list {
			if !strings.EqualFold(strings.TrimSpace(r), repo) {
				out = append(out, r)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	a.RequireCurrentBase = drop(a.RequireCurrentBase)
	a.SkipCurrentBase = drop(a.SkipCurrentBase)
	switch {
	case value == nil:
	case *value:
		a.RequireCurrentBase = append(a.RequireCurrentBase, repo)
	default:
		a.SkipCurrentBase = append(a.SkipCurrentBase, repo)
	}
}

// RequireCurrentBaseStrictFor reports whether repo is explicitly listed in
// auto_merge.require_current_base. A strict repo never merges a head the App
// could not bring up to date; a repo gated only by the default falls back to
// merging the green head as tested when update-branch is unavailable.
func (a AutoMergeConfig) RequireCurrentBaseStrictFor(repo string) bool {
	return repoListSet(a.RequireCurrentBase)[strings.ToLower(strings.TrimSpace(repo))]
}

// MergeForwardTrustedHumanFor reports whether repo (owner/repo, matched
// case-insensitively) is listed in auto_merge.merge_forward_trusted_human.
func (a AutoMergeConfig) MergeForwardTrustedHumanFor(repo string) bool {
	return repoListSet(a.MergeForwardTrustedHuman)[strings.ToLower(strings.TrimSpace(repo))]
}

// SquashOnlyFor reports whether repo (owner/repo, matched case-insensitively)
// is listed in auto_merge.squash_only.
func (a AutoMergeConfig) SquashOnlyFor(repo string) bool {
	return repoListSet(a.SquashOnly)[strings.ToLower(strings.TrimSpace(repo))]
}

// RequiredCheckSet returns the global config-declared required-status-check set
// as a membership map, and whether the global config actually declared one.
// Empty/unset RequiredChecks returns (nil, false) — "not config-declared" — so
// callers can distinguish that from a genuinely empty required set discovered
// from GitHub. Entries are matched by exact string equality against
// status-context / check-run names.
func (a AutoMergeConfig) RequiredCheckSet() (map[string]bool, bool) {
	return requiredCheckSetFromList(a.RequiredChecks, false)
}

// RequiredCheckSetForRepo returns the per-repo required-check override for repo
// when one is configured, otherwise the global RequiredCheckSet. Repo may be a
// bare name or owner/repo; configured keys are matched case-insensitively by
// exact owner/repo or by bare repo name. An explicit per-repo empty list is a
// known empty set.
func (a AutoMergeConfig) RequiredCheckSetForRepo(repo string) (map[string]bool, bool) {
	repo = strings.TrimSpace(repo)
	bare := repo
	if i := strings.LastIndex(bare, "/"); i >= 0 {
		bare = bare[i+1:]
	}
	for key, cfg := range a.Repos {
		if strings.EqualFold(strings.TrimSpace(key), repo) {
			return requiredCheckSetFromRepoConfig(a, cfg)
		}
	}
	for key, cfg := range a.Repos {
		kBare := strings.TrimSpace(key)
		if i := strings.LastIndex(kBare, "/"); i >= 0 {
			kBare = kBare[i+1:]
		}
		if bare != "" && strings.EqualFold(kBare, bare) {
			return requiredCheckSetFromRepoConfig(a, cfg)
		}
	}
	return a.RequiredCheckSet()
}

func requiredCheckSetFromRepoConfig(a AutoMergeConfig, cfg AutoMergeRepoConfig) (map[string]bool, bool) {
	if cfg.RequiredChecks == nil {
		return a.RequiredCheckSet()
	}
	return requiredCheckSetFromList(cfg.RequiredChecks, true)
}

func requiredCheckSetFromList(checks []string, declaredEmptyKnown bool) (map[string]bool, bool) {
	if len(checks) == 0 {
		if declaredEmptyKnown {
			return map[string]bool{}, true
		}
		return nil, false
	}
	set := make(map[string]bool, len(checks))
	for _, name := range checks {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		set[name] = true
	}
	if len(set) == 0 && !declaredEmptyKnown {
		return nil, false
	}
	return set, true
}

func (a AutoMergeConfig) EffectiveMinHeadAge() time.Duration {
	if a.MinHeadAge > 0 {
		return a.MinHeadAge
	}
	return DefaultAutoMergeMinHeadAge
}

// SelfAuthoredEnabled reports whether the App-self-merge sweep is on for this
// hive. Default ON (nil == enabled): see AutoMergeConfig.SelfAuthored.
func (a AutoMergeConfig) SelfAuthoredEnabled() bool {
	return a.SelfAuthored == nil || *a.SelfAuthored
}

// ACMMLevelOrZero returns the configured ACMM level, or 0 when unset. It is the
// convenience the effective-fail-mode and other level-gated lookups use so they
// need not repeat the nil-pointer dance on cfg.ACMMLevel.
func (c *Config) ACMMLevelOrZero() int {
	if c == nil || c.ACMMLevel == nil {
		return 0
	}
	return *c.ACMMLevel
}

// SelfAuthoredAutoMergeAllowed reports whether the App-self-merge sweep may
// run at all for this hive, given its ACMM level. Both conditions must hold:
// the auto_merge.self_authored flag must be ON (SelfAuthoredEnabled) AND the
// hive's ACMM level must be at or above SelfMergeMinACMMLevel. A nil/unset
// ACMM level is treated as NOT high enough (fail closed) — an operator who
// has not explicitly opted a hive into a high ACMM level never gets
// self-merge by accident.
func (a AutoMergeConfig) SelfAuthoredAutoMergeAllowed(acmmLevel *int) bool {
	if !a.SelfAuthoredEnabled() {
		return false
	}
	if acmmLevel == nil {
		return false
	}
	return *acmmLevel >= SelfMergeMinACMMLevel
}

// DefaultEscalationThreshold matches escalation.DefaultThreshold; duplicated
// here (a constant, checked by test) to avoid a config→escalation import.
const DefaultEscalationThreshold = 3

// DefaultMaxParallelReviews matches review.DefaultMaxParallelReviews; duplicated
// here to avoid a config→review import cycle.
const DefaultMaxParallelReviews = 5

// EffectiveMaxParallelReviews resolves the review fan-out width.
func (r ReviewConfig) EffectiveMaxParallelReviews() int {
	if r.MaxParallelReviews > 0 {
		return r.MaxParallelReviews
	}
	return DefaultMaxParallelReviews
}

// FixHumanPRsEnabled reports whether review.fix_human_prs is on for PRs the
// hive's own agents did not open (see FixHumanPRs: it no longer permits a
// push). Nil (never set) and an explicit false both
// mean no: pushing to someone else's branch is a power to grant deliberately.
func (r ReviewConfig) FixHumanPRsEnabled() bool {
	return r.FixHumanPRs != nil && *r.FixHumanPRs
}

// reviewFixHumanPRsMigrationLogOnce keeps the upgrade notice to one line per
// process. Load runs at boot and on every config reload, and until the next
// Save materialises the migrated value each reload would repeat it.
var reviewFixHumanPRsMigrationLogOnce sync.Once

// MigrateReviewFixHumanPRs is the upgrade step for review.fix_human_prs
// (hivecommons/hive#8421). Before that setting existed, review.all_authors
// alone made the fixer agent push commits onto every changes_requested PR,
// whoever opened it. The stored value is kept for audit/UI continuity even
// though fix dispatch now still requires hive authorship, so:
//
//   - all_authors true and fix_human_prs never set: fix_human_prs becomes an
//     explicit true, logged once, so the dashboard shows the legacy state and
//     the operator can turn it off deliberately.
//   - anything else (new hives, all_authors off): left nil, which reads as
//     false. An explicit false is never touched.
//
// Every other review field is left exactly as the operator set it. Returns
// true when it changed the config.
func (c *Config) MigrateReviewFixHumanPRs() bool {
	if c == nil || !c.Review.AllAuthors || c.Review.FixHumanPRs != nil {
		return false
	}
	enabled := true
	c.Review.FixHumanPRs = &enabled
	reviewFixHumanPRsMigrationLogOnce.Do(func() {
		log.Printf("[config] migrating review.fix_human_prs: all_authors is on and fix_human_prs was never set, so it is now stored as true for audit/UI continuity. Review-fix pushes still require hive authorship; turn the legacy setting off under Features > Review Gate > Reviewers if it is not wanted.")
	})
	return true
}

// reviewAllAuthorsDeprecationLogOnce keeps the deprecation notice to one
// line per process across boot and every reload.
var reviewAllAuthorsDeprecationLogOnce sync.Once

// WarnDeprecatedReviewAllAuthors logs once when review.all_authors is set.
// The knob is a no-op: every open PR is reviewed whenever review is on
// (hivecommons/hive#12974). The value is left in place for audit/UI
// continuity and for MigrateReviewFixHumanPRs. Returns true when the knob
// is set.
func (c *Config) WarnDeprecatedReviewAllAuthors() bool {
	if c == nil || !c.Review.AllAuthors {
		return false
	}
	reviewAllAuthorsDeprecationLogOnce.Do(func() {
		log.Printf("[config] review.all_authors is deprecated and has no effect: the review swarm reviews every open PR regardless of author whenever review is on (require_approval and fan_out). Remove it from hive.yaml.")
	})
	return true
}

// EffectiveThreshold resolves the configured threshold with its default.
func (e EscalationConfig) EffectiveThreshold() int {
	if e.Threshold > 0 {
		return e.Threshold
	}
	return DefaultEscalationThreshold
}

// DefaultStaleHoldAfter is how long a held PR may stay all green before the
// hive raises it, when escalation.stale_hold_after is unset.
const DefaultStaleHoldAfter = 2 * time.Hour

// StaleHoldAfterEnv overrides escalation.stale_hold_after.
const StaleHoldAfterEnv = "HIVE_STALE_HOLD_AFTER"

// staleHoldOff is the spelling that disables the stale-hold signal or the
// release-when-green label.
const staleHoldOff = "off"

// DefaultStaleHoldLabels are the hold labels the stale-hold signal watches
// when escalation.stale_hold_labels is unset.
var DefaultStaleHoldLabels = []string{"hold", "do-not-merge/hold"}

// DefaultReleaseWhenGreenLabel is the opt-in release label when
// escalation.release_when_green_label is unset.
const DefaultReleaseWhenGreenLabel = "hold/until-green"

// EffectiveStaleHoldAfter resolves the stale-hold threshold: the
// HIVE_STALE_HOLD_AFTER value read through getenv (nil means os.Getenv)
// wins over the config value, which wins over DefaultStaleHoldAfter. Zero
// means disabled. An unparsable or negative value falls back to the next
// source rather than disabling the signal by accident.
func (e EscalationConfig) EffectiveStaleHoldAfter(getenv func(string) string) time.Duration {
	if getenv == nil {
		getenv = os.Getenv
	}
	for _, raw := range []string{getenv(StaleHoldAfterEnv), e.StaleHoldAfter} {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if strings.EqualFold(v, staleHoldOff) || v == "0" {
			return 0
		}
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			return d
		}
	}
	return DefaultStaleHoldAfter
}

// EffectiveStaleHoldLabels resolves the watched hold labels.
func (e EscalationConfig) EffectiveStaleHoldLabels() []string {
	var out []string
	for _, l := range e.StaleHoldLabels {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	if len(out) == 0 {
		return append([]string(nil), DefaultStaleHoldLabels...)
	}
	return out
}

// EffectiveReleaseWhenGreenLabel resolves the opt-in release label; "" means
// releases are disabled.
func (e EscalationConfig) EffectiveReleaseWhenGreenLabel() string {
	v := strings.TrimSpace(e.ReleaseWhenGreenLabel)
	switch {
	case v == "":
		return DefaultReleaseWhenGreenLabel
	case strings.EqualFold(v, staleHoldOff):
		return ""
	}
	return v
}

// RecommendationsConfig controls the hive's "what should I merge next?" issue.
//
// This exists for a repository whose maintainers do NOT want the hive merging
// anything — the common case when trust is still being earned. A hive that may
// not merge can still do the expensive part of the work: read every open PR,
// establish which ones are actually mergeable right now, and put that answer
// somewhere a person can act on in one sitting. The issue is rewritten in
// place on a cadence, so it is one notification, not a stream.
type RecommendationsConfig struct {
	// Enabled turns the recommendations issue on. Off by default: opening an
	// issue in someone's repository is not something to do uninvited.
	Enabled bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repos limits which repositories get an issue. Empty means every
	// repository the hive already watches that has open PRs.
	Repos []string `yaml:"repos,omitempty" json:"repos,omitempty"`
	// Labels are applied when the issue is first opened. They are never
	// re-applied on an update, so a maintainer who removes one keeps it
	// removed. The labels must already exist in the repository — a hive does
	// not invent labels in someone else's taxonomy (the same rule
	// HumanDecisionLabel follows).
	Labels []string `yaml:"labels,omitempty" json:"labels,omitempty"`
	// MinReadyToOpen is how many mergeable PRs must exist before the hive
	// opens the issue for the first time. It defaults to 1: an issue that
	// opens saying "nothing is ready" is noise. Once the issue exists it is
	// kept current regardless, including when the answer becomes "nothing is
	// ready right now" — that is a useful state to be able to read.
	MinReadyToOpen int `yaml:"min_ready_to_open,omitempty" json:"min_ready_to_open,omitempty"`
}
