package github

import (
	"strings"

	"github.com/hivecommons/hive/pkg/review"
)

// ReviewVerdictHook is told that the relay recorded at least one verdict
// bound to a review dispatch for PR number in repo. The head that wrote it
// is free again, and the PR may now be ready for its next head or its
// decision kick, so the hive uses it to wake the governor loop rather than
// leave the reviewers idle until the next eval cycle
// (hivecommons/hive#14705).
type ReviewVerdictHook func(repo string, number int)

// SetReviewVerdictHook installs (or with nil, removes) the verdict hook.
// Safe to call before or after the watchers start.
func (c *Client) SetReviewVerdictHook(fn ReviewVerdictHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.reviewVerdictHook.Store(nil)
		return
	}
	c.reviewVerdictHook.Store(&fn)
}

// notifyReviewVerdict reports a recorded dispatched verdict to the installed
// hook, if any.
func (c *Client) notifyReviewVerdict(repo string, number int) {
	if c == nil {
		return
	}
	if hook := c.reviewVerdictHook.Load(); hook != nil && *hook != nil {
		(*hook)(repo, number)
	}
}

// SetReviewSettledHook installs (or with nil, removes) the hook told that the
// last verdict a head owes was recorded. Unlike ReviewVerdictHook it fires for
// a verdict from outside the hive too, which binds no dispatch, and only once
// the whole set is on file: that is when a merge lane has something to decide
// (hivecommons/hive#28109). repo is owner/name.
func (c *Client) SetReviewSettledHook(fn ReviewVerdictHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.reviewSettledHook.Store(nil)
		return
	}
	c.reviewSettledHook.Store(&fn)
}

// notifyReviewSettled calls the settled hook when recorded, just written to
// dir, completed the set of verdicts its head owes.
func (c *Client) notifyReviewSettled(repo string, number int, recorded []review.PerspectiveReport, dir string) {
	hook := c.reviewSettledHook.Load()
	if hook == nil || *hook == nil || len(recorded) == 0 {
		return
	}
	last := recorded[len(recorded)-1]
	onFile := verdictReportsOnFile(dir, last.Repo, number, last.HeadSHA, c.perspectivesForRepo(last.Repo).List())
	if !externalVerdictCoverageComplete(onFile, c.externalVerdictHeadOwed(last.Repo, number, last.HeadSHA)) {
		return
	}
	owner, name := c.splitRepo(strings.TrimSpace(repo))
	(*hook)(owner+"/"+name, number)
}
