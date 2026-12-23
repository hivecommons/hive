package github

import (
	"context"
	"fmt"
	"strings"
)

// PullRequestOpenHead reads whether repo#number is open, and its head SHA,
// from the forge on every call. GetPRState may answer from the detail cache,
// which can still hold a pull request open minutes after it merged; the
// adjudication lane must not (hivecommons/hive#26540).
func (c *Client) PullRequestOpenHead(ctx context.Context, repo string, number int) (open bool, head string, err error) {
	if c == nil || c.client == nil {
		return false, "", ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:adjudication_verdict"), owner, name, number)
	if err != nil {
		return false, "", fmt.Errorf("reading pull request %s#%d: %w", repo, number, err)
	}
	c.storePRDetail(repo, number, pr)
	return strings.EqualFold(pr.GetState(), "open") && !pr.GetMerged(), pr.GetHead().GetSHA(), nil
}
