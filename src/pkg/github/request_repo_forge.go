package github

import (
	"log/slog"
	"strings"
)

// Request repos on a mixed hive (hivecommons/hive#22102).
//
// The pr, issue, push-branch, review and merge request watchers serve the
// shared request dirs. On a hive whose repos sit on more than one forge, a
// request for a repo on another forge (project.repo_policies[].forge) is not
// theirs: the forge request relay serves it through pkg/forge. Each watcher
// asks RequestRepoOnGitHub about a parsed request's repo before anything
// else, and leaves a request whose repo is not on GitHub exactly as it found
// it: no result file, no rename, no retry state.
//
// Two paths keep today's behaviour. A sandbox spool's issue request stays
// with the issue watcher, since the forge relay refuses that spool kind; a
// spool's review request is left like a drop-box one, since the forge relay
// serves the same staging dir. A merge for a repo that SetForgeMergeSelector
// routes to its own forge stays with the merge watcher, which already lands
// it there.

// RequestRepoOnGitHub reports whether repo lives on GitHub
// (config.RepoOnGitHub), the same shape as the close-on-merge and automerge
// RepoOnGitHub options.
type RequestRepoOnGitHub func(repo string) bool

// SetRequestRepoOnGitHub installs (or with nil, removes) the check. Safe to
// call before or after the watchers start. With no check every request is
// served, as before.
func (c *Client) SetRequestRepoOnGitHub(fn RequestRepoOnGitHub) {
	if c == nil {
		return
	}
	if fn == nil {
		c.requestRepoOnGitHub.Store(nil)
		return
	}
	c.requestRepoOnGitHub.Store(&fn)
}

// leaveRequestForForge reports whether the request at path, for repo, is
// left for the forge relay. A request with no repo stays with the watcher,
// which refuses its shape as before.
func (c *Client) leaveRequestForForge(watcher, path, repo string) bool {
	if c == nil {
		return false
	}
	fn := c.requestRepoOnGitHub.Load()
	if fn == nil || *fn == nil {
		return false
	}
	repo = strings.TrimSpace(repo)
	if repo == "" || (*fn)(repo) {
		return false
	}
	c.logger.Debug(watcher+" watcher: repo is not on GitHub; left for the forge relay",
		slog.String("path", path), slog.String("repo", repo))
	return true
}
