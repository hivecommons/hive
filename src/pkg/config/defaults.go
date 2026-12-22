package config

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/nousstore"
)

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
	// DefaultClankerLaneClaimTTLS is how long a Clanker's lane claim is held
	// without renewal when hub.clanker_lane_claim_ttl_s is unset. A minute is
	// short on purpose: the claim is the only thing hiding the item from
	// every other worker, renewal is one cheap call at a third of this
	// value, and a dead holder must not strand the item.
	DefaultClankerLaneClaimTTLS = 60
	// MinClankerLaneClaimTTLS is the floor the loader accepts. Below it a
	// single slow renewal round trip would lose a claim that is still being
	// worked, which reads as duplicate work rather than as recovery.
	MinClankerLaneClaimTTLS = 15
	// DefaultContributorRotationReworkWindowS is the continuity window
	// (hub.contributor_rotation_rework_window_s) when unset: fifteen
	// minutes. Long enough that a contributor's own returned PR reaches
	// their workers on the next poll cycle; short enough that a PR is not
	// wedged behind a contributor who has gone away
	// (hivecommons/hive#26265).
	DefaultContributorRotationReworkWindowS = 15 * 60
	// MinContributorRotationReworkWindowS is the floor the loader accepts:
	// below it a poll interval's jitter could expire the preference before
	// the preferred login's workers ever saw the item.
	MinContributorRotationReworkWindowS = 60
	// DefaultContributorRotationTurnPassS is the turn-pass bound
	// (hub.contributor_rotation_turn_pass_s) when unset: two minutes. An
	// untaken turn passes after this, so a contributor with no idle
	// eligible worker never blocks the rotation for longer.
	DefaultContributorRotationTurnPassS = 120
	// MinContributorRotationTurnPassS is the floor the loader accepts:
	// below it a single slow claim round-trip could pass a live
	// contributor's turn while their worker was still asking.
	MinContributorRotationTurnPassS   = 15
	DefaultEvalIntervalMaxS           = 1800
	DefaultEvalIntervalWebhookS       = 900
	DefaultWebhookWakeDebounceS       = 10
	DefaultWebhookWakeMinGapS         = 30
	DefaultCIFailureKickCooldownS     = 600
	DefaultMergeTrainStallWarnS       = 3600
	DefaultConserveIntervalMultiplier = 2
	DefaultOptionalSweepEveryNCycles  = 1
)

// DefaultDependencyBotRebaseAfterS is governor.dependency_bot_rebase_after_s
// when unset: 4 hours.
const DefaultDependencyBotRebaseAfterS = 4 * 60 * 60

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

	// DefaultNousDir is the durable Nous root applied when data.nous_dir is
	// unset (#11694).
	DefaultNousDir = nousstore.DefaultRoot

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
	// notifications.pr_events (#25215): off by default (Enabled stays false,
	// so an upgrade sends nothing), with the spec's settle and coalescing
	// windows. Explicit zero is treated as unset; a negative value is how an
	// operator disables one of the waits.
	if c.Notifications.PREvents.SettleWindow == 0 {
		c.Notifications.PREvents.SettleWindow = DefaultPREventsSettleWindow
	}
	if c.Notifications.PREvents.BurstThreshold == 0 {
		c.Notifications.PREvents.BurstThreshold = DefaultPREventsBurstThreshold
	}
	if c.Notifications.PREvents.BurstPeriod == 0 {
		c.Notifications.PREvents.BurstPeriod = DefaultPREventsBurstPeriod
	}
	if c.AgentsGitHubAPIHourlyCap == 0 && !c.AgentsGitHubAPIHourlyCapSet {
		c.AgentsGitHubAPIHourlyCap = DefaultAgentsGitHubAPIHourlyCap
	}
	if c.GitHub.AgentReserveFloor == 0 {
		c.GitHub.AgentReserveFloor = DefaultGitHubAgentReserveFloor
	}
	if c.GitHub.APIReserve == 0 {
		c.GitHub.APIReserve = defaultGitHubAPIReserve
	}
	if c.GitHub.APICritical == 0 {
		c.GitHub.APICritical = defaultGitHubAPICritical
	}
	// Runs before any review default so the pointer is settled on every load
	// path (boot, reload, dashboard save) and Save() persists the explicit
	// value, after which this is a no-op for the life of the hive.
	c.MigrateReviewFixHumanPRs()
	c.ImplyReviewFanOut()
	c.ImplyReviewDispatchForEnforcingGate()
	c.WarnDeprecatedReviewAllAuthors()
	c.WarnDeprecatedSpektacularRecheck()
	c.applyUpstreamWatchDefaults()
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
	if c.Governor.Trajectory.IsEnabled() {
		if c.Governor.Trajectory.OnDivergence == "" {
			c.Governor.Trajectory.OnDivergence = "pause"
		}
	}
	// Advisor lane (#9722): stamp the operator-visible bounds when the lane is
	// on so a saved config shows the effective timeout and block limit rather
	// than 0. Resolution (ResolveAdvisorRuntime) applies the same defaults for
	// per-agent overrides that leave them unset.
	if c.Advisor.IsEnabled() {
		if c.Advisor.TimeoutS == 0 {
			c.Advisor.TimeoutS = DefaultAdvisorTimeoutS
		}
		if c.Advisor.MaxConsecutiveBlocks == 0 {
			c.Advisor.MaxConsecutiveBlocks = DefaultAdvisorMaxConsecutiveBlocks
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
	if c.Data.NousDir == "" {
		c.Data.NousDir = DefaultNousDir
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
		// Role-based, not name-based: any agent that opts into the
		// experimenter role runs the default engine unless it names one.
		if agent.IsExperimenter() && agent.Engine == "" {
			agent.Engine = DefaultExperimentEngine
		}
		applyKnownAgentDefaults(name, &agent)
		c.Agents[name] = agent
	}

	if c.Hub.ClankerLaneClaimTTLS == 0 {
		c.Hub.ClankerLaneClaimTTLS = DefaultClankerLaneClaimTTLS
	}
	if c.Hub.ClankerLaneClaimTTLS < MinClankerLaneClaimTTLS {
		c.Hub.ClankerLaneClaimTTLS = MinClankerLaneClaimTTLS
	}
	if c.Hub.ContributorRotationReworkWindowS == 0 {
		c.Hub.ContributorRotationReworkWindowS = DefaultContributorRotationReworkWindowS
	}
	if c.Hub.ContributorRotationReworkWindowS < MinContributorRotationReworkWindowS {
		c.Hub.ContributorRotationReworkWindowS = MinContributorRotationReworkWindowS
	}
	if c.Hub.ContributorRotationTurnPassS == 0 {
		c.Hub.ContributorRotationTurnPassS = DefaultContributorRotationTurnPassS
	}
	if c.Hub.ContributorRotationTurnPassS < MinContributorRotationTurnPassS {
		c.Hub.ContributorRotationTurnPassS = MinContributorRotationTurnPassS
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

	// Standby (RFC #7629 S2): default the per-lane floor to T1, clamp the
	// per-contributor daily cap, and fold the hub-side lists to their
	// canonical spelling. Lanes that wrote no `standby:` block are untouched.
	c.applyStandbyDefaults()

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
		if c.Knowledge.Primer.MMRLambda == 0 {
			c.Knowledge.Primer.MMRLambda = DefaultKnowledgePrimerMMRLambda
		}
		if c.Knowledge.Primer.MaxAgeDays == 0 {
			c.Knowledge.Primer.MaxAgeDays = DefaultKnowledgePrimerMaxAgeDays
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
		RoleExperimenter: {
			Emoji: "⚗️", Color: "#16a085", Aliases: []string{"ex"},
			LaneKeywords:   []string{"experiment", "campaign", "hypothesis", "benchmark"},
			DetectKeywords: []string{"experimenter", "experiment", "campaign", "nous"},
			BeadRole:       "worker", SortOrder: 72, IncludeRepos: true,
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
