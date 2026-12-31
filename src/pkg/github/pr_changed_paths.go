package github

import (
	"context"
	"fmt"
)

// PullRequestChangedPaths lists every path a pull request changed, open or
// merged, the old side of a rename included. It is what the forge layer's
// ChangedPathsReader reads on GitHub (Hive News groups merged work by the
// folders it touched, hivecommons/hive#28897).
func (c *Client) PullRequestChangedPaths(ctx context.Context, repo string, number int) ([]string, error) {
	if c == nil || c.client == nil {
		return nil, ErrNoGitHubClient
	}
	if number <= 0 {
		return nil, fmt.Errorf("github: %d is not a pull request number", number)
	}
	owner, name := c.splitRepo(repo)
	return c.pullRequestChangedPaths(WithRESTCaller(ctx, "hive:news_changed_paths"), owner, name, number)
}
