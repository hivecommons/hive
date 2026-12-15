package github

import (
	"context"
	"log/slog"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/prstatus"
)

// deniedPushAwaitingCIPage bounds the open PRs read per repository when a
// denied push withdraws their awaiting-ci notes.
const deniedPushAwaitingCIPage = 10

// deniedPushAwaitingCITimeout bounds the lookups and edits one withdrawal
// makes, so a slow forge never stalls the push watcher's tick.
const deniedPushAwaitingCITimeout = 30 * time.Second

// withdrawDeniedPushAwaitingCI is the withdrawal behind
// refusePushBranchRequest. It is a variable only so this package's older
// push-relay tests, whose GitHub fakes do not serve the PR listing or the
// status comment, run without it; its own test restores the real one.
var withdrawDeniedPushAwaitingCI = (*Client).withdrawAwaitingCIForDeniedPush

// refusePushBranchRequest is denyPushBranchRequest for a request that got
// past authorization and the content gates, so repo and branch name a real
// head branch. An agent leaves its `hive/awaiting-ci` note right after it
// asks for the push, so by the time the push is DENIED the note may already
// sit in the PR's status comment, claiming a fix that never landed and a
// merge that cannot come (hivecommons/hive#23654). The denial withdraws that
// section from every open PR whose head is the branch.
func (c *Client) refusePushBranchRequest(ctx context.Context, path string, req PushBranchRequest, owner, repo, branch, reason string, nowFn func() time.Time) {
	c.denyPushBranchRequest(path, req, reason, nowFn)
	withdrawDeniedPushAwaitingCI(c, ctx, owner, repo, branch)
}

// withdrawAwaitingCIForDeniedPush removes the agent-note:awaiting-ci section
// of each open PR whose head is owner/repo:branch: in owner/repo itself and,
// for a fork, in its parent and source. Failures are logged, never retried:
// the denial itself already stands.
func (c *Client) withdrawAwaitingCIForDeniedPush(ctx context.Context, owner, repo, branch string) {
	if c == nil || c.client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, deniedPushAwaitingCITimeout)
	defer cancel()
	warn := func(msg string, err error, attrs ...any) {
		if c.logger != nil {
			c.logger.Warn("push-branch-request watcher: "+msg, append(attrs, slog.String("repo", owner+"/"+repo), slog.String("branch", branch), slog.String("error", err.Error()))...)
		}
	}
	repos, err := c.personPRHeadRepos(ctx, owner, repo)
	if err != nil {
		warn("denied push: could not look up PRs to withdraw their awaiting-ci note", err)
		return
	}
	canonOwner, _, _ := strings.Cut(repos[0], "/")
	key := prstatus.KeyAgentNotePrefix + agentNoteAwaitingCI
	for _, full := range repos {
		o, r, _ := strings.Cut(full, "/")
		prs, _, err := c.client.PullRequests.List(WithRESTCaller(ctx, "hive:push_denied_awaiting_ci"), o, r, &gh.PullRequestListOptions{
			State:       "open",
			Head:        canonOwner + ":" + branch,
			ListOptions: gh.ListOptions{PerPage: deniedPushAwaitingCIPage},
		})
		if err != nil {
			warn("denied push: could not list PRs to withdraw their awaiting-ci note", err, slog.String("pr_repo", full))
			continue
		}
		for _, pr := range prs {
			if pr.GetNumber() <= 0 {
				continue
			}
			if _, err := c.UpsertPRStatusSection(ctx, full, pr.GetNumber(), key, ""); err != nil {
				warn("denied push: could not withdraw the awaiting-ci note", err, slog.String("pr_repo", full), slog.Int("pr", pr.GetNumber()))
			}
		}
	}
}
