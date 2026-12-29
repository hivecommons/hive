package automerge

import (
	"context"
	"errors"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// A destination has one preparation owner at a time, and every other PR that
// needs a base refresh queues behind it. An App-authored owner used to be
// evaluated only by the self-authored lane's own full pass. On a busy hive
// that pass comes round far less often than the trusted-author and
// contributor lanes do (25 to 35 minutes against 4 to 8 on the hive that
// reported hivecommons/hive#26044), and less often than the 30 minutes a green, reviewed
// owner holds its successors for. The owner then sat ready while nothing
// looked at it, the hold lapsed, a successor merged, and the owner was behind
// again. The two functions below give the owner its turn at the cadence of
// the lanes that wait on it, and stop that turn being lost to a guard another
// lane holds for a moment.
const (
	// preparationOwnerTurnMinInterval is the least time between two turns the
	// trusted-author and contributor lanes give the same self-authored
	// preparation owner. Both lanes run in two loops, so without it one owner
	// would be evaluated several times a minute.
	preparationOwnerTurnMinInterval = 2 * time.Minute
	// preparationOwnerLeaseWaitDefault is how long a preparation owner waits
	// for a destination guard another evaluation holds before it gives up its
	// turn. A lane holds the guard for one PR's evaluation, which is seconds.
	preparationOwnerLeaseWaitDefault = 20 * time.Second
	// preparationOwnerLeasePollDefault is how often the waiting owner retries
	// the guard.
	preparationOwnerLeasePollDefault = 250 * time.Millisecond
)

// preparationOwnerTurns remembers when each preparation owner was last given
// a turn by a lane other than its own. It is process-wide because the
// governor builds a new Engine for every sweep.
type preparationOwnerTurns struct {
	mu   sync.Mutex
	last map[string]time.Time
}

var sharedPreparationOwnerTurns = &preparationOwnerTurns{}

// claim reports whether the owner under key is due a turn at now, and records
// the turn when it is.
func (t *preparationOwnerTurns) claim(key string, now time.Time, minInterval time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if last, ok := t.last[key]; ok && now.Sub(last) < minInterval {
		return false
	}
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	// One entry per destination: a new owner replaces the last one's entry.
	t.last[key] = now
	return true
}

func (c *Engine) preparationOwnerTurnMemo() *preparationOwnerTurns {
	if c.preparationOwnerTurns != nil {
		return c.preparationOwnerTurns
	}
	return sharedPreparationOwnerTurns
}

// preparationOwnerTurnTargets names the self-authored preparation owners of
// the destinations the listed PRs target that are due a turn. An unreadable
// store, a destination with no owner and an owner another lane evaluates
// itself name nothing.
func (c *Engine) preparationOwnerTurnTargets(owner, repo string, prs []*gh.PullRequest) SweepTargets {
	if !c.requireCurrentBaseFor(owner + "/" + repo) {
		return nil
	}
	targets := SweepTargets{}
	seen := map[string]bool{}
	for _, pr := range prs {
		base := pr.GetBase().GetRef()
		if base == "" || seen[base] {
			continue
		}
		seen[base] = true
		key := preparationKey(owner, repo, base)
		snapshot, err := c.preparationStore().ownerSnapshot(key)
		if err != nil || snapshot.Owner.Number == 0 || snapshot.Owner.Lane != stageLaneSelf {
			continue
		}
		if !c.preparationOwnerTurnMemo().claim(key, c.now(), preparationOwnerTurnMinInterval) {
			continue
		}
		targets.add(owner+"/"+repo, snapshot.Owner.Number)
	}
	return targets
}

// givePreparationOwnersTheirTurn runs the self-authored lane on the
// App-authored preparation owners of owner/repo's destinations, from the
// trusted-author or contributor lane's pass over that repo. The owner goes
// through every gate of its own lane; this changes only when it is looked at.
// Its merges count against the calling lane's budget and reach its audit
// hook. Nothing runs when the self-authored lane is off for this hive, the
// budget is spent, or no such owner is due a turn.
func (c *Engine) givePreparationOwnersTheirTurn(ctx context.Context, lane string, opts AutoMergeSweepOptions, result *AutoMergeSweepResult, maxMerges int, owner, repo string, prs []*gh.PullRequest) {
	if !opts.SelfAuthoredLaneActive || result == nil {
		return
	}
	remaining := maxMerges - len(result.Merged)
	if remaining <= 0 {
		return
	}
	targets := c.preparationOwnerTurnTargets(owner, repo, prs)
	if opts.Targets == nil {
		// prs is the whole open list only on a full pass.
		c.addStrandedQueueTurns(targets, owner, repo, prs)
	}
	if len(targets) == 0 {
		return
	}
	ctx = c.withGuardWait(ctx)
	c.info("automerge base preparation owner given its turn", "repo", owner+"/"+repo, "prs", targets.Numbers(owner+"/"+repo), "from_lane", lane)
	turn, err := c.SweepSelfAuthoredAutoMerges(ctx, AutoMergeSweepOptions{MaxMerges: remaining, Audit: opts.Audit, Targets: targets})
	if err != nil {
		c.warn("automerge base preparation owner turn failed", "repo", owner+"/"+repo, "from_lane", lane, "error", err)
	}
	if turn != nil {
		result.Merged = append(result.Merged, turn.Merged...)
	}
}

// ownsBasePreparation reports whether number is the recorded preparation
// owner of owner/repo's base. It only reads the store.
func (c *Engine) ownsBasePreparation(owner, repo, base string, number int) bool {
	if number <= 0 || !c.requireCurrentBaseFor(owner+"/"+repo) {
		return false
	}
	snapshot, err := c.preparationStore().ownerSnapshot(preparationKey(owner, repo, base))
	if err != nil {
		return false
	}
	_, _, holds := snapshot.front(number)
	return holds
}

// waitDestinationMergeForOwner retries a busy destination guard for a
// preparation owner until it is free, the wait is over or ctx ends. Nothing
// read about the PR is kept across the wait: the caller reads it again under
// the guard. When the wait ends with the guard still busy the lost turn is
// logged at INFO every time, because the caller's own skip line is logged
// once per PR and then drops to DEBUG.
func (c *Engine) waitDestinationMergeForOwner(ctx context.Context, owner, repo, base string, number int) (context.Context, func(), error) {
	wait, poll := c.preparationOwnerLeaseWait, c.preparationOwnerLeasePoll
	if wait <= 0 {
		wait = preparationOwnerLeaseWaitDefault
	}
	if poll <= 0 {
		poll = preparationOwnerLeasePollDefault
	}
	guarded, unlock, err := c.pollDestinationMerge(ctx, owner, repo, base, wait, poll)
	if errors.Is(err, hgithub.ErrDestinationMergeBusy) {
		c.info("automerge base preparation owner lost its turn to the destination guard", "repo", owner+"/"+repo, "base", base, "pr", number, "waited", wait)
	}
	return guarded, unlock, err
}

// pollDestinationMerge retries a busy destination guard every poll until it
// is free, wait is over (ErrDestinationMergeBusy) or ctx ends.
func (c *Engine) pollDestinationMerge(ctx context.Context, owner, repo, base string, wait, poll time.Duration) (context.Context, func(), error) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	retry := time.NewTicker(poll)
	defer retry.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx, nil, ctx.Err()
		case <-deadline.C:
			return ctx, nil, hgithub.ErrDestinationMergeBusy
		case <-retry.C:
			guarded, unlock, err := hgithub.AcquireDestinationMerge(ctx, destinationDirectory(c), owner+"/"+repo, base)
			if !errors.Is(err, hgithub.ErrDestinationMergeBusy) {
				return guarded, unlock, err
			}
		}
	}
}
