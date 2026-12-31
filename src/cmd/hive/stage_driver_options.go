package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// applyStageDriverOptions installs every automerge.Options field the
// stage-label pass (automerge.ApplyStageLabels and what it calls) reads
// whose value does not depend on which driver runs the pass. Two drivers
// run that pass: the engine loop (bootAgentsWith, main.go) and the
// governor's automerge sweep (governorAutoMergeOptions, main_sweeps.go).
// Before this helper each built its own options, and the governor's lacked
// FixDispatchStatus and RebaseEpisode: its pass saw the hive's fixer as
// unknown and routed an exhausted-fixer PR back to 070 while the engine
// loop routed the same head to 085 fixer-exhausted:N, until the dampener
// froze it at 070 with nobody on it (hivecommons/hive#15744 regression).
//
// Driver-specific stage inputs (Logger, ReviewGate's audit sink,
// ContributorNudge, MutationBoundary, OpenPRs) stay at each driver.
// TestStageDriversShareStageOptions guards the split: a stage field set at
// one driver only fails it.
//
// Every callback reads through cfg on each call, so a reload (which copies
// into *cfg) applies without a restart; MinHeadAge and RequiredChecks are
// read when the options are built, as each driver did before.
//
// The per-repository auto-merge switch (project.repo_policies[].auto_merge)
// is the one input read from live as well as cfg. The engine loop passes the
// hive's config for both, so nothing changes for it. The governor's sweep
// passes the configuration snapshot its pass runs on as cfg and the hive's
// config as live. That snapshot is republished when a governor cycle starts,
// when a file reload is applied and after every config save, but a save made
// during a governor cycle is published only by the end of that cycle. Read
// from the snapshot alone, the governor's lanes used to keep merging in a
// repository an owner had just switched off until the next publish.
//
// In the governor the switch is on only when both configs say on
// (repoAutoMergeEnabledFunc), so either one turns it off:
//   - Switched off: the governor's lanes stop at the next repository they
//     reach; a lane already working through that repository's pull requests
//     can finish them. Its observe-only pass then records the same 090
//     repo-auto-merge-disabled stage the engine loop does.
//   - Switched on: the governor's sweep picks it up when the save is
//     published to the snapshot, together with every other setting the owner
//     saved before it (human-merge paths, trusted authors, contributor-lane
//     repos, required checks, merge method). Turning it on from live alone
//     would have merged under the old snapshot's policy until then.
//
// RepoAutoMergeSwitchedOff, the observe-only predicate, is read from live
// alone (repoAutoMergeSwitchedOffFunc): while live says on and the snapshot
// still says off, the governor skips the repository with no observe-only
// pass, so it records no 090 repo-auto-merge-disabled stage against heads
// the engine loop stages for merge. A nil live means cfg.
//
// RepoLanesEvaluate, read from live alone (repoLanesEvaluateFunc), is
// whether either driver's lanes evaluate a repository's pull requests into
// the process-shared stage tracker. In that same window the engine loop's
// lanes are evaluating the repository, so the governor's stage pass still
// waits for every lane there before it acts on a weak opinion. It decides
// only that wait; no lane merges or observes more because of it.
func applyStageDriverOptions(opts *automerge.Options, cfg, live *config.Config, logger *slog.Logger) {
	if opts == nil {
		return
	}
	// SECURITY (audit F3): the merger tier is re-verified inside the sweep
	// against the same allowlist the dashboard's queue endpoint uses.
	opts.MergerAuthorizer = automerge.NewMergerAuthorizer(cfg)
	opts.HumanChangeRequests = review.DefaultHumanChangeRequests()
	opts.TrustedAuthorizer = automerge.NewTrustedAuthorizer(cfg)
	opts.TrustedAuthorPolicy = trustedAuthorPolicyFunc(cfg)
	opts.ContributorLanePolicy = contributorLanePolicyFunc(cfg)
	opts.ContributorLaneVerdict = contributorLaneVerdictFunc(cfg, logger)
	opts.ForkPRAutomation = forkPRAutomationPolicyFunc(cfg)
	opts.ContributorRegistryTier = contributorRegistryTierFunc()
	opts.StageLabelPolicy = stageLabelPolicyFunc(cfg)
	opts.StageEngine = stageEngineOptions(cfg, logger)
	// The review fixer's standing on a head (hivecommons/hive#15744): an
	// exhausted fixer parks the hive's own PR at 085 fixer-exhausted:N —
	// unless the reroute policy (review.fix_exhausted_reroute_attempts) can
	// still offer the head an untried fixer agent.
	opts.FixDispatchStatus = fixDispatchStatusReader(cfg)
	// Merge train (#15117) and adoption (#15307): a member or copy that
	// would not replay onto its base is handed to the fixer's
	// rebase-resolve episode under the shared two-attempt guard (#15104);
	// RebaseEpisode reads that guard back. Both are process-shared, so the
	// two drivers see one episode per PR.
	opts.RebaseResolver = automerge.RebaseResolverFunc(func(_ context.Context, req automerge.RebaseRequest) error {
		requester := mergeTrainRebaseRequester
		if req.RequestedBy != "" {
			requester = req.RequestedBy
		}
		rebasemerge.SharedAttempts().Request(req.Repo, req.Number, req.HeadSHA, requester, time.Now())
		return nil
	})
	opts.RebaseEpisode = func(repo string, number int) (automerge.RebaseEpisode, bool) {
		a, ok := rebasemerge.SharedAttempts().Get(repo, number)
		if !ok {
			return automerge.RebaseEpisode{}, false
		}
		return automerge.RebaseEpisode{Attempt: a.Count(), MaxAttempts: rebasemerge.MaxRebaseAttempts, Exhausted: a.Exhausted(), RequestedBy: a.RequestedBy}, true
	}
	// Decision gate (auto_merge.decision_gate, default on): every lane and
	// the merge relay hold a credential-path or sentinel-flagged PR for a
	// person's decision on the head. A nil cfg gets the safe default.
	opts.DecisionGate = func(repo string) automerge.DecisionGatePolicy { return decisionGateFor(cfg, repo) }
	if cfg == nil {
		return
	}
	// The self-satisfaction pass asks the one rule under the same configured
	// settings the Activity Monitor's rows read (decisions.one_rule), so a
	// hive with tuned settings cannot see the board's text and the labelling
	// take different answers from one rule (hivecommons/hive#28600).
	opts.OneRuleSettings = func() askpolicy.Settings { return cfg.Decisions.OneRuleSettings() }
	opts.SelfSatisfyPolicy = func() automerge.SelfSatisfyPolicy {
		enabled, soak, maxPerPass := cfg.MergeGateSelfSatisfy()
		return automerge.SelfSatisfyPolicy{
			Enabled:    enabled,
			Soak:       soak,
			MaxPerPass: maxPerPass,
			Stage050:   cfg.MergeGateSelfSatisfyStage050(),
			// The recorded review aggregate is the pass's approval evidence,
			// so an approving aggregate the swarm wrote (resident or
			// external) yields Prow's lgtm/approved without needing the
			// stage/050 opt-in or a person's hand.
			Verdict: selfSatisfyVerdictFunc(),
		}
	}
	// auto_merge.ci_awareness: every lane's merge step waits for every
	// workflow run on the head, read on every call so a reload applies.
	opts.CIAwareness = ciAwarenessPolicyFunc(cfg)
	opts.CIRerun = ciRerunPolicyFunc(cfg)
	opts.RequeueTurnsPerPass = func() int { return cfg.AutoMerge.MergeTrain.EffectiveRequeueTurnsPerPass() }
	opts.SentinelLabel = func() string { return cfg.Sentinel.LabelOrDefault() }
	opts.HiveSupersedingAutoMerge = func() bool { return cfg.AutoMerge.HiveSuperseding.AutoMergeEnabled() }
	// commitGreen's required-checks gate: the operator-declared
	// auto_merge.required_checks list, if any, so naming required checks
	// does not depend on GitHub's required-status-checks branch-protection
	// API (older Hive App installations lack administration:read). Unset
	// leaves the API/allowlist fallback chain intact.
	if set, ok := cfg.AutoMerge.RequiredCheckSet(); ok {
		opts.RequiredChecks = set
	}
	opts.RequiredChecksForRepo = cfg.AutoMerge.RequiredCheckSetForRepo
	opts.MinHeadAge = cfg.AutoMerge.EffectiveMinHeadAge()
	opts.RepoAutoMergeEnabled = repoAutoMergeEnabledFunc(cfg, live)
	opts.RepoAutoMergeSwitchedOff = repoAutoMergeSwitchedOffFunc(cfg, live)
	opts.RepoLanesEvaluate = repoLanesEvaluateFunc(cfg, live)
	// auto_merge.trusted_bot_authors and review bot authors, read on every
	// call so a reload applies without a restart.
	opts.TrustedBotAuthors = func() map[string]bool { return cfg.AutoMerge.TrustedBotAuthorSet() }
	opts.ReviewBotAuthors = func() []string { return cfg.Review.EffectiveBotAuthors() }
	// Branch-promotion rules (auto_merge.promotions): the self-authored
	// sweep's promotion lane and the other lanes' hand-off to it. The lane
	// is part of the self-authored sweep, so where that sweep does not run
	// (auto_merge.self_authored off, or below its ACMM level) no rule is
	// returned and every lane routes the pull request exactly as before.
	opts.Promotions = promotionRulesFunc(cfg, live)
	// The write guards read every configured rule, lane or no lane, so the
	// hive never updates a promotion branch (as promotionBranchPR does here).
	opts.PromotionBranches = func(repo string) []config.PromotionRule { return cfg.AutoMerge.PromotionRulesFor(repo) }
	// Human-merge paths (#11038).
	opts.HumanMergePaths = func(repo string) []string { return humanMergePathsFor(cfg, repo) }
	// review.own_threads.resolve_fixed_blocking (#21666), counted only for
	// reviews asked for while the prompts asked to re-check the hive's open
	// blocking notes (#21694).
	opts.ResolveFixedBlockingOwnThreads = fixedBlockingNotes.laneSwitch(cfg)
	opts.FixedBlockingOwnThreadsVerifiedSince = fixedBlockingNotes.laneVerifiedSince(cfg)
	opts.HumanMergePinOnly = func(repo string) (config.PinOnlyException, bool) { return humanMergePinOnlyFor(cfg, repo) }
	opts.HumanMergeOwnerApproval = func(repo string) bool { return cfg.AutoMerge.HumanMergeOwnerApprovalFor(repo) }
	opts.HumanMergeRule = func() prstage.HumanMergeRule { return humanMergeRuleFor(cfg) }
	opts.RequireCurrentBase = func(repo string) bool { return cfg.AutoMerge.RequireCurrentBaseFor(repo) }
	// Branch updates (#26219): the per-repository budget, and the
	// current-base discipline on a base GitHub requires up-to-date branches
	// for. Read on every evaluation so a reload applies.
	opts.BranchUpdates = func() automerge.BranchUpdatePolicy {
		return automerge.BranchUpdatePolicy{
			MaxPerRepoPerSweep:         cfg.AutoMerge.BranchUpdates.EffectiveMaxPerRepoPerSweep(),
			MergeReadyOnlyOnStrictBase: cfg.AutoMerge.BranchUpdates.MergeReadyOnlyOnStrictBaseEnabled(),
		}
	}
	opts.ReviewRequestChanges = func(repo string) bool { return cfg.RepoRequestsChanges(repo) }
}

// repoAutoMergeEnabledFunc is the per-repository auto-merge switch
// (project.repo_policies[].auto_merge, config.RepoAutoMergeEnabled) for a
// caller that runs on cfg, a sweep worker's configuration snapshot, while
// live is the hive's config. It is on only when both configs say on, so a
// switch off applies at each lane's next per-repository check and a switch
// on waits for the next publish of the snapshot, when the rest of the
// owner's merge policy arrives with it.
// With a nil live, or live and cfg the same config (the engine loop), it is
// cfg's switch alone.
//
// live is read through Config.RepoPolicyFor, which takes the policy lock
// that config.SetRepoAutoMergeForRepoAndSave (the dashboard's and the admin
// MCP's switch save) writes under, so that save is seen whole. Not every
// writer of project.repo_policies takes that lock: the dashboard's rollbacks
// after a failed save restore the slice without it, and a file reload copies
// a whole new config into the hive's. Like the engine loop, the merge relay
// and the proxy, which read the same field, this reader is not serialized
// with those writes.
func repoAutoMergeEnabledFunc(cfg, live *config.Config) func(repo string) bool {
	if live == nil || live == cfg {
		return func(repo string) bool { return cfg.RepoAutoMergeEnabled(repo) }
	}
	return func(repo string) bool { return live.RepoAutoMergeEnabled(repo) && cfg.RepoAutoMergeEnabled(repo) }
}

// repoAutoMergeSwitchedOffFunc is the observe-only predicate
// (config.RepoAutoMergeSwitchedOff: an owner switched the repository off at
// L6) for the same callers, read from live alone; a nil live means cfg. The
// lanes run their observe-only pass only for a repository this reports and
// the switch (repoAutoMergeEnabledFunc) refuses. Switched off in live, the
// governor records the 090 repo-auto-merge-disabled stage the engine loop
// records. Switched on in live while the snapshot still says off, it reports
// false, so the governor skips the repository instead of recording 090
// against heads the engine loop stages for merge. It locks as
// repoAutoMergeEnabledFunc does.
func repoAutoMergeSwitchedOffFunc(cfg, live *config.Config) func(repo string) bool {
	if live == nil {
		live = cfg
	}
	return func(repo string) bool { return live.RepoAutoMergeSwitchedOff(repo) }
}

// repoLanesEvaluateFunc reports whether some driver's lanes evaluate a
// repository's pull requests into the process-shared stage tracker, for the
// stage pass's wait for every lane before it acts on a weak opinion
// (automerge.Options.RepoLanesEvaluate). It is read from live alone, a nil
// live meaning cfg: the engine loop runs on live, its lanes evaluate a
// repository that is on there (they merge) or switched off there (the
// observe-only pass), and the governor's lanes evaluate no repository
// outside that set. So while live says on and the snapshot still says off,
// it reports true although the governor skips the repository. It locks as
// repoAutoMergeEnabledFunc does.
func repoLanesEvaluateFunc(cfg, live *config.Config) func(repo string) bool {
	if live == nil {
		live = cfg
	}
	return func(repo string) bool { return live.RepoAutoMergeEnabled(repo) || live.RepoAutoMergeSwitchedOff(repo) }
}

// selfSatisfyAuditFunc journals each Prow merge-gate self-satisfaction. The
// server is resolved on every call because it boots after the sweep options.
func selfSatisfyAuditFunc(server func() *dashboard.Server) func(automerge.SelfSatisfyEvent) {
	return func(e automerge.SelfSatisfyEvent) {
		srv := server()
		if srv == nil {
			return
		}
		detail := fmt.Sprintf("repo=%s, pr=%d, head_sha=%s, author=%s, applied=%s, soak=%s",
			e.Repo, e.Number, e.HeadSHA, e.Author, strings.Join(e.Labels, ","), e.Soak)
		if e.Stage != "" {
			detail += ", stage=" + e.Stage
		}
		// The evidence names which verdict caused the label write: the
		// aggregate's verdict and head and the perspectives that approved,
		// or the stage label the pass fell back to.
		detail += ", evidence=" + e.Evidence
		if e.Verdict != "" {
			detail += ", verdict=" + e.Verdict
		}
		if e.VerdictHead != "" {
			detail += ", verdict_head=" + e.VerdictHead
		}
		if !e.VerdictRecordedAt.IsZero() {
			// Two aggregates can exist for one head (a body edit
			// re-dispatches a review without a push); the recording time
			// tells which one authorised the write.
			detail += ", verdict_recorded_at=" + e.VerdictRecordedAt.UTC().Format(time.RFC3339)
		}
		if len(e.Perspectives) > 0 {
			detail += ", perspectives=" + strings.Join(e.Perspectives, ",")
		}
		srv.AuditLogRecord("system", "merge-gate-self-satisfied", detail, "", e.Repo, e.Number)
	}
}

// ciRerunPolicyFunc reads auto_merge.ci_rerun.* through cfg on every call. The
// "nothing to change" heads come from the dashboard's lane ledger, the heads
// whose red checks were all cut off from its pull request listing.
func ciRerunPolicyFunc(cfg *config.Config) func() automerge.CIRerunPolicy {
	return func() automerge.CIRerunPolicy {
		if cfg == nil {
			return automerge.CIRerunPolicy{}
		}
		c := cfg.AutoMerge.CIRerun
		return automerge.CIRerunPolicy{
			Enabled:                  c.IsEnabled(),
			NoChange:                 c.NoChangeIsEnabled(),
			MaxPerHead:               c.EffectiveMaxPerHead(),
			RequiredCheckReportGrace: c.EffectiveRequiredCheckReportGrace(),
			NoChangeReported:         github.NoChangeReportedAt,
			CutOff:                   c.CutOffIsEnabled(),
			CutOffReported:           github.CutOffReportedAt,
		}
	}
}

// ciAwarenessPolicyFunc reads auto_merge.ci_awareness.* through cfg on every
// call so a config reload takes effect without a restart.
func ciAwarenessPolicyFunc(cfg *config.Config) func() automerge.CIAwarenessPolicy {
	return func() automerge.CIAwarenessPolicy {
		if cfg == nil {
			return automerge.CIAwarenessPolicy{}
		}
		c := cfg.AutoMerge.CIAwareness
		return automerge.CIAwarenessPolicy{
			Enabled:           c.IsEnabled(),
			LookbackRuns:      c.EffectiveLookbackRuns(),
			Percentile:        c.EffectivePercentile(),
			Margin:            time.Duration(c.EffectiveMarginMinutes()) * time.Minute,
			MaxSoak:           time.Duration(c.EffectiveMaxSoakMinutes()) * time.Minute,
			BlockOnFailedRuns: c.BlocksOnFailedRuns(),
			MaxAdvisoryHold:   time.Duration(c.EffectiveMaxAdvisoryHoldMinutes()) * time.Minute,
			IgnoreWorkflows:   c.EffectiveIgnoreWorkflows(),
			HoldLabels:        c.EffectiveHoldLabels(),
			HoldTitleMarkers:  c.EffectiveHoldTitleMarkers(),
		}
	}
}
