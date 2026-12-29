package automerge

import (
	"context"
	"sync"
	"time"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// One lane at a time evaluates a pull request for a destination. The lanes
// run side by side over the same pull requests, so a lane often meets the
// guard another lane holds for the seconds one evaluation takes. It used to
// drop the pull request until its next pass (hivecommons/hive#28017). A pass
// now waits a short time for the guard, bounded for one pull request and for
// the pass, so a guard held for long costs a pass a fixed delay and no more.
//
// The wait comes before the admission reads. AcquireDestinationMerge itself
// still never waits, and only the destination's name is kept across the wait.
const (
	// laneGuardWaitDefault is the longest a pass waits for one pull request.
	laneGuardWaitDefault = 5 * time.Second
	// laneGuardPassWaitDefault is the longest one pass waits in all.
	laneGuardPassWaitDefault = 30 * time.Second
)

type laneGuardBudgetKey struct{}

// laneGuardBudget is the waiting time one lane pass has left.
type laneGuardBudget struct {
	mu   sync.Mutex
	left time.Duration
}

// take reserves at most limit of the time left.
func (b *laneGuardBudget) take(limit time.Duration) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	got := min(limit, b.left)
	b.left -= got
	return got
}

// giveBack returns the part of a reservation that was not waited.
func (b *laneGuardBudget) giveBack(unused time.Duration) {
	if unused <= 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left += unused
}

// withLaneGuardBudget lets the evaluations of one lane pass wait for a busy
// destination guard. A pass run inside another shares the outer budget.
func (c *Engine) withLaneGuardBudget(ctx context.Context) context.Context {
	if _, ok := ctx.Value(laneGuardBudgetKey{}).(*laneGuardBudget); ok {
		return ctx
	}
	total := c.laneGuardPassWait
	if total <= 0 {
		total = laneGuardPassWaitDefault
	}
	return context.WithValue(ctx, laneGuardBudgetKey{}, &laneGuardBudget{left: total})
}

// waitDestinationMergeForLane waits for a busy destination guard within the
// pass's budget. Outside a lane pass, or with the budget spent, it reports
// the guard busy at once.
func (c *Engine) waitDestinationMergeForLane(ctx context.Context, owner, repo, base string) (context.Context, func(), error) {
	budget, ok := ctx.Value(laneGuardBudgetKey{}).(*laneGuardBudget)
	if !ok {
		return ctx, nil, hgithub.ErrDestinationMergeBusy
	}
	limit, poll := c.laneGuardWait, c.preparationOwnerLeasePoll
	if limit <= 0 {
		limit = laneGuardWaitDefault
	}
	if poll <= 0 {
		poll = preparationOwnerLeasePollDefault
	}
	wait := budget.take(limit)
	if wait <= 0 {
		return ctx, nil, hgithub.ErrDestinationMergeBusy
	}
	started := time.Now()
	guarded, unlock, err := c.pollDestinationMerge(ctx, owner, repo, base, wait, poll)
	budget.giveBack(wait - time.Since(started))
	return guarded, unlock, err
}
