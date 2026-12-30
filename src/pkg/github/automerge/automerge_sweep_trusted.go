package automerge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/reviewgate"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func (c *Engine) trySweepSelfAuthoredPR(ctx context.Context, displayRepo, owner, repo string, number int, branchUpdateAllowed bool) (AutoMergeSweepEvent, string, error) {
	pr, ctx, unlock, err := c.guardedPR(ctx, owner, repo, number)
	if err != nil {
		if isGitHubStatus(err, http.StatusNotFound) {
			return AutoMergeSweepEvent{}, "gone", nil
		}
		if errors.Is(err, hgithub.ErrDestinationMergeBusy) {
			return AutoMergeSweepEvent{}, basePreparationMergeGuard, err
		}
		return AutoMergeSweepEvent{}, "fetch-pr", err
	}
	defer unlock()
	c.noteStagePR(owner, repo, number, pr)
	if !strings.EqualFold(pr.GetState(), "open") {
		return AutoMergeSweepEvent{}, "closed", nil
	}
	// Merge strategy (#10889): the single branch point, decided from
	// configuration alone. A direct repo takes exactly today's path. A
	// hive-serialized repo keeps every gate here and merges only through the
	// lane; a behind PR goes to the lane, which brings only its front PR up
	// to date (pinned to the evaluated head) instead of this unpinned update.
	serialized, laneGate := c.serializedLane(displayRepo)
	reject := func(reason string) (AutoMergeSweepEvent, string, error) {
		return c.rejectBeforeLane(ctx, serialized, laneGate, owner, repo, number, pr, hgithub.PRAuditPathSweep, reason)
	}
	if pr.GetDraft() {
		return reject("draft")
	}
	if reason := c.stackedSkipReason(owner, repo, pr); reason != "" {
		return reject(reason)
	}
	author := hgithub.SafeGetLogin(pr.GetUser())
	lane, laneOK := c.sweepLaneForAuthor(author)
	if !laneOK {
		// A branch-promotion pull request whose head tree is the source
		// branch's (automerge_promotion_lane.go): the content, not the
		// author, admits it, and every gate below still applies.
		if _, ok := c.promotionLanePRIn(ctx, owner, repo, pr); ok {
			lane, laneOK = lanePromotion, true
		}
	}
	if !laneOK {
		// Neither the App's own PR nor a trusted bot's: this path never touches
		// other PRs, matching the human-queue sweep's untouched behavior for
		// PRs it does not own. Defense in depth — prefilterSelfAuthoredPR
		// already filtered on author, but a PR can change hands (rare, but
		// GitHub permits transferring PR authorship attribution in some flows)
		// between listing and evaluating it here.
		return AutoMergeSweepEvent{}, "not-app-authored", nil
	}
	// The serialized lane brings its front up to date itself, and the hive
	// never writes to a promotion branch (the workflow that opened it owns
	// it), so a promotion on a serialized repository is a person's merge.
	if lane == lanePromotion && serialized {
		c.promotionHandBack(displayRepo, owner, repo, number, pr.GetHead().GetSHA(), autoMergeReasonPromotionSerialized)
		return reject(autoMergeReasonPromotionSerialized)
	}
	selfLabels := labelNames(pr.Labels)
	if reason, err := c.filedForHelpGate(ctx, owner, repo, pr); err != nil {
		return AutoMergeSweepEvent{}, reason, err
	} else if reason != "" {
		return reject(reason)
	}
	// The refetched PR is the one that merges: a title or label edited
	// since listing re-applies the human-merge rule (hivecommons/hive#15442).
	if reason := c.humanMergeRequiredReason(pr.GetTitle(), selfLabels); reason != "" {
		return reject(c.humanMergeRequiredUnlessHumanChangesRequested(ctx, owner, repo, pr, reason))
	}
	// The promotion lane's author is not trusted: a sentinel label blocks it.
	// So does the App's superseding copy of another author's pull request:
	// its code is the adopted author's, and Sentinel judges it by that author
	// (sentinelCodeAuthor), so the label the sweep put on the copy must stop
	// this lane too (GHSA-7gvm-xhjj-pr49).
	blocked := c.labelBlockReason(selfLabels, lane != lanePromotion && c.sentinelLabelTrusted(pr))
	// A conflicting head — GitHub's mergeable_state or the needs-rebase
	// label a lane already put on it — is asked the superseded question
	// before the label block returns: a PR whose issue another merged PR
	// closed is closed, not left to wear needs-rebase (hivecommons/hive#15208).
	if lane == "self-authored" && (prMergeableStateConflicting(pr) || blocked == autoMergeReasonLabelNeedsRebase) {
		if closer, ok := c.transport.(supersededCloserTransport); ok {
			res, err := closer.CloseSupersededHivePRIfEligible(ctx, owner+"/"+repo, pr)
			if err != nil {
				c.warn("self-authored sweep: superseded check failed", "repo", displayRepo, "pr", number, "error", err)
			} else if res.Closed {
				c.info("self-authored sweep: conflicting PR closed as superseded", "repo", displayRepo, "pr", number, "closer", res.CloserPR, "issue", res.Issue, "reason", stagelabels.LaneReasonSupersededByMerge, "action", res.Reason)
				return AutoMergeSweepEvent{}, autoMergeReasonClosedSuperseded, nil
			}
		}
	}
	// A head GitHub reports as changing no files has nothing to merge: the
	// change is already on the base. The closer proves it with the compare
	// and closes the hive's own PR as superseded (hivecommons/hive#15499)
	// before a review cycle is spent asking a person to.
	if lane == "self-authored" && hgithub.PRChangedFilesClaimsEmpty(pr) {
		if closer, ok := c.transport.(emptyDiffCloserTransport); ok {
			verdict := c.contributorLaneVerdictFor(owner+"/"+repo, number, pr.GetHead().GetSHA())
			res, err := closer.CloseEmptyDiffHivePRIfEligible(ctx, owner+"/"+repo, pr, verdict.RedundantOf)
			if err != nil {
				c.warn("self-authored sweep: empty-diff check failed", "repo", displayRepo, "pr", number, "error", err)
			} else if res.Closed {
				c.info("self-authored sweep: empty-diff PR closed as superseded", "repo", displayRepo, "pr", number, "redundant_of", res.RedundantOf, "reason", stagelabels.LaneReasonSupersededByMerge, "action", res.Reason)
				return AutoMergeSweepEvent{}, autoMergeReasonClosedEmptyDiff, nil
			}
		}
	}
	// A needs-rebase label left on a head GitHub now reports merely behind
	// is stale: the gate still sees a mergeable PR (hivecommons/hive#15103).
	if blocked != "" && !staleNeedsRebaseLabel(blocked, pr) {
		return reject(blocked)
	}
	if c.transport.IsExemptLabels(selfLabels) {
		return reject("exempt-label")
	}
	if lane == "self-authored" {
		if c.closeAdoptionPRIfOriginalMerged(ctx, displayRepo, owner, repo, pr) {
			return AutoMergeSweepEvent{}, "closed", nil
		}
	}
	if reason := c.closingContradictionGate(owner, repo, pr); reason != "" {
		return reject(reason)
	}

	evaluatedHeadSHA := ""
	if pr.GetHead() != nil {
		evaluatedHeadSHA = pr.GetHead().GetSHA()
	}
	if evaluatedHeadSHA == "" {
		return AutoMergeSweepEvent{}, "missing-head-sha", nil
	}
	c.noteStageRole(owner, repo, number, stagelabels.RoleTrusted)
	verdict := c.contributorLaneVerdictFor(owner+"/"+repo, number, evaluatedHeadSHA)
	// Trusted-bot lane: the swarm verdict is advisory (safety is the repo's
	// CI), so a requires_human on a dependency bump never derives 085.
	verdict = c.trustedBotLaneVerdict(displayRepo, number, evaluatedHeadSHA, lane, verdict)
	c.noteStageVerdict(owner, repo, number, verdict)
	priorApprover, _ := c.trustedHumanApprovalForRequiresHuman(ctx, owner, repo, number, evaluatedHeadSHA, verdict)
	priorChecked := verdictNeedsHuman(stageDetail{Verdict: verdict, VerdictKnown: true})
	// A trusted maintainer's changes_requested on this head outranks every
	// swarm verdict and the merge gates below (hivecommons/hive#13041): the
	// PR goes to 070 and the planner kicks the author agent with the review
	// text. Mirrors the trusted-author and contributor lanes, which also
	// refuse to merge over an outstanding changes_requested.
	if c.humanChangesRequestedForHead(ctx, owner, repo, number, evaluatedHeadSHA) {
		return AutoMergeSweepEvent{}, autoMergeReasonHumanChangesRequested, nil
	}
	method, methodReason := c.mergeMethodWithReason(ctx, owner, repo, pr)
	mergeClaim := effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindPullRequestMerge,
		Target: fmt.Sprintf("%d", number),
		Actor:  "automerge",
		Inputs: mergeClaimInputs(method, methodReason, evaluatedHeadSHA, lane),
	}
	c.reconcileOpenPRMergeEffect(ctx, mergeClaim, owner, repo, number)

	laneBehind := serialized && strings.EqualFold(pr.GetMergeableState(), "behind")

	mergeableState := strings.ToLower(strings.TrimSpace(pr.GetMergeableState()))
	// A native merge queue tests the merged result itself, and updating the
	// branch would push a new head that drops any queue entry — but the
	// current-base gate stays in force unless the operator explicitly set
	// auto_merge.native_merge_queue.skip_current_base_gate.
	queueSkipsBase := sync.OnceValue(func() bool {
		return !serialized && c.nativeQueueSkipsCurrentBase(ctx, owner+"/"+repo, pr)
	})
	// A promotion branch is never updated: merging the target into it would
	// take the head off the source branch, so it could never match again.
	// GitHub reports "behind" only when the target requires up-to-date
	// branches; such a promotion is a person's merge.
	// Where GitHub's native merge queue handles the base (it tests the
	// merged result itself, nativeQueueSkipsCurrentBase), a behind head is
	// the queue's to handle, as on every lane.
	if lane == lanePromotion && !queueSkipsBase() && (strings.EqualFold(pr.GetMergeableState(), "behind") || c.nativeQueueRejectedHeadBehind(ctx, owner+"/"+repo, pr)) {
		c.promotionHandBack(displayRepo, owner, repo, number, evaluatedHeadSHA, autoMergeReasonPromotionBehindTarget)
		return reject(autoMergeReasonPromotionBehindTarget)
	}
	// On a base GitHub requires up-to-date branches for, the head is not
	// updated here: strictBaseBehind puts the repository under the
	// current-base gate below, which updates it only once it is green and
	// approved, one head per base at a time (hivecommons/hive#26219).
	if (strings.EqualFold(pr.GetMergeableState(), "behind") || c.nativeQueueRejectedHeadBehind(ctx, owner+"/"+repo, pr)) && !serialized && !queueSkipsBase() && !c.requireCurrentBaseFor(owner+"/"+repo) && !integrationCombinedBaseProvided(ctx) && !c.strictBaseBehind(owner, repo, pr) {
		if !branchUpdateAllowed || !branchUpdateBudgetFrom(ctx).allows() {
			// Keep the cause: still behind, retried next tick, not CI
			// state and not author work (hivecommons/hive#12607).
			return AutoMergeSweepEvent{}, autoMergeReasonBehindBudgetExhausted, nil
		}
		return c.updateBranchAndSkip(ctx, displayRepo, owner, repo, number, evaluatedHeadSHA, pr.GetBase().GetSHA(), "behind", pr)
	}
	if (mergeableState == "dirty" || mergeableState == "conflicting") && !laneBehind {
		if reason, ok := c.resolveConflictingDependabotPR(ctx, displayRepo, owner, repo, pr, number, evaluatedHeadSHA); ok {
			return reject(reason)
		}
		return reject("conflicting")
	}
	baseBranch := ""
	if pr.GetBase() != nil {
		baseBranch = pr.GetBase().GetRef()
	}
	headPushedAt := c.headPushedAt(ctx, owner, repo, number, evaluatedHeadSHA, pr)
	ciState, _, err := c.commitCIForPRSkipping(ctx, owner, repo, baseBranch, evaluatedHeadSHA, number, headPushedAt, expectedCheckCacheFromContext(ctx), nil)
	green, reason := ciState.Green, ciState.Reason
	if err != nil {
		return AutoMergeSweepEvent{}, reason, err
	}
	if !green {
		if approveReason := c.detectActionRequiredWorkflowRuns(ctx, displayRepo, owner, repo, lane, pr, number, evaluatedHeadSHA, reason); approveReason != "" {
			return AutoMergeSweepEvent{}, approveReason, nil
		}
	}
	if !green {
		// A trusted bot's dependency-bump head never gets the contexts its
		// workflow skips by design (#12004); re-evaluate treating those as
		// satisfied. Every other required check must still be green.
		green, reason, err = c.recheckSkippedByDesign(ctx, displayRepo, owner, repo, baseBranch, pr, number, evaluatedHeadSHA, headPushedAt, reason)
		if err != nil {
			return AutoMergeSweepEvent{}, reason, err
		}
	}
	if !green {
		// auto_merge.required_checks may name a check this repo never runs
		// (automerge_trusted_bot_lane.go): gate on the checks that do report,
		// or surface the absent check by name.
		green, reason, err = c.recheckRequiredCheckNeverReported(ctx, displayRepo, owner, repo, baseBranch, pr, number, evaluatedHeadSHA, headPushedAt, ciState, reason)
		if err != nil {
			return AutoMergeSweepEvent{}, reason, err
		}
		if strings.HasPrefix(reason, requiredCheckNeverReportedPrefix) {
			return AutoMergeSweepEvent{}, reason, nil
		}
	}
	if !green {
		// The job producing the missing required check was skipped on this
		// head: nothing the lane does brings it back (#22898).
		if skipped := c.requiredCheckSkippedReason(displayRepo, number, evaluatedHeadSHA, ciState, reason); skipped != reason {
			return reject(skipped)
		}
	}
	if !green {
		// A missing required check on a trusted-lane head may be a workflow
		// run GitHub is holding for approval; post /ok-to-test and surface it
		// distinctly rather than polling forever (automerge_held_runs.go).
		return reject(c.resolveMissingRequiredCheck(ctx, displayRepo, owner, repo, pr, number, evaluatedHeadSHA, reason, headPushedAt))
	}
	if held, reason, err := c.releaseHoldActive(ctx, owner, repo, baseBranch); err != nil {
		return AutoMergeSweepEvent{}, reason, err
	} else if held {
		return AutoMergeSweepEvent{}, reason, nil
	}

	// Intent tier gate (#6258). The human merge lane never lets a PR reach
	// trySweepQueuedPR at a tier intent enforcement refuses (writeMergeEligible
	// drops it first); this path lists the App's PRs independently, so it
	// must ask the same question itself — via intent.EvaluateForAppSelfMerge,
	// the tier gate written for this path — or every green App PR merges
	// regardless of tier. Consulted after commitGreen so the extra files
	// fetch is only spent on PRs that are otherwise mergeable, and before the
	// approval desk so the desk still only sees requests policy permits.
	//
	// Human-merge paths (#11038) come first and do not depend on intent: the
	// App self-merge contract authorizes Tier 2/3 without a person, so a path
	// the operator reserved for a person must be refused before
	// EvaluateForAppSelfMerge is ever asked. A diff fence carried from an
	// adopted contributor PR (automerge_adoption_fence.go) is refused the
	// same way: the App PR carries the fenced diff, so a person merges it.
	if fence := c.carriedFenceGate(ctx, displayRepo, owner, repo, pr); fence != "" {
		return AutoMergeSweepEvent{}, fence, nil
	}
	if humanReason, err := c.humanMergePathGate(ctx, displayRepo, owner, repo, pr); err != nil || humanReason != "" {
		return AutoMergeSweepEvent{}, humanReason, err
	}
	// Review verdict hold (#12374): a requires_human or reject verdict stops
	// this lane even with review.require_approval off, and survives a fix push.
	// On the trusted-bot lane the swarm verdict is advisory (#17577), so the
	// hold is logged and skipped rather than parking the PR at "needs a person".
	if verdictReason, err := c.reviewVerdictGateForLane(ctx, displayRepo, owner, repo, pr, lane); err != nil || verdictReason != "" {
		return AutoMergeSweepEvent{}, verdictReason, err
	}
	// Decision gate (auto_merge.decision_gate): a credential, keystore,
	// auth or secret path, or the sentinel alert label, waits for a person's
	// decision on this head. The App's own authorship is never that decision.
	if decisionReason, err := c.decisionGate(ctx, displayRepo, owner, repo, pr, evaluatedHeadSHA); err != nil || decisionReason != "" {
		return AutoMergeSweepEvent{}, decisionReason, err
	}
	// Workflow-file fence: a workflow or action edit waits for an owner's
	// approval of this head on this lane too, the hive's own pull requests,
	// the trusted bots' and a branch promotion included.
	if fenceReason, err := c.workflowFenceGate(ctx, displayRepo, owner, repo, pr, evaluatedHeadSHA); err != nil || fenceReason != "" {
		return AutoMergeSweepEvent{}, fenceReason, err
	}
	if intentReason, err := c.selfMergeIntentGate(ctx, displayRepo, owner, repo, pr, author, selfLabels); err != nil {
		return AutoMergeSweepEvent{}, intentReason, err
	} else if intentReason != "" {
		return AutoMergeSweepEvent{}, intentReason, nil
	}

	// Linked-issue gate: an issue this PR closes that is held or parked on
	// a person holds the PR too. Read only for a head that would otherwise
	// merge, and before the current-base gate so a held PR is not updated.
	ctx = hgithub.WithPRCommitList(ctx, owner, repo, number)
	if linkedReason, err := c.linkedIssueGate(ctx, owner, repo, pr); err != nil {
		return AutoMergeSweepEvent{}, linkedReason, err
	} else if linkedReason != "" {
		return reject(linkedReason)
	}
	if reason, err := c.contributorDCOGate(ctx, owner, repo, pr); err != nil {
		return AutoMergeSweepEvent{}, reason, err
	} else if reason != "" {
		return reject(reason)
	}

	// Current-base gate (hivecommons/hive#13634). Consulted only once the
	// head is green and every policy gate above has passed: a red or pending
	// head is the author's to fix and must not be re-based under them, and a
	// head policy refuses would be updated for nothing. Sits before the desk
	// so the desk is only asked about a head that would merge this tick.
	// The promotion lane replaces this gate with its own merge-result check
	// (promotionMergeRecheck): GitHub's test merge must carry exactly the
	// source tip's tree on the live target tip, which proves more than "the
	// head contains the base", and needs no write to the promotion branch.
	if lane != lanePromotion && !serialized && c.requireCurrentBaseFor(owner+"/"+repo) && !queueSkipsBase() {
		if reviewReason := c.mergeReviewGate(ctx, displayRepo, owner, repo, lane, number, pr, evaluatedHeadSHA, priorApprover, priorChecked); reviewReason != "" {
			return AutoMergeSweepEvent{}, reviewReason, nil
		}
		// An open change request refuses the merge below, so ask before the
		// refresh: otherwise a PR that cannot merge takes the base-preparation
		// slot and holds ready PRs behind it (hivecommons/hive#25673). The
		// merge call still asks again.
		if err := c.gateChangesRequested(ctx, owner, repo, number, "merge"); err != nil {
			reason, _ := changesRequestedSkipReason(err)
			return AutoMergeSweepEvent{}, c.changeRequestGateReason(ctx, owner, repo, number, evaluatedHeadSHA, reason), nil
		}
		if ev, reason, stop, err := c.currentBaseGate(ctx, displayRepo, owner, repo, number, baseBranch, evaluatedHeadSHA, branchUpdateAllowed, autoMergeReasonBehindBudgetExhausted, pr, stageLaneSelf); stop {
			return ev, reason, err
		}
	}

	// Approval desk (RFC #4000). Consulted AFTER the sweep's own eligibility
	// checks so the desk only ever sees requests the legacy gate already
	// permits — it can withhold a merge, never widen authority beyond what
	// SelfAuthoredAutoMergeAllowed already granted upstream. No-op when no hook
	// is installed, which is the default; see automerge_desk.go.
	if allow, deskReason := c.consultApprovalDesk(ctx, hgithub.ApprovalDeskRequest{
		Kind:        hgithub.ApprovalDeskKindSelfMerge,
		Repo:        displayRepo,
		Number:      number,
		Author:      author,
		Title:       pr.GetTitle(),
		Labels:      labelNames(pr.Labels),
		ChecksGreen: true, // commitGreen returned green immediately above
		HeadSHA:     evaluatedHeadSHA,
	}); !allow {
		return AutoMergeSweepEvent{}, deskReason, nil
	}

	// Freshness-bounded read-through of the cached PR (hivecommons/hive#13377):
	// refuses on a stale or not-ready snapshot, a closed PR, or a moved head.
	if gateReason, err := c.forgestateMergeGate(ctx, owner, repo, number, evaluatedHeadSHA); gateReason != "" || err != nil {
		return AutoMergeSweepEvent{}, gateReason, err
	}
	// Re-verify the head SHA immediately before merging: a push landing
	// between the green-check above and the merge call below must never be
	// squashed without having gone through commitGreen itself.
	current, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:automerge_sweep"), owner, repo, number)
	if err != nil {
		if isGitHubStatus(err, http.StatusNotFound) {
			return AutoMergeSweepEvent{}, "gone", nil
		}
		return AutoMergeSweepEvent{}, "fetch-pr-recheck", err
	}
	currentHeadSHA := ""
	if current.GetHead() != nil {
		currentHeadSHA = current.GetHead().GetSHA()
	}
	if currentHeadSHA == "" || currentHeadSHA != evaluatedHeadSHA {
		return AutoMergeSweepEvent{}, "head-changed-since-eval", nil
	}
	// The first read can predate GitHub's conflict computation (it reports
	// "unknown" while the base just moved), so the read right before the
	// merge is asked again: a PR GitHub now calls conflicting is skipped
	// without a merge call that can only be refused (405 "Pull Request has
	// merge conflicts", projectbluefin/utah-packages#633).
	if mergeCallConflicting(current) {
		return reject("conflicting")
	}
	// Review gate (#12592), on the re-verified head immediately before the
	// merge call: the swarm verdict for exactly the SHA about to merge.
	// Shadow (the default) records and merges; enforce holds.
	if reviewReason := c.mergeReviewGate(ctx, displayRepo, owner, repo, lane, number, current, evaluatedHeadSHA, priorApprover, priorChecked); reviewReason != "" {
		return AutoMergeSweepEvent{}, reviewReason, nil
	}
	if skip, reason := c.emptyDiffMergeSkip(ctx, owner, repo, current); skip {
		return AutoMergeSweepEvent{}, reason, nil
	}

	if hold := mergeTrainCandidateHold(ctx); hold != "" {
		return AutoMergeSweepEvent{}, hold, nil
	}
	// Promotion lane: the content check is asked of GitHub again, past the
	// routing memo, as the last gate before any merge or enqueue path, and
	// the merge result is checked too. If the source branch moved since the
	// pull request was routed here, or the test merge onto the target does
	// not carry the source tip's tree, nothing merges this pass.
	var promotion hgithub.PromotionCheck
	if lane == lanePromotion {
		check, reason := c.promotionMergeRecheck(ctx, displayRepo, owner, repo, current)
		if reason != "" {
			c.promotionHandBack(displayRepo, owner, repo, number, evaluatedHeadSHA, reason)
			return AutoMergeSweepEvent{}, reason, nil
		}
		promotion = check
	}
	requiredNative, integrationReason, integrationErr := c.routeIntegrationMerge(ctx, current, mergeClaim)
	if integrationReason != "" || integrationErr != nil {
		return AutoMergeSweepEvent{}, integrationReason, integrationErr
	}
	// commitGreen read the required checks; every other workflow run on the
	// head must have finished, and not failed (auto_merge.ci_awareness).
	if reason, err := c.ciAwarenessMergeGate(ctx, owner, repo, current, evaluatedHeadSHA); reason != "" || err != nil {
		return AutoMergeSweepEvent{}, reason, err
	}
	if serialized {
		if requiredNative {
			return AutoMergeSweepEvent{}, "integration native authority cannot use serialized REST lane; no direct fallback", nil
		}
		event := AutoMergeSweepEvent{Repo: displayRepo, Number: number, Author: author, HeadSHA: evaluatedHeadSHA}
		return c.mergeThroughLane(ctx, laneGate, owner, repo, baseBranch, hgithub.PRAuditPathSweep, method, event,
			func(_ context.Context, head string) error {
				if head != evaluatedHeadSHA {
					return fmt.Errorf("head %s is not the head %s the sweep evaluated green", head, evaluatedHeadSHA)
				}
				return nil
			})
	}

	// Queue-enabled bases use GitHub's native queue after the same gates.
	// Other bases retain the direct merge and remembered refusal handling.
	if reason, err := c.tryNativeQueueAfterRouting(ctx, current, mergeClaim, requiredNative); reason != "" || err != nil {
		if lane == lanePromotion && reason == nativeQueueReason && err == nil && c.markTerminalHoldLogged(owner, repo, number, evaluatedHeadSHA, "promotion-enqueued") {
			// GitHub merges a queued entry later; every pass re-checks it
			// above and a mismatch withdraws it (nativeQueueWithdrawReason).
			c.recordPromotionDecision(owner+"/"+repo, number, "enqueued", promotion)
			c.info("promotion lane: enqueued "+promotion.Summary(), "repo", displayRepo, "pr", number, "head", evaluatedHeadSHA, "source", promotion.Rule.Source, "source_sha", promotion.SourceSHA, "tree", promotion.TreeSHA, "merge_commit", promotion.MergeSHA)
		}
		return AutoMergeSweepEvent{}, reason, err
	}

	// A base with no usable native queue may land the train's ready
	// members as one train pull request instead (hivecommons/hive#26268).
	if reason, err := c.tryTrainPullRequest(ctx, current); reason != "" || err != nil {
		return AutoMergeSweepEvent{}, reason, err
	}

	attempt := mergeAttempt{owner: owner, repo: repo, base: baseBranch, number: number, head: evaluatedHeadSHA, state: current.GetMergeableState(), method: method}
	if refused := c.knownMergeRefusal(attempt); refused != "" {
		return AutoMergeSweepEvent{}, refused, nil
	}

	mergeMessage, mergeOpts, refused := c.mergeOptions(ctx, owner, repo, current, evaluatedHeadSHA, method)
	if refused != "" {
		return AutoMergeSweepEvent{}, refused, nil
	}
	var mergeResult *gh.PullRequestMergeResult
	mergeOut, err := c.executeMergeEffect(ctx, mergeClaim, owner, repo, number, evaluatedHeadSHA, func(ctx context.Context) (effects.Result, error) {
		var apiErr error
		mergeResult, _, apiErr = c.gh.PullRequests.Merge(ctx, owner, repo, number, mergeMessage, mergeOpts)
		if apiErr != nil {
			return effects.Result{}, hgithub.MergeAPIErrorNotApplied(apiErr)
		}
		return effects.Result{Provenance: mergeResult.GetSHA()}, nil
	})
	if err != nil {
		if reason, ok := c.mergeGateRefusalReason(ctx, owner, repo, number, evaluatedHeadSHA, err); ok {
			return AutoMergeSweepEvent{}, reason, nil
		}
		if c.requiredChecksExpected(attempt, err) {
			if !branchUpdateAllowed {
				return AutoMergeSweepEvent{}, autoMergeReasonChecksExpected, nil
			}
			return c.updateBranchAndSkip(ctx, displayRepo, owner, repo, number, evaluatedHeadSHA, pr.GetBase().GetSHA(), "required-checks-expected", pr)
		}
		if refused := c.refusedMerge(ctx, attempt, err); refused != "" {
			return AutoMergeSweepEvent{}, refused, nil
		}
		return AutoMergeSweepEvent{}, "merge-failed", err
	}
	if mergeResult == nil {
		mergeResult = &gh.PullRequestMergeResult{Merged: gh.Ptr(true), SHA: gh.Ptr(mergeOut.Provenance)}
	}
	if !mergeResult.GetMerged() {
		return AutoMergeSweepEvent{}, "merge-not-applied", nil
	}
	// Audit the merge like MergePR does (pullrequest.go): the activity
	// collector counts pr_merged entries from this trail, and the /fleet L6
	// health verdict is judged on them. When the fleet's merges moved to this
	// sweep, the unaudited path made merging hives read as "no merge in Nd"
	// red on /fleet (observed live on kubestellar/console, 2026-08-26).
	c.transport.RecordPRMergedAudit(owner+"/"+repo, number, method, mergeResult.GetSHA(), hgithub.PRAuditPathSweep)
	if lane == lanePromotion {
		c.promotionVerifyMergedTree(ctx, displayRepo, owner, repo, number, mergeResult.GetSHA(), promotion)
		c.recordPromotionDecision(owner+"/"+repo, number, "merged", promotion)
		c.info("promotion lane: merged "+promotion.Summary(), "repo", displayRepo, "pr", number, "author", author, "head", evaluatedHeadSHA, "source", promotion.Rule.Source, "source_sha", promotion.SourceSHA, "tree", promotion.TreeSHA, "merge_sha", mergeResult.GetSHA(), "method", method)
	}
	event := AutoMergeSweepEvent{
		Repo:     displayRepo,
		Number:   number,
		Author:   author,
		QueuedBy: "", // no queuer in the self-authored path — the App merges its own PR
		HeadSHA:  evaluatedHeadSHA,
		MergeSHA: mergeResult.GetSHA(),
		Tier:     lane,
	}
	c.info("self-authored automerge sweep merged PR", "repo", displayRepo, "pr", number, "author", author, "lane", lane, "merge_sha", event.MergeSHA)
	return event, "", nil
}

func (c *Engine) releaseLevelHoldIfEligible(ctx context.Context, owner, repo string, pr *gh.PullRequest) (bool, string, error) {
	if c == nil || c.transport == nil {
		return false, "", nil
	}
	transport, ok := c.transport.(levelHoldTransport)
	if !ok {
		return false, "", nil
	}
	return transport.ReleaseLevelHoldIfEligible(ctx, owner, repo, pr)
}

// sweepLaneForAuthor reports which self-authored-sweep lane a PR author falls
// in: "self-authored" for the App's own login, "trusted-bot" for a login in
// the operator's trusted_bot_authors set, or ok=false for anyone else. The
// lane is recorded on the mutation claim and the merge log so audits can tell
// the two apart; both lanes pass through exactly the same eligibility gates.
func (c *Engine) sweepLaneForAuthor(author string) (string, bool) {
	author = strings.TrimSpace(author)
	if author == "" {
		return "", false
	}
	if c != nil && c.transport != nil && strings.EqualFold(author, c.transport.AppBotLogin()) {
		return "self-authored", true
	}
	if c == nil || c.trustedBotAuthors == nil {
		return "", false
	}
	if c.trustedBotAuthors()[strings.ToLower(author)] {
		return "trusted-bot", true
	}
	return "", false
}

// trustedBotLaneSkipReason is the trusted-author tier's skip reason for a PR
// it hands off to the self-authored sweep's "trusted-bot" lane.
const trustedBotLaneSkipReason = prstage.TrustedBotLaneSkipReason

// trustedAuthorReasonAppAuthored is the trusted-author tier's skip reason
// for the App's own PRs, which the self-authored lane owns. It is
// namespaced to this tier so the skip line and the stage observation never
// read as the contributor lane's.
const trustedAuthorReasonAppAuthored = prstage.TrustedAuthorReasonAppAuthored

// trustedAuthorReasonLeftToContributor is the trusted-author tier's skip
// reason for a pull request whose author holds the role but not the GitHub
// permission it asks for, when the contributor lane trusts that author: the
// contributor lane decides, and this tier has no opinion.
const trustedAuthorReasonLeftToContributor = prstage.TrustedAuthorReasonLeftToContributor

// isTrustedBotLaneAuthor reports whether author falls in the "trusted-bot"
// lane of sweepLaneForAuthor.
func (c *Engine) isTrustedBotLaneAuthor(author string) bool {
	lane, ok := c.sweepLaneForAuthor(author)
	return ok && lane == "trusted-bot"
}

func trustedRegistryClanker(labels []string) bool {
	return hasLabelFold(labels, "role/trusted") && hasLabelFold(labels, "author/clanker")
}

func (c *Engine) sentinelLabelPresent(labels []string) bool {
	sentinel := c.sentinelLabelName()
	if sentinel == "" {
		sentinel = defaultSentinelLabel
	}
	return hasLabelFold(labels, sentinel)
}

// isHeld is the sweep's single hold predicate. It defers to the transport so
// the configured hold set (generic substrings plus the exact hive-scoped
// `hive-pause/<hive-id>` dashboard hold) gates merges exactly as it gates
// enumeration. A nil engine or transport fails closed to the generic set.
func (c *Engine) isHeld(labels []string) bool {
	if c == nil || c.transport == nil {
		return hgithub.HasHoldLabel(labels)
	}
	return c.transport.IsHeldLabels(labels)
}

func (c *Engine) sentinelLabelName() string {
	if c == nil || c.sentinelLabel == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(c.sentinelLabel()))
}

// autoMergeReasonLabelBlocked is labelBlockReason's answer for the `blocked`
// label: the PR waits on another pull request (its Depends-on targets, or a
// person's own reason), and no lane merges it while the label stands.
const autoMergeReasonLabelBlocked = "label:blocked"

func (c *Engine) labelBlockReason(labels []string, trusted bool) string {
	sentinelLabel := c.sentinelLabelName()
	holdLabels := labels
	if trusted && sentinelLabel != "" {
		holdLabels = make([]string, 0, len(labels))
		for _, label := range labels {
			if !strings.EqualFold(strings.TrimSpace(label), sentinelLabel) {
				holdLabels = append(holdLabels, label)
			}
		}
	}
	for _, label := range labels {
		trimmed := strings.TrimSpace(label)
		lower := strings.ToLower(trimmed)
		switch {
		case sentinelLabel != "" && strings.EqualFold(trimmed, sentinelLabel):
			if !trusted {
				return "sentinel"
			}
		case lower == "needs-rebase":
			return autoMergeReasonLabelNeedsRebase
		case lower == "needs-human":
			return "label:needs-human"
		case lower == "do-not-merge" || strings.HasPrefix(lower, "do-not-merge/"):
			return "label:" + lower
		}
	}
	if c.isHeld(holdLabels) {
		return "label:hold"
	}
	// `blocked` is checked after the hold family so a PR wearing both keeps
	// reading as held. Every lane's prefilter and the queued lane's listing
	// call this, so one check refuses the PR on every merge path.
	if hasLabelFold(labels, hgithub.BlockedLabel) {
		return autoMergeReasonLabelBlocked
	}
	return ""
}

func (c *Engine) prefilterSelfAuthoredPR(pr *gh.PullRequest) string {
	owner, repo := prBaseRepo(pr)
	return c.prefilterSelfAuthoredPRIn(owner, repo, pr)
}

// sentinelLabelTrusted reports whether a pull request's author waives the
// sentinel label: the App or a trusted bot, and not the App's superseding
// copy of another author's pull request. An adoption copy
// (AdoptionPRBody's "Supersedes #N (…; original commits by @author
// preserved)" line, the same line Sentinel's sentinelCodeAuthor reads) is
// authored by the App but its commits are the adopted author's, so a
// sentinel label the sweep put on the copy blocks the lane exactly as it
// blocks the contributor's own pull request (GHSA-7gvm-xhjj-pr49). A
// maintainer's own re-authored takeover is authored by the maintainer, so
// it never reaches a lane this gate applies to, and the App's copy of its
// own pull request (a dco-rehome) keeps the waiver.
func (c *Engine) sentinelLabelTrusted(pr *gh.PullRequest) bool {
	if pr == nil {
		return true
	}
	author := hgithub.SafeGetLogin(pr.GetUser())
	app := ""
	if c != nil && c.transport != nil {
		app = strings.TrimSpace(c.transport.AppBotLogin())
	}
	if app == "" || !strings.EqualFold(author, app) {
		return true
	}
	n, adopted, ok := hgithub.AdoptedFrom(pr.GetBody())
	if !ok || n == pr.GetNumber() || strings.EqualFold(adopted, app) {
		return true
	}
	return false
}

// prefilterSelfAuthoredPRIn is prefilterSelfAuthoredPR for a pull request
// listed from owner/repo, which names the repository whose promotion rules
// apply (a payload rebuilt from the ForgeState cache has no base repository).
func (c *Engine) prefilterSelfAuthoredPRIn(owner, repo string, pr *gh.PullRequest) string {
	if pr == nil {
		return "missing-head-sha"
	}
	if state := pr.GetState(); state != "" && !strings.EqualFold(state, "open") {
		return "closed"
	}
	if pr.GetDraft() {
		return "draft"
	}
	if reason := c.stackedSkipReason(owner, repo, pr); reason != "" {
		return reason
	}
	// trusted waives the sentinel label for the App's own and trusted-bot
	// pull requests only. A promotion pull request's author is not trusted,
	// so a sentinel label on it (a finding the promotion check did not set
	// aside, or one placed before it matched) still blocks. The App's
	// superseding copy of another author's pull request is not trusted
	// either (sentinelLabelTrusted).
	trusted := true
	if _, ok := c.sweepLaneForAuthor(hgithub.SafeGetLogin(pr.GetUser())); !ok {
		// The prefilter has no caller context; the lane repeats the check
		// with its own before it merges anything.
		if _, promotion := c.promotionLanePRIn(context.Background(), owner, repo, pr); !promotion {
			return "not-app-authored"
		}
		trusted = false
	}
	trusted = trusted && c.sentinelLabelTrusted(pr)
	labels := labelNames(pr.Labels)
	if reason := c.humanMergeRequiredReason(pr.GetTitle(), labels); reason != "" {
		return reason
	}
	if blocked := c.labelBlockReason(labels, trusted); blocked != "" {
		return blocked
	}
	if c.transport.IsExemptLabels(labels) {
		return "exempt-label"
	}
	if pr.GetHead() == nil || pr.GetHead().GetSHA() == "" {
		return "missing-head-sha"
	}
	return ""
}

func (c *Engine) prefilterQueuedIssue(issue *gh.Issue, label string) string {
	if issue == nil || !issue.IsPullRequest() {
		return "not-pull-request"
	}
	labels := labelNames(issue.Labels)
	if !hasLabel(labels, label) {
		return "label-removed"
	}
	if reason := c.humanMergeRequiredReason(issue.GetTitle(), labels); reason != "" {
		return reason
	}
	if blocked := c.labelBlockReason(labels, false); blocked != "" {
		return blocked
	}
	if c.transport.IsExemptLabels(labels) {
		return "exempt-label"
	}
	return ""
}

func (c *Engine) prefilterTrustedAuthorPR(owner, repo string, pr *gh.PullRequest, policy TrustedAuthorPolicy) string {
	if pr == nil {
		return "missing-head-sha"
	}
	if state := pr.GetState(); state != "" && !strings.EqualFold(state, "open") {
		return "closed"
	}
	if pr.GetDraft() {
		return "draft"
	}
	if reason := c.stackedSkipReason(owner, repo, pr); reason != "" {
		return reason
	}
	labels := labelNames(pr.Labels)
	if reason := c.humanMergeRequiredReason(pr.GetTitle(), labels); reason != "" {
		return reason
	}
	if blocked := c.labelBlockReason(labels, true); blocked != "" && !staleNeedsRebaseLabel(blocked, pr) {
		return blocked
	}
	if excluded := policy.excludedLabel(labels); excluded != "" {
		if sentinelLabel := c.sentinelLabelName(); sentinelLabel != "" && strings.EqualFold(excluded, sentinelLabel) {
			excluded = ""
		}
		if excluded != "" {
			return "excluded-label:" + excluded
		}
	}
	if c.transport.IsExemptLabels(labels) {
		return "exempt-label"
	}
	if pr.GetHead() == nil || pr.GetHead().GetSHA() == "" {
		return "missing-head-sha"
	}
	// The prefilter has no caller context; the admission read only reaches
	// GitHub to carry a decision over a base refresh, and the lane repeats
	// the read with its own context before merging.
	if _, ok := c.trustedAuthorOrOperatorDecision(context.Background(), owner, repo, pr, policy); !ok {
		return "untrusted-author-role"
	}
	return ""
}

// trustedAuthorRoleOperatorApprovedPrefix is the Role recorded on a
// TrustedAuthorDecision when an operator's "Approve and let hive merge"
// admitted the head of a PR whose author holds no trusted-author role. The
// merge audit comment and log carry it, so the merge is attributed to the
// person who approved it, never to the author's trust.
const trustedAuthorRoleOperatorApprovedPrefix = "operator-approved:"

// trustedAuthorOrOperatorDecision is trustedAuthorDecision with the one
// exception the maintainer's last word allows: an untrusted author's PR
// whose current head an operator admitted (the dashboard's "Approve and
// let hive merge") is treated as trusted for this head, attributed to the
// operator. Any other untrusted author stays refused (ok=false).
func (c *Engine) trustedAuthorOrOperatorDecision(ctx context.Context, owner, repo string, pr *gh.PullRequest, policy TrustedAuthorPolicy) (TrustedAuthorDecision, bool) {
	author := hgithub.SafeGetLogin(pr.GetUser())
	decision := c.trustedAuthorDecision(author, policy.RequireRole)
	if decision.Allowed {
		return decision, true
	}
	login := c.operatorAdmission(ctx, owner, repo, pr.GetNumber(), pr.GetHead().GetSHA())
	if login == "" {
		return decision, false
	}
	return TrustedAuthorDecision{Allowed: true, Role: trustedAuthorRoleOperatorApprovedPrefix + login}, true
}

// missingPermissionReason is why the trusted-author tier stops at an author
// GitHub does not report as able to write to the repository. The permission is
// this tier's own requirement: a contributor lane that serves the repository
// and admits the author by registry tier carries the pull request through its
// own gates. With no such lane it is a person's call.
func (c *Engine) missingPermissionReason(displayRepo, author string, policy TrustedAuthorPolicy) string {
	if lane := c.currentContributorLanePolicy(); lane.repoAllowed(displayRepo) && c.admittedRegistryTier(author, lane) != "" {
		return trustedAuthorReasonLeftToContributor
	}
	if policy.RequireGitHubPermission {
		return "author-permission-missing"
	}
	return "fork-non-member"
}

// leftToContributorLane reports whether the trusted-author tier last left
// this exact head to the contributor lane (missingPermissionReason).
func (c *Engine) leftToContributorLane(owner, repo string, number int, sha string) bool {
	v, ok := c.mergeTrainVerdictFor(stageLaneTrusted, owner, repo, number, sha)
	return ok && v.reason == trustedAuthorReasonLeftToContributor
}

// operatorApprovedDecision reports whether a decision came from
// an operator's admission of the head (trustedAuthorOrOperatorDecision, or the
// same admission read when the author's GitHub permission is missing).
func operatorApprovedDecision(d TrustedAuthorDecision) bool {
	return strings.HasPrefix(d.Role, trustedAuthorRoleOperatorApprovedPrefix)
}

func (c *Engine) listQueuedPullRequestIssues(ctx context.Context, owner, repo, label string) ([]*gh.Issue, error) {
	opts := &gh.IssueListByRepoOptions{
		State:       "open",
		Labels:      []string{label},
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	var all []*gh.Issue
	for {
		issues, resp, err := c.gh.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return nil, fmt.Errorf("listing queued PRs for %s/%s: %w", owner, repo, err)
		}
		all = append(all, issues...)
		if resp.NextPage == 0 {
			return all, nil
		}
		opts.ListOptions.Page = resp.NextPage
	}
}

func (c *Engine) trySweepTrustedAuthorPR(ctx context.Context, displayRepo, owner, repo string, number int, policy TrustedAuthorPolicy) (AutoMergeSweepEvent, string, error) {
	var admitted string
	event, reason, err := c.trySweepTrustedAuthorPRAdmitting(ctx, displayRepo, owner, repo, number, policy, &admitted)
	c.settleStageTrustedAuthorMerges(owner, repo, number, admitted, policy.HoldLabel, reason, err)
	return event, reason, err
}

// trySweepTrustedAuthorPRAdmitting is trySweepTrustedAuthorPR's evaluation.
// It sets *admitted to the head once the author is admitted for it, so the
// caller can record from the outcome whether this lane merges that head
// over a reviewer's requires_human verdict (hivecommons/hive#19421).
func (c *Engine) trySweepTrustedAuthorPRAdmitting(ctx context.Context, displayRepo, owner, repo string, number int, policy TrustedAuthorPolicy, admitted *string) (AutoMergeSweepEvent, string, error) {
	pr, ctx, unlock, err := c.guardedPR(ctx, owner, repo, number)
	if err != nil {
		if isGitHubStatus(err, http.StatusNotFound) {
			return AutoMergeSweepEvent{}, "gone", nil
		}
		if errors.Is(err, hgithub.ErrDestinationMergeBusy) {
			return AutoMergeSweepEvent{}, basePreparationMergeGuard, err
		}
		return AutoMergeSweepEvent{}, "fetch-pr", err
	}
	defer unlock()
	c.noteStagePR(owner, repo, number, pr)
	author := hgithub.SafeGetLogin(pr.GetUser())
	if lane, _ := c.sweepLaneForAuthor(author); lane == stageLaneSelf {
		return AutoMergeSweepEvent{}, trustedAuthorReasonAppAuthored, nil
	}
	if reason := c.prefilterTrustedAuthorPR(owner, repo, pr, policy); reason != "" {
		return AutoMergeSweepEvent{}, reason, nil
	}
	if reason := c.closingContradictionGate(owner, repo, pr); reason != "" {
		return AutoMergeSweepEvent{}, reason, nil
	}
	decision, ok := c.trustedAuthorOrOperatorDecision(ctx, owner, repo, pr, policy)
	if !ok {
		return AutoMergeSweepEvent{}, "untrusted-author-role", nil
	}
	if operatorApprovedDecision(decision) {
		c.info("trusted-author lane admitted by operator approval", "repo", displayRepo, "pr", number, "author", author, "admitted_by", strings.TrimPrefix(decision.Role, trustedAuthorRoleOperatorApprovedPrefix), "head", pr.GetHead().GetSHA())
	} else {
		c.noteStageRole(owner, repo, number, stagelabels.RoleTrusted)
	}
	verdict := c.contributorLaneVerdictFor(owner+"/"+repo, number, pr.GetHead().GetSHA())
	c.noteStageVerdict(owner, repo, number, verdict)
	priorApprover, _ := c.trustedHumanApprovalForRequiresHuman(ctx, owner, repo, number, pr.GetHead().GetSHA(), verdict)
	priorChecked := verdictNeedsHuman(stageDetail{Verdict: verdict, VerdictKnown: true})
	permission := trustedAuthorPermission{Allowed: true, Level: "not-required"}
	if (policy.RequireGitHubPermission || c.isForkPR(pr)) && !operatorApprovedDecision(decision) {
		permission, err = c.authorRepoPermission(ctx, owner, repo, author)
		if err != nil {
			return AutoMergeSweepEvent{}, "author-permission-check", err
		}
		if !permission.Allowed {
			// The approval stands in for the permission as it stands in for
			// the role: the merge is the operator's, for this head only.
			login := c.operatorAdmission(ctx, owner, repo, number, pr.GetHead().GetSHA())
			if login == "" {
				c.noteLaneAuthor(owner, repo, number, pr.GetHead().GetSHA(), stageLaneTrusted, false)
				return AutoMergeSweepEvent{}, c.missingPermissionReason(displayRepo, author, policy), nil
			}
			decision = TrustedAuthorDecision{Allowed: true, Role: trustedAuthorRoleOperatorApprovedPrefix + login}
			c.info("trusted-author lane admitted by operator approval", "repo", displayRepo, "pr", number, "author", author, "admitted_by", login, "permission", permission.Level, "head", pr.GetHead().GetSHA())
		}
	}
	if operatorApprovedDecision(decision) {
		permission = trustedAuthorPermission{Allowed: true, Level: "operator-approved"}
	}
	c.noteLaneAuthor(owner, repo, number, pr.GetHead().GetSHA(), stageLaneTrusted, true)
	if standing, err := c.hasOutstandingChangesRequested(ctx, owner, repo, number, pr.GetHead().GetSHA()); err != nil {
		return AutoMergeSweepEvent{}, "review-state-check", err
	} else if reason := standing.reason("changes-requested"); reason != "" {
		return AutoMergeSweepEvent{}, reason, nil
	}
	// The author is admitted. Unlike the self-authored lane, this one holds
	// on a requires_human verdict only through mergeReviewGate, i.e. when
	// the review gate enforces (hivecommons/hive#19421).
	*admitted = pr.GetHead().GetSHA()
	mergeableState := strings.ToLower(strings.TrimSpace(pr.GetMergeableState()))
	// See trySweepSelfAuthoredPR: the queue bypass is an explicit opt-in.
	queueSkipsBase := sync.OnceValue(func() bool { return c.nativeQueueSkipsCurrentBase(ctx, owner+"/"+repo, pr) })
	// See trySweepSelfAuthoredPR: on a base GitHub requires up-to-date
	// branches for, the current-base gate below owns the update.
	if (mergeableState == "behind" || c.nativeQueueRejectedHeadBehind(ctx, owner+"/"+repo, pr)) && !queueSkipsBase() && !c.requireCurrentBaseFor(owner+"/"+repo) && !integrationCombinedBaseProvided(ctx) && !c.strictBaseBehind(owner, repo, pr) {
		headSHA := ""
		if pr.GetHead() != nil {
			headSHA = pr.GetHead().GetSHA()
		}
		if headSHA == "" {
			return AutoMergeSweepEvent{}, "missing-head-sha", nil
		}
		if !branchUpdateBudgetFrom(ctx).allows() {
			return AutoMergeSweepEvent{}, autoMergeReasonBehindBudgetExhausted, nil
		}
		return c.updateBranchAndSkip(ctx, displayRepo, owner, repo, number, headSHA, pr.GetBase().GetSHA(), "behind", pr)
	}
	if mergeableState == "dirty" || mergeableState == "conflicting" {
		return c.mergeForwardOrConflict(ctx, displayRepo, owner, repo, pr, number)
	}
	headSHA := ""
	if pr.GetHead() != nil {
		headSHA = pr.GetHead().GetSHA()
	}
	if headSHA == "" {
		return AutoMergeSweepEvent{}, "missing-head-sha", nil
	}
	method, methodReason := c.mergeMethodWithReason(ctx, owner, repo, pr)
	mergeClaim := effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindPullRequestMerge,
		Target: fmt.Sprintf("%d", number),
		Actor:  "automerge",
		Inputs: mergeClaimInputs(method, methodReason, headSHA, "trusted-author"),
	}
	c.reconcileOpenPRMergeEffect(ctx, mergeClaim, owner, repo, number)
	baseBranch := ""
	if pr.GetBase() != nil {
		baseBranch = pr.GetBase().GetRef()
	}
	headPushedAt := c.headPushedAt(ctx, owner, repo, number, headSHA, pr)
	ciState, _, err := c.commitCIForPRSkipping(ctx, owner, repo, baseBranch, headSHA, number, headPushedAt, expectedCheckCacheFromContext(ctx), nil)
	green, reason := ciState.Green, ciState.Reason
	if err != nil {
		return AutoMergeSweepEvent{}, reason, err
	}
	if !green {
		// A required check whose producing job was skipped never reports
		// (#22898): name it so the PR parks for a person.
		return AutoMergeSweepEvent{}, c.requiredCheckSkippedReason(displayRepo, number, headSHA, ciState, reason), nil
	}
	if held, reason, err := c.releaseHoldActive(ctx, owner, repo, baseBranch); err != nil {
		return AutoMergeSweepEvent{}, reason, err
	} else if held {
		return AutoMergeSweepEvent{}, reason, nil
	}
	if fence := c.carriedFenceGate(ctx, displayRepo, owner, repo, pr); fence != "" {
		return AutoMergeSweepEvent{}, fence, nil
	}
	if humanReason, err := c.humanMergePathGate(ctx, displayRepo, owner, repo, pr); err != nil || humanReason != "" {
		return AutoMergeSweepEvent{}, humanReason, err
	}
	ctx = hgithub.WithPRCommitList(ctx, owner, repo, number)
	if linkedReason, err := c.linkedIssueGate(ctx, owner, repo, pr); err != nil {
		return AutoMergeSweepEvent{}, linkedReason, err
	} else if linkedReason != "" {
		return AutoMergeSweepEvent{}, c.securityReasonOverLinkedIssue(ctx, displayRepo, owner, repo, pr, headSHA, linkedReason), nil
	}
	if reason, err := c.contributorDCOGate(ctx, owner, repo, pr); err != nil || reason != "" {
		return AutoMergeSweepEvent{}, reason, err
	}
	// Decision gate (auto_merge.decision_gate): a trusted author's role
	// vouches for who they are, not for a credential change nobody read. A
	// credential, keystore, auth or secret path, or the sentinel alert label
	// (which labelBlockReason lets through for trusted authors), waits for a
	// person's decision on this head.
	if decisionReason, err := c.decisionGate(ctx, displayRepo, owner, repo, pr, headSHA); err != nil || decisionReason != "" {
		return AutoMergeSweepEvent{}, decisionReason, err
	}
	// Workflow-file fence: nor does the role approve a workflow or action
	// edit; an owner approves this head, the author's own typed
	// `/hive decision approve` included when the author is one.
	if fenceReason, err := c.workflowFenceGate(ctx, displayRepo, owner, repo, pr, headSHA); err != nil || fenceReason != "" {
		return AutoMergeSweepEvent{}, fenceReason, err
	}
	// Current-base gate (hivecommons/hive#13634): only a green head that
	// every gate above lets through is worth an update-branch commit.
	if c.requireCurrentBaseFor(owner+"/"+repo) && !queueSkipsBase() {
		if reviewReason := c.mergeReviewGate(ctx, displayRepo, owner, repo, stageLaneTrusted, number, pr, headSHA, priorApprover, priorChecked); reviewReason != "" {
			return AutoMergeSweepEvent{}, reviewReason, nil
		}
		if ev, reason, stop, err := c.currentBaseGate(ctx, displayRepo, owner, repo, number, baseBranch, headSHA, true, "behind", pr, stageLaneTrusted); stop {
			return ev, reason, err
		}
	}
	if gateReason, err := c.forgestateMergeGate(ctx, owner, repo, number, headSHA); gateReason != "" || err != nil {
		return AutoMergeSweepEvent{}, gateReason, err
	}
	current, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:trusted_author_automerge_sweep"), owner, repo, number)
	if err != nil {
		if isGitHubStatus(err, http.StatusNotFound) {
			return AutoMergeSweepEvent{}, "gone", nil
		}
		return AutoMergeSweepEvent{}, "fetch-pr-recheck", err
	}
	currentHeadSHA := ""
	if current.GetHead() != nil {
		currentHeadSHA = current.GetHead().GetSHA()
	}
	if currentHeadSHA == "" || currentHeadSHA != headSHA {
		return AutoMergeSweepEvent{}, "head-changed-since-eval", nil
	}
	// The swarm reviews human PRs too (hivecommons/hive#12974), so the same
	// review gate the self-authored lane runs sits in front of this merge:
	// a trusted author's role vouches for who they are, not for an
	// unreviewed head.
	if reviewReason := c.mergeReviewGate(ctx, displayRepo, owner, repo, stageLaneTrusted, number, current, headSHA, priorApprover, priorChecked); reviewReason != "" {
		return AutoMergeSweepEvent{}, reviewReason, nil
	}
	if skip, reason := c.emptyDiffMergeSkip(ctx, owner, repo, current); skip {
		return AutoMergeSweepEvent{}, reason, nil
	}
	if hold := mergeTrainCandidateHold(ctx); hold != "" {
		return AutoMergeSweepEvent{}, hold, nil
	}
	// A trusted author's role vouches for who they are, not for a head
	// whose workflow runs are still going or failed (auto_merge.ci_awareness).
	if reason, err := c.ciAwarenessMergeGate(ctx, owner, repo, current, headSHA); reason != "" || err != nil {
		return AutoMergeSweepEvent{}, reason, err
	}
	if reason, err := c.tryNativeQueue(ctx, current, mergeClaim); reason != "" || err != nil {
		return AutoMergeSweepEvent{}, reason, err
	}

	// A base with no usable native queue may land the train's ready
	// members as one train pull request instead (hivecommons/hive#26268).
	if reason, err := c.tryTrainPullRequest(ctx, current); reason != "" || err != nil {
		return AutoMergeSweepEvent{}, reason, err
	}

	attempt := mergeAttempt{owner: owner, repo: repo, base: baseBranch, number: number, head: headSHA, state: current.GetMergeableState(), method: method}
	if refused := c.knownMergeRefusal(attempt); refused != "" {
		return AutoMergeSweepEvent{}, refused, nil
	}

	mergeMessage, mergeOpts, refused := c.mergeOptions(ctx, owner, repo, current, headSHA, method)
	if refused != "" {
		return AutoMergeSweepEvent{}, refused, nil
	}
	var mergeResult *gh.PullRequestMergeResult
	mergeOut, err := c.executeMergeEffect(ctx, mergeClaim, owner, repo, number, headSHA, func(ctx context.Context) (effects.Result, error) {
		var apiErr error
		mergeResult, _, apiErr = c.gh.PullRequests.Merge(ctx, owner, repo, number, mergeMessage, mergeOpts)
		if apiErr != nil {
			return effects.Result{}, hgithub.MergeAPIErrorNotApplied(apiErr)
		}
		return effects.Result{Provenance: mergeResult.GetSHA()}, nil
	})
	if err != nil {
		if reason, ok := c.mergeGateRefusalReason(ctx, owner, repo, number, headSHA, err); ok {
			return AutoMergeSweepEvent{}, reason, nil
		}
		if c.requiredChecksExpected(attempt, err) {
			return c.updateBranchAndSkip(ctx, displayRepo, owner, repo, number, headSHA, pr.GetBase().GetSHA(), "required-checks-expected", pr)
		}
		if refused := c.refusedMerge(ctx, attempt, err); refused != "" {
			return AutoMergeSweepEvent{}, refused, nil
		}
		return AutoMergeSweepEvent{}, "merge-failed", err
	}
	if mergeResult == nil {
		mergeResult = &gh.PullRequestMergeResult{Merged: gh.Ptr(true), SHA: gh.Ptr(mergeOut.Provenance)}
	}
	if !mergeResult.GetMerged() {
		return AutoMergeSweepEvent{}, "merge-not-applied", nil
	}
	c.transport.RecordPRMergedAudit(owner+"/"+repo, number, method, mergeResult.GetSHA(), hgithub.PRAuditPathSweep)
	if err := c.commentTrustedAuthorMerge(ctx, owner, repo, number, author, decision.Role, permission.Level, headSHA); err != nil {
		c.warn("trusted-author automerge audit comment failed", "repo", displayRepo, "pr", number, "error", err)
	}
	event := AutoMergeSweepEvent{
		Repo:     displayRepo,
		Number:   number,
		Author:   author,
		HeadSHA:  headSHA,
		MergeSHA: mergeResult.GetSHA(),
		Tier:     "trusted-author",
	}
	c.info("trusted-author automerge sweep merged PR", "repo", displayRepo, "pr", number, "author", author, "role", decision.Role, "permission", permission.Level, "merge_sha", event.MergeSHA)
	return event, "", nil
}

func (c *Engine) authorRepoPermission(ctx context.Context, owner, repo, author string) (trustedAuthorPermission, error) {
	level, _, err := c.gh.Repositories.GetPermissionLevel(ctx, owner, repo, author)
	if err != nil {
		return trustedAuthorPermission{}, err
	}
	permission := strings.ToLower(strings.TrimSpace(level.GetPermission()))
	roleName := strings.ToLower(strings.TrimSpace(level.GetRoleName()))
	display := roleName
	if display == "" {
		display = permission
	}
	allowed := permission == "admin" || permission == "write" || roleName == "admin" || roleName == "maintain" || roleName == "write"
	return trustedAuthorPermission{Allowed: allowed, Level: display}, nil
}

func (c *Engine) isForkPR(pr *gh.PullRequest) bool {
	if pr == nil || pr.GetHead() == nil || pr.GetBase() == nil {
		return false
	}
	headRepo := ""
	if pr.GetHead().GetRepo() != nil {
		headRepo = pr.GetHead().GetRepo().GetFullName()
	}
	baseRepo := ""
	if pr.GetBase().GetRepo() != nil {
		baseRepo = pr.GetBase().GetRepo().GetFullName()
	}
	return headRepo != "" && baseRepo != "" && !strings.EqualFold(headRepo, baseRepo)
}

// leaveBaseSyncToDependencyBot reports whether pr's head branch belongs to a
// dependency bot (hgithub.DependencyBotBranch) and, if so, logs once per head
// and step that the hive leaves the base sync to the bot. Every automerge
// write that would put a hive commit on someone else's head to bring it up to
// date — update-branch, merge-forward, a merge-train rebase request — asks
// this first: Renovate stops rebasing a branch for good once another identity
// has committed to it (projectbluefin/utah#1097), and under strict freshness
// it rebases a behind branch itself. A Dependabot branch is the exception on
// the update-branch steps (dependabotUpdateBranchAllowed, #18441). A nil PR
// is never a bot branch.
//
// A branch any configured auto_merge.promotions rule names (base, author
// and head ref; no GitHub call) is left alone the same way, matched or not,
// whether or not the promotion lane runs (promotionBranch): the workflow
// that opened it owns it, and a hive merge of the target into it would take
// the head off the source branch for good.
func (c *Engine) leaveBaseSyncToDependencyBot(displayRepo, owner, repo string, pr *gh.PullRequest, step string) bool {
	if pr == nil {
		return false
	}
	if c.promotionBranch(owner, repo, pr) {
		number, headSHA := pr.GetNumber(), pr.GetHead().GetSHA()
		if c.markTerminalHoldLogged(owner, repo, number, headSHA, "promotion-branch:"+step) {
			c.info("automerge: branch is a promotion branch; the hive never updates it",
				"repo", displayRepo, "pr", number, "head", headSHA, "head_ref", pr.GetHead().GetRef(), "step", step)
		}
		return true
	}
	headRef, author := pr.GetHead().GetRef(), hgithub.SafeGetLogin(pr.GetUser())
	if !hgithub.DependencyBotBranch(headRef, author) {
		return false
	}
	if dependabotUpdateBranchAllowed(pr, step) {
		// Dependabot never rebases a merely-behind branch and ignores the
		// App's commands, so the App updates it (#18441).
		return false
	}
	number, headSHA := pr.GetNumber(), pr.GetHead().GetSHA()
	if c.markTerminalHoldLogged(owner, repo, number, headSHA, "dependency-bot:"+step) {
		c.info("automerge: branch belongs to a dependency bot; leaving the base sync to the bot",
			"repo", displayRepo, "pr", number, "head", headSHA, "head_ref", headRef, "author", author, "step", step)
	}
	return true
}

// updateBranchAndSkip brings a behind head up to date with its base and
// skips the merge this tick. baseSHA is the base commit the caller saw (the
// PR's base.sha, or the compared base tip); with headSHA it keys the memo of a
// workflow-file refusal, so a head GitHub refused to update is not sent again
// every tick (projectbluefin/utah#1001) until the head or the base moves.
// pr is the PR payload the lane evaluated (fork head, dependency-bot branch);
// nil reads as a same-repo, non-bot head. A dependency bot's branch other than
// Dependabot's is never updated: it holds as "behind" until the bot rebases it.
func (c *Engine) updateBranchAndSkip(ctx context.Context, displayRepo, owner, repo string, number int, headSHA, baseSHA, reason string, pr *gh.PullRequest) (AutoMergeSweepEvent, string, error) {
	if hold := c.trainPRHoldReason(owner, repo, number, ""); hold != "" {
		return AutoMergeSweepEvent{}, hold, nil
	}
	if c.promotionBranch(owner, repo, pr) {
		c.leaveBaseSyncToDependencyBot(displayRepo, owner, repo, pr, "update-branch")
		return AutoMergeSweepEvent{}, autoMergeReasonPromotionBehindTarget, nil
	}
	if c.leaveBaseSyncToDependencyBot(displayRepo, owner, repo, pr, "update-branch") {
		return AutoMergeSweepEvent{}, "behind", nil
	}
	// An open hive adoption copy carries this PR's work: a base merge on the
	// original only makes its head contain the copy's again
	// (hivecommons/hive#23328). It holds as behind.
	if copyPR := c.stageStoreOrShared().BaseSyncSupersededBy(owner+"/"+repo, number); copyPR > 0 {
		c.debug("automerge update-branch skipped: an open hive adoption copy supersedes this PR", "repo", displayRepo, "pr", number, "copy", copyPR, "reason", reason)
		return AutoMergeSweepEvent{}, "behind", nil
	}
	// Queue-aware base sync (#22646): on a queue-gated base the merge queue
	// re-tests on the current base, so the update would only restart the
	// PR's CI. The PR holds as behind, exactly as a dependency bot's does.
	if d, skip := c.skipBaseSyncForPR(ctx, owner, repo, number, pr.GetBase().GetRef(), pr.GetMergeableState()); skip {
		c.info("automerge update-branch skipped: "+d.Reason, "repo", displayRepo, "pr", number, "reason", reason)
		return AutoMergeSweepEvent{}, "behind", nil
	}
	fork := c.isForkPR(pr)
	if fork {
		if checks := c.waitingForkGuard(ctx, owner, repo, number, headSHA); len(checks) > 0 {
			// projectbluefin/utah-packages#862: 13 merge-of-main heads while
			// the PR waited on a maintainer's exact-head Canary run; each one
			// discarded the run it waited for.
			c.debug("automerge update-branch skipped: the head waits on a fork-guarded check a maintainer runs for that exact head", "repo", displayRepo, "pr", number, "head", headSHA, "checks", checks)
			return AutoMergeSweepEvent{}, "required-check-failing:" + checks[0], nil
		}
	}
	if c.branchUpdateWorkflowRefused(owner, repo, number, headSHA, baseSHA) {
		c.debug("automerge update-branch not retried: GitHub refused it for this head and base", "repo", displayRepo, "pr", number, "head", headSHA, "base", baseSHA)
		return AutoMergeSweepEvent{}, branchUpdateWorkflowRefusalReason(fork), nil
	}
	budget := branchUpdateBudgetFrom(ctx)
	if !budget.allows() {
		// The lane's budget for this repository and sweep is spent
		// (auto_merge.branch_updates.max_per_repo_per_sweep): still behind,
		// retried next sweep, nothing owed by the author.
		return AutoMergeSweepEvent{}, autoMergeReasonBehindBudgetExhausted, nil
	}
	if err := c.executeUpdateBranchEffect(ctx, owner, repo, number, headSHA, reason); err != nil {
		if wait := preparationWaitReason(err); wait != "" {
			// Nothing was sent: the refresh is already claimed or waits.
			return AutoMergeSweepEvent{}, wait, nil
		}
		if c.requireCurrentBaseFor(owner+"/"+repo) && hgithub.IsUpdateBranchStaleHead(err) {
			if c.prHeadOutOfSync(ctx, displayRepo, owner, repo, number, headSHA) {
				return AutoMergeSweepEvent{}, autoMergeReasonHeadOutOfSync, nil
			}
			return AutoMergeSweepEvent{}, basePreparationPrefix + "snapshot-changed", nil
		}
		switch classifyUpdateBranchError(err, fork) {
		case updateBranchUpToDate:
			return AutoMergeSweepEvent{}, "check-pending", nil
		case updateBranchForkNotEditable:
			c.info("automerge update-branch skipped: fork head not editable by the app", "repo", displayRepo, "pr", number, "reason", reason)
			return AutoMergeSweepEvent{}, autoMergeReasonForkNotEditable, nil
		case updateBranchForkWorkflowUpdate:
			c.markBranchUpdateWorkflowRefused(owner, repo, number, headSHA, baseSHA)
			c.info("automerge update-branch refused: the base changed workflow files and the head is in a fork the app cannot push them to", "repo", displayRepo, "pr", number, "reason", reason)
			return AutoMergeSweepEvent{}, autoMergeReasonForkWorkflowUpdate, nil
		case updateBranchWorkflowPermission:
			c.markBranchUpdateWorkflowRefused(owner, repo, number, headSHA, baseSHA)
			c.info("automerge update-branch refused: the base changed workflow files and the app token lacks the workflows permission", "repo", displayRepo, "pr", number, "reason", reason)
			return AutoMergeSweepEvent{}, autoMergeReasonWorkflowPermission, nil
		case updateBranchConflict:
			return AutoMergeSweepEvent{}, "conflicting", nil
		}
		// An attempt that failed for no reason GitHub named counts, as it
		// always did in the self-authored sweep: a base that keeps failing
		// must not take every tick's calls.
		budget.spend()
		return AutoMergeSweepEvent{}, "update-branch", err
	}
	budget.spend()
	c.info("automerge update-branch", "repo", displayRepo, "pr", number, "reason", reason)
	if c.requireCurrentBaseFor(owner + "/" + repo) {
		return AutoMergeSweepEvent{Repo: displayRepo, Number: number, HeadSHA: headSHA, BranchUpdated: true}, basePreparationReady, nil
	}
	return AutoMergeSweepEvent{Repo: displayRepo, Number: number, HeadSHA: headSHA, BranchUpdated: true}, "check-pending", nil
}

const (
	autoMergeReasonForkNotEditable    = prstage.AutoMergeReasonForkNotEditable
	autoMergeReasonForkWorkflowUpdate = prstage.AutoMergeReasonForkWorkflowUpdate
	autoMergeReasonWorkflowPermission = prstage.AutoMergeReasonWorkflowPermission
)

type updateBranchFailure = hgithub.BranchUpdateFailure

const (
	updateBranchOther              = hgithub.BranchUpdateOther
	updateBranchConflict           = hgithub.BranchUpdateConflict
	updateBranchUpToDate           = hgithub.BranchUpdateUpToDate
	updateBranchForkNotEditable    = hgithub.BranchUpdateForkNotEditable
	updateBranchWorkflowPermission = hgithub.BranchUpdateWorkflowPermission
	updateBranchForkWorkflowUpdate = hgithub.BranchUpdateForkWorkflowUpdate
)

// classifyUpdateBranchError is hgithub.ClassifyBranchUpdateError, shared
// with the hold guard's keep-mergeable update.
func classifyUpdateBranchError(err error, fork bool) updateBranchFailure {
	return hgithub.ClassifyBranchUpdateError(err, fork)
}

func (c *Engine) executeUpdateBranchEffect(ctx context.Context, owner, repo string, number int, headSHA, reason string) error {
	if hold := c.trainPRHoldReason(owner, repo, number, ""); hold != "" {
		// A new head on a member voids the open train pull request.
		return &preparationWait{hold}
	}
	if c.requireCurrentBaseFor(owner + "/" + repo) {
		if err := c.claimBasePreparationUpdate(ctx, owner, repo, number, headSHA); err != nil {
			return err
		}
	}
	inputs := map[string]string{"expected_head_sha": headSHA, "reason": reason}
	observe := func(ctx context.Context) (effects.ExternalState, error) {
		pr, _, getErr := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:automerge_reconcile_branch_update"), owner, repo, number)
		if getErr != nil {
			return effects.ExternalState{}, getErr
		}
		return hgithub.BranchUpdateState(pr, headSHA, owner+"/"+repo+"#"+strconv.Itoa(number)), nil
	}
	_, err := effects.ExecuteReconciling(ctx, c.mutation, effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindBranchUpdate,
		Target: strconv.Itoa(number),
		Actor:  "automerge",
		Inputs: inputs,
	}, observe, effects.DefaultUnresolvedTTL, func(ctx context.Context) (effects.Result, error) {
		var opts *gh.PullRequestBranchUpdateOptions
		if strings.TrimSpace(headSHA) != "" {
			opts = &gh.PullRequestBranchUpdateOptions{ExpectedHeadSHA: gh.Ptr(headSHA)}
		}
		_, _, apiErr := c.gh.PullRequests.UpdateBranch(ctx, owner, repo, number, opts)
		var accepted *gh.AcceptedError
		if errors.As(apiErr, &accepted) {
			apiErr = nil
		}
		if apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		return effects.Result{Provenance: owner + "/" + repo + "#" + strconv.Itoa(number)}, nil
	})
	var rejected *gh.ErrorResponse
	if c.requireCurrentBaseFor(owner+"/"+repo) && errors.As(err, &rejected) && rejected.Response != nil &&
		(rejected.Response.StatusCode == http.StatusForbidden || rejected.Response.StatusCode == http.StatusUnprocessableEntity) {
		c.forgetRejectedPreparationUpdate(owner, repo, number, headSHA)
	}
	if err == nil {
		// The next head is the hive's merge of the base, not a clanker
		// push (hivecommons/hive#20604).
		c.noteHiveBranchUpdate(ctx, owner, repo, number, headSHA)
		// A train seat held at this head survives the refresh
		// (hivecommons/hive#26252).
		c.noteMergeTrainSeatRefreshed(owner, repo, number, headSHA)
		c.noteMergeTrainStackHeadPush(owner, repo, number)
		hgithub.RecordStackRefreshHead(owner + "/" + repo)
		// A behind, conflicting or stale head is still updated: GitHub
		// refuses to merge it otherwise. Carry a valid approving verdict
		// across the clean merge the update made, so the approved PR is not
		// reset to not_started (hivecommons/pluk#584).
		if newHead, carried, cerr := hgithub.CarryApprovalAfterBranchUpdate(ctx, c.gh, owner, repo, number, headSHA, "hive:automerge_review_carry", ""); cerr != nil {
			c.warn("automerge: could not carry the approving verdict across the base update", "repo", owner+"/"+repo, "pr", number, "from", headSHA, "to", newHead, "error", cerr)
		} else if carried {
			c.info("automerge: approving verdict carried across a clean base merge", "repo", owner+"/"+repo, "pr", number, "from", headSHA, "to", newHead)
		}
	}
	return err
}

// changeRequestStanding is what the change requests standing on a PR ask
// for at its head (hasOutstandingChangesRequested).
type changeRequestStanding struct {
	// onHead: at least one standing change request still binds to the head
	// (changeRequestBindsHead), so the author owes a change.
	onHead bool
	// reReview names the reviewers whose standing change requests are all
	// on older commits the author has pushed past, when none binds to the
	// head: the PR waits on them to re-review, not on its author.
	reReview []string
}

// reason is the lane reason for the standing change requests: onHeadReason
// (the lane's own changes-requested reason) when the author owes a change,
// a ReReviewRequestedReason when only the reviewers can move it, "" when
// nothing stands.
func (s changeRequestStanding) reason(onHeadReason string) string {
	switch {
	case s.onHead:
		return onHeadReason
	case len(s.reReview) > 0:
		return prstage.ReReviewRequestedReason(s.reReview)
	}
	return ""
}

// hasOutstandingChangesRequested reads every login's latest opinionated
// review (APPROVED / CHANGES_REQUESTED / DISMISSED), so a later approval or
// a dismissal clears a change request, and sorts the CHANGES_REQUESTED ones
// by whether they still bind to head. GitHub keeps a change request
// blocking across pushes until its reviewer re-reviews, so an outdated one
// still stops the merge; it just stops being the author's to answer.
func (c *Engine) hasOutstandingChangesRequested(ctx context.Context, owner, repo string, number int, head string) (changeRequestStanding, error) {
	opts := &gh.ListOptions{PerPage: 100}
	var seen []*gh.PullRequestReview
	for {
		reviews, resp, err := c.gh.PullRequests.ListReviews(ctx, owner, repo, number, opts)
		if err != nil {
			return changeRequestStanding{}, err
		}
		seen = append(seen, reviews...)
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	c.noteStageReviews(owner, repo, number, seen)
	var out changeRequestStanding
	for _, review := range standingGitHubReviews(seen) {
		if reviewgate.NormalizeState(review.GetState(), false) != reviewgate.StateChangesRequested {
			continue
		}
		if c.changeRequestBindsHead(ctx, owner, repo, number, head, review) {
			out.onHead = true
			continue
		}
		out.reReview = append(out.reReview, strings.TrimSpace(hgithub.SafeGetLogin(review.GetUser())))
	}
	return out, nil
}

// changeRequestBindsHead reports whether a standing CHANGES_REQUESTED review
// still asks the author for something at head. It does unless it names an
// older commit and the commits since are more than base merges: the walk
// an approval uses (reviewReachesHead) carries a review over a merge of the
// base, which leaves the reviewed change as it was. A review with no
// commit, no head, or a walk GitHub could not answer binds, which keeps the
// author's turn. The head-scoped rule is latestTrustedHumanChangesRequested's
// (hivecommons/hive#13041): the author already pushed past an older review.
func (c *Engine) changeRequestBindsHead(ctx context.Context, owner, repo string, number int, head string, rv *gh.PullRequestReview) bool {
	commit, head := strings.TrimSpace(rv.GetCommitID()), strings.TrimSpace(head)
	if commit == "" || head == "" || commit == head {
		return true
	}
	reach, known := c.reviewReachesHeadKnown(ctx, owner, repo, number, head, rv)
	return !known || reach.ok
}

func (c *Engine) commentTrustedAuthorMerge(ctx context.Context, owner, repo string, number int, author, role, permission, sha string) error {
	body := fmt.Sprintf("merged by Hive trusted-author auto-merge: author @%s holds role %s and GitHub permission %s on repo; CI green at %s.", author, role, permission, sha)
	if login := strings.TrimPrefix(role, trustedAuthorRoleOperatorApprovedPrefix); login != role {
		body = fmt.Sprintf("merged by Hive on behalf of @%s, who approved this head (%s) with \"Approve and let hive merge\": author @%s holds no trusted-author role; CI green at %s.", login, stagelabels.OperatorApprovalAdmission(login), author, sha)
	}
	return c.postAutoMergeNote(ctx, owner, repo, number, body)
}

// postAutoMergeNote records that the hive merged the PR. Nobody has to act
// on it, so in github.notifications.mode: quiet (the default) it becomes the
// auto-merge section of the PR's hive:status card, edited in place: an edit
// emails nobody, where a fresh comment on every merge emailed the author and
// every watcher (~32 a day, hivecommons/hive#18452). prstatus.Write
// neutralises the @logins in it, so the card never notifies either. Mode
// normal keeps today's standalone comment. A merge that waits on a person
// is not this note: the 085 / 090 entry comments still post as their own
// comment.
func (c *Engine) postAutoMergeNote(ctx context.Context, owner, repo string, number int, body string) error {
	if c.stagePolicy().QuietNotifications {
		_, err := c.writeStatusSectionWith(ctx, owner, repo, number, prstatus.KeyAutoMerge, body, prstatus.Write)
		return err
	}
	_, _, err := c.gh.Issues.CreateComment(ctx, owner, repo, number, &gh.IssueComment{Body: gh.Ptr(body)})
	return err
}
