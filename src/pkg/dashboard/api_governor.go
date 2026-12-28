package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/logread"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hooks"
)

func (s *Server) handleGovernorConfigGet(w http.ResponseWriter, r *http.Request) {
	cfg := s.deps.Config

	// Build agents list
	agents := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		agents = append(agents, name)
	}

	// Extract thresholds from modes (exclude idle which is always 0)
	thresholds := map[string]int{}
	for modeName, mode := range cfg.Governor.Modes {
		if modeName != "idle" {
			thresholds[modeName] = mode.Threshold
		}
	}

	// The raw map above is what the operator SET (0 = unset). The governor
	// ladders on the resolved values, which for an unset mode are the defaults
	// scaled by repo count (#3498). Send both, so the settings panel can show
	// the numbers actually in force next to the ones being edited instead of
	// falling back to its own copy of the unscaled defaults.
	repoCount := cfg.Project.RepoCount()
	thresholdRepoCount := repoCount
	if cfg.Governor.CadenceScopeMode() == config.CadenceScopePerRepo {
		thresholdRepoCount = 1
	}
	effectiveThresholds := map[string]int{
		"quiet": cfg.Governor.EffectiveThreshold("quiet", thresholdRepoCount),
		"busy":  cfg.Governor.EffectiveThreshold("busy", thresholdRepoCount),
		"surge": cfg.Governor.EffectiveThreshold("surge", thresholdRepoCount),
	}
	pinnedThresholds := map[string]bool{}
	if !cfg.Governor.ThresholdsArePackSeeded() {
		for _, modeName := range []string{"quiet", "busy", "surge"} {
			if mode, ok := cfg.Governor.Modes[modeName]; ok && mode.Threshold > 0 {
				pinnedThresholds[modeName] = true
			}
		}
	}

	// Build full org/repo paths
	org := cfg.Project.Org
	repos := make([]string, 0, len(cfg.Project.Repos))
	repoSelfAuthorizationHold := make(map[string]map[string]any, len(cfg.Project.Repos))
	repoReporterTrustHold := make(map[string]map[string]any, len(cfg.Project.Repos))
	repoLabelDriven := make(map[string]map[string]any, len(cfg.Project.Repos))
	// #15335 current-base gate: same three-way shape as #5117/#9665
	// (hive-wide default on the Features tab, per-repo override here).
	repoCurrentBase := make(map[string]map[string]any, len(cfg.Project.Repos))
	// Per-repo open-PRs mode (repo_policies[].open_prs): the repo's own
	// mode and the effective one after project.open_prs.
	repoOpenPRs := make(map[string]map[string]any, len(cfg.Project.Repos))
	// Per-repo path ignore list (#21574): the patterns the owner declared
	// out of scope, always an array so the editor can render its empty state.
	repoIgnorePaths := make(map[string]map[string]any, len(cfg.Project.Repos))
	repoWaitForBaseChecks := make(map[string][]string, len(cfg.Project.Repos))
	// Per-repo clanker-requested overrides (hivecommons/hive#23935): the
	// effective policy and the raw override, so a row shows both.
	repoClankerRequested := make(map[string]map[string]any, len(cfg.Project.Repos))
	for _, repo := range cfg.Project.Repos {
		full := repo
		if strings.Contains(repo, "/") {
			repos = append(repos, repo)
		} else {
			full = org + "/" + repo
			repos = append(repos, full)
		}
		entry := map[string]any{"effective": cfg.SelfAuthorizationHoldEnabledForRepoAtLevel(repo, cfg.ACMMLevelOrZero())}
		if rp, ok := cfg.RepoPolicyFor(repo); ok && rp.SelfAuthorizationHold != nil {
			entry["value"] = *rp.SelfAuthorizationHold
		}
		repoSelfAuthorizationHold[full] = entry
		rtEntry := map[string]any{"effective": cfg.ReporterTrustHoldEnabledForRepo(repo)}
		if rp, ok := cfg.RepoPolicyFor(repo); ok && rp.ReporterTrustHold != nil {
			rtEntry["value"] = *rp.ReporterTrustHold
		}
		repoReporterTrustHold[full] = rtEntry
		repoLabelDriven[full] = labelDrivenRepoPayload(cfg, repo)
		cbEntry := map[string]any{"effective": cfg.AutoMerge.RequireCurrentBaseFor(full)}
		if v := cfg.AutoMerge.CurrentBaseOverrideFor(full); v != nil {
			cbEntry["value"] = *v
		}
		repoCurrentBase[full] = cbEntry
		repoOpenPRs[full] = repoOpenPRsPayload(cfg, repo)
		repoIgnorePaths[full] = repoIgnorePathsPayload(cfg, repo)
		repoWaitForBaseChecks[full] = nonNilStrings(cfg.WaitForBaseChecks(repo))
		repoClankerRequested[full] = repoClankerRequestedPayload(cfg, repo)
	}
	// hivecommons/hive#11313 label-driven approval, rendered on the Repos tab
	// next to the per-repo opt-in. EFFECTIVE values are sent for the defaulted
	// lists; the *Set flags say whether the operator overrode a default.
	labelDrivenApproval := map[string]any{
		"approvalLabels":     cfg.LabelDrivenApprovalLabelsDefault(),
		"approvalLabelsSet":  cfg.Project.LabelDrivenApprovalLabels != nil,
		"trustOrgMembers":    cfg.LabelDrivenTrustOrgMembers(),
		"trustOrgMembersSet": cfg.Project.LabelDrivenTrustOrgMembers != nil,
		"trustedBots":        cfg.LabelDrivenTrustedBots(),
		"trustedBotsSet":     cfg.Project.LabelDrivenTrustedBots != nil,
		"docsAnchor":         "label-driven-repositories",
	}
	// #9665 reporter trust, rendered on the Labels tab (who is trusted, what
	// label everyone else needs) and the Repos tab (the merge hold). EFFECTIVE
	// values are sent for the two defaulted lists so the UI shows what is in
	// force; the *Set flags say whether the operator overrode the default.
	reporterTrust := cfg.Project.IssueFilter.ReporterTrust
	reporterTrustPayload := map[string]any{
		"enabled":                   reporterTrust.IsEnabled(),
		"trustedAssociations":       reporterTrust.EffectiveTrustedAssociations(),
		"trustedAssociationsSet":    len(reporterTrust.TrustedAssociations) > 0,
		"trustedLogins":             append([]string{}, reporterTrust.TrustedLogins...),
		"untrustedRequireLabels":    reporterTrust.EffectiveUntrustedRequireLabels(),
		"untrustedRequireLabelsSet": len(reporterTrust.UntrustedRequireLabels) > 0,
		"knownAssociations":         config.KnownAuthorAssociations,
		"clankerRequested":          reporterTrust.ClankerRequestedOn(),
		"clankerRequestedLabel":     reporterTrust.EffectiveClankerRequestedLabel(),
		"clankerRequestedAddendum":  reporterTrust.ClankerRequestedAddendum,
		// hivecommons/hive#23935 clanker-requested PR policy, rendered on the
		// Labels tab. Effective values are sent so the editor shows what is in
		// force; the *Set flag says whether the operator overrode the default.
		"clankerRequestedAction":           reporterTrust.EffectiveClankerRequestedAction().String(),
		"clankerRequestedApprovedTiers":    clankerEffectiveApprovedTiers(reporterTrust),
		"clankerRequestedApprovedTiersSet": reporterTrust.ClankerRequestedApprovedTiers != nil,
		"clankerRequestedApprovedUsers":    clankerUsersPayload(reporterTrust.ClankerRequestedApprovedUsers),
		"clankerRequestedCloseMessage":     reporterTrust.ClankerRequestedCloseMessage,
		"clankerRequestedParkMessage":      reporterTrust.ClankerRequestedParkMessage,
		"knownClankerActions":              config.KnownHiveClankerActions,
		"knownClankerRepoActions":          config.KnownClankerActions,
		"knownContributorTiers":            config.KnownContributorTiers,
		"defaultClankerCloseMessage":       github.ClankerNoticeDefaultText(config.ClankerActionClose),
		"defaultClankerParkMessage":        github.ClankerNoticeDefaultText(config.ClankerActionPark),
	}
	hardSuppress := cfg.Project.IssueFilter.HardSuppressLabels
	hardSuppressPayload := map[string]any{
		"needsHuman":     hardSuppress.EffectiveNeedsHuman(),
		"needsDirection": hardSuppress.EffectiveNeedsDirection(),
		"needsDecision":  hardSuppress.EffectiveNeedsDecision(),
		"needsSpec":      hardSuppress.EffectiveNeedsSpec(),
	}

	// Build notifications — mask sensitive values like the old hive does.
	notifications := s.governorNotificationsPayload()

	// governor.merge_gate_self_satisfy_* (hivecommons/hive#24363): the
	// EFFECTIVE values so the Settings fields never render empty. The kill
	// switch is shown as its own state (default on): a soak of 0 disables
	// the pass and stays visible in the soak field beside it.
	selfSatisfyKillSwitch := cfg.Governor.MergeGateSelfSatisfyEnabled == nil || *cfg.Governor.MergeGateSelfSatisfyEnabled
	_, selfSatisfySoak, selfSatisfyMaxPerPass := cfg.MergeGateSelfSatisfy()

	primaryRepo := cfg.Project.PrimaryRepo
	if primaryRepo != "" && org != "" && !strings.Contains(primaryRepo, "/") {
		primaryRepo = org + "/" + primaryRepo
	}

	jsonResponse(w, map[string]interface{}{
		"agents":              agents,
		"thresholds":          thresholds,
		"effectiveThresholds": effectiveThresholds,
		"pinnedThresholds":    pinnedThresholds,
		"cadenceScope":        cfg.Governor.CadenceScopeMode(),
		"thresholdScaling":    cfg.Governor.ThresholdScalingMode(),
		"coverageTarget":      cfg.Governor.EffectiveCoverageTarget(),
		"repoCount":           repoCount,
		"labels":              cfg.Governor.Labels.Exempt,
		"holdLabels":          github.HoldLabels,
		// automergeLabel is the configured governor.labels.automerge ("" =
		// default); automergeLabelDefault is the label used when it is empty.
		"automergeLabel":        cfg.Governor.Labels.AutoMerge,
		"automergeLabelDefault": config.DefaultAutoMergeLabel,
		// governor.labels.priority (hivecommons/hive#22215):
		// labelPriority is the configured label-to-priority mapping (null =
		// absent, the legacy seeding from HIVE_ACTIONABLE_PRIORITY_LABELS
		// and priority_order); labelPriorityDefaults is the default mapping
		// the Settings table offers as "Restore defaults".
		"labelPriority":         cfg.Governor.Labels.Priority,
		"labelPriorityDefaults": github.DefaultLabelPriority,
		"stageLabelsEnabled":    cfg.Governor.Labels.Stage.IsEnabled(),
		"stageLabelsDwell":      formatStageDwell(cfg.Governor.Labels.Stage.Dwell),
		"stageLabelsDebounce":   cfg.Governor.Labels.Stage.Debounce,
		// governor.labels.stage.contributor_nudge.* and presence_window
		// (hivecommons/hive#12436): the stage-072 contributor nudge.
		"stageNudgeEnabled": cfg.Governor.Labels.Stage.ContributorNudge.IsEnabled(),
		"stageNudgeRenudge": cfg.Governor.Labels.Stage.ContributorNudge.RenudgeInterval,
		// auto_merge.nudge_repeat_after (hivecommons/hive#17067): the
		// same-reason re-nudge window the legacy renudge_interval defers to.
		"nudgeRepeatAfter": cfg.AutoMerge.NudgeRepeatAfter,
		// project.filed_for_help_release_after (hivecommons/hive#23105,
		// #23288): empty, a Go duration, or "off".
		"filedForHelpReleaseAfter": cfg.Project.FiledForHelpReleaseAfter,
		// governor.labels.stage.contributor_nudge.ci_failure_cooldown
		// (hivecommons/hive#17328): the fold window for a changed
		// failing-check set.
		"stageNudgeCICooldown": cfg.Governor.Labels.Stage.ContributorNudge.CIFailureCooldown,
		"stagePresenceWindow":  cfg.Governor.Labels.Stage.PresenceWindow,
		// governor.labels.stage.abandon_after / abandon_close_repos: the
		// stale contributor PR idle clock ("" = off) and the repositories
		// that close abandoned PRs (ACMM L6 only).
		"stageAbandonAfter":      cfg.Governor.Labels.Stage.AbandonAfter,
		"stageAbandonCloseRepos": nonNilStrings(cfg.Governor.Labels.Stage.AbandonCloseRepos),
		// governor.labels.stage.abandon_after_trusted: the same clock for
		// a trusted contributor's PR ("" = never flagged).
		"stageAbandonAfterTrusted": cfg.Governor.Labels.Stage.AbandonAfterTrusted,
		// governor.labels.stage.adoption.enabled / contributor_grace_*: the
		// stage-074 adoption of red contributor PRs.
		"stageAdoptionEnabled": cfg.Governor.Labels.Stage.Adoption.IsEnabled(),
		// governor.labels.stage.adoption.maintainer_policy: adopt | ask |
		// never, what adoption does when the author maintains the
		// repository (hivecommons/hive#14524).
		"stageAdoptionMaintainerPolicy": cfg.Governor.Labels.Stage.Adoption.EffectiveMaintainerPolicy(),
		// governor.labels.stage.adoption.person_after / person_grace /
		// person_repos / person_human_repos (hivecommons/hive#19395): the
		// opt-in timer for a person's sent-back PR ("" after = off, ""
		// grace = the 24h default; ACMM L6 only).
		"stageAdoptionPersonAfter":      cfg.Governor.Labels.Stage.Adoption.PersonAfter,
		"stageAdoptionPersonGrace":      cfg.Governor.Labels.Stage.Adoption.PersonGrace,
		"stageAdoptionPersonRepos":      nonNilStrings(cfg.Governor.Labels.Stage.Adoption.PersonRepos),
		"stageAdoptionPersonHumanRepos": nonNilStrings(cfg.Governor.Labels.Stage.Adoption.PersonHumanRepos),
		"stageStalledRequireQuiet":      cfg.Governor.Labels.Stage.Stalled.IsRequireQuiet(),
		// governor.labels.stage.engine.mode: the ADR-0025 central stage
		// engine's rollout switch (off | shadow | enforce).
		"stageEngineMode":   cfg.Governor.Labels.Stage.Engine.EffectiveMode().String(),
		"stageGraceOnline":  cfg.Governor.Labels.Stage.ContributorGraceOnline,
		"stageGraceOffline": cfg.Governor.Labels.Stage.ContributorGraceOffline,
		// requireLabels is the OPPOSITE polarity from "labels" (exempt):
		// project.issue_filter.require_labels — when non-empty, agents may
		// ONLY initiate work on issues carrying at least one of them. Edited
		// on the same Labels tab so operators have one place for label policy.
		"requireLabels":                  cfg.Project.IssueFilter.RequireLabels,
		"hardSuppressLabels":             hardSuppressPayload,
		"writingGuide":                   cfg.Project.WritingGuide,
		"repos":                          repos,
		"primaryRepo":                    primaryRepo,
		"selfAuthorizationHold":          cfg.GitHub.SelfAuthorizationHoldEnabledAtLevel(cfg.ACMMLevelOrZero()),
		"repoSelfAuthorizationHold":      repoSelfAuthorizationHold,
		"selfAuthorizationHoldEnvLocked": cfg.GitHub.SelfAuthorizationHoldEnvOverrideSet(),
		"reporterTrust":                  reporterTrustPayload,
		"reporterTrustHold":              cfg.GitHub.ReporterTrustHoldEnabled(reporterTrust.IsEnabled()),
		"reporterTrustHoldSet":           cfg.GitHub.ReporterTrustHold != nil,
		"repoReporterTrustHold":          repoReporterTrustHold,
		"reporterTrustHoldEnvLocked":     cfg.GitHub.ReporterTrustHoldEnvOverrideSet(),
		"repoLabelDriven":                repoLabelDriven,
		"repoClankerRequested":           repoClankerRequested,
		"labelDrivenApproval":            labelDrivenApproval,
		"currentBaseDefault":             cfg.AutoMerge.CurrentBaseDefaultEnabled(),
		"repoCurrentBase":                repoCurrentBase,
		"repoOpenPRs":                    repoOpenPRs,
		"repoIgnorePaths":                repoIgnorePaths,
		"repoWaitForBaseChecks":          repoWaitForBaseChecks,
		"openPRsHiveWide":                cfg.Project.PRsAllowed(),
		// Kick-list caps, rendered on the Repos tab. The EFFECTIVE values are
		// sent (defaults and ceiling already resolved) so the fields always
		// show the number actually in force rather than an empty box when the
		// operator has never set one (hivecommons/hive#7368).
		"maxIssuesPerKick": cfg.Governor.KickLimits.IssuesPerKick(),
		"maxPRsPerKick":    cfg.Governor.KickLimits.PRsPerKick(),
		"budget": map[string]interface{}{
			"totalTokens": cfg.Governor.Budget.TotalTokens,
			"usd":         cfg.Governor.Budget.USD,
			"periodDays":  cfg.Governor.Budget.PeriodDays,
			"criticalPct": cfg.Governor.Budget.CriticalPct,
			"coins":       cfg.Governor.Budget.Coins,
			// Advice-only budget pace settings (#25550). The effective
			// mode and ratios are sent so the fields show what is in force.
			"paceOffload":      cfg.Governor.Budget.EffectivePaceOffloadMode(),
			"paceUpperRatio":   cfg.Governor.Budget.PaceOffloadPolicy.Effective().UpperRatio,
			"paceLowerRatio":   cfg.Governor.Budget.PaceOffloadPolicy.Effective().LowerRatio,
			"paceNeverOffload": append([]string{}, cfg.Governor.Budget.PaceOffloadPolicy.NeverOffload...),
		},
		"notifications": notifications,
		"health": map[string]interface{}{
			"modelLock": cfg.Governor.Health.ModelLock,
			"watchdog":  watchdogConfigPayload(cfg),
		},
		"sensing": map[string]interface{}{
			"ghRatePatterns":     cfg.Governor.Sensing.GHRatePatterns,
			"cliExcludePatterns": cfg.Governor.Sensing.CLIExcludePatterns,
			"loginPatterns":      cfg.Governor.Sensing.LoginPatterns,
			"ttlSeconds":         cfg.Governor.Sensing.TTLSeconds,
			"pullbackSeconds":    cfg.Governor.Sensing.PullbackSeconds,
		},
		"merge_train_stall_warn_s": int(cfg.MergeTrainStallWarn() / time.Second),
		// governor.merge_gate_self_satisfy_* (hivecommons/hive#24363),
		// editable in Settings → Features → Auto-merge.
		"merge_gate_self_satisfy_enabled":      selfSatisfyKillSwitch,
		"merge_gate_self_satisfy_stage_050":    cfg.MergeGateSelfSatisfyStage050(),
		"merge_gate_self_satisfy_soak_s":       int(selfSatisfySoak / time.Second),
		"merge_gate_self_satisfy_max_per_pass": selfSatisfyMaxPerPass,
		"logging":                              loggingSectionResponse(cfg),
		"dashboard":                            dashboardSettingsResponse(cfg),
		"backends":                             backendsPolicyResponse(cfg),
		"litellm":                              litellmSectionResponse(&cfg.Governor.LiteLLM),
		"trajectory":                           trajectorySectionResponse(&cfg.Governor),
		"classifier":                           classifierSectionResponse(cfg),
		"features":                             s.featuresSectionWithLinked(cfg),
		"review":                               reviewSectionResponse(cfg),
		"scanner":                              scannerSectionResponse(cfg),
		"review_bots":                          reviewBotsSectionResponse(cfg),
		"auto_merge":                           s.autoMergeSectionResponseWithBots(cfg),
		"convergence":                          s.convergenceSectionResponse(cfg),
		"sla":                                  slaSectionResponse(cfg),
		"advisory":                             advisorySectionResponse(cfg),
		"project_observability":                s.projectObservabilityResponse(cfg),
		"replan":                               replanSectionResponse(cfg),
		"decisions_delegate":                   decisionsDelegateSectionResponse(cfg),
		"tokens_source":                        s.tokensSourceSectionResponse(cfg),
		"code_scanning":                        s.codeScanningSectionResponse(cfg),
		"question_autoclose":                   questionAutocloseSectionResponse(cfg),
		"fleet_report":                         s.fleetReportSectionResponse(cfg),
		"release_sentinel":                     releaseSentinelSectionResponse(cfg),
		"work_source":                          s.workSourceSectionResponse(cfg),
		"security":                             securitySectionResponse(cfg),
		"integration_orchestration":            s.integrationConfig(),
		"attribution": map[string]interface{}{
			// Effective value (default ON when unset) — the UI renders the
			// switch from this, so an untouched hive shows it on.
			"attributionTrailer": cfg.Governor.AttributionTrailerEnabled(),
		},
		"general_advanced": s.generalAdvancedSectionResponse(cfg),
		// Whether a settings save can be accepted right now, and the controls
		// an environment variable makes read-only (#27678).
		"settings_write": s.settingsWriteStatus(),
		"hub": map[string]interface{}{
			"enabled": cfg.HubView().Enabled,
			// namespace is read-only, runtime-derived display info (never
			// persisted to hive.yaml, never accepted back on save) — the
			// Kubernetes namespace this pod is actually running in. See
			// podNamespace's doc comment for the POD_NAMESPACE/NAMESPACE/
			// service-account-file fallback chain. Omitted (empty string)
			// outside a cluster, which the Hub tab renders by skipping the
			// line rather than showing a blank/"undefined" value.
			"namespace": podNamespace(),
			"url":       cfg.HubView().URL,
			// dashboard_url_owner says who may change dashboard_url (#7451):
			// "hub" on a hub-managed spoke (the hub's ingress terminates the
			// hostname and the heartbeat pushes the vanity URL, so an edit is
			// reverted — and until then feeds the OAuth callback origin), else
			// "spoke". public_url is dashboard.public_url, the operator-owned
			// field that already wins over dashboard_url for OAuth and is never
			// overwritten by the heartbeat — the right knob for a local vanity
			// host. Both are read-only display info, never accepted on save.
			"dashboard_url":            cfg.HubView().DashboardURL,
			"dashboard_url_owner":      dashboardURLOwner(s.hubOwnsDashboardURL()),
			"public_url":               cfg.Dashboard.PublicURL,
			"snapshot_url":             cfg.HubView().SnapshotURL,
			"is_public":                cfg.HubView().IsPublic,
			"auto_snapshot":            cfg.HubView().AutoSnapshot,
			"snapshot_frame_ancestors": cfg.Dashboard.SnapshotFrameAncestors,
			"auto_upgrade":             cfg.HubView().AutoUpgrade,
			// heartbeat_omit is read-only display of the identifier classes
			// withheld from hub telemetry; it is set in hive.yaml, not here.
			"heartbeat_omit": heartbeatOmitForDisplay(cfg.HubView().HeartbeatOmit),
			// auto_upgrade_mode is the configured SCHEDULE (instant/daily/weekly)
			// surfaced read-only so the governor Settings overlay Hub tab can
			// show the auto-update policy the reporter went looking for (#6962).
			// Empty means the spoke does not know its schedule; the UI renders
			// that as an explicit "unknown", never a guess.
			"auto_upgrade_mode":                cfg.HubView().AutoUpgradeMode,
			"snapshot_interval_min":            cfg.HubView().SnapshotIntervalMin,
			"contribute_suspended":             cfg.HubView().ContributeSuspended,
			"contribute_wall_enabled":          cfg.HubView().ContributeWallEnabled,
			"contribute_wall_retention_days":   cfg.HubView().ContributeWallRetentionDays,
			"contribute_titles_mode":           cfg.HubView().ContributeTitlesMode,
			"contribute_authors_mode":          cfg.HubView().ContributeAuthorsMode,
			"contribute_labels_mode":           cfg.HubView().ContributeLabelsMode,
			"contribute_allow_labels":          cfg.HubView().ContributeAllowLabels,
			"contribute_deny_labels":           cfg.HubView().ContributeDenyLabels,
			"contribute_skip_labels":           cfg.HubView().ContributeSkipLabelPatterns(),
			"contribute_needs_decision_label":  cfg.HubView().ContributeNeedsDecisionLabelOrDefault(),
			"contribute_deny_titles":           cfg.HubView().ContributeDenyTitles,
			"contribute_deny_authors":          cfg.HubView().ContributeDenyAuthors,
			"contribute_allow_models":          cfg.HubView().ContributeAllowModels,
			"contribute_reject_unknown_models": cfg.HubView().ContributeRejectUnknownModels,
			"contribute_model_preference":      cfg.HubView().ContributeModelPreference,
			"contribute_accepted_model_names":  config.NormalizeContributeAcceptedModelNames(cfg.HubView().ContributeAcceptedModelNames),
			"contribute_model_request_url":     cfg.HubView().ContributeModelRequestURL,
			// #24110: where the readable names and the patterns disagree, so
			// the Model Filter settings can warn the owner.
			"contribute_accepted_model_names_unmatched":    contributeModelNamesUnmatched(cfg.HubView()),
			"contribute_allow_models_without_display_name": contributeModelPatternsUncovered(cfg.HubView()),
			"contribute_model_names_warning":               cfg.HubView().ContributeModelNamesWarning(),
			"contribute_min_reasoning_effort":              cfg.HubView().ContributeMinReasoningEffort,
			"contribute_reject_unknown_effort":             cfg.HubView().ContributeRejectUnknownEffort,
			"contribute_reasoning_effort_ladder":           config.ReasoningEffortLadder,
			"contribute_repo_filters":                      cfg.HubView().ContributeRepoFilters,
			"contribute_skip_assigned_to_others":           cfg.HubView().ContributeSkipAssignedToOthers,
			// Cooldown toggle + period. contribute_cooldown_enabled is the RESOLVED
			// on/off (nil pointer -> true) so both UI surfaces render a concrete
			// switch state; contribute_cooldown_hours is the EFFECTIVE period (the
			// 168h default surfaces when unset) so the number input shows the value
			// actually in force.
			"contribute_cooldown_enabled": cfg.HubView().IsContributeCooldownEnabled(),
			"contribute_cooldown_hours":   cfg.HubView().ContributeCooldownHoursOrDefault(),
			// contribute.max_parallel_fixes / contribute.min_focus_window:
			// the red-PR fix budget. The sub-session cap is per relay
			// connection (hivecommons/hive#25905); the focus window stays
			// per contributor (hivecommons/hive#12436).
			"contribute_max_parallel_fixes": cfg.Contribute.EffectiveMaxParallelFixes(),
			"contribute_min_focus_window":   cfg.Contribute.MinFocusWindow,
			"contribute_delegatable_roles":  normalizeContributeDelegatableRoles(cfg.HubView().ContributeDelegatableRoles),
			// Clanker-run hive agents: a SEPARATE, stricter path that ships
			// empty. clanker_agent_roles_available is every configured agent
			// role an operator may choose (supervisor excluded), so the
			// contributor relay section can offer the full set as ticks.
			"clanker_agent_roles":  normalizeClankerAgentRoles(cfg.HubView().ClankerAgentRoles),
			"clanker_agent_grants": normalizeClankerAgentGrants(cfg.HubView().ClankerAgentGrants),
			// Whether a ClankeR adjudicator's REPAIR or DE-ESCALATE lifts the
			// hive's own needs-human at once (true) or is handed to a
			// maintainer for confirmation (false, the default). Separate
			// from the role tick and the grant on purpose
			// (clanker_adjudication_lane.go, hivecommons/hive#26216).
			"clanker_adjudicator_lifts_needs_human": cfg.HubView().ClankerAdjudicatorLiftsNeedsHuman,
			// Live runners per login and role, read-only: the settings view
			// shows what a grant's max_runners is currently admitting, next to
			// the cap itself.
			"clanker_agent_runners":         s.clankerRunnerCounts(time.Now()),
			"clanker_agent_roles_available": clankerAgentRoleChoices(cfg),
			// The deliberate exclusions (role -> reason): the only roles no
			// setting can make runnable. Everything else follows the
			// configured agents, so the exclusion is shown as a rule rather
			// than left as an absence from the list above.
			"clanker_agent_roles_never_runnable": config.ClankerNeverRunnableRoles(),
			// Permitted roles and grants whose agent is no longer configured.
			// They admit nobody; the settings view lists them for removal.
			"clanker_agent_orphans": cfg.ClankerAgentOrphans(),
			// Which roles have a work lane a Clanker can actually be handed
			// (review queue, issue lane, CI queue) and which have none, with the reason
			// (clanker_role_lanes.go, hivecommons/hive#25060). The dashboard
			// uses it so an operator does not grant a role that would sit idle.
			"clanker_agent_role_lanes": clankerAgentRoleLaneChoices(cfg),
			"contribute_announcement":  s.activeContributeAnnouncement(),
			"contribute_help_links":    s.contributeHelpLinks(),
			"disabled_repos":           s.normalizedHubDisabledRepos(),
			"disabled_repos_raw":       cfg.HubView().DisabledRepos,
			"disabled_tiers":           cfg.HubView().DisabledTiers,
			"tier_limits":              cfg.HubView().TierLimits,
			// available_repos is the READ-ONLY list of repo full-names the hive knows
			// about (from the live status snapshot), so the Management tab can render
			// a per-repo enable toggle mirror of the Governor Hub "Repos for Contribute"
			// list. A repo is ENABLED unless it appears in disabled_repos.
			"available_repos": s.contributeAvailableRepos(),
			// settings backs the scalar hub keys (identity, already-done
			// handling, NPS, task-status push, upgrade drain, hub-only
			// secrets as set/not set). See hubSettingsResponse.
			"settings": s.hubSettingsResponse(cfg),
		},
	})
}

// contributeAvailableRepos returns the sorted, de-duplicated set of repo full-names
// the hive currently knows about (from the status snapshot). Read-only; used to
// render the "Repos for Contribute" enable toggles in the Management tab mirror.
func (s *Server) contributeAvailableRepos() []string {
	seen := map[string]struct{}{}
	var out []string
	s.statusMu.RLock()
	if s.status != nil {
		for _, repo := range s.status.Repos {
			name := repo.Full
			if name == "" {
				name = repo.Name
			}
			if name == "" {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	s.statusMu.RUnlock()
	sort.Strings(out)
	return out
}

func (s *Server) normalizedHubDisabledRepos() []string {
	cfg := s.deps.Config
	return s.normalizeHubDisabledReposForWrite(cfg.HubView().DisabledRepos)
}

func (s *Server) normalizeHubDisabledReposForWrite(disabled []string) []string {
	cfg := s.deps.Config
	repos := s.contributeAvailableRepos()
	repos = append(repos, cfg.Project.Repos...)
	normalized, _ := config.NormalizeDisabledReposForRepos(cfg.Project.Org, repos, disabled)
	return normalized
}

func (s *Server) handleGovernorSensing(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		EvalIntervalS      int      `json:"eval_interval_s"`
		GHRatePatterns     []string `json:"ghRatePatterns"`
		CLIExcludePatterns []string `json:"cliExcludePatterns"`
		LoginPatterns      []string `json:"loginPatterns"`
		TTLSeconds         int      `json:"ttlSeconds"`
		PullbackSeconds    int      `json:"pullbackSeconds"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	const minEvalIntervalS = 10    // 10 seconds minimum
	const maxEvalIntervalS = 86400 // 24 hours
	if body.EvalIntervalS != 0 {
		if body.EvalIntervalS < minEvalIntervalS || body.EvalIntervalS > maxEvalIntervalS {
			jsonError(w, fmt.Sprintf("eval_interval_s must be between %d and %d", minEvalIntervalS, maxEvalIntervalS), http.StatusBadRequest)
			return
		}
		s.deps.Config.Governor.EvalIntervalS = body.EvalIntervalS
	}
	if body.GHRatePatterns != nil {
		for _, p := range body.GHRatePatterns {
			if _, err := regexp.Compile(p); err != nil {
				jsonError(w, fmt.Sprintf("invalid ghRatePattern regex %q: %v", p, err), http.StatusBadRequest)
				return
			}
		}
		s.deps.Config.Governor.Sensing.GHRatePatterns = body.GHRatePatterns
	}
	if body.CLIExcludePatterns != nil {
		for _, p := range body.CLIExcludePatterns {
			if _, err := regexp.Compile(p); err != nil {
				jsonError(w, fmt.Sprintf("invalid cliExcludePattern regex %q: %v", p, err), http.StatusBadRequest)
				return
			}
		}
		s.deps.Config.Governor.Sensing.CLIExcludePatterns = body.CLIExcludePatterns
	}
	if body.LoginPatterns != nil {
		var filtered []string
		for _, p := range body.LoginPatterns {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if _, err := regexp.Compile(p); err != nil {
				jsonError(w, fmt.Sprintf("invalid login pattern regex %q: %v", p, err), http.StatusBadRequest)
				return
			}
			filtered = append(filtered, p)
		}
		s.deps.Config.Governor.Sensing.LoginPatterns = filtered
	}
	const maxTTLSeconds = 86400 // 24 hours
	if body.TTLSeconds != 0 {
		if body.TTLSeconds < 1 || body.TTLSeconds > maxTTLSeconds {
			jsonError(w, fmt.Sprintf("ttlSeconds must be between 1 and %d", maxTTLSeconds), http.StatusBadRequest)
			return
		}
		s.deps.Config.Governor.Sensing.TTLSeconds = body.TTLSeconds
	}
	const maxPullbackSeconds = 86400 // 24 hours
	if body.PullbackSeconds != 0 {
		if body.PullbackSeconds < 1 || body.PullbackSeconds > maxPullbackSeconds {
			jsonError(w, fmt.Sprintf("pullbackSeconds must be between 1 and %d", maxPullbackSeconds), http.StatusBadRequest)
			return
		}
		s.deps.Config.Governor.Sensing.PullbackSeconds = body.PullbackSeconds
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config", "error", err)
	}
	s.auditFromRequest(r, "config_governor_sensing", auditDetail("section", "sensing"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

func (s *Server) handleGovernorThresholds(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body map[string]int
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	if err := validateGovernorThresholds(body); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Then the ladder the update would leave in force, so a body naming one
	// mode is still checked against the stored thresholds of the others.
	if err := validateGovernorThresholds(governorThresholdLadder(body, s.deps.Config.Governor.Modes)); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	for modeName, threshold := range body {
		if mode, ok := s.deps.Config.Governor.Modes[modeName]; ok {
			mode.Threshold = threshold
			s.deps.Config.Governor.Modes[modeName] = mode
		}
	}

	// #4037: the operator just typed these numbers, so they stop being
	// pack-seeded bases and become absolutes that EffectiveThreshold returns
	// verbatim — the #3498 guarantee that a hand-tuned `surge: 300` is never
	// multiplied by the repo count. Cleared for the WHOLE set, deliberately:
	// leaving the untouched modes scaling while this one does not can invert
	// the mode ladder (a scaled busy above an unscaled surge). Editing any
	// threshold means the operator owns all of them.
	s.deps.Config.Governor.ThresholdsSource = ""

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after threshold update", "error", err)
	}

	// Trigger immediate governor re-evaluation so mode change is visible
	// without waiting for the next eval ticker (up to 5 minutes).
	if s.deps.EnumerateFunc != nil {
		go s.deps.EnumerateFunc()
	}

	s.auditFromRequest(r, "config_governor_thresholds", auditDetail("section", "thresholds"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// handleGovernorCadenceScopeGet returns whether governor mode is resolved for
// the aggregate hive queue or per successfully scanned repo.
func (s *Server) handleGovernorCadenceScopeGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, map[string]string{
		"cadence_scope": s.deps.Config.Governor.CadenceScopeMode(),
	})
}

// handleGovernorCadenceScope sets the scope used for governor mode
// computation. In per_repo scope the governor neutralizes repo-count threshold
// scaling for per-repo comparisons, while hive-wide agent cadences continue to
// use the aggregate mode until agents and kicks carry repo identity.
func (s *Server) handleGovernorCadenceScope(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		CadenceScope string `json:"cadenceScope"`
		// Snake-case alias so callers can send the same key the GET returns
		// and the YAML config uses.
		CadenceScopeSnake string `json:"cadence_scope"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	raw := body.CadenceScope
	if raw == "" {
		raw = body.CadenceScopeSnake
	}
	scope := sanitizeString(raw)
	if !config.ValidateCadenceScope(scope) {
		jsonError(w, "cadenceScope must be one of: aggregate, per_repo (or empty for the default)", http.StatusBadRequest)
		return
	}
	s.deps.Config.Governor.CadenceScope = scope

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after cadence scope update", "error", err)
	}

	if s.deps.EnumerateFunc != nil {
		go s.deps.EnumerateFunc()
	}

	s.auditFromRequest(r, "config_governor_cadence_scope", auditDetail("section", "cadenceScope"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// handleGovernorCadenceTemplates applies a preset global cadence template to
// all configured and active agents across governor modes (#12300).
func (s *Server) handleGovernorCadenceTemplates(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Template string `json:"template"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	var cadences map[string]config.Cadence
	switch body.Template {
	case "testing", "new-level-testing":
		cadences = map[string]config.Cadence{
			"surge": "pause",
			"busy":  "2h",
			"quiet": "4h",
			"idle":  "8h",
		}
	case "weekly", "weekly-sprint":
		cadences = map[string]config.Cadence{
			"surge": "1h",
			"busy":  "2h",
			"quiet": "4h",
			"idle":  "8h",
		}
	case "biweekly", "biweekly-sprint":
		cadences = map[string]config.Cadence{
			"surge": "2h",
			"busy":  "4h",
			"quiet": "8h",
			"idle":  "16h",
		}
	case "daily", "daily-cadence":
		cadences = map[string]config.Cadence{
			"surge": "30m",
			"busy":  "1h",
			"quiet": "2h",
			"idle":  "4h",
		}
	default:
		jsonError(w, "invalid template: must be one of testing (new-level-testing), weekly (weekly-sprint), biweekly (biweekly-sprint), daily (daily-cadence)", http.StatusBadRequest)
		return
	}

	agentSet := make(map[string]bool)
	updatedAgents := make(map[string]bool)
	if s.deps != nil && s.deps.Config != nil {
		for agentName := range s.deps.Config.Agents {
			agentSet[agentName] = true
		}
	}

	if s.deps != nil && s.deps.Config != nil && s.deps.Config.Governor.Modes != nil {
		for modeName, cadVal := range cadences {
			mode, ok := s.deps.Config.Governor.Modes[modeName]
			if !ok {
				continue
			}
			if mode.Cadences == nil {
				mode.Cadences = make(map[string]config.Cadence)
			}
			for agentName := range agentSet {
				// Keep explicit per-mode continuous opt-ins.
				if mode.Cadences[agentName].IsContinuous() {
					continue
				}
				mode.Cadences[agentName] = cadVal
				mode.ReleaseCompiledCadence(agentName)
				updatedAgents[agentName] = true
				s.deps.Config.Governor.ClaimCadenceOwnership(modeName, agentName)
			}
			s.deps.Config.Governor.Modes[modeName] = mode
		}
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after cadence template update", "template", body.Template, "error", err)
	}

	if s.deps != nil && s.deps.EnumerateFunc != nil {
		go s.deps.EnumerateFunc()
	}

	s.auditFromRequest(r, "config_governor_cadence_template", auditDetail("template", body.Template), "")
	floor := s.refreshAndPersistSeq()
	jsonResponse(w, map[string]any{"ok": true, "status": "updated", "template": body.Template, "agentsUpdated": len(updatedAgents), "minStatusSeq": floor})
}

// handleGovernorThresholdScalingGet returns the configured threshold-scaling
// curve (with its default applied) so the Thresholds tab can prefill its
// select without loading the whole governor config payload. OWNER-ONLY,
// matching the write side and the rest of the governor-config surface.
func (s *Server) handleGovernorThresholdScalingGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, map[string]string{
		"threshold_scaling": s.deps.Config.Governor.ThresholdScalingMode(),
	})
}

// handleGovernorThresholdScaling sets how the DEFAULT mode thresholds scale
// with the hive's repo count (#3498).
//
// It is a separate route from handleGovernorThresholds because that one's body
// is a flat map[string]int of mode name to threshold; a string curve does not
// fit it, and widening it to map[string]any would put a parse branch on the
// path every threshold drag already takes.
func (s *Server) handleGovernorThresholdScaling(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		ThresholdScaling string `json:"thresholdScaling"`
		// Snake-case alias so callers can send the same key the GET returns
		// and the YAML config uses.
		ThresholdScalingSnake string `json:"threshold_scaling"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	raw := body.ThresholdScaling
	if raw == "" {
		raw = body.ThresholdScalingSnake
	}
	scaling := sanitizeString(raw)
	// Same gate as config.validate, so the write path cannot persist a value
	// that fails the next config load.
	if !config.ValidateThresholdScaling(scaling) {
		jsonError(w, "thresholdScaling must be one of: linear, sqrt, none (or empty for the default)", http.StatusBadRequest)
		return
	}
	s.deps.Config.Governor.ThresholdScaling = scaling

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after threshold scaling update", "error", err)
	}

	// Changing the curve moves every scaled threshold, so re-evaluate now
	// rather than leaving the hive on the old ladder until the next eval tick —
	// matching what a threshold drag already does.
	if s.deps.EnumerateFunc != nil {
		go s.deps.EnumerateFunc()
	}

	s.auditFromRequest(r, "config_governor_threshold_scaling", auditDetail("section", "thresholdScaling"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// handleGovernorCoverageTarget sets governor.coverage_target, the test-coverage
// goal (percent) shown on the quality/ci-maintainer cards and used by the
// coverage preamble and the ACMM advisor. 0 resets to the default.
func (s *Server) handleGovernorCoverageTarget(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		CoverageTarget int `json:"coverageTarget"`
		// Snake-case alias so callers can send the key the YAML config uses.
		CoverageTargetSnake int `json:"coverage_target"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	target := body.CoverageTarget
	if target == 0 {
		target = body.CoverageTargetSnake
	}
	// Same gate as config.validate, so the write path cannot persist a value
	// that fails the next config load.
	if !config.ValidateCoverageTarget(target) {
		jsonError(w, "coverageTarget must be between 1 and 100", http.StatusBadRequest)
		return
	}
	s.deps.Config.Governor.CoverageTarget = target

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after coverage target update", "error", err)
	}

	s.auditFromRequest(r, "config_governor_coverage_target", auditDetail("section", "coverageTarget"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// writeConfigSaveError reports a failed saveConfig to the caller instead of
// answering 200 for a change that only lives in memory and is lost on the
// next restart (#20073). A save refused because the file changed on disk
// (#19561) is a 409 the operator can fix by refreshing; anything else is 500.
func writeConfigSaveError(w http.ResponseWriter, err error, unchanged string) {
	if errors.Is(err, config.ErrConfigChangedOnDisk) {
		jsonError(w, "Configuration changed on disk. Refresh and try again.", http.StatusConflict)
		return
	}
	msg := "failed to save config"
	if unchanged != "" {
		msg += "; " + unchanged
	}
	jsonError(w, msg, http.StatusInternalServerError)
}

func (s *Server) handleGovernorLabels(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// Both label polarities save through this one endpoint (the Labels tab
	// edits both). POINTER-typed so an absent key means "unchanged" — a save
	// that only touched the require list must not wipe the exempt list to
	// empty, and vice versa.
	var body struct {
		Labels             *[]string `json:"labels"`
		RequireLabels      *[]string `json:"require_labels"`
		HardSuppressLabels *struct {
			NeedsHuman     *[]string `json:"needs_human"`
			NeedsDirection *[]string `json:"needs_direction"`
			NeedsDecision  *[]string `json:"needs_decision"`
			NeedsSpec      *[]string `json:"needs_spec"`
		} `json:"hard_suppress_labels"`
		WritingGuide *string `json:"writing_guide"`
		// Automerge is governor.labels.automerge, the label the merger queue
		// action applies. Empty restores the default. The GitHub client reads it
		// at boot, so a change applies after a restart.
		Automerge *string `json:"automerge"`
		// LabelPriority is governor.labels.priority, the label-to-priority
		// mapping (hivecommons/hive#22215). Pointer-typed so an absent key
		// means "unchanged"; an explicit empty list turns the tier-0 ranking
		// off. Applied process-wide at once, no restart.
		LabelPriority *[]config.LabelPriorityConfig `json:"label_priority"`
		// StageEnabled/StageDwell are governor.labels.stage.enabled and
		// governor.labels.stage.dwell ("slug=duration, ..."), read live by the
		// automerge sweep so no restart is needed.
		StageEnabled *bool   `json:"stage_enabled"`
		StageDwell   *string `json:"stage_dwell"`
		// Empty or zero turns off the hold on PR stage-label changes.
		StageLabelsDebounce *string `json:"stage_labels_debounce"`
		// Stage-072 contributor nudge (hivecommons/hive#12436):
		// governor.labels.stage.contributor_nudge.enabled / .renudge_interval
		// and governor.labels.stage.presence_window (Go durations; empty
		// restores the default).
		StageNudgeEnabled   *bool   `json:"stage_nudge_enabled"`
		StageNudgeRenudge   *string `json:"stage_nudge_renudge_interval"`
		StagePresenceWindow *string `json:"stage_presence_window"`
		// NudgeRepeatAfter is auto_merge.nudge_repeat_after
		// (hivecommons/hive#17067); a Go duration, empty restores 72h.
		NudgeRepeatAfter *string `json:"nudge_repeat_after"`
		// FiledForHelpReleaseAfter is project.filed_for_help_release_after
		// (hivecommons/hive#23288): empty, a positive Go duration, or "off".
		FiledForHelpReleaseAfter *string `json:"filed_for_help_release_after"`
		// StageNudgeCICooldown is
		// governor.labels.stage.contributor_nudge.ci_failure_cooldown
		// (hivecommons/hive#17328); a Go duration, empty restores 6h.
		StageNudgeCICooldown *string `json:"stage_nudge_ci_failure_cooldown"`
		// StageAbandonAfter is governor.labels.stage.abandon_after: a Go
		// duration; "" or "0" turns the idle clock off.
		StageAbandonAfter *string `json:"stage_abandon_after"`
		// StageAbandonAfterTrusted is governor.labels.stage.
		// abandon_after_trusted: a Go duration, at least abandon_after; ""
		// or "0" never flags a trusted contributor's PR.
		StageAbandonAfterTrusted *string `json:"stage_abandon_after_trusted"`
		// StageAbandonCloseRepos is governor.labels.stage.abandon_close_repos:
		// the repositories (in project.repos) that close abandoned
		// contributor PRs at ACMM L6. The whole list; empty clears it.
		StageAbandonCloseRepos *[]string `json:"stage_abandon_close_repos"`
		// Stage-074 adoption: governor.labels.stage.adoption.enabled and
		// governor.labels.stage.contributor_grace_online / _offline.
		StageAdoptionEnabled *bool `json:"stage_adoption_enabled"`
		// governor.labels.stage.adoption.maintainer_policy (adopt | ask | never).
		StageAdoptionMaintainerPolicy *string `json:"stage_adoption_maintainer_policy"`
		StageGraceOnline              *string `json:"stage_grace_online"`
		StageGraceOffline             *string `json:"stage_grace_offline"`
		// The person-PR takeover timer (hivecommons/hive#19395):
		// governor.labels.stage.adoption.person_after ("" or "0" = off) and
		// person_grace ("" or "0" = the 24h default), Go durations, and
		// person_repos / person_human_repos, the repositories (in
		// project.repos) opted in for owners' agent-written PRs and for
		// author/human PRs. Each list is sent whole; empty clears it.
		StageAdoptionPersonAfter      *string   `json:"stage_adoption_person_after"`
		StageAdoptionPersonGrace      *string   `json:"stage_adoption_person_grace"`
		StageAdoptionPersonRepos      *[]string `json:"stage_adoption_person_repos"`
		StageAdoptionPersonHumanRepos *[]string `json:"stage_adoption_person_human_repos"`
		// governor.labels.stage.stalled.require_quiet (hivecommons/hive#12534).
		StageStalledRequireQuiet *bool `json:"stage_stalled_require_quiet"`
		// governor.labels.stage.engine.mode (ADR-0025): off | shadow | enforce.
		StageEngineMode *string `json:"stage_engine_mode"`
		// ReporterTrust (#9665) is pointer-typed per field for the same
		// "absent means unchanged" reason as the two lists above.
		ReporterTrust *struct {
			Enabled                  *bool     `json:"enabled"`
			TrustedAssociations      *[]string `json:"trusted_associations"`
			TrustedLogins            *[]string `json:"trusted_logins"`
			UntrustedRequireLabels   *[]string `json:"untrusted_require_labels"`
			ClankerRequested         *bool     `json:"clanker_requested"`
			ClankerRequestedLabel    *string   `json:"clanker_requested_label"`
			ClankerRequestedAddendum *string   `json:"clanker_requested_addendum"`
			// hivecommons/hive#23935 clanker-requested PR policy. Pointer-typed
			// per field so an absent key means "unchanged"; an explicit empty
			// action clears it back to the park default.
			ClankerRequestedAction        *string           `json:"clanker_requested_action"`
			ClankerRequestedApprovedTiers *[]string         `json:"clanker_requested_approved_tiers"`
			ClankerRequestedApprovedUsers *[]clankerAccount `json:"clanker_requested_approved_users"`
			ClankerRequestedCloseMessage  *string           `json:"clanker_requested_close_message"`
			ClankerRequestedParkMessage   *string           `json:"clanker_requested_park_message"`
		} `json:"reporter_trust"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	var nextReporterTrust *config.ReporterTrustConfig
	if body.ReporterTrust != nil {
		rt := s.deps.Config.Project.IssueFilter.ReporterTrust
		if body.ReporterTrust.Enabled != nil {
			v := *body.ReporterTrust.Enabled
			rt.Enabled = &v
		}
		if body.ReporterTrust.TrustedAssociations != nil {
			rt.TrustedAssociations = normalizeAssociations(*body.ReporterTrust.TrustedAssociations)
		}
		if body.ReporterTrust.TrustedLogins != nil {
			rt.TrustedLogins = trimNonEmpty(*body.ReporterTrust.TrustedLogins)
		}
		if body.ReporterTrust.UntrustedRequireLabels != nil {
			if err := validateGovernorLabels(*body.ReporterTrust.UntrustedRequireLabels); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
			rt.UntrustedRequireLabels = trimNonEmpty(*body.ReporterTrust.UntrustedRequireLabels)
		}
		if body.ReporterTrust.ClankerRequested != nil {
			v := *body.ReporterTrust.ClankerRequested
			rt.ClankerRequested = &v
		}
		if body.ReporterTrust.ClankerRequestedLabel != nil {
			v := strings.TrimSpace(*body.ReporterTrust.ClankerRequestedLabel)
			rt.ClankerRequestedLabel = &v
		}
		if body.ReporterTrust.ClankerRequestedAddendum != nil {
			rt.ClankerRequestedAddendum = strings.TrimSpace(*body.ReporterTrust.ClankerRequestedAddendum)
		}
		if body.ReporterTrust.ClankerRequestedAction != nil {
			if v := strings.TrimSpace(*body.ReporterTrust.ClankerRequestedAction); v == "" {
				rt.ClankerRequestedAction = nil
			} else {
				rt.ClankerRequestedAction = &v
			}
		}
		if body.ReporterTrust.ClankerRequestedApprovedTiers != nil {
			v := append([]string{}, (*body.ReporterTrust.ClankerRequestedApprovedTiers)...)
			rt.ClankerRequestedApprovedTiers = &v
		}
		if body.ReporterTrust.ClankerRequestedApprovedUsers != nil {
			users := make([]config.ClankerApprovedUser, 0, len(*body.ReporterTrust.ClankerRequestedApprovedUsers))
			for _, a := range *body.ReporterTrust.ClankerRequestedApprovedUsers {
				users = append(users, config.ClankerApprovedUser{ID: a.ID, Login: strings.TrimSpace(a.Login)})
			}
			rt.ClankerRequestedApprovedUsers = users
		}
		if body.ReporterTrust.ClankerRequestedCloseMessage != nil {
			rt.ClankerRequestedCloseMessage = *body.ReporterTrust.ClankerRequestedCloseMessage
		}
		if body.ReporterTrust.ClankerRequestedParkMessage != nil {
			rt.ClankerRequestedParkMessage = *body.ReporterTrust.ClankerRequestedParkMessage
		}
		if err := config.ValidateReporterTrust(rt); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		nextReporterTrust = &rt
	}
	if body.Labels != nil {
		if err := validateGovernorLabels(*body.Labels); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.RequireLabels != nil {
		if err := validateGovernorLabels(*body.RequireLabels); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.HardSuppressLabels != nil {
		for _, labels := range []*[]string{body.HardSuppressLabels.NeedsHuman, body.HardSuppressLabels.NeedsDirection, body.HardSuppressLabels.NeedsDecision, body.HardSuppressLabels.NeedsSpec} {
			if labels != nil {
				if err := validateGovernorLabels(*labels); err != nil {
					jsonError(w, err.Error(), http.StatusBadRequest)
					return
				}
			}
		}
	}
	var automerge string
	if body.Automerge != nil {
		automerge = strings.TrimSpace(*body.Automerge)
		if err := validateGovernorLabels([]string{automerge}); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if strings.ContainsAny(automerge, ",\n") {
			jsonError(w, "automerge must be a single label", http.StatusBadRequest)
			return
		}
	}
	var stageDwell map[string]string
	if body.StageDwell != nil {
		var err error
		if stageDwell, err = parseStageDwell(*body.StageDwell); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	var stageLabelsDebounce string
	if body.StageLabelsDebounce != nil {
		var err error
		stageLabelsDebounce, err = config.NormalizeStageLabelDebounce(*body.StageLabelsDebounce)
		if err != nil {
			jsonError(w, "stage_labels_debounce "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.FiledForHelpReleaseAfter != nil && !config.ValidateFiledForHelpReleaseAfter(*body.FiledForHelpReleaseAfter) {
		jsonError(w, "filed_for_help_release_after must be empty, off, or a positive Go duration such as 24h", http.StatusBadRequest)
		return
	}
	for name, v := range map[string]*string{
		"stage_nudge_renudge_interval":    body.StageNudgeRenudge,
		"nudge_repeat_after":              body.NudgeRepeatAfter,
		"stage_nudge_ci_failure_cooldown": body.StageNudgeCICooldown,
		"stage_presence_window":           body.StagePresenceWindow,
		"stage_grace_online":              body.StageGraceOnline,
		"stage_grace_offline":             body.StageGraceOffline,
	} {
		if v == nil || strings.TrimSpace(*v) == "" {
			continue
		}
		if d, err := time.ParseDuration(strings.TrimSpace(*v)); err != nil || d <= 0 {
			jsonError(w, name+" must be a positive Go duration such as 15m or 24h", http.StatusBadRequest)
			return
		}
	}
	stageAbandonAfter, msg := normalizeStageAbandonAfter(body.StageAbandonAfter)
	if msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	stageAbandonAfterTrusted, msg := normalizeStagePersonDuration("stage_abandon_after_trusted", body.StageAbandonAfterTrusted, "at least stage_abandon_after, or 0 to never flag a trusted contributor's PR", false)
	if msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	if msg := stageAbandonTrustedBelowAfter(s.deps.Config.Governor.Labels.Stage, body.StageAbandonAfter, stageAbandonAfter, body.StageAbandonAfterTrusted, stageAbandonAfterTrusted); msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	var stageAbandonCloseRepos []string
	if body.StageAbandonCloseRepos != nil {
		repos, msg := s.autoMergeWatchedRepoList("stage_abandon_close_repos", *body.StageAbandonCloseRepos)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		stageAbandonCloseRepos = repos
	}
	stagePersonAfter, msg := normalizeStagePersonDuration("stage_adoption_person_after", body.StageAdoptionPersonAfter, "or 0 to turn the takeover timer off", true)
	if msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	stagePersonGrace, msg := normalizeStagePersonDuration("stage_adoption_person_grace", body.StageAdoptionPersonGrace, "or 0 for the 24h default", false)
	if msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	var stagePersonRepos, stagePersonHumanRepos []string
	if body.StageAdoptionPersonRepos != nil {
		repos, msg := s.autoMergeWatchedRepoList("stage_adoption_person_repos", *body.StageAdoptionPersonRepos)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		stagePersonRepos = repos
	}
	if body.StageAdoptionPersonHumanRepos != nil {
		repos, msg := s.autoMergeWatchedRepoList("stage_adoption_person_human_repos", *body.StageAdoptionPersonHumanRepos)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		stagePersonHumanRepos = repos
	}
	if body.WritingGuide != nil {
		if err := config.ValidateWritingGuide(*body.WritingGuide); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.StageEngineMode != nil {
		probe := config.StageEngineConfig{Mode: strings.TrimSpace(*body.StageEngineMode)}
		if err := probe.Validate(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.StageAdoptionMaintainerPolicy != nil {
		if v := strings.ToLower(strings.TrimSpace(*body.StageAdoptionMaintainerPolicy)); v != "" && !slices.Contains(config.AdoptionMaintainerPolicies, v) {
			jsonError(w, "stage_adoption_maintainer_policy must be one of "+strings.Join(config.AdoptionMaintainerPolicies, ", "), http.StatusBadRequest)
			return
		}
	}
	// governor.labels.priority (hivecommons/hive#22215): validate the whole
	// staged mapping before anything is applied, same rule the boot-time
	// config validation enforces.
	var nextLabelPriority []config.LabelPriorityConfig
	if body.LabelPriority != nil {
		nextLabelPriority = *body.LabelPriority
		if err := (config.LabelsConfig{Priority: nextLabelPriority}).ValidatePriority(); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	// Kept so a failed save can put memory back: without this the change
	// stays live but is lost on restart while the caller is told it was saved
	// (#20073). Every write below replaces a field, so value copies suffice.
	prevLabels := s.deps.Config.Governor.Labels
	prevIssueFilter := s.deps.Config.Project.IssueFilter
	prevWritingGuide := s.deps.Config.Project.WritingGuide
	prevNudgeRepeatAfter := s.deps.Config.AutoMerge.NudgeRepeatAfter
	prevFiledForHelpReleaseAfter := s.deps.Config.Project.FiledForHelpReleaseAfter

	if body.Labels != nil {
		filtered := make([]string, 0, len(*body.Labels))
		for _, l := range *body.Labels {
			isPermanent := false
			for _, h := range github.HoldLabels {
				if l == h {
					isPermanent = true
					break
				}
			}
			for _, p := range github.PermanentExemptLabels {
				if l == p {
					isPermanent = true
					break
				}
			}
			if !isPermanent {
				filtered = append(filtered, l)
			}
		}
		s.deps.Config.Governor.Labels.Exempt = filtered
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetExemptLabels(filtered)
		}
	}
	if body.RequireLabels != nil {
		// The require gate (project.issue_filter): empty list = filter off.
		// Takes effect on the next enumeration via the scan client.
		s.deps.Config.Project.IssueFilter.RequireLabels = *body.RequireLabels
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetIssueFilter(s.deps.Config.Project.IssueFilter)
		}
	}
	if body.HardSuppressLabels != nil {
		hs := s.deps.Config.Project.IssueFilter.HardSuppressLabels
		if body.HardSuppressLabels.NeedsHuman != nil {
			hs.NeedsHuman = trimNonEmpty(*body.HardSuppressLabels.NeedsHuman)
		}
		if body.HardSuppressLabels.NeedsDirection != nil {
			hs.NeedsDirection = trimNonEmpty(*body.HardSuppressLabels.NeedsDirection)
		}
		if body.HardSuppressLabels.NeedsDecision != nil {
			hs.NeedsDecision = trimNonEmpty(*body.HardSuppressLabels.NeedsDecision)
		}
		if body.HardSuppressLabels.NeedsSpec != nil {
			hs.NeedsSpec = trimNonEmpty(*body.HardSuppressLabels.NeedsSpec)
		}
		s.deps.Config.Project.IssueFilter.HardSuppressLabels = hs
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetIssueFilter(s.deps.Config.Project.IssueFilter)
		}
	}
	if nextReporterTrust != nil {
		s.deps.Config.Project.IssueFilter.ReporterTrust = *nextReporterTrust
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetIssueFilter(s.deps.Config.Project.IssueFilter)
		}
	}
	if body.WritingGuide != nil {
		s.deps.Config.Project.WritingGuide = *body.WritingGuide
	}
	if body.Automerge != nil {
		s.deps.Config.Governor.Labels.AutoMerge = automerge
	}
	if body.LabelPriority != nil {
		s.deps.Config.Governor.Labels.Priority = nextLabelPriority
		// Process-wide ranking state: the new mapping applies to the next
		// kick without a restart (hivecommons/hive#22215).
		github.SetLabelPriorityMapping(s.deps.Config.Governor.Labels.NormalizedLabelPriorities())
	}
	if body.StageEnabled != nil {
		v := *body.StageEnabled
		s.deps.Config.Governor.Labels.Stage.Enabled = &v
	}
	if body.StageDwell != nil {
		s.deps.Config.Governor.Labels.Stage.Dwell = stageDwell
	}
	if body.StageLabelsDebounce != nil {
		s.deps.Config.Governor.Labels.Stage.Debounce = stageLabelsDebounce
	}
	if body.StageNudgeEnabled != nil {
		v := *body.StageNudgeEnabled
		s.deps.Config.Governor.Labels.Stage.ContributorNudge.Enabled = &v
	}
	if body.StageNudgeRenudge != nil {
		s.deps.Config.Governor.Labels.Stage.ContributorNudge.RenudgeInterval = strings.TrimSpace(*body.StageNudgeRenudge)
	}
	if body.NudgeRepeatAfter != nil {
		s.deps.Config.AutoMerge.NudgeRepeatAfter = strings.TrimSpace(*body.NudgeRepeatAfter)
	}
	if body.FiledForHelpReleaseAfter != nil {
		s.deps.Config.Project.FiledForHelpReleaseAfter = strings.TrimSpace(*body.FiledForHelpReleaseAfter)
		// The claim gate reads the value cached on the GitHub client, so
		// install it now rather than at the next restart.
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetFiledForHelpRelease(s.deps.Config.Project.EffectiveFiledForHelpRelease())
		}
	}
	if body.StageNudgeCICooldown != nil {
		s.deps.Config.Governor.Labels.Stage.ContributorNudge.CIFailureCooldown = strings.TrimSpace(*body.StageNudgeCICooldown)
	}
	if body.StagePresenceWindow != nil {
		s.deps.Config.Governor.Labels.Stage.PresenceWindow = strings.TrimSpace(*body.StagePresenceWindow)
	}
	if body.StageAbandonAfter != nil {
		s.deps.Config.Governor.Labels.Stage.AbandonAfter = stageAbandonAfter
	}
	if body.StageAbandonAfterTrusted != nil {
		s.deps.Config.Governor.Labels.Stage.AbandonAfterTrusted = stageAbandonAfterTrusted
	}
	if body.StageAbandonCloseRepos != nil {
		s.deps.Config.Governor.Labels.Stage.AbandonCloseRepos = stageAbandonCloseRepos
	}
	if body.StageAdoptionEnabled != nil {
		v := *body.StageAdoptionEnabled
		s.deps.Config.Governor.Labels.Stage.Adoption.Enabled = &v
	}
	if body.StageAdoptionMaintainerPolicy != nil {
		s.deps.Config.Governor.Labels.Stage.Adoption.MaintainerPolicy = strings.ToLower(strings.TrimSpace(*body.StageAdoptionMaintainerPolicy))
	}
	if body.StageAdoptionPersonAfter != nil {
		s.deps.Config.Governor.Labels.Stage.Adoption.PersonAfter = stagePersonAfter
	}
	if body.StageAdoptionPersonGrace != nil {
		s.deps.Config.Governor.Labels.Stage.Adoption.PersonGrace = stagePersonGrace
	}
	if body.StageAdoptionPersonRepos != nil {
		s.deps.Config.Governor.Labels.Stage.Adoption.PersonRepos = stagePersonRepos
	}
	if body.StageAdoptionPersonHumanRepos != nil {
		s.deps.Config.Governor.Labels.Stage.Adoption.PersonHumanRepos = stagePersonHumanRepos
	}
	if body.StageGraceOnline != nil {
		s.deps.Config.Governor.Labels.Stage.ContributorGraceOnline = strings.TrimSpace(*body.StageGraceOnline)
	}
	if body.StageGraceOffline != nil {
		s.deps.Config.Governor.Labels.Stage.ContributorGraceOffline = strings.TrimSpace(*body.StageGraceOffline)
	}
	if body.StageStalledRequireQuiet != nil {
		v := *body.StageStalledRequireQuiet
		s.deps.Config.Governor.Labels.Stage.Stalled.RequireQuiet = &v
	}
	if body.StageEngineMode != nil {
		// The sweeps re-read this before every pass (cmd/hive
		// syncStageEngineMode), so the flip takes effect without a restart.
		s.deps.Config.Governor.Labels.Stage.Engine.Mode = strings.TrimSpace(*body.StageEngineMode)
	}
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after label update", "error", err)
		s.deps.Config.Governor.Labels = prevLabels
		s.deps.Config.Project.IssueFilter = prevIssueFilter
		s.deps.Config.Project.WritingGuide = prevWritingGuide
		s.deps.Config.AutoMerge.NudgeRepeatAfter = prevNudgeRepeatAfter
		s.deps.Config.Project.FiledForHelpReleaseAfter = prevFiledForHelpReleaseAfter
		if body.LabelPriority != nil {
			github.SetLabelPriorityMapping(prevLabels.NormalizedLabelPriorities())
		}
		if s.deps.GHClient != nil {
			if body.Labels != nil {
				s.deps.GHClient.SetExemptLabels(prevLabels.Exempt)
			}
			if body.RequireLabels != nil || body.HardSuppressLabels != nil || nextReporterTrust != nil {
				s.deps.GHClient.SetIssueFilter(prevIssueFilter)
			}
			if body.FiledForHelpReleaseAfter != nil {
				s.deps.GHClient.SetFiledForHelpRelease(s.deps.Config.Project.EffectiveFiledForHelpRelease())
			}
		}
		writeConfigSaveError(w, err, "label settings unchanged")
		return
	}
	labelsDetail := auditDetail("section", "labels")
	if nextReporterTrust != nil {
		s.reconcileClankerModeEntries()
		labelsDetail = auditDetail("section", "labels", "clanker",
			clankerBeforeAfterAudit(clankerRTSnapshot(prevIssueFilter.ReporterTrust), clankerRTSnapshot(*nextReporterTrust)))
	}
	s.auditFromRequest(r, "config_governor_labels", labelsDetail, "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

func (s *Server) handleGovernorBudget(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// Pointer fields distinguish "field absent from the JSON" (nil) from
	// "field explicitly set to 0". The dashboard sends only the inputs the
	// user actually touched, so editing Total Tokens alone POSTs
	// {"totalTokens":N} with no periodDays/criticalPct. With plain ints
	// those absent fields decoded to 0 and were rejected by validation as
	// out-of-range. Nil now means "leave the stored value alone", while an
	// explicit 0 is still honored (totalTokens: 0 disables budget tracking).
	var body struct {
		TotalTokens *int64   `json:"totalTokens"`
		USD         *float64 `json:"usd"`
		CoinBudget  *float64 `json:"coinBudget"`
		PeriodDays  *int     `json:"periodDays"`
		CriticalPct *int     `json:"criticalPct"`
		// Advice-only budget pace settings (#25550). `on` is refused: it
		// does nothing more than `recommend` today.
		PaceOffload      *string   `json:"paceOffload"`
		PaceUpperRatio   *float64  `json:"paceUpperRatio"`
		PaceLowerRatio   *float64  `json:"paceLowerRatio"`
		PaceNeverOffload *[]string `json:"paceNeverOffload"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// Validate against the effective post-update values: supplied fields use
	// the incoming value, omitted fields keep what is already stored. This
	// keeps a partial update from being judged against a phantom zero.
	current := s.deps.Config.Governor.Budget
	totalTokens, usd, periodDays, criticalPct := current.TotalTokens, current.USD, current.PeriodDays, current.CriticalPct
	coinCfg, _ := current.CoinConfig("bob")
	coinBudget := coinCfg.Budget
	if body.TotalTokens != nil {
		totalTokens = *body.TotalTokens
	}
	if body.USD != nil {
		usd = *body.USD
	}
	if body.CoinBudget != nil {
		coinBudget = *body.CoinBudget
	}
	if body.PeriodDays != nil {
		periodDays = *body.PeriodDays
	}
	if body.CriticalPct != nil {
		criticalPct = *body.CriticalPct
	}

	// The sanity floor judges only what THIS request supplied, so a spoke
	// already storing a below-floor limit can still edit its other budget
	// fields (#5508). Checked before the range validation so the operator is
	// told about the unit mistake first.
	if err := validateSuppliedBudgetFloor(body.TotalTokens); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if body.CoinBudget != nil && *body.CoinBudget > 0 {
		if _, ok := current.CoinConfig("bob"); !ok {
			jsonError(w, "coinBudget requires a configured Bob coin conversion", http.StatusBadRequest)
			return
		}
	}
	if err := validateGovernorBudget(totalTokens, usd, coinBudget, periodDays, criticalPct); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.PaceOffload != nil && *body.PaceOffload != config.PaceOffloadOff && *body.PaceOffload != config.PaceOffloadRecommend {
		jsonError(w, "paceOffload must be off or recommend", http.StatusBadRequest)
		return
	}
	pacePolicy := current.PaceOffloadPolicy
	if body.PaceUpperRatio != nil {
		pacePolicy.UpperRatio = *body.PaceUpperRatio
	}
	if body.PaceLowerRatio != nil {
		pacePolicy.LowerRatio = *body.PaceLowerRatio
	}
	if body.PaceNeverOffload != nil {
		pacePolicy.NeverOffload = append([]string(nil), *body.PaceNeverOffload...)
	}
	if err := pacePolicy.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.PaceOffload != nil {
		s.deps.Config.Governor.Budget.PaceOffload = *body.PaceOffload
	}
	s.deps.Config.Governor.Budget.PaceOffloadPolicy = pacePolicy

	if body.TotalTokens != nil {
		s.deps.Config.Governor.Budget.TotalTokens = totalTokens
		s.deps.Governor.SetBudgetLimit(totalTokens)
	}
	if body.USD != nil {
		s.deps.Config.Governor.Budget.USD = usd
		s.deps.Governor.SetUSDBudget(usd)
	}
	if body.CoinBudget != nil {
		if s.deps.Config.Governor.Budget.Coins == nil {
			s.deps.Config.Governor.Budget.Coins = map[string]config.CoinBudgetConfig{}
		}
		bob := s.deps.Config.Governor.Budget.Coins["bob"]
		if existing, ok := current.CoinConfig("bob"); ok {
			bob = existing
		}
		bob.Budget = coinBudget
		s.deps.Config.Governor.Budget.Coins["bob"] = bob
		s.deps.Governor.SetCoinBudget(coinBudget, bob.LabelOrDefault())
	}
	if body.PeriodDays != nil {
		s.deps.Config.Governor.Budget.PeriodDays = periodDays
	}
	if body.CriticalPct != nil {
		s.deps.Config.Governor.Budget.CriticalPct = criticalPct
	}

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after budget update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_budget", auditDetail("section", "budget"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// handleGovernorBudgetReset opens a fresh budget window on demand. The
// operator's recovery path when the window's spend has (or a mis-sized limit
// has) closed the kick gate: fix the limit via PUT /budget, then reset the
// window here so kicks resume immediately — budgeting stays ON, unlike the
// "ignore budget" bypass. Spend re-anchors at zero and the once-per-window
// alerts rearm.
func (s *Server) handleGovernorBudgetReset(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	s.deps.Governor.ResetBudgetWindow()
	s.auditFromRequest(r, "governor_budget_window_reset", auditDetail("section", "budget"), "")
	floor := s.refreshAndPersistSeq()
	// minStatusSeq: see handleResetRestarts — lets the dashboard discard
	// pre-reset status snapshots so the budget bar can't revert (#4348).
	jsonResponse(w, map[string]any{"ok": true, "status": "reset", "minStatusSeq": floor})
}

var hiveNotificationEvents = []string{"sweep_completed", "escalation_red", "stage_completed", "issue_claimed", "issue_released"}

func (s *Server) handleGovernorNotificationsGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	jsonResponse(w, s.governorNotificationsPayload())
}

func (s *Server) governorNotificationsPayload() map[string]any {
	cfg := s.deps.Config
	out := map[string]any{
		"ntfyServer":     "",
		"ntfyTopic":      "",
		"discordWebhook": "",
		"slackWebhook":   "",
		"hasNtfy":        false,
		"hasDiscord":     false,
		"hasSlack":       false,
		"events":         selectedHiveNotificationEvents(cfg),
	}
	if cfg.Notifications.Ntfy != nil {
		out["ntfyServer"] = cfg.Notifications.Ntfy.Server
		out["ntfyTopic"] = cfg.Notifications.Ntfy.Topic
		out["hasNtfy"] = cfg.Notifications.Ntfy.Server != ""
	}
	if cfg.Notifications.Discord != nil {
		out["discordWebhook"] = maskSecret(cfg.Notifications.Discord.Webhook)
		out["hasDiscord"] = cfg.Notifications.Discord.Webhook != ""
	}
	if cfg.Notifications.Slack != nil {
		out["slackWebhook"] = maskSecret(cfg.Notifications.Slack.Webhook)
		out["hasSlack"] = cfg.Notifications.Slack.Webhook != ""
	}
	notificationsExtraPayload(cfg, out)
	return out
}

func (s *Server) handleGovernorNotifications(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// The four destinations are pointers: a key that is sent empty clears
	// the destination, a key that is not sent leaves it alone. As plain
	// strings an emptied box was read as "not sent", so a topic or webhook
	// could be set from Settings and never removed: the save answered 200
	// and the old value stayed (hivecommons/hive#27678).
	var body struct {
		NtfyServer     *string  `json:"ntfyServer"`
		NtfyTopic      *string  `json:"ntfyTopic"`
		DiscordWebhook *string  `json:"discordWebhook"`
		SlackWebhook   *string  `json:"slackWebhook"`
		Events         []string `json:"events"`
		notificationsExtraBody
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	// sent is the value of a destination key the request carries and that is
	// not the masked form the page shows for a stored secret.
	sent := func(v *string) (string, bool) {
		if v == nil || strings.HasPrefix(*v, "•") {
			return "", false
		}
		return strings.TrimSpace(*v), true
	}
	ntfyServer, setNtfyServer := sent(body.NtfyServer)
	ntfyTopic, setNtfyTopic := sent(body.NtfyTopic)
	discordWebhook, setDiscordWebhook := sent(body.DiscordWebhook)
	slackWebhook, setSlackWebhook := sent(body.SlackWebhook)
	if err := validateNotificationURL(ntfyServer, "ntfyServer"); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := validateNotificationURL(discordWebhook, "discordWebhook"); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := validateNotificationURL(slackWebhook, "slackWebhook"); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := applyNotificationsExtra(s.deps.Config, body.notificationsExtraBody); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if setNtfyServer || setNtfyTopic {
		if s.deps.Config.Notifications.Ntfy == nil {
			s.deps.Config.Notifications.Ntfy = &config.NtfyConfig{}
		}
		if setNtfyServer {
			s.deps.Config.Notifications.Ntfy.Server = ntfyServer
		}
		if setNtfyTopic {
			s.deps.Config.Notifications.Ntfy.Topic = ntfyTopic
		}
	}
	if setDiscordWebhook && (discordWebhook != "" || s.deps.Config.Notifications.Discord != nil) {
		if s.deps.Config.Notifications.Discord == nil {
			s.deps.Config.Notifications.Discord = &config.DiscordConfig{}
		}
		s.deps.Config.Notifications.Discord.Webhook = discordWebhook
	}
	if setSlackWebhook && (slackWebhook != "" || s.deps.Config.Notifications.Slack != nil) {
		if s.deps.Config.Notifications.Slack == nil {
			s.deps.Config.Notifications.Slack = &config.SlackConfig{}
		}
		s.deps.Config.Notifications.Slack.Webhook = slackWebhook
	}
	if body.Events != nil {
		s.deps.Config.Notifications.Events = sanitizeGovernorNotificationEvents(body.Events)
	}
	// Always re-sync: the managed dashboard-notify-* hooks are derived from
	// BOTH the event list and notifications.pr_events.enabled, so a save that
	// changes only the PR events switch must still add or remove the
	// dashboard-notify-pr-* hooks (#25215).
	syncNotificationHooks(s.deps.Config)
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after notification update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_notifications", auditDetail("section", "notifications"), "")
	s.refreshAndPersist()
	jsonResponse(w, map[string]any{"status": "updated", "notifications": s.governorNotificationsPayload()})
}

func sanitizeGovernorNotificationEvents(in []string) []string {
	allowed := map[string]bool{}
	for _, ev := range hiveNotificationEvents {
		allowed[ev] = true
	}
	seen := map[string]bool{}
	out := []string{}
	for _, ev := range in {
		ev = strings.TrimSpace(ev)
		if allowed[ev] && !seen[ev] {
			seen[ev] = true
			out = append(out, ev)
		}
	}
	return out
}

func selectedHiveNotificationEvents(cfg *config.Config) []string {
	if len(cfg.Notifications.Events) > 0 {
		return append([]string(nil), cfg.Notifications.Events...)
	}
	seen := map[string]bool{}
	for _, h := range cfg.Hooks {
		if h.Action == string(hooks.ActionNotify) {
			seen[h.On] = true
		}
	}
	out := []string{}
	for _, ev := range hiveNotificationEvents {
		if seen[ev] {
			out = append(out, ev)
		}
	}
	return out
}

// managedNotificationPRHooks are the operator-notice hooks the dashboard owns
// when notifications.pr_events.enabled is true (#25215). They carry
// route: operators, which hands the PR transition to the prnotice engine
// instead of the fan-out notifier.
var managedNotificationPRHooks = []struct {
	name string
	on   string
}{
	{"dashboard-notify-pr-stage-changed", string(hooks.TransitionPRStageChanged)},
	{"dashboard-notify-pr-merged", string(hooks.TransitionPRMerged)},
	{"dashboard-notify-pr-closed", string(hooks.TransitionPRClosed)},
}

// syncNotificationHooks rebuilds the dashboard-managed notification hooks from
// the config's event list and the owner's pr_events switch. Hooks the operator
// wrote by hand (any name outside the dashboard-notify- prefix) are left
// exactly as they were. Disabling pr_events removes the managed PR hooks.
func syncNotificationHooks(cfg *config.Config, events ...[]string) {
	if cfg == nil {
		return
	}
	// events is an optional override kept for callers that pass the list
	// explicitly; the config value is authoritative when it is omitted.
	if len(events) > 0 && events[0] != nil {
		cfg.Notifications.Events = events[0]
	}
	managedPrefix := "dashboard-notify-"
	kept := cfg.Hooks[:0]
	for _, h := range cfg.Hooks {
		if !strings.HasPrefix(h.Name, managedPrefix) {
			kept = append(kept, h)
		}
	}
	for _, ev := range cfg.Notifications.Events {
		kept = append(kept, config.HookRule{
			Name:   managedPrefix + ev,
			On:     ev,
			Action: string(hooks.ActionNotify),
		})
	}
	if cfg.Notifications.PREvents.Enabled {
		for _, pr := range managedNotificationPRHooks {
			kept = append(kept, config.HookRule{
				Name:   pr.name,
				On:     pr.on,
				Action: string(hooks.ActionNotify),
				Params: map[string]string{hooks.NotifyParamRoute: hooks.NotifyRouteOperators},
			})
		}
	}
	cfg.Hooks = kept
}

func (s *Server) handleGovernorHealth(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	// healthcheckInterval / restartCooldown are deliberately absent (#7251):
	// they were dead knobs that no runtime loop read. Unknown JSON fields are
	// ignored by decodeBody, so an older dashboard tab still POSTing them is
	// accepted rather than rejected -- it simply no longer changes anything,
	// which is what it already did.
	var body struct {
		ModelLock *bool `json:"modelLock"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	if body.ModelLock != nil {
		s.deps.Config.Governor.Health.ModelLock = *body.ModelLock
	}
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after health update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_health", auditDetail("section", "health"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// loggingSectionResponse builds the Logging tab payload. kickLogSource is the
// saved governor.logging.kick_log_source ("" when unset); kickLogSourceEffective
// is what the next kick log will actually use, with HIVE_KICK_LOG_SOURCE
// applied, and kickLogSourceEnvLocked says when that env var is the reason the
// two differ so the dialog can lock the select and say why (#11762, #9579).
// readScanMaxMB is the saved governor.logging.read_scan_max_mb (0 when unset,
// meaning the built-in bound) and readScanMaxMBDefault that bound in MiB, so
// the dialog can show the ceiling the setting can only lower (#11942).
func loggingSectionResponse(cfg *config.Config) map[string]interface{} {
	l := cfg.Governor.Logging
	return map[string]interface{}{
		"dir":                    l.Dir,
		"maxSizeMB":              l.MaxSizeMB,
		"maxAgeDays":             l.MaxAgeDays,
		"maxBackups":             l.MaxBackups,
		"compress":               l.Compress,
		"level":                  l.Level,
		"kickLogSource":          l.KickLogSource,
		"kickLogSourceEffective": l.ResolveKickLogSource(),
		"kickLogSourceEnvLocked": l.KickLogSourceOrigin() == config.KickLogSourceOriginEnv,
		"kickLogSources":         config.KickLogSources(),
		"readScanMaxMB":          l.ReadScanMaxMB,
		"readScanMaxMBDefault":   int(logread.DefaultWorkBoundBytes >> 20),
	}
}

func (s *Server) handleGovernorLogging(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		MaxSizeMB  int    `json:"maxSizeMB"`
		MaxAgeDays int    `json:"maxAgeDays"`
		MaxBackups int    `json:"maxBackups"`
		Compress   *bool  `json:"compress"`
		Level      string `json:"level"`
		// KickLogSource is a pointer so an absent key leaves the setting
		// untouched; "" resets it to the default (scrollback).
		KickLogSource *string `json:"kickLogSource"`
		// ReadScanMaxMB is a pointer so an absent key leaves the setting
		// untouched; 0 resets it to the built-in bound.
		ReadScanMaxMB *int `json:"readScanMaxMB"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	if err := validateGovernorLogging(s.deps.Config.Governor.Logging.Dir, body.MaxSizeMB, body.MaxAgeDays); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.KickLogSource != nil && strings.TrimSpace(*body.KickLogSource) != "" && !config.ValidKickLogSource(*body.KickLogSource) {
		jsonError(w, fmt.Sprintf("kickLogSource must be one of %s", strings.Join(config.KickLogSources(), ", ")), http.StatusBadRequest)
		return
	}
	if body.ReadScanMaxMB != nil && *body.ReadScanMaxMB < 0 {
		jsonError(w, "readScanMaxMB must be 0 (built-in bound) or a positive number of MiB", http.StatusBadRequest)
		return
	}

	if body.MaxSizeMB > 0 {
		s.deps.Config.Governor.Logging.MaxSizeMB = body.MaxSizeMB
	}
	if body.MaxAgeDays > 0 {
		s.deps.Config.Governor.Logging.MaxAgeDays = body.MaxAgeDays
	}
	if body.MaxBackups > 0 {
		s.deps.Config.Governor.Logging.MaxBackups = body.MaxBackups
	}
	if body.Compress != nil {
		s.deps.Config.Governor.Logging.SetCompress(*body.Compress)
	}
	if body.Level != "" {
		switch body.Level {
		case "debug", "info", "warn", "error":
			s.deps.Config.Governor.Logging.Level = body.Level
		default:
			jsonError(w, "level must be one of: debug, info, warn, error", http.StatusBadRequest)
			return
		}
	}
	if body.KickLogSource != nil {
		// Applied to the next kick by the resolver main.go injects into the
		// agent manager; nothing to push here.
		v := strings.TrimSpace(*body.KickLogSource)
		if v != "" {
			v = config.NormalizeKickLogSource(v)
		}
		s.deps.Config.Governor.Logging.KickLogSource = v
	}
	if body.ReadScanMaxMB != nil {
		// Read by logReadOptions on every /api/logs/read and admin MCP
		// log_read call; nothing to push here.
		s.deps.Config.Governor.Logging.ReadScanMaxMB = *body.ReadScanMaxMB
	}
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after logging update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_logging", auditDetail("section", "logging"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// handleGovernorAttribution updates the hive-wide attribution-trailer toggle.
// One boolean, applied to ALL agents (no per-agent granularity): it gates ONLY
// the visible "— hive: …" trailer appended to hive-created PRs and issues.
// The audit-log entry for every such creation is written unconditionally, so
// turning the trailer off never loses the invocation record.
func (s *Server) handleGovernorAttribution(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		AttributionTrailer *bool `json:"attributionTrailer"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	if body.AttributionTrailer != nil {
		s.deps.Config.Governor.AttributionTrailer = body.AttributionTrailer
	}
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after attribution update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_attribution", auditDetail("section", "attribution"), "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

// normalizeClankerAgentRoles cleans hub.clanker_agent_roles for storage: lower
// case, trimmed, deduplicated, with supervisor always dropped. It does NOT add
// any default; an empty input stays empty, which means "no role may be run by
// a Clanker".
func normalizeClankerAgentRoles(roles []string) []string {
	seen := map[string]bool{}
	for _, role := range roles {
		role = normalizeAgentRole(role)
		if role == "" || role == config.ClankerRoleSupervisor {
			continue
		}
		seen[role] = true
	}
	out := make([]string, 0, len(seen))
	for role := range seen {
		out = append(out, role)
	}
	sort.Strings(out)
	return out
}

// normalizeClankerAgentGrants cleans hub.clanker_agent_grants for storage.
// Each grant keeps its identity and its one role; anything without both is
// dropped rather than stored inert, and duplicates collapse.
func normalizeClankerAgentGrants(grants []config.ClankerAgentGrant) []config.ClankerAgentGrant {
	seen := map[string]bool{}
	out := make([]config.ClankerAgentGrant, 0, len(grants))
	for _, grant := range grants {
		login := strings.ToLower(strings.TrimSpace(grant.Login))
		role := normalizeAgentRole(grant.Role)
		if login == "" || role == "" || role == config.ClankerRoleSupervisor {
			continue
		}
		key := login + "\x00" + role
		if seen[key] {
			continue
		}
		seen[key] = true
		// max_runners survives normalization: it is the operator's cap, not
		// cosmetic spelling. A negative value never reaches here, because
		// ValidateClankerAgentSettings refuses it on both the write path and
		// config load.
		out = append(out, config.ClankerAgentGrant{Login: login, Role: role, MaxRunners: grant.MaxRunners})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Role != out[j].Role {
			return out[i].Role < out[j].Role
		}
		return out[i].Login < out[j].Login
	})
	return out
}

// clankerAgentRoleChoices is the full set of role names the contributor relay
// section offers for the Clanker path: every configured and enabled agent
// except supervisor, with replica and review-head overlays removed so a base
// agent is the one choice. The name is the agent's Role, falling back to its
// YAML key, which is the same resolution admission uses (Config.AgentForRole),
// so a role offered here is one a save and a claim both accept. "Enabled"
// follows the load default (AgentEnabledByConfigDefault): an agent that never
// set `enabled` is enabled, only an explicit `enabled: false` is left out,
// because admission refuses it and a tick could never take effect. It is a
// CHOICE list only; nothing here is permitted until saved.
func clankerAgentRoleChoices(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	return cfg.ClankerAgentRoleCandidates()
}

// clankerAgentRoleLaneChoices resolves every configured (non-supervisor,
// non-replica) agent to its work lane, so the dashboard can mark which roles a
// Clanker could actually work and which have no lane. A role the table marks
// none carries its reason; the UI shows it rather than offering the role as
// supported.
func clankerAgentRoleLaneChoices(cfg *config.Config) map[string]clankerLane {
	if cfg == nil {
		return nil
	}
	out := make(map[string]clankerLane, len(cfg.Agents))
	for name, agent := range cfg.Agents {
		if name == "" || name == config.ClankerRoleSupervisor || agent.ReplicaOf != "" {
			continue
		}
		out[name] = resolveClankerLane(cfg, name)
	}
	// Every role the choice list offers carries a lane answer, including a
	// role offered under an agent's Role rather than its name: the settings
	// view says what a ClankeR for each one can actually be handed.
	for _, role := range cfg.ClankerAgentRoleCandidates() {
		if _, ok := out[role]; ok {
			continue
		}
		if name, _, ok := cfg.AgentForRole(role); ok {
			out[role] = resolveClankerLane(cfg, name)
		}
	}
	return out
}

func normalizeContributeDelegatableRoles(roles []string) []string {
	seen := map[string]bool{}
	for _, role := range []string{"scanner", "quality", "outreach"} {
		seen[role] = true
	}
	for _, role := range roles {
		role = normalizeAgentRole(role)
		if role == "" || role == "supervisor" {
			continue
		}
		seen[role] = true
	}
	out := make([]string, 0, len(seen))
	for role := range seen {
		out = append(out, role)
	}
	sort.Strings(out)
	return out
}

func withoutExactLabel(labels []string, remove string) []string {
	remove = strings.ToLower(strings.TrimSpace(remove))
	if remove == "" {
		return labels
	}
	out := labels[:0]
	for _, label := range labels {
		if strings.ToLower(strings.TrimSpace(label)) == remove {
			continue
		}
		out = append(out, label)
	}
	return out
}

func (s *Server) handleGovernorHub(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Enabled                        *bool                                  `json:"enabled"`
		URL                            string                                 `json:"url"`
		DashboardURL                   *string                                `json:"dashboard_url"` // sent empty clears it (#27678)
		SnapshotURL                    *string                                `json:"snapshot_url"`
		IsPublic                       *bool                                  `json:"is_public"`
		AutoSnapshot                   *bool                                  `json:"auto_snapshot"`
		SnapshotFrameAncestors         []string                               `json:"snapshot_frame_ancestors"`
		AutoUpgrade                    *bool                                  `json:"auto_upgrade"`
		ContributeSuspended            *bool                                  `json:"contribute_suspended"`
		ContributeWallEnabled          *bool                                  `json:"contribute_wall_enabled"`
		ContributeTitlesMode           *string                                `json:"contribute_titles_mode"`
		ContributeAuthorsMode          *string                                `json:"contribute_authors_mode"`
		ContributeLabelsMode           *string                                `json:"contribute_labels_mode"`
		ContributeAllowLabels          []string                               `json:"contribute_allow_labels"`
		ContributeDenyLabels           []string                               `json:"contribute_deny_labels"`
		ContributeSkipLabels           []string                               `json:"contribute_skip_labels"`
		ContributeNeedsDecisionLabel   *string                                `json:"contribute_needs_decision_label"`
		ContributeDenyTitles           []string                               `json:"contribute_deny_titles"`
		ContributeDenyAuthors          []string                               `json:"contribute_deny_authors"`
		ContributeAllowModels          []string                               `json:"contribute_allow_models"`
		ContributeRejectUnknownModels  *bool                                  `json:"contribute_reject_unknown_models"`
		ContributeModelPreference      []string                               `json:"contribute_model_preference"`
		ContributeAcceptedModelNames   []string                               `json:"contribute_accepted_model_names"`
		ContributeModelRequestURL      *string                                `json:"contribute_model_request_url"`
		ContributeMinReasoningEffort   *string                                `json:"contribute_min_reasoning_effort"`
		ContributeRejectUnknownEffort  *bool                                  `json:"contribute_reject_unknown_effort"`
		ContributeRepoFilters          map[string]config.ContributeRepoFilter `json:"contribute_repo_filters"`
		ContributeSkipAssignedToOthers *bool                                  `json:"contribute_skip_assigned_to_others"`
		ContributeCooldownEnabled      *bool                                  `json:"contribute_cooldown_enabled"`
		ContributeCooldownHours        *int                                   `json:"contribute_cooldown_hours"`
		ContributeMaxParallelFixes     *int                                   `json:"contribute_max_parallel_fixes"`
		ContributeMinFocusWindow       *string                                `json:"contribute_min_focus_window"`
		ContributeDelegatableRoles     []string                               `json:"contribute_delegatable_roles"`
		ClankerAgentRoles              []string                               `json:"clanker_agent_roles"`
		ClankerAgentGrants             []config.ClankerAgentGrant             `json:"clanker_agent_grants"`
		// ClankerAdjudicatorLiftsNeedsHuman is a pointer so a save that does
		// not carry it leaves the stored value alone.
		ClankerAdjudicatorLiftsNeedsHuman *bool                          `json:"clanker_adjudicator_lifts_needs_human"`
		ContributeAnnouncement            *config.ContributeAnnouncement `json:"contribute_announcement"`
		ContributeHelpLinks               []config.ContributeHelpLink    `json:"contribute_help_links"`
		DisabledRepos                     []string                       `json:"disabled_repos"`
		DisabledTiers                     []string                       `json:"disabled_tiers"`
		TierLimits                        map[string]config.TierRate     `json:"tier_limits"`
		hubSettingsBody
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	// One update of the hub block, held from here to the publish below: the
	// fields are changed on a private copy, validation can refuse at any step
	// (the deferred Abort drops the copy), and no other writer can publish in
	// between and be overwritten (config/hub_lock.go, hivecommons/hive#27732).
	hubUpdate := cfg.BeginHubUpdate()
	defer hubUpdate.Abort()
	hub := &hubUpdate.Hub
	// The handler also writes these outside the hub block; they are put
	// back if the save fails.
	prevSnapshotFrameAncestors := cfg.Dashboard.SnapshotFrameAncestors
	prevContribute := cfg.Contribute
	// The scalar hub keys are validated before any field is applied.
	applyHubSettings, err := body.hubSettingsBody.prepare(body.ContributeAnnouncement)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	var snapshotURL string
	if body.SnapshotURL != nil {
		normalized, err := config.ValidateSnapshotURL(*body.SnapshotURL)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		snapshotURL = normalized
	}
	var snapshotFrameAncestors []string
	if body.SnapshotFrameAncestors != nil {
		normalized, err := config.ValidateSnapshotFrameAncestors(body.SnapshotFrameAncestors)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		snapshotFrameAncestors = normalized
	}
	// #7451: on a hub-managed spoke the hub owns dashboard_url — the next
	// heartbeat would revert an edit, and until it did the new value would
	// be the OAuth callback origin (oauth_origin.go), so a typo locks the
	// operator out of the dashboard they typed it into. Refuse the whole
	// save, BEFORE any field is applied, rather than accept-and-revert; the
	// Hub tab renders the field read-only for the same reason, this is the
	// API-level guard.
	if body.DashboardURL != nil && strings.TrimSpace(*body.DashboardURL) != hub.DashboardURL && s.hubOwnsDashboardURL() {
		jsonError(w, "hub.dashboard_url is owned by the hub on this spoke and is set from its heartbeat; to serve the dashboard from a different host set dashboard.public_url instead", http.StatusConflict)
		return
	}
	// hivecommons/hive#12436: validate the fix-budget leaves before any field
	// is applied (same refuse-whole-save rule as dashboard_url above).
	if body.ContributeMaxParallelFixes != nil &&
		(*body.ContributeMaxParallelFixes < 1 || *body.ContributeMaxParallelFixes > maxParallelFixesCeiling) {
		jsonError(w, fmt.Sprintf("contribute_max_parallel_fixes must be between 1 and %d", maxParallelFixesCeiling), http.StatusBadRequest)
		return
	}
	if body.ContributeMinFocusWindow != nil {
		if v := strings.TrimSpace(*body.ContributeMinFocusWindow); v != "" {
			if d, err := time.ParseDuration(v); err != nil || d <= 0 {
				jsonError(w, "contribute_min_focus_window must be a positive Go duration such as 30m", http.StatusBadRequest)
				return
			}
		}
	}
	var modelPreference []string
	if body.ContributeModelPreference != nil {
		if modelPreference, err = config.NormalizeContributeModelPreference(body.ContributeModelPreference); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.Enabled != nil {
		hub.Enabled = *body.Enabled
	}
	if body.URL != "" {
		hub.URL = body.URL
	}
	if body.DashboardURL != nil {
		hub.DashboardURL = strings.TrimSpace(*body.DashboardURL)
	}
	if body.SnapshotURL != nil {
		hub.SnapshotURL = snapshotURL
	}
	if body.IsPublic != nil {
		hub.IsPublic = *body.IsPublic
	}
	if body.AutoSnapshot != nil {
		hub.AutoSnapshot = *body.AutoSnapshot
	}
	if body.SnapshotFrameAncestors != nil {
		cfg.Dashboard.SnapshotFrameAncestors = snapshotFrameAncestors
	}
	if body.AutoUpgrade != nil {
		hub.AutoUpgrade = *body.AutoUpgrade
	}
	if body.ContributeSuspended != nil {
		hub.ContributeSuspended = *body.ContributeSuspended
	}
	if body.ContributeWallEnabled != nil {
		hub.ContributeWallEnabled = *body.ContributeWallEnabled
	}
	if body.ContributeTitlesMode != nil {
		hub.ContributeTitlesMode = *body.ContributeTitlesMode
	}
	if body.ContributeAuthorsMode != nil {
		hub.ContributeAuthorsMode = *body.ContributeAuthorsMode
	}
	if body.ContributeLabelsMode != nil {
		hub.ContributeLabelsMode = *body.ContributeLabelsMode
	}
	if body.ContributeAllowLabels != nil {
		hub.ContributeAllowLabels = body.ContributeAllowLabels
	}
	if body.ContributeDenyLabels != nil {
		hub.ContributeDenyLabels = body.ContributeDenyLabels
	}
	if body.ContributeSkipLabels != nil {
		hub.ContributeSkipLabels = (config.HubConfig{ContributeSkipLabels: body.ContributeSkipLabels, ContributeNeedsDecisionLabel: hub.ContributeNeedsDecisionLabel}).ContributeSkipLabelPatterns()
	}
	if body.ContributeNeedsDecisionLabel != nil {
		previous := hub.ContributeNeedsDecisionLabelOrDefault()
		v := strings.TrimSpace(*body.ContributeNeedsDecisionLabel)
		if previous != v {
			hub.ContributeSkipLabels = withoutExactLabel(hub.ContributeSkipLabels, previous)
			if previous == config.DefaultNeedsDecisionLabel {
				// The retired spellings ride along with the default
				// (hivecommons/hive#12683); a custom label replaces them too.
				for _, legacy := range config.LegacyNeedsDecisionLabels {
					hub.ContributeSkipLabels = withoutExactLabel(hub.ContributeSkipLabels, legacy)
				}
			}
			if len(hub.ContributeSkipLabels) == 0 {
				hub.ContributeSkipLabels = []string{"blocked"}
			}
		}
		hub.ContributeNeedsDecisionLabel = &v
		hub.ContributeSkipLabels = hub.ContributeSkipLabelPatterns()
	}
	if body.ContributeDenyTitles != nil {
		hub.ContributeDenyTitles = body.ContributeDenyTitles
	}
	if body.ContributeDenyAuthors != nil {
		hub.ContributeDenyAuthors = body.ContributeDenyAuthors
	}
	if body.ContributeAllowModels != nil {
		hub.ContributeAllowModels = body.ContributeAllowModels
	}
	if body.ContributeRejectUnknownModels != nil {
		hub.ContributeRejectUnknownModels = *body.ContributeRejectUnknownModels
	}
	if body.ContributeModelPreference != nil {
		hub.ContributeModelPreference = modelPreference
	}
	if body.ContributeAcceptedModelNames != nil {
		hub.ContributeAcceptedModelNames = config.NormalizeContributeAcceptedModelNames(body.ContributeAcceptedModelNames)
	}
	if body.ContributeModelRequestURL != nil {
		u, err := config.NormalizeContributeModelRequestURL(*body.ContributeModelRequestURL)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		hub.ContributeModelRequestURL = u
	}
	if body.ContributeMinReasoningEffort != nil {
		floor, err := config.NormalizeContributeMinReasoningEffort(*body.ContributeMinReasoningEffort)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		hub.ContributeMinReasoningEffort = floor
	}
	if body.ContributeRejectUnknownEffort != nil {
		hub.ContributeRejectUnknownEffort = *body.ContributeRejectUnknownEffort
	}
	if body.ContributeRepoFilters != nil {
		hub.ContributeRepoFilters = body.ContributeRepoFilters
		hub.NormalizeContributeRepoFilters()
	}
	if body.ContributeSkipAssignedToOthers != nil {
		hub.ContributeSkipAssignedToOthers = *body.ContributeSkipAssignedToOthers
	}
	// Cooldown toggle: store the client's on/off intent as a non-nil pointer so it
	// is round-tripped exactly (nil would default back to enabled). A client that
	// omits the field leaves the current value untouched.
	if body.ContributeCooldownEnabled != nil {
		v := *body.ContributeCooldownEnabled
		hub.ContributeCooldownEnabled = &v
	}
	// Cooldown period (hours): stored as-is; the config resolver
	// (ContributeCooldownHoursOrDefault) clamps to the valid range at read time and
	// applyDefaults clamps any persisted value, so a stray input can never park an
	// issue forever. A client sending 0 means "use the default".
	if body.ContributeCooldownHours != nil {
		hub.ContributeCooldownHours = *body.ContributeCooldownHours
	}
	if body.ContributeMaxParallelFixes != nil {
		cfg.Contribute.MaxParallelFixes = *body.ContributeMaxParallelFixes
	}
	if body.ContributeMinFocusWindow != nil {
		cfg.Contribute.MinFocusWindow = strings.TrimSpace(*body.ContributeMinFocusWindow)
	}
	if body.ContributeDelegatableRoles != nil {
		hub.ContributeDelegatableRoles = normalizeContributeDelegatableRoles(body.ContributeDelegatableRoles)
	}
	// Clanker-run hive agents. Both dimensions are saved independently and
	// neither defaults to anything: an operator who clears every tick or
	// removes every grant gets the deny-all path, not the delegatable-role
	// defaults. The CANDIDATE pair (the body's list where it carries one, the
	// stored list otherwise) is validated with the config-load rules before
	// anything is applied, so a bad write is a 400 naming the offending value
	// instead of a save that silently drops it or is refused later by
	// validateSaveGuard.
	if body.ClankerAgentRoles != nil || body.ClankerAgentGrants != nil {
		roles := hub.ClankerAgentRoles
		if body.ClankerAgentRoles != nil {
			roles = body.ClankerAgentRoles
		}
		grants := hub.ClankerAgentGrants
		if body.ClankerAgentGrants != nil {
			grants = body.ClankerAgentGrants
		}
		if err := cfg.ValidateClankerAgentSettings(roles, grants); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if body.ClankerAgentRoles != nil {
			hub.ClankerAgentRoles = normalizeClankerAgentRoles(roles)
		}
		if body.ClankerAgentGrants != nil {
			hub.ClankerAgentGrants = normalizeClankerAgentGrants(grants)
		}
	}
	// The adjudicator's needs-human lift is its own switch: it is never
	// implied by the role tick or a grant above, and it is audited by name.
	prevAdjudicatorLifts := hub.ClankerAdjudicatorLiftsNeedsHuman
	if body.ClankerAdjudicatorLiftsNeedsHuman != nil {
		hub.ClankerAdjudicatorLiftsNeedsHuman = *body.ClankerAdjudicatorLiftsNeedsHuman
	}
	oldAnnouncement := s.activeContributeAnnouncement()
	announcementTouched := body.ContributeAnnouncement != nil
	if body.ContributeAnnouncement != nil {
		ann, err := sanitizeContributeAnnouncement(*body.ContributeAnnouncement, hub.ContributeAnnouncement, requestUser(r), time.Now())
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		hub.ContributeAnnouncement = ann
	}
	oldHelpLinks := s.contributeHelpLinks()
	helpLinksTouched := body.ContributeHelpLinks != nil
	if body.ContributeHelpLinks != nil {
		links, err := config.NormalizeContributeHelpLinks(body.ContributeHelpLinks)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		cfg.Contribute.HelpLinks = links
	}
	if body.DisabledRepos != nil {
		hub.DisabledRepos = s.normalizeHubDisabledReposForWrite(body.DisabledRepos)
	}
	if body.DisabledTiers != nil {
		hub.DisabledTiers = body.DisabledTiers
	}
	if body.TierLimits != nil {
		hub.TierLimits = body.TierLimits
	}
	// Normalize any client-supplied filter mode to a valid value (unknown/empty
	// -> deny), so a bad payload can't leave a mode that silently changes
	// enforcement in an unexpected way.
	hub.ContributeTitlesMode = config.NormalizeFilterMode(hub.ContributeTitlesMode)
	hub.ContributeAuthorsMode = config.NormalizeFilterMode(hub.ContributeAuthorsMode)
	hub.ContributeLabelsMode = config.NormalizeFilterMode(hub.ContributeLabelsMode)
	hub.NormalizeContributeRepoFilters()
	applyHubSettings(hub)
	// Persist synchronously and report a failure. The old async, error-
	// discarding save answered 200 even when config.Save refused the write
	// (a validation guard, a layer file changed under the save, an unwritable
	// path), and the next reload then put the old values back: the operator
	// saw "updated" and an unchanged read-back. A hive with no writable source
	// still saves nothing (saveConfig is a no-op there), which is the same
	// in-memory-only behaviour its tests rely on.
	hubUpdate.Commit()
	if err := s.saveConfig(); err != nil {
		// Nothing this request changed is left in memory that is not in
		// the file. Only the fields this update changed are put back: a
		// change another writer published while the save was running stays.
		hubUpdate.Rollback()
		cfg.Dashboard.SnapshotFrameAncestors = prevSnapshotFrameAncestors
		cfg.Contribute = prevContribute
		jsonError(w, "saving config: "+err.Error(), http.StatusInternalServerError)
		return
	}
	s.auditFromRequest(r, "config_governor_hub", auditDetail("section", "hub"), "")
	if cfg.HubView().ClankerAdjudicatorLiftsNeedsHuman != prevAdjudicatorLifts {
		s.auditFromRequest(r, "config_clanker_adjudicator_lift", auditDetail("section", "hub",
			"clanker_adjudicator_lifts_needs_human", strconv.FormatBool(cfg.HubView().ClankerAdjudicatorLiftsNeedsHuman)), "")
	}
	s.refreshAndPersist()
	// Removing a Clanker role or grant takes effect NOW: every live Clanker
	// whose grant the saved config no longer allows is closed. The heartbeat
	// re-check covers changes made outside this endpoint.
	if s.contributeHub != nil {
		s.contributeHub.RevalidateClankerAgents()
	}
	if announcementTouched {
		newAnnouncement := s.activeContributeAnnouncement()
		if !sameContributeAnnouncement(oldAnnouncement, newAnnouncement) {
			s.publishContributeAnnouncementChange(newAnnouncement)
		}
	}
	if helpLinksTouched {
		newHelpLinks := s.contributeHelpLinks()
		if !sameContributeHelpLinks(oldHelpLinks, newHelpLinks) {
			s.publishContributeHelpLinksChange(newHelpLinks)
		}
	}
	okResponse(w, map[string]string{"status": "updated"})
}

// apiKeyLikeLength: env var NAMES are short and conventionally use
// underscores, while bearer keys are typically 40+ chars without any.
const apiKeyLikeLength = 40

// looksLikeAPIKeyValue guards the env-name field against users pasting an
// actual API key VALUE into it (which would bake "sk-..." into hive.yaml
// as an env var name and silently resolve to an empty key at runtime).
func looksLikeAPIKeyValue(s string) bool {
	return strings.HasPrefix(s, "sk-") ||
		(len(s) > apiKeyLikeLength && !strings.Contains(s, "_"))
}

const (
	// litellmProbeTimeout bounds the save-time /v1/models check.
	litellmProbeTimeout = 8 * time.Second
	// litellmProbeMaxErrBody caps how much of a gateway error body is
	// surfaced back to the dialog.
	litellmProbeMaxErrBody = 512
)

// litellmKeyMaterialPatterns match key-identifying material that some gateways
// (e.g. LiteLLM) echo back in auth-failure bodies: the SHA-256 key hash, the
// masked "Received API Key = sk-...XXXX" hint, and bare sk- tokens. We keep the
// human-useful "401 auth failed" signal but strip these — the key hash is a
// stable fingerprint of the secret that should not appear in the dashboard or
// logs.
var litellmKeyMaterialPatterns = []*regexp.Regexp{
	// "Key Hash (Token) = <64 hex>" (also matches "Key Hash = <hex>").
	regexp.MustCompile(`(?i)(key hash[^=]*=\s*)[0-9a-f]{16,}`),
	// "Received API Key = sk-...GTNw" (masked hint) or any explicit key= field.
	regexp.MustCompile(`(?i)(received api key\s*=\s*)\S+`),
	// Any bare sk- token that slipped through.
	regexp.MustCompile(`sk-[A-Za-z0-9._\-]{6,}`),
	// A long standalone hex fingerprint (32+ hex chars).
	regexp.MustCompile(`\b[0-9a-f]{32,}\b`),
}

// looksLikeIntermediaryRejection reports whether a non-OK probe response came
// from something in front of the gateway API (ingress, WAF, VPN proxy, CDN)
// rather than from the gateway's own auth layer. LiteLLM and other OpenAI-
// compatible gateways answer auth failures with a JSON error body; an HTML
// error page (or an empty body) means the request was refused before any API
// key was evaluated, so blaming the configured key sends the operator chasing
// a key that is in fact fine (hivecommons/hive#9945).
func looksLikeIntermediaryRejection(contentType, body string) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "json") {
		return false
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return false
	}
	return strings.Contains(ct, "html") ||
		strings.HasPrefix(strings.ToLower(trimmed), "<html") ||
		strings.HasPrefix(trimmed, "<")
}

// redactLiteLLMKeyMaterial removes API-key hints and key hashes from a gateway
// error body before it is surfaced to the dashboard or logged.
func redactLiteLLMKeyMaterial(s string) string {
	for i, re := range litellmKeyMaterialPatterns {
		if i < 2 {
			// Keep the field label, redact the value.
			s = re.ReplaceAllString(s, "${1}[redacted]")
		} else {
			s = re.ReplaceAllString(s, "[redacted]")
		}
	}
	return s
}

// probeLiteLLMModels queries {endpoint}/v1/models with the given key and
// returns the number of models the gateway offers. This is a LIVE probe
// only — it never falls back to the static model aliases, so a failing
// gateway can never masquerade as "N models available" (the bug where
// Test Connection reported the 7 static fallback aliases as success).
// On failure the error carries the gateway's actual message (truncated)
// so the UI can show e.g. LiteLLM's "token not found" instead of a bare
// status code.
func probeLiteLLMModels(endpoint, apiKey string) (int, error) {
	return probeModelsWithHeaders(endpoint, apiKey, nil)
}

// probeProxyFunc resolves the egress proxy (if any) Go's default transport
// would route a request through — normally http.ProxyFromEnvironment, which
// honours HTTPS_PROXY/https_proxy. Overridable in tests so a probe can be
// made to believe it went through a specific proxy without actually needing
// one configured in the environment.
var probeProxyFunc = http.ProxyFromEnvironment

// describeEgressProxy reports, in a short clause suitable for appending to an
// error message, whether req would be sent through an egress proxy. A hive
// hub pod's egress path can differ from a reporter's laptop (which talks to
// the gateway directly) when HTTPS_PROXY is set on the hub but not on the
// laptop, or vice versa — the mismatch is exactly what sends an operator
// chasing a "bad key" that works fine from their own machine
// (hivecommons/hive#9945). Any userinfo in the proxy URL is redacted before
// it is ever included in a message.
func describeEgressProxy(req *http.Request) string {
	proxyURL, err := probeProxyFunc(req)
	if err != nil || proxyURL == nil {
		return " (egress: no HTTPS_PROXY proxy applies on the hub; HTTPS_PROXY is unset or bypassed by NO_PROXY; the hive's own egress network path, not your laptop's VPN, is what the gateway saw)"
	}
	return fmt.Sprintf(" — egress: HTTPS_PROXY applies via proxy host %s (NO_PROXY did not bypass this request), which is not on the path your laptop used;"+
		" check that this proxy (or the hive's egress network) is allowed to reach the gateway",
		proxyURL.Host)
}

// unreachableGatewayHint returns actionable guidance for transport failures
// where the gateway never answered at the network layer, or "" when the error
// does not warrant one. A hostname that resolves from public DNS but never
// answers is typically a serving-network-internal endpoint (reachable only
// from select corporate networks, not from the hive's egress or the open
// internet); a hostname that does not resolve at all is usually a typo or a
// private DNS name. Both cases send an operator chasing VPN toggles that
// cannot help — the hive's own egress is the path that must reach the gateway
// — so the hint says what to actually check (a publicly reachable hostname
// for the same gateway, or an egress proxy via HTTPS_PROXY).
func unreachableGatewayHint(err error) string {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "hint: the hostname does not resolve from the hive — check it for typos; a name that only resolves inside a corporate network cannot be reached by the hive's egress"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "hint: the endpoint did not answer before the timeout — hosts that resolve publicly but never respond are often reachable only from specific internal networks; verify the endpoint from a public network, ask the gateway operator for a publicly reachable API hostname, or configure the hive's egress proxy (HTTPS_PROXY)"
	}
	return ""
}

// withUnreachableHint appends the unreachable-endpoint hint to an
// already-built "cannot reach gateway" error when its underlying cause is a
// timeout or DNS failure, and returns the error unchanged otherwise.
func withUnreachableHint(wrapped, cause error) error {
	if hint := unreachableGatewayHint(cause); hint != "" {
		return fmt.Errorf("%w — %s", wrapped, hint)
	}
	return wrapped
}

// probeModelsWithHeaders is probeLiteLLMModels with an optional set of extra
// request headers (e.g. watsonx's X-IBM-Project-ID). apiKey, when non-empty, is
// still sent as the Bearer — for watsonx the caller passes the minted IAM token
// as apiKey, not the raw key.
func probeModelsWithHeaders(endpoint, apiKey string, extraHeaders map[string]string) (int, error) {
	modelsURL := config.OpenAIURL(endpoint, "/models")
	req, err := http.NewRequest("GET", modelsURL, nil)
	if err != nil {
		return 0, fmt.Errorf("building request: %w", err)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for k, v := range extraHeaders {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	// Re-validate every redirect hop: a gateway endpoint is operator-supplied
	// but the redirect target is chosen by the remote server at request time.
	client := &http.Client{Timeout: litellmProbeTimeout, CheckRedirect: noRedirectToPrivate}
	resp, err := client.Do(req)
	if err != nil {
		return 0, withUnreachableHint(fmt.Errorf("cannot reach gateway%s: %w", describeEgressProxy(req), err), err)
	}
	defer closeHTTPBody(resp.Body)

	if resp.StatusCode != http.StatusOK {
		return 0, litellmModelsHTTPError(req, resp, apiKey)
	}

	// Success path: parse the FULL body with the exact same lenient decoder
	// the model-discovery dropdown uses (fetchModelsFromEndpoint) — a JSON
	// object with a "data" array of items each carrying an "id" string is
	// sufficient. We do NOT require top-level object=="list" (some gateways
	// omit or reorder it) and tolerate extra/unknown fields. Reading only a
	// truncated prefix here (the old bug) corrupted large valid lists into
	// invalid JSON and produced a false "non-OpenAI response" negative.
	models, err := parseModelsResponse(resp.Body)
	if err != nil {
		return 0, fmt.Errorf("gateway returned a non-OpenAI /v1/models response")
	}
	return len(models), nil
}

// describeEdgeServer names the kind of intermediary a Server header identifies,
// so an operator told "a proxy refused the request" learns which one it was
// (hivecommons/hive#9945: "awselb/2.0" alone does not say it is an AWS load
// balancer). Unknown values yield "" and the raw header is still reported.
func describeEdgeServer(server string) string {
	s := strings.ToLower(strings.TrimSpace(server))
	switch {
	case strings.HasPrefix(s, "awselb"):
		return "an AWS Elastic Load Balancer"
	case strings.HasPrefix(s, "cloudflare"):
		return "Cloudflare"
	case strings.HasPrefix(s, "nginx"):
		return "an nginx ingress/reverse proxy"
	case strings.HasPrefix(s, "envoy"):
		return "an Envoy proxy"
	case strings.HasPrefix(s, "akamaighost"):
		return "an Akamai edge"
	case strings.HasPrefix(s, "squid"):
		return "a Squid proxy"
	}
	return ""
}

func litellmModelsHTTPError(req *http.Request, resp *http.Response, apiKey string) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, litellmProbeMaxErrBody))
	gatewayMsg := redactLiteLLMKeyMaterial(strings.TrimSpace(string(body)))
	contentType := resp.Header.Get("Content-Type")
	finalURL := req.URL.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		// An HTML/empty error body is not a gateway auth answer: some
		// proxy in front of the endpoint refused GET /v1/models before
		// the key was ever evaluated. Say so with the exact URL probed,
		// final URL after redirects, content-type, Server header, and the
		// hub's resolved egress path instead of accusing the key.
		// An empty body with no key configured is the gateway's own
		// "you sent no credentials" answer (a bare 401 with only a
		// WWW-Authenticate header), not an edge refusal: keep the more
		// accurate missing-key message below.
		if looksLikeIntermediaryRejection(contentType, gatewayMsg) && !(apiKey == "" && gatewayMsg == "") {
			edgeKind := ""
			if k := describeEdgeServer(resp.Header.Get("Server")); k != "" {
				edgeKind = ", identified from the Server header as " + k
			}
			return &probeEdgeRejectedError{fmt.Errorf("GET %s was refused with HTTP %d by a proxy in front of the gateway, not by the gateway API"+
				" (content-type %q, server %q%s, final URL %s, non-JSON body) — the configured key was probably never evaluated;"+
				" check that ingress/WAF/VPN rules allow GET /v1/models from the hive%s: %s",
				req.URL.String(), resp.StatusCode, contentType, resp.Header.Get("Server"), edgeKind, finalURL, describeEgressProxy(req), gatewayMsg)}
		}
		// The two auth failures lead users to different fixes.
		if apiKey == "" {
			return fmt.Errorf("gateway requires an API key and none is configured (HTTP %d for GET %s; final URL %s): %s",
				resp.StatusCode, req.URL.String(), finalURL, gatewayMsg)
		}
		// A JSON body means the gateway API ITSELF evaluated the key and said
		// no — the opposite classification from the proxy/WAF branch above.
		// Spell out exactly what was sent (method, path, which header carried
		// the key, its fingerprint, the User-Agent) and what answered (Server,
		// content-type) so the operator can line it up against a curl that
		// works from their laptop without guessing which part differs.
		return fmt.Errorf("gateway rejected the configured key (HTTP %d for GET %s; final URL %s) — this is the gateway API's own JSON auth error (server %q, content-type %q), not a proxy/WAF refusal, so the key below is what it evaluated; request sent: %s: %s",
			resp.StatusCode, req.URL.String(), finalURL, resp.Header.Get("Server"), contentType, probeRequestShape(req, apiKey), gatewayMsg)
	default:
		return fmt.Errorf("gateway returned HTTP %d for GET %s (final URL %s; server %q, content-type %q; request sent: %s): %s",
			resp.StatusCode, req.URL.String(), finalURL, resp.Header.Get("Server"), contentType, probeRequestShape(req, apiKey), gatewayMsg)
	}
}

// probeUserAgent is what the probe (and the inference translator, which also
// uses Go's default client) presents as User-Agent. Go only stamps the header
// at transport time, so req.UserAgent() is empty while the diagnostic is being
// built; naming the default here keeps the report truthful.
const probeUserAgent = "Go-http-client/1.1 (Go default; identical to the hive's inference translator)"

// probeRequestShape describes the outbound probe request in the terms an
// operator compares against their own curl: method and path, which header
// carried the key (always Authorization: Bearer — never x-api-key), the key's
// SHA-256 prefix (a fingerprint, never the value), the User-Agent, and the
// egress proxy that applied. One sentence fragment, safe to log.
func probeRequestShape(req *http.Request, apiKey string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s", req.Method, req.URL.String())
	if apiKey == "" {
		b.WriteString(" with no Authorization header")
	} else {
		b.WriteString(" with Authorization: Bearer <key>")
		if hash := config.APIKeySHA256(apiKey); hash != "" {
			fmt.Fprintf(&b, " (SHA256 %s)", shortKeyHash(hash))
		}
	}
	if req.Header.Get("Content-Type") != "" {
		fmt.Fprintf(&b, ", Content-Type %s", req.Header.Get("Content-Type"))
	}
	fmt.Fprintf(&b, ", User-Agent %s%s", probeUserAgent, describeEgressProxy(req))
	return b.String()
}

// shortKeyHashLen is how many leading hex characters of a key's SHA-256 the
// dashboard shows: enough to match against `shasum -a 256` output by eye,
// far too few to be a usable fingerprint of the secret.
const shortKeyHashLen = 12

func shortKeyHash(hash string) string {
	if len(hash) > shortKeyHashLen {
		return hash[:shortKeyHashLen]
	}
	return hash
}

// probeEdgeRejectedError marks a /v1/models probe failure that an ingress,
// WAF or VPN proxy in front of the gateway produced (an HTML/empty 401/403),
// so callers can tell "the edge blocked model listing" apart from "the
// gateway rejected the key" and try the inference path instead.
type probeEdgeRejectedError struct{ err error }

func (e *probeEdgeRejectedError) Error() string { return e.err.Error() }
func (e *probeEdgeRejectedError) Unwrap() error { return e.err }

// probeLiteLLMInference sends a minimal 1-token chat completion for model to
// {endpoint}/v1/chat/completions — the same path the inference translator
// uses. It is the Test Connection fallback for gateways whose edge blocks
// GET /v1/models while allowing inference: an operator whose key works for
// completions from their laptop must not be told the configuration is broken
// just because model listing is filtered (hivecommons/hive#9945).
func probeLiteLLMInference(endpoint, apiKey, model string) error {
	chatURL := config.LiteLLMChatCompletionsURL(endpoint)
	payload, err := json.Marshal(map[string]interface{}{
		"model":      model,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		"max_tokens": 1,
	})
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req, err := http.NewRequest("POST", chatURL, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	client := &http.Client{Timeout: litellmProbeTimeout, CheckRedirect: noRedirectToPrivate}
	resp, err := client.Do(req)
	if err != nil {
		return withUnreachableHint(fmt.Errorf("cannot reach gateway for POST %s%s: %w", chatURL, describeEgressProxy(req), err), err)
	}
	defer closeHTTPBody(resp.Body)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, litellmProbeMaxErrBody))
	gatewayMsg := redactLiteLLMKeyMaterial(strings.TrimSpace(string(body)))
	contentType := resp.Header.Get("Content-Type")
	if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) &&
		looksLikeIntermediaryRejection(contentType, gatewayMsg) {
		return fmt.Errorf("POST %s (model %q) was also refused with HTTP %d by a proxy in front of the gateway"+
			" (server %q), so inference from the hive is blocked too, not just model listing%s: %s",
			chatURL, model, resp.StatusCode, resp.Header.Get("Server"), describeEgressProxy(req), gatewayMsg)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("POST %s (model %q) was rejected by the gateway API itself with HTTP %d (JSON auth error; server %q, content-type %q) — request sent: %s: %s",
			chatURL, model, resp.StatusCode, resp.Header.Get("Server"), contentType, probeRequestShape(req, apiKey), gatewayMsg)
	}
	return fmt.Errorf("POST %s (model %q) returned HTTP %d (server %q, content-type %q): %s",
		chatURL, model, resp.StatusCode, resp.Header.Get("Server"), contentType, gatewayMsg)
}

// redactSecret removes any occurrence of a secret value from a message so
// gateway error bodies can never echo the key back to the client or logs.
func redactSecret(msg, secret string) string {
	if secret == "" {
		return msg
	}
	return strings.ReplaceAll(msg, secret, "[redacted]")
}

// maskHintVisibleChars is how many trailing characters of a secret survive
// masking in UI hints ("••••WMg" style) — enough to recognize a key,
// useless to reconstruct one.
const maskHintVisibleChars = 4

// maskSecretHint returns a display-safe hint for a secret value: bullets
// plus the last few characters. Values too short to safely reveal a tail
// are fully masked.
func maskSecretHint(v string) string {
	if len(v) <= maskHintVisibleChars*2 {
		return "••••"
	}
	return "••••" + v[len(v)-maskHintVisibleChars:]
}

// litellmSectionResponse builds the governor-config GET payload for the
// LiteLLM tab. The resolved key VALUE is never serialized — only hasKey,
// the store it came from, and a masked tail hint. The apiKeyEnv/apiKeyFile
// CONFIG fields normally hold a var NAME / file PATH (not secrets), but a
// user who pasted an actual key into them before the guardrails existed
// would otherwise get it echoed straight back into the tab — in one live
// case the raw key rendered in plaintext during screen shares. Key-like
// values in those fields are therefore masked too, with LooksLikeKey
// flags so the UI can tell the user to move the value.
func litellmSectionResponse(lc *config.LiteLLMConfig) map[string]interface{} {
	apiKeyEnv := lc.APIKeyEnv
	apiKeyEnvLooksLikeKey := looksLikeAPIKeyValue(apiKeyEnv)
	if apiKeyEnvLooksLikeKey {
		apiKeyEnv = maskSecretHint(apiKeyEnv)
	}
	apiKeyFile := lc.APIKeyFile
	apiKeyFileLooksLikeKey := !strings.HasPrefix(apiKeyFile, "/") && looksLikeAPIKeyValue(apiKeyFile)
	if apiKeyFileLooksLikeKey {
		apiKeyFile = maskSecretHint(apiKeyFile)
	}
	key, keySource := lc.ResolveAPIKeyWithSource()
	keySHA256 := ""
	if key != "" {
		keySHA256 = config.APIKeySHA256(key)
	}
	return map[string]interface{}{
		"endpoint":               lc.Endpoint,
		"apiKeyEnv":              apiKeyEnv,
		"apiKeyEnvLooksLikeKey":  apiKeyEnvLooksLikeKey,
		"apiKeyFile":             apiKeyFile,
		"apiKeyFileLooksLikeKey": apiKeyFileLooksLikeKey,
		"defaultModel":           lc.DefaultModel,
		"caBundle":               lc.CABundle,
		"localProxy":             lc.LocalProxy,
		"hasKey":                 key != "",
		"keySHA256":              keySHA256,
		// redactSecret guards the pathological case of a key-like env var
		// NAME appearing in the source string.
		"keySource": redactSecret(keySource, key),
		// hive#18533: the effective source in display form, noting a configured
		// api_key_file that is outside the allowed dirs and therefore ignored,
		// plus the allowed dirs so the tab can say where to mount the Secret.
		"keySourceDescription": redactSecret(config.DescribeKeySource(keySource, lc.APIKeyFile), key),
		"apiKeyFileAllowed":    !lc.ConfiguredKeyFileSkipped(),
		"allowedKeyFileDirs":   config.SecretFileRoots(),
	}
}

// liteLLMProbeResult runs the live probe against the effective endpoint
// using the SAME key resolution the inference translator uses
// (ResolveAPIKey: api_key_file → Secret mount → PVC file → env), unless
// overrideKey is set (a key just submitted in the same request, which the
// key files may not reflect yet). Returns nil when no endpoint is
// configured.
func (s *Server) liteLLMProbeResult(lc *config.LiteLLMConfig, overrideKey string) map[string]interface{} {
	ep := lc.ResolveEndpoint()
	if ep == "" {
		return nil
	}
	probeKey := overrideKey
	if probeKey == "" {
		probeKey = lc.ResolveAPIKey()
	}
	n, err := probeLiteLLMModels(ep, probeKey)
	if err != nil {
		// When an edge proxy (not the gateway) refused GET /v1/models, the
		// configuration may still be perfectly good for inference — exactly
		// what the operator verified from their laptop. Test the inference
		// path the hive actually uses with the default model before
		// declaring the connection failed (hivecommons/hive#9945).
		var edgeErr *probeEdgeRejectedError
		if errors.As(err, &edgeErr) {
			if lc.DefaultModel == "" {
				// Nothing sensible to POST, so say why the inference check
				// was not attempted instead of leaving the operator with a
				// bare "refused by a proxy" error.
				err = fmt.Errorf("%w; no default model is configured, so the inference fallback check could not be tried"+
					" — set a default model to let Test Connection verify the inference path the hive actually uses", err)
			} else {
				infErr := probeLiteLLMInference(ep, probeKey, lc.DefaultModel)
				if infErr == nil {
					return s.withLiteLLMRouteDiagnostic(map[string]interface{}{
						"ok":                true,
						"models":            0,
						"modelsListBlocked": true,
						"inferenceModel":    lc.DefaultModel,
						"warning":           redactSecret(err.Error(), probeKey),
					}, ep, probeKey)
				}
				err = fmt.Errorf("%w; fallback inference check with default model also failed: %v", err, infErr)
			}
		}
		return s.withLiteLLMRouteDiagnostic(map[string]interface{}{"ok": false, "error": redactSecret(err.Error(), probeKey)}, ep, probeKey)
	}
	result := s.withLiteLLMRouteDiagnostic(map[string]interface{}{"ok": true, "models": n}, ep, probeKey)
	// If the proxy has learned this key's entitled subset (some gateways
	// advertise the full catalog on /v1/models but scope the key to fewer),
	// surface how many of the ADVERTISED models are actually usable so Test
	// Connection can say "N models available (M usable with your key)". Use
	// the intersection against the advertised list — not the raw entitled
	// count, which may list ids this gateway doesn't advertise.
	if fn := getEntitledModelsFn(); fn != nil {
		if entitled, _, ok := fn(ep); ok && len(entitled) > 0 {
			if advertised, ferr := fetchModelsFromEndpoint(ep, probeKey); ferr == nil {
				if usable := len(intersectEntitled(advertised, entitled)); usable < n {
					result["usable"] = usable
				}
			}
		}
	}
	return result
}

// withLiteLLMRouteDiagnostic attaches the "route" line (where agents on the
// litellm backend will really POST, with which key) to a LiteLLM tab probe
// result. The tab probes the LEGACY block's endpoint; when an explicit gateway
// named "litellm" exists the route resolver prefers that gateway instead, and
// the line says so, so the operator is never told "OK" about an endpoint no
// agent will use (hivecommons/hive#9945). Nil-safe for the test seams that
// build a Server without deps.
func (s *Server) withLiteLLMRouteDiagnostic(probe map[string]interface{}, testedEndpoint, testedKey string) map[string]interface{} {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return probe
	}
	if line := inferenceRouteDiagnostic(s.deps.Config, config.GatewayKindLiteLLM, testedEndpoint, testedKey); line != "" {
		probe["route"] = line
	}
	return probe
}

// handleGovernorLiteLLMTest is the Test Connection endpoint: a live
// /v1/models probe with the currently effective endpoint + key. Unlike
// /api/inference/models/{backend} it NEVER substitutes the static
// fallback aliases, so the result reflects only what the gateway said.
func (s *Server) handleGovernorLiteLLMTest(w http.ResponseWriter, r *http.Request) {
	lc := s.deps.Config.Governor.LiteLLM
	probe := s.liteLLMProbeResult(&lc, "")
	if probe == nil {
		jsonError(w, "no litellm endpoint configured", http.StatusBadRequest)
		return
	}
	jsonResponse(w, map[string]interface{}{"ok": true, "probe": probe})
}

// handleGovernorLiteLLM updates governor.litellm from the dashboard's
// LiteLLM config tab / first-use dialog. An API key VALUE (apiKey) is
// stored via storeLiteLLMAPIKey (PVC file + best-effort hive-secrets
// Secret) — never in hive.yaml, logs, or responses; hive.yaml records
// only the file path. After saving, the gateway is probed at /v1/models
// and the result returned so a bad endpoint/key fails visibly at save
// time instead of as agent 401s later.
func (s *Server) handleGovernorLiteLLM(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Endpoint     *string `json:"endpoint"`
		APIKey       *string `json:"apiKey"`
		APIKeyEnv    *string `json:"apiKeyEnv"`
		APIKeyFile   *string `json:"apiKeyFile"`
		DefaultModel *string `json:"defaultModel"`
		CABundle     *string `json:"caBundle"`
		LocalProxy   *bool   `json:"localProxy"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	cfg := s.deps.Config
	// Apply to a copy first so validation failure leaves config untouched.
	lc := cfg.Governor.LiteLLM
	if body.Endpoint != nil {
		lc.Endpoint = strings.TrimSpace(*body.Endpoint)
	}
	if body.APIKeyEnv != nil {
		keyEnv := strings.TrimSpace(*body.APIKeyEnv)
		if looksLikeAPIKeyValue(keyEnv) {
			jsonError(w, "this looks like an API key — paste it in the API Key field instead; "+
				"this field takes an environment variable NAME (e.g. HIVE_LITELLM_API_KEY)",
				http.StatusBadRequest)
			return
		}
		lc.APIKeyEnv = keyEnv
	}
	if body.APIKeyFile != nil {
		keyFile := strings.TrimSpace(*body.APIKeyFile)
		// Same paste-the-key-value guardrail as the env-name field; real
		// key file paths are absolute, keys never are.
		if !strings.HasPrefix(keyFile, "/") && looksLikeAPIKeyValue(keyFile) {
			jsonError(w, "this looks like an API key — paste it in the API Key field instead; "+
				"this field takes a file PATH (e.g. /secrets/litellm_api_key)",
				http.StatusBadRequest)
			return
		}
		// SECURITY (audit N8, CWE-200/918): the same confinement the gateway
		// upsert applies. This is the LiteLLM twin of that handler and carries
		// the identical defect — the guardrail above short-circuits for ANY
		// absolute path, so an arbitrary file could be stored and later read.
		if msg := config.SecretFilePathRejection("api_key_file", keyFile); msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		lc.APIKeyFile = keyFile
	}
	if body.DefaultModel != nil {
		lc.DefaultModel = strings.TrimSpace(*body.DefaultModel)
	}
	if body.CABundle != nil {
		lc.CABundle = strings.TrimSpace(*body.CABundle)
	}
	if body.LocalProxy != nil {
		lc.LocalProxy = *body.LocalProxy
	}
	if err := lc.Validate(); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Store a submitted key VALUE outside hive.yaml and point api_key_file
	// at it. Empty apiKey means "no change" so the tab can be re-saved
	// without re-entering the key.
	submittedKey := ""
	if body.APIKey != nil {
		submittedKey = strings.TrimSpace(*body.APIKey)
	}
	if submittedKey != "" {
		keyFile, err := s.storeLiteLLMAPIKey(submittedKey)
		if err != nil {
			jsonError(w, "failed to store API key: "+redactSecret(err.Error(), submittedKey),
				http.StatusInternalServerError)
			return
		}
		lc.APIKeyFile = keyFile
		// Remediation for the pre-guardrail leak: a key VALUE pasted into
		// the env-name field never worked as a name (os.Getenv("sk-...")
		// is empty) and is a plaintext secret in hive.yaml. Now that a
		// real key is stored properly, scrub it.
		if looksLikeAPIKeyValue(lc.APIKeyEnv) {
			lc.APIKeyEnv = ""
			s.logger.Info("cleared key-like value from litellm api_key_env (replaced by stored API key)")
		}
	}
	cfg.Governor.LiteLLM = lc

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after litellm update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_litellm", auditDetail("section", "litellm"), "")

	// Register the endpoint for model discovery (empty list unregisters)
	// and re-apply routes for live agents already running on litellm.
	// This must come after the key store above: SetInferenceRoute
	// snapshots the key into each route, so the refresh is what makes a
	// rotated key take effect without an agent restart.
	var endpoints []string
	if ep := lc.ResolveEndpoint(); ep != "" {
		endpoints = []string{ep}
	}
	s.UpdateInferenceEndpoint("litellm", endpoints)
	if s.deps.AgentMgr != nil {
		s.deps.AgentMgr.RefreshInferenceRoutes("litellm")
	}

	s.refreshAndPersist()

	// Save-time validation probe (live /v1/models — never the static
	// fallback list) so the dialog can immediately show "N models
	// available" or the gateway's real error.
	resp := map[string]interface{}{"ok": true, "status": "updated"}
	if probe := s.liteLLMProbeResult(&lc, submittedKey); probe != nil {
		resp["probe"] = probe
	}
	jsonResponse(w, resp)
}

// handleGovernorBobStatus reports whether a bob API key is configured, and
// WHERE it came from — never the value. The source string
// ("file:/data/secrets/bob_api_key", "env:HIVE_BOB_API_KEY") is the same
// safe-to-log form ResolveAPIKeySource returns and is what the dashboard
// shows so an operator can tell an admin-managed Secret key from one they
// entered here.
func (s *Server) handleGovernorBobStatus(w http.ResponseWriter, r *http.Request) {
	bc := s.deps.Config.Governor.Bob
	source := bc.ResolveAPIKeySource()
	jsonResponse(w, map[string]interface{}{
		"ok": true,
		// configured is presence-only; the key value is never serialized.
		"configured": source != "",
		"source":     source,
		// keyName is the operator-chosen LABEL for the key, not the key value —
		// safe to serialize. Empty on hives that never recorded a name (the
		// dashboard renders that as "(unnamed)"), so no backwards-compat break.
		"keyName":       bc.KeyName,
		"sessionPrefix": bc.SessionPrefix,
	})
}

// handleGovernorBobKey stores a bob API key VALUE submitted from the spoke
// dashboard's governor Bob tab. The key is hive-wide, not per-agent: this
// endpoint backs a single hive-scoped setting shared by every bob agent.
// The value is written to a 0600 PVC file
// (and best-effort into the hive-secrets Secret); hive.yaml records only the
// resulting file PATH. The value never appears in the response, in hive.yaml,
// or in any log line.
//
// Authorization is the standard config-endpoint gating: this is a PUT, so the
// roleEnforcement middleware rejects a read-only role with 403 before the
// handler runs.
func (s *Server) handleGovernorBobKey(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		APIKey *string `json:"apiKey"`
		// KeyName is an optional human LABEL recorded alongside the key so
		// managers can tell keys apart without seeing values. Absent
		// (nil) leaves any existing name untouched; present-but-empty clears it.
		KeyName *string `json:"keyName"`
		// SessionPrefix is an optional Bobalytics reporting prefix. It is
		// config, not a secret, so it may be saved without rotating the key.
		SessionPrefix *string `json:"sessionPrefix"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	sessionPrefixProvided := body.SessionPrefix != nil
	var sessionPrefix string
	if sessionPrefixProvided {
		sessionPrefix = strings.TrimSpace(*body.SessionPrefix)
		if err := config.ValidateBobSessionLabel("bob.session_prefix", sessionPrefix); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		for name, agentCfg := range s.deps.Config.Agents {
			if strings.TrimSpace(agentCfg.Bob.SessionLabel) != "" || strings.TrimSpace(agentCfg.BobDisplayName) != "" || sessionPrefix == "" {
				continue
			}
			if len(sessionPrefix+name) > config.MaxBobSessionLabelLen {
				jsonError(w, fmt.Sprintf("bob.session_prefix plus agent name %q is longer than %d characters", name, config.MaxBobSessionLabelLen), http.StatusBadRequest)
				return
			}
		}
	}
	if body.APIKey == nil {
		if !sessionPrefixProvided {
			jsonError(w, "apiKey is required", http.StatusBadRequest)
			return
		}
		cfg := s.deps.Config
		bc := cfg.Governor.Bob
		bc.SessionPrefix = sessionPrefix
		cfg.Governor.Bob = bc
		if err := s.saveConfig(); err != nil {
			s.logger.Error("failed to persist config after bob session prefix update", "error", err)
		}
		s.auditFromRequest(r, "config_governor_bob", auditDetail("section", "bob", "action", "session_prefix"), "")
		s.refreshAndPersist()
		jsonResponse(w, map[string]interface{}{
			"ok":            true,
			"configured":    bc.ResolveAPIKeySource() != "",
			"source":        bc.ResolveAPIKeySource(),
			"keyName":       bc.KeyName,
			"sessionPrefix": bc.SessionPrefix,
		})
		return
	}
	var keyName string
	nameProvided := body.KeyName != nil
	if nameProvided {
		keyName = strings.TrimSpace(*body.KeyName)
		if len(keyName) > bobKeyNameMaxLen {
			jsonError(w, fmt.Sprintf("keyName is too long (limit %d characters)", bobKeyNameMaxLen),
				http.StatusBadRequest)
			return
		}
	}
	key := strings.TrimSpace(*body.APIKey)
	if key == "" {
		// Distinct from DELETE: an empty PUT is a mistake (an empty field
		// submitted), not an intentional revoke, so say so rather than
		// silently wiping a working key.
		jsonError(w, "apiKey is empty — paste the bob API key, or use Clear to remove the existing one",
			http.StatusBadRequest)
		return
	}
	if len(key) > bobKeyMaxLen {
		jsonError(w, fmt.Sprintf("apiKey is too long (limit %d characters)", bobKeyMaxLen),
			http.StatusBadRequest)
		return
	}
	// A key with interior whitespace/newlines is always a broken paste, and
	// storing one is a proven auth failure ("invalid jwt string" 401 → every
	// bob agent parks at the auth prompt). Refuse at save time with the real
	// explanation. Leading/trailing whitespace was already trimmed above.
	if strings.ContainsAny(key, " \t\r\n") {
		jsonError(w, "apiKey contains interior whitespace or line breaks — a bob API key is a single unbroken token; re-copy it from bob.ibm.com and paste it again",
			http.StatusBadRequest)
		return
	}

	cfg := s.deps.Config
	// Apply to a copy so a store failure leaves config untouched.
	bc := cfg.Governor.Bob
	keyFile, err := s.storeBobAPIKey(key)
	if err != nil {
		// redactSecret guards against the key surfacing via a filesystem
		// error that happened to embed it.
		jsonError(w, "failed to store API key: "+redactSecret(err.Error(), key),
			http.StatusInternalServerError)
		return
	}
	bc.APIKeyFile = keyFile
	// A key VALUE pasted into api_key_env would be a plaintext secret in
	// hive.yaml and never worked as a name (os.Getenv("...") is empty).
	// Now that a real key is stored properly, scrub it.
	// Record the label only when the field was present: absent leaves the
	// existing name, present-but-empty clears it (both per the body contract).
	if nameProvided {
		bc.KeyName = keyName
	}
	if sessionPrefixProvided {
		bc.SessionPrefix = sessionPrefix
	}
	if looksLikeAPIKeyValue(bc.APIKeyEnv) {
		bc.APIKeyEnv = ""
		s.logger.Info("cleared key-like value from bob api_key_env (replaced by stored API key)")
	}
	cfg.Governor.Bob = bc

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after bob api key update", "error", err)
	}
	s.auditFromRequest(r, "config_governor_bob_key", auditDetail("section", "bob", "action", "set"), "")
	s.refreshAndPersist()

	// No agent restart is required to ADOPT the key: main.go injected a
	// resolver closure over the live config into the agent manager
	// (SetBobAPIKeyResolver), and it re-reads the key file on every agent
	// launch. Agents already parked in "failed: no API key" cannot pick it up
	// on their own, though: the key is Secret, so it is delivered only by tmux
	// set-environment, which is inherited by shells created AFTER it runs — and
	// their pane shell predates the key. RelaunchBobAgentsAwaitingKey therefore
	// recreates those sessions so a fresh shell inherits the key. Running,
	// paused, and non-bob agents are untouched, and a second save finds nothing
	// left to do.
	// s.deps.Ctx, NOT r.Context(): the launch path derives the agent's
	// long-lived pane-polling goroutine from this context, so a request-scoped
	// one would cancel it the moment this response is written. Every other
	// Start/Restart/Resume caller in the dashboard passes s.deps.Ctx too.
	var relaunched []string
	if s.deps != nil && s.deps.AgentMgr != nil {
		relaunched = s.deps.AgentMgr.RelaunchBobAgentsAwaitingKey(s.deps.Ctx)
	}
	if len(relaunched) > 0 {
		s.logger.Info("relaunched bob agents after api key save",
			"count", len(relaunched), "agents", strings.Join(relaunched, ","))
	}

	jsonResponse(w, map[string]interface{}{
		"ok":         true,
		"configured": true,
		// Path only, never the value.
		"source": "file:" + keyFile,
		// The pod does not need restarting; the resolver reads the key live.
		"restartNeeded": false,
		// How many parked bob agents were started by this save, so the UI can
		// report what actually happened instead of telling the user to do it.
		"relaunched": len(relaunched),
		// The label, never the value (see handleGovernorBobStatus).
		"keyName":       bc.KeyName,
		"sessionPrefix": bc.SessionPrefix,
	})
}

// handleGovernorBobKeyClear revokes a stored bob API key: it removes the PVC
// key file and drops the api_key_file pointer from hive.yaml, returning the
// hive to the documented "key required" state rather than a half-configured
// one.
//
// It deliberately does NOT try to delete the key from the hive-secrets Secret
// or from an admin-mounted /secrets/bob_api_key: those are managed outside the
// dashboard, and ResolveAPIKey consults them ahead of the PVC file. The
// response reports the source that remains so the UI can tell the user the key
// is still supplied by an admin-managed store instead of falsely claiming it
// was cleared.
func (s *Server) handleGovernorBobKeyClear(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	removed, err := clearBobKeyFile()
	if err != nil {
		jsonError(w, "failed to clear API key: "+err.Error(), http.StatusInternalServerError)
		return
	}

	cfg := s.deps.Config
	bc := cfg.Governor.Bob
	// Only drop the pointer if it names the file we just removed; an operator
	// who pointed api_key_file at their own path keeps that setting. The label
	// describes the key we just cleared, so drop it in the same case — leaving
	// a stale "Team inference key" beside a now-empty slot would mislead.
	if bc.APIKeyFile == writableBobKeyFile {
		bc.APIKeyFile = ""
		bc.KeyName = ""
	}
	cfg.Governor.Bob = bc

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after bob api key clear", "error", err)
	}
	s.logger.Info("bob api key cleared", "api_key_file", writableBobKeyFile, "file_removed", removed)
	s.auditFromRequest(r, "config_governor_bob_key", auditDetail("section", "bob", "action", "clear"), "")
	s.refreshAndPersist()

	// Re-resolve: an admin-managed Secret/env key may still supply one.
	remaining := cfg.Governor.Bob.ResolveAPIKeySource()
	jsonResponse(w, map[string]interface{}{
		"ok":         true,
		"configured": remaining != "",
		"source":     remaining,
	})
}

func (s *Server) handleGovernorAddAgent(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Name    string `json:"name"`
		Backend string `json:"backend"`
		Model   string `json:"model"`
	}
	if err := decodeBody(r, &body); err != nil || body.Name == "" {
		jsonError(w, "name is required", http.StatusBadRequest)
		return
	}

	body.Name = sanitizeString(body.Name)
	body.Backend = sanitizeString(body.Backend)
	body.Model = sanitizeString(body.Model)

	if body.Name == "" {
		jsonError(w, "name is required", http.StatusBadRequest)
		return
	}
	if strings.ContainsAny(body.Name, " ./\\") || !kickTemplatePattern.MatchString(body.Name+".md") {
		jsonError(w, "name must contain only alphanumeric characters, hyphens, and underscores", http.StatusBadRequest)
		return
	}
	const maxAgentNameLen = 64
	if len(body.Name) > maxAgentNameLen {
		jsonError(w, fmt.Sprintf("name must be at most %d characters", maxAgentNameLen), http.StatusBadRequest)
		return
	}

	if err := config.ValidateAgentNameNotReserved(body.Name); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if _, exists := s.deps.Config.Agents[body.Name]; exists {
		jsonError(w, "agent already exists", http.StatusConflict)
		return
	}

	backendPicked := body.Backend != ""
	if !backendPicked {
		body.Backend = "claude"
	}
	// Reject an unsupported backend before the agent is created, rather than
	// creating an agent that can never launch.
	if err := s.deps.Config.Governor.ValidateBackend(body.Backend); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// And a model id its CLI is certain to refuse (model_id_check.go).
	if err := malformedModelIDError(body.Backend, body.Model); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}

	agentCfg := config.AgentConfig{
		Backend: body.Backend,
		Model:   body.Model,
		Enabled: true,
	}
	// A backend the operator named is their pick, like every other dashboard
	// backend write: the pack apply on each restart must not move it, and it
	// counts when the pack decides which gateway the hive is on (#14678).
	if backendPicked {
		agentCfg.BackendOwner = config.FieldOwnerOperator
	}
	if body.Model != "" {
		agentCfg.ModelOwner = config.FieldOwnerOperator
	}
	// The Quorum pod mode's gate (#27251), before anything changes.
	if err := s.deps.Config.ValidateQuorumPodAgent(body.Name, agentCfg); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	// An explicit re-add is the operator changing their mind, and it is the
	// only signal that lifts a deletion tombstone. Without this the agent
	// would be added now and pruned again by the next config reload.
	if s.deps.Config.ClearAgentRemoved(body.Name) {
		s.logger.Info("agent deletion tombstone lifted by explicit re-add", "agent", body.Name)
	}
	s.deps.Config.Agents[body.Name] = agentCfg
	s.deps.AgentMgr.AddAgent(body.Name, agentCfg)
	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config", "error", err)
	}

	s.auditFromRequest(r, "add_agent", auditDetail("backend", body.Backend, "model", body.Model), body.Name)
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "added", "agent": body.Name})
}

func (s *Server) handleGovernorRemoveAgent(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	name := r.PathValue("name")
	if _, ok := s.deps.Config.Agents[name]; !ok {
		jsonError(w, "agent not found", http.StatusNotFound)
		return
	}

	delete(s.deps.Config.Agents, name)
	s.deps.AgentMgr.RemoveAgent(name)

	// Tombstone the name BEFORE saving. Deleting from the in-memory map and
	// re-saving the overlay was all this handler used to do, and it did not
	// stick for two independent reasons:
	//
	//  1. /data/agent-configs/<name>.yaml was left on disk, and Load()'s
	//     MergeAgentOverrides UNIONS that directory over the config — so the
	//     next config reload (fsnotify; measured at ~36s after the delete on a
	//     live hive) re-materialized the agent. That is the reported
	//     "readded themselves a minute or so later".
	//  2. Even with the file gone, ApplyPack — which runs on every restart —
	//     re-created any pack agent missing from the roster.
	//
	// The tombstone closes both: MergeAgentOverrides skips and prunes it, and
	// ApplyPack refuses to re-create it.
	tombstoned := s.deps.Config.MarkAgentRemoved(name)
	overlayExisted, overlayDeleted := s.removeAgentOverlayFile(name)

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after agent removal", "error", err)
	}
	s.auditFromRequest(r, "remove_agent", "", name)
	s.refreshAndPersist()
	s.logger.Info("agent removed and tombstoned", "agent", name,
		"note", "will not be re-created by an ACMM pack apply until explicitly re-added")
	// One greppable audit line for the whole removal action: whether the
	// tombstone was newly written, whether a stale per-agent overlay file was
	// present and whether it was deleted, and the resulting tombstone set so a
	// grep by agent name tells the story of a non-sticking removal report
	// (#2439) without exec'ing into the pod to diff config files.
	s.logger.Info("audit: agent removed via dashboard",
		"hive_id", s.deps.Config.HiveID,
		"agent", name,
		"tombstoned", tombstoned,
		"overlay_file_existed", overlayExisted,
		"overlay_file_deleted", overlayDeleted,
		"removed_agents", s.deps.Config.RemovedAgents,
	)
	jsonResponse(w, agentDeletionResponse("removed", name, packLevelsDefining(name)))
}

// removeAgentOverlayFile deletes /data/agent-configs/<name>.yaml. A leftover
// overlay file is re-merged by every config load, which is one of the two ways
// a deleted agent used to come back.
//
// Returns (existed, deleted) purely for the caller's audit log: existed reports
// whether a per-agent overlay file was present before the delete (the stale-file
// resurrection vector), and deleted reports whether the removal succeeded. The
// deletion behavior itself is unchanged — an error is still non-fatal because the
// tombstone already prevents the merge from resurrecting the agent.
func (s *Server) removeAgentOverlayFile(name string) (existed, deleted bool) {
	agentsDir := s.deps.Config.Data.AgentsDir
	if agentsDir == "" {
		return false, false
	}
	// Observe presence before deleting so the audit log can distinguish
	// "no stale file" from "stale file removed". Stat errors other than
	// not-exist leave existed false — we only claim a file was present when
	// we positively saw one.
	overlayPath := filepath.Join(agentsDir, name+".yaml")
	if _, statErr := os.Stat(overlayPath); statErr == nil {
		existed = true
	}
	if err := config.RemoveAgentFile(agentsDir, name); err != nil {
		// Not fatal: the tombstone already prevents the merge from
		// resurrecting the agent. Log it at WARN so a stale file — the
		// resurrection vector for #2439 — is loud and greppable with its path.
		s.logger.Warn("failed to remove agent overlay file after delete (tombstone still applies)",
			"hive_id", s.deps.Config.HiveID, "agent", name, "path", overlayPath, "error", err)
		return existed, false
	}
	return existed, existed
}

// packLevelsDefining returns the ACMM levels whose pack defines this agent, so
// the delete response can tell the operator up front that the level's pack
// would otherwise have re-added it. Legibility is the point: silently undoing
// the operator's action a minute later is what turned this into a bug report
// instead of a question.
func packLevelsDefining(name string) []int {
	var levels []int
	for _, pack := range config.ACMMPacks() {
		for _, pa := range pack.Agents {
			if pa.Name == name {
				levels = append(levels, pack.Level)
				break
			}
		}
	}
	return levels
}

// agentDeletionResponse builds the delete response, including an explicit
// human-readable note when the agent is part of an ACMM pack.
func agentDeletionResponse(status, name string, packLevels []int) map[string]any {
	resp := map[string]any{"ok": true, "status": status, "agent": name, "tombstoned": true}
	if len(packLevels) == 0 {
		resp["note"] = "This agent is not part of any ACMM pack; it will stay deleted."
		return resp
	}
	parts := make([]string, 0, len(packLevels))
	for _, level := range packLevels {
		parts = append(parts, strconv.Itoa(level))
	}
	resp["packLevels"] = packLevels
	resp["note"] = fmt.Sprintf(
		"%s is defined by the ACMM pack for level %s. It has been recorded as deliberately deleted, so no restart or level change will bring it back. Re-add it from the Governor grid if you change your mind.",
		name, strings.Join(parts, ", "))
	return resp
}

// validateKickListCap bounds an operator-supplied kick-list cap. Zero is
// accepted and means "unset — use the default"; it deliberately does NOT mean
// unlimited, because an uncapped list is exactly the bug these settings exist
// to prevent (hivecommons/hive#7368).
func validateKickListCap(v int, label string) error {
	// 0 is the operator's explicit "unlimited" and is always accepted; the
	// Min/Max bounds only constrain a real cap.
	if v == 0 {
		return nil
	}
	if v < config.MinKickListCap || v > config.MaxKickListCap {
		return fmt.Errorf("%s must be between %d and %d (or 0 for unlimited)",
			label, config.MinKickListCap, config.MaxKickListCap)
	}
	return nil
}

func (s *Server) handleGovernorRepos(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}

	var body struct {
		Repos                     []string         `json:"repos"`
		PrimaryRepo               *string          `json:"primaryRepo,omitempty"`
		SelfAuthorizationHold     *bool            `json:"selfAuthorizationHold,omitempty"`
		RepoSelfAuthorizationHold map[string]*bool `json:"repoSelfAuthorizationHold,omitempty"`
		// #9665 reporter-trust merge hold, same shape as the #5117 pair.
		ReporterTrustHold     *bool            `json:"reporterTrustHold,omitempty"`
		RepoReporterTrustHold map[string]*bool `json:"repoReporterTrustHold,omitempty"`
		// hivecommons/hive#11313 label-driven approval: the per-repo opt-in
		// (with optional approval-label override) and the project-wide trust
		// knobs. Pointer-typed so absent keys mean "unchanged".
		RepoLabelDriven     map[string]*labelDrivenRepoBody `json:"repoLabelDriven,omitempty"`
		LabelDrivenApproval *labelDrivenApprovalBody        `json:"labelDrivenApproval,omitempty"`
		// hivecommons/hive#23935 per-repo clanker-requested overrides. A nil
		// map value (JSON null) clears every override for that repository.
		RepoClankerRequested map[string]*clankerRepoBody `json:"repoClankerRequested,omitempty"`
		// hivecommons/hive#15335 current-base gate per-repo override:
		// true → auto_merge.require_current_base, false →
		// auto_merge.skip_current_base, null → inherit (removed from both).
		RepoCurrentBase map[string]*bool `json:"repoCurrentBase,omitempty"`
		// Kick-list caps. POINTER-typed so an absent key means "unchanged":
		// the Repos tab sends only the fields the operator actually touched,
		// and editing a repo must not reset the caps (or vice versa).
		MaxIssuesPerKick *int `json:"maxIssuesPerKick,omitempty"`
		MaxPRsPerKick    *int `json:"maxPRsPerKick,omitempty"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// A cap-only save carries no repos and no primary, which is legitimate, so
	// the "nothing supplied" guard must only fire when the request would change
	// nothing at all.
	capsOnly := body.MaxIssuesPerKick != nil || body.MaxPRsPerKick != nil
	holdOnly := body.ReporterTrustHold != nil || body.RepoReporterTrustHold != nil || body.RepoLabelDriven != nil || body.LabelDrivenApproval != nil || body.RepoCurrentBase != nil || body.RepoClankerRequested != nil
	if len(body.Repos) == 0 && body.PrimaryRepo == nil && body.SelfAuthorizationHold == nil && body.RepoSelfAuthorizationHold == nil && !capsOnly && !holdOnly {
		jsonError(w, "at least one repo is required", http.StatusBadRequest)
		return
	}

	// Validated BEFORE any mutation so a rejected cap cannot leave a
	// half-applied config behind.
	if body.MaxIssuesPerKick != nil {
		if err := validateKickListCap(*body.MaxIssuesPerKick, "max issues per kick"); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.MaxPRsPerKick != nil {
		if err := validateKickListCap(*body.MaxPRsPerKick, "max PRs per kick"); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	// Validate every clanker-requested override before any mutation, so a
	// rejected entry cannot leave a half-applied config behind.
	clankerSettings := make(map[string]*config.ClankerRepoSetting, len(body.RepoClankerRequested))
	for repo, b := range body.RepoClankerRequested {
		setting, ok := b.setting(repo)
		if !ok {
			jsonError(w, fmt.Sprintf("invalid clanker-requested settings for %s", repo), http.StatusBadRequest)
			return
		}
		clankerSettings[repo] = setting
	}
	org := s.deps.Config.Project.Org

	// Single-host-per-spoke (defence in depth; the Repos tab also checks this
	// client-side so it fails fast). Every repo the user submits must live on
	// this hive's forge — mixing github.com and a GHE instance silently breaks
	// App auth for half the repos. Check the raw pasted values BEFORE the loop
	// below strips the host off each one. hiveForgeHost() is this hive's own
	// GitHub host (github.com or the GHE hostname), the same value the dashboard
	// derives from github_base_url.
	// Snapshot so a validation failure AFTER we mutate the in-memory config can
	// restore it — the "always exactly one default" guard below runs once the
	// final repos+primary are known, and a reject must not leave a half-applied
	// config in memory (which would then be persisted on the next unrelated save).
	prevOrg := s.deps.Config.Project.Org
	prevRepos := append([]string(nil), s.deps.Config.Project.Repos...)
	prevPrimary := s.deps.Config.Project.PrimaryRepo
	prevBaseURL := s.deps.Config.GitHub.BaseURL
	prevAPIURL := s.deps.Config.GitHub.APIURL
	prevSelfAuthHold := s.deps.Config.GitHub.SelfAuthorizationHold
	prevReporterTrustHold := s.deps.Config.GitHub.ReporterTrustHold
	prevProject := s.deps.Config.Project
	prevProject.Repos = append([]string(nil), prevProject.Repos...)
	prevProject.RepoPolicies = cloneGovernorRepoPolicies(prevProject.RepoPolicies)
	prevProject.LabelDrivenApprovalLabels = append([]string(nil), prevProject.LabelDrivenApprovalLabels...)
	prevProject.LabelDrivenTrustedBots = append([]string(nil), prevProject.LabelDrivenTrustedBots...)
	prevUpstreamWatch := cloneGovernorUpstreamWatch(s.deps.Config.UpstreamWatch)
	prevAutoMerge := s.deps.Config.AutoMerge
	prevAutoMerge.RequireCurrentBase = append([]string(nil), prevAutoMerge.RequireCurrentBase...)
	prevAutoMerge.SkipCurrentBase = append([]string(nil), prevAutoMerge.SkipCurrentBase...)
	prevKickLimits := s.deps.Config.Governor.KickLimits
	rollback := func() {
		s.deps.Config.SetProjectOrg(prevOrg)
		s.deps.Config.Project = prevProject
		s.deps.Config.UpstreamWatch = prevUpstreamWatch
		s.deps.Config.AutoMerge = prevAutoMerge
		s.deps.Config.Governor.KickLimits = prevKickLimits
		s.deps.Config.GitHub.BaseURL = prevBaseURL
		s.deps.Config.GitHub.APIURL = prevAPIURL
		s.deps.Config.UpdateGitHubLive(func(g *config.GitHubConfig) { g.SelfAuthorizationHold = prevSelfAuthHold })
		s.deps.Config.GitHub.ReporterTrustHold = prevReporterTrustHold
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetOrg(prevOrg)
			s.deps.GHClient.SetRepos(prevRepos)
		}
	}

	spokeHost := s.hiveForgeHost()
	validateRepos := prevRepos
	if len(body.Repos) > 0 {
		validateRepos = body.Repos
	}
	validatePrimary := prevPrimary
	if body.PrimaryRepo != nil {
		validatePrimary = *body.PrimaryRepo
	}
	adoptOrg := org
	if nextOrg, errMsg := governorReposAdoptOrg(org, validateRepos, validatePrimary, spokeHost); errMsg != "" {
		jsonError(w, errMsg, http.StatusBadRequest)
		return
	} else if nextOrg != "" {
		adoptOrg = nextOrg
	}
	validateRepos = normalizeGovernorRepoRefs(adoptOrg, validateRepos)
	validatePrimary = normalizeGovernorRepoRef(adoptOrg, validatePrimary)
	if issue := config.ValidateProjectRepoTargets(adoptOrg, validateRepos, validatePrimary, spokeHost); issue != nil {
		jsonError(w, issue.Message, http.StatusBadRequest)
		return
	}
	if adoptOrg != org {
		s.logger.Info("project org changed from repo paste", "from", org, "to", adoptOrg)
		org = adoptOrg
		s.deps.Config.SetProjectOrg(adoptOrg)
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetOrg(adoptOrg)
		}
	}
	// Feed the normalized values back into the body so the persistence code
	// below stores bare names even when its own url-parse branch does not fire.
	if len(body.Repos) > 0 {
		body.Repos = validateRepos
	}
	if body.PrimaryRepo != nil {
		body.PrimaryRepo = &validatePrimary
	}

	if len(body.Repos) > 0 {
		stripped := make([]string, 0, len(body.Repos))
		for _, repo := range body.Repos {
			repo = sanitizeString(repo)
			if repo == "" || strings.Contains(repo, "..") || strings.ContainsAny(repo, "<>\"';&|") {
				rollback()
				jsonError(w, fmt.Sprintf("invalid repo name: %s", repo), http.StatusBadRequest)
				return
			}
			if parsed, err := url.Parse(repo); err == nil && parsed.Scheme != "" && parsed.Host != "" {
				parts := strings.SplitN(strings.TrimPrefix(parsed.Path, "/"), "/", 3)
				if len(parts) >= 2 {
					if parts[0] != "" {
						org = parts[0]
						s.deps.Config.SetProjectOrg(org)
					}
					repo = parts[1]
					if parsed.Host != "github.com" {
						s.deps.Config.GitHub.BaseURL = parsed.Scheme + "://" + parsed.Host
						s.deps.Config.GitHub.APIURL = parsed.Scheme + "://" + parsed.Host + "/api/v3"
					}
				}
			}
			if org != "" && strings.HasPrefix(repo, org+"/") {
				stripped = append(stripped, strings.TrimPrefix(repo, org+"/"))
			} else {
				stripped = append(stripped, repo)
			}
		}
		s.deps.Config.Project.Repos = stripped
		if s.deps.GHClient != nil {
			s.deps.GHClient.SetRepos(stripped)
		}
	}

	var primaryRepoChanged bool
	var primaryRepoForReset string
	if body.PrimaryRepo != nil {
		newPrimary := sanitizeString(*body.PrimaryRepo)
		if parsed, err := url.Parse(newPrimary); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			parts := strings.SplitN(strings.TrimPrefix(parsed.Path, "/"), "/", 3)
			if len(parts) >= 2 {
				newPrimary = parts[1]
			}
		}
		if org != "" && strings.HasPrefix(newPrimary, org+"/") {
			newPrimary = strings.TrimPrefix(newPrimary, org+"/")
		}
		oldPrimary := s.deps.Config.Project.PrimaryRepo
		s.deps.Config.Project.PrimaryRepo = newPrimary
		if newPrimary != oldPrimary {
			primaryRepoChanged = true
			primaryRepoForReset = newPrimary
			s.logger.Info("primary repo changed", "from", oldPrimary, "to", newPrimary)
		}
	}

	// Always exactly one default: a hive with repos must name a primary_repo that
	// is one of them — that is the repo the advisory issue is maintained in. The
	// Repos tab disables Save until a star is chosen, but enforce it server-side
	// too so no client (or a stale one) can persist repos with no default. Reject
	// and restore the pre-mutation config so the in-memory state stays coherent.
	if final := s.deps.Config.Project.Repos; len(final) > 0 {
		primary := s.deps.Config.Project.PrimaryRepo
		inList := false
		for _, r := range final {
			if r == primary {
				inList = true
				break
			}
		}
		if primary == "" || !inList {
			rollback()
			jsonError(w, "set a default repo before saving — one of the monitored repos must be marked as the default (the repo where the advisory issue is maintained)", http.StatusBadRequest)
			return
		}
	}
	if s.deps.Config.Project.Org != prevOrg {
		s.deps.Config.ClearRepoPolicies()
		s.deps.Config.ClearUpstreamWatchRepos()
	} else if len(body.Repos) > 0 {
		s.deps.Config.PruneRepoPoliciesToWatched()
		// A removed repo must leave upstream_watch too, or the next load
		// rejects the persisted config (hivecommons/hive#11211).
		s.deps.Config.PruneUpstreamWatchToWatched()
	}
	if body.SelfAuthorizationHold != nil {
		v := *body.SelfAuthorizationHold
		s.deps.Config.UpdateGitHubLive(func(g *config.GitHubConfig) { g.SelfAuthorizationHold = &v })
	}
	if body.RepoSelfAuthorizationHold != nil {
		s.deps.Config.SetSelfAuthorizationHoldForRepos(body.RepoSelfAuthorizationHold)
	}
	if body.ReporterTrustHold != nil {
		v := *body.ReporterTrustHold
		s.deps.Config.GitHub.ReporterTrustHold = &v
	}
	if body.RepoReporterTrustHold != nil {
		s.deps.Config.SetReporterTrustHoldForRepos(body.RepoReporterTrustHold)
	}
	if body.RepoLabelDriven != nil {
		s.deps.Config.SetLabelDrivenForRepos(labelDrivenRepoSettings(body.RepoLabelDriven))
	}
	if body.RepoClankerRequested != nil {
		s.deps.Config.SetClankerRequestedForRepos(clankerSettings)
	}
	if body.LabelDrivenApproval != nil {
		body.LabelDrivenApproval.applyTo(s.deps.Config)
	}
	for repo, value := range body.RepoCurrentBase {
		// The auto_merge lists hold owner/repo; the Repos tab may send a bare
		// name for a repo of this hive's org.
		full := strings.TrimSpace(repo)
		if full != "" && !strings.Contains(full, "/") && strings.TrimSpace(s.deps.Config.Project.Org) != "" {
			full = strings.TrimSpace(s.deps.Config.Project.Org) + "/" + full
		}
		s.deps.Config.AutoMerge.SetCurrentBaseOverride(full, value)
	}
	s.deps.Config.PruneRepoPoliciesToWatched()

	// Applied after the repo guards (which roll back on failure) so a rejected
	// repo change cannot persist a cap edit that arrived in the same request.
	//
	// The config fields are pointers so "absent" stays distinct from an
	// explicit 0 (unlimited); copy the value rather than aliasing the request
	// body, which goes out of scope with the request.
	if body.MaxIssuesPerKick != nil {
		v := *body.MaxIssuesPerKick
		s.deps.Config.Governor.KickLimits.MaxIssues = &v
	}
	if body.MaxPRsPerKick != nil {
		v := *body.MaxPRsPerKick
		s.deps.Config.Governor.KickLimits.MaxPRs = &v
	}

	if status, err := s.saveConfigStrict(); err != nil {
		rollback()
		s.logger.Error("failed to persist config", "error", err)
		jsonError(w, err.Error(), status)
		return
	}
	if primaryRepoChanged && s.deps.AdvisoryResetFunc != nil {
		go s.deps.AdvisoryResetFunc(primaryRepoForReset)
	}
	if s.deps.EnumerateFunc != nil {
		go s.deps.EnumerateFunc()
	}
	reposDetail := auditDetail("section", "repos")
	if body.RepoClankerRequested != nil {
		s.reconcileClankerModeEntries()
		reposDetail = auditDetail("section", "repos", "clanker",
			clankerBeforeAfterAudit(clankerRepoSnapshot(prevProject.RepoPolicies), clankerRepoSnapshot(s.deps.Config.Project.RepoPolicies)))
	}
	s.auditFromRequest(r, "config_governor_repos", reposDetail, "")
	s.refreshAndPersist()
	okResponse(w, map[string]string{"status": "updated"})
}

func cloneGovernorRepoPolicies(in []config.RepoPolicy) []config.RepoPolicy {
	out := append([]config.RepoPolicy(nil), in...)
	for i := range out {
		out[i].LabelDrivenApprovalLabels = append([]string(nil), out[i].LabelDrivenApprovalLabels...)
		out[i].LabelDrivenSupersedeParkActors = append([]string(nil), out[i].LabelDrivenSupersedeParkActors...)
		out[i].CompanionRepos = append([]string(nil), out[i].CompanionRepos...)
		out[i].SentinelSensitivePaths = append([]string(nil), out[i].SentinelSensitivePaths...)
		out[i].ClankerRequestedApprovedUsers = append([]config.ClankerApprovedUser(nil), out[i].ClankerRequestedApprovedUsers...)
		if out[i].ClankerRequestedApprovedTiers != nil {
			tiers := append([]string{}, (*out[i].ClankerRequestedApprovedTiers)...)
			out[i].ClankerRequestedApprovedTiers = &tiers
		}
		if out[i].ClankerRequestedAction != nil {
			v := *out[i].ClankerRequestedAction
			out[i].ClankerRequestedAction = &v
		}
		if out[i].ClankerRequestedCloseMessage != nil {
			v := *out[i].ClankerRequestedCloseMessage
			out[i].ClankerRequestedCloseMessage = &v
		}
		if out[i].ClankerRequestedParkMessage != nil {
			v := *out[i].ClankerRequestedParkMessage
			out[i].ClankerRequestedParkMessage = &v
		}
	}
	return out
}

func cloneGovernorUpstreamWatch(in config.UpstreamWatchConfig) config.UpstreamWatchConfig {
	if in.Repos == nil {
		return in
	}
	out := in
	out.Repos = make(map[string]config.UpstreamWatchRepo, len(in.Repos))
	for key, repo := range in.Repos {
		repo.Sources = append([]string(nil), repo.Sources...)
		repo.PRLabels = append([]string(nil), repo.PRLabels...)
		repo.ExcludePaths = append([]string(nil), repo.ExcludePaths...)
		out.Repos[key] = repo
	}
	return out
}

type parsedGovernorRepoRef struct {
	Owner string
	Name  string
	Host  string
	OK    bool
}

func parseGovernorRepoRef(ref string) parsedGovernorRepoRef {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return parsedGovernorRepoRef{}
	}
	if parsed, err := url.Parse(trimmed); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		parts := strings.SplitN(strings.TrimPrefix(parsed.Path, "/"), "/", 3)
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			return parsedGovernorRepoRef{Owner: parts[0], Name: parts[1], Host: strings.ToLower(parsed.Host), OK: true}
		}
		return parsedGovernorRepoRef{Host: strings.ToLower(parsed.Host)}
	}
	stripped := strings.Trim(trimmed, "/")
	parts := strings.Split(stripped, "/")
	if len(parts) >= 3 && strings.Contains(parts[0], ".") && parts[1] != "" && parts[2] != "" {
		return parsedGovernorRepoRef{Owner: parts[1], Name: parts[2], Host: strings.ToLower(parts[0]), OK: true}
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" && !strings.Contains(parts[0], ".") {
		return parsedGovernorRepoRef{Owner: parts[0], Name: parts[1], OK: true}
	}
	return parsedGovernorRepoRef{}
}

func governorReposAdoptOrg(currentOrg string, repos []string, primary, spokeHost string) (string, string) {
	adoptOrg := strings.TrimSpace(currentOrg)
	refs := append([]string{}, repos...)
	if strings.TrimSpace(primary) != "" {
		refs = append(refs, primary)
	}
	for _, ref := range refs {
		parsed := parseGovernorRepoRef(ref)
		if parsed.Host != "" && !sameForgeHost(parsed.Host, spokeHost) {
			return "", fmt.Sprintf("repo %q is on %s but this hive is on %s — a hive's repos must all be on one GitHub host. Remove the mismatched repo or use a repo on %s.", strings.TrimSpace(ref), parsed.Host, spokeHost, spokeHost)
		}
		if !parsed.OK || parsed.Owner == "" || strings.EqualFold(parsed.Owner, currentOrg) {
			continue
		}
		if adoptOrg != "" && !strings.EqualFold(adoptOrg, currentOrg) && !strings.EqualFold(adoptOrg, parsed.Owner) {
			return "", fmt.Sprintf("repos name multiple GitHub orgs (%s and %s). A hive can monitor one org at a time; submit repos from a single destination org to migrate.", adoptOrg, parsed.Owner)
		}
		adoptOrg = parsed.Owner
	}
	return adoptOrg, ""
}

func normalizeGovernorRepoRefs(org string, repos []string) []string {
	if len(repos) == 0 {
		return repos
	}
	out := make([]string, len(repos))
	for i, repo := range repos {
		out[i] = normalizeGovernorRepoRef(org, repo)
	}
	return out
}

func normalizeGovernorRepoRef(org, ref string) string {
	parsed := parseGovernorRepoRef(ref)
	if parsed.OK && parsed.Name != "" && (parsed.Owner == "" || strings.EqualFold(parsed.Owner, org)) {
		return parsed.Name
	}
	normalized, _ := config.NormalizeRepoForOrg(org, ref)
	return normalized
}

func (s *Server) hiveForgeHost() string {
	if s.deps != nil && s.deps.Config != nil {
		return s.deps.Config.GitHub.HostLabel()
	}
	return "github.com"
}

// repoRefHostLabel extracts the GitHub host a repo string was pasted with, or ""
// when none was given (a bare "repo" or "owner/repo", which by definition belongs
// to the hive's own forge). Mirrors hub.repoRefHost: a full URL or a leading
// dotted segment ("github.ibm.com/org/repo") names an explicit host. Returned
// lowercased for case-insensitive comparison in sameForgeHost.
func repoRefHostLabel(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.Trim(s, "/")
	if s == "" {
		return ""
	}
	parts := strings.Split(s, "/")
	if len(parts) > 1 && strings.Contains(parts[0], ".") {
		return strings.ToLower(parts[0])
	}
	return ""
}

// sameForgeHost reports whether two host labels refer to the same GitHub. Both
// "" and "github.com" mean public GitHub; a GHE host equals only itself.
// Case-insensitive. Mirrors hub.sameGitHubHost so the dashboard's single-host
// rule matches the hub's request/assign validation exactly.
func sameForgeHost(a, b string) bool {
	norm := func(h string) string {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" || h == "github.com" {
			return "github.com"
		}
		return h
	}
	return norm(a) == norm(b)
}

func configuredProjectOrgForGitHubApp(cfg *config.Config, logger *slog.Logger) string {
	if cfg == nil {
		return ""
	}
	org := strings.TrimSpace(cfg.Project.Org)
	if org == "" {
		return ""
	}
	forgeHost := strings.TrimSpace(cfg.GitHub.HostLabel())
	if forgeHost == "" {
		forgeHost = "github.com"
	}
	if !strings.Contains(org, ".") || !sameForgeHost(org, forgeHost) {
		return org
	}

	primary := strings.TrimSpace(cfg.Project.PrimaryRepo)
	if primary == "" && len(cfg.Project.Repos) > 0 {
		primary = strings.TrimSpace(cfg.Project.Repos[0])
	}
	derived := firstRepoPathSegment(primary)
	if derived == "" || strings.EqualFold(derived, org) {
		return org
	}
	if logger != nil {
		logger.Warn("project org is configured as the GitHub forge host; deriving GitHub App organization from primary repo",
			"configured_org", org, "derived_org", derived, "primary_repo", primary, "forge_host", forgeHost)
	}
	return derived
}

func firstRepoPathSegment(ref string) string {
	ref = strings.TrimSpace(ref)
	ref = strings.TrimPrefix(ref, "https://")
	ref = strings.TrimPrefix(ref, "http://")
	ref = strings.Trim(ref, "/")
	if ref == "" {
		return ""
	}
	parts := strings.Split(ref, "/")
	if len(parts) > 1 && strings.Contains(parts[0], ".") {
		parts = parts[1:]
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimSpace(parts[0])
}

// handleGovernorRepoCheckAccess verifies that this hive's GitHub App can access
// a repo the operator is about to add, and — when it cannot — returns the
// per-forge App install/authorize URL so the Repos tab can guide the user to
// grant access before the repo is finally accepted (requirement #3).
func (s *Server) handleGovernorRepoCheckAccess(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo string `json:"repo"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}
	ref := sanitizeString(body.Repo)
	if ref == "" {
		jsonError(w, "repo is required", http.StatusBadRequest)
		return
	}
	// Single-host guard here too: an added repo on a different forge is rejected
	// before we even probe access, with the same message as the save path.
	spokeHost := s.hiveForgeHost()
	if h := repoRefHostLabel(ref); h != "" && !sameForgeHost(h, spokeHost) {
		jsonError(w, fmt.Sprintf("repo %q is on %s but this hive is on %s — a hive's repos must all be on one GitHub host.", ref, h, spokeHost), http.StatusBadRequest)
		return
	}
	// Resolve the org the repo lives in. The paste may be "org/repo", a bare
	// "repo" (org is the hive's configured org), or a full URL. Strip any host
	// and pull the org segment when present.
	org := s.deps.Config.Project.Org
	stripped := ref
	stripped = strings.TrimPrefix(stripped, "https://")
	stripped = strings.TrimPrefix(stripped, "http://")
	stripped = strings.Trim(stripped, "/")
	parts := strings.Split(stripped, "/")
	// Drop a leading host segment ("github.ibm.com/org/repo" -> "org/repo").
	if len(parts) > 1 && strings.Contains(parts[0], ".") {
		parts = parts[1:]
	}
	if len(parts) >= 2 && parts[0] != "" {
		org = parts[0]
	}
	if org == "" {
		jsonError(w, "cannot determine the org for this repo — use org/repo format", http.StatusBadRequest)
		return
	}
	if len(parts) == 1 {
		parts = []string{org, parts[0]}
	}
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		jsonError(w, "cannot determine the repository — use org/repo format", http.StatusBadRequest)
		return
	}
	repo := strings.TrimSuffix(parts[1], ".git")
	if repo == "" {
		jsonError(w, "cannot determine the repository — use org/repo format", http.StatusBadRequest)
		return
	}

	// An App-less hive (advisory-only, no private key) cannot and need not probe
	// installation access: it never writes. Treat it as "no access check needed"
	// so the add proceeds — the single-host guard above already ran.
	if s.deps.GHAppAuth == nil || !s.deps.GHAppAuth.HasKey() {
		okResponse(w, map[string]string{"status": "no-app"})
		return
	}

	ctx := s.deps.Ctx
	if ctx == nil {
		ctx = r.Context()
	}
	installationID, err := s.deps.GHAppAuth.DiscoverInstallationID(ctx, org)
	if err != nil {
		if !errors.Is(err, github.ErrNoInstallationForOrg) {
			s.logger.Warn("repo add: installation discovery failed", "org", org, "error", err)
			jsonError(w, "could not check GitHub App installation access; please retry", http.StatusServiceUnavailable)
			return
		}
		installURL := ""
		if s.deps.Config != nil {
			installURL = s.deps.Config.GitHub.AppInstallURL()
		}
		s.SetPendingGitHubAppInstall()
		s.logger.Info("repo add blocked: app not installed on org", "org", org, "repo", ref, "error", err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":           false,
			"needsInstall": true,
			"org":          org,
			"installUrl":   installURL,
			"error":        fmt.Sprintf("the Hive GitHub App is not installed on %q, so it cannot read or write %s. Install/authorize the App for %q, then re-check.", org, ref, org),
		})
		return
	}
	coverage, err := s.deps.GHAppAuth.InstallationCoverageForID(ctx, installationID)
	if err != nil {
		s.logger.Warn("repo add: installation repository coverage failed", "org", org, "repo", repo, "error", err)
		jsonError(w, "could not check GitHub App repository access; please retry", http.StatusServiceUnavailable)
		return
	}
	if _, found := coverage.Repos[strings.ToLower(org+"/"+repo)]; !found {
		if coverage.Truncated {
			covered, err := s.deps.GHAppAuth.RepositoryCoveredByInstallation(ctx, installationID, org, repo)
			if err != nil {
				s.logger.Warn("repo add: repository installation probe failed", "org", org, "repo", repo, "error", err)
				jsonError(w, "could not check GitHub App repository access; please retry", http.StatusServiceUnavailable)
				return
			}
			if covered {
				okResponse(w, map[string]string{"status": "ok", "org": org})
				return
			}
		}
		installURL := (github.AppAuthDiagnosis{
			ExpectedAccount: org,
			InstallationID:  installationID,
			APIURL:          s.deps.Config.GitHub.ResolvedAPIURL(),
		}).InstallationSettingsURL()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"ok":           false,
			"needsInstall": true,
			"org":          org,
			"installUrl":   installURL,
			"error":        fmt.Sprintf("the Hive GitHub App installation cannot access %s/%s. Add the repository to the installation's repository access, then re-check.", org, repo),
		})
		return
	}
	okResponse(w, map[string]string{"status": "ok", "org": org})
}

// dashboardURLOwner names who may change hub.dashboard_url (#7451).
func dashboardURLOwner(hubOwned bool) string {
	if hubOwned {
		return "hub"
	}
	return "spoke"
}

// normalizeAssociations upper-cases and de-duplicates a trusted-association
// list from the dashboard, dropping blanks. Validation of the names happens
// in config.ValidateReporterTrust.
func normalizeAssociations(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, a := range in {
		a = strings.ToUpper(strings.TrimSpace(a))
		if a == "" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

// trimNonEmpty trims each entry and drops blanks, preserving order.
func trimNonEmpty(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// formatStageDwell renders governor.labels.stage.dwell as "slug=dur, ..." in
// stable order for the Settings field.
func formatStageDwell(dwell map[string]string) string {
	if len(dwell) == 0 {
		return ""
	}
	keys := make([]string, 0, len(dwell))
	for k := range dwell {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+dwell[k])
	}
	return strings.Join(parts, ", ")
}

// parseStageDwell parses the Settings field back into the config map,
// validating slugs against the stage table and durations with
// time.ParseDuration. Empty input clears every override.
func parseStageDwell(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		slug, dur, ok := strings.Cut(part, "=")
		slug, dur = strings.ToLower(strings.TrimSpace(slug)), strings.TrimSpace(dur)
		if !ok || slug == "" || dur == "" {
			return nil, fmt.Errorf("stage dwell %q must be slug=duration", part)
		}
		if !config.KnownStageSlug(slug) {
			return nil, fmt.Errorf("stage dwell: unknown stage %q (known: %s)", slug, strings.Join(config.KnownStageSlugs(), ", "))
		}
		if d, err := time.ParseDuration(dur); err != nil || d < 0 {
			return nil, fmt.Errorf("stage dwell %q: invalid duration", part)
		}
		out[slug] = dur
	}
	return out, nil
}

// normalizeStageAbandonAfter validates governor.labels.stage.abandon_after
// from the Labels tab: "" or a zero duration ("0", "0s") turns the idle
// clock off and is stored as "" so the YAML stays clean; anything else must
// be a positive Go duration. A non-empty msg is the 400 to return.
func normalizeStageAbandonAfter(v *string) (string, string) {
	if v == nil {
		return "", ""
	}
	raw := strings.TrimSpace(*v)
	if raw == "" || raw == "0" {
		return "", ""
	}
	d, err := time.ParseDuration(raw)
	switch {
	case err != nil || d < 0:
		return "", "stage_abandon_after must be a Go duration such as 168h, or 0 to turn the idle clock off"
	case d == 0:
		return "", ""
	}
	return raw, ""
}

// stageAbandonTrustedBelowAfter refuses a save of either key that would
// leave abandon_after_trusted set below abandon_after: a trusted
// contributor's PR must never be flagged sooner than anyone else's. Each
// value is the one sent (normalized), else the one configured; a save of
// neither key is never refused for a hand-edited pair. A non-empty msg is
// the 400 to return.
func stageAbandonTrustedBelowAfter(stage config.StageLabelsConfig, sentAfter *string, after string, sentTrusted *string, trusted string) string {
	if sentAfter == nil && sentTrusted == nil {
		return ""
	}
	if sentAfter == nil {
		after = stage.AbandonAfter
	}
	if sentTrusted == nil {
		trusted = stage.AbandonAfterTrusted
	}
	stage.AbandonAfter, stage.AbandonAfterTrusted = after, trusted
	a := stage.EffectiveAbandonAfter()
	if tr, err := time.ParseDuration(strings.TrimSpace(trusted)); err == nil && tr > 0 && a > 0 && tr < a {
		return "stage_abandon_after_trusted (" + trusted + ") must be at least stage_abandon_after (" + after + "), or 0 to never flag a trusted contributor's PR"
	}
	return ""
}

// normalizeStagePersonDuration validates a person-PR takeover timer duration
// from the Labels tab (stage_adoption_person_after / _grace). "" is stored as
// "" (the timer's default): person_after keeps its non-zero default,
// person_grace its 24h default. An explicit zero is stored as "0" when
// keepZero is set (person_after: the knob turns the timer off, and must not
// collapse into the unset default), else as "" (person_grace). Anything else
// must be a positive Go duration. zero completes the 400 message.
func normalizeStagePersonDuration(name string, v *string, zero string, keepZero bool) (string, string) {
	if v == nil {
		return "", ""
	}
	raw := strings.TrimSpace(*v)
	if raw == "" {
		return "", ""
	}
	if raw == "0" {
		if keepZero {
			return "0", ""
		}
		return "", ""
	}
	d, err := time.ParseDuration(raw)
	switch {
	case err != nil || d < 0:
		return "", name + " must be a Go duration such as 24h, " + zero
	case d == 0:
		if keepZero {
			return "0", ""
		}
		return "", ""
	}
	return raw, ""
}
