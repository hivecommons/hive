package github

import (
	"context"
	"fmt"
	"strings"
)

// pushPersonPRHeadCheck is the person's-PR lookup behind the push relay. It
// answers PersonPRHeadRefusal's question and, from the same PR listing,
// whether branch is the head of a merge-commit-exempt person's PR, whose
// added commits the relay must then check for lane identities. It is a
// variable for the same reason as personPRHeadCheck.
var pushPersonPRHeadCheck = (*Client).pushPersonPRHeadLookup

func (c *Client) pushPersonPRHeadLookup(ctx context.Context, owner, repo, branch string) (reason string, exempt bool, err error) {
	branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	if branch == "" {
		return "", false, fmt.Errorf("person's-PR check: no branch to check in %s/%s", owner, repo)
	}
	if c == nil || c.client == nil {
		return "", false, ErrNoGitHubClient
	}
	return c.personPRHeadScan(ctx, owner, repo, branch, "")
}
