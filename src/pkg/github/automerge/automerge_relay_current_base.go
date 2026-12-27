package automerge

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// relayCurrentBaseRefusal holds a relayed merge of the hive's own, a trusted
// bot's or a trusted author's pull request to auto_merge.require_current_base,
// as the sweeps and the relay's contributor path already are. It only reads:
// lane (stageLaneSelf or stageLaneTrusted) refreshes the head and merges it.
//
// It returns "" when the merge may go on. That includes a pull request no
// lane would refresh (laneRuns false, or the repo's auto-merge switched off
// per project.repo_policies[].auto_merge: both sweeps skip such a repo), and
// a branch promotion, whose branch the hive never updates.
func (c *Engine) relayCurrentBaseRefusal(ctx context.Context, displayRepo, owner, repo, author string, pr *gh.PullRequest, lane string, laneRuns bool) (string, error) {
	if !laneRuns || !c.repoAutoMergeAllowed(owner+"/"+repo) || !c.requireCurrentBaseFor(owner+"/"+repo) {
		return "", nil
	}
	if _, promotion := c.promotionLanePRIn(ctx, owner, repo, pr); promotion {
		return "", nil
	}
	number := pr.GetNumber()
	_, reason, stop, err := c.currentBaseGate(ctx, displayRepo, owner, repo, number, pr.GetBase().GetRef(), pr.GetHead().GetSHA(), false, "behind", pr, lane)
	if err != nil {
		return "", fmt.Errorf("%s#%d could not be compared with its base (%s; fail closed): %w", displayRepo, number, reason, err)
	}
	if !stop {
		return "", nil
	}
	return RelayMergeRefusalPrefix + " for @" + author + "'s PR: " + reason +
		" (auto_merge.require_current_base: the head must contain the current base; the auto-merge sweep updates the branch where it can and merges it once every sweep gate passes; a Renovate branch or a fork without maintainer edits needs its bot or author to update it)", nil
}

// trustedSweepTakes reports whether the trusted-author sweep takes owner/repo
// under policy. The sweep walks the configured repository names
// (activeRepos, which may spell a same-org repository bare, "widget" for
// "acme/widget") and asks the policy's allow-list about that spelling,
// while the relay holds the request's owner/repo. Asking about the
// configured name keeps the two in agreement: a restricted
// trusted_authors.repos list otherwise reads as not-taking the repository
// (skipping the current-base gate) when the relay spells it owner/repo and
// the configuration spells it bare — or the reverse, refusing a pull
// request no lane would refresh. A repository the hive does not configure
// is not taken: no sweep ever refreshes its heads.
func (c *Engine) trustedSweepTakes(policy TrustedAuthorPolicy, owner, repo string) bool {
	for _, configured := range c.activeRepos() {
		o, r := c.transport.SplitRepo(configured)
		if strings.EqualFold(o, owner) && strings.EqualFold(r, repo) {
			return policy.repoAllowed(configured)
		}
	}
	return false
}
