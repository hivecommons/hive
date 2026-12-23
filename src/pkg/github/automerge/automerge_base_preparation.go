package automerge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// preparationFrontGreenWithin is the bound on a train front that is not
// green on its current head (auto_merge.merge_train.front_green_within,
// hivecommons/hive#26258 rule 2): past it the front yields to the next ready
// member, keeps its place in the order and returns when ready.
func (c *Engine) preparationFrontGreenWithin() time.Duration {
	if d := c.mergeTrainPolicyNow().FrontGreenWithin; d > 0 {
		return d
	}
	return DefaultMergeTrainPolicy.FrontGreenWithin
}

// preparationOwnerFrontYield is the front-of-queue check for the incumbent
// owner (hivecommons/hive#26258 rule 2): the terminal gates
// preparationInvalidPR already name, plus two yields — the front yields at
// once when its head changed to one the hive's recorded refresh does not
// explain, and when it is not green on its current head within the
// front-green window. The window is measured per head: a refresh of ours
// that lands moves the tracked head and restarts it. ticket is the owner's
// updated record; on a yield it carries the live head, so the member
// re-queues on the head it owes CI for. why is "" while the owner holds.
// Work in flight is never yanked (rule 4): a refresh the hive claimed and
// landed explains its own head movement, and a repair owner's head moves
// with its fixer.
func (c *Engine) preparationOwnerFrontYield(ctx context.Context, owner, repo, base string, cand preparationCandidate, attempt preparationAttempt, now time.Time) (ticket preparationCandidate, why string, err error) {
	ticket = cand
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation"), owner, repo, cand.Number)
	if isGitHubStatus(err, http.StatusNotFound) {
		return ticket, "gone", nil
	}
	if err != nil {
		return ticket, "", err
	}
	relaxConflict := cand.Repair && now.Sub(cand.Since) < effects.DefaultUnresolvedTTL
	if why := c.preparationInvalidPR(pr, base, relaxConflict); why != "" {
		return ticket, why, nil
	}
	live := pr.GetHead().GetSHA()
	if live != "" && live != cand.Head {
		// The hive's own refresh explains a moved head: one claimed from
		// the tracked head within the mutation-reconciliation TTL whose
		// landed result GitHub reports ahead of both the claimed head and
		// the base it was claimed against (preparationCompleted). Anything
		// else — an author's push — is a head the tested evidence does not
		// cover.
		// A legacy attempt (no authoritative base recorded) cannot be
		// verified either way, so its head movement is never read as an
		// author's push: the front holds, as it did before the yield.
		claimed := attempt.Head == cand.Head && now.Sub(attempt.At) < effects.DefaultUnresolvedTTL &&
			(!attempt.AuthoritativeBase || (attempt.Base != "" && c.preparationCompleted(ctx, owner, repo, pr, attempt)))
		if !claimed && !cand.Repair {
			// A head the hive did not put there: the front yields at once
			// and returns when ready on the new head. It keeps its place
			// and blocks nobody.
			ticket.Head = live
			return ticket, "head-changed", nil
		}
		// Our own refresh (or the fixer's repair) moved the head: the
		// front-green window restarts for the new head.
		ticket.Head = live
		ticket.HeadSince = now
	}
	headSince := ticket.HeadSince
	if headSince.IsZero() {
		headSince = ticket.Since
	}
	if !headSince.IsZero() && now.Sub(headSince) >= c.preparationFrontGreenWithin() {
		return ticket, "front-not-green-within", nil
	}
	if now.Sub(ticket.Since) >= c.preparationWindow() {
		return ticket, "preparation-expired", nil
	}
	return ticket, "", nil
}

// preparationInvalid checks live terminal gates without requiring green CI or
// a new verdict: those are expected to become pending after our refresh.
func (c *Engine) preparationInvalid(ctx context.Context, owner, repo, base string, number int, expectedHead string, repair bool) (string, error) {
	pr, _, err := c.gh.PullRequests.Get(hgithub.WithRESTCaller(ctx, "hive:base_preparation"), owner, repo, number)
	if isGitHubStatus(err, http.StatusNotFound) {
		return "gone", nil
	}
	if err != nil {
		return "", err
	}
	if why := c.preparationInvalidPR(pr, base, repair); why != "" {
		return why, nil
	}
	if expectedHead != "" && pr.GetHead().GetSHA() != expectedHead {
		return "head-changed-before-preparation", nil
	}
	return "", nil
}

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
	return fmt.Sprintf("%squeued-behind#%d", basePreparationPrefix, front)
}

// admitBasePreparation is called only after admission gates, not after the
// current-base gate: a green/reviewed behind head can therefore enter. The
// durable owner is not a ready merge-train seat.
func (c *Engine) admitBasePreparation(ctx context.Context, owner, repo, base string, number int, head, lane string, repair bool) (string, error) {
	reason := ""
	yieldedOwner := preparationCandidate{}
	now := c.now()
	key := preparationKey(owner, repo, base)
	err := c.preparationStore().change(key, func(st *basePreparation) error {
		if st.Owner.Number != 0 {
			ticket, why, err := c.preparationOwnerFrontYield(ctx, owner, repo, base, st.Owner, st.Attempts[st.Owner.Number], now)
			if err != nil {
				return err
			}
			if why == "" {
				st.Owner = ticket
			} else if why == "head-changed" || why == "front-not-green-within" {
				c.info("automerge base preparation front yielded", "repo", owner+"/"+repo, "base", base, "pr", st.Owner.Number, "reason", why)
				st.Owner = preparationCandidate{}
				// The yielding member keeps its place in the order and
				// returns when ready (hivecommons/hive#26258 rule 2); while
				// it is not ready it blocks nobody.
				returned := ticket
				returned.NotReady = true
				returned.HeadSince = time.Time{}
				st.Waiting = append([]preparationCandidate{returned}, st.Waiting...)
			} else {
				c.info("automerge base preparation released", "repo", owner+"/"+repo, "base", base, "pr", st.Owner.Number, "reason", why)
				st.Owner = preparationCandidate{}
			}
		}
		if st.Owner.Number == number {
			return nil // sticky through expected pending checks and review
		}
		i := slices.IndexFunc(st.Waiting, func(w preparationCandidate) bool { return w.Number == number })
		if i < 0 {
			st.Waiting = append(st.Waiting, preparationCandidate{Number: number, Head: head, Lane: lane, Repair: repair, Since: now})
		} else {
			st.Waiting[i].Head = head
		}
		candidate, _, err := c.gh.PullRequests.Get(ctx, owner, repo, number)
		if err != nil {
			return err
		}
		if candidate.GetHead().GetSHA() != head || c.preparationInvalidPR(candidate, base, repair) != "" {
			reason = basePreparationPrefix + "snapshot-changed"
			return nil
		}
		if i >= 0 {
			// The member's lane re-admitted it ready on this exact head: it
			// returns to the queue as a selectable candidate again.
			st.Waiting[i].NotReady = false
		}
		var yielded preparationCandidate
		if st.Owner.Number != 0 {
			front, _, err := c.gh.PullRequests.Get(ctx, owner, repo, st.Owner.Number)
			if err != nil {
				return err
			}
			if st.Owner.Repair || repair || !c.preparationCompleted(ctx, owner, repo, front, st.Attempts[st.Owner.Number]) ||
				!c.preparationMayPass(ctx, owner, repo, base, candidate, front, lane, st.Owner.Lane) {
				reason = preparationQueued(st.Owner.Number)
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
				if next.NotReady {
					// Rule 1 (hivecommons/hive#26258): a member that is not
					// ready blocks nobody. It keeps its ticket and its place
					// and returns when its lane re-admits it ready.
					index++
					continue
				}
				why, err := c.preparationInvalid(ctx, owner, repo, base, next.Number, next.Head, next.Repair)
				if err != nil {
					return err
				}
				if why == "head-changed-before-preparation" && next.Yielded {
					reason = preparationQueued(next.Number)
					break
				}
				if why != "" || (!next.Yielded && now.Sub(next.Since) >= c.preparationWindow()) {
					st.Waiting = slices.Delete(st.Waiting, index, index+1)
					continue
				}
				if next.Number != number {
					if passed >= preparationMaxPredecessors {
						reason = preparationQueued(next.Number)
						break
					}
					front, _, err := c.gh.PullRequests.Get(ctx, owner, repo, next.Number)
					if err != nil {
						return err
					}
					if !repair && !next.Repair && c.preparationMayPass(ctx, owner, repo, base, candidate, front, lane, next.Lane) {
						passed++
						index++
						continue
					}
					reason = preparationQueued(next.Number)
					break
				}
				st.Waiting = slices.Delete(st.Waiting, index, index+1)
				next.Since = now
				next.HeadSince = now
				next.Lane = lane
				next.Repair = repair
				next.NotReady = false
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
				reason = preparationQueued(st.Owner.Number)
			}
			front := st.Owner.Number
			if front == 0 && len(st.Waiting) > 0 {
				front = st.Waiting[0].Number
			}
			c.info("automerge base preparation waiting", "repo", owner+"/"+repo, "base", base, "pr", number, "front", front, "reason", reason)
		}
		return nil
	})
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
		if st.Owner.Number != number {
			wait = preparationQueued(st.Owner.Number)
			return nil
		}
		if why := c.preparationInvalidPR(pr, base, st.Owner.Repair); why != "" {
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
	if err != nil || snapshot.Owner.Number == 0 || snapshot.Owner.Number != pr.GetNumber() || snapshot.Owner.Repair {
		return preparationAttempt{}, false
	}
	prior := snapshot.Attempt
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
	if ready, known := c.preparationReadiness(ctx, owner, repo, front, snapshot.Owner.Lane); !ready || !known {
		return ""
	}
	reason := preparationQueued(snapshot.Owner.Number)
	c.info("automerge base preparation successor held", "repo", owner+"/"+repo, "base", base, "pr", number, "front", snapshot.Owner.Number,
		"front_head", front.GetHead().GetSHA(), "reason", reason, "max_wait", preparationRefreshCoalesceMaxWait)
	return reason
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
	return reason == "not-app-authored" || reason == trustedAuthorReasonAppAuthored || reason == contributorLaneReasonAppAuthored || reason == trustedBotLaneSkipReason || reason == promotionLaneSkipReason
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
	if reason == basePreparationPrefix+"snapshot-changed" && snapshot.Owner.Number == pr.GetNumber() && snapshot.Attempt.Head == "" {
		// A push won the race before we issued any refresh. Pending
		// work on that unreviewed head is not our preparation.
		keep = false
	}
	owns := snapshot.Owner.Lane == lane && snapshot.Owner.Number == pr.GetNumber()
	changes := owns && !keep
	for _, w := range snapshot.Waiters {
		if w.Lane == lane && w.Number == pr.GetNumber() {
			changes = changes || w.Head != pr.GetHead().GetSHA() ||
				(!(w.Yielded && keep && !merged) && !strings.HasPrefix(reason, basePreparationPrefix))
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
	if owns && !keep && !merged && snapshot.Attempt.Head != "" &&
		snapshot.Attempt.Head == current.GetHead().GetSHA() &&
		c.now().Sub(snapshot.Attempt.At) < effects.DefaultUnresolvedTTL &&
		c.preparationInvalidPR(current, base, snapshot.Owner.Repair) == "" {
		// The accepted write has not become observable. An older evaluation
		// cannot release its exclusive slot while that mutation is unresolved.
		c.info("automerge base preparation observation skipped", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "reason", "refresh-mutation-unobserved")
		return
	}
	if err := c.preparationStore().change(key, func(st *basePreparation) error {
		if owns && (st.Owner != snapshot.Owner || st.Attempts[pr.GetNumber()] != snapshot.Attempt) {
			return nil
		}
		matchesWaiter := func(w preparationCandidate) bool {
			return w.Lane == lane && w.Number == pr.GetNumber() && slices.Contains(snapshot.Waiters, w)
		}
		// Waiting is not preparation yet: a changed or now-pending waiting
		// head loses its admission ticket and must qualify again. A member
		// that yielded the front (completed: Yielded; not ready: NotReady,
		// hivecommons/hive#26258 rule 2) keeps its ticket and its place
		// through pending CI/review observations.
		for i := range st.Waiting {
			if matchesWaiter(st.Waiting[i]) && (st.Waiting[i].Yielded || st.Waiting[i].NotReady) && keep {
				st.Waiting[i].Head = pr.GetHead().GetSHA()
			}
		}
		st.Waiting = slices.DeleteFunc(st.Waiting, func(w preparationCandidate) bool {
			if !matchesWaiter(w) {
				return false
			}
			if (w.Yielded || w.NotReady) && keep && !merged {
				return false
			}
			return w.Head != pr.GetHead().GetSHA() || !strings.HasPrefix(reason, basePreparationPrefix)
		})
		if owns && !keep && st.Owner.Lane == lane && st.Owner.Number == pr.GetNumber() {
			if merged {
				reason = "merged"
				delete(st.Attempts, pr.GetNumber())
			}
			c.info("automerge base preparation released", "repo", owner+"/"+repo, "base", base, "pr", pr.GetNumber(), "reason", reason)
			st.Owner = preparationCandidate{}
		}
		return nil
	}); err != nil {
		c.warn("automerge base preparation persistence failed", "repo", owner+"/"+repo, "pr", pr.GetNumber(), "error", err)
	}
}

func (c *Engine) preparingBase(owner, repo, base string, number int) bool {
	if !c.requireCurrentBaseFor(owner + "/" + repo) {
		return false
	}
	preparing := false
	err := c.preparationStore().change(preparationKey(owner, repo, base), func(st *basePreparation) error {
		preparing = st.Owner.Number == number
		return nil
	})
	// A failed ownership read must not let a potentially preparing PR become
	// a misleading ready train member. The merge gate still fails closed.
	return preparing || err != nil
}
