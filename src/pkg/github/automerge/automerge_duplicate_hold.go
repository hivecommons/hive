package automerge

import (
	"context"
	"slices"
	"strings"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// trackDuplicateHold keeps the one-PR-per-issue hold on obs's record across
// head changes and reports the PR it is held behind, 0 when it is not held
// (hivecommons/hive#29023). The lane records its duplicate-of reason only
// for a head at the merge gate, so every repair push used to drop the hold,
// send the PR back to a worker and return it to the same hold. want is the
// stage this pass gave the PR.
func (c *Engine) trackDuplicateHold(ctx context.Context, store *stagelabels.Store, key string, obs prstage.Observation, want stagelabels.Stage) int {
	rec, ok := store.Get(key)
	if !ok {
		return 0
	}
	hold := rec.DuplicateHold
	train, isTrain := prstage.ParseMergeTrain(obs.Reason)
	laneNames := isTrain && train.State == prstage.MergeTrainStateDuplicateOf
	named := stagelabels.DuplicateHold{}
	switch {
	case laneNames:
		named = stagelabels.DuplicateHold{Winner: train.Front, Issue: train.Position}
	case isTrain && train.State != prstage.MergeTrainStateClaimConflict:
		// The queue gave this PR a seat, so it is no longer the loser.
		if hold.Winner > 0 {
			store.SetDuplicateHold(key, stagelabels.DuplicateHold{})
		}
		return 0
	case want == stagelabels.ReturnedToContributor || want == stagelabels.NeedsAuthor:
		// The duplicate-fix sweep's notice settles a pair before the lane's
		// reason catches up (hivecommons/hive#26367).
		if w := c.duplicateFixSupersededOnHead(ctx, obs); w > 0 && w != hold.Winner {
			named.Winner = w
		}
	}
	fresh := named.Winner > 0 && named.Winner != obs.Number
	if fresh {
		hold = named
	}
	if hold.Winner <= 0 {
		return 0
	}
	if !c.duplicateHoldStands(ctx, obs, hold) || (!laneNames && c.duplicateHoldOverruled(ctx, obs, hold)) {
		c.info("stage labels: duplicate hold lifted", "repo", obs.Display, "pr", obs.Number, "winner", hold.Winner, "issue", hold.Issue)
		store.SetDuplicateHold(key, stagelabels.DuplicateHold{})
		return 0
	}
	if fresh {
		store.SetDuplicateHold(key, hold)
		// The queue may swap the pair; two PRs must never wait on each other.
		winnerKey := stagelabels.Key(obs.Display, hold.Winner)
		if other, ok := store.Get(winnerKey); ok && other.DuplicateHold.Winner == obs.Number {
			store.SetDuplicateHold(winnerKey, stagelabels.DuplicateHold{})
		}
	}
	return hold.Winner
}

// duplicateHoldStands reports whether hold still binds: the winner is open,
// or it merged and closed the issue and this PR still claims it, which
// leaves the PR to the supersession sweep to settle rather than to a worker.
// A winner closed unmerged, or a merge that left the issue open, puts the PR
// back on its normal path. A hold that named no issue — one the sweep's
// notice sourced, which carries the winner alone — also stands past the
// winner's merge, because there is no issue read to lift it and the
// supersession sweep settles the PR (a registered relay's held duplicate is
// closed under the usual guards when
// supersession_sweep.close_held_duplicate_prs is set,
// hivecommons/hive#29023). A read that fails keeps the hold.
func (c *Engine) duplicateHoldStands(ctx context.Context, obs prstage.Observation, hold stagelabels.DuplicateHold) bool {
	if c.gh == nil {
		return true
	}
	ctx = hgithub.WithRESTCaller(ctx, "hive:automerge_duplicate_hold")
	winner, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, hold.Winner)
	if err != nil {
		c.debug("duplicate hold: could not read the winner; the hold stands", "repo", obs.Display, "pr", obs.Number, "winner", hold.Winner, "error", err)
		return true
	}
	if strings.EqualFold(winner.GetState(), "open") {
		return true
	}
	if !winner.GetMerged() {
		return false
	}
	if hold.Issue <= 0 {
		return true
	}
	issue, _, err := c.gh.Issues.Get(ctx, obs.Owner, obs.Repo, hold.Issue)
	if err != nil {
		return true
	}
	if !strings.EqualFold(issue.GetState(), "closed") {
		return false
	}
	pr, _, err := c.gh.PullRequests.Get(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		return true
	}
	return slices.Contains(mergeTrainClosedIssues(pr, obs.Display), hold.Issue)
}

// duplicateFixOverruledTransport is the optional transport hook that reads
// whether a duplicate-fix settlement ended because the PR was kept open
// (hgithub.Client.DuplicateFixOverruledKeeper).
type duplicateFixOverruledTransport interface {
	DuplicateFixOverruledKeeper(ctx context.Context, owner, repo string, number int) (keeper int, err error)
}

// duplicateHoldOverruled reports whether the sweep notice that made
// hold.Winner the keeper no longer binds, because the PR was reopened or
// labelled to stay open after it. The remembered settlement goes with it, so
// the same head is not held again. A read that fails keeps the hold.
func (c *Engine) duplicateHoldOverruled(ctx context.Context, obs prstage.Observation, hold stagelabels.DuplicateHold) bool {
	hook, ok := c.transport.(duplicateFixOverruledTransport)
	if !ok {
		return false
	}
	keeper, err := hook.DuplicateFixOverruledKeeper(ctx, obs.Owner, obs.Repo, obs.Number)
	if err != nil {
		c.debug("duplicate hold: could not read whether the PR was kept open; the hold stands", "repo", obs.Display, "pr", obs.Number, "winner", hold.Winner, "error", err)
		return false
	}
	if keeper <= 0 || keeper != hold.Winner {
		return false
	}
	c.duplicateFixCheckedMu.Lock()
	delete(c.duplicateFixChecked, stageKey(obs.Owner, obs.Repo, obs.Number))
	c.duplicateFixCheckedMu.Unlock()
	return true
}
