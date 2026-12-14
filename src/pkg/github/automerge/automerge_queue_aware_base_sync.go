package automerge

import (
	"context"

	hgithub "github.com/hivecommons/hive/pkg/github"
)

// Queue-aware base sync for the engine's own update-branch writers
// (hivecommons/hive#22646): the base preparation front, the trusted and
// contributor lanes, and the merge train's sibling refresh. On a queue-gated
// base the merge queue re-tests the merged result on the current base, so an
// update-branch there only pushes a new head and restarts the PR's CI.
// Like the push relay's guard (#22648), the writers consult the verdict only
// in enforce mode, the only mode that refuses a base sync; shadow keeps
// today's writes and the would-skip logging stays with the relay consult and
// QueueAwareBaseSyncStats.
//
// queueAwareBaseSyncTransport is the optional Transport extension that
// carries the verdict; the *github.Client implements it.
type queueAwareBaseSyncTransport interface {
	QueueAwareBaseSyncEnforced() bool
	ShouldSkipBaseSync(ctx context.Context, pr hgithub.BaseSyncCandidate) hgithub.BaseSyncDecision
}

// skipBaseSyncForPR reports the queue-aware verdict for one live PR the
// engine is about to update-branch. A transport without the hook (or a
// verdict that does not skip) keeps today's behaviour.
func (c *Engine) skipBaseSyncForPR(ctx context.Context, owner, repo string, number int, base, mergeState string) (hgithub.BaseSyncDecision, bool) {
	if c == nil || c.transport == nil {
		return hgithub.BaseSyncDecision{}, false
	}
	ts, ok := c.transport.(queueAwareBaseSyncTransport)
	if !ok || !ts.QueueAwareBaseSyncEnforced() {
		return hgithub.BaseSyncDecision{}, false
	}
	d := ts.ShouldSkipBaseSync(ctx, hgithub.BaseSyncCandidate{
		Repo: owner + "/" + repo, Base: base, Number: number, MergeState: mergeState,
	})
	return d, d.Skip
}
