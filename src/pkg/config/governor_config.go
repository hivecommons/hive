package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stageengine"
	"gopkg.in/yaml.v3"
)

type GovernorConfig struct {
	// CI is governor.ci (hivecommons/hive#16603); see GovernorCIConfig.
	CI GovernorCIConfig `yaml:"ci,omitempty" json:"ci,omitempty"`
	// CIPressureSetting is governor.ci_pressure (hivecommons/hive#22649); read
	// it through CIPressure(), which applies the defaults.
	CIPressureSetting    CIPressureConfig      `yaml:"ci_pressure,omitempty" json:"ci_pressure,omitzero"`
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
	// CIFailureWebhookKick reacts to webhook CI failures without waiting
	// for a sweep. Cooldown bounds kicks per PR head (default 600 seconds).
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
	// DependencyBotRebaseAfterS is how long a dependency-bot PR may sit
	// behind or conflicting with its base before the dependency-bot sweep
	// treats a bot that stopped rebasing it as stranded: it asks the bot to
	// rebase (write-back kind bot_rebase_request) and, one more window later
	// with the head unchanged, hands the PR to a person. Seconds; 0 or unset
	// means DefaultDependencyBotRebaseAfterS (4 hours).
	DependencyBotRebaseAfterS int `yaml:"dependency_bot_rebase_after_s,omitempty" json:"dependency_bot_rebase_after_s,omitempty"`
	// MergeTrainStallWarnS is the stalled-train warning threshold in seconds
	// (default DefaultMergeTrainStallWarnS; explicit zero disables warnings;
	// hivecommons/hive#15395).
	MergeTrainStallWarnS   int  `yaml:"merge_train_stall_warn_s,omitempty"`
	mergeTrainStallWarnSet bool `yaml:"-" json:"-"`
	// MergeGateSelfSatisfyEnabled is the kill switch for the Prow merge-gate
	// self-satisfaction pass (P0-1): nil means on, false disables it
	// everywhere.
	MergeGateSelfSatisfyEnabled *bool `yaml:"merge_gate_self_satisfy_enabled,omitempty" json:"merge_gate_self_satisfy_enabled,omitempty"`
	// MergeGateSelfSatisfyStage050 extends the pass to PRs parked at
	// stage/050-review-pending (hivecommons/hive#24363). nil/false (the
	// default) keeps the pass at 080/095/100; every other gate still
	// applies, so an operator opts in deliberately.
	MergeGateSelfSatisfyStage050 *bool `yaml:"merge_gate_self_satisfy_stage_050,omitempty" json:"merge_gate_self_satisfy_stage_050,omitempty"`
	// FlowBalance is the deterministic auto-balancer (hivecommons/hive#22459):
	// it suggests cadence changes between modes by agent class; a person
	// applies them from the dashboard. See flow_balance.go.
	FlowBalance FlowBalanceConfig `yaml:"flow_balance,omitempty" json:"flow_balance,omitzero"`
	// StackedPRs is governor.stacked_prs (hivecommons/hive#22615): how the
	// governor recognises a PR another open PR carries (a stack PR) and
	// stops treating it as red work of its own. On by default; see
	// StackedPRsConfig.
	StackedPRs StackedPRsConfig `yaml:"stacked_prs,omitempty" json:"stacked_prs,omitzero"`
	// ProducerHold records the state of Drain mode (hivecommons/hive#22459):
	// while engaged, every producing agent is paused in every governor mode and
	// the previous cadences are saved here so release restores them exactly.
	// See producer_hold.go.
	ProducerHold ProducerHoldConfig `yaml:"producer_hold,omitempty" json:"producer_hold,omitzero"`
	// DrainExemptRoles names the roles Drain mode never holds, on any path
	// (hivecommons/hive#26131). nil means DefaultDrainExemptRoles
	// (brainstorm); a configured list replaces the default, and an empty
	// list exempts nothing. See Config.DrainExempt.
	DrainExemptRoles *[]string `yaml:"drain_exempt_roles,omitempty" json:"drain_exempt_roles,omitempty"`
	// ProducerMaxIssues is governor.producer_max_issues (hivecommons/hive
	// #28748): the hive's cap on how many issues one producer turn files,
	// read by the workers through GET /api/contribute/producer-allowed and
	// by the hive's own agents in their kick. nil (the default) means the
	// hive states no number and the worker's own HIVE_PRODUCER_MAX_ISSUES
	// stays the only cap; an explicit value below 1 is refused at load. See
	// producer_max_issues.go.
	ProducerMaxIssues *int `yaml:"producer_max_issues,omitempty" json:"producer_max_issues,omitempty"`
	// ProducerMaxIssuesByRole overrides ProducerMaxIssues per role
	// (governor.producer_max_issues_by_role). A role with no entry reads
	// the global number; each entry must be at least 1. Read through
	// GovernorConfig.ProducerMaxIssuesFor.
	ProducerMaxIssuesByRole map[string]int `yaml:"producer_max_issues_by_role,omitempty" json:"producer_max_issues_by_role,omitempty"`
	// ProducerRepoWeighting is governor.producer_repo_weighting
	// (hivecommons/hive#28991): producers favour the repositories with room.
	// Off by default. See producer_repo_weighting.go.
	ProducerRepoWeighting ProducerRepoWeightingConfig `yaml:"producer_repo_weighting,omitempty" json:"producer_repo_weighting,omitzero"`
	// ClankerCadenceClasses names the queue-effect classes whose Clanker-run
	// roles follow the governor's cadence per mode (hivecommons/hive#26195).
	// nil means DefaultClankerCadenceClasses (produces); a configured list
	// replaces the default, and an empty list turns the gate off. See
	// Config.ClankerCadenceApplies.
	ClankerCadenceClasses *[]string `yaml:"clanker_cadence_classes,omitempty" json:"clanker_cadence_classes,omitempty"`
	// MergeGateSelfSatisfySoak is how long a PR (and its current head) must
	// have existed before the pass may apply `lgtm`+`approved`. nil means
	// DefaultMergeGateSelfSatisfySoak; 0 explicitly disables the pass.
	MergeGateSelfSatisfySoak *time.Duration `yaml:"merge_gate_self_satisfy_soak,omitempty" json:"merge_gate_self_satisfy_soak,omitempty"`
	// MergeGateSelfSatisfyMaxPerPass caps how many PRs one sweep pass
	// labels. 0 or unset means DefaultMergeGateSelfSatisfyMaxPerPass.
	MergeGateSelfSatisfyMaxPerPass int  `yaml:"merge_gate_self_satisfy_max_per_pass,omitempty" json:"merge_gate_self_satisfy_max_per_pass,omitempty"`
	ConserveIntervalMultiplier     int  `yaml:"conserve_interval_multiplier,omitempty"`
	OptionalSweepEveryNCycles      int  `yaml:"optional_sweep_every_n_cycles,omitempty"`
	APIBudgetPacing                bool `yaml:"api_budget_pacing,omitempty" json:"api_budget_pacing,omitempty"` // spread GitHub calls over the rate-limit window; off by default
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
	// Reroute tunes redispatching a returned PR to another online clanker.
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

	// AutoCloseSuperseded closes only hive-authored PRs superseded by a
	// different merged PR. A person's PR still needs their decision.
	AutoCloseSuperseded *bool `yaml:"auto_close_superseded,omitempty" json:"auto_close_superseded,omitempty"`

	// Review tunes what the governor does with the review swarm's verdicts
	// on the hive's own PRs. See GovernorReviewConfig.
	Review GovernorReviewConfig `yaml:"review,omitempty" json:"review,omitempty"`

	// ReviewerBackend picks how the one-shot reviewer turns (Let hive decide
	// and grounded chat) reach a model: auto (default), http or claude-cli.
	// See ResolveReviewerTurn in reviewer_backend.go.
	ReviewerBackend string `yaml:"reviewer_backend,omitempty" json:"reviewer_backend,omitempty"`

	// Hotspot* tune the merge-hotspot advisor. Zero values use the defaults;
	// disabling issues keeps reporting enabled without filing on GitHub.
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
	// KickNoProgress configures the no-progress kick ledger
	// (hivecommons/hive#22337): when the SAME prompt against the SAME head
	// produces the SAME non-progressing outcome escalate_after times in a
	// row, the agent's item is parked needs-human and that key is not
	// re-kicked until it changes. Default ON; see KickNoProgressConfig.
	KickNoProgress KickNoProgressConfig `yaml:"kick_no_progress,omitempty" json:"kick_no_progress,omitempty"`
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

// FleetReportConfig controls upstream fleet self-reporting.
type FleetReportConfig struct {
	// FileUpstream is the legacy explicit opt-in to create/comment on the
	// report repo. Kept for existing hive.yaml files; Enabled supersedes it.
	FileUpstream bool `yaml:"file_upstream,omitempty" json:"file_upstream,omitempty"`
	// Enabled is the tri-state switch. nil = default: ON for hub-managed
	// spokes and OFF for self-hosted hives. An explicit false wins over
	// file_upstream.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// Repo is the owner/name the reports are filed on. Empty = hivecommons/hive.
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
	// MaxPerDay caps new issues this hive may open per 24h. 0 = default 5.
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

type FleetConfig struct {
	RunWaitAmberSeconds int64 `yaml:"run_wait_amber_seconds,omitempty" json:"run_wait_amber_seconds,omitempty"`
}

// IncludesOwners resolves include_owners: nil defaults to true.
func (f FleetReportConfig) IncludesOwners() bool {
	return f.IncludeOwners == nil || *f.IncludeOwners
}

// DefaultFleetReportRepo is where self-reports land unless overridden.
const DefaultFleetReportRepo = "hivecommons/hive"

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
	// off. It does not admit issues to tier 0 on its own.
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
	// Debounce holds a PR's stage-label move until the stage the hive wants
	// has stayed the same for this long (a Go duration, hivecommons/hive
	// #22942), so a PR that bounces between two stages does not restart
	// the repository's labeled/unlabeled workflows on every bounce. The
	// stage record moves at once; only the label lags. Terminal moves, a
	// move into the merge queue, a move away from a stage whose label means
	// the hive approved the head (080/095/100) and a PR's first stage label
	// are never held. Role, author-kind, stage/stalled, DCO, merge-method
	// and model labels are written as before; while a stage move is held,
	// only the stage label waits. Unset or "0" is off (the default):
	// every move is written at once, as before. Read it through
	// StageLabelDebounce. Serialize an empty value so a hosted dashboard save
	// can turn off debounce even when the seed sets a positive duration.
	Debounce string `yaml:"debounce"`
	// ContributorGraceOnline is how long after the nudge an ONLINE
	// contributor (relay heartbeat within presence_window) has to push a new
	// head before the hive adopts the PR (default 2h). It also bounds how long
	// one worker's "nothing to change" report withholds a pull request that
	// still needs work, and how long an agent's deferral stands.
	ContributorGraceOnline string `yaml:"contributor_grace_online,omitempty"`
	// ContributorGraceOffline is the same grace for an offline or external
	// author who only got the GitHub comment (default 15m): an online
	// clanker keeps its claim; an offline one gets fifteen minutes.
	ContributorGraceOffline string `yaml:"contributor_grace_offline,omitempty"`
	// AbandonAfter is the stale contributor PR idle clock: how long a
	// contributor PR parked at 071 needs-author or at an adoption-stalled
	// 085 may sit with no outside activity (head push, comment or review by
	// anyone but the hive) before its stage record is flagged abandoned —
	// read as "abandoned Nd: <blocker>", routed to the "Stale: close or take
	// over" review group, given a recommend-only close-or-take-over delegate
	// rule, and named on the issue it locks (withheld covering_pr_stalled).
	// The stage is unchanged. Unset or "0" is off (the default): nothing
	// changes.
	AbandonAfter string `yaml:"abandon_after,omitempty"`
	// AbandonAfterTrusted is the same idle clock for a trusted
	// contributor: an author the hive trusts only through the contributor
	// tier (role/trusted from the registry or a claim), with no maintainer
	// signal (dashboard.authorized_users, an OWNER / MEMBER / COLLABORATOR
	// association, the hive's own identities, the App, a trusted bot).
	// Unset or "0" never flags such a PR (the default, as before). It
	// applies only while abandon_after is on, and is never shorter than
	// abandon_after: a lower value reads as abandon_after. Maintainers'
	// PRs are never flagged either way.
	AbandonAfterTrusted string `yaml:"abandon_after_trusted,omitempty"`
	// AbandonCloseRepos opts repositories (owner/repo or bare name) into
	// closing an abandoned contributor PR: a warning notice first, then a
	// close with a "reopen if that's wrong" comment once
	// AbandonCloseGrace passes with no outside activity, no hold and no
	// keep-open label. Only at ACMM L6 (Autonomous), like
	// supersession_sweep.close_contributor_prs. Empty (the default) never
	// closes; it needs abandon_after set as well.
	AbandonCloseRepos []string `yaml:"abandon_close_repos,omitempty"`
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
	// CoveredKeepOpen opts this hive into keeping an open issue at
	// stage/040-covered-by-pr after every covering PR merged, instead of
	// restaging it per its remaining ask (hivecommons/hive#25910). A hive
	// that deliberately parks finished RFCs at 040 sets this; the per-issue
	// `hive/keep-open` label is the same opt-out one issue at a time. nil
	// (the default) restages: an issue whose covering PRs are all merged
	// leaves 040 on the next pass, to 045-needs-decision when its remainder
	// is a person's decision or 010-actionable when it is agent work. The
	// restage never closes an issue.
	CoveredKeepOpen *bool `yaml:"covered_keep_open,omitempty"`
	// Engine configures the central stage engine (ADR-0025,
	// hivecommons/hive#12999) every stage write goes through.
	Engine StageEngineConfig `yaml:"engine"`
}

// KeepsCoveredOpen reports whether governor.labels.stage.covered_keep_open
// is set: this hive keeps merged-cover issues resting at 040 instead of
// restaging them (hivecommons/hive#25910).
func (s StageLabelsConfig) KeepsCoveredOpen() bool {
	return s.CoveredKeepOpen != nil && *s.CoveredKeepOpen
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
	// OfflineGrace retries a failed adoption replay once the author's
	// clanker remains offline for this duration (default 30m).
	OfflineGrace string `yaml:"offline_grace,omitempty"`
	// RebaseAttemptTimeout is how long one fixer rebase attempt on an
	// adopted (or otherwise hive-owned) conflicting PR may wait for the
	// fixer's push, from the delivery of the first fixer kick that carried
	// it, before it counts as failed and the next attempt is dispatched;
	// past the attempt cap an in-place adoption re-homes to a hive-owned
	// superseding PR at once (default 15m;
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
	// AdoptionMaintainerPolicyAsk puts the question to the owner first (an
	// Adopt action on the row) and adopts when it goes unanswered (#27329);
	// AdoptionMaintainerPolicyNever is the pre-#14524 rule: the hive never
	// takes a maintainer's PR over and releases any adoption of one.
	MaintainerPolicy string `yaml:"maintainer_policy,omitempty"`
	// AskWait is how long the maintainer_policy: ask question stays open
	// before the hive adopts, counted from when it was asked
	// (hivecommons/hive#27407). Unset or invalid reads as the wait the author
	// got (after_offline, after_unregistered or contributor_grace_*); "0" sets
	// no deadline while the author's relay is connected and making progress
	// (offline: after_offline, #29304; connected but idle: ask_idle, #29407).
	AskWait string `yaml:"ask_wait,omitempty"`
	// AskIdle bounds an ask_wait "0" question whose author's relay is
	// connected but pushes and says nothing (hivecommons/hive#29407: four
	// returned-to-contributor rows sat claim-pinned for 17h on relays that
	// heartbeated the whole time). Counted from the question or the author's
	// last word on the pull request, whichever is later; a push or a comment
	// from the author moves it. Unset or invalid reads as the online grace
	// (contributor_grace_online); an explicit "0" waits while the relay is
	// connected however long it pushes nothing (the pre-#29407 behaviour).
	AskIdle string `yaml:"ask_idle,omitempty"`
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
	// PersonAfter is the opt-in timer for a person's sent-back PR
	// (hivecommons/hive#19395): how long a person-authored PR waiting on
	// its author at 071 needs-author or 072 returned-to-contributor, in a
	// repository listed in PersonRepos or PersonHumanRepos, may go with no
	// push, comment or review by anyone but the hive (the abandon_after
	// idle clock) before the hive posts one takeover notice. When
	// PersonGrace passes after the notice with no activity, no hold and no
	// keep-open label, the hive takes the PR over through the operator's
	// Adopt now path. Only work the hive can do counts: a merge conflict,
	// a failed check, or a change request from the review swarm or a
	// review bot; a person's change request means a person is engaged.
	// Unset reads as DefaultPersonTakeoverAfter (7d) in the repositories
	// listed below, at ACMM L6; an explicit "0" turns the timer off
	// (hivecommons/hive#15202, #24247). ACMM L6 only.
	PersonAfter string `yaml:"person_after,omitempty"`
	// PersonGrace is how long the hive waits after the takeover notice
	// before it takes the PR over (default DefaultPersonTakeoverGrace,
	// 24h). Unset, "0" or invalid reads as the default, never as "no
	// grace": the notice always gets a full grace.
	PersonGrace string `yaml:"person_grace,omitempty"`
	// PersonRepos opts repositories (owner/repo or bare name) into the
	// timer for the agent-written PRs of this hive's owners: PRs
	// personAuthored counts as a person's because the author is an owner
	// (dashboard.authorized_users), not because they carry author/human.
	// Empty (the default) applies it nowhere.
	PersonRepos []string `yaml:"person_repos,omitempty"`
	// PersonHumanRepos opts repositories into the timer for hand-written
	// PRs (author/human), an owner's or anyone else's. A separate switch
	// from PersonRepos: an owner's offline agent is close to the
	// contributor-offline case, a person's own PR is not. Empty (the
	// default) applies it nowhere.
	PersonHumanRepos []string `yaml:"person_human_repos,omitempty"`
	// Supersede tunes supersede-mode adoption (the hive-authored copy from
	// hive/adopt-<n>).
	Supersede StageAdoptionSupersedeConfig `yaml:"supersede,omitempty"`
}

// StageAdoptionSupersedeConfig tunes the hive-authored adoption copy.
type StageAdoptionSupersedeConfig struct {
	CloseFirst *bool `yaml:"close_first,omitempty"`
}

func (c StageAdoptionSupersedeConfig) CloseFirstEnabled() bool {
	return c.CloseFirst == nil || *c.CloseFirst
}

const (
	AdoptionMaintainerPolicyAdopt   = "adopt"
	AdoptionMaintainerPolicyAsk     = "ask"
	AdoptionMaintainerPolicyNever   = "never"
	DefaultAdoptionMaintainerPolicy = AdoptionMaintainerPolicyAdopt
)

var AdoptionMaintainerPolicies = []string{AdoptionMaintainerPolicyAdopt, AdoptionMaintainerPolicyAsk, AdoptionMaintainerPolicyNever}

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
	DefaultAdoptAfterOffline      = 15 * time.Minute
	DefaultAdoptAfterUnregistered = 15 * time.Minute
	DefaultAdoptOfflineGrace      = 30 * time.Minute
)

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

// AdoptionAskWaitForever is EffectiveAskWait's value for ask_wait "0".
const AdoptionAskWaitForever time.Duration = -1

// EffectiveAskWait parses AskWait: 0 means the author's own waits,
// AdoptionAskWaitForever means no deadline while the relay is connected.
func (c StageAdoptionConfig) EffectiveAskWait() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.AskWait))
	switch {
	case err != nil || d < 0:
		return 0
	case d == 0:
		return AdoptionAskWaitForever
	}
	return d
}

// AdoptionAskIdleOff is EffectiveAskIdle's value for ask_idle "0": an
// ask_wait "0" question waits while the relay is connected however long it
// pushes and says nothing (the pre-hivecommons/hive#29407 behaviour).
const AdoptionAskIdleOff time.Duration = -1

// EffectiveAskIdle parses AskIdle: 0 means the online grace
// (contributor_grace_online) the author's own wait gives,
// AdoptionAskIdleOff means an ask_wait "0" question waits while the relay
// is connected however long it pushes and says nothing.
func (c StageAdoptionConfig) EffectiveAskIdle() time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(c.AskIdle))
	switch {
	case err != nil || d < 0:
		return 0
	case d == 0:
		return AdoptionAskIdleOff
	}
	return d
}

// DefaultPersonTakeoverGrace is governor.labels.stage.adoption.person_grace's
// default: the wait between the takeover notice on a person's PR and the
// takeover. It matches AbandonCloseGrace, the "push or comment here" window
// the abandoned-PR close gives.
const DefaultPersonTakeoverGrace = 24 * time.Hour

// PersonTakeoverACMMLevel is the ACMM level the timed takeover of a person's
// PR needs (L6, Autonomous): like the abandoned-PR close
// (AbandonCloseACMMLevel), it acts on another person's PR with no operator
// click.
const PersonTakeoverACMMLevel = 6

// DefaultPersonTakeoverAfter is governor.labels.stage.adoption.person_after's
// default: how long a person's sent-back PR may sit idle before the hive posts
// one takeover notice. It is non-zero so an author who never responds becomes
// adoptable instead of parking forever (hivecommons/hive#24247); the timer
// still acts only in repositories the operator lists in person_repos or
// person_human_repos, and at ACMM L6. An explicit "0" turns it off.
const DefaultPersonTakeoverAfter = 7 * 24 * time.Hour

// EffectivePersonAfter parses PersonAfter. Unset or invalid reads as
// DefaultPersonTakeoverAfter; an explicit "0" turns the timer off; a positive
// duration wins.
func (c StageAdoptionConfig) EffectivePersonAfter() time.Duration {
	raw := strings.TrimSpace(c.PersonAfter)
	if raw == "" {
		return DefaultPersonTakeoverAfter
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d > 0 {
			return d
		}
		if d == 0 {
			return 0
		}
	}
	return DefaultPersonTakeoverAfter
}

// EffectivePersonGrace parses PersonGrace; unset, "0", invalid or
// non-positive returns DefaultPersonTakeoverGrace.
func (c StageAdoptionConfig) EffectivePersonGrace() time.Duration {
	return parseDurationOr(c.PersonGrace, DefaultPersonTakeoverGrace)
}

// PersonListed reports whether repo ("owner/repo" or a bare name, matched
// case-insensitively) is in person_human_repos (human: an author/human PR)
// or person_repos (an owner's agent-written PR). It checks neither
// person_after nor the ACMM level; PersonTakeoverAllowed does.
func (c StageAdoptionConfig) PersonListed(repo string, human bool) bool {
	if human {
		return repoListed(c.PersonHumanRepos, repo)
	}
	return repoListed(c.PersonRepos, repo)
}

// PersonTakeoverAllowed reports whether the hive may take over a person's
// sent-back PR in repo on its timer: adoption is on, person_after is set,
// the repository is in the list for the PR's kind (human: author/human)
// and its effective ACMM level is L6.
func (c *Config) PersonTakeoverAllowed(repo string, human bool) bool {
	if c == nil {
		return false
	}
	adoption := c.Governor.Labels.Stage.Adoption
	if !adoption.IsEnabled() || adoption.EffectivePersonAfter() <= 0 || !adoption.PersonListed(repo, human) {
		return false
	}
	return c.EffectiveACMMLevelForRepo(repo) >= PersonTakeoverACMMLevel
}

// RerouteConfig is governor.reroute.
type RerouteConfig struct {
	// PickupTimeout bounds how long rerouted work can wait before falling
	// back to Adopt now. Go duration syntax; default 30m.
	PickupTimeout string `yaml:"pickup_timeout,omitempty" json:"pickup_timeout,omitempty"`
}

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

// MaxStageLabelDebounce caps governor.labels.stage.debounce: a longer hold
// would leave a PR's label behind its stage for longer than any lane
// expects.
const MaxStageLabelDebounce = time.Hour

// NormalizeStageLabelDebounce validates a Settings write. Unlike YAML reads,
// writes reject durations beyond the cap instead of silently clamping them.
func NormalizeStageLabelDebounce(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 || d > MaxStageLabelDebounce {
		return "", fmt.Errorf("must be empty, zero, or a Go duration up to %v (for example 15m)", MaxStageLabelDebounce)
	}
	if d == 0 {
		return "", nil
	}
	return value, nil
}

// StageLabelDebounce parses Debounce (hivecommons/hive#22942): 0 (off) when
// unset, "0", invalid or non-positive, and at most MaxStageLabelDebounce.
func (s StageLabelsConfig) StageLabelDebounce() time.Duration {
	d := parseDurationOr(s.Debounce, 0)
	if d > MaxStageLabelDebounce {
		return MaxStageLabelDebounce
	}
	return d
}

// EffectiveAbandonAfter parses AbandonAfter; unset, "0", invalid or
// non-positive returns 0 (the idle clock is off).
func (s StageLabelsConfig) EffectiveAbandonAfter() time.Duration {
	return parseDurationOr(s.AbandonAfter, 0)
}

// EffectiveAbandonAfterTrusted parses AbandonAfterTrusted: 0 (a trusted
// contributor's PR is never flagged) when it is unset, "0", invalid or
// non-positive or when abandon_after is off, and never less than
// abandon_after.
func (s StageLabelsConfig) EffectiveAbandonAfterTrusted() time.Duration {
	after := s.EffectiveAbandonAfter()
	trusted := parseDurationOr(s.AbandonAfterTrusted, 0)
	if after <= 0 || trusted <= 0 {
		return 0
	}
	return max(trusted, after)
}

// AbandonCloseGrace is how long the hive waits after posting the abandoned
// PR's warning notice before closing it (governor.labels.stage.
// abandon_close_repos). It matches supersession_sweep's default grace
// (DefaultSupersessionGracePeriod in pkg/github, 24h): the same "comment
// here to keep it open" window a contributor already gets there.
const AbandonCloseGrace = 24 * time.Hour

// AbandonCloseACMMLevel is the ACMM level the abandoned-PR auto-close needs
// (L6, Autonomous), the level supersession_sweep.close_contributor_prs uses.
const AbandonCloseACMMLevel = 6

// AbandonCloseListed reports whether repo ("owner/repo" or a bare name,
// matched case-insensitively) is in abandon_close_repos. It does not check
// the ACMM level; AbandonCloseAllowed does.
func (s StageLabelsConfig) AbandonCloseListed(repo string) bool {
	return repoListed(s.AbandonCloseRepos, repo)
}

// repoListed reports whether repo ("owner/repo" or a bare name) is in list,
// whose entries are owner/repo or bare names, matched case-insensitively.
func repoListed(list []string, repo string) bool {
	set := repoListSet(list)
	if len(set) == 0 {
		return false
	}
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" {
		return false
	}
	if set[repo] {
		return true
	}
	if i := strings.LastIndex(repo, "/"); i >= 0 {
		return set[repo[i+1:]]
	}
	return false
}

// AbandonCloseAllowed reports whether the hive may close an abandoned
// contributor PR in repo: the idle clock is on, the repository is listed in
// abandon_close_repos and its effective ACMM level is L6.
func (c *Config) AbandonCloseAllowed(repo string) bool {
	if c == nil {
		return false
	}
	stage := c.Governor.Labels.Stage
	if stage.EffectiveAbandonAfter() <= 0 || !stage.AbandonCloseListed(repo) {
		return false
	}
	return c.EffectiveACMMLevelForRepo(repo) >= AbandonCloseACMMLevel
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
	// PaceOffload is governor.budget.pace_offload: off | recommend | on
	// (#24945). Unset means recommend. See budget_pace_offload.go.
	PaceOffload string `yaml:"pace_offload,omitempty" json:"pace_offload,omitempty"`
	// PaceOffloadPolicy holds the thresholds and caps for PaceOffload.
	PaceOffloadPolicy PaceOffloadPolicy `yaml:"pace_offload_policy,omitempty" json:"pace_offload_policy,omitempty"`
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

	BobTokensPerCoinEnvVar = "HIVE_BOB_TOKENS_PER_COIN" // #nosec G101 -- env var name of a pricing knob, not a secret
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
	// Policies is the per-category shorthand for this mode
	// (hivecommons/hive#22460): queue_effect → "keep", "pause" or a cadence,
	// e.g. {produces: pause, resolves: keep, gates: keep}. Config load
	// compiles it into Cadences for every agent of that category whose
	// cadence in this mode is not explicit (see
	// Config.CompileModePolicies).
	Policies map[string]string `yaml:"policies,omitempty" json:"policies,omitempty"`
	// compiled records the Cadences entries CompileModePolicies produced, so
	// they are not persisted as if the operator had written them.
	compiled map[string]Cadence
	// shadowed records the (pack-owned) cadence a compiled entry replaced, so
	// a save writes it back and a recompile restores it.
	shadowed map[string]Cadence
}

// modePoliciesKey is the reserved ModeConfig key for the category shorthand.
const modePoliciesKey = "policies"

// UnmarshalYAML implements custom unmarshaling for ModeConfig.
// The YAML format has threshold and agent cadences as sibling keys:
//
//	idle:
//	  threshold: 0
//	  scanner: 15m
//	  ci-maintainer: 15m
//	  policies: {produces: pause, resolves: keep}
//
// This method separates "threshold" into the Threshold field, "policies" into
// the Policies field, and collects all other keys into the Cadences map.
func (m *ModeConfig) UnmarshalYAML(value *yaml.Node) error {
	var nodes map[string]yaml.Node
	if err := value.Decode(&nodes); err != nil {
		return err
	}
	if pn, ok := nodes[modePoliciesKey]; ok {
		var policies map[string]string
		if err := pn.Decode(&policies); err != nil {
			return fmt.Errorf("invalid policies: %w", err)
		}
		m.Policies = policies
		delete(nodes, modePoliciesKey)
	}
	raw := make(map[string]Cadence, len(nodes))
	for k, n := range nodes {
		var c Cadence
		if err := n.Decode(&c); err != nil {
			return err
		}
		raw[k] = c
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
// threshold as a sibling key alongside agent cadences. Cadences compiled from
// Policies are not written: the cadence they replaced (if any) is written in
// their place, plus Policies itself, so a save keeps the operator's one-line
// rule rather than its expansion.
func (m ModeConfig) MarshalYAML() (interface{}, error) {
	out := make(map[string]interface{})
	out["threshold"] = m.Threshold
	for k := range m.Cadences {
		if v, ok := m.persistedCadence(k); ok {
			out[k] = v
		}
	}
	if len(m.Policies) > 0 {
		out[modePoliciesKey] = m.Policies
	}
	return out, nil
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
