package automerge

// Pull requests left behind a front that is gone (hivecommons/hive#26371).
//
// "Queued for base refresh behind #N" is a stage record, written by the pull
// request's own lane when it asked for the refresh slot. Nothing rewrote it
// when #N merged: releasing the slot changes only the base's preparation
// state. The record was corrected by the next evaluation, and for the hive's
// own pull requests that did not come. Only the self-authored lane evaluates
// them, its full pass comes round every 20 to 35 minutes, and when another
// lane held the destination guard at that moment the pass answered
// `base-refresh:merge-guard`, which is no opinion, so the old record stood.
// Their tickets expired meanwhile, so no front's turn reached them either. On
// 2026-12-23 seven approved pull requests named a front that had merged two
// hours earlier.
//
// Two rules close that:
//
//   - A stage pass that has no opinion on such a pull request still corrects
//     the front it names (repointStrandedQueue).
//   - A full pass of the trusted-author or contributor lane evaluates up to
//     auto_merge.merge_train.requeue_turns_per_pass of them on their own lane
//     (addStrandedQueueTurns), and that evaluation waits for a busy guard
//     instead of losing its turn.

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const (
	basePreparationQueuedPrefix = basePreparationPrefix + "queued-behind#"
	// basePreparationFrontLeft is the reason of a pull request whose recorded
	// front merged, closed or gave its slot up while no other pull request
	// holds one: it waits for its next evaluation, not for a pull request.
	basePreparationFrontLeft = prstage.StageReasonBaseRefreshFrontLeft
)

// queuedBehindFront reads the front out of a queued-behind reason. ok is also
// true for a front-left reason, with front 0.
func queuedBehindFront(reason string) (front int, ok bool) {
	reason = strings.TrimSpace(reason)
	if reason == basePreparationFrontLeft {
		return 0, true
	}
	rest, ok := strings.CutPrefix(reason, basePreparationQueuedPrefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	return n, err == nil
}

// repointStrandedQueue corrects the stage record of a pull request this pass
// has no opinion on when the record names a front that holds no refresh slot
// any more. The stage does not move; only the reason does, to the front that
// holds the slot now or to basePreparationFrontLeft.
func (c *Engine) repointStrandedQueue(ctx context.Context, store *stagelabels.Store, key string, obs stageObservation) {
	if store == nil || obs.BaseRef == "" || !c.requireCurrentBaseFor(obs.Owner+"/"+obs.Repo) {
		return
	}
	rec, ok := store.Get(key)
	if !ok {
		return
	}
	front, ok := queuedBehindFront(rec.Reason)
	if !ok {
		return
	}
	prep := preparationKey(obs.Owner, obs.Repo, obs.BaseRef)
	snapshot, err := c.preparationStore().ownerSnapshot(prep)
	if err != nil {
		return
	}
	if holder := snapshot.Owner.Number; holder != 0 && holder != obs.Number && c.releaseGoneFront(ctx, obs.Owner, obs.Repo, obs.BaseRef, prep, holder) {
		if snapshot, err = c.preparationStore().ownerSnapshot(prep); err != nil {
			return
		}
	}
	if _, _, holds := snapshot.front(front); holds {
		return
	}
	want := basePreparationFrontLeft
	if _, _, holds := snapshot.front(obs.Number); holds {
		want = basePreparationReady
	} else if snapshot.Owner.Number != 0 {
		want = preparationQueued(snapshot.Owner.Number)
	}
	if want == rec.Reason {
		return
	}
	store.ObserveHead(key, obs.HeadSHA, rec.Stage, want)
	c.info("merge train: queued pull request pointed at the current front", "repo", obs.Display, "pr", obs.Number, "was_behind", front, "reason", want)
}

// releaseGoneFront gives up the slot of a front GitHub reports closed, merged
// or deleted. A front merged by something other than the hive's lanes (Tide,
// a person) is not in any lane's list any more, so no lane settles it. Asked
// at most once per base and preparationOwnerTurnMinInterval.
func (c *Engine) releaseGoneFront(ctx context.Context, owner, repo, base, prep string, front int) bool {
	if c.gh == nil || !c.preparationOwnerTurnMemo().claim(prep+"|front-open", c.now(), preparationOwnerTurnMinInterval) {
		return false
	}
	_, why, err := c.preparationFrontLive(ctx, owner, repo, base, preparationCandidate{Number: front}, true)
	if err != nil || (why != "closed" && why != "gone") {
		return false
	}
	released := false
	if err := c.preparationStore().change(prep, func(st *basePreparation) error {
		if _, holds := st.front(front); holds {
			st.releaseFront(front)
			delete(st.Attempts, front)
			delete(st.Yields, front)
			released = true
		}
		return nil
	}); err != nil {
		c.warn("automerge base preparation persistence failed", "repo", owner+"/"+repo, "pr", front, "error", err)
		return false
	}
	if released {
		c.info("merge train front is no longer open; refresh slot released", "repo", owner+"/"+repo, "base", base, "pr", front, "reason", why)
	}
	return released
}

// addStrandedQueueTurns adds to targets the hive's own pull requests whose
// recorded front is not open in prs or holds no slot, in train order
// (priority class, then the oldest), at most
// auto_merge.merge_train.requeue_turns_per_pass of them. prs is the
// repository's whole open list. Admission itself still orders the line.
func (c *Engine) addStrandedQueueTurns(targets SweepTargets, owner, repo string, prs []*gh.PullRequest) {
	if c.requeueTurnsPerPass == nil {
		return
	}
	limit, store := c.requeueTurnsPerPass(), c.stageStoreOrShared()
	if targets == nil || limit <= 0 || store == nil {
		return
	}
	open := make(map[int]bool, len(prs))
	for _, pr := range prs {
		open[pr.GetNumber()] = true
	}
	var stranded []*gh.PullRequest
	for _, pr := range prs {
		if pr == nil || pr.GetBase().GetRef() == "" {
			continue
		}
		if _, self := c.sweepLaneForAuthor(hgithub.SafeGetLogin(pr.GetUser())); !self {
			continue
		}
		rec, ok := store.Get(stageKey(owner, repo, pr.GetNumber()))
		if !ok {
			continue
		}
		front, ok := queuedBehindFront(rec.Reason)
		if !ok {
			// A pull request in no other's train waits for the slot itself:
			// it is stranded once nobody holds one.
			if rec.Reason != basePreparationSlotsInUse && rec.Reason != basePreparationGitHubCurrent {
				continue
			}
			snapshot, err := c.preparationStore().ownerSnapshot(preparationKey(owner, repo, pr.GetBase().GetRef()))
			if err != nil || snapshot.Owner.Number != 0 {
				continue
			}
		}
		if open[front] {
			snapshot, err := c.preparationStore().ownerSnapshot(preparationKey(owner, repo, pr.GetBase().GetRef()))
			if err != nil {
				continue
			}
			if _, _, holds := snapshot.front(front); holds {
				continue
			}
		}
		stranded = append(stranded, pr)
	}
	slices.SortStableFunc(stranded, func(a, b *gh.PullRequest) int {
		if pa, pb := c.mergeTrainPriorityClass(owner, repo, a), c.mergeTrainPriorityClass(owner, repo, b); pa != pb {
			return pa - pb
		}
		return a.GetNumber() - b.GetNumber()
	})
	for _, pr := range stranded {
		if limit == 0 {
			return
		}
		key := preparationKey(owner, repo, pr.GetBase().GetRef()) + "|stranded#" + strconv.Itoa(pr.GetNumber())
		if !c.preparationOwnerTurnMemo().claim(key, c.now(), preparationOwnerTurnMinInterval) {
			continue
		}
		targets.add(owner+"/"+repo, pr.GetNumber())
		limit--
	}
}

type guardWaitKey struct{}

// withGuardWait lets the evaluations of one turn wait for a busy destination
// guard, for one lease wait in all, so a turn is not lost to the guard and a
// long line of them cannot hold the calling lane's pass.
func (c *Engine) withGuardWait(ctx context.Context) context.Context {
	wait := c.preparationOwnerLeaseWait
	if wait <= 0 {
		wait = preparationOwnerLeaseWaitDefault
	}
	return context.WithValue(ctx, guardWaitKey{}, time.Now().Add(wait))
}

func guardWaitAllowed(ctx context.Context) bool {
	until, ok := ctx.Value(guardWaitKey{}).(time.Time)
	return ok && time.Now().Before(until)
}
