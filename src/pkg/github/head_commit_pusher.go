package github

import (
	"context"
	"fmt"
	"strings"
)

// HeadCommitPusher is the GitHub login closest to the push of sha in repo
// (owner/repo): the committer, or the author when GitHub itself committed
// (web-flow) or the committer is not linked to an account. An error means it
// is not known, which includes a commit linked to no account at all. Git
// identities are written by the pusher, so this names who the commit says it
// is from; it is a reason to keep a reviewer away, never a proof of identity.
func (c *Client) HeadCommitPusher(ctx context.Context, repo, sha string) (string, error) {
	if c == nil || c.client == nil {
		return "", ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	commit, _, err := c.client.Repositories.GetCommit(WithRESTCaller(ctx, "hive:head_commit_pusher"), owner, name, sha, nil)
	if err != nil {
		return "", fmt.Errorf("reading commit %s/%s@%s: %w", owner, name, shortSHA(sha), err)
	}
	if login := commit.GetCommitter().GetLogin(); login != "" && !strings.EqualFold(login, "web-flow") {
		return login, nil
	}
	if login := commit.GetAuthor().GetLogin(); login != "" {
		return login, nil
	}
	return "", fmt.Errorf("commit %s/%s@%s is linked to no GitHub account", owner, name, shortSHA(sha))
}
