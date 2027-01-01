package config

import (
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	cruxconfig "github.com/hivecommons/hive/crux/config"
	dashboardtheme "github.com/hivecommons/hive/pkg/dashboard/theme"
)

type ValidateOptions struct {
	RequireAgents bool
}

func (c *Config) Validate() error {
	return c.ValidateWithOptions(ValidateOptions{RequireAgents: true})
}

func (c *Config) ValidateWithOptions(opts ValidateOptions) error {
	// max_agent_replicas: unset (zero) means the default cap; a negative
	// value is a typo, not a choice, and is refused like the autoscale
	// bands' own negative min/max. Stamp the resolved cap into both bands
	// before any band read below, so their Validate enforces the configured
	// ceiling.
	if c.MaxAgentReplicas < 0 {
		return fmt.Errorf("max_agent_replicas must not be negative")
	}
	c.StampReplicaCaps()
	if err := c.validateJobAffinities(); err != nil {
		return err
	}
	if err := c.validateSandboxPreflights(); err != nil {
		return err
	}
	if err := c.IntegrationOrchestration.Validate(); err != nil {
		return err
	}
	if err := c.Governor.StackedPRs.Validate(); err != nil {
		return err
	}
	if err := ValidateProducerMaxIssues(c.Governor); err != nil {
		return err
	}
	if err := c.Governor.ProducerRepoWeighting.Validate(); err != nil {
		return err
	}
	if c.Project.Org == "" {
		return fmt.Errorf("project.org is required")
	}
	// Repos can be empty — L1 inception starts with just an idea, no repo.
	// A hive whose only agents had reserved names must still boot.
	if opts.RequireAgents && len(c.Agents) == 0 && !c.droppedReservedAgents {
		return fmt.Errorf("at least one agent must be configured")
	}
	if err := ValidateWritingGuide(c.Project.WritingGuide); err != nil {
		return err
	}
	if err := ValidateHiveDescription(c.Project.Description); err != nil {
		return err
	}
	if err := ValidateSpokeCharter(c.Project.Charter); err != nil {
		return err
	}
	if err := validateWorkflowBindings(c.Project.WorkflowBindings); err != nil {
		return err
	}
	for _, rp := range c.Project.RepoPolicies {
		if err := ValidateRepoMergeStrategy(rp.Repo, rp.MergeStrategy); err != nil {
			return err
		}
		if err := ValidateMergeFrontTimeout(fmt.Sprintf("project.repo_policies: repo %q", rp.Repo), rp.MergeFrontTimeout); err != nil {
			return err
		}
		if err := ValidateRedMainThreshold(fmt.Sprintf("project.repo_policies: repo %q", rp.Repo), rp.RedMainThreshold); err != nil {
			return err
		}
		if err := ValidateRedMainSettledLookback(fmt.Sprintf("project.repo_policies: repo %q", rp.Repo), rp.RedMainSettledLookback); err != nil {
			return err
		}
		if err := ValidateMaxOpenHeldPRs(fmt.Sprintf("project.repo_policies: repo %q", rp.Repo), rp.MaxOpenHeldPRs); err != nil {
			return err
		}
		if err := ValidateRepoSentinelSensitivePaths(fmt.Sprintf("project.repo_policies: repo %q", rp.Repo), rp.SentinelSensitivePaths); err != nil {
			return err
		}
		if err := ValidateRepoWorkflowFenceScope(fmt.Sprintf("project.repo_policies: repo %q", rp.Repo), rp.WorkflowFenceScope); err != nil {
			return err
		}
		if err := ValidateRepoIgnorePaths(fmt.Sprintf("project.repo_policies: repo %q", rp.Repo), rp.IgnorePaths); err != nil {
			return err
		}
		if err := ValidateRepoPolicyClanker(rp); err != nil {
			return err
		}
	}
	// The reporter-trust block is validated at load as well as on the
	// dashboard save, so a typo in hive.yaml cannot silently widen or narrow
	// a trust set the running hive then acts on (#23935).
	if err := ValidateReporterTrust(c.Project.IssueFilter.ReporterTrust); err != nil {
		return err
	}
	if err := ValidateMergeFrontTimeout("project", c.Project.MergeFrontTimeout); err != nil {
		return err
	}
	if err := ValidateRedMainThreshold("project", c.Project.RedMainThreshold); err != nil {
		return err
	}
	if err := ValidateRedMainSettledLookback("project", c.Project.RedMainSettledLookback); err != nil {
		return err
	}
	if err := c.validateReferenceRepos(); err != nil {
		return err
	}
	if err := ValidateRemoteWriteIdentity(c.Project.RemoteWriteIdentity); err != nil {
		return err
	}
	if err := c.Network.TunnelEgress.Validate(); err != nil {
		return err
	}
	if err := c.Rossoctl.Validate(); err != nil {
		return err
	}
	if _, err := c.Ioscan.Policy(); err != nil {
		return err
	}
	if m := strings.ToLower(strings.TrimSpace(c.Ioscan.Classifier.FailMode)); m != "" && m != ioscanFailModeOpen && m != ioscanFailModeClosed {
		return fmt.Errorf("ioscan.classifier.fail_mode: %q is not \"open\" or \"closed\"", c.Ioscan.Classifier.FailMode)
	}
	if err := c.Ioscan.Classifier.ValidateCLI(); err != nil {
		return err
	}
	if err := ValidateTrajectoryReviewer(c.Governor.Trajectory); err != nil {
		return err
	}
	if d := c.Ioscan.SourceMemoryDays; d != nil && *d < 0 {
		return fmt.Errorf("ioscan.source_memory_days: %d is negative", *d)
	}
	// Deliberately a bare zero-test, NOT HasApp(): PlaceholderAppID exists
	// precisely so a hive awaiting its real App can satisfy this check and boot
	// into dashboard-only mode. Everywhere else, use HasApp().
	// A hive described by `forge:` alone satisfies this too: ResolvedAppID()
	// derives a real App ID from a known forge, so the identity is present even
	// though app_id is not written down. Without this, the end state of this
	// design — one field naming the forge, the rest derived — fails validation
	// and the spoke will not boot.
	// An EXPLICIT `forge:` satisfies this too: ResolvedAppID() derives a real
	// App ID from a known forge, so the identity is present even though app_id
	// is not written down. Deliberately keyed on Forge_ (the raw field) and not
	// Forge() — Forge() INFERS public for a blank config, which would make an
	// empty github block validate and silently boot a hive with no credentials
	// at all. Only a forge the operator actually wrote counts.
	if c.AllReposOffGitHub() {
		if err := c.validateForgeCredentials(); err != nil {
			return err
		}
	} else if c.GitHub.Token == "" && c.GitHub.AppID == 0 &&
		(strings.TrimSpace(c.GitHub.Forge_) == "" || c.GitHub.ResolvedAppID() == 0) {
		return fmt.Errorf("github.token, github.app_id or github.forge is required")
	}
	if err := c.GitHub.Mentions.Validate(); err != nil {
		return err
	}
	if err := c.GitHub.Actions.Validate(); err != nil {
		return err
	}
	if c.TaskMCP.LeaseRateLimitPerMinute < 0 {
		return fmt.Errorf("task_mcp.lease_rate_limit_per_minute must be >= 0")
	}
	if c.TaskMCP.LaunchTokenTTL < 0 {
		return fmt.Errorf("task_mcp.launch_token_ttl must be >= 0")
	}
	if err := c.validateGitHubIdentities(); err != nil {
		return err
	}
	for i, a := range c.GitHub.AllowedInstallationAccounts {
		if a.ID <= 0 {
			return fmt.Errorf("github.allowed_installation_accounts[%d].id must be the account's positive numeric ID (logins can be renamed, so they are not matched)", i)
		}
	}
	if c.GitHub.GraphQLPRBatchPageSize < 0 || c.GitHub.GraphQLPRBatchPageSize > 100 {
		return fmt.Errorf("github.graphql_pr_batch_page_size must be between 1 and 100, or 0 for the default")
	}
	if err := ValidateETagCacheLimits(c.GitHub.ETagCacheMaxMB, c.GitHub.ETagCacheMaxEntries); err != nil {
		return err
	}
	if !c.GitHub.Notifications.Valid() {
		return fmt.Errorf("github.notifications.mode must be %q or %q", NotificationsModeQuiet, NotificationsModeNormal)
	}
	if c.Notifications.Discord != nil && !c.Notifications.Discord.RFCFormatValid() {
		return fmt.Errorf("notifications.discord.rfc_format must be %q or %q", RFCFormatLine, RFCFormatCard)
	}
	if _, err := HeartbeatOmitClasses(c.HubView().HeartbeatOmit); err != nil {
		return err
	}
	if err := c.Governor.LiteLLM.Validate(); err != nil {
		return err
	}
	if err := c.Classifier.Validate(); err != nil {
		return err
	}
	if err := c.Governor.Rotation.AuthFailover.Validate(c.Agents); err != nil {
		return err
	}
	// Fleet headroom pool identity (hivecommons/hive#26148, RFC #5691 slice
	// 2): an operator-stated pool_id is an aggregation key the hub groups
	// readings by, so a malformed one is rejected at boot rather than
	// silently splitting or merging pools in the fleet view.
	for name, pc := range c.Governor.Rotation.Providers {
		if err := ValidateProviderPoolID(pc.PoolID); err != nil {
			return fmt.Errorf("governor.rotation.providers.%s: %w", name, err)
		}
	}
	// hive#18533: warn loudly (not fail) on an api_key_file that will never be
	// read. See GovernorConfig.APIKeyFileWarnings for why boot does not fail.
	for _, w := range c.Governor.APIKeyFileWarnings() {
		slog.Default().Warn(fmt.Sprintf("WARNING: %s", w))
	}
	if err := c.GitHub.Attention.Validate(); err != nil {
		return err
	}
	if err := c.Writeback.Validate(); err != nil {
		return err
	}
	if err := c.Governor.Labels.Author.Validate(); err != nil {
		return err
	}
	if err := c.Governor.Labels.ValidatePriority(); err != nil {
		return err
	}
	// hivecommons/hive#22215: warn loudly (not fail) when the new
	// label-to-priority mapping shadows a legacy surface the operator may
	// still expect to work.
	for _, w := range c.Governor.Labels.PriorityWarnings() {
		slog.Default().Warn(fmt.Sprintf("WARNING: %s", w))
	}
	if err := c.Governor.Labels.Stage.Engine.Validate(); err != nil {
		return err
	}
	if err := c.Publication.Validate(); err != nil {
		return err
	}
	if err := c.Nous.Validate(); err != nil {
		return err
	}
	if err := c.Runs.ValidateEngine(); err != nil {
		return err
	}
	if err := c.Runs.Spektacular.Validate(); err != nil {
		return err
	}
	if err := c.Jev.Validate(); err != nil {
		return err
	}
	if err := c.validateAdvisorLane(); err != nil {
		return err
	}
	if err := c.Tokens.ValidateSource(); err != nil {
		return err
	}
	if err := c.HubView().ValidateNPS(); err != nil {
		return err
	}
	if err := c.HubView().ValidateReworkAcceptWindow(); err != nil {
		return err
	}
	if err := c.HubView().ValidatePriorityItems(); err != nil {
		return err
	}
	if err := c.Meetings.Validate(); err != nil {
		return err
	}
	// The Quorum pod mode's gate over the whole config (#27251): refused
	// here at boot and on every reload, and again by the save guard on
	// every write, so nothing that can run a model CLI may share the hive
	// pod with the token that creates the Quorum Job.
	if err := c.ValidateQuorumPodGate(); err != nil {
		return err
	}
	if err := c.validateMeetingsGatewayBackend(); err != nil {
		return err
	}
	if err := c.Review.ValidateFixerFallback(); err != nil {
		return err
	}
	if err := c.Review.ValidateReviewEventDispatch(); err != nil {
		return err
	}
	if err := c.Review.ValidatePendingReviewTTL(); err != nil {
		return err
	}
	if err := c.Review.ValidateChecksWaits(); err != nil {
		return err
	}
	if err := c.Review.SpareCIPending.Validate(); err != nil {
		return err
	}
	if err := c.Review.Reviewers.Autoscale.Validate(); err != nil {
		return err
	}
	if err := c.Scanner.Autoscale.Validate(); err != nil {
		return err
	}
	if err := c.ValidateAutoscaleLanes(); err != nil {
		return err
	}
	if err := c.Review.ValidateDeltaMaxAge(); err != nil {
		return err
	}
	if err := c.ValidateReviewPreflight(); err != nil {
		return err
	}
	if err := c.Review.ValidatePendingFixTTL(); err != nil {
		return err
	}
	if err := c.Governor.validateReviewerBackend(); err != nil {
		return err
	}
	if err := c.Review.AnalysisFactCheck.Validate(); err != nil {
		return err
	}
	if err := c.validateReviewPerspectiveModels(); err != nil {
		return err
	}
	if err := c.validateReviewFinalReview(); err != nil {
		return err
	}
	if err := c.Review.VerdictLabels.Validate(); err != nil {
		return err
	}
	if err := c.validateReviewHeads(); err != nil {
		return err
	}
	if err := c.validateGitHubActivityNotifications(); err != nil {
		return err
	}
	if err := c.validateUpstreamWatch(); err != nil {
		return err
	}
	if err := c.validateCodeScanning(); err != nil {
		return err
	}
	if err := c.validateRepoForges(); err != nil {
		return err
	}
	if err := c.validateForgeTokenTransport(); err != nil {
		return err
	}
	if err := c.validateRepoOpenPRs(); err != nil {
		return err
	}
	if err := c.validateRepoReviewEvent(); err != nil {
		return err
	}
	if err := c.validateDraftFirst(); err != nil {
		return err
	}
	if err := c.Forgejo.Integration.Validate(); err != nil {
		return err
	}
	if err := c.Forgejo.ValidateContributorLogin(); err != nil {
		return err
	}
	advisorWarnings, err := c.validateKnowledgeAdvisorLLM()
	if err != nil {
		return err
	}
	for _, w := range advisorWarnings {
		slog.Default().Warn(fmt.Sprintf("WARNING: %s", w))
	}
	if err := ValidateInbox(c.Inbox); err != nil {
		return err
	}
	if err := ValidateKnowledgeConnectors(c.Knowledge.Connectors); err != nil {
		return err
	}
	if err := ValidateKnowledgePublish(c.Knowledge.Publish); err != nil {
		return err
	}
	if err := ValidateKnowledgeAgentScopes(c.Knowledge.AgentScopes); err != nil {
		return err
	}
	if err := c.AutoMerge.ValidateHumanMergePinOnly(); err != nil {
		return err
	}
	if err := c.validateAutoMergePromotions(); err != nil {
		return err
	}
	if err := c.AutoMerge.TrustedAuthors.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.DecisionGate.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.PRGate.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.PROverlap.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.ValidateQueueAwareBaseSync(); err != nil {
		return err
	}
	if err := c.Contribute.ValidateFixerAuthority(); err != nil {
		return err
	}
	if err := c.AutoMerge.MergeTrain.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.TrainPullRequest.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.ContributorLane.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.CIAwareness.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.CIRerun.Validate(); err != nil {
		return err
	}
	if err := c.AutoMerge.ContributorTier.Validate(); err != nil {
		return err
	}
	if err := c.Compliance.Validate(); err != nil {
		return err
	}
	if err := c.Search.Validate(); err != nil {
		return err
	}
	if err := c.Review.Severity.Validate(); err != nil {
		return err
	}
	if err := ValidateGoodFirstIssue(c.GoodFirstIssue); err != nil {
		return err
	}
	if err := ValidateFirstTimerWelcome(c.Governor.FirstTimerWelcome); err != nil {
		return err
	}
	if err := c.Review.Backlog.Validate(); err != nil {
		return err
	}
	if normalized, err := ValidateSnapshotFrameAncestors(c.Dashboard.SnapshotFrameAncestors); err != nil {
		return err
	} else {
		c.Dashboard.SnapshotFrameAncestors = normalized
	}

	if err := c.Dashboard.Matrix.Validate(); err != nil {
		return err
	}
	if err := c.Dashboard.Sessions.Validate(); err != nil {
		return err
	}
	if normalized, err := ValidateDashboardPublicURL(c.Dashboard.PublicURL); err != nil {
		return err
	} else {
		c.Dashboard.PublicURL = normalized
	}
	if normalized, err := validateSnapshotURL(c.HubView().SnapshotURL, true); err != nil {
		return err
	} else {
		c.UpdateHub(func(h *HubConfig) { h.SnapshotURL = normalized })
	}
	if err := dashboardtheme.ValidateSelection(c.Dashboard.Theme, c.Dashboard.ThemeOverrides); err != nil {
		return err
	}
	if err := ValidateDashboardSkinRef(c.Dashboard.Skin); err != nil {
		return err
	}
	if err := ValidateDashboardSkinsPolicy(c.Dashboard.Skins); err != nil {
		return err
	}
	if err := c.Dashboard.Skins.Validate(); err != nil {
		return err
	}
	if err := ValidateDashboardOnboarding(c.Dashboard.Onboarding); err != nil {
		return err
	}
	if err := ValidateDashboardPWADisplay(c.Dashboard.PWADisplay); err != nil {
		return err
	}
	if normalized, err := NormalizeContributeHelpLinks(c.Contribute.HelpLinks); err != nil {
		return err
	} else {
		c.Contribute.HelpLinks = normalized
	}
	if !ValidateThresholdScaling(c.Governor.ThresholdScaling) {
		return fmt.Errorf("governor: invalid threshold_scaling %q (must be linear, sqrt, or none)", c.Governor.ThresholdScaling)
	}
	if !ValidateCadenceScope(c.Governor.CadenceScope) {
		return fmt.Errorf("governor: invalid cadence_scope %q (must be aggregate or per_repo)", c.Governor.CadenceScope)
	}
	if !ValidReviewGateModes[c.Governor.ReviewGate.Mode] {
		return fmt.Errorf("governor: invalid review_gate.mode %q (must be off, shadow or enforce)", c.Governor.ReviewGate.Mode)
	}
	if err := ValidateBobSessionLabel("governor.bob.session_prefix", strings.TrimSpace(c.Governor.Bob.SessionPrefix)); err != nil {
		return err
	}
	apiReserve := c.GitHub.APIReserve
	if apiReserve == 0 {
		apiReserve = defaultGitHubAPIReserve
	}
	apiCritical := c.GitHub.APICritical
	if apiCritical == 0 {
		apiCritical = defaultGitHubAPICritical
	}
	if apiCritical >= apiReserve {
		return fmt.Errorf("github.api_critical must be less than github.api_reserve")
	}
	if !ValidateCoverageTarget(c.Governor.CoverageTarget) {
		return fmt.Errorf("governor.coverage_target must be between 1 and 100 (got %d)", c.Governor.CoverageTarget)
	}
	if c.Governor.EvalIntervalMaxS > 0 && c.Governor.EvalIntervalS > 0 && c.Governor.EvalIntervalMaxS < c.Governor.EvalIntervalS {
		return fmt.Errorf("governor.eval_interval_max_s must be greater than or equal to governor.eval_interval_s")
	}
	if err := validateCIPressure(c.Governor.CIPressureSetting); err != nil {
		return err
	}
	if c.Governor.EvalIntervalWebhookS < 0 {
		return fmt.Errorf("governor.eval_interval_webhook_s must be at least 0")
	}
	if c.Governor.WebhookWakeDebounceS < 0 {
		return fmt.Errorf("governor.webhook_wake_debounce_s must be at least 0")
	}
	if c.Governor.WebhookWakeMinGapS < 0 {
		return fmt.Errorf("governor.webhook_wake_min_gap_s must be at least 0")
	}
	if c.Governor.CIFailureKickCooldownS < 0 {
		return fmt.Errorf("governor.ci_failure_kick_cooldown_s must be at least 0")
	}
	if c.Governor.DependencyBotRebaseAfterS < 0 {
		return fmt.Errorf("governor.dependency_bot_rebase_after_s must be at least 0")
	}
	if err := validateReleaseFeeds(c.Governor.ReleaseFeeds); err != nil {
		return err
	}
	if c.Governor.MergeTrainStallWarnS < 0 {
		return fmt.Errorf("governor.merge_train_stall_warn_s must be at least 0")
	}
	if c.Governor.MergeGateSelfSatisfySoak != nil && *c.Governor.MergeGateSelfSatisfySoak < 0 {
		return fmt.Errorf("governor.merge_gate_self_satisfy_soak must be at least 0")
	}
	if c.Governor.MergeGateSelfSatisfyMaxPerPass < 0 {
		return fmt.Errorf("governor.merge_gate_self_satisfy_max_per_pass must be at least 0")
	}
	if c.Governor.ConserveIntervalMultiplier < 0 {
		return fmt.Errorf("governor.conserve_interval_multiplier must be at least 1")
	}
	if c.Governor.OptionalSweepEveryNCycles < 0 {
		return fmt.Errorf("governor.optional_sweep_every_n_cycles must be at least 1")
	}
	if c.Governor.Budget.USD < 0 {
		return fmt.Errorf("governor.budget.usd must be non-negative")
	}
	if err := c.Governor.Budget.PaceOffloadPolicy.Validate(); err != nil {
		return err
	}
	for backend, coin := range c.Governor.Budget.Coins {
		name := strings.TrimSpace(backend)
		if name == "" {
			return fmt.Errorf("governor.budget.coins: backend name is required")
		}
		if coin.TokensPerCoin <= 0 {
			return fmt.Errorf("governor.budget.coins.%s.tokens_per_coin must be positive", name)
		}
		if coin.USDPerCoin <= 0 {
			return fmt.Errorf("governor.budget.coins.%s.usd_per_coin must be positive", name)
		}
		if coin.Budget < 0 {
			return fmt.Errorf("governor.budget.coins.%s.budget must be non-negative", name)
		}
	}
	for modeName, mode := range c.Governor.Modes {
		for agentName, cadence := range mode.Cadences {
			if err := cadence.Validate(); err != nil {
				return fmt.Errorf("governor mode %s cadence for %s: %w", modeName, agentName, err)
			}
		}
		if err := validateModePolicies(modeName, mode.Policies); err != nil {
			return err
		}
	}
	if err := validateClankerCadenceClasses(c.Governor.ClankerCadenceClasses); err != nil {
		return err
	}
	for agentName, ac := range c.Agents {
		if !ValidateQueueEffect(ac.QueueEffect) {
			return fmt.Errorf("agent %s: invalid queue_effect %q (must be %s, or empty for the role default)", agentName, ac.QueueEffect, strings.Join(ValidQueueEffects, ", "))
		}
	}
	// The hive-wide default goes through the SAME gate as the per-agent field.
	// Without this a bad value here is silently normalized to off by
	// ResolveExplainModeDefault, so an operator who typed "verbose" in the
	// dashboard would see explanation stay off with nothing saying why.
	if !ValidateExplainMode(strings.TrimSpace(c.Governor.ExplainMode)) {
		return fmt.Errorf("governor: invalid explain_mode %q (must be off, brief, or full, or empty to inherit %s)", c.Governor.ExplainMode, ExplainModeEnvVar)
	}
	if err := c.Governor.WorkSource.Wavefront.Validate(); err != nil {
		return fmt.Errorf("governor: %w", err)
	}
	if err := c.Governor.WorkSource.Validate(); err != nil {
		return fmt.Errorf("governor: %w", err)
	}
	if !ValidateACMMIssueTracker(strings.TrimSpace(c.Governor.ACMM.IssueTracker)) {
		return fmt.Errorf("governor: invalid acmm.issue_tracker %q (must be %s or %s, or empty for %s)", c.Governor.ACMM.IssueTracker, ACMMIssueTrackerGitHub, ACMMIssueTrackerWorkSource, ACMMIssueTrackerGitHub)
	}
	if err := c.Escalation.ValidateSurfaces(); err != nil {
		return err
	}
	if c.Notifications.Slack != nil && c.Notifications.Slack.Enabled {
		if strings.TrimSpace(c.Notifications.Slack.AppToken) == "" {
			return fmt.Errorf("notifications.slack.app_token is required when slack.enabled is true")
		}
		if !strings.HasPrefix(strings.TrimSpace(c.Notifications.Slack.AppToken), "xapp-") {
			return fmt.Errorf("notifications.slack.app_token must start with xapp- when slack.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.Slack.BotToken) == "" {
			return fmt.Errorf("notifications.slack.bot_token is required when slack.enabled is true")
		}
		if !strings.HasPrefix(strings.TrimSpace(c.Notifications.Slack.BotToken), "xoxb-") {
			return fmt.Errorf("notifications.slack.bot_token must start with xoxb- when slack.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.Slack.ChannelID) == "" {
			return fmt.Errorf("notifications.slack.channel_id is required when slack.enabled is true")
		}
	}
	if c.Notifications.Telegram != nil && c.Notifications.Telegram.Enabled {
		if strings.TrimSpace(c.Notifications.Telegram.BotToken) == "" {
			return fmt.Errorf("notifications.telegram.bot_token is required when telegram.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.Telegram.ChatID) == "" {
			return fmt.Errorf("notifications.telegram.chat_id is required when telegram.enabled is true")
		}
	}
	if c.Notifications.Matrix != nil && c.Notifications.Matrix.Enabled {
		if strings.TrimSpace(c.Notifications.Matrix.HomeserverURL) == "" {
			return fmt.Errorf("notifications.matrix.homeserver_url is required when matrix.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.Matrix.AccessToken) == "" {
			return fmt.Errorf("notifications.matrix.access_token is required when matrix.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.Matrix.RoomID) == "" {
			return fmt.Errorf("notifications.matrix.room_id is required when matrix.enabled is true")
		}
	}
	if c.Notifications.MSTeams != nil && c.Notifications.MSTeams.Enabled {
		if strings.TrimSpace(c.Notifications.MSTeams.TenantID) == "" {
			return fmt.Errorf("notifications.msteams.tenant_id is required when msteams.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.MSTeams.ClientID) == "" {
			return fmt.Errorf("notifications.msteams.client_id is required when msteams.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.MSTeams.ClientSecret) == "" {
			return fmt.Errorf("notifications.msteams.client_secret is required when msteams.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.MSTeams.TeamID) == "" {
			return fmt.Errorf("notifications.msteams.team_id is required when msteams.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.MSTeams.ChannelID) == "" {
			return fmt.Errorf("notifications.msteams.channel_id is required when msteams.enabled is true")
		}
		if strings.TrimSpace(c.Notifications.MSTeams.WebhookURL) == "" {
			return fmt.Errorf("notifications.msteams.webhook_url is required when msteams.enabled is true")
		}
	}
	c.Governor.ClearInvalidInferenceLaunchCmds(c.Agents)
	for name, agent := range c.Agents {
		// One gate, shared with the config write path (dashboard agent-config
		// save) and agreeing with what the launcher can actually dispatch. A
		// configured gateway name is valid too: naming a gateway as the backend
		// routes that agent through it, matched case-insensitively to mirror
		// ResolveGateway.
		label := agentSourceLabel(name, agent.SourceFile())
		if err := ValidateAgentName(name); err != nil {
			return fmt.Errorf("agent %s: %w", label, err)
		}
		if err := c.Governor.ValidateBackend(agent.Backend); err != nil {
			return fmt.Errorf("agent %s: %w", label, err)
		}
		if agent.ReviewModels.Configured() {
			if !ValidateReviewModelsFallback(agent.ReviewModels.Fallback) {
				return fmt.Errorf("agent %s: invalid review_models.fallback %q (must be pinned, skip, or requires_human)", label, agent.ReviewModels.Fallback)
			}
			for i, entry := range agent.ReviewModels.Pool {
				if strings.TrimSpace(entry.Backend) == "" {
					return fmt.Errorf("agent %s: review_models.pool[%d]: backend is required", label, i)
				}
				if err := c.Governor.ValidateBackend(strings.TrimSpace(entry.Backend)); err != nil {
					return fmt.Errorf("agent %s: review_models.pool[%d]: %w", label, i, err)
				}
				if strings.TrimSpace(entry.Model) == "" {
					return fmt.Errorf("agent %s: review_models.pool[%d]: model is required", label, i)
				}
				if err := validateReviewModelEffort(entry.Backend, entry.Effort); err != nil {
					return fmt.Errorf("agent %s: review_models.pool[%d]: %w", label, i, err)
				}
			}
		}
		if err := c.Governor.ValidateLaunchCmdBackend(agent.Backend, agent.LaunchCmd); err != nil {
			return fmt.Errorf("agent %s: %w", label, err)
		}
		if !ValidateCavemanMode(agent.CavemanMode) {
			return fmt.Errorf("agent %s: invalid caveman_mode %q (must be lite, full, ultra, or wenyan)", label, agent.CavemanMode)
		}
		if !ValidateJevMode(agent.JevMode) {
			return fmt.Errorf("agent %s: invalid jev_mode %q (must be off or assist)", label, agent.JevMode)
		}
		if !ValidateExplainMode(agent.ExplainMode) {
			return fmt.Errorf("agent %s: invalid explain_mode %q (must be off, brief, or full, or empty to inherit %s)", name, agent.ExplainMode, ExplainModeEnvVar)
		}
		if !ValidateCadenceScope(agent.CadenceScope) {
			return fmt.Errorf("agent %s: invalid cadence_scope %q (must be aggregate or per_repo)", name, agent.CadenceScope)
		}
		if err := ValidateExperimentEngine(effectiveRole(name, agent), agent.Engine); err != nil {
			return fmt.Errorf("agent %s: %w", label, err)
		}
		if err := ValidateAutoCompactWindowTokens(agent.AutoCompactWindowTokens); err != nil {
			return fmt.Errorf("agent %s: %w", label, err)
		}
		if agent.ContinuousCooldown < 0 {
			return fmt.Errorf("agent %s: continuous_cooldown must be positive", name)
		}
		if agent.ContinuousBudgetPct < 0 || agent.ContinuousBudgetPct > 100 {
			return fmt.Errorf("agent %s: continuous_budget_pct must be 0 (default) or between 1 and 100", name)
		}
		if err := ValidateKickTemplateName(agent.KickTemplate); err != nil {
			return fmt.Errorf("agent %s: %w", agentSourceLabel(name, agent.SourceFile()), err)
		}
		if err := ValidateBobDisplayName(agent.BobDisplayName); err != nil {
			return fmt.Errorf("agent %s: %w", agentSourceLabel(name, agent.SourceFile()), err)
		}
		if err := ValidateBobSessionLabel("bob.session_label", strings.TrimSpace(agent.Bob.SessionLabel)); err != nil {
			return fmt.Errorf("agent %s: %w", agentSourceLabel(name, agent.SourceFile()), err)
		}
		bobSessionLabel := strings.TrimSpace(agent.Bob.SessionLabel)
		if bobSessionLabel == "" {
			bobSessionLabel = strings.TrimSpace(agent.BobDisplayName)
		}
		if bobSessionLabel == "" && strings.TrimSpace(c.Governor.Bob.SessionPrefix) != "" {
			bobSessionLabel = strings.TrimSpace(c.Governor.Bob.SessionPrefix) + name
		}
		if len(bobSessionLabel) > MaxBobSessionLabelLen {
			return fmt.Errorf("agent %s: bob session label %q is longer than %d characters", agentSourceLabel(name, agent.SourceFile()), bobSessionLabel, MaxBobSessionLabelLen)
		}
		if err := validateChannels(name, agent.Channels); err != nil {
			return err
		}
		if err := validateTools(name, agent.Tools); err != nil {
			return err
		}
		if err := validateConnections(name, agent.Connections); err != nil {
			return err
		}
		if err := validateAgentVariables(name, agent.Variables); err != nil {
			return err
		}
		if err := validateAgentSpecRef(name, agent.AgentSpec); err != nil {
			return err
		}
	}
	// Standby (RFC #7629 S2). Its own pass rather than a block inside the
	// agent loop: two of its rules (an enabled lane needs a non-empty approved
	// list; the tier map must not contradict itself) are relations between the
	// agent and the hub blocks, not properties of a single agent.
	if err := c.validateStandby(); err != nil {
		return err
	}
	// Contributor-first lanes: the role must be one contributors may act as,
	// or the flag can never do anything (contributor_first.go).
	if err := c.validateContributorFirst(); err != nil {
		return err
	}
	// Clanker-run hive agents: both dimensions ship empty, so a grant that
	// names an unpermitted role could never take effect (clanker_agents.go).
	if err := c.validateClankerAgents(); err != nil {
		return err
	}
	// External review verdict grants. Checked last so the api-reference
	// citations above keep their line numbers.
	if err := c.Review.ExternalVerdicts.Validate(); err != nil {
		return err
	}
	// Admission limits are checked against the effective perspective set,
	// because one perspective verdict costs one admission and a limit below
	// the perspective count would make review completion impossible. A hive
	// with no review.perspectives runs the built-in five, so it is checked
	// against those rather than skipped.
	if err := c.Review.ExternalVerdicts.ValidateLimits(c.Review.EffectivePerspectiveCount()); err != nil {
		return err
	}
	return nil
}

// ValidateAutoCompactWindowTokens checks the optional Claude compaction window.
func ValidateAutoCompactWindowTokens(tokens int) error {
	if tokens != 0 && tokens < 100000 {
		return fmt.Errorf("auto_compact_window_tokens must be 0 (unset) or at least 100000")
	}
	return nil
}

func (c *Config) validateJobAffinities() error {
	if c.AgentSandbox.Job != nil {
		if err := c.AgentSandbox.Job.GitHubReadProxy.Validate(); err != nil {
			return err
		}
		if err := c.AgentSandbox.Job.InferenceProxy.Validate(); err != nil {
			return err
		}
	}
	if c.AgentSandbox.Job != nil {
		if err := cruxconfig.ValidateSandboxJobAffinity(c.AgentSandbox.Job.Affinity); err != nil {
			return fmt.Errorf("agent_sandbox.job.%w", err)
		}
		if err := cruxconfig.ValidateSandboxJobTransport(c.AgentSandbox.Job); err != nil {
			return fmt.Errorf("agent_sandbox.%w", err)
		}
		if err := cruxconfig.ValidateSandboxJobMetadata(c.AgentSandbox.Job); err != nil {
			return fmt.Errorf("agent_sandbox.%w", err)
		}
	}
	names := make([]string, 0, len(c.Agents))
	for name := range c.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		agent := c.Agents[name]
		if agent.Sandbox != nil && agent.Sandbox.Job != nil {
			if err := cruxconfig.ValidateSandboxJobAffinity(agent.Sandbox.Job.Affinity); err != nil {
				return fmt.Errorf("agents.%s.sandbox.job.%w", name, err)
			}
			if err := cruxconfig.ValidateSandboxJobTransport(agent.Sandbox.Job); err != nil {
				return fmt.Errorf("agents.%s.sandbox.%w", name, err)
			}
			if err := cruxconfig.ValidateSandboxJobMetadata(agent.Sandbox.Job); err != nil {
				return fmt.Errorf("agents.%s.sandbox.%w", name, err)
			}
			effective := agent.SandboxJob(c.AgentSandbox)
			if err := cruxconfig.ValidateSandboxJobMetadata(&effective); err != nil {
				return fmt.Errorf("agents.%s.sandbox effective %w", name, err)
			}
		}
	}
	return nil
}

func validateAgentSpecRef(agentName, ref string) error {
	if strings.ContainsRune(ref, '\x00') {
		return fmt.Errorf("agent %s: agent_spec contains a NUL byte", agentName)
	}
	return nil
}

// variableNamePattern is the ${NAME} identifier shape a variable name must
// have: letters, digits and underscore, not starting with a digit. The
// dashboard's variable endpoints enforce the same shape.
var variableNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ValidVariableName reports whether name is usable as a ${NAME} variable.
func ValidVariableName(name string) bool {
	return variableNamePattern.MatchString(name)
}

// validateAgentVariables checks an agent's per-agent `variables:` block. Only
// static and env variables are allowed (script/http and the security policy are
// hive-level and seed-only), and scope must be template or both.
func validateAgentVariables(agentName string, vars map[string]VarDef) error {
	names := make([]string, 0, len(vars))
	for name := range vars {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		def := vars[name]
		if !ValidVariableName(name) {
			return fmt.Errorf("agent %s: variables.%s: invalid name (use letters, digits, underscore; not starting with a digit)", agentName, name)
		}
		if !AgentVarTypeAllowed(def.Type) {
			return fmt.Errorf("agent %s: variables.%s: type %q is not allowed per agent (only static or env; script/http are hive-level variables.defs in the seed config)", agentName, name, def.Type)
		}
		switch def.Scope {
		case "", "template", "both":
		default:
			return fmt.Errorf("agent %s: variables.%s: scope %q is invalid for a per-agent variable (must be template or both)", agentName, name, def.Scope)
		}
	}
	return nil
}

func (e EscalationConfig) ValidateSurfaces() error {
	if e.Email.Enabled {
		if strings.TrimSpace(e.Email.SMTP.Host) == "" {
			return fmt.Errorf("escalation.email.smtp.host is required when escalation.email.enabled is true")
		}
		if e.Email.SMTP.Port < 0 || e.Email.SMTP.Port > 65535 {
			return fmt.Errorf("escalation.email.smtp.port must be a valid TCP port")
		}
		if strings.TrimSpace(e.Email.From) == "" {
			return fmt.Errorf("escalation.email.from is required when escalation.email.enabled is true")
		}
		if countNonEmpty(e.Email.To) == 0 {
			return fmt.Errorf("escalation.email.to is required when escalation.email.enabled is true")
		}
		if e.Email.Digest.At != "" {
			if _, err := time.Parse("15:04", strings.TrimSpace(e.Email.Digest.At)); err != nil {
				return fmt.Errorf("escalation.email.digest.at must be HH:MM")
			}
		}
	}
	if e.Push.Enabled {
		min := strings.TrimSpace(e.Push.MinSeverity)
		if min == "" {
			min = "page"
		}
		if min != "decision" && min != "page" {
			return fmt.Errorf("escalation.push.min_severity must be decision or page")
		}
		providers := 0
		if strings.TrimSpace(e.Push.Ntfy.URL) != "" {
			providers++
		}
		if strings.TrimSpace(e.Push.Pushover.AppToken) != "" || strings.TrimSpace(e.Push.Pushover.UserKey) != "" {
			if strings.TrimSpace(e.Push.Pushover.AppToken) == "" || strings.TrimSpace(e.Push.Pushover.UserKey) == "" {
				return fmt.Errorf("escalation.push.pushover.app_token and user_key are required together")
			}
			providers++
		}
		if strings.TrimSpace(e.Push.PagerDuty.RoutingKey) != "" {
			providers++
		}
		if providers == 0 {
			return fmt.Errorf("escalation.push requires at least one provider when enabled")
		}
	}
	return nil
}

func (c *Config) validateGitHubActivityNotifications() error {
	if c.Notifications.Discord != nil && strings.TrimSpace(c.Notifications.Discord.FactoryWebhook) != "" {
		if err := validateWebhookURL(c.Notifications.Discord.FactoryWebhook); err != nil {
			return fmt.Errorf("notifications.discord.factory_webhook: %w", err)
		}
	}
	if c.Notifications.GitHubActivity == nil || !c.Notifications.GitHubActivity.Enabled {
		return nil
	}
	if c.Notifications.Discord == nil || strings.TrimSpace(c.Notifications.Discord.FactoryWebhook) == "" {
		return fmt.Errorf("notifications.github_activity requires notifications.discord.factory_webhook")
	}
	if c.Notifications.GitHubActivity.EffectiveOrg(c.Project.Org) == "" {
		return fmt.Errorf("notifications.github_activity.org or project.org is required")
	}
	if c.Notifications.GitHubActivity.PollIntervalS < 0 {
		return fmt.Errorf("notifications.github_activity.poll_interval_s must be non-negative")
	}
	if strings.TrimSpace(c.Notifications.GitHubActivity.APIURL) != "" {
		if err := validateAPIURL(c.Notifications.GitHubActivity.APIURL); err != nil {
			return fmt.Errorf("notifications.github_activity.api_url: %w", err)
		}
	}
	return nil
}

func countNonEmpty(in []string) int {
	count := 0
	for _, v := range in {
		if strings.TrimSpace(v) != "" {
			count++
		}
	}
	return count
}

func validateWebhookURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("must use http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("must include a host")
	}
	return nil
}

func validateAPIURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return fmt.Errorf("must use http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("must include a host")
	}
	return nil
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
// runtime, and rejects mention-only configs that would suppress governor kicks
// while waiting for an inbound mention. Exported so config writers such as the
// dashboard channels endpoint can fail fast before persisting.
func ValidateChannels(agentName string, channels []ChannelConfig) error {
	hasKick := false
	for _, ch := range channels {
		if ch.Type == ChannelTypeKick {
			hasKick = true
			break
		}
	}
	for i, ch := range channels {
		if ch.Type != ChannelTypeKick && ch.Type != ChannelTypeMention {
			return fmt.Errorf("agent %s: channel[%d]: type %q has no trigger runtime (only %q and %q are supported; the webhook/discord/schedule/bead runtime was removed, see #5591) — declaring it would leave the agent permanently unkicked", agentName, i, ch.Type, ChannelTypeKick, ChannelTypeMention)
		}
		if ch.Type == ChannelTypeMention && !hasKick {
			return fmt.Errorf("agent %s: channel[%d]: type %q must be paired with a %q channel; mention-only agents have no governor kick runtime and would remain permanently dormant", agentName, i, ch.Type, ChannelTypeKick)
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
	if err := validateToolsAllow(agentName, tools.Allow); err != nil {
		return err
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

// validToolName matches a plain built-in tool name as the Claude CLI's
// --tools flag takes it: an identifier such as Read, Edit, Bash or Grep.
// It deliberately rejects everything else an operator might reach for —
// mcp__github__get_issue (an MCP tool; --tools does not remove those, use
// rules or connections), Bash(git status:*) (a rule pattern, not a tool
// name) and "" (nothing to allow).
var validToolName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// validateToolsAllow checks agents.<name>.tools.allow, the built-in tool
// allowlist rendered as `--tools <names>` at launch (hivecommons/hive#26696).
// The check is on shape, not on a closed set of tool names: the CLI's own
// tool set changes between versions, and a name the CLI does not know is
// simply never enabled, so a typo can narrow an agent but never widen it.
// The shapes rejected here are the ones that would silently mean something
// else at launch: an MCP pattern would look allowed while --tools leaves MCP
// tools untouched, and "default" would restore the CLI's full default set,
// the opposite of an allowlist.
func validateToolsAllow(agentName string, allow []string) error {
	for i, name := range allow {
		name = strings.TrimSpace(name)
		if name == "" {
			return fmt.Errorf("agent %s: tools.allow[%d]: tool name is required", agentName, i)
		}
		if strings.HasPrefix(name, "mcp__") {
			return fmt.Errorf("agent %s: tools.allow[%d]: %q is an MCP tool; --tools governs built-in tools only, so listing it would not enable it (use tools.rules or connections for MCP tools)", agentName, i, name)
		}
		if strings.Contains(name, "(") {
			return fmt.Errorf("agent %s: tools.allow[%d]: %q is a rule pattern, not a tool name; put Bash(command:*) patterns in tools.rules", agentName, i, name)
		}
		// Case-insensitive to match the launch-side drop in
		// claudeAllowToolName (strings.EqualFold): a case variant that
		// passed here would be dropped at launch, the filtered list
		// would be empty, no --tools flag would be emitted, and the
		// agent would start with the CLI's FULL default tool set — the
		// opposite of the configured allowlist.
		if strings.EqualFold(name, "default") {
			return fmt.Errorf("agent %s: tools.allow[%d]: %q restores the CLI's default tool set; remove the allow list to get that instead of listing it", agentName, i, name)
		}
		if !validToolName.MatchString(name) {
			return fmt.Errorf("agent %s: tools.allow[%d]: %q is not a plain tool name (letters, digits and underscores, starting with a letter, e.g. Read, Edit, Bash)", agentName, i, name)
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

// validateReviewPerspectiveModels checks review.perspective_models the way
// agents.<name>.review_models.pool entries are checked: both halves present,
// and the backend one the governor can launch.
func (c *Config) validateReviewPerspectiveModels() error {
	names := make([]string, 0, len(c.Review.PerspectiveModels))
	for name := range c.Review.PerspectiveModels {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := c.Review.PerspectiveModels[name]
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("review.perspective_models: perspective name is required")
		}
		if strings.TrimSpace(entry.Backend) == "" {
			return fmt.Errorf("review.perspective_models[%s]: backend is required", name)
		}
		if err := c.Governor.ValidateBackend(strings.TrimSpace(entry.Backend)); err != nil {
			return fmt.Errorf("review.perspective_models[%s]: %w", name, err)
		}
		if strings.TrimSpace(entry.Model) == "" {
			return fmt.Errorf("review.perspective_models[%s]: model is required", name)
		}
		if err := validateReviewModelEffort(entry.Backend, entry.Effort); err != nil {
			return fmt.Errorf("review.perspective_models[%s]: %w", name, err)
		}
	}
	return nil
}

// validateReviewModelEffort checks a review model pin's effort. The effort is
// an instruction to the review sub-agent, not a launch flag, so a backend
// without a CLI effort control still accepts any level on
// ReasoningEffortLadder; a backend with one must name a level it accepts.
func validateReviewModelEffort(backend, effort string) error {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return nil
	}
	backend = strings.TrimSpace(backend)
	if _, closed := ReasoningEffortsByBackend[backend]; closed {
		return ValidateReasoningEffort(backend, effort)
	}
	if ReasoningEffortRank(effort) < 0 || effort != strings.ToLower(effort) {
		return fmt.Errorf("invalid reasoning effort %q (accepted: %s)", effort, strings.Join(ReasoningEffortLadder, ", "))
	}
	return nil
}

// validateReviewFinalReview checks review.final_review
// (hivecommons/hive#21582). The model pin follows the perspective_models
// rules. Two settings are refused alongside it because either would leave a
// PR unable to ever receive the final pass: max_perspectives_per_pr caps a
// head below the full set, and review heads ask every perspective of every
// head with no plain reviewer left to hold one back.
func (c *Config) validateReviewFinalReview() error {
	if !c.Review.FinalReview.Enabled {
		return nil
	}
	return c.finalReviewError(c.Review.FinalReview)
}

// FinalReviewEnableError reports why turning review.final_review on would
// fail config load, or nil when it may be turned on. The dashboard toggle
// asks before it persists, so a switch never writes an overlay the next
// load refuses.
func (c *Config) FinalReviewEnableError() error {
	f := c.Review.FinalReview
	f.Enabled = true
	return c.finalReviewError(f)
}

func (c *Config) finalReviewError(f FinalReviewConfig) error {
	backend, model := strings.TrimSpace(f.Backend), strings.TrimSpace(f.Model)
	if model == "" {
		if backend != "" || strings.TrimSpace(f.Effort) != "" {
			return fmt.Errorf("review.final_review: backend and effort need a model")
		}
	} else {
		if backend == "" {
			return fmt.Errorf("review.final_review: backend is required with a model")
		}
		if err := c.Governor.ValidateBackend(backend); err != nil {
			return fmt.Errorf("review.final_review: %w", err)
		}
		if err := validateReviewModelEffort(backend, f.Effort); err != nil {
			return fmt.Errorf("review.final_review: %w", err)
		}
	}
	if c.Review.MaxPerspectivesPerPR > 0 {
		return fmt.Errorf("review.final_review: cannot be combined with review.max_perspectives_per_pr (%d): the cap would stop the final pass from ever being asked", c.Review.MaxPerspectivesPerPR)
	}
	if heads := c.ExpectedReviewHeads(); len(heads) > 0 {
		return fmt.Errorf("review.final_review: not supported with review_heads (%s): head dispatch asks every perspective at once", strings.Join(heads, ", "))
	}
	return nil
}

// validateGitHubIdentities refuses github.identities shapes that would put a
// reviewer App where it cannot work or would weaken the author/reviewer split
// (#20559, phase 1 of #20153). Absent identities pass untouched.
func (c *Config) validateGitHubIdentities() error {
	ids := c.GitHub.Identities
	if ids == nil {
		return nil
	}
	if c.AllReposOffGitHub() {
		return fmt.Errorf("github.identities: not supported when every repo is on a non-GitHub forge (project.forge %q)", c.Project.ForgeKind())
	}
	r := ids.Reviewer
	if r == nil {
		return nil
	}
	if r.AllowApprove != nil {
		return fmt.Errorf("github.identities.reviewer.allow_approve: not supported; a reviewer APPROVE is always posted as COMMENT and merge stays on the author App - remove the key")
	}
	if r.AppID <= 0 {
		return fmt.Errorf("github.identities.reviewer.app_id is required and must be positive")
	}
	if r.InstallationID <= 0 {
		return fmt.Errorf("github.identities.reviewer.installation_id is required and must be positive")
	}
	// HasApp, not ResolvedAppID: the latter falls back to the forge's default
	// App ID, which a PAT-only hive never actually authenticates as.
	if !c.GitHub.HasApp() {
		return fmt.Errorf("github.identities.reviewer requires the author GitHub App (github.app_id); PAT-only auth (github.token) cannot carry a reviewer App")
	}
	if r.AppID == c.GitHub.AppID {
		return fmt.Errorf("github.identities.reviewer.app_id %d is the author App (github.app_id); the reviewer must be a separate App", r.AppID)
	}
	return nil
}
