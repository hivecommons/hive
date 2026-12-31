package automerge

import (
	"context"
	"errors"
	"time"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// autoMergeListRetries is how many extra attempts the sweep's open-PR listing
// gets after a transient transport failure before the pass gives up on the
// repo: one timeout awaiting headers must not fail the fork-pr automation
// sweep (and every other lane sharing the listing) for a whole tick
// (hivecommons/hive#29269).
const autoMergeListRetries = 2

// autoMergeListRetryBackoff is the pause before the listing's first retry,
// doubling per attempt; a variable so tests shrink it.
var autoMergeListRetryBackoff = 250 * time.Millisecond

// autoMergeListRetrySleep waits d or until ctx ends; a variable so tests can
// skip the pause.
var autoMergeListRetrySleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// listPullRequestsPageWithRetry fetches one page of a repo's open-PR listing,
// retrying a transient transport failure (a timeout awaiting headers, a
// connection reset mid-read, a 5xx) after a doubling backoff before the
// sweep gives up on the repo for this pass (hivecommons/hive#29269),
// mirroring the open-PR guard's listing retry (hivecommons/hive#24857). A
// quota refusal is not retried — the client's pacing has already backed off
// until the reset, which lifts in minutes, not in the retry's seconds — and
// neither is a spent deadline: the caller's budget is gone, so an immediate
// retry cannot succeed. The retries share the caller's context, so the
// pass's worst case stays bounded.
func (c *Engine) listPullRequestsPageWithRetry(ctx context.Context, owner, repo string, opts *gh.PullRequestListOptions) ([]*gh.PullRequest, *gh.Response, error) {
	for attempt := 0; ; attempt++ {
		prs, resp, err := c.gh.PullRequests.List(ctx, owner, repo, opts)
		if err == nil {
			return prs, resp, nil
		}
		if attempt >= autoMergeListRetries || !hgithub.IsRetryableError(err) ||
			errors.Is(err, context.DeadlineExceeded) || autoMergeListQuotaRefused(err) {
			return nil, nil, err
		}
		c.debug("automerge open-PR listing retrying after transient failure",
			"repo", owner+"/"+repo, "page", opts.Page, "attempt", attempt+1, "error", err.Error())
		if serr := autoMergeListRetrySleep(ctx, time.Duration(1<<attempt)*autoMergeListRetryBackoff); serr != nil {
			return nil, nil, err
		}
	}
}

// autoMergeListQuotaRefused reports whether err is GitHub refusing the
// listing for quota (a primary or secondary rate limit, or a bare 429).
func autoMergeListQuotaRefused(err error) bool {
	_, limited := hgithub.RateLimitRetryDelay(err, time.Now())
	return limited
}
