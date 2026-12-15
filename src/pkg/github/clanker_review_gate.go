package github

import (
	"strconv"

	"github.com/hivecommons/hive/pkg/config"
)

// Review gate for the clanker-requested close mode (hivecommons/hive#23935).
// Review dispatch deliberately includes held PRs (hivecommons/hive#12869), so
// a PR from an unapproved author in a close repository could be reviewed
// before the policy decides on it. The executor marks such a PR as held from
// review while its decision is not final; the review planner and the verdict
// refresh read that mark, and a PR the policy closed or a person released it
// no longer carries it. Park, report and off repositories are unchanged.

// markClankerReviewHold records that a PR's policy decision is not final, in
// a repository whose action closes PRs. Other actions never hold review for
// this policy.
func (c *Client) markClankerReviewHold(repo string, number int, action config.ClankerAction) {
	if c == nil || number <= 0 || action != config.ClankerActionClose {
		return
	}
	key := c.clankerRepoKey(repo) + "#" + strconv.Itoa(number)
	c.reporterTrustMu.Lock()
	if c.clankerReviewHold == nil {
		c.clankerReviewHold = map[string]bool{}
	}
	c.clankerReviewHold[key] = true
	c.reporterTrustMu.Unlock()
}

// clearClankerReviewHold drops the review hold for one PR once its decision
// has landed, or when its repository no longer closes PRs.
func (c *Client) clearClankerReviewHold(repo string, number int) {
	if c == nil || number <= 0 {
		return
	}
	key := c.clankerRepoKey(repo) + "#" + strconv.Itoa(number)
	c.reporterTrustMu.Lock()
	delete(c.clankerReviewHold, key)
	c.reporterTrustMu.Unlock()
}

// ClankerRequestedBlocksReview reports whether review, approval and
// merge-queue work must skip this PR because the clanker-requested policy is
// still deciding on it. It is true only in a close repository, and only while
// the PR carries the policy label or its decision is pending. A released or
// approved PR, and any PR in a park, report or off repository, is not
// blocked.
func (c *Client) ClankerRequestedBlocksReview(repo string, number int, labels []string) bool {
	if c == nil || number <= 0 {
		return false
	}
	p := c.clankerPolicyForRepo(repo)
	if p.Action != config.ClankerActionClose {
		return false
	}
	if p.Label != "" && hasExactLabel(labels, p.Label) {
		return true
	}
	key := c.clankerRepoKey(repo) + "#" + strconv.Itoa(number)
	c.reporterTrustMu.RLock()
	held := c.clankerReviewHold[key]
	c.reporterTrustMu.RUnlock()
	return held
}
