package automerge

import (
	"context"
	"fmt"

	gh "github.com/google/go-github/v72/github"
)

// relayCurrentBaseRefusal holds a relayed merge of the hive's own, a trusted
// bot's or a trusted author's pull request to auto_merge.require_current_base,
// as the sweeps and the relay's contributor path already are. It only reads:
// lane (stageLaneSelf or stageLaneTrusted) refreshes the head and merges it.
//
// It returns "" when the merge may go on. That includes a pull request no
// lane would refresh (laneRuns false), which would otherwise be refused for
// good, and a branch promotion, whose branch the hive never updates.
func (c *Engine) relayCurrentBaseRefusal(ctx context.Context, displayRepo, owner, repo, author string, pr *gh.PullRequest, lane string, laneRuns bool) (string, error) {
	if !laneRuns || !c.requireCurrentBaseFor(owner+"/"+repo) {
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
		" (auto_merge.require_current_base: the head must contain the current base; the auto-merge sweep updates the branch and merges it itself once CI passes)", nil
}
