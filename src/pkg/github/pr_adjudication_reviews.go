package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// AdjudicationReview is one submitted review on a pull request, reduced to
// what the stall-fallback lift reads (hivecommons/hive#25831).
type AdjudicationReview struct {
	Author      string
	CommitID    string
	Body        string
	SubmittedAt time.Time
}

// AdjudicationReviewsSince lists the pull request's submitted reviews with a
// submission time after since, oldest first. Pending reviews (no submission
// time) are skipped.
func (c *Client) AdjudicationReviewsSince(ctx context.Context, repo string, number int, since time.Time) ([]AdjudicationReview, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	opts := &gh.ListOptions{PerPage: 100}
	var out []AdjudicationReview
	for {
		page, resp, err := c.client.PullRequests.ListReviews(ctx, owner, name, number, opts)
		if err != nil {
			return nil, err
		}
		for _, rv := range page {
			if r, ok := adjudicationReviewFrom(rv, since); ok {
				out = append(out, r)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return out, nil
		}
		opts.Page = resp.NextPage
	}
}

func adjudicationReviewFrom(rv *gh.PullRequestReview, since time.Time) (AdjudicationReview, bool) {
	if rv == nil || rv.SubmittedAt == nil || !rv.SubmittedAt.After(since) {
		return AdjudicationReview{}, false
	}
	return AdjudicationReview{
		Author:      strings.TrimSpace(rv.GetUser().GetLogin()),
		CommitID:    rv.GetCommitID(),
		Body:        rv.GetBody(),
		SubmittedAt: rv.SubmittedAt.Time,
	}, true
}
