package dashboard

import (
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// handleAutoMergeGet returns the top-level auto_merge config (AutoMergeConfig)
// so the Governor Features tab can prefill its Auto-Merge controls.
//
// OWNER-ONLY, matching the rest of the governor-config surface: this block
// gates the self-authored merge sweep, so exposing or editing it is an
// operator-level concern.
func (s *Server) handleAutoMergeGet(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	jsonResponse(w, s.autoMergeSectionResponseWithBots(s.deps.Config))
}

// autoMergeSectionResponseWithBots is autoMergeSectionResponse plus the
// bot_authors catalogue: every known bot, every bot login currently authoring
// an open PR in a governed repo (discovered from the scheduler's last
// enumeration, never a GitHub call), and whether each is trusted right now.
func (s *Server) autoMergeSectionResponseWithBots(cfg *config.Config) map[string]interface{} {
	resp := autoMergeSectionResponse(cfg)
	var discovered []string
	if s != nil && s.deps != nil && s.deps.Scheduler != nil {
		if a := s.deps.Scheduler.GetLastActionable(); a != nil {
			discovered = discoverBotAuthors(a.PRs.Items, cfg.GitHub.BotLogin())
		}
	}
	resp["bot_authors"] = botAuthorCatalogue(cfg.AutoMerge, discovered)
	// What the merge engine does with the train pull request right now, beside
	// the saved setting (stage_tracker_merge_train_mode.go).
	resp["train_pull_request_live"] = s.trainPullRequestLive(cfg.AutoMerge.TrainPullRequest.Enabled)
	return resp
}

// discoverBotAuthors returns the distinct bot logins (GitHub App identities
// end in "[bot]") authoring PRs in the snapshot, excluding the hive's own App.
func discoverBotAuthors(prs []ghpkg.PullRequest, ownLogin string) []string {
	seen := map[string]bool{}
	var out []string
	for _, pr := range prs {
		login := strings.TrimSpace(pr.Author)
		lower := strings.ToLower(login)
		if login == "" || pr.AppAuthored || !strings.HasSuffix(lower, "[bot]") {
			continue
		}
		if ownLogin != "" && strings.EqualFold(login, ownLogin) {
			continue
		}
		if seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, login)
	}
	sort.Strings(out)
	return out
}

// botAuthorCatalogue merges known, discovered, and explicitly configured bot
// logins into one list of {login, source, trusted} rows. source is "known",
// "discovered", or "custom" (configured but neither known nor currently seen).
func botAuthorCatalogue(am config.AutoMergeConfig, discovered []string) []map[string]interface{} {
	trusted := am.TrustedBotAuthorSet()
	type row struct {
		login, source string
	}
	var rows []row
	index := map[string]int{}
	add := func(login, source string) {
		lower := strings.ToLower(strings.TrimSpace(login))
		if lower == "" {
			return
		}
		if _, ok := index[lower]; ok {
			return
		}
		index[lower] = len(rows)
		rows = append(rows, row{login: strings.TrimSpace(login), source: source})
	}
	for _, b := range config.KnownBotAuthors {
		add(b, "known")
	}
	for _, b := range discovered {
		add(b, "discovered")
	}
	configured := am.TrustedBotAuthors
	if configured == nil {
		configured = config.DefaultTrustedBotAuthors
	}
	for _, b := range configured {
		add(b, "custom")
	}
	out := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		out = append(out, map[string]interface{}{
			"login":   r.login,
			"source":  r.source,
			"trusted": trusted[strings.ToLower(r.login)],
		})
	}
	return out
}

func normalizeBotLoginList(logins []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(logins))
	for _, l := range logins {
		l = strings.TrimSpace(l)
		lower := strings.ToLower(l)
		if l == "" || seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, l)
	}
	return out
}

// handleAutoMergePut updates the top-level auto_merge config. Every field is a
// pointer/nilable, so an absent key leaves that setting untouched — the same
// "only what you send is changed" contract the other governor-config writers
// use (see handleGovernorFeatures). saveConfig() persists a secret-free
// overlay to the PVC that the entrypoint merges on restart.
func (s *Server) handleAutoMergePut(w http.ResponseWriter, r *http.Request) {
	if !requireOwnerRole(w, r) {
		return
	}
	if s.deps == nil || s.deps.Config == nil {
		jsonError(w, "config unavailable", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		MergeTrain *struct {
			Enabled           *bool                 `json:"enabled"`
			MaxRebaseAttempts *int                  `json:"max_rebase_attempts"`
			Stack             *mergeTrainStackPatch `json:"stack"`
		} `json:"merge_train"`
		NativeMergeQueue *nativeQueueSettingsPatch `json:"native_merge_queue"`
		TrainPullRequest *trainPullRequestPatch    `json:"train_pull_request"`
		SelfAuthored     *bool                     `json:"self_authored"`
		MaxMerges        *int                      `json:"max_merges"`
		MinHeadAge       *string                   `json:"min_head_age"`
		RequiredChecks   []string                  `json:"required_checks"`
		// RepoRequiredChecks maps owner/repo to that repo's
		// auto_merge.repos.<repo>.required_checks override: a non-empty list
		// sets it, null removes it (the repo falls back to the global list).
		RepoRequiredChecks   map[string]*[]string `json:"repo_required_checks"`
		AllowUnprotectedBase []string             `json:"allow_unprotected_base"`
		NoCIOK               []string             `json:"no_ci_ok"`
		// TrustedBotAuthors is the FULL desired list; an empty (non-nil) list
		// disables the trusted-bot lane, absent leaves it untouched.
		TrustedBotAuthors []string `json:"trusted_bot_authors"`
		// SquashOnly, RequireCurrentBase and HumanMergePaths are the FULL
		// desired values, keyed by repos in project.repos and stored as
		// owner/repo; an empty (non-nil) value clears the setting, absent
		// leaves it untouched.
		SquashOnly         []string            `json:"squash_only"`
		RequireCurrentBase []string            `json:"require_current_base"`
		HumanMergePaths    map[string][]string `json:"human_merge_paths"`
		// HumanMergePinOnly is the FULL desired auto_merge.human_merge_pin_only
		// map, replaced whole like HumanMergePaths: an empty (non-nil) map
		// clears it, absent leaves it untouched.
		HumanMergePinOnly map[string]config.PinOnlyException `json:"human_merge_pin_only"`
		// HumanMergeOwnerApproval is the FULL desired
		// auto_merge.human_merge_owner_approval list, keyed and stored like
		// RequireCurrentBase: an empty (non-nil) list clears it, absent
		// leaves it untouched.
		HumanMergeOwnerApproval []string `json:"human_merge_owner_approval"`
		// Promotions is the FULL desired auto_merge.promotions map, replaced
		// whole like HumanMergePinOnly: an empty (non-nil) map clears it, a
		// repository with no rules is dropped, absent leaves it untouched.
		Promotions map[string][]config.PromotionRule `json:"promotions"`
		// TrustedBotSkipReview is auto_merge.trusted_bot_skip_review: the
		// review swarm's verdict is advisory on the trusted-bot lane.
		TrustedBotSkipReview *bool `json:"trusted_bot_skip_review"`
		// BotTakeoverEnabled is auto_merge.bot_takeover.enabled; flat so the
		// dialog's plain toggle can stage it.
		BotTakeoverEnabled *bool `json:"bot_takeover_enabled"`
		// DependencyBotAdoptEnabled is auto_merge.dependency_bot_adopt.enabled;
		// flat for the same reason.
		DependencyBotAdoptEnabled *bool `json:"dependency_bot_adopt_enabled"`
		// DependencyBotRedIssueEnabled is
		// auto_merge.dependency_bot_red_issue.enabled; flat for the same
		// reason.
		DependencyBotRedIssueEnabled *bool `json:"dependency_bot_red_issue_enabled"`
		// The keys of the auto_merge.ci_rerun block; flat for the same
		// reason. An empty grace string goes back to the default.
		CIRerunEnabled                  *bool   `json:"ci_rerun_enabled"`
		CIRerunMaxPerHead               *int    `json:"ci_rerun_max_per_head"`
		CIRerunRequiredCheckReportGrace *string `json:"ci_rerun_required_check_report_grace"`
		// CIRerunBeforeAsking is the block's before_asking key: the hive
		// takes a step it may take without a person instead of asking the
		// owner for it (simple_auto_action.go).
		CIRerunBeforeAsking *bool `json:"ci_rerun_before_asking"`
		// CIRerunRequestWorkflow is the block's request_workflow key: ask the
		// repository's own workflow for a re-run the App is refused.
		CIRerunRequestWorkflow *bool `json:"ci_rerun_request_workflow"`
		// RequireCurrentBaseDefault is auto_merge.require_current_base_default,
		// the Features toggle "Merge only on current base" (#15335). Per-repo
		// overrides travel on PUT /api/config/governor/repos.
		RequireCurrentBaseDefault *bool `json:"require_current_base_default"`
		TrustedAuthors            *struct {
			Enabled                 *bool    `json:"enabled"`
			Repos                   []string `json:"repos"`
			RequireRole             *string  `json:"require_role"`
			RequireGitHubPermission *bool    `json:"require_github_permission"`
			ExcludeLabels           []string `json:"exclude_labels"`
		} `json:"trusted_authors"`
		ContributorLane *struct {
			Enabled                            *bool    `json:"enabled"`
			SoakMinutes                        *int     `json:"soak_minutes"`
			RequireReviewerVerdict             *bool    `json:"require_reviewer_verdict"`
			Repos                              []string `json:"repos"`
			ExcludeLabels                      []string `json:"exclude_labels"`
			RequireTiers                       []string `json:"require_tiers"`
			RegistryTiersSufficient            *bool    `json:"registry_tiers_sufficient"`
			AutoPromotionScope                 *string  `json:"auto_promotion_scope"`
			ApproveHeldRunsForRegistryTrusted  *bool    `json:"approve_held_runs_for_registry_trusted"`
			OwnerApprovalReleasesWorkflowFence *bool    `json:"owner_approval_releases_workflow_fence"`
			WorkflowFenceScope                 *string  `json:"workflow_fence_scope"`
			// WorkflowFenceScopeRepos sets or clears single repositories'
			// project.repo_policies[].workflow_fence_scope: "all" or
			// "human_merge_paths" sets it, null clears it so the repository
			// reads workflow_fence_scope again. Repositories it does not name
			// keep their override; the hive-wide value is never changed here.
			WorkflowFenceScopeRepos map[string]*string `json:"workflow_fence_scope_repos"`
		} `json:"contributor_lane"`

		// QueueAwareBaseSync is auto_merge.queue_aware_base_sync: off,
		// shadow or enforce (hivecommons/hive#22645).
		QueueAwareBaseSync *string `json:"queue_aware_base_sync"`
	}
	if err := decodeBody(r, &body); err != nil {
		jsonError(w, "invalid body", http.StatusBadRequest)
		return
	}

	// --- validate before mutating anything ---
	if body.MergeTrain != nil && body.MergeTrain.MaxRebaseAttempts != nil && *body.MergeTrain.MaxRebaseAttempts < 0 {
		jsonError(w, "merge_train.max_rebase_attempts must be at least 0 (0 uses the default of 2)", http.StatusBadRequest)
		return
	}
	nativeQueue, err := updateNativeQueueSettings(s.deps.Config.AutoMerge.NativeMergeQueue, body.NativeMergeQueue)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	trainPullRequest, msg := s.updateTrainPullRequestSettings(body.TrainPullRequest, nativeQueue)
	if msg != "" {
		jsonError(w, msg, http.StatusBadRequest)
		return
	}
	var mergeTrainStack config.MergeTrainStackConfig
	if body.MergeTrain != nil {
		mergeTrainStack, err = updateMergeTrainStackSettings(s.deps.Config.AutoMerge.MergeTrain.Stack, body.MergeTrain.Stack)
		if err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	var queueAwareBaseSync string
	if body.QueueAwareBaseSync != nil {
		queueAwareBaseSync = strings.ToLower(strings.TrimSpace(*body.QueueAwareBaseSync))
		if err := (config.AutoMergeConfig{QueueAwareBaseSync: queueAwareBaseSync}).ValidateQueueAwareBaseSync(); err != nil || queueAwareBaseSync == "" {
			jsonError(w, "queue_aware_base_sync must be off, shadow or enforce", http.StatusBadRequest)
			return
		}
	}
	ciRerun, err := updateCIRerunSettings(s.deps.Config.AutoMerge.CIRerun, body.CIRerunEnabled, body.CIRerunMaxPerHead, body.CIRerunRequiredCheckReportGrace, body.CIRerunBeforeAsking, body.CIRerunRequestWorkflow)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if body.MaxMerges != nil && *body.MaxMerges < 0 {
		jsonError(w, "max_merges must be 0 (default) or greater", http.StatusBadRequest)
		return
	}
	var minHeadAge time.Duration
	if body.MinHeadAge != nil {
		parsed, err := time.ParseDuration(strings.TrimSpace(*body.MinHeadAge))
		if err != nil || parsed <= 0 {
			jsonError(w, "min_head_age must be a positive duration (for example \"3m\")", http.StatusBadRequest)
			return
		}
		minHeadAge = parsed
	}
	var squashOnly, requireCurrentBase []string
	if body.SquashOnly != nil {
		repos, msg := s.autoMergeWatchedRepoList("squash_only", body.SquashOnly)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		squashOnly = repos
	}
	if body.RequireCurrentBase != nil {
		repos, msg := s.autoMergeWatchedRepoList("require_current_base", body.RequireCurrentBase)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		requireCurrentBase = repos
	}
	var humanMergeOwnerApproval []string
	if body.HumanMergeOwnerApproval != nil {
		repos, msg := s.autoMergeWatchedRepoList("human_merge_owner_approval", body.HumanMergeOwnerApproval)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		humanMergeOwnerApproval = repos
	}
	var humanMergePaths map[string][]string
	if body.HumanMergePaths != nil {
		paths, msg := s.autoMergeHumanMergePaths(body.HumanMergePaths)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		humanMergePaths = paths
	}
	var humanMergePinOnly map[string]config.PinOnlyException
	if body.HumanMergePinOnly != nil {
		// A new or changed exception is checked against the human-merge paths
		// this write leaves in place: the ones in the body when it sends them.
		pathsAfter := s.deps.Config.AutoMerge.HumanMergePaths
		if body.HumanMergePaths != nil {
			pathsAfter = humanMergePaths
		}
		policies, msg := s.autoMergeHumanMergePinOnly(body.HumanMergePinOnly, s.deps.Config.AutoMerge.HumanMergePinOnly, pathsAfter)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		humanMergePinOnly = policies
	}
	var promotions map[string][]config.PromotionRule
	if body.Promotions != nil {
		rules, msg := s.autoMergePromotions(body.Promotions)
		if msg != "" {
			jsonError(w, msg, http.StatusBadRequest)
			return
		}
		promotions = rules
	}
	repoRequiredChecks, err := normalizeRepoRequiredChecks(s.deps.Config.AutoMerge.Repos, body.RepoRequiredChecks)
	if err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	var trustedAuthorRepos []string
	var trustedAuthorLabels []string
	if body.TrustedAuthors != nil {
		if body.TrustedAuthors.RequireRole != nil {
			role := strings.ToLower(strings.TrimSpace(*body.TrustedAuthors.RequireRole))
			if role != config.RoleMerger && role != config.RoleOwner {
				jsonError(w, "trusted_authors.require_role must be merger or owner", http.StatusBadRequest)
				return
			}
		}
		if body.TrustedAuthors.Repos != nil {
			trustedAuthorRepos = normalizeAutoMergeRepoList(body.TrustedAuthors.Repos)
		}
		if body.TrustedAuthors.ExcludeLabels != nil {
			for _, label := range body.TrustedAuthors.ExcludeLabels {
				if strings.TrimSpace(label) == "" {
					jsonError(w, "trusted_authors.exclude_labels entries must be non-empty strings", http.StatusBadRequest)
					return
				}
			}
			trustedAuthorLabels = normalizeAutoMergeRepoList(body.TrustedAuthors.ExcludeLabels)
		}
	}
	var contributorLaneRepos []string
	var contributorLaneLabels []string
	var contributorLaneTiers []string
	var contributorLaneScope string
	var contributorLaneWorkflowFenceScope string
	var fenceScopeRepos map[string]*string
	if body.ContributorLane != nil {
		if body.ContributorLane.SoakMinutes != nil && *body.ContributorLane.SoakMinutes < 0 {
			jsonError(w, "contributor_lane.soak_minutes must be 0 (default 30) or greater", http.StatusBadRequest)
			return
		}
		if body.ContributorLane.Repos != nil {
			contributorLaneRepos = normalizeAutoMergeRepoList(body.ContributorLane.Repos)
		}
		if body.ContributorLane.ExcludeLabels != nil {
			for _, label := range body.ContributorLane.ExcludeLabels {
				if strings.TrimSpace(label) == "" {
					jsonError(w, "contributor_lane.exclude_labels entries must be non-empty strings", http.StatusBadRequest)
					return
				}
			}
			contributorLaneLabels = normalizeAutoMergeRepoList(body.ContributorLane.ExcludeLabels)
		}
		if body.ContributorLane.RequireTiers != nil {
			for _, tier := range body.ContributorLane.RequireTiers {
				if !config.IsContributorLaneGrantableTier(tier) {
					jsonError(w, "contributor_lane.require_tiers entries must be operator-granted tiers ("+strings.Join(config.ContributorLaneGrantableTiers, ", ")+")", http.StatusBadRequest)
					return
				}
			}
			contributorLaneTiers = normalizeAutoMergeRepoList(body.ContributorLane.RequireTiers)
		}
		if body.ContributorLane.AutoPromotionScope != nil {
			scope := config.ContributorLaneAutoMergeConfig{AutoPromotionScope: *body.ContributorLane.AutoPromotionScope}
			if err := scope.Validate(); err != nil {
				jsonError(w, "contributor_lane.auto_promotion_scope must be one of "+strings.Join(config.ContributorLaneAutoPromotionScopes, ", "), http.StatusBadRequest)
				return
			}
			contributorLaneScope = scope.EffectiveAutoPromotionScope()
		}
		if body.ContributorLane.WorkflowFenceScope != nil {
			// An unknown value is refused here; the lane reads anything but
			// human_merge_paths as the full fence (EffectiveWorkflowFenceScope).
			scope := config.ContributorLaneAutoMergeConfig{WorkflowFenceScope: *body.ContributorLane.WorkflowFenceScope}
			if err := scope.Validate(); err != nil {
				jsonError(w, "contributor_lane.workflow_fence_scope must be one of "+strings.Join(config.ContributorLaneWorkflowFenceScopes, ", "), http.StatusBadRequest)
				return
			}
			contributorLaneWorkflowFenceScope = scope.EffectiveWorkflowFenceScope()
		}
		if body.ContributorLane.WorkflowFenceScopeRepos != nil {
			repos, msg := s.repoOverrideFenceScopeRepos(body.ContributorLane.WorkflowFenceScopeRepos)
			if msg != "" {
				jsonError(w, msg, http.StatusBadRequest)
				return
			}
			fenceScopeRepos = repos
		}
	}

	// --- apply ---
	cfg := s.deps.Config
	previousAutoMerge := cfg.AutoMerge
	// Per-repository fence scopes go first: they are the only write here that
	// can still be refused, and a refusal must leave every setting untouched.
	var fenceScopeChanges []string
	var previousRepoPolicies []config.RepoPolicy
	if fenceScopeRepos != nil {
		previousRepoPolicies = append([]config.RepoPolicy(nil), cfg.Project.RepoPolicies...)
		changes, err := cfg.SetRepoWorkflowFenceScopes(fenceScopeRepos)
		if err != nil {
			jsonError(w, "contributor_lane.workflow_fence_scope_repos: "+err.Error(), http.StatusBadRequest)
			return
		}
		fenceScopeChanges = changes
	}
	if body.MergeTrain != nil {
		if body.MergeTrain.Enabled != nil {
			v := *body.MergeTrain.Enabled
			cfg.AutoMerge.MergeTrain.Enabled = &v
		}
		if body.MergeTrain.MaxRebaseAttempts != nil {
			cfg.AutoMerge.MergeTrain.MaxRebaseAttempts = *body.MergeTrain.MaxRebaseAttempts
		}
		if body.MergeTrain.Stack != nil {
			cfg.AutoMerge.MergeTrain.Stack = mergeTrainStack
		}
	}
	if body.NativeMergeQueue != nil {
		cfg.AutoMerge.NativeMergeQueue = nativeQueue
	}
	if body.TrainPullRequest != nil {
		cfg.AutoMerge.TrainPullRequest = trainPullRequest
	}
	if body.QueueAwareBaseSync != nil {
		cfg.AutoMerge.QueueAwareBaseSync = queueAwareBaseSync
	}
	if body.SelfAuthored != nil {
		v := *body.SelfAuthored
		cfg.AutoMerge.SelfAuthored = &v
	}
	if body.MaxMerges != nil {
		cfg.AutoMerge.MaxMerges = *body.MaxMerges
	}
	if body.MinHeadAge != nil {
		cfg.AutoMerge.MinHeadAge = minHeadAge
	}
	if body.RequiredChecks != nil {
		checks := make([]string, 0, len(body.RequiredChecks))
		for _, c := range body.RequiredChecks {
			c = strings.TrimSpace(c)
			if c != "" {
				checks = append(checks, c)
			}
		}
		cfg.AutoMerge.RequiredChecks = checks
	}
	if body.RepoRequiredChecks != nil {
		cfg.AutoMerge.Repos = repoRequiredChecks
	}
	if body.AllowUnprotectedBase != nil {
		cfg.AutoMerge.AllowUnprotectedBase = normalizeAutoMergeRepoList(body.AllowUnprotectedBase)
	}
	if body.NoCIOK != nil {
		cfg.AutoMerge.NoCIOK = normalizeAutoMergeRepoList(body.NoCIOK)
	}
	if body.TrustedBotAuthors != nil {
		cfg.AutoMerge.TrustedBotAuthors = normalizeBotLoginList(body.TrustedBotAuthors)
	}
	if body.SquashOnly != nil {
		cfg.AutoMerge.SquashOnly = squashOnly
	}
	if body.RequireCurrentBase != nil {
		cfg.AutoMerge.RequireCurrentBase = requireCurrentBase
	}
	if body.HumanMergePaths != nil {
		cfg.AutoMerge.HumanMergePaths = humanMergePaths
	}
	if body.HumanMergePinOnly != nil {
		cfg.AutoMerge.HumanMergePinOnly = humanMergePinOnly
	}
	if body.HumanMergeOwnerApproval != nil {
		cfg.AutoMerge.HumanMergeOwnerApproval = humanMergeOwnerApproval
	}
	if body.Promotions != nil {
		cfg.AutoMerge.Promotions = promotions
	}
	if body.TrustedBotSkipReview != nil {
		v := *body.TrustedBotSkipReview
		cfg.AutoMerge.TrustedBotSkipReview = &v
	}
	if body.BotTakeoverEnabled != nil {
		v := *body.BotTakeoverEnabled
		cfg.AutoMerge.BotTakeover.Enabled = &v
	}
	if body.DependencyBotAdoptEnabled != nil {
		cfg.AutoMerge.DependencyBotAdopt.Enabled = *body.DependencyBotAdoptEnabled
	}
	if body.DependencyBotRedIssueEnabled != nil {
		cfg.AutoMerge.DependencyBotRedIssue.Enabled = *body.DependencyBotRedIssueEnabled
	}
	cfg.AutoMerge.CIRerun = ciRerun
	ciRerunKeys := changedCIRerunKeys(previousAutoMerge.CIRerun, ciRerun)
	if body.RequireCurrentBaseDefault != nil {
		v := *body.RequireCurrentBaseDefault
		cfg.AutoMerge.RequireCurrentBaseDefault = &v
	}
	if body.TrustedAuthors != nil {
		if body.TrustedAuthors.Enabled != nil {
			cfg.AutoMerge.TrustedAuthors.Enabled = *body.TrustedAuthors.Enabled
		}
		if body.TrustedAuthors.Repos != nil {
			cfg.AutoMerge.TrustedAuthors.Repos = trustedAuthorRepos
		}
		if body.TrustedAuthors.RequireRole != nil {
			cfg.AutoMerge.TrustedAuthors.RequireRole = strings.ToLower(strings.TrimSpace(*body.TrustedAuthors.RequireRole))
		}
		if body.TrustedAuthors.RequireGitHubPermission != nil {
			v := *body.TrustedAuthors.RequireGitHubPermission
			cfg.AutoMerge.TrustedAuthors.RequireGitHubPermission = &v
		}
		if body.TrustedAuthors.ExcludeLabels != nil {
			cfg.AutoMerge.TrustedAuthors.ExcludeLabels = trustedAuthorLabels
		}
	}
	if body.ContributorLane != nil {
		if body.ContributorLane.Enabled != nil {
			v := *body.ContributorLane.Enabled
			cfg.AutoMerge.ContributorLane.Enabled = &v
		}
		if body.ContributorLane.SoakMinutes != nil {
			cfg.AutoMerge.ContributorLane.SoakMinutes = *body.ContributorLane.SoakMinutes
		}
		if body.ContributorLane.RequireReviewerVerdict != nil {
			v := *body.ContributorLane.RequireReviewerVerdict
			cfg.AutoMerge.ContributorLane.RequireReviewerVerdict = &v
		}
		if body.ContributorLane.RegistryTiersSufficient != nil {
			v := *body.ContributorLane.RegistryTiersSufficient
			cfg.AutoMerge.ContributorLane.RegistryTiersSufficient = &v
		}
		if body.ContributorLane.ApproveHeldRunsForRegistryTrusted != nil {
			v := *body.ContributorLane.ApproveHeldRunsForRegistryTrusted
			cfg.AutoMerge.ContributorLane.ApproveHeldRunsForRegistryTrusted = &v
		}
		if body.ContributorLane.OwnerApprovalReleasesWorkflowFence != nil {
			v := *body.ContributorLane.OwnerApprovalReleasesWorkflowFence
			cfg.AutoMerge.ContributorLane.OwnerApprovalReleasesWorkflowFence = &v
		}
		if body.ContributorLane.Repos != nil {
			cfg.AutoMerge.ContributorLane.Repos = contributorLaneRepos
		}
		if body.ContributorLane.ExcludeLabels != nil {
			cfg.AutoMerge.ContributorLane.ExcludeLabels = contributorLaneLabels
		}
		if body.ContributorLane.RequireTiers != nil {
			cfg.AutoMerge.ContributorLane.RequireTiers = contributorLaneTiers
		}
		if body.ContributorLane.AutoPromotionScope != nil {
			cfg.AutoMerge.ContributorLane.AutoPromotionScope = contributorLaneScope
		}
		if body.ContributorLane.WorkflowFenceScope != nil {
			cfg.AutoMerge.ContributorLane.WorkflowFenceScope = contributorLaneWorkflowFenceScope
		}
	}
	syncAutoMergePolicyToGitHubClient(cfg, s.deps.GHClient)

	if err := s.saveConfig(); err != nil {
		s.logger.Error("failed to persist config after auto-merge update", "error", err)
		// Nothing in this section is left running from memory when it could
		// not be saved: the next restart would drop it, and until then the
		// page would show a value that is not stored (hivecommons/hive#27678).
		// That holds for every field, not only the ones that can let a pull
		// request past a gate.
		cfg.AutoMerge = previousAutoMerge
		if len(fenceScopeChanges) > 0 {
			cfg.Project.RepoPolicies = previousRepoPolicies
		}
		syncAutoMergePolicyToGitHubClient(cfg, s.deps.GHClient)
		jsonError(w, "failed to persist auto-merge settings", http.StatusInternalServerError)
		return
	}

	auditKV := []string{"section", "auto_merge"}
	// Which merge-policy fields changed, per repo: the history agents see in
	// the kick's MERGE POLICY section (merge_policy_history.go).
	auditKV = append(auditKV, mergePolicyAuditKV(previousAutoMerge, cfg.AutoMerge)...)
	if stackRepos := changedMergeTrainStackRepos(previousAutoMerge.MergeTrain.Stack, cfg.AutoMerge.MergeTrain.Stack); len(stackRepos) > 0 {
		auditKV = append(auditKV, "merge_train_stack", strings.Join(stackRepos, "; "))
	}
	if keys := changedTrainPullRequestKeys(previousAutoMerge.TrainPullRequest, cfg.AutoMerge.TrainPullRequest); len(keys) > 0 {
		auditKV = append(auditKV, "train_pull_request", strings.Join(keys, "; "))
	}
	if len(ciRerunKeys) > 0 {
		auditKV = append(auditKV, "ci_rerun", strings.Join(ciRerunKeys, "; "))
	}
	if len(fenceScopeChanges) > 0 {
		auditKV = append(auditKV, "workflow_fence_scope_repos", strings.Join(fenceScopeChanges, "; "))
	}
	if len(body.RepoRequiredChecks) > 0 {
		repos := make([]string, 0, len(body.RepoRequiredChecks))
		for repo := range body.RepoRequiredChecks {
			repos = append(repos, strings.TrimSpace(repo))
		}
		sort.Strings(repos)
		auditKV = append(auditKV, "repo_required_checks", strings.Join(repos, ","))
	}
	s.auditFromRequest(r, configAutoMergeAction, auditDetail(auditKV...), "")
	s.invalidateMergePolicyHistory()
	s.refreshAndPersist()
	jsonResponse(w, s.autoMergeSectionResponseWithBots(cfg))
}

// changedMergeTrainStackRepos lists, sorted, the repositories whose stack
// opt-in or stack settings changed between two auto_merge.merge_train.stack
// values, including repositories added or removed.
func changedMergeTrainStackRepos(prev, next config.MergeTrainStackConfig) []string {
	key := func(r config.MergeTrainStackRepo) string {
		return strings.ToLower(strings.TrimSpace(r.Repo))
	}
	entry := func(s config.MergeTrainStackConfig) map[string]config.MergeTrainStackRepo {
		out := make(map[string]config.MergeTrainStackRepo, len(s.Repos))
		for _, r := range s.Repos {
			out[key(r)] = r
		}
		return out
	}
	p, n := entry(prev), entry(next)
	same := func(a, b config.MergeTrainStackRepo) bool {
		return a.Depth == b.Depth && slices.Equal(a.RequiredChecks, b.RequiredChecks)
	}
	var changed []string
	for k, r := range n {
		if old, ok := p[k]; ok && same(old, r) {
			continue
		}
		changed = append(changed, r.Repo)
	}
	for k, r := range p {
		if _, ok := n[k]; !ok {
			changed = append(changed, r.Repo)
		}
	}
	sort.Strings(changed)
	return changed
}

// autoMergeSectionResponse renders AutoMergeConfig for the dashboard. The
// self_authored tri-state resolves to its effective default (nil = enabled)
// while selfAuthoredSet lets the UI distinguish an explicit choice from the
// default.
func autoMergeSectionResponse(cfg *config.Config) map[string]interface{} {
	am := cfg.AutoMerge
	selfAuthored := true
	if am.SelfAuthored != nil {
		selfAuthored = *am.SelfAuthored
	}
	checks := am.RequiredChecks
	if checks == nil {
		checks = []string{}
	}
	repoChecks := map[string][]string{}
	for repo, rc := range am.Repos {
		if rc.RequiredChecks != nil {
			repoChecks[repo] = append([]string{}, rc.RequiredChecks...)
		}
	}
	allowUnprotected := am.AllowUnprotectedBase
	if allowUnprotected == nil {
		allowUnprotected = []string{}
	}
	noCIOK := am.NoCIOK
	if noCIOK == nil {
		noCIOK = []string{}
	}
	squashOnly := am.SquashOnly
	if squashOnly == nil {
		squashOnly = []string{}
	}
	requireCurrentBase := am.RequireCurrentBase
	if requireCurrentBase == nil {
		requireCurrentBase = []string{}
	}
	humanMergeOwnerApproval := am.HumanMergeOwnerApproval
	if humanMergeOwnerApproval == nil {
		humanMergeOwnerApproval = []string{}
	}
	humanMergePaths := am.HumanMergePaths
	if humanMergePaths == nil {
		humanMergePaths = map[string][]string{}
	}
	humanMergePinOnly := make(map[string]config.PinOnlyException, len(am.HumanMergePinOnly))
	for repo, policy := range am.HumanMergePinOnly {
		policy.Paths = emptyIfNilStrings(policy.Paths)
		policy.Kinds = emptyIfNilStrings(policy.Kinds)
		policy.TrustedAuthors = emptyIfNilStrings(policy.TrustedAuthors)
		humanMergePinOnly[repo] = policy
	}
	promotions := make(map[string][]config.PromotionRule, len(am.Promotions))
	for repo, rules := range am.Promotions {
		out := make([]config.PromotionRule, 0, len(rules))
		for _, rule := range rules {
			rule.Authors = emptyIfNilStrings(rule.Authors)
			out = append(out, rule)
		}
		promotions[repo] = out
	}
	projectRepos := make([]string, 0, len(cfg.Project.Repos))
	for _, repo := range cfg.Project.Repos {
		if full := config.QualifyRepo(cfg.Project.Org, repo); full != "" {
			projectRepos = append(projectRepos, full)
		}
	}
	trustedBots := am.TrustedBotAuthors
	if trustedBots == nil {
		trustedBots = append([]string{}, config.DefaultTrustedBotAuthors...)
	}
	ta := am.TrustedAuthors
	trustedAuthorRepos := ta.Repos
	if trustedAuthorRepos == nil {
		trustedAuthorRepos = []string{}
	}
	trustedAuthorLabels := ta.ExcludeLabels
	if trustedAuthorLabels == nil {
		trustedAuthorLabels = append([]string{}, config.DefaultTrustedAuthorExcludeLabels...)
	}
	cl := am.ContributorLane
	contributorLaneRepos := cl.Repos
	if contributorLaneRepos == nil {
		contributorLaneRepos = []string{}
	}
	contributorLaneLabels := cl.ExcludeLabels
	if contributorLaneLabels == nil {
		contributorLaneLabels = append([]string{}, config.DefaultContributorLaneExcludeLabels...)
	}
	// Repositories whose repo_policies override replaces workflow_fence_scope;
	// the hive-wide value (and a change to it) does not apply to them.
	fenceOverrides := cfg.WorkflowFenceScopeRepoOverrides()
	contributorLaneFenceScopeRepos := make([]map[string]interface{}, 0, len(fenceOverrides))
	for _, o := range fenceOverrides {
		contributorLaneFenceScopeRepos = append(contributorLaneFenceScopeRepos, map[string]interface{}{"repo": o.Repo, "workflow_fence_scope": o.Scope})
	}
	// Each project repository's auto-merge switch
	// (project.repo_policies[].auto_merge, set by the repo card through POST
	// /api/repos/auto-merge), read from the live config so the admin MCP
	// repository.auto_merge preview, stale check and read-back see a toggle
	// as soon as it is saved. /api/status carries the same switch, but in a
	// snapshot rebuilt after the write (#11020). enabled is the effective
	// value (config.RepoAutoMergeEnabled: off for every repository below
	// min_acmm_level); value is the stored override, absent when unset.
	repoAutoMergeRepos := make([]map[string]interface{}, 0, len(cfg.Project.Repos))
	for _, repo := range cfg.Project.Repos {
		full := config.QualifyRepo(cfg.Project.Org, repo)
		if full == "" {
			continue
		}
		entry := map[string]interface{}{"repo": full, "enabled": cfg.RepoAutoMergeEnabled(repo)}
		if rp, ok := cfg.RepoPolicyFor(repo); ok && rp.AutoMerge != nil {
			entry["value"] = *rp.AutoMerge
		}
		repoAutoMergeRepos = append(repoAutoMergeRepos, entry)
	}
	return map[string]interface{}{
		"repo_auto_merge": map[string]interface{}{
			"acmm_level":     cfg.ACMMLevelOrZero(),
			"min_acmm_level": config.SelfMergeMinACMMLevel,
			"repos":          repoAutoMergeRepos,
		},
		"self_authored":                    selfAuthored,
		"self_authored_set":                am.SelfAuthored != nil,
		"max_merges":                       am.MaxMerges,
		"min_head_age":                     am.EffectiveMinHeadAge().String(),
		"required_checks":                  checks,
		"repo_required_checks":             repoChecks,
		"allow_unprotected_base":           allowUnprotected,
		"no_ci_ok":                         noCIOK,
		"squash_only":                      squashOnly,
		"require_current_base":             requireCurrentBase,
		"human_merge_paths":                humanMergePaths,
		"human_merge_pin_only":             humanMergePinOnly,
		"human_merge_owner_approval":       humanMergeOwnerApproval,
		"promotions":                       promotions,
		"pin_only_kinds":                   config.PinOnlyKinds,
		"project_repos":                    projectRepos,
		"trusted_bot_authors":              trustedBots,
		"trusted_bot_authors_set":          am.TrustedBotAuthors != nil,
		"trusted_bot_skip_review":          am.TrustedBotSkipsReview(),
		"bot_takeover_enabled":             am.BotTakeover.IsEnabled(),
		"dependency_bot_adopt_enabled":     am.DependencyBotAdopt.IsEnabled(),
		"dependency_bot_red_issue_enabled": am.DependencyBotRedIssue.IsEnabled(),
		"require_current_base_default":     am.CurrentBaseDefaultEnabled(),
		"skip_current_base":                emptyIfNilStrings(am.SkipCurrentBase),

		// auto_merge.ci_rerun, with the defaults resolved.
		"ci_rerun_enabled":                     am.CIRerun.IsEnabled(),
		"ci_rerun_worker_request_enabled":      am.CIRerun.NoChangeIsEnabled(),
		"ci_rerun_max_per_head":                am.CIRerun.EffectiveMaxPerHead(),
		"ci_rerun_required_check_report_grace": am.CIRerun.EffectiveRequiredCheckReportGrace().String(),
		"ci_rerun_before_asking":               am.CIRerun.ActsBeforeAsking(),
		"ci_rerun_request_workflow":            am.CIRerun.RequestsWorkflow(),
		"merge_train": map[string]interface{}{
			"enabled":             am.MergeTrain.IsEnabled(),
			"max_rebase_attempts": am.MergeTrain.EffectiveMaxRebaseAttempts(),
			"stack":               autoMergeMergeTrainStackResponse(am.MergeTrain.Stack),
		},
		"native_merge_queue": map[string]interface{}{
			"enabled":                am.NativeMergeQueue.Enabled,
			"repos":                  emptyIfNilStrings(am.NativeMergeQueue.Repos),
			"bases":                  emptyIfNilStrings(am.NativeMergeQueue.Bases),
			"skip_current_base_gate": am.NativeMergeQueue.SkipCurrentBaseGate,
			"probe_ttl":              am.NativeMergeQueue.EffectiveProbeTTL().String(),
		},
		"train_pull_request":          autoMergeTrainPullRequestResponse(am.TrainPullRequest),
		"queue_aware_base_sync":       am.EffectiveQueueAwareBaseSync(),
		"queue_aware_base_sync_modes": config.QueueAwareBaseSyncModes,
		"trusted_authors": map[string]interface{}{
			"enabled":                   ta.Enabled,
			"repos":                     trustedAuthorRepos,
			"require_role":              ta.EffectiveRequireRole(),
			"require_github_permission": ta.EffectiveRequireGitHubPermission(),
			"exclude_labels":            trustedAuthorLabels,
			"roles":                     []string{config.RoleMerger, config.RoleOwner},
		},
		"contributor_lane": map[string]interface{}{
			"enabled":                                cl.IsEnabled(),
			"soak_minutes":                           cl.EffectiveSoakMinutes(),
			"require_reviewer_verdict":               cl.EffectiveRequireReviewerVerdict(),
			"repos":                                  contributorLaneRepos,
			"exclude_labels":                         contributorLaneLabels,
			"require_tiers":                          cl.EffectiveRequireTiers(),
			"registry_tiers_sufficient":              cl.EffectiveRegistryTiersSufficient(),
			"auto_promotion_scope":                   cl.EffectiveAutoPromotionScope(),
			"auto_promotion_scopes":                  config.ContributorLaneAutoPromotionScopes,
			"grantable_tiers":                        config.ContributorLaneGrantableTiers,
			"approve_held_runs_for_registry_trusted": cl.EffectiveApproveHeldRunsForRegistryTrusted(),
			"owner_approval_releases_workflow_fence": cl.EffectiveOwnerApprovalReleasesWorkflowFence(),
			"workflow_fence_scope":                   cl.EffectiveWorkflowFenceScope(),
			"workflow_fence_scopes":                  config.ContributorLaneWorkflowFenceScopes,
			"workflow_fence_scope_repos":             contributorLaneFenceScopeRepos,

			// This build takes workflow_fence_scope_repos on PUT/PATCH; the
			// admin MCP refuses to send it to a hive that does not say so.
			"workflow_fence_scope_repos_settable": true,
		},
	}
}

type nativeQueueSettingsPatch struct {
	Enabled             *bool    `json:"enabled"`
	Repos               []string `json:"repos"`
	Bases               []string `json:"bases"`
	SkipCurrentBaseGate *bool    `json:"skip_current_base_gate"`
	ProbeTTL            *string  `json:"probe_ttl"`
}

// mergeTrainStackPatch is the merge_train.stack part of an auto-merge PUT
// (hivecommons/hive#26342): the eight keys of the merge train tested as a
// stack. Repos is the FULL desired opt-in list, replaced whole like
// HumanMergePaths; every other field is nilable, so an absent key leaves
// that setting untouched.
type mergeTrainStackPatch struct {
	Repos []struct {
		Repo           string   `json:"repo"`
		RequiredChecks []string `json:"required_checks"`
		Depth          *int     `json:"depth"`
	} `json:"repos"`
	Depth        *int    `json:"depth"`
	MaxPerRepo   *int    `json:"max_per_repo"`
	RerunFailed  *bool   `json:"rerun_failed"`
	ProofTimeout *string `json:"proof_timeout"`
	CheckEvery   *string `json:"check_every"`
}

// updateMergeTrainStackSettings applies patch to current and returns the
// next value, without touching current on error. Validation is the config
// package's own (MergeTrainStackConfig.Validate), so a value the dialog
// writes is exactly as valid as the same value in hive.yaml.
func updateMergeTrainStackSettings(current config.MergeTrainStackConfig, patch *mergeTrainStackPatch) (config.MergeTrainStackConfig, error) {
	if patch == nil {
		return current, nil
	}
	next := current
	if patch.Repos != nil {
		next.Repos = make([]config.MergeTrainStackRepo, 0, len(patch.Repos))
		for _, r := range patch.Repos {
			entry := config.MergeTrainStackRepo{Repo: strings.TrimSpace(r.Repo), RequiredChecks: normalizeAutoMergeRepoList(r.RequiredChecks)}
			if r.Depth != nil {
				entry.Depth = *r.Depth
			}
			next.Repos = append(next.Repos, entry)
		}
	}
	if patch.Depth != nil {
		next.Depth = *patch.Depth
	}
	if patch.MaxPerRepo != nil {
		next.MaxPerRepo = *patch.MaxPerRepo
	}
	if patch.RerunFailed != nil {
		next.RerunFailed = *patch.RerunFailed
	}
	if patch.ProofTimeout != nil {
		next.ProofTimeout = strings.TrimSpace(*patch.ProofTimeout)
	}
	if patch.CheckEvery != nil {
		next.CheckEvery = strings.TrimSpace(*patch.CheckEvery)
	}
	if err := next.Validate(); err != nil {
		return current, err
	}
	return next, nil
}

// autoMergeMergeTrainStackResponse renders auto_merge.merge_train.stack for
// the Auto-merge section: the repositories that opted in, each with its
// required checks and depth, and the hive-wide values with their effective
// defaults resolved (hivecommons/hive#26342).
func autoMergeMergeTrainStackResponse(stack config.MergeTrainStackConfig) map[string]interface{} {
	repos := make([]map[string]interface{}, 0, len(stack.Repos))
	for _, r := range stack.Repos {
		// depth is the stored per-repository value (0: the hive-wide depth),
		// not the resolved one, so a control prefilled from it does not turn
		// an inherited default into an explicit override.
		repos = append(repos, map[string]interface{}{
			"repo":            r.Repo,
			"required_checks": emptyIfNilStrings(r.RequiredChecks),
			"depth":           r.Depth,
		})
	}
	return map[string]interface{}{
		"repos":         repos,
		"depth":         stack.EffectiveDepth(config.MergeTrainStackRepo{}),
		"max_per_repo":  stack.EffectiveMaxPerRepo(),
		"rerun_failed":  stack.RerunFailed,
		"proof_timeout": stack.EffectiveProofTimeout().String(),
		"check_every":   stack.EffectiveCheckEvery().String(),
	}
}

var nativeQueueRepoPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9_.-]+$`)
var nativeQueueBasePattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]*$`)

func updateNativeQueueSettings(current config.NativeMergeQueueAutoMergeConfig, patch *nativeQueueSettingsPatch) (config.NativeMergeQueueAutoMergeConfig, error) {
	if patch == nil {
		return current, nil
	}
	next := current
	if patch.Enabled != nil {
		next.Enabled = *patch.Enabled
	}
	if patch.SkipCurrentBaseGate != nil {
		next.SkipCurrentBaseGate = *patch.SkipCurrentBaseGate
	}
	if patch.ProbeTTL != nil {
		ttl, err := time.ParseDuration(strings.TrimSpace(*patch.ProbeTTL))
		if err != nil || ttl < 0 {
			return current, fmt.Errorf("native_merge_queue.probe_ttl must be a non-negative duration (0 uses 30m)")
		}
		next.ProbeTTL = ttl
	}
	if patch.Repos != nil {
		for _, repo := range patch.Repos {
			repo = strings.TrimSpace(repo)
			if !nativeQueueRepoPattern.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
				return current, fmt.Errorf("native_merge_queue.repos must contain exact owner/repo names")
			}
		}
		next.Repos = normalizeAutoMergeRepoList(patch.Repos)
	}
	if patch.Bases != nil {
		next.Bases = make([]string, 0, len(patch.Bases))
		seen := map[string]bool{}
		for _, scope := range patch.Bases {
			repo, base, err := splitMergeScope(scope)
			if err != nil {
				return current, fmt.Errorf("native_merge_queue.bases %w", err)
			}
			key := strings.ToLower(repo) + "#" + base
			if !seen[key] {
				next.Bases = append(next.Bases, key)
				seen[key] = true
			}
		}
	}
	// Disabling always remains possible, including legacy unscoped YAML.
	if next.Enabled {
		if len(next.Repos) == 0 || len(next.Bases) == 0 {
			return current, fmt.Errorf("enabling native merge queue in Settings requires explicit repositories and owner/repo#base pairs")
		}
		for _, scope := range next.Bases {
			repo, _, _ := strings.Cut(scope, "#")
			if !next.RepoSet()[strings.ToLower(repo)] {
				return current, fmt.Errorf("native_merge_queue.bases repository must also appear in repos")
			}
		}
	}
	return next, nil
}

// normalizeRepoRequiredChecks returns a copy of current with the per-repo
// required-check patch applied. Keys match existing entries
// case-insensitively so an edit never creates a duplicate; new keys must be
// exact owner/repo names. An empty list is rejected because YAML omitempty
// would drop it on save: null is the way to fall back to the global list.
func normalizeRepoRequiredChecks(current map[string]config.AutoMergeRepoConfig, patch map[string]*[]string) (map[string]config.AutoMergeRepoConfig, error) {
	if patch == nil {
		return current, nil
	}
	next := make(map[string]config.AutoMergeRepoConfig, len(current)+len(patch))
	for k, v := range current {
		next[k] = v
	}
	existingKey := func(repo string) (string, bool) {
		for k := range next {
			if strings.EqualFold(strings.TrimSpace(k), repo) {
				return k, true
			}
		}
		return "", false
	}
	for repo, list := range patch {
		repo = strings.TrimSpace(repo)
		key, exists := existingKey(repo)
		if list == nil {
			if exists {
				delete(next, key)
			}
			continue
		}
		if !exists {
			if !nativeQueueRepoPattern.MatchString(repo) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") {
				return nil, fmt.Errorf("repo_required_checks keys must be exact owner/repo names")
			}
			key = repo
		}
		checks := make([]string, 0, len(*list))
		seen := map[string]bool{}
		for _, c := range *list {
			c = strings.TrimSpace(c)
			if c != "" && !seen[c] {
				seen[c] = true
				checks = append(checks, c)
			}
		}
		if len(checks) == 0 {
			return nil, fmt.Errorf("repo_required_checks[%s] must list at least one check; send null to use the global list", repo)
		}
		entry := next[key]
		entry.RequiredChecks = checks
		next[key] = entry
	}
	if len(next) == 0 {
		return nil, nil
	}
	return next, nil
}

func syncAutoMergePolicyToGitHubClient(cfg *config.Config, ghClient *ghpkg.Client) {
	if cfg == nil || ghClient == nil {
		return
	}
	set, _ := cfg.AutoMerge.RequiredCheckSet()
	ghClient.SetRequiredChecks(set)
	ghClient.SetRequiredChecksForRepo(cfg.AutoMerge.RequiredCheckSetForRepo)
	ghClient.SetMergeRequestAllowUnprotectedBaseRepos(cfg.AutoMerge.AllowUnprotectedBaseSet())
	ghClient.SetMergeRequestNoCIAllowedRepos(cfg.AutoMerge.NoCIOKSet())
	ghClient.SetCIRerunRequestEnabled(cfg.AutoMerge.CIRerun.RequestsWorkflow())
	ghClient.SetHumanMergePaths(cfg.AutoMerge.HumanMergePaths)
	// The merge-request relay holds its own copy of the pin-only exception
	// (cmd/hive's syncAutoMergePolicyToGitHubClient installs it the same way
	// on boot and reload); the sweep lanes and /approve read cfg directly.
	pinOnly := make(map[string]ghpkg.PinOnlySpec)
	for repo := range cfg.AutoMerge.HumanMergePinOnly {
		if ex, enabled := cfg.AutoMerge.HumanMergePinOnlyFor(repo); enabled {
			pinOnly[repo] = ghpkg.PinOnlySpec{Enabled: true, Paths: ex.Paths, Kinds: ex.Kinds, TrustedAuthors: ex.TrustedAuthors}
		}
	}
	ghClient.SetHumanMergePinOnly(pinOnly)
	ghClient.SetAutoMergeMinHeadAge(cfg.AutoMerge.EffectiveMinHeadAge())
	ghClient.SetQueueAwareBaseSync(cfg.AutoMerge.EffectiveQueueAwareBaseSync(), cfg.AutoMerge.NativeMergeQueue.EffectiveProbeTTL())
}

func normalizeAutoMergeRepoList(repos []string) []string {
	out := make([]string, 0, len(repos))
	for _, repo := range repos {
		repo = strings.TrimSpace(repo)
		if repo != "" {
			out = append(out, repo)
		}
	}
	return out
}

// autoMergeWatchedRepoList validates a per-repo auto_merge list sent by the
// dashboard. Every entry must name a repository in project.repos, bare or
// owner/repo, and is stored as owner/repo because the sweep matches the
// owner/repo name (SquashOnlyFor, RequireCurrentBaseFor). A non-empty msg is
// the 400 to return.
func (s *Server) autoMergeWatchedRepoList(key string, repos []string) ([]string, string) {
	seen := map[string]bool{}
	out := make([]string, 0, len(repos))
	for _, repo := range normalizeAutoMergeRepoList(repos) {
		full, msg := s.autoMergeWatchedRepo(key, repo)
		if msg != "" {
			return nil, msg
		}
		if lower := strings.ToLower(full); !seen[lower] {
			seen[lower] = true
			out = append(out, full)
		}
	}
	return out, ""
}

func (s *Server) autoMergeWatchedRepo(key, repo string) (full, msg string) {
	full = config.QualifyRepo(s.deps.Config.Project.Org, repo)
	owner, name, ok := strings.Cut(full, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") || strings.ContainsAny(full, " \t") {
		return "", key + ": " + repo + " is not an owner/repo name"
	}
	if !s.watchesRepo(full) {
		return "", key + ": " + repo + " is not in project.repos"
	}
	return full, ""
}

// repoOverrideFenceScopeRepos validates
// contributor_lane.workflow_fence_scope_repos: every key a repository in
// project.repos (stored as owner/repo, named once), every value "all",
// "human_merge_paths" (any case, the rule hive.yaml loads under) or null to
// clear. A non-empty msg is the 400 to return.
func (s *Server) repoOverrideFenceScopeRepos(in map[string]*string) (map[string]*string, string) {
	const key = "contributor_lane.workflow_fence_scope_repos"
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]*string, len(in))
	seen := map[string]bool{}
	for _, k := range keys {
		full, msg := s.autoMergeWatchedRepo(key, strings.TrimSpace(k))
		if msg != "" {
			return nil, msg
		}
		if seen[strings.ToLower(full)] {
			return nil, key + ": " + full + " is named twice"
		}
		seen[strings.ToLower(full)] = true
		v := in[k]
		if v != nil {
			if strings.TrimSpace(*v) == "" || config.ValidateRepoWorkflowFenceScope(key+": "+full, *v) != nil {
				return nil, key + ": " + full + " must be one of " + strings.Join(config.ContributorLaneWorkflowFenceScopes, ", ") + ", or null to use the hive-wide workflow_fence_scope"
			}
			scope := strings.ToLower(strings.TrimSpace(*v))
			v = &scope
		}
		out[full] = v
	}
	return out, ""
}

// autoMergeHumanMergePaths validates auto_merge.human_merge_paths sent by the
// dashboard: keys follow autoMergeWatchedRepoList, patterns must be valid
// globs (the syntax intent.PathMatchesAny uses), and a repo left with no
// patterns is dropped.
func (s *Server) autoMergeHumanMergePaths(paths map[string][]string) (map[string][]string, string) {
	keys := make([]string, 0, len(paths))
	for k := range paths {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string][]string{}
	for _, k := range keys {
		full, msg := s.autoMergeWatchedRepo("human_merge_paths", strings.TrimSpace(k))
		if msg != "" {
			return nil, msg
		}
		for _, pattern := range normalizeAutoMergeRepoList(paths[k]) {
			if _, err := filepath.Match(pattern, ""); err != nil {
				return nil, "human_merge_paths: " + full + ": " + pattern + " is not a valid glob"
			}
			if !slices.Contains(out[full], pattern) {
				out[full] = append(out[full], pattern)
			}
		}
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, ""
}

// autoMergePromotions validates auto_merge.promotions sent by the dashboard
// or admin MCP. Keys follow autoMergeWatchedRepo (stored as owner/repo,
// named once); each rule is trimmed and its authors de-duplicated; a
// repository with no rules is dropped; every remaining repository's rules
// must pass config.ValidatePromotionRules, the rule hive.yaml loads under.
// A non-empty msg is the 400 to return.
func (s *Server) autoMergePromotions(in map[string][]config.PromotionRule) (map[string][]config.PromotionRule, string) {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string][]config.PromotionRule{}
	seen := map[string]bool{}
	for _, k := range keys {
		full, msg := s.autoMergeWatchedRepo("promotions", strings.TrimSpace(k))
		if msg != "" {
			return nil, msg
		}
		if seen[strings.ToLower(full)] {
			return nil, "promotions names " + full + " twice"
		}
		seen[strings.ToLower(full)] = true
		if len(in[k]) == 0 {
			continue
		}
		rules := make([]config.PromotionRule, 0, len(in[k]))
		for _, rule := range in[k] {
			for _, a := range rule.Authors {
				if strings.TrimSpace(a) == "" {
					return nil, "promotions: " + full + ": authors entries must be non-empty logins"
				}
			}
			rule = rule.Normalized()
			rule.Authors = autoMergeDedupeStrings(rule.Authors)
			rules = append(rules, rule)
		}
		if err := config.ValidatePromotionRules(full, rules); err != nil {
			return nil, err.Error()
		}
		out[full] = rules
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, ""
}

// autoMergeHumanMergePinOnly validates auto_merge.human_merge_pin_only sent by
// the dashboard or admin MCP. Keys follow autoMergeWatchedRepo; each list is
// trimmed and de-duplicated; a disabled entry with nothing in it is dropped;
// the result must pass config.ValidateHumanMergePinOnly, the rule hive.yaml
// loads under. An enabled entry the write adds or changes also needs
// human_merge_paths for its repository (pathsAfter), because the exception
// only ever lifts the human-merge-path refusal: without one it would never apply.
// A non-empty msg is the 400 to return.
func (s *Server) autoMergeHumanMergePinOnly(in, current map[string]config.PinOnlyException, pathsAfter map[string][]string) (map[string]config.PinOnlyException, string) {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]config.PinOnlyException{}
	seen := map[string]bool{}
	for _, k := range keys {
		full, msg := s.autoMergeWatchedRepo("human_merge_pin_only", strings.TrimSpace(k))
		if msg != "" {
			return nil, msg
		}
		if seen[strings.ToLower(full)] {
			return nil, "human_merge_pin_only names " + full + " twice"
		}
		seen[strings.ToLower(full)] = true
		policy := config.PinOnlyException{
			Enabled:        in[k].Enabled,
			Paths:          autoMergeDedupeStrings(in[k].Paths),
			Kinds:          autoMergeDedupeStrings(in[k].Kinds),
			TrustedAuthors: autoMergeDedupeStrings(in[k].TrustedAuthors),
		}
		if !policy.Enabled && len(policy.Paths)+len(policy.Kinds)+len(policy.TrustedAuthors) == 0 {
			continue
		}
		out[full] = policy
	}
	if err := (config.AutoMergeConfig{HumanMergePinOnly: out}).ValidateHumanMergePinOnly(); err != nil {
		return nil, err.Error()
	}
	guarded := config.AutoMergeConfig{HumanMergePaths: pathsAfter}
	for _, repo := range autoMergePinOnlyRepos(out) {
		policy := out[repo]
		if !policy.Enabled || autoMergePinOnlyUnchanged(current, repo, policy) {
			continue
		}
		if len(guarded.HumanMergePathsFor(repo)) == 0 {
			return nil, "human_merge_pin_only: " + repo + " has no human_merge_paths, so a pin-only exception there would never apply; set its human-merge paths first"
		}
	}
	if len(out) == 0 {
		return nil, ""
	}
	return out, ""
}

// autoMergePinOnlyUnchanged reports whether current already holds policy for repo, so
// an entry the write sends back untouched is not re-checked.
func autoMergePinOnlyUnchanged(current map[string]config.PinOnlyException, repo string, policy config.PinOnlyException) bool {
	for k, was := range current {
		if strings.EqualFold(strings.TrimSpace(k), repo) {
			return was.Enabled == policy.Enabled && slices.Equal(was.Paths, policy.Paths) &&
				slices.Equal(was.Kinds, policy.Kinds) && slices.Equal(was.TrustedAuthors, policy.TrustedAuthors)
		}
	}
	return false
}

func autoMergePinOnlyRepos(m map[string]config.PinOnlyException) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func autoMergeDedupeStrings(list []string) []string {
	var out []string
	for _, v := range normalizeAutoMergeRepoList(list) {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func emptyIfNilStrings(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
