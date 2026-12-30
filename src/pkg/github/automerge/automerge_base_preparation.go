package automerge

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/cistatus"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	basePreparationPrefix = "base-refresh:"
	basePreparationReady  = basePreparationPrefix + "preparing"
	// basePreparationCoalescing is the wait reason when the owner's next
	// refresh is deferred because CI on its previous bot refresh is still
	// running (see preparationRefreshCoalesces).
	basePreparationCoalescing = basePreparationPrefix + "coalescing"
	// preparationRefreshCoalesceMaxWait bounds both coalescing waits: how
	// long after its last bot refresh an owner's next refresh may be
	// deferred while that refresh's CI runs, and how long after it a current
	// successor may be held behind an owner that is green and reviewed on
	// that refresh. Past it the previous behavior returns, so neither wait
	// can stall a destination forever.
	preparationRefreshCoalesceMaxWait = 30 * time.Minute
	// preparationCompareFilesCap is the most files GitHub returns in one
	// compare response; a list this long may be truncated and never proves
	// that a base delta misses the PR's files.
	preparationCompareFilesCap = 300
)

var sharedBasePreparation = NewBasePreparationStore(filepath.Join(stagelabels.DefaultStateDir, "base-preparation"))

type preparationWait struct{ reason string }

func (e *preparationWait) Error() string { return e.reason }

func preparationWaitReason(err error) string {
	var wait *preparationWait
	if errors.As(err, &wait) {
		return wait.reason
	}
	return ""
}

func (c *Engine) preparationStore() *BasePreparationStore {
	if c.basePreparation != nil {
		return c.basePreparation
	}
	return sharedBasePreparation
}

func (c *Engine) preparationWindow() time.Duration {
	// Use the existing CI/review dwell, including the operator's override.
	// A disabled stall clock must not disable bounded ownership.
	d := stagelabels.Dwell(stagelabels.ReviewPending, c.stagePolicy().Dwell)
	if d <= 0 {
		d = stagelabels.ReviewPending.Dwell()
	}
	return d
}

// preparationInvalidPR applies the live terminal gates without requiring
// green CI or a new verdict: those are expected to become pending after our
// refresh.
func (c *Engine) preparationInvalidPR(pr *gh.PullRequest, base string, repair bool) string {
	switch {
	case !strings.EqualFold(pr.GetState(), "open"):
		return "closed"
	case pr.GetBase().GetRef() != base:
		return "retargeted"
	case pr.GetDraft():
		return "draft"
	case prMergeableStateConflicting(pr) && !repair:
		return "conflicting"
	case c.isHeld(labelNames(pr.Labels)):
		return "held"
	case c.transport.IsExemptLabels(labelNames(pr.Labels)):
		return "exempt-label"
	}
	if reason := c.humanMergeRequiredReason(pr.GetTitle(), labelNames(pr.Labels)); reason != "" {
		return reason
	}
	return ""
}

func preparationQueued(front int) string {
	return fmt.Sprintf("%s%d", basePreparationQueuedPrefix, front)
}

// admitBasePreparation is called only after admission gates, not after the
// current-base gate: a green/reviewed behind head can therefore enter. It
// answers "" when number holds a refresh slot of the base, as the front of
// its merge train, and otherwise the reason it waits. Every call first takes
// the slot away from a front that cannot use it now
// (automerge_merge_train_front.go), so a stuck front never holds the ready
// members behind it.
func (c *Engine) admitBasePreparation(ctx context.Context, owner, repo, base string, number int, head, lane string, repair bool) (string, error) {
	reason := ""
	yieldedOwner := preparationCandidate{}
	var yields []mergeTrainFrontYielded
	tookOver, stillWaiting := 0, 0
	now := c.now()
	key := preparationKey(owner, repo, base)
	err := c.preparationStore().change(key, func(st *basePreparation) error {
		var err error
		if yields, err = c.preparationYieldFronts(ctx, owner, repo, base, st, now); err != nil {
			return err
		}
		defer func() { tookOver, stillWaiting = st.Owner.Number, len(st.Waiting) }()
		// Before the caller's own ticket is looked up: one that lapsed while
		// it waited is renewed here, not dropped at the moment of its turn.
		c.dropExpiredPreparationTickets(st, now)
		if _, holds := st.front(number); holds {
			return nil // kept through the pending checks and review of its own refresh
		}
		i := slices.IndexFunc(st.Waiting, func(w preparationCandidate) bool { return w.Number == number })
		if i < 0 {
			st.Waiting = append(st.Waiting, preparationCandidate{Number: number, Head: head, Lane: lane, Repair: repair, Since: now})
			i = len(st.Waiting) - 1
		} else {
			st.Waiting[i].Head = head
		}
		candidate, _, err := c.gh.PullRequests.Get(ctx, owner, repo, number)
		if err != nil {
			return err
		}
		if candidate.GetHead().GetSHA() != head {
			reason = basePreparationPrefix + "snapshot-changed"
			return nil
		}
		if why := c.preparationInvalidPR(candidate, base, repair); why == "conflicting" {
			// The head is the one the lane evaluated; GitHub has only now
			// worked out that it conflicts with the new base. Name that: a
			// reason that alternates with "conflicting" reads as a loop, and
			// the stall fallback parks the pull request for a person.
			reason = why
			return nil
		} else if why != "" {
			reason = basePreparationPrefix + "snapshot-changed"
			return nil
		}
		place := c.mergeOrderOf(owner, repo, candidate)
		st.Waiting[i].Created, st.Waiting[i].Priority, st.Waiting[i].EndUser = place.Opened, place.Class, place.EndUser
		st.Waiting[i].Ready = st.noteReady(number, head, now)
		c.preparationMarkOutside(ctx, owner, repo, st, now)
		// The caller's turn in the one order, read before the selection
		// loop below: that loop deletes tickets — a head that turned
		// conflicting after the gates above passed it, one that expired
		// while it waited — the caller's own included, and the pass then
		// waits behind the line instead of reading a ticket that is gone.
		mineOrder := preparationTurn(st, st.Waiting[i]).order()
		c.preparationOrderWaiting(st, now)
		var yielded preparationCandidate
		if st.Owner.Number != 0 {
			if c.preparationParallelSlot(ctx, owner, repo, st, candidate, repair) {
				ahead, err := c.preparationParallelTurn(ctx, owner, repo, base, st, number, now)
				if err != nil {
					return err
				}
				if ahead == 0 {
					st.Waiting = slices.DeleteFunc(st.Waiting, func(w preparationCandidate) bool { return w.Number == number })
					front := preparationCandidate{Number: number, Head: head, Lane: lane, Since: now, Created: candidate.GetCreatedAt().Time}
					st.Parallel = append(st.Parallel, front)
					c.info("merge train front selected", "repo", owner+"/"+repo, "base", base, "pr", number, "head", head, "lane", lane,
						"beside", st.Owner.Number, "refreshing", len(st.fronts()), "max_concurrent_refreshes", c.mergeTrainMaxConcurrentRefreshes(owner+"/"+repo))
					return nil
				}
				reason = c.preparationWaitingBehind(ctx, owner, repo, st, candidate, ahead)
				return nil
			}
			front, _, err := c.gh.PullRequests.Get(ctx, owner, repo, st.Owner.Number)
			if err != nil {
				return err
			}
			if st.Owner.Repair || repair || len(st.Parallel) > 0 || !c.preparationCompleted(ctx, owner, repo, front, st.Attempts[st.Owner.Number]) ||
				!c.preparationMayPass(ctx, owner, repo, base, candidate, front, lane, st.Owner.Lane) {
				reason = c.preparationWaitingBehind(ctx, owner, repo, st, candidate, st.Owner.Number)
				return nil
			}
			yielded = st.Owner
			ticket := yielded
			ticket.Head = front.GetHead().GetSHA()
			ticket.Yielded = true
			st.Waiting = append([]preparationCandidate{ticket}, st.Waiting...)
			st.Owner = preparationCandidate{}
		}
		if st.Owner.Number == 0 {
			passed := 0
			for index := 0; index < len(st.Waiting); {
				next := st.Waiting[index]
				live, why, err := c.preparationFrontLive(ctx, owner, repo, base, next, next.Repair)
				if err != nil {
					return err
				}
				if why == "" && live.GetHead().GetSHA() != next.Head {
					why = "head-changed-before-preparation"
				}
				if why != "" || c.preparationTicketExpired(next, now) {
					if next.Yielded && why == "head-changed-before-preparation" {
						// The head its refresh finished on is gone: a push owes CI
						// and review again. It rejoins when its lane finds it
						// ready; until then it blocks nobody.
						yields = append(yields, mergeTrainFrontYielded{number: next.Number, head: live.GetHead().GetSHA(), why: mergeTrainYieldHeadChanged})
					}
					st.Waiting = slices.Delete(st.Waiting, index, index+1)
					continue
				}
				if next.Number != number {
					if pass := c.mergeTrainFrontYieldWhy(ctx, owner, repo, base, live, next, st.Attempts[next.Number], false, now); pass != "" {
						// A member that cannot use the slot now is passed over. One
						// whose refresh had run (Yielded) is no longer in flight:
						// its ticket goes, and it rejoins behind the others.
						if next.Yielded {
							c.preparationNoteYield(st, next.Number, next.Head, pass, now)
							yields = append(yields, mergeTrainFrontYielded{number: next.Number, head: next.Head, why: pass})
							st.Waiting = slices.Delete(st.Waiting, index, index+1)
							continue
						}
						c.debug("merge train member passed over", "repo", owner+"/"+repo, "base", base, "pr", next.Number, "reason", pass, "by", number)
						index++
						continue
					}
					if !repair && !next.Repair && !next.Yielded && c.preparationNotReady(ctx, owner, repo, live, next.Lane) {
						// The slot is free and this member is back in CI or review:
						// it keeps its ticket and blocks nobody that is ready. One
						// whose own refresh already ran (Yielded) is being re-checked
						// to merge and keeps its place below.
						c.debug("merge train member passed over", "repo", owner+"/"+repo, "base", base, "pr", next.Number, "reason", mergeTrainYieldNotReady, "by", number)
						index++
						continue
					}
					if passed >= preparationMaxPredecessors {
						reason = c.preparationWaitingBehind(ctx, owner, repo, st, candidate, next.Number)
						break
					}
					// Passing trades age for a slot that is not left idle; it
					// does not trade what the order puts first.
					if !repair && !next.Repair && preparationTurn(st, next).order().compareClass(mineOrder) >= 0 && c.preparationMayPass(ctx, owner, repo, base, candidate, live, lane, next.Lane) {
						passed++
						index++
						continue
					}
					reason = c.preparationWaitingBehind(ctx, owner, repo, st, candidate, next.Number)
					break
				}
				st.Waiting = slices.Delete(st.Waiting, index, index+1)
				next.Since = now
				next.Lane = lane
				next.Repair = repair
				st.Owner = next
				c.info("automerge base preparation selected", "repo", owner+"/"+repo, "base", base, "pr", next.Number, "head", next.Head, "lane", next.Lane)
				break
			}
		}
		if yielded.Number != 0 && st.Owner.Number != number {
			// A later ambiguous predecessor prevented admission; do not
			// relinquish a completed owner's durable priority for nothing.
			st.Owner = yielded
			st.Waiting = slices.DeleteFunc(st.Waiting, func(w preparationCandidate) bool { return w.Number == yielded.Number })
		} else if yielded.Number != 0 {
			yieldedOwner = yielded
		}
		if st.Owner.Number != number {
			if reason == "" {
				reason = c.preparationWaitingBehind(ctx, owner, repo, st, candidate, st.Owner.Number)
			}
			front := st.Owner.Number
			if front == 0 && len(st.Waiting) > 0 {
				front = st.Waiting[0].Number
			}
			c.info("automerge base preparation waiting", "repo", owner+"/"+repo, "base", base, "pr", number, "front", front, "reason", reason)
		}
		return nil
	})
	if err == nil {
		c.reportMergeTrainFrontYields(owner, repo, base, yields, tookOver, stillWaiting)
	}
	if err == nil && yieldedOwner.Number != 0 {
		c.info("automerge base preparation completed owner yielded", "repo", owner+"/"+repo, "base", base, "pr", number, "head", head, "former_owner", yieldedOwner.Number, "former_since", yieldedOwner.Since)
	}
	return reason, err
}

// claimBasePreparationUpdate writes the attempt BEFORE issuing update-branch.
// Neither a new Engine, another lane nor a pod restart repeats that head/base
// pair while it is unresolved. After the existing mutation reconciliation TTL,
// only a still-identical authoritative head permits a head-pinned retry.
func (c *Engine) claimBasePreparationUpdate(ctx context.Context, owner, repo string, number int, head string) error {
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation_update"), owner, repo, number)
	if err != nil {
		return err
	}
	base := pr.GetBase().GetRef()
	branch, _, err := c.gh.Repositories.GetBranch(ctx, owner, repo, base, 0)
	if err != nil {
		return err
	}
	baseSHA := branch.GetCommit().GetSHA()
	if head == "" || pr.GetHead().GetSHA() != head || base == "" || baseSHA == "" {
		return &preparationWait{basePreparationPrefix + "snapshot-changed"}
	}
	coalescedAttempt, coalesce := c.preparationRefreshCoalesces(ctx, owner, repo, base, baseSHA, pr)
	var wait string
	err = c.preparationStore().change(preparationKey(owner, repo, base), func(st *basePreparation) error {
		front, holds := st.front(number)
		if !holds {
			wait = preparationQueued(st.Owner.Number)
			return nil
		}
		if why := c.preparationInvalidPR(pr, base, front.Repair); why != "" {
			wait = why
			return nil
		}
		if st.Attempts == nil {
			st.Attempts = map[int]preparationAttempt{}
		}
		prior := st.Attempts[number]
		if prior.Head == head && prior.Base == baseSHA && c.now().Sub(prior.At) < effects.DefaultUnresolvedTTL {
			wait = basePreparationReady
			return nil
		}
		if coalesce && prior == coalescedAttempt {
			wait = basePreparationCoalescing
			return nil
		}
		st.Attempts[number] = preparationAttempt{Head: head, Base: baseSHA, At: c.now(), AuthoritativeBase: true}
		c.info("automerge base preparation refresh claimed", "repo", owner+"/"+repo, "base", base, "pr", number, "head", head, "base_sha", baseSHA)
		return nil
	})
	if err != nil {
		return err
	}
	if wait != "" {
		c.info("automerge base preparation waiting", "repo", owner+"/"+repo, "base", base, "pr", number, "reason", wait)
		return &preparationWait{wait}
	}
	return nil
}

// preparationRefreshCoalesces reports whether the owner's next refresh
// should wait for CI on its previous bot refresh instead of starting again:
// a refresh that lands while the last one's CI runs cancels that CI and
// pays for it twice. It holds only when pr is the owner, its live head is the
// result of the recorded refresh (preparationCompleted), that refresh is
// younger than preparationRefreshCoalesceMaxWait, required CI on the head is
// still in flight (pending or not reported yet, never red), and the base
// delta since the refresh provably misses every file the PR changes. Any
// unknown or failed read refreshes as before. The returned attempt is the
// one judged, so the caller applies the wait only if it is still current.
func (c *Engine) preparationRefreshCoalesces(ctx context.Context, owner, repo, base, baseSHA string, pr *gh.PullRequest) (preparationAttempt, bool) {
	snapshot, err := c.preparationStore().ownerSnapshot(preparationKey(owner, repo, base))
	front, prior, holds := snapshot.front(pr.GetNumber())
	if err != nil || !holds || front.Repair {
		return preparationAttempt{}, false
	}
	head := pr.GetHead().GetSHA()
	if prior.Head == "" || prior.Head == head || prior.Base == "" || prior.Base == baseSHA ||
		c.now().Sub(prior.At) >= preparationRefreshCoalesceMaxWait {
		return preparationAttempt{}, false
	}
	if !c.preparationCompleted(ctx, owner, repo, pr, prior) || !c.preparationRefreshCIInFlight(ctx, owner, repo, pr) ||
		c.preparationBaseDeltaOverlaps(ctx, owner, repo, prior.Base, baseSHA, pr) {
		return preparationAttempt{}, false
	}
	c.info("automerge base preparation refresh coalesced", "repo", owner+"/"+repo, "base", base, "pr", pr.GetNumber(), "head", head,
		"last_refresh_at", prior.At, "base_sha", baseSHA, "max_wait", preparationRefreshCoalesceMaxWait)
	return prior, true
}

// preparationRefreshCIInFlight reports whether required CI on pr's head is
// known to be still running or not yet reported. A red head, a green head
// and unreadable evidence all return false.
func (c *Engine) preparationRefreshCIInFlight(ctx context.Context, owner, repo string, pr *gh.PullRequest) bool {
	st, requirementsKnown, err := c.commitCIForPRSkipping(ctx, owner, repo, pr.GetBase().GetRef(), pr.GetHead().GetSHA(), pr.GetNumber(), time.Time{}, newExpectedCheckCache(), nil)
	if err != nil || !requirementsKnown || st.Green {
		return false
	}
	return stageengine.ClassifyCIReason(st.Reason) == stageengine.CIReasonPending ||
		cistatus.IsRequiredCheckMissing(st.Reason)
}

// preparationBaseDeltaOverlaps reports whether the base commits between
// fromBase and toBase touch any file pr changes, or whether that cannot be
// proven otherwise (API error, a compare that is not "ahead", an empty or
// possibly truncated file list, unreadable PR files). An overlap means the
// coalescing wait does not apply: the refresh must test the new combination.
func (c *Engine) preparationBaseDeltaOverlaps(ctx context.Context, owner, repo, fromBase, toBase string, pr *gh.PullRequest) bool {
	cmp, _, err := c.gh.Repositories.CompareCommits(hgithub.WithRESTCaller(ctx, "hive:base_preparation_coalesce"), owner, repo, fromBase, toBase, nil)
	if err != nil || cmp == nil || cmp.GetStatus() != "ahead" || len(cmp.Files) == 0 || len(cmp.Files) >= preparationCompareFilesCap {
		return true
	}
	ours, err := c.preparationFiles(ctx, owner, repo, pr)
	if err != nil {
		return true
	}
	for _, f := range cmp.Files {
		if f.GetFilename() == "" || slices.Contains(ours, f.GetFilename()) ||
			(f.GetPreviousFilename() != "" && slices.Contains(ours, f.GetPreviousFilename())) {
			return true
		}
	}
	return false
}

// preparationOwnerHoldsSuccessor returns a queued-behind reason when another
// PR owns preparation of this destination and is already green and reviewed
// on its completed bot refresh. A successor merging first would move the
// base under that owner and send it back for another refresh, CI run and
// review, which can keep the front behind indefinitely. The hold lasts at
// most preparationRefreshCoalesceMaxWait after the owner's refresh; a repair
// owner, an unrefreshed or invalid owner, missing readiness evidence or any
// failed read holds nothing.
func (c *Engine) preparationOwnerHoldsSuccessor(ctx context.Context, owner, repo, base string, number int) string {
	if !c.requireCurrentBaseFor(owner+"/"+repo) || c.gh == nil {
		return ""
	}
	snapshot, err := c.preparationStore().ownerSnapshot(preparationKey(owner, repo, base))
	if err != nil || snapshot.Owner.Number == 0 || snapshot.Owner.Number == number || snapshot.Owner.Repair {
		return ""
	}
	attempt := snapshot.Attempt
	if attempt.Head == "" || c.now().Sub(attempt.At) >= preparationRefreshCoalesceMaxWait {
		return ""
	}
	front, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation"), owner, repo, snapshot.Owner.Number)
	if err != nil || c.preparationInvalidPR(front, base, false) != "" || !c.preparationCompleted(ctx, owner, repo, front, attempt) {
		return ""
	}
	if c.mergeTrainFrontYieldWhy(ctx, owner, repo, base, front, snapshot.Owner, attempt, true, c.now()) != "" {
		// A front that can no longer use the slot (parked, pushed, red, out
		// of time) holds nobody: admission takes the slot from it.
		return ""
	}
	if ready, known := c.preparationReadiness(ctx, owner, repo, front, snapshot.Owner.Lane); !ready || !known {
		return ""
	}
	// Not every pull request is in the front's merge train. One that shares
	// no build-affecting file with it merges on its own evaluation: only the
	// train's own members keep their order behind the front. Each such merge
	// sends the front back for another refresh, so past
	// auto_merge.merge_train.front_max_passes in a row the front merges
	// first after all (hivecommons/hive#26258).
	// A merge that leaves the front as tested costs it nothing, so the limit
	// is not asked of it (hivecommons/hive#28277).
	limit := c.mergeTrainPolicyNow().FrontMaxPasses
	within, harmless := limit <= 0 || snapshot.Owner.Passed < limit, c.outsideMergeIsHarmless(owner, repo)
	if within || harmless {
		if successor, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation"), owner, repo, number); err == nil {
			if within && c.preparationUnrelated(ctx, owner, repo, successor, []preparationCandidate{snapshot.Owner}) {
				return ""
			}
			if harmless && c.preparationLeavesFrontAlone(ctx, owner, repo, number, successor.GetHead().GetSHA(), front) {
				return ""
			}
		}
	}
	reason := preparationQueued(snapshot.Owner.Number)
	c.info("automerge base preparation successor held", "repo", owner+"/"+repo, "base", base, "pr", number, "front", snapshot.Owner.Number,
		"front_head", front.GetHead().GetSHA(), "reason", reason, "max_wait", preparationRefreshCoalesceMaxWait)
	return reason
}

// preparationLeavesFrontAlone reports whether merging number at head keeps
// front's live head as tested. The caller asked outsideMergeIsHarmless.
func (c *Engine) preparationLeavesFrontAlone(ctx context.Context, owner, repo string, number int, head string, front *gh.PullRequest) bool {
	return !c.preparationDisturbs(ctx, owner, repo, preparationCandidate{Number: number, Head: head},
		[]preparationCandidate{{Number: front.GetNumber(), Head: front.GetHead().GetSHA()}})
}

func (c *Engine) forgetRejectedPreparationUpdate(owner, repo string, number int, head string) {
	// A synchronous refusal cannot have applied the write. Forget only our
	// reservation; the mutation journal still owns ambiguous reconciliation.
	pr, _, err := c.gh.PullRequests.Get(context.Background(), owner, repo, number)
	if err != nil {
		return
	}
	err = c.preparationStore().change(preparationKey(owner, repo, pr.GetBase().GetRef()), func(st *basePreparation) error {
		if st.Attempts[number].Head == head {
			delete(st.Attempts, number)
		}
		return nil
	})
	if err != nil {
		c.warn("automerge base preparation persistence failed", "repo", owner+"/"+repo, "pr", number, "error", err)
	}
}

func preparationKeepsOwner(reason string, err error) bool {
	if err != nil || reason == "" || strings.HasPrefix(reason, basePreparationPrefix) ||
		stageengine.ClassifyCIReason(reason) == stageengine.CIReasonPending ||
		reason == autoMergeReasonReviewGatePrefix+ReviewGateOutcomeAwaiting ||
		reason == autoMergeReasonReviewGatePrefix+ReviewGateOutcomeNoBundle ||
		reason == contributorLaneReasonNoVerdict || reason == contributorLaneReasonSoaking ||
		reason == "head-changed-since-eval" || reason == autoMergeReasonBehindBudgetExhausted ||
		// Both clear on their own (GitHub finishes computing mergeability; the
		// release finishes). The preparation window still bounds the slot.
		reason == prstage.StageReasonMergeableUnknown || reason == releaseInProgressStatusContext {
		return true
	}
	// Another lane declining authorship is not the owning lane withdrawing.
	return reason == "not-app-authored" || reason == trustedAuthorReasonAppAuthored || reason == trustedAuthorReasonLeftToContributor || reason == contributorLaneReasonAppAuthored || reason == trustedBotLaneSkipReason || reason == promotionLaneSkipReason
}

// preparationKeepsTicket reports whether a waiting pull request keeps its place
// in line when its own lane answered reason and its head did not change: it
// still waits for the slot, or it was read while GitHub had not worked out
// mergeability or while a release was being cut. Both clear on their own, as
// preparationKeepsOwner says for the slot's holder.
func preparationKeepsTicket(reason string) bool {
	return strings.HasPrefix(reason, basePreparationPrefix) ||
		reason == prstage.StageReasonMergeableUnknown || reason == releaseInProgressStatusContext
}

func (c *Engine) observeBasePreparation(lane, owner, repo string, pr *gh.PullRequest, reason string, merged bool, evalErr error) {
	if pr == nil || !c.requireCurrentBaseFor(owner+"/"+repo) {
		return
	}
	base := pr.GetBase().GetRef()
	if base == "" {
		return
	}
	key := preparationKey(owner, repo, base)
	snapshot, err := c.preparationStore().ownerSnapshot(key)
	if err != nil {
		c.warn("automerge base preparation persistence failed", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "error", err)
		return
	}
	keep := !merged && preparationKeepsOwner(reason, evalErr)
	if _, attempt, holds := snapshot.front(pr.GetNumber()); reason == basePreparationPrefix+"snapshot-changed" && holds && attempt.Head == "" {
		// A push won the race before we issued any refresh. Pending
		// work on that unreviewed head is not our preparation.
		keep = false
	}
	slot, slotAttempt, holds := snapshot.front(pr.GetNumber())
	owns := holds && slot.Lane == lane
	// A merge by a pull request that holds no slot moves the base under a
	// front whose refresh has landed: the front was passed.
	passes := merged && !holds && snapshot.Owner.Number != 0 && snapshot.Attempt.Head != ""
	changes := (owns && !keep) || passes
	for _, w := range snapshot.Waiters {
		if w.Lane == lane && w.Number == pr.GetNumber() {
			changes = changes || w.Head != pr.GetHead().GetSHA() ||
				(!(w.Yielded && keep && !merged) && !preparationKeepsTicket(reason))
		}
	}
	if !changes || c.gh == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), preparationObservationTimeout)
	defer cancel()
	current, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation_settlement"), owner, repo, pr.GetNumber())
	if err != nil || !preparationObservationIdentity(pr, current) {
		c.info("automerge base preparation observation skipped", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "reason", "unverified-current-identity", "error", err)
		return
	}
	if owns && !keep && !merged && slotAttempt.Head != "" &&
		slotAttempt.Head == current.GetHead().GetSHA() &&
		c.now().Sub(slotAttempt.At) < effects.DefaultUnresolvedTTL &&
		c.preparationInvalidPR(current, base, slot.Repair) == "" {
		// The accepted write has not become observable. An older evaluation
		// cannot release its exclusive slot while that mutation is unresolved.
		c.info("automerge base preparation observation skipped", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "reason", "refresh-mutation-unobserved")
		return
	}
	if passes && c.outsideMergeIsHarmless(owner, repo) {
		// A merge that leaves the front as tested did not pass it: the front
		// is not refreshed again for it.
		if front, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation_settlement"), owner, repo, snapshot.Owner.Number); err == nil &&
			c.preparationLeavesFrontAlone(ctx, owner, repo, pr.GetNumber(), pr.GetHead().GetSHA(), front) {
			passes = false
		}
	}
	yielded, tookOver, stillWaiting := false, 0, 0
	passedFront, passedCount := 0, 0
	if err := c.preparationStore().change(key, func(st *basePreparation) error {
		if passes && st.Owner == snapshot.Owner {
			// The front keeps its slot and its place; the time this merge
			// costs it does not count against its front-green window.
			st.Owner.Passed++
			st.Owner.PassedAt = c.now()
			passedFront, passedCount = st.Owner.Number, st.Owner.Passed
		}
		if held, _ := st.front(pr.GetNumber()); owns && (held != slot || st.Attempts[pr.GetNumber()] != slotAttempt) {
			return nil
		}
		matchesWaiter := func(w preparationCandidate) bool {
			return w.Lane == lane && w.Number == pr.GetNumber() && slices.Contains(snapshot.Waiters, w)
		}
		// Waiting is not preparation yet: a changed or now-pending waiting
		// head loses its admission ticket and must qualify again.
		for i := range st.Waiting {
			if matchesWaiter(st.Waiting[i]) && st.Waiting[i].Yielded && keep {
				st.Waiting[i].Head = pr.GetHead().GetSHA()
			}
		}
		st.Waiting = slices.DeleteFunc(st.Waiting, func(w preparationCandidate) bool {
			if !matchesWaiter(w) {
				return false
			}
			if w.Yielded && keep && !merged {
				return false
			}
			return w.Head != pr.GetHead().GetSHA() || !preparationKeepsTicket(reason)
		})
		if owns && !keep {
			if merged {
				reason = "merged"
				delete(st.Attempts, pr.GetNumber())
				delete(st.Yields, pr.GetNumber())
				delete(st.ReadySince, pr.GetNumber())
			} else {
				// Its own lane found it unable to use the slot: it rejoins
				// behind the other ready members while that is recent.
				c.preparationNoteYield(st, pr.GetNumber(), current.GetHead().GetSHA(), reason, c.now())
				yielded = true
			}
			st.releaseFront(pr.GetNumber())
			tookOver, stillWaiting = st.Owner.Number, len(st.Waiting)
			if merged {
				c.info("merge train front merged; refresh slot released", "repo", owner+"/"+repo, "base", base, "pr", pr.GetNumber(), "next_front", tookOver, "waiting", stillWaiting)
			}
		}
		return nil
	}); err != nil {
		c.warn("automerge base preparation persistence failed", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "error", err)
	}
	if passedFront != 0 {
		c.info("merge train front passed by a pull request outside its train", "repo", owner+"/"+repo, "base", base, "front", passedFront,
			"merged", pr.GetNumber(), "passes", passedCount, "front_max_passes", c.mergeTrainPolicyNow().FrontMaxPasses)
	}
	if yielded {
		c.info("merge train front yielded", "repo", owner+"/"+repo, "base", base, "pr", pr.GetNumber(), "head", current.GetHead().GetSHA(),
			"reason", nonEmpty(reason, "evaluation-error"), "took_over", tookOver, "waiting", stillWaiting)
	}
}

func (c *Engine) preparingBase(owner, repo, base string, number int) bool {
	if !c.requireCurrentBaseFor(owner + "/" + repo) {
		return false
	}
	preparing := false
	err := c.preparationStore().change(preparationKey(owner, repo, base), func(st *basePreparation) error {
		_, preparing = st.front(number)
		return nil
	})
	// A failed ownership read must not let a potentially preparing PR become
	// a misleading ready train member. The merge gate still fails closed.
	return preparing || err != nil
}
