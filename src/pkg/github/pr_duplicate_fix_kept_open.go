package github

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// duplicateFixSettledNotice returns the sweep's superseded notice on the PR
// and the keeper it names. keeper is 0 when there is no such notice, or when
// it cannot be attributed to one of the hive's own accounts.
func (c *Client) duplicateFixSettledNotice(ctx context.Context, owner, repo string, number int) (notice *gh.IssueComment, keeper int, err error) {
	notice, err = c.findDuplicateFixComment(ctx, owner, repo, number)
	if err != nil || notice == nil {
		return nil, 0, err
	}
	if !c.knowsOwnAccounts() || !c.isHiveAccount(notice.GetUser()) {
		if c.logger != nil {
			c.logger.Info("duplicate-fix settlement: notice authorship not verified against the hive's own accounts, settling nothing",
				slog.String("repo", owner+"/"+repo), slog.Int("pr", number))
		}
		return nil, 0, nil
	}
	return notice, duplicateFixAnnouncedKeeper(notice.GetBody()), nil
}

// duplicateFixKeptOpen reports whether the sweep's notice on pr no longer
// binds: the PR carries SupersessionKeepOpenLabel, or it was reopened after
// the notice.
func (c *Client) duplicateFixKeptOpen(ctx context.Context, owner, repo string, pr *gh.PullRequest, notice *gh.IssueComment) (bool, error) {
	if supersessionHasLabel(pr, SupersessionKeepOpenLabel) {
		return true, nil
	}
	return c.duplicateFixReopenedSince(ctx, owner, repo, pr.GetNumber(), notice.GetCreatedAt().Time)
}

// duplicateFixNoticeOverruled is duplicateFixKeptOpen for a caller that holds
// only the PR's number.
func (c *Client) duplicateFixNoticeOverruled(ctx context.Context, owner, repo string, number int, notice *gh.IssueComment) (bool, error) {
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, number)
	if err != nil {
		return false, fmt.Errorf("reading %s/%s#%d: %w", owner, repo, number, err)
	}
	return c.duplicateFixKeptOpen(ctx, owner, repo, pr, notice)
}

// DuplicateFixOverruledKeeper returns the keeper named by a superseded notice
// that no longer binds owner/repo#number because the PR was kept open after
// it, 0 when there is no such notice. A duplicate hold already recorded
// behind that keeper ends with the notice.
func (c *Client) DuplicateFixOverruledKeeper(ctx context.Context, owner, repo string, number int) (int, error) {
	if c == nil {
		return 0, nil
	}
	notice, keeper, err := c.duplicateFixSettledNotice(ctx, owner, repo, number)
	if err != nil || keeper <= 0 {
		return 0, err
	}
	overruled, err := c.duplicateFixNoticeOverruled(ctx, owner, repo, number, notice)
	if err != nil || !overruled {
		return 0, err
	}
	return keeper, nil
}

// duplicateFixReopenedSince reports whether the PR was reopened after
// since. The hive never reopens what it closes, so any reopened event is a
// person's.
func (c *Client) duplicateFixReopenedSince(ctx context.Context, owner, repo string, number int, since time.Time) (bool, error) {
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueTimeline(WithRESTCaller(ctx, "hive:duplicate_fix"), owner, repo, number, opts)
		if err != nil {
			return false, fmt.Errorf("listing timeline for %s/%s#%d: %w", owner, repo, number, err)
		}
		for _, ev := range events {
			if ev != nil && strings.EqualFold(ev.GetEvent(), "reopened") && ev.GetCreatedAt().Time.After(since) {
				return true, nil
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return false, nil
		}
		opts.Page = resp.NextPage
	}
}
