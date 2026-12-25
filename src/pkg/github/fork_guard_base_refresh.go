package github

import "context"

// RefreshForkGuardPR is a stub: the fix replaces this file.
func (c *Client) RefreshForkGuardPR(_ context.Context, _ PullRequest, _ StaleRedBaseState) (StaleRedRefreshOutcome, error) {
	return StaleRedRefreshOutcome{}, nil
}
