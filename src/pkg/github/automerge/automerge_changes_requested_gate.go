package automerge

import (
	"context"
	"errors"

	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/reviewgate"
)

// changesRequestedRecorder is the transport hook that audits a gated
// attempt (hgithub.Client.RecordChangesRequestedGate), so the engine's
// refusals land on the same audit action as every other path's.
type changesRequestedRecorder interface {
	RecordChangesRequestedGate(repo string, number int, action, path string, d reviewgate.Decision, cause error)
}

// gateChangesRequested is the open change-request gate (hivecommons/hive#20067)
// on the engine's own merge and merge-queue calls: every sweep lane (trusted,
// queued / merge train, contributor, ACMM L6 auto-merge on green) merges
// through executeMergeEffect or enqueues through the native queue, and both
// ask this first. It reads the reviews at merge time, not from the sweep's
// earlier snapshot, so a change request posted while CI ran still stops the
// merge. A failed read refuses (fail closed); the next sweep retries.
func (c *Engine) gateChangesRequested(ctx context.Context, owner, repo string, number int, action string) error {
	if c == nil || c.gh == nil || number <= 0 {
		return nil
	}
	full := owner + "/" + repo
	blocks, err := changesRequestedCheck(hgithub.WithRESTCaller(ctx, "hive:automerge_changes_requested_gate"), c.gh, owner, repo, number)
	var d reviewgate.Decision
	if err == nil {
		d = reviewgate.Decide(full, number, blocks)
		if len(d.Blocks) == 0 {
			return nil
		}
	}
	if rec, ok := c.transport.(changesRequestedRecorder); ok {
		rec.RecordChangesRequestedGate(full, number, action, hgithub.PRAuditPathSweep, d, err)
	} else {
		c.warn("open change-request gate", "repo", full, "pr", number, "action", action,
			"reviewers", reviewgate.Reviewers(d.Blocks), "review_ids", reviewgate.ReviewIDs(d.Blocks), "overridden", d.Overridden, "error", err)
	}
	if err != nil {
		return &reviewgate.BlockedError{Repo: full, Number: number, Cause: err}
	}
	if d.Allowed() {
		return nil
	}
	return &reviewgate.BlockedError{Repo: full, Number: number, Blocks: d.Blocks}
}

// changesRequestedCheck reads the open change requests. It is a variable
// only so this package's older tests, whose GitHub fakes predate the gate,
// can run without serving the review listing; the gate's own tests restore
// reviewgate.CheckGitHub.
var changesRequestedCheck = reviewgate.CheckGitHub

// changesRequestedSkipReason maps a gate refusal onto the sweep's skip
// reason: an open change request is the human-changes-requested lane reason
// (the author acts next), a failed read is a read failure. ok is false for
// any other error.
func changesRequestedSkipReason(err error) (reason string, ok bool) {
	if !errors.Is(err, reviewgate.ErrChangesRequested) {
		return "", false
	}
	if errors.Is(err, reviewgate.ErrUnreadable) {
		return autoMergeReasonChangesRequestedUnreadable, true
	}
	return autoMergeReasonHumanChangesRequested, true
}

// changeRequestGateReason refines the merge gate's human-changes-requested
// refusal for head. The gate refuses on any open change request, but one on
// an older commit the author has pushed past waits on its reviewer, not on
// the author (hivecommons/hive#25579). Any other reason is returned
// unchanged. A failed review read reports the gate as unreadable rather
// than human-changes-requested: without the reviews the hive cannot tell
// whether the request is stale, so it must not read as the author's turn.
func (c *Engine) changeRequestGateReason(ctx context.Context, owner, repo string, number int, head, reason string) string {
	if reason != autoMergeReasonHumanChangesRequested {
		return reason
	}
	standing, err := c.hasOutstandingChangesRequested(ctx, owner, repo, number, head)
	if err != nil {
		return autoMergeReasonChangesRequestedUnreadable
	}
	if refined := standing.reason(reason); refined != "" {
		return refined
	}
	return reason
}

// mergeGateRefusalReason is mergeGateSkipReason for a merge or enqueue
// refused at head, with an open change request refined by
// changeRequestGateReason. Every lane that maps a merge-gate refusal onto
// its skip reason goes through here, so a request on an older commit the
// author has pushed past reads re-review-requested:<login> on every lane,
// not only the self-authored one (hivecommons/hive#25579): reported as
// human-changes-requested, the head sat at 070 and the rework lanes kept
// offering a head with nothing left to fix (hivecommons/hive#26470). ok is
// false for any error the merge gates did not raise.
func (c *Engine) mergeGateRefusalReason(ctx context.Context, owner, repo string, number int, head string, err error) (reason string, ok bool) {
	reason, ok = mergeGateSkipReason(err)
	if !ok {
		return "", false
	}
	return c.changeRequestGateReason(ctx, owner, repo, number, head, reason), true
}

// autoMergeReasonChangesRequestedUnreadable is the skip reason when the
// gate, or changeRequestGateReason's standing check after a gate refusal,
// could not read the PR's reviews.
const autoMergeReasonChangesRequestedUnreadable = "changes-requested-gate-unreadable"
