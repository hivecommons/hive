package automerge

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Transport is the small surface the sweep needs from the GitHub transport
// client. The policy state lives in this package; the client only supplies API
// access and transport-scoped metadata.
type Transport interface {
	GoGitHub() *gh.Client
	Repositories() []string
	SplitRepo(repo string) (owner, repoName string)
	AutoMergeLabel() string
	AppBotLogin() string
	IsExemptLabels(labels []string) bool
	// IsHeldLabels reports whether labels carry a hold the transport's owner
	// configured: the generic hold substrings plus the exact hive-scoped
	// dashboard pause label (`hive-pause/<hive-id>`). The sweep must use it
	// instead of the generic package predicate so a dashboard ⏸ Hold blocks
	// merges the same way it blocks enumeration (#8927).
	IsHeldLabels(labels []string) bool
	UpdateBranch(ctx context.Context, repo string, number int) error
	RecordPRMergedAudit(repo string, number int, method, sha, path string)
}

type levelHoldTransport interface {
	ReleaseLevelHoldIfEligible(ctx context.Context, owner, repo string, pr *gh.PullRequest) (bool, string, error)
}

// supersededCloserTransport is the optional transport hook that closes a
// hive-authored PR as superseded when every issue it closes was already
// closed by a different merged PR and its head conflicts with the base
// (hgithub.Client.CloseSupersededHivePRIfEligible; hivecommons/hive#14965).
// The lane calls it on a conflicting self-authored PR before any verdict
// or gate is read, so no review cycle is spent on a PR with nothing left
// to deliver.
type supersededCloserTransport interface {
	CloseSupersededHivePRIfEligible(ctx context.Context, repo string, pr *gh.PullRequest) (hgithub.HiveSupersededClose, error)
}

// duplicateFixSettlementTransport is the optional transport hook that reads
// the duplicate-fix sweep's settlement of one pull request
// (hgithub.Client.DuplicateFixSupersededBy): the keeper PR its superseded
// notice named, and whether the sweep settled this PR at all. The
// claim-conflict gate and the 07x interrupt guard consult it so a pair the
// sweep already decided is not parked for a person to decide again
// (hivecommons/hive#26367).
type duplicateFixSettlementTransport interface {
	DuplicateFixSupersededBy(ctx context.Context, owner, repo string, number int) (keeper int, superseded bool, err error)
}

// emptyDiffCloserTransport is the optional transport hook that closes a
// hive-authored PR whose compare against its base lists no files
// (hgithub.Client.CloseEmptyDiffHivePRIfEligible; hivecommons/hive#15499).
// The lane calls it when GitHub's GET payload reports changed_files 0 and
// the stage reconciler calls it before parking the hive's own PR on a
// person, so no review cycle or decision is spent on nothing to merge.
type emptyDiffCloserTransport interface {
	CloseEmptyDiffHivePRIfEligible(ctx context.Context, repo string, pr *gh.PullRequest, redundantOf int) (hgithub.HiveEmptyDiffClose, error)
}

// autoMergeReasonClosedSuperseded is the skip reason of a conflicting
// self-authored PR the lane closed as superseded.
const autoMergeReasonClosedSuperseded = "closed-superseded"

// autoMergeReasonClosedEmptyDiff is the skip reason of a self-authored PR
// the lane closed because its diff against the base is empty.
const autoMergeReasonClosedEmptyDiff = "closed-empty-diff"

// autoMergeReasonLabelNeedsRebase is labelBlockReason's answer for the
// needs-rebase label.
const autoMergeReasonLabelNeedsRebase = "label:needs-rebase"

// Options carries policy dependencies owned by the caller.
type Options struct {
	// IntegrationAdmission may withhold a NEW native enqueue for a scoped CI
	// budget. It never replaces any gate, cancels work, or reorders the queue.
	IntegrationAdmission func(context.Context, string, *gh.PullRequest) (string, error)
	// IntegrationExecution routes a fully gated candidate to the explicitly
	// selected execution authority before either direct merge or native enqueue.
	IntegrationExecution   IntegrationExecutionHook
	IntegrationSelfAllowed func() bool
	// BasePreparation persists front-only final preparation across all lanes.
	// nil uses the shared durable store.
	BasePreparation  *BasePreparationStore
	Logger           *slog.Logger
	MergerAuthorizer MergerAuthorizer
	RequiredChecks   map[string]bool
	// RequiredChecksForRepo returns the config-declared fallback required-check
	// set for owner/repo, including per-repo overrides.
	RequiredChecksForRepo func(repo string) (map[string]bool, bool)
	ApprovalDesk          hgithub.ApprovalDeskHook
	MutationBoundary      effects.Boundary
	// IntentGate is the intent-tier policy trySweepSelfAuthoredPR enforces
	// (#6258). nil installs no policy; see IntentGate for the semantics.
	IntentGate *IntentGate
	// ReviewGate is the swarm-review policy trySweepSelfAuthoredPR evaluates
	// on the App's own PRs (#12592). nil installs no policy; see ReviewGate.
	ReviewGate *ReviewGate
	// HumanChangeRequests receives a trusted maintainer's CHANGES_REQUESTED
	// review on a hive-authored PR head so the review planner can kick the
	// author agent with it (hivecommons/hive#13041). nil still parks the PR
	// at fixing; it just records nothing for the planner.
	HumanChangeRequests review.HumanChangeRequestStore
	// HumanMergePaths returns the live auto_merge.human_merge_paths patterns
	// for an owner/repo. Every sweep lane refuses a PR touching one (#11038).
	// nil means no repo has any.
	HumanMergePaths func(repo string) []string
	// ReviewVerdictHold reports the review swarm's hold on a PR (#12374).
	// The self-authored and trusted-author sweep refuse a held PR whatever
	// review.require_approval says. nil means no verdict ever holds.
	ReviewVerdictHold ReviewVerdictHoldFunc
	// RecordReviewHoldRelease records a person's release of that hold so the
	// review pipeline and the dashboard read it too (#12962). nil records
	// nothing.
	RecordReviewHoldRelease ReviewHoldReleaseFunc
	// ScanCommitClosingKeywords makes the merge-ready gate also read the head's
	// commit messages for closing keywords that name another pull request
	// (hivecommons/hive#15025) or a held or parked issue (hivecommons/hive#27685).
	// It costs one commit-list read per head, and one issue read per sweep for
	// each number only a commit closes; false leaves the commits unread.
	ScanCommitClosingKeywords bool
	// HumanMergePinOnly returns the live, enabled
	// auto_merge.human_merge_pin_only exception for an owner/repo (#16266).
	// A qualifying pin-only PR by a trusted author is not held by
	// HumanMergePaths. nil, or false, means no exception.
	HumanMergePinOnly func(repo string) (config.PinOnlyException, bool)
	// HumanMergeOwnerApproval reports whether an owner/repo is listed in
	// auto_merge.human_merge_owner_approval: a trusted merger's explicit
	// approval of a PR's current head releases the HumanMergePaths refusal
	// there. nil, or false, keeps the refusal absolute.
	HumanMergeOwnerApproval func(repo string) bool
	// ResolveFixedBlockingOwnThreads is the fixed-blocking rule switch
	// (SetResolveFixedBlockingOwnThreads), and
	// FixedBlockingOwnThreadsVerifiedSince when the review prompts began
	// asking reviewers to re-check the hive's open blocking notes
	// (SetFixedBlockingOwnThreadsVerifiedSince). The rule needs both; nil
	// is off.
	ResolveFixedBlockingOwnThreads       func(repo string) bool
	FixedBlockingOwnThreadsVerifiedSince func(repo string) time.Time
	// DecisionGate returns the live auto_merge.decision_gate policy for an
	// owner/repo. Every lane that merges without a person holds a PR that
	// touches one of its paths, or wears the sentinel alert label, until a
	// person decides on the head. nil means the gate is off.
	DecisionGate func(repo string) DecisionGatePolicy
	// HumanMergeRule returns the live auto_merge.human_merge_title_prefixes /
	// human_merge_labels rule (hivecommons/hive#15442). Every lane and the
	// merge train skip a PR RequiresHumanMerge. nil means the defaults.
	HumanMergeRule func() prstage.HumanMergeRule
	// RequireCurrentBase returns the live current-base gate switch for an
	// owner/repo (hivecommons/hive#13634; since #15335 resolved from the
	// hive-wide default plus per-repo overrides via
	// config.AutoMergeConfig.RequireCurrentBaseFor). nil means off.
	RequireCurrentBase func(repo string) bool
	// ReviewRequestChanges reports whether owner/repo set
	// project.repo_policies[].review_event: request_changes
	// (hivecommons/hive#20137). On such a repo a trusted person's approval
	// of the current head dismisses the App's standing change request at
	// the start of every sweep pass, before the lanes read review state and
	// whether or not auto-merge is on for the repo. nil means off everywhere.
	ReviewRequestChanges func(repo string) bool
	// RequireCurrentBaseStrict reports whether owner/repo is explicitly
	// listed in auto_merge.require_current_base. A strict repo parks a head
	// the App cannot update; a repo gated only by the default merges the
	// green head as tested in that case, with one WARN per PR. nil means no
	// repo is strict.
	RequireCurrentBaseStrict func(repo string) bool
	// MergeForwardTrustedHuman returns the live
	// auto_merge.merge_forward_trusted_human membership for owner/repo
	// (hivecommons/hive#13636); nil means off.
	MergeForwardTrustedHuman func(repo string) bool
	// SelfAuthorizationHoldEnabled returns the live per-repo #5117 hold switch.
	// nil preserves the default-on behavior.
	SelfAuthorizationHoldEnabled      func(repo string) bool
	SelfAuthorizationHoldReleaseLimit int
	// RepoAutoMergeEnabled returns the live per-repo auto-merge switch. nil
	// preserves default-on behavior.
	RepoAutoMergeEnabled func(repo string) bool
	// RepoAutoMergeSwitchedOff reports a repo an owner switched off with
	// auto_merge: false at L6 (config.RepoAutoMergeSwitchedOff). Only such a
	// repo gets the observe-only staging pass (hivecommons/hive#17552);
	// below L6, where RepoAutoMergeEnabled is false everywhere, nothing is
	// staged. nil means no repo is observed.
	RepoAutoMergeSwitchedOff func(repo string) bool
	// RepoLanesEvaluate reports whether some driver's lanes evaluate repo's
	// PRs into the shared stage tracker: they merge there or run the
	// observe-only pass. The stage pass reads it only to decide which lanes
	// a weak opinion must wait for (missingStageLanes); it widens nothing a
	// lane merges or observes. It differs from this engine's own switch when
	// two drivers read the switch from different configs, as the governor's
	// sweep does while its snapshot lags the hive's config. nil means this
	// engine's lanes alone: RepoAutoMergeEnabled or the observe-only pass.
	RepoLanesEvaluate func(repo string) bool
	// QueueOnApproveAndUnhold returns the live per-repo
	// auto_merge.queue_on_approve_and_unhold opt-in at the hive's ACMM level
	// (hivecommons/hive#13629). repo is owner/repo. nil means off.
	QueueOnApproveAndUnhold func(repo string) bool
	// RepoOnGitHub reports whether a repo lives on GitHub (its forge.Kind, via
	// config.RepoOnGitHub). Every lane merges through the GitHub API, so a repo
	// on GitLab or Gitea is left out of the sweep rather than looked up on
	// GitHub under its slug (hivecommons/hive#14150). nil means every repo is
	// on GitHub.
	RepoOnGitHub func(repo string) bool
	// TrustedBotAuthors returns the live lower-cased set of bot logins whose
	// PRs the self-authored sweep merges alongside the App's own (see
	// config.AutoMergeConfig.TrustedBotAuthors). nil means App-only.
	TrustedBotAuthors func() map[string]bool
	// ReviewBotAuthors returns the live review.bot_authors patterns (exact
	// logins, or `*suffix` such as `*[bot]`). A PR one of those bots opened
	// is another bot's branch: when the reviewer asks for changes on it the
	// stage pass parks it at 085 (stagelabels.LaneReasonBotAuthorFinding)
	// instead of 071. nil leaves such a PR at 071.
	ReviewBotAuthors func() []string
	// TrustedBotSkipReview returns the live auto_merge.trusted_bot_skip_review
	// switch: the review swarm's verdict is advisory on the trusted-bot lane
	// (config.AutoMergeConfig.TrustedBotSkipsReview). nil means true.
	TrustedBotSkipReview func() bool
	// Promotions returns the live auto_merge.promotions rules for an
	// owner/repo (config.AutoMergeConfig.PromotionRulesFor): the
	// self-authored sweep's promotion lane (automerge_promotion_lane.go)
	// merges a pull request one of them names whose head tree is, read live,
	// exactly the source branch's tree. nil means no repository has one.
	Promotions func(repo string) []config.PromotionRule
	// PromotionBranches returns every configured auto_merge.promotions rule
	// for an owner/repo, whether or not the promotion lane runs. The write
	// guards read it: the hive never updates a branch a rule names. nil
	// falls back to Promotions.
	PromotionBranches func(repo string) []config.PromotionRule
	// BotTakeoverEnabled returns the live auto_merge.bot_takeover.enabled
	// switch: re-author a trusted github-actions[bot] PR whose
	// `pull_request` checks can never run (#12003). nil means off.
	BotTakeoverEnabled func() bool
	// OnTerminalHold is told, once per PR head, that the self-authored sweep
	// parked a PR on a terminal required-check hold (held for approval, never
	// started, never ran) that polling cannot cure. repo is "owner/name". The
	// caller hands such dependency-bot PRs to a person. nil means log only.
	OnTerminalHold func(repo string, number int, headSHA, reason string)
	// TrustedAuthorPolicy returns the live, operator opt-in policy for the
	// human-authored tier. nil or disabled means the tier is off.
	TrustedAuthorPolicy func() TrustedAuthorPolicy
	// TrustedAuthorizer reports whether a PR author holds the policy's required
	// authorized-users role. nil fails closed.
	TrustedAuthorizer TrustedAuthorizer
	// ContributorLanePolicy returns the live contributor-lane tier policy
	// (auto_merge.contributor_lane.*). nil means the tier is off.
	ContributorLanePolicy func() ContributorLanePolicy
	// CIAwareness returns the live auto_merge.ci_awareness policy
	// (automerge_ci_awareness.go): every lane's merge step waits for, or is
	// held by, every workflow run on the head, not only the required checks.
	// nil means off; cmd/hive installs the config-derived policy, which is on
	// by default.
	CIAwareness func() CIAwarenessPolicy
	// CIAwarenessCache overrides the process-wide cache of head run
	// listings and CI run-time statistics. nil shares it (tests set one).
	CIAwarenessCache *CIAwarenessCache
	// CIRerun returns the live auto_merge.ci_rerun policy
	// (automerge_unattended_ci_rerun.go). nil means off.
	CIRerun func() CIRerunPolicy
	// RequeueTurnsPerPass returns auto_merge.merge_train.requeue_turns_per_pass
	// (automerge_stranded_queue.go); config holds its default. nil means off.
	RequeueTurnsPerPass func() int
	// ForkPRAutomation returns the live fork-PR automation policy
	// (auto_merge.fork_prs.*). nil means both actions are off.
	ForkPRAutomation func() ForkPRAutomationPolicy
	// ContributorLaneVerdict reports the reviewer verdict for a PR head. nil
	// means no reviewer is configured, which satisfies the verdict gate.
	ContributorLaneVerdict ContributorLaneVerdictFunc
	// ContributorRegistryTier looks up a PR author's operator-set trust tier
	// in this hive's contributor registry for the contributor-lane registry
	// admission path. nil means only the claim-marker path admits.
	ContributorRegistryTier ContributorRegistryTierFunc
	// ContributorSoak overrides the process-wide soak tracker. nil shares
	// the package default so one-shot engines still soak across ticks.
	ContributorSoak *ContributorSoakTracker
	// HeadFirstSeen overrides the process-wide head-age tracker. nil shares
	// the package default so one-shot engines keep a head's pinned age.
	HeadFirstSeen *HeadFirstSeenTracker
	// HeldRunApprovals overrides where the contributor lane remembers its
	// held-run approval passes. nil uses the transport's process-wide
	// ledger (hgithub.Client.HeldRunApprovals) so a one-shot engine per
	// tick does not re-POST a refused approval every sweep.
	HeldRunApprovals *hgithub.HeldRunApprovals
	// InstallationPermission overrides how the lane reads the App
	// installation's grant for a permission (level, known). nil uses the
	// transport's InstallationPermission when it has one.
	InstallationPermission func(ctx context.Context, name string) (level string, known bool)
	// MergeQueueBases is the memory of base branches that refused a direct
	// merge as merge-queue-only. The hive passes one instance to every sweep
	// engine and to the merge-eligibility classifier, so a base one lane
	// learned is skipped by the others and not shown as merge-eligible.
	// nil gives the engine a private memory.
	MergeQueueBases *MergeQueueBases
	// SentinelLabel returns the configured sentinel alert label. The label also
	// travels through the transport's hold-label set, but the sweep names this
	// skip distinctly so operators can tell a sentinel block from an ordinary
	// hold in tick stats.
	SentinelLabel func() string
	// HiveSupersedingAutoMerge is the live auto_merge.hive_superseding.auto_merge
	// switch (owner rule: the hive's superseding copy of another PR
	// auto-merges with no operator decision). nil means on.
	HiveSupersedingAutoMerge func() bool
	// SentinelAcknowledgedBy returns the person whose approval acknowledged
	// the sentinel's findings on repo#number@head ("" when none stands),
	// for the superseder hard-stop; nil reads the review evidence bundle.
	SentinelAcknowledgedBy func(repo string, number int, head string) string
	// MinHeadAge is the youngest PR head commit age the sweep may merge when
	// the required-check set is not config-declared and fully green.
	MinHeadAge time.Duration
	Now        func() time.Time
	// StageLabelPolicy returns the live governor.labels.stage policy
	// (hivecommons/hive#12429). nil disables stage labelling entirely.
	StageLabelPolicy func() StageLabelPolicy
	// StageTracker collects per-PR lane observations for ApplyStageLabels;
	// nil shares the package default so one-shot lane engines feed one pass.
	StageTracker *StageTracker
	// StageStore persists stage timing (stalled/regressed); nil shares the
	// package default at stagelabels.StatePath.
	StageStore *stagelabels.Store
	// StageEngine configures the ADR-0025 reconciler ApplyStageLabels
	// routes every stage write through (hivecommons/hive#13008). Nil is the
	// default: stageengine.DefaultMode (enforce) over the transport's one
	// StageWriter; cmd/hive passes the process's shared Options so the mode
	// follows governor.labels.stage.engine.mode.
	StageEngine *stageengine.Options
	// ContributorNudge receives stage-072 nudges (hivecommons/hive#12436);
	// nil posts the GitHub comment only.
	ContributorNudge ContributorNudgeSink
	// CheckSummary reads a head's check digest for human-stage routing
	// (hivecommons/hive#12528); nil uses the GitHub client.
	CheckSummary CheckSummarizer
	// RateLimitCautious reports whether GitHub is pacing the hive after a
	// rate-limit refusal; nil reads the shared slow-start state.
	RateLimitCautious func() bool
	// OpenPRs is the forgestate cache the self-authored, trusted-author and
	// contributor lanes read instead of listing /pulls per tick
	// (hivecommons/hive#13377). With it set the lanes run event-driven: a
	// SweepTrigger notification evaluates the named PRs and a periodic floor
	// pass covers lost deliveries; the merge step reads the PR through with
	// a freshness bound and never acts on a stale snapshot. nil keeps the
	// listing ticker.
	OpenPRs OpenPRSource
	// SweepTrigger is the trigger webhook deliveries notify; nil with OpenPRs
	// set builds one, reachable through Engine.Trigger.
	SweepTrigger *SweepTrigger
	// VerdictTrigger names pull requests whose review just finished. The
	// sweep evaluates them at once, beside whatever pass is running
	// (automerge_verdict_pass.go); nil leaves them to the regular passes.
	VerdictTrigger *SweepTrigger
	// MergeTrain returns the live auto_merge.merge_train.* policy
	// (hivecommons/hive#15117); nil means DefaultMergeTrainPolicy.
	MergeTrain func() MergeTrainPolicy
	// BranchUpdates returns the live auto_merge.branch_updates.* policy
	// (hivecommons/hive#26219); nil means DefaultBranchUpdatePolicy.
	BranchUpdates func() BranchUpdatePolicy
	// PriorityItems returns the hive's one priority-items classifier
	// (hub.priority_items, hivecommons/hive#26224), built for the call. The
	// merge order reads it (mergeOrderOf). nil, or a nil
	// or inactive classifier, means no pull request is a priority item.
	PriorityItems func() *hgithub.PriorityItemClassifier
	// MergeTrainEnabled is the on/off-only form of MergeTrain kept for
	// callers wired before the policy existed (#15149); ignored when
	// MergeTrain is set.
	MergeTrainEnabled func() bool
	// NativeMergeQueue returns the live auto_merge.native_merge_queue.*
	// policy (hivecommons/hive#15198); nil means off, so no lane probes,
	// enqueues or withdraws a native merge queue entry.
	NativeMergeQueue func() NativeMergeQueuePolicy
	// TrainPullRequest returns the live auto_merge.train_pull_request.*
	// policy (hivecommons/hive#26268); nil means off, so no lane builds,
	// adopts, reconciles or merges a train pull request.
	TrainPullRequest func() TrainPullRequestPolicy
	// RebaseResolver receives the train's rebase-resolve requests for a
	// conflicting PR; nil leaves a dirty front on its conflicting path.
	RebaseResolver RebaseResolver
	// RebaseEpisode reads the fixer's rebase-resolve episode for a PR (the
	// pkg/rebasemerge attempts ledger through cmd/hive): the adoption lane
	// parks a copy whose episode is exhausted at 085 instead of leaving it
	// on its fixing stage (hivecommons/hive#15307). nil reads as no episode.
	RebaseEpisode func(repo string, number int) (RebaseEpisode, bool)
	// FixDispatchStatus reads the review fixer's standing on a PR head from
	// the dispatch state (review.FixDispatchStatusFor through cmd/hive): a
	// hive PR whose fixer is exhausted parks at 085 instead of reading
	// "Fixing" with nobody on it (hivecommons/hive#15744). nil reads as
	// unknown and leaves the fixing stage alone.
	FixDispatchStatus func(repo string, number int, head string) (review.FixDispatchStatus, bool)
	// HotspotRecorder receives the merge train's PR file lists and the
	// conflicts it asks the resolver to repair, so the merge-hotspot
	// advisor (pkg/hotspot) derives its evidence without polling GitHub
	// again; nil records nothing.
	HotspotRecorder          HotspotRecorder
	IntegrationFilesObserved func(repo, head string, files []string)
	// PROverlap returns the live auto_merge.pr_overlap.* policy and
	// PROverlapRecorder receives every listed head and its file list for the
	// early head comparison (automerge_pr_overlap.go, hivecommons/hive#26250);
	// a nil recorder reads nothing extra.
	PROverlap         func() PROverlapPolicy
	PROverlapRecorder PROverlapRecorder
	// isolatedSweepMemory gives the engine a sweep memory of its own
	// instead of the transport's shared one: a read-only evaluation must
	// not mark a head as tried (automerge_sweep_memory.go).
	isolatedSweepMemory bool
	// observeOnly builds the engine for a lane's observe-only pass on a
	// repo whose auto-merge is off (automerge_observe_only.go): it records
	// stage evidence and refuses every write.
	observeOnly bool
	// SelfSatisfyPolicy returns the live governor.merge_gate_self_satisfy_*
	// policy (automerge_self_satisfy.go). nil means the pass is off, so an
	// engine built without cmd/hive's wiring never labels anything. cmd/hive
	// installs the config-derived policy, which is on by default.
	SelfSatisfyPolicy func() SelfSatisfyPolicy
	// OneRuleSettings is the configured one-rule settings the Activity
	// Monitor's rows read (config.DecisionsConfig.OneRuleSettings); the
	// self-satisfaction pass asks askpolicy.MergeReady under them, so an
	// operator's tuned settings reach the labelling exactly as they reach
	// the row's text. nil uses askpolicy.DefaultSettings.
	OneRuleSettings func() askpolicy.Settings
	// SelfSatisfyAudit receives one record per PR the pass labelled (repo,
	// PR, head and the labels applied), for the audit log.
	SelfSatisfyAudit func(SelfSatisfyEvent)
}

// Engine owns the automerge sweep policy state.
type Engine struct {
	basePreparation *BasePreparationStore
	// preparationOwnerTurns throttles the turns other lanes give a
	// self-authored preparation owner; nil uses the process-shared memo.
	preparationOwnerTurns *preparationOwnerTurns
	// preparationOwnerLeaseWait and preparationOwnerLeasePoll bound how long a
	// preparation owner waits for a busy destination guard; zero uses the
	// defaults (automerge_preparation_owner_turn.go).
	preparationOwnerLeaseWait time.Duration
	preparationOwnerLeasePoll time.Duration
	// laneGuardWait and laneGuardPassWait bound how long a lane pass waits
	// for a busy destination guard, for one pull request and in all; zero
	// uses the defaults (automerge_lane_guard_wait.go).
	laneGuardWait     time.Duration
	laneGuardPassWait time.Duration
	transport         Transport
	gh                *gh.Client
	logger            *slog.Logger

	inactiveQueueMu   sync.Mutex
	inactiveQueueLast map[string]time.Time

	// claimantsMu / claimants: the full open-PR list the legacy (no
	// forge-state source) /pulls listing returned per owner/name this
	// pass, kept before any event narrowing so the same-issue claim gate
	// sees every claimant (hivecommons/hive#15810).
	claimantsMu sync.Mutex
	claimants   map[string][]*gh.PullRequest

	nativeMergeQueuePolicy func() NativeMergeQueuePolicy
	trainPullRequestPolicy func() TrainPullRequestPolicy
	// trainPRMarkWait and trainPRMarkPoll override trainPRMemberMarkWait and
	// trainPRMemberMarkPoll; zero keeps them.
	trainPRMarkWait, trainPRMarkPoll time.Duration
	integrationAdmission             func(context.Context, string, *gh.PullRequest) (string, error)
	integrationExecution             IntegrationExecutionHook
	integrationOptions               Options
	nativeQueueProbeMu               sync.Mutex
	nativeQueueProbes                map[string]nativeQueueProbe
	// nativeQueueVouches records which lanes vouch for a PR's queue entry;
	// nil shares the process-wide set (automerge_native_queue_vouch.go).
	nativeQueueVouches *nativeQueueVouches

	selfSkipWarnedMu sync.Mutex
	selfSkipWarned   map[string]struct{}

	// contributorUnsearchable maps author|owner/repo to the time until which
	// contributorMergedRepos leaves that pair out of its search, after
	// GitHub refused to search it (see automerge_contributor_unsearchable.go).
	// contributorUnsearchableWarned holds the "author:<login>" and
	// "repo:<owner/repo>" keys a refusal has already warned for, so the
	// author × repository product logs WARN at most once per side.
	contributorUnsearchableMu     sync.Mutex
	contributorUnsearchable       map[string]time.Time
	contributorUnsearchableWarned map[string]bool

	mergerAuthzMu sync.RWMutex
	// humanReturnChecked remembers, per PR key, the head whose worn
	// 071/072 label was already attributed (see foldHumanReturnLabel), so
	// the label events are read once per head, not every pass.
	humanReturnCheckedMu sync.Mutex
	humanReturnChecked   map[string]string
	// duplicateFixChecked remembers, per PR key, the head whose
	// duplicate-fix settlement was last read (see
	// duplicateFixSupersededOnHead): the notice is head-independent state,
	// but a head that changes re-reads it, so the 07x interrupt guard sees
	// a settlement that landed between pushes without walking comments on
	// every pass. A cached keeper is not the whole answer — it only stands
	// while the keeper is still open, re-checked fresh each pass, so a
	// settlement voided by its keeper closing yields without a head move.
	duplicateFixCheckedMu sync.Mutex
	duplicateFixChecked   map[string]duplicateFixCheck
	mergerAuthz           MergerAuthorizer

	// maintainerPerm caches a PR author's permission on the PR's
	// repository (authorRepoAccess): adoption never takes over a
	// maintainer's own PR, and the trusted contributor idle clock never
	// flags a PR whose author can push to the repository.
	maintainerPermMu sync.Mutex
	maintainerPerm   map[string]maintainerPermEntry

	requiredChecksMu      sync.RWMutex
	requiredChecks        map[string]bool
	requiredChecksForRepo func(repo string) (map[string]bool, bool)

	approvalDesk hgithub.ApprovalDeskHook
	mutation     effects.Boundary

	intentGateMu sync.RWMutex
	intentGate   *IntentGate
	reviewGateMu sync.RWMutex
	reviewGate   *ReviewGate

	humanChangeRequests review.HumanChangeRequestStore
	// baseRefresh memoises whether a PR head is the hive's own base refresh
	// of the head a decision was recorded on (automerge_decision_carry.go).
	baseRefresh hgithub.BaseRefreshChecker
	// approvalReach memoises whether a trusted approving review reaches a
	// head (automerge_review_head_binding.go).
	approvalReach approvalReachCache
	// headSightings overrides the process-wide first-sighting record of PR
	// heads (head_sightings.go); nil shares it.
	headSightings *HeadSightings

	// carriedFenceDropLogged remembers the PR heads whose carried diff
	// fence was dropped, so the drop is logged once per head
	// (automerge_adoption_fence.go).
	carriedFenceDropMu     sync.Mutex
	carriedFenceDropLogged map[string]bool

	humanMergePathsMu sync.RWMutex
	humanMergePaths   func(repo string) []string

	// resolveFixedBlockingOwnThreads is the per-repo fixed-blocking rule
	// switch for the hive's own review threads
	// (automerge_review_threads.go); nil is off.
	resolveFixedBlockingOwnThreadsMu sync.RWMutex
	resolveFixedBlockingOwnThreads   func(repo string) bool
	// fixedBlockingOwnThreadsVerifiedSince is when the review prompts began
	// asking reviewers to re-check the hive's open blocking notes; nil or
	// zero means no approval counts for the rule.
	fixedBlockingOwnThreadsVerifiedSince func(repo string) time.Time

	reviewVerdictHold       ReviewVerdictHoldFunc
	recordReviewHoldRelease ReviewHoldReleaseFunc
	humanMergePinOnlyMu     sync.RWMutex
	humanMergePinOnly       func(repo string) (config.PinOnlyException, bool)
	humanMergeOwnerApproval func(repo string) bool

	// decisionGatePolicy is the live auto_merge.decision_gate lookup
	// (automerge_decision_gate.go); nil means the gate is off.
	decisionGateMu     sync.RWMutex
	decisionGatePolicy func(repo string) DecisionGatePolicy

	humanMergeRuleMu sync.RWMutex
	humanMergeRule   func() prstage.HumanMergeRule

	requireCurrentBase       func(repo string) bool
	reviewRequestChanges     func(repo string) bool
	requireCurrentBaseStrict func(repo string) bool
	mergeForwardTrustedHuman func(repo string) bool

	// changeRequestClearSeen remembers, per "owner/repo#number", the PR's
	// updated_at when the request-changes clear last read its reviews and
	// left nothing to retry (automerge_request_changes_clear.go).
	changeRequestClearMu   sync.Mutex
	changeRequestClearSeen map[string]changeRequestClearMark

	currentBaseFallbackWarnedMu sync.Mutex
	currentBaseFallbackWarned   map[string]struct{}

	selfAuthorizationHoldEnabled      func(repo string) bool
	selfAuthorizationHoldReleaseLimit int
	repoAutoMergeEnabled              func(repo string) bool
	repoAutoMergeSwitchedOff          func(repo string) bool
	repoLanesEvaluateFn               func(repo string) bool
	queueOnApproveAndUnhold           func(repo string) bool
	repoOnGitHub                      func(repo string) bool
	trustedBotAuthors                 func() map[string]bool
	reviewBotAuthors                  func() []string
	trustedBotSkipReview              func() bool
	promotions                        func(repo string) []config.PromotionRule
	promotionBranches                 func(repo string) []config.PromotionRule
	promotionRoutesMu                 sync.Mutex
	promotionRoutes                   map[string]promotionRoute
	botTakeoverEnabledFn              func() bool
	onTerminalHold                    func(repo string, number int, headSHA, reason string)
	trustedAuthorPolicy               func() TrustedAuthorPolicy
	trustedAuthorizer                 TrustedAuthorizer
	contributorLanePolicy             func() ContributorLanePolicy
	ciAwarenessPolicy                 func() CIAwarenessPolicy
	ciAwarenessCache                  *CIAwarenessCache
	ciRerunPolicy                     func() CIRerunPolicy
	requeueTurnsPerPass               func() int
	contributorRegistryTier           ContributorRegistryTierFunc
	contributorLaneVerdict            ContributorLaneVerdictFunc
	contributorSoak                   *ContributorSoakTracker
	headFirstSeen                     *HeadFirstSeenTracker
	sentinelLabel                     func() string
	hiveSupersedingAutoMerge          func() bool
	sentinelAcknowledgedBy            func(repo string, number int, head string) string
	minHeadAge                        time.Duration
	now                               func() time.Time
	evaluatedHeadsMu                  sync.Mutex
	evaluatedHeads                    map[string]string
	// dcoGateHeads keeps, per PR, whether the last CI walk of a head saw a
	// DCO context (contributorDCOGate reads it; the stage tracker's copy is
	// drained every pass).
	dcoGateHeadsMu                   sync.Mutex
	dcoGateHeads                     map[string]dcoGateSeen
	requiredChecksFallbackWarnedMu   sync.Mutex
	requiredChecksFallbackWarned     map[string]bool
	requiredCheckNeverReportedWarned map[string]time.Time
	// heldRunApprovals is the shared per-PR-head map for bot takeovers and
	// autofix-pushed Dependabot heads (historic name; not workflow approvals).
	heldRunApprovalsMu sync.Mutex
	heldRunApprovals   map[string]bool
	// heldRuns is the process-wide record of the contributor lane's
	// held-run approval passes (Options.HeldRunApprovals);
	// installationPermission reads the App's grants for its retry rule.
	heldRuns               *hgithub.HeldRunApprovals
	installationPermission func(ctx context.Context, name string) (string, bool)
	// workflowApprovalCommands records the first time this process saw and
	// commented /ok-to-test for a PR head. The mutation boundary dedupes the
	// actual comment across restarts; this clock drives the missing-caller grace.
	workflowApprovalCommandsMu sync.Mutex
	workflowApprovalCommands   map[string]time.Time
	// workflowApprovalScans is the last time this process read a PR's
	// comments for the hive's own /ok-to-test posts and the merge bot's
	// rejection reply; workflowApprovalUntrusted remembers PRs whose merge
	// bot refused the App so no later head posts again (per PR, not head).
	// workflowApprovalWorkflowChecks caches whether a repository carries
	// the hive-ok-to-test workflow (automerge_held_runs.go).
	workflowApprovalScans          map[string]time.Time
	workflowApprovalUntrusted      map[string]bool
	workflowApprovalWorkflowChecks map[string]okToTestWorkflowCheck
	// prowRefusals is the repository-level memory that Prow refuses the
	// App's /ok-to-test (automerge_prow_refusal_memory.go).
	prowRefusals map[string]prowRefusalMemo
	// unauthorized remembers, per PR, the head and step this process marked
	// `hive:unauthorized` for, so the same head logs once and the mark
	// clears when the step is done; unauthorizedLabelReady remembers the
	// repositories whose label is provisioned (automerge_unauthorized.go).
	unauthorizedMu         sync.Mutex
	unauthorized           map[string]unauthorizedState
	unauthorizedLabelReady map[string]bool
	// mergeQueueBases remembers base branches whose ruleset refused a direct
	// merge as merge-queue-only, so the self-authored sweep stops re-issuing
	// a REST merge that cannot succeed (hivecommons/hive#14068).
	mergeQueueBasesMu sync.Mutex
	mergeQueueBases   *MergeQueueBases
	// sweepMemory is what the lanes remember across sweeps: merge-forward
	// and refused update-branch marks per head, the merges GitHub refused
	// (automerge_merge_refusal.go) and the holds already logged. New shares
	// it through the transport so the one-shot engine each tick builds
	// keeps it (automerge_sweep_memory.go).
	sweepMemoryOnce sync.Once
	sweepMemory     *sweepMemory
	// adoptionOriginalChecks throttles the self lane's lookup of an
	// adoption PR's original (automerge_adoption_original.go).
	adoptionOriginalChecksMu sync.Mutex
	adoptionOriginalChecks   map[string]time.Time
	// scanCommitClosingKeywords, closingNonPRTargets (repo#N known not to
	// be a pull request → expiry, zero for none) and closingCommitRefs (repo#PR@head → numbers its commit
	// messages close) serve the closing-link gate
	// (automerge_closing_link.go).
	scanCommitClosingKeywords bool
	closingLinkMu             sync.Mutex
	closingNonPRTargets       map[string]time.Time
	closingCommitRefs         map[string][]int
	// contributorMergedReposCache keeps contributorMergedRepos' per-author
	// search result across sweeps (automerge_contributor_lane.go).
	contributorMergedReposMu    sync.Mutex
	contributorMergedReposCache map[string]contributorMergedReposEntry

	stageLabelPolicy func() StageLabelPolicy
	stageTracker     *StageTracker
	stageStore       *stagelabels.Store
	stageEngine      *stageengine.Options
	// stageChangeEmitter reports observed PR stage moves to the hook
	// dispatcher (automerge_stage_notify.go). nil falls back to the
	// process-wide hooks emitter, which is what production uses; tests set
	// it to a fake so they see the events without a dispatcher.
	stageChangeEmitter StageChangeEmitter
	// stallSeen remembers the stalled flag each PR last reported. nil shares
	// the process-wide tracker, since every sweep builds a fresh Engine and
	// the map must survive across passes to report a flip.
	stallSeen         *stageStallSeen
	contributorNudge  ContributorNudgeSink
	checkSummary      CheckSummarizer
	rateLimitCautious func() bool

	openPRs      OpenPRSource
	sweepTrigger *SweepTrigger
	// sweepFloor overrides automergeSweepFloorInterval (tests only).
	sweepFloor time.Duration
	// sweepClock records the lanes' passes for the dashboard (sweep_clock.go).
	sweepClock *SweepClock
	// lanesOnly keeps a pass to the merge lanes and the stage labels
	// (automerge_verdict_pass.go).
	lanesOnly bool
	// verdictPassSettle overrides how long a verdict pass waits before it
	// starts; zero means the default. Tests shorten it.
	verdictPassSettle time.Duration

	mergeTrainPolicy         func() MergeTrainPolicy
	branchUpdatePolicy       func() BranchUpdatePolicy
	priorityItems            func() *hgithub.PriorityItemClassifier
	rebaseResolver           RebaseResolver
	rebaseEpisode            func(repo string, number int) (RebaseEpisode, bool)
	fixDispatch              func(repo string, number int, head string) (review.FixDispatchStatus, bool)
	hotspotRecorder          HotspotRecorder
	integrationFilesObserved func(repo, head string, files []string)
	// observeOnly: see Options.observeOnly. The write helpers check it.
	observeOnly bool

	// selfSatisfyPolicyFn is the live Prow merge-gate self-satisfaction
	// policy; selfSatisfyApplied remembers, per PR, the head the pass last
	// labelled so a new push re-arms only after the soak (see
	// automerge_self_satisfy.go).
	selfSatisfyPolicyFn func() SelfSatisfyPolicy
	selfSatisfyAudit    func(SelfSatisfyEvent)
	// oneRuleSettingsFn is the configured one-rule settings the pass's
	// ready ask reads (Options.OneRuleSettings); nil uses the defaults.
	oneRuleSettingsFn  func() askpolicy.Settings
	selfSatisfyMu      sync.Mutex
	selfSatisfyApplied map[string]string

	mergeTrainState

	// forkPRAutomation is the live auto_merge.fork_prs policy (nil: off).
	forkPRAutomation func() ForkPRAutomationPolicy
	// forkOKToTestApplied remembers, per owner/repo#number, the head whose
	// `ok-to-test` label this process applied, so a later pass on the same
	// head writes nothing and a force-push earns exactly one new label.
	forkOKToTestMu      sync.Mutex
	forkOKToTestApplied map[string]string
}

// New returns an automerge sweep engine over a GitHub transport client.
func New(transport Transport, opts Options) *Engine {
	var ghClient *gh.Client
	if transport != nil {
		ghClient = transport.GoGitHub()
	}
	e := &Engine{
		basePreparation:                   opts.BasePreparation,
		transport:                         transport,
		gh:                                ghClient,
		logger:                            opts.Logger,
		sweepClock:                        defaultSweepClock,
		mergerAuthz:                       opts.MergerAuthorizer,
		requiredChecks:                    opts.RequiredChecks,
		requiredChecksForRepo:             opts.RequiredChecksForRepo,
		approvalDesk:                      opts.ApprovalDesk,
		mutation:                          opts.MutationBoundary,
		intentGate:                        opts.IntentGate,
		reviewGate:                        opts.ReviewGate,
		humanChangeRequests:               opts.HumanChangeRequests,
		humanMergePaths:                   opts.HumanMergePaths,
		reviewVerdictHold:                 opts.ReviewVerdictHold,
		recordReviewHoldRelease:           opts.RecordReviewHoldRelease,
		scanCommitClosingKeywords:         opts.ScanCommitClosingKeywords,
		humanMergePinOnly:                 opts.HumanMergePinOnly,
		humanMergeOwnerApproval:           opts.HumanMergeOwnerApproval,
		resolveFixedBlockingOwnThreads:    opts.ResolveFixedBlockingOwnThreads,
		decisionGatePolicy:                opts.DecisionGate,
		humanMergeRule:                    opts.HumanMergeRule,
		requireCurrentBase:                opts.RequireCurrentBase,
		branchUpdatePolicy:                opts.BranchUpdates,
		reviewRequestChanges:              opts.ReviewRequestChanges,
		requireCurrentBaseStrict:          opts.RequireCurrentBaseStrict,
		mergeForwardTrustedHuman:          opts.MergeForwardTrustedHuman,
		selfAuthorizationHoldEnabled:      opts.SelfAuthorizationHoldEnabled,
		selfAuthorizationHoldReleaseLimit: opts.SelfAuthorizationHoldReleaseLimit,
		repoAutoMergeEnabled:              opts.RepoAutoMergeEnabled,
		repoAutoMergeSwitchedOff:          opts.RepoAutoMergeSwitchedOff,
		repoLanesEvaluateFn:               opts.RepoLanesEvaluate,
		queueOnApproveAndUnhold:           opts.QueueOnApproveAndUnhold,
		repoOnGitHub:                      opts.RepoOnGitHub,
		trustedBotAuthors:                 opts.TrustedBotAuthors,
		reviewBotAuthors:                  opts.ReviewBotAuthors,
		trustedBotSkipReview:              opts.TrustedBotSkipReview,
		promotions:                        opts.Promotions,
		promotionBranches:                 opts.PromotionBranches,
		rateLimitCautious:                 opts.RateLimitCautious,
		botTakeoverEnabledFn:              opts.BotTakeoverEnabled,
		onTerminalHold:                    opts.OnTerminalHold,
		trustedAuthorPolicy:               opts.TrustedAuthorPolicy,
		trustedAuthorizer:                 opts.TrustedAuthorizer,
		contributorLanePolicy:             opts.ContributorLanePolicy,
		ciAwarenessPolicy:                 opts.CIAwareness,
		ciAwarenessCache:                  opts.CIAwarenessCache,
		ciRerunPolicy:                     opts.CIRerun,
		requeueTurnsPerPass:               opts.RequeueTurnsPerPass,
		contributorLaneVerdict:            opts.ContributorLaneVerdict,
		forkPRAutomation:                  opts.ForkPRAutomation,
		forkOKToTestApplied:               make(map[string]string),
		contributorRegistryTier:           opts.ContributorRegistryTier,
		contributorSoak:                   opts.ContributorSoak,
		headFirstSeen:                     opts.HeadFirstSeen,
		mergeQueueBases:                   opts.MergeQueueBases,
		sentinelLabel:                     opts.SentinelLabel,
		hiveSupersedingAutoMerge:          opts.HiveSupersedingAutoMerge,
		sentinelAcknowledgedBy:            opts.SentinelAcknowledgedBy,
		minHeadAge:                        opts.MinHeadAge,
		now:                               opts.Now,
		stageLabelPolicy:                  opts.StageLabelPolicy,
		stageTracker:                      opts.StageTracker,
		stageStore:                        opts.StageStore,
		stageEngine:                       opts.StageEngine,
		contributorNudge:                  opts.ContributorNudge,
		checkSummary:                      opts.CheckSummary,
		openPRs:                           opts.OpenPRs,
		sweepTrigger:                      opts.SweepTrigger,
		mergeTrainPolicy:                  mergeTrainPolicyOption(opts),
		priorityItems:                     opts.PriorityItems,
		nativeMergeQueuePolicy:            opts.NativeMergeQueue,
		trainPullRequestPolicy:            opts.TrainPullRequest,
		integrationAdmission:              opts.IntegrationAdmission,
		integrationExecution:              opts.IntegrationExecution,
		integrationOptions:                opts,
		rebaseResolver:                    opts.RebaseResolver,
		rebaseEpisode:                     opts.RebaseEpisode,
		fixDispatch:                       opts.FixDispatchStatus,
		hotspotRecorder:                   opts.HotspotRecorder,
		integrationFilesObserved:          opts.IntegrationFilesObserved,
		mergeTrainState:                   mergeTrainState{prOverlapPolicy: opts.PROverlap, prOverlap: opts.PROverlapRecorder},
		observeOnly:                       opts.observeOnly,
		selfSatisfyPolicyFn:               opts.SelfSatisfyPolicy,
		selfSatisfyAudit:                  opts.SelfSatisfyAudit,
		oneRuleSettingsFn:                 opts.OneRuleSettings,
		selfSatisfyApplied:                make(map[string]string),
		evaluatedHeads:                    make(map[string]string),
		requiredChecksFallbackWarned:      make(map[string]bool),
		requiredCheckNeverReportedWarned:  make(map[string]time.Time),
	}
	e.fixedBlockingOwnThreadsVerifiedSince = opts.FixedBlockingOwnThreadsVerifiedSince
	if e.now == nil {
		e.now = time.Now
	}
	if e.contributorSoak == nil {
		e.contributorSoak = sharedContributorSoak
	}
	if e.headFirstSeen == nil {
		e.headFirstSeen = sharedHeadFirstSeen
	}
	e.heldRuns = opts.HeldRunApprovals
	if e.heldRuns == nil {
		if provider, ok := transport.(interface {
			HeldRunApprovals() *hgithub.HeldRunApprovals
		}); ok {
			e.heldRuns = provider.HeldRunApprovals()
		}
	}
	if e.heldRuns == nil {
		e.heldRuns = &hgithub.HeldRunApprovals{}
	}
	e.installationPermission = opts.InstallationPermission
	if e.installationPermission == nil {
		if provider, ok := transport.(interface {
			InstallationPermission(ctx context.Context, name string) (string, bool)
		}); ok {
			e.installationPermission = provider.InstallationPermission
		}
	}
	if e.sweepTrigger == nil {
		// Always present: with the forgestate cache the event-driven loop
		// drains it; without, the legacy ticker loop still selects on it so
		// a webhook CI-failure nudge (SweepNudge) runs a targeted pass now
		// instead of on the next tick. A nil source only disables
		// NotifyHead's SHA lookup.
		e.sweepTrigger = NewSweepTrigger(e.openPRs)
	}

	if e.mutation == nil {
		if provider, ok := transport.(interface{ MutationBoundary() effects.Boundary }); ok {
			e.mutation = provider.MutationBoundary()
		}
	}
	if !opts.isolatedSweepMemory {
		e.sweepMemory = sharedSweepMemory(transport)
	}
	return e
}

func (c *Engine) ready() bool {
	return c != nil && c.transport != nil && c.gh != nil
}

func (c *Engine) repoAutoMergeAllowed(repo string) bool {
	if c == nil || c.repoAutoMergeEnabled == nil {
		return true
	}
	return c.repoAutoMergeEnabled(repo)
}

// repoObservedOnly reports whether the lanes stage repo without merging on
// it: an owner switched its auto-merge off at L6. A repo auto-merge refuses
// for any other reason (below L6, bad merge_strategy) is skipped as before.
func (c *Engine) repoObservedOnly(repo string) bool {
	if c == nil || c.repoAutoMergeSwitchedOff == nil || c.repoAutoMergeAllowed(repo) {
		return false
	}
	return c.repoAutoMergeSwitchedOff(repo)
}

// repoLanesEvaluate reports whether some driver's lanes evaluate repo's PRs
// into the stage tracker (Options.RepoLanesEvaluate). With no such callback
// it is this engine's own reading: the lanes merge there
// (repoAutoMergeAllowed) or observe it (repoObservedOnly).
func (c *Engine) repoLanesEvaluate(repo string) bool {
	if c == nil {
		return false
	}
	if c.repoLanesEvaluateFn != nil {
		return c.repoLanesEvaluateFn(repo)
	}
	return c.repoAutoMergeAllowed(repo) || c.repoObservedOnly(repo)
}

// activeRepos is Repositories() minus the repos under an operator pause
// (#6203) and minus the repos that live on another forge (#14150). The pause
// narrowing lives behind an optional transport capability, the same shape New
// uses for MutationBoundary: a transport that does not know about pauses (the
// sweep's own fakes) keeps its full repository list, so pause support is
// additive rather than a Transport-interface break.
func (c *Engine) activeRepos() []string {
	if c == nil || c.transport == nil {
		return nil
	}
	var repos []string
	if provider, ok := c.transport.(interface{ ActiveRepositories() []string }); ok {
		repos = provider.ActiveRepositories()
	} else {
		repos = c.transport.Repositories()
	}
	if c.repoOnGitHub == nil {
		return repos
	}
	out := make([]string, 0, len(repos))
	for _, repo := range repos {
		if !c.repoOnGitHub(repo) {
			continue
		}
		out = append(out, repo)
	}
	return out
}

// SweepQueuedAutoMerges consumes queued automerge requests using a one-shot engine.
func SweepQueuedAutoMerges(ctx context.Context, transport Transport, opts Options, sweepOpts AutoMergeSweepOptions) (*AutoMergeSweepResult, error) {
	return New(transport, opts).SweepQueuedAutoMerges(ctx, sweepOpts)
}

// StartSelfAuthoredAutoMergeSweep starts the self-authored sweep using caller-owned options.
// The returned channel closes once the sweep loop has exited (see the Engine
// method).
func StartSelfAuthoredAutoMergeSweep(ctx context.Context, transport Transport, maxMerges int, acmmAllowed bool, acmmLevel *int, opts Options) <-chan struct{} {
	return New(transport, opts).StartSelfAuthoredAutoMergeSweep(ctx, maxMerges, acmmAllowed, acmmLevel)
}

func SweepTrustedAuthorAutoMerges(ctx context.Context, transport Transport, opts Options, sweepOpts AutoMergeSweepOptions) (*AutoMergeSweepResult, error) {
	return New(transport, opts).SweepTrustedAuthorAutoMerges(ctx, sweepOpts)
}

// SweepContributorLaneAutoMerges runs the contributor-lane tier on a one-shot
// engine. Soak state is shared process-wide (see ContributorSoakTracker), so
// a one-shot engine per tick still observes the soak.
func SweepContributorLaneAutoMerges(ctx context.Context, transport Transport, opts Options, sweepOpts AutoMergeSweepOptions) (*AutoMergeSweepResult, error) {
	return New(transport, opts).SweepContributorLaneAutoMerges(ctx, sweepOpts)
}

// selfMergeMinACMMLevel mirrors config.SelfMergeMinACMMLevel. It is duplicated
// rather than imported so this package keeps no dependency on pkg/config
// (hivecommons/hive#5953 phase 1); config_parity_test.go pins the two equal so
// they cannot drift silently.
const selfMergeMinACMMLevel = 6

// SelfMergeMinACMMLevel is the minimum ACMM level for self-authored automerge.
const SelfMergeMinACMMLevel = selfMergeMinACMMLevel

const DefaultAutoMergeSweepMaxMerges = 3

const releaseInProgressStatusContext = "release-in-progress"
const releaseInProgressMaxAge = 10 * time.Minute

// selfAuthoredAutoMergeSweepInterval is how often
// StartSelfAuthoredAutoMergeSweep re-scans the App's own open PRs. Matches
// the human-queue merge-request watcher's cadence (mergeRequestPollInterval):
// merges are latency-sensitive (an eligible PR should land quickly) but a
// tight loop risks GitHub secondary rate limits across every managed repo.
const selfAuthoredAutoMergeSweepInterval = 10 * time.Second

// selfAuthoredSweepCautionInterval is the floor the self-authored sweep tick
// backs off to while the GitHub slow-start caution window is engaged. The
// sweep is housekeeping: after a rate-limit refusal its 10s cadence was the
// largest single feeder of the pacing queue the governor's enumeration was
// starved behind (2026-10-21). The adaptive interval resumes when caution
// ends.
const selfAuthoredSweepCautionInterval = time.Minute

// selfAuthoredSweepTickBudget is how long one sweep tick may reasonably wait
// for its first pacing slot; a deeper queue sheds the tick.
const selfAuthoredSweepTickBudget = 5 * time.Second

// cautionSweepInterval returns the tick to use while cautious: the adaptive
// interval, floored at selfAuthoredSweepCautionInterval.
func cautionSweepInterval(interval time.Duration) time.Duration {
	if interval < selfAuthoredSweepCautionInterval {
		return selfAuthoredSweepCautionInterval
	}
	return interval
}

// lowPriority tags ctx as housekeeping for the slow-start pacer unless the
// caller already chose a class.
func lowPriority(ctx context.Context) context.Context {
	if hgithub.PacingClassOf(ctx) != hgithub.PacingNormal {
		return ctx
	}
	return hgithub.WithPacingClass(ctx, hgithub.PacingLow)
}

// mergeDecisionPriority lifts one candidate PR's evaluation and merge out of
// the low pacing class the lane loop runs at. The lanes stay housekeeping
// where it matters: the tick or floor pass still yields to a deep queue
// (ShedLowPriorityTick) and backs off to its caution floor, and the
// pre-candidate reads stay low. But once a PR passed the cheap prefilter,
// shedding its status / check-run read is not load shedding, it is a missed
// merge: on the projectbluefin hive (2026-10-28) an approved, 19/19-green
// finpilot#599 was skipped with reason "status-check" ("request shed … class
// low, queue 5.454s ahead, limit 5s") pass after pass for the whole caution
// window. The lanes evaluate candidates one request at a time, so normal
// class adds at most one slot to the queue and waits at most
// slowStartNormalMaxQueue for it — it cannot rebuild the 2026-10-21 pile-up
// the low class was introduced for (hivecommons/hive#13382). A ctx the caller
// already classed (high, or explicitly normal) is left alone.
func mergeDecisionPriority(ctx context.Context) context.Context {
	if hgithub.PacingClassOf(ctx) != hgithub.PacingLow {
		return ctx
	}
	return hgithub.WithPacingClass(ctx, hgithub.PacingNormal)
}

// selfAuthoredSweepBudgetShare caps the fraction of the App's hourly REST
// budget this sweep alone may consume. The sweep is a background nicety; the
// agents' own gh calls, the governor's eval cycle, the merge-eligible writer
// and the fix loops all draw on the same allowance and must not be starved.
const selfAuthoredSweepBudgetShare = 0.25

// githubAppHourlyRateLimit is the GitHub App installation REST allowance the
// interval is sized against.
const githubAppHourlyRateLimit = 6900

// selfAuthoredSweepCandidateAllowance is the default per-tick request allowance
// for per-CANDIDATE calls, on top of the one list call per repo. Listing is not
// the whole cost of a tick: every open App-authored non-draft PR that survives
// cheap list-response gates costs a PullRequests.Get in trySweepSelfAuthoredPR,
// plus a second re-verify Get on the ones that reach the merge step. Sizing the
// interval on repo count alone therefore understates a tick.
//
// This is only the starting allowance. StartSelfAuthoredAutoMergeSweep adapts
// the next tick to the observed post-filter candidate count when a backlog is
// larger than this default, so a held/exempt backlog does not burn the budget
// and a genuinely large mergeable backlog slows proportionally.
const selfAuthoredSweepCandidateAllowance = 32

// selfAuthoredSweepMaxInterval bounds adaptive backoff so the self-authored
// sweep still makes progress even during unusually large candidate backlogs.
const selfAuthoredSweepMaxInterval = 15 * time.Minute

// selfAuthoredSweepInterval sizes the sweep tick so a hive with many repos
// cannot exhaust its GitHub rate limit just by looking for merge candidates.
//
// Cost per tick is roughly repos + candidates: one list call per configured
// repo, plus one Get per open App-authored PR (and a re-verify Get per merge).
// The fixed 10s tick scaled none of this. A 45-repo hive issued 45 x 360 =
// 16,200 list requests/hour against a 6,900/hour limit — 2.3x over on the list
// calls alone, before candidate Gets and before a single agent made a call.
// Observed live: the sweep 403'd continuously, go-github then short-circuited
// every request until the recorded reset ("not making remote request"), and
// the App's own PRs stopped merging entirely.
//
// Small hives are unaffected: the fixed interval remains the floor, so a hive
// with a handful of repos still sweeps every 10s exactly as before.
// selfAuthoredSweepSmallHiveRepos: at or below this many repos the fixed 10s
// tick is kept as-is. The budget-share math above would slow even a 1-repo hive
// (1 list + the candidate allowance per tick lands it over a 25% share at 10s),
// but a small hive's ABSOLUTE spend is comfortably inside the 6,900/hour limit
// — the share exists to stop many-repo hives starving everything else, a
// failure mode small hives cannot produce. Keeping their tick unchanged also
// keeps this change a no-op for the common quick-start deployment.
const selfAuthoredSweepSmallHiveRepos = 4

func selfAuthoredSweepInterval(repos int) time.Duration {
	return selfAuthoredSweepIntervalForCandidates(repos, selfAuthoredSweepCandidateAllowance)
}

func selfAuthoredSweepIntervalForCandidates(repos, candidates int) time.Duration {
	if repos <= selfAuthoredSweepSmallHiveRepos {
		return selfAuthoredAutoMergeSweepInterval
	}
	if candidates < selfAuthoredSweepCandidateAllowance {
		candidates = selfAuthoredSweepCandidateAllowance
	}
	budget := float64(githubAppHourlyRateLimit) * selfAuthoredSweepBudgetShare
	perTick := float64(repos + candidates)
	seconds := perTick * 3600.0 / budget
	interval := time.Duration(seconds * float64(time.Second))
	if interval < selfAuthoredAutoMergeSweepInterval {
		return selfAuthoredAutoMergeSweepInterval
	}
	if interval > selfAuthoredSweepMaxInterval {
		return selfAuthoredSweepMaxInterval
	}
	return interval.Round(time.Second)
}

func nextSelfAuthoredSweepInterval(repos int, current time.Duration, result *AutoMergeSweepResult) (time.Duration, bool) {
	if result == nil {
		return current, false
	}
	next := selfAuthoredSweepIntervalForCandidates(repos, result.Candidates)
	return next, next != current
}

const (
	autoMergeReasonNoHiveQueueApproval        = "no-hive-queue-approval"
	autoMergeReasonHumanChangesRequested      = prstage.AutoMergeReasonHumanChangesRequested
	autoMergeReasonNoAppBotLogin              = prstage.AutoMergeReasonNoAppBotLogin
	autoMergeReasonMergeQueueRequired         = prstage.AutoMergeReasonMergeQueueRequired
	autoMergeReasonUntrustedQueueApproval     = "untrusted-hive-queue-approval"
	autoMergeReasonUntrustedMerger            = "untrusted-merger"
	autoMergeReasonNoMergerAuthz              = "no-merger-authorizer"
	autoMergeWarnNoAppBotLogin                = "automerge sweep disabled: no GitHub App bot login configured"
	autoMergeWarnUntrustedQueueApproval       = "rejected untrusted Hive auto-merge queue approval"
	autoMergeWarnUntrustedMerger              = "rejected Hive auto-merge queued by an untrusted actor"
	autoMergeWarnNoMergerAuthz                = "automerge sweep disabled: no trusted-merger authorizer configured"
	autoMergeNoAppBotLoginOperatorRemediation = "Hive has no usable GitHub App, so App-authorship cannot be verified and auto-merge is disabled"
	autoMergeNoMergerAuthzRemediation         = "Hive cannot classify who queued the merge, so auto-merge is disabled (fail-closed)"
)

var hiveQueueReviewRE = regexp.MustCompile(`(?i)^Approved by @([A-Za-z0-9-]+) for Hive auto-merge on green CI\.`)
var requiredChecksExpectedRE = regexp.MustCompile(`(?i)(required status check ["'][^"']+["'] is expected|\d+\s+of\s+\d+\s+required status checks are expected)`)
var mergeQueueRequiredRE = regexp.MustCompile(`(?i)must be made through the merge queue`)

// alreadyInMergeQueueRE matches the 405 GitHub returns for a merge call on a PR
// that is already enqueued in the base's merge queue.
var alreadyInMergeQueueRE = regexp.MustCompile(`(?i)pull request is in the merge queue`)

// mergeQueueBaseRecheck is how long a base branch observed as
// merge-queue-only skips the direct merge before the sweep probes it again,
// so a ruleset change is picked up without a restart.
const mergeQueueBaseRecheck = 30 * time.Minute

// mergeQueueBaseRefreshHold is how long after the last merge-queue refusal
// the current-base gate keeps from updating behind heads on that base
// (MergeQueueBases.HoldBaseRefresh). It is longer than mergeQueueBaseRecheck
// because a hold re-probes nothing: the 30-minute memory had expired between
// refusals and the gate went back to merging the base into a PR that could
// only ever merge through the queue. A day bounds how long a removed queue
// rule goes unnoticed when no head on that base is current to probe it; a
// restart forgets it at once.
const mergeQueueBaseRefreshHold = 24 * time.Hour

// mergeMethodFor returns the GitHub merge method the sweep should use for pr.
// Forward-merge / top-up PRs between release lines must land as true merge
// commits so the target line keeps the source line's ancestry; everything else
// keeps the repository's squash convention. The classification (branch, title,
// and head history) is shared with the hive-merge relay via
// hgithub.ResolveForwardMergeMethod.
// A PR wearing `merge-method/merge` (mixed authorship, each commit
// self-signed; automerge_merge_commit.go) is merged with a merge commit too.
func (c *Engine) mergeMethodFor(ctx context.Context, owner, repo string, pr *gh.PullRequest) string {
	method, _ := c.mergeMethodWithReason(ctx, owner, repo, pr)
	return method
}

type AutoMergeSweepOptions struct {
	MaxMerges int
	Audit     func(AutoMergeSweepEvent)
	// SelfAuthoredLaneActive tells SweepTrustedAuthorAutoMerges that the
	// self-authored sweep is running alongside it, so trusted-bot PRs are
	// left to that lane (which reports their real eligibility) instead of
	// being judged by the human-author role gate. When false — ACMM below
	// SelfMergeMinACMMLevel or auto_merge.self_authored off — the
	// trusted-author tier evaluates them as before, so a bot an operator
	// granted the required role still has a sweep that can merge it.
	// SweepContributorLaneAutoMerges reads it too: only then does it hand a
	// branch-promotion pull request to the promotion lane.
	SelfAuthoredLaneActive bool
	// Targets narrows an event-driven pass to the PRs a webhook named
	// (hivecommons/hive#13377); nil evaluates every PR of every repo.
	Targets SweepTargets
}

type TrustedAuthorPolicy struct {
	Enabled                 bool
	Repos                   map[string]bool
	RequireRole             string
	RequireGitHubPermission bool
	ExcludeLabels           map[string]bool
	// HoldLabel is the first configured exclude label: the one the 085
	// comment names as what stops this tier merging a PR whose reviewer
	// question is still open ("" reads as `hold`).
	HoldLabel string
}

type TrustedAuthorDecision struct {
	Allowed bool
	Role    string
}

// TrustedAuthorizer reports whether a PR author holds the configured
// authorized-users role for the trusted-author tier. The concrete role is
// returned for audit comments. Unknown actors fail closed.
type TrustedAuthorizer func(login, requireRole string) TrustedAuthorDecision

type trustedAuthorPermission struct {
	Allowed bool
	Level   string
}

type expectedCheckCache struct {
	entries map[string]map[string]bool
}

type expectedCheckCacheContextKey struct{}

func newExpectedCheckCache() *expectedCheckCache {
	return &expectedCheckCache{entries: make(map[string]map[string]bool)}
}

func contextWithExpectedCheckCache(ctx context.Context, cache *expectedCheckCache) context.Context {
	if ctx == nil || cache == nil {
		return ctx
	}
	return context.WithValue(ctx, expectedCheckCacheContextKey{}, cache)
}

func expectedCheckCacheFromContext(ctx context.Context) *expectedCheckCache {
	if ctx == nil {
		return nil
	}
	cache, _ := ctx.Value(expectedCheckCacheContextKey{}).(*expectedCheckCache)
	return cache
}

func (c *Engine) evaluatedHeadKey(owner, repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(owner)) + "/" + strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

func (c *Engine) rememberEvaluatedHead(owner, repo string, number int, sha string) {
	if c == nil || strings.TrimSpace(sha) == "" {
		return
	}
	c.evaluatedHeadsMu.Lock()
	defer c.evaluatedHeadsMu.Unlock()
	if c.evaluatedHeads == nil {
		c.evaluatedHeads = make(map[string]string)
	}
	c.evaluatedHeads[c.evaluatedHeadKey(owner, repo, number)] = sha
}

// MergerAuthorizer reports whether login is trusted to QUEUE a merge — i.e.
// holds at least config.RoleMerger in the hive's authorized-users allowlist.
//
// SECURITY (audit F3). The queue-time role check lives in the dashboard handler
// (requireMergerOrOwnerRole), but the sweep is a SEPARATE authority that runs a
// minute later off nothing but the label and the App-authored approval body. It
// re-derives the queuer's login from that body and used to merge on it
// unconditionally, so anything that could get the merger-queue label applied
// got its PR merged regardless of who asked. Re-verifying the role HERE is what
// makes the merger tier real at the point the merge actually happens.
//
// Returns false for an unknown/unclassifiable login: a nil authorizer or an
// unresolvable actor must never merge (fail CLOSED).
type MergerAuthorizer func(login string) bool

// SetMergerAuthorizer installs the trusted-merger gate consulted by
// SweepQueuedAutoMerges. nil fails closed — the sweep merges nothing.
func (c *Engine) SetMergerAuthorizer(fn MergerAuthorizer) {
	if c == nil {
		return
	}
	c.mergerAuthzMu.Lock()
	defer c.mergerAuthzMu.Unlock()
	c.mergerAuthz = fn
}

// SetAttributionHooks forwards test audit hooks to transports that support them.
func (c *Engine) SetAttributionHooks(hooks hgithub.AttributionHooks) {
	if c == nil {
		return
	}
	if setter, ok := c.transport.(interface {
		SetAttributionHooks(hgithub.AttributionHooks)
	}); ok {
		setter.SetAttributionHooks(hooks)
	}
}

// SetRequiredChecks installs the config-declared fallback required-status-check
// set (config.AutoMergeConfig.RequiredCheckSet). Branch protection is the
// authoritative source; this set is used only when protection cannot be read.
func (c *Engine) SetRequiredChecks(set map[string]bool) {
	if c == nil {
		return
	}
	c.requiredChecksMu.Lock()
	defer c.requiredChecksMu.Unlock()
	c.requiredChecks = set
	c.requiredChecksForRepo = nil
}

func (c *Engine) SetRequiredChecksForRepo(fn func(repo string) (map[string]bool, bool)) {
	if c == nil {
		return
	}
	c.requiredChecksMu.Lock()
	defer c.requiredChecksMu.Unlock()
	c.requiredChecksForRepo = fn
}

// SetAutoMergeLabel updates the underlying transport label when it supports the setter.
func (c *Engine) SetAutoMergeLabel(label string) {
	if c == nil {
		return
	}
	if setter, ok := c.transport.(interface{ SetAutoMergeLabel(string) }); ok {
		setter.SetAutoMergeLabel(label)
	}
}

// configRequiredChecks returns the currently installed config-declared
// required-check set and whether one is installed. Mirrors isTrustedMerger's
// nil-safe read pattern for c.mergerAuthz.
func (c *Engine) configRequiredChecks() (map[string]bool, bool) {
	return c.configRequiredChecksForRepo("")
}

func (c *Engine) configRequiredChecksForRepo(repo string) (map[string]bool, bool) {
	if c == nil {
		return nil, false
	}
	c.requiredChecksMu.RLock()
	fn := c.requiredChecksForRepo
	set := c.requiredChecks
	c.requiredChecksMu.RUnlock()
	if fn != nil {
		return fn(repo)
	}
	if len(set) == 0 {
		return nil, false
	}
	return set, true
}

// isTrustedMerger reports whether login may queue a merge. Fails CLOSED.
func (c *Engine) isTrustedMerger(login string) (allowed, configured bool) {
	if c == nil {
		return false, false
	}
	c.mergerAuthzMu.RLock()
	fn := c.mergerAuthz
	c.mergerAuthzMu.RUnlock()
	if fn == nil {
		return false, false
	}
	if strings.TrimSpace(login) == "" {
		return false, true
	}
	return fn(login), true
}

func (c *Engine) currentTrustedAuthorPolicy() TrustedAuthorPolicy {
	if c == nil || c.trustedAuthorPolicy == nil {
		return TrustedAuthorPolicy{}
	}
	p := c.trustedAuthorPolicy()
	if p.RequireRole == "" {
		p.RequireRole = "merger"
	}
	if p.ExcludeLabels == nil {
		p.ExcludeLabels = map[string]bool{"hold": true, "do-not-merge": true, "needs-human": true, "needs-e2e": true}
	}
	return p
}

func (c *Engine) trustedAuthorDecision(login, requireRole string) TrustedAuthorDecision {
	if c == nil || c.trustedAuthorizer == nil || strings.TrimSpace(login) == "" {
		return TrustedAuthorDecision{}
	}
	return c.trustedAuthorizer(login, requireRole)
}

func (p TrustedAuthorPolicy) repoAllowed(repo string) bool {
	if !p.Enabled {
		return false
	}
	if len(p.Repos) == 0 {
		return true
	}
	return p.Repos[strings.ToLower(strings.TrimSpace(repo))]
}

func (p TrustedAuthorPolicy) excludedLabel(labels []string) string {
	for _, label := range labels {
		key := strings.ToLower(strings.TrimSpace(label))
		if p.ExcludeLabels[key] {
			return key
		}
	}
	return ""
}

func (c *Engine) consultApprovalDesk(ctx context.Context, req hgithub.ApprovalDeskRequest) (bool, string) {
	if c == nil || c.approvalDesk == nil {
		return true, ""
	}
	allow, reason := c.approvalDesk(ctx, req)
	if !allow && reason == "" {
		reason = "approval-desk-withheld"
	}
	return allow, reason
}

type AutoMergeSweepEvent struct {
	Repo     string
	Number   int
	Author   string
	QueuedBy string
	HeadSHA  string
	MergeSHA string
	Label    string
	Tier     string
	// BranchUpdated is set on skipped events when the sweep successfully
	// queued a PR branch sync instead of merging this tick.
	BranchUpdated bool
}

type AutoMergeSweepResult struct {
	Merged          []AutoMergeSweepEvent
	Seen            int
	Skipped         int
	Candidates      int
	UpdatedBranches int
}

type hiveQueueApproval struct {
	QueuedBy string
	HeadSHA  string
}
