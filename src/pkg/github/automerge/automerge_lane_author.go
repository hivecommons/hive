package automerge

import "strings"

// TrustedBotReviewAdvisory reports whether the review swarm's verdict is
// advisory for pull requests by author: a trusted-bot lane author while
// auto_merge.trusted_bot_skip_review is on. The dashboard's your-turn
// decision reads it so a verdict the merge sweep ignores parks nothing.
func (c *Engine) TrustedBotReviewAdvisory(author string) bool {
	lane, ok := c.sweepLaneForAuthor(author)
	return ok && c.trustedBotReviewAdvisory(lane)
}

// noteLaneAuthor records lane's answer about the author of one head, for the
// Activity monitor to read (stagelabels.Record.LaneAcceptsAuthor).
func (c *Engine) noteLaneAuthor(owner, repo string, number int, head, lane string, accepted bool) {
	if store := c.stageStoreOrShared(); store != nil {
		store.NoteLaneAuthor(stageKey(owner, repo, number), head, lane, accepted, c.now())
	}
}

// MergeLaneTakesAuthor reports whether one of Hive's merge lanes admits pull
// requests by author in repo, using the author gates the sweeps apply: the
// App's own PRs and allow-listed bots (the self-authored lane), an author the
// trusted-author tier authorizes, or any author on a repository the
// contributor lane serves (that lane's per-PR claim and tier checks need
// GitHub, so they stay with the sweep and the lane counts as taking the
// author). False is the gate the sweeps log as not-app-authored or
// untrusted-author-role: a merge-ready PR waits for a person to merge it by
// hand, which the dashboard's your-turn decision reads
// (hivecommons/hive#12378).
//
// The sweeps key their repo allow-lists by the configured repository name,
// which may be bare (same-org) or owner/repo; the dashboard passes a PR's
// owner/repo. The repo is checked under both spellings so a restricted
// allow-list matches the same repositories here as in the sweep.
func (c *Engine) MergeLaneTakesAuthor(repo, author string) bool {
	if _, ok := c.sweepLaneForAuthor(author); ok {
		return true
	}
	if policy := c.currentTrustedAuthorPolicy(); repoAllowedEitherName(policy.repoAllowed, repo) && c.trustedAuthorDecision(author, policy.RequireRole).Allowed {
		return true
	}
	return repoAllowedEitherName(c.currentContributorLanePolicy().repoAllowed, repo)
}

// MergeLaneTrustsAuthor reports whether a merge lane admits every pull request
// by author in repo for who wrote it, without reading the pull request: the
// App's own and allow-listed bots, an author the contributor lane admits by
// registry tier, or one who holds the trusted-author role and is known to be
// able to write to the repository. It is stricter than MergeLaneTakesAuthor,
// which counts any author on a repository the contributor lane serves. False
// does not mean untrusted: a claim, an adoption or an approval admits a head
// only the sweep can see. It decides no merge; the board reads it so a pull
// request that waits its turn is not asked about (hivecommons/hive#28236).
func (c *Engine) MergeLaneTrustsAuthor(repo, author string, knownWriter func(repo, login string) bool) bool {
	if _, ok := c.sweepLaneForAuthor(author); ok {
		return true
	}
	if policy := c.currentContributorLanePolicy(); repoAllowedEitherName(policy.repoAllowed, repo) && c.admittedRegistryTier(author, policy) != "" {
		return true
	}
	policy := c.currentTrustedAuthorPolicy()
	return repoAllowedEitherName(policy.repoAllowed, repo) && c.trustedAuthorDecision(author, policy.RequireRole).Allowed &&
		knownWriter != nil && knownWriter(repo, author)
}

// repoAllowedEitherName checks a lane's repository list under repo as given and
// under its bare name.
func repoAllowedEitherName(repoAllowed func(string) bool, repo string) bool {
	if repoAllowed(repo) {
		return true
	}
	i := strings.LastIndex(repo, "/")
	return i >= 0 && i+1 < len(repo) && repoAllowed(repo[i+1:])
}
