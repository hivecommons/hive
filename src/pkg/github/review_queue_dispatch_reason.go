package github

import (
	"fmt"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/review"
)

// reviewQueueDispatchReason fills PendingSince and RedispatchCount from the
// dispatch state and returns the reason line that explains an unreviewed PR's
// dispatch status: a review is in flight, it has been re-dispatched after
// expiring, or the retry budget is spent and the PR waits on a human. Empty
// when the swarm has nothing recorded for this head.
func reviewQueueDispatchReason(e *ReviewQueueEntry, pr PullRequest, full string, opts ReviewQueueOptions, now time.Time) string {
	if strings.TrimSpace(pr.HeadSHA) == "" {
		return ""
	}
	since := opts.Dispatch.PendingSince(full, pr.Number, pr.HeadSHA)
	count := opts.Dispatch.RedispatchCountFor(full, pr.Number, pr.HeadSHA)
	if since.IsZero() && full != pr.Repo {
		since = opts.Dispatch.PendingSince(pr.Repo, pr.Number, pr.HeadSHA)
		count = opts.Dispatch.RedispatchCountFor(pr.Repo, pr.Number, pr.HeadSHA)
	}
	e.PendingSince = since
	e.RedispatchCount = count
	e.PendingExpired = !since.IsZero() &&
		!opts.Dispatch.PendingLiveFor(full, pr.Number, pr.HeadSHA, opts.PendingTTL, now, opts.AgentBlocked) &&
		(full == pr.Repo || !opts.Dispatch.PendingLiveFor(pr.Repo, pr.Number, pr.HeadSHA, opts.PendingTTL, now, opts.AgentBlocked))
	var exhausted string
	for _, h := range opts.Dispatch.Human {
		if h.Number == pr.Number && review.SameHeadSHA(h.HeadSHA, pr.HeadSHA) &&
			(strings.EqualFold(strings.TrimSpace(h.Repo), full) || strings.EqualFold(strings.TrimSpace(h.Repo), pr.Repo)) &&
			strings.HasPrefix(h.Reason, review.HoldReasonDispatchExhausted) {
			exhausted = h.Reason
			break
		}
	}
	if exhausted != "" {
		return "review dispatch exhausted: " + strings.TrimPrefix(exhausted, review.HoldReasonDispatchExhausted+": ") + "; waiting on a human"
	}
	if e.PendingExpired {
		if e.RedispatchCount > 0 {
			return fmt.Sprintf("review dispatch pending entry expired; awaiting redispatch (re-dispatched %dx after expiry)", e.RedispatchCount)
		}
		return "review dispatch pending entry expired; awaiting redispatch"
	}
	wait, waiting := opts.Dispatch.WaitFor(full, pr.Number, pr.HeadSHA)
	if !waiting && full != pr.Repo {
		wait, waiting = opts.Dispatch.WaitFor(pr.Repo, pr.Number, pr.HeadSHA)
	}
	if since.IsZero() {
		if waiting {
			return reviewQueueWaitReason(wait, now)
		}
		return ""
	}
	reason := fmt.Sprintf("review dispatched %s ago, no verdict yet", reviewQueueDispatchAge(now.Sub(since)))
	if count > 0 {
		reason += fmt.Sprintf(" (re-dispatched %dx after expiry)", count)
	}
	if waiting {
		reason += "; " + reviewQueueWaitReason(wait, now)
	}
	return reason
}

// reviewQueueWaitReason explains a head the planner keeps passing over: the
// perspectives it still owes have had no reviewer for this many consecutive
// cycles (hivecommons/hive#15229). Past review.ReviewWaitStarvationCycles the
// planner walks the head ahead of the queue, and the line says so.
func reviewQueueWaitReason(w review.ReviewWaitRecord, now time.Time) string {
	cause := "every eligible reviewer busy"
	if w.Reason == review.ReviewWaitNoParallelSlot {
		cause = "max_parallel_reviews spent"
	}
	reason := fmt.Sprintf("review waiting for a free reviewer: %d consecutive cycle", w.Cycles)
	if w.Cycles != 1 {
		reason += "s"
	}
	if !w.FirstAt.IsZero() {
		reason += fmt.Sprintf(" over %s", reviewQueueDispatchAge(now.Sub(w.FirstAt)))
	}
	reason += " (" + cause + ")"
	if w.Cycles >= review.ReviewWaitStarvationCycles {
		reason += "; promoted ahead of the queue, takes the next free reviewer"
	}
	return reason
}

// reviewQueueDispatchAge renders a dispatch or snapshot age (how long a review
// has been in flight, how old a row's snapshot is): whole minutes under an
// hour, then reviewQueueAge's hours/days.
func reviewQueueDispatchAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return reviewQueueAge(int(d.Hours()))
}
