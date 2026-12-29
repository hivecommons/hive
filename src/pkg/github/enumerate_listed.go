package github

import (
	"context"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// A reconcile pass reads the repositories one after the other and publishes at
// its end, minutes later on a hive with many of them. SetListedItemsHook hands
// the open items of each repository over as soon as its list is in, so the
// board can renew those rows meanwhile (hivecommons/hive#28250). The items
// carry what the list says and no classification: they are for showing.

// SetListedItemsHook sets who is told. fn must not block.
func (c *Client) SetListedItemsHook(fn func([]WebhookItemSnapshot)) {
	if c != nil {
		c.listedItems = fn
	}
}

// listedAt is when the list a pass works on was read: now, or when the state
// cache last reconciled. ok is false for a list that is out of date.
func listedAt(ctx context.Context) (at time.Time, ok bool) {
	l := forgeListingFrom(ctx)
	if l == nil {
		return time.Now(), true
	}
	return l.snap.LastGoodAt, !l.snap.Stale && !l.snap.LastGoodAt.IsZero()
}

func (c *Client) reportListedIssues(ctx context.Context, repo string, issues []*gh.Issue) {
	at, ok := listedAt(ctx)
	if c.listedItems == nil || !ok {
		return
	}
	var snaps []WebhookItemSnapshot
	for _, issue := range issues {
		if issue.IsPullRequest() {
			continue
		}
		snaps = append(snaps, WebhookItemSnapshot{
			Repo: repo, Number: issue.GetNumber(), Title: issue.GetTitle(), Author: safeGetLogin(issue.GetUser()),
			Labels: append([]string{}, extractLabels(issue.Labels)...), State: issue.GetState(),
			CreatedAt: issue.GetCreatedAt().Time, UpdatedAt: issue.GetUpdatedAt().Time, URL: issue.GetHTMLURL(),
			AuthorTrusted: c.issueAuthorTrusted(issue), FetchedAt: at,
		})
	}
	c.listedItems(snaps)
}

func (c *Client) reportListedPRs(ctx context.Context, repo string, prs []*gh.PullRequest) {
	at, ok := listedAt(ctx)
	if c.listedItems == nil || !ok {
		return
	}
	snaps := make([]WebhookItemSnapshot, 0, len(prs))
	for _, pr := range prs {
		snaps = append(snaps, WebhookItemSnapshot{
			Repo: repo, Number: pr.GetNumber(), IsPR: true, Title: pr.GetTitle(), Author: safeGetLogin(pr.GetUser()),
			Labels: append([]string{}, extractPRLabels(pr.Labels)...), Draft: pr.GetDraft(), State: pr.GetState(),
			CreatedAt: pr.GetCreatedAt().Time, UpdatedAt: pr.GetUpdatedAt().Time, URL: pr.GetHTMLURL(),
			HeadSHA: prHeadSHA(pr), FetchedAt: at,
		})
	}
	c.listedItems(snaps)
}
