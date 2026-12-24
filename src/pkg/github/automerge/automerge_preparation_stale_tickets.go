package automerge

import (
	"context"
	"slices"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Tickets of pull requests that left the line without a lane saying so.
//
// A waiting ticket used to be removed in two places only: by the lane that
// wrote it, when that lane evaluated the pull request again
// (observeBasePreparation), and by the selection of a new front, which runs
// while the refresh slot is free and stops at the first usable member
// (admitBasePreparation). A pull request that Tide, a person or GitHub's own
// queue merged is in no lane's list any more, so its ticket stayed until a
// selection happened to walk over it: 12 of the 15 waiting tickets of one
// base were for pull requests merged up to four hours earlier. A front that
// had overstayed its window kept the slot the same way, until some pull
// request asked for it.
//
// Every full pass of the trusted-author and contributor lanes, which run
// whatever else is switched off, now settles the line against the open list
// it already read.

// preparationTicketExpired reports whether a waiting ticket has outlived the
// preparation window. A member whose refresh already ran (Yielded) does not
// expire: its place is what the refresh paid for.
func (c *Engine) preparationTicketExpired(ticket preparationCandidate, now time.Time) bool {
	return !ticket.Yielded && now.Sub(ticket.Since) >= c.preparationWindow()
}

// dropExpiredPreparationTickets removes the waiting tickets past the window. A
// pull request still in line gets a new one when its lane next asks, in the
// same place: the train order reads its class and opening time, not its
// ticket's age (preparationTicketLess).
func (c *Engine) dropExpiredPreparationTickets(st *basePreparation, now time.Time) {
	st.Waiting = slices.DeleteFunc(st.Waiting, func(w preparationCandidate) bool { return c.preparationTicketExpired(w, now) })
}

// settlePreparationTickets removes, for every base the listed pull requests
// target, the waiting tickets that expired or whose pull request GitHub
// reports closed, gone or retargeted, and takes the refresh slot from a front
// that can no longer use it while others wait. prs is the repository's whole
// open list. Only a ticket missing from it costs a read, once: the ticket goes
// with the answer. An unreadable pull request keeps its ticket.
func (c *Engine) settlePreparationTickets(ctx context.Context, owner, repo string, prs []*gh.PullRequest) {
	if c.gh == nil || !c.requireCurrentBaseFor(owner+"/"+repo) {
		return
	}
	open := map[string]map[int]bool{}
	for _, pr := range prs {
		base := pr.GetBase().GetRef()
		if base == "" {
			continue
		}
		if open[base] == nil {
			open[base] = map[int]bool{}
		}
		open[base][pr.GetNumber()] = true
	}
	for base, listed := range open {
		c.settleBasePreparationTickets(ctx, owner, repo, base, listed)
	}
}

func (c *Engine) settleBasePreparationTickets(ctx context.Context, owner, repo, base string, listed map[int]bool) {
	key := preparationKey(owner, repo, base)
	snapshot, err := c.preparationStore().ownerSnapshot(key)
	if err != nil || len(snapshot.Waiters) == 0 {
		return
	}
	now := c.now()
	gone := map[int]bool{} // closed, deleted or retargeted
	stale := false
	for _, w := range snapshot.Waiters {
		if listed[w.Number] {
			stale = stale || c.preparationTicketExpired(w, now)
			continue
		}
		_, why, err := c.preparationFrontLive(ctx, owner, repo, base, w, true)
		if err == nil && (why == "closed" || why == "gone" || why == "retargeted") {
			gone[w.Number] = true
		}
	}
	if !stale && len(gone) == 0 && snapshot.Owner.Number == 0 {
		return
	}
	var yields []mergeTrainFrontYielded
	dropped, tookOver, waiting := 0, 0, 0
	if err := c.preparationStore().change(key, func(st *basePreparation) error {
		before := len(st.Waiting)
		st.Waiting = slices.DeleteFunc(st.Waiting, func(w preparationCandidate) bool { return gone[w.Number] })
		// Counted before the expired ones go: their pull requests still wait.
		othersWait := len(st.Waiting) > 0
		for number := range gone {
			delete(st.Attempts, number)
			delete(st.Yields, number)
		}
		c.dropExpiredPreparationTickets(st, now)
		dropped = before - len(st.Waiting)
		if othersWait {
			// A front that cannot be read keeps the slot; the tickets
			// settled above are still saved.
			var err error
			if yields, err = c.preparationYieldFronts(ctx, owner, repo, base, st, now); err != nil {
				c.warn("merge train: could not read the front while settling the line", "repo", owner+"/"+repo, "base", base, "error", err)
			}
		}
		tookOver, waiting = st.Owner.Number, len(st.Waiting)
		return nil
	}); err != nil {
		c.warn("automerge base preparation persistence failed", "repo", owner+"/"+repo, "base", base, "error", err)
		return
	}
	c.reportMergeTrainFrontYields(owner, repo, base, yields, tookOver, waiting)
	if dropped > 0 {
		c.info("merge train tickets removed", "repo", owner+"/"+repo, "base", base, "removed", dropped, "no_longer_open", len(gone), "waiting", waiting)
	}
}
