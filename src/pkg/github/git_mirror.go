package github

import (
	"context"
	"fmt"
)

// Read-only git against a watched repository (hivecommons/hive#26264). The
// trial-merge mirror fetches each repository through the same hardened,
// token-carrying environment the push watcher uses, so the credential never
// touches the mirror's config and no repo-local channel (hooks,
// fsmonitor, credential helpers, URL rewrites) runs with it.

// GitReadEnv returns the HTTPS remote URL of repo and the environment for
// the hive's own read-only git commands against that remote in dir: the
// client's token as an http extraHeader on exactly that remote, plus the
// hardened config pairs of pushBranchGitEnv. It grants no write: the token
// is the one every other GitHub call already uses, and what the caller does
// with it (a fetch into a local mirror) is read-only as far as the remote
// is concerned.
func (c *Client) GitReadEnv(ctx context.Context, repo, dir string) (remote string, env []string, err error) {
	if c == nil {
		return "", nil, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	if owner == "" || repoName == "" {
		return "", nil, fmt.Errorf("git mirror: %q is not an owner/name repository", repo)
	}
	remote = pushBranchRemoteURL(owner, repoName)
	header, ok := c.gitAuthHeader(ctx)
	if !ok {
		return "", nil, fmt.Errorf("git mirror: no git credential available for %s", repo)
	}
	return remote, pushBranchGitEnv(dir, remote, header), nil
}
