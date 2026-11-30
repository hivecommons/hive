package github

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/review"
)

// The review relay posts as the opt-in reviewer App when one is installed
// (#20153 phase 1, #20562). A second identity is what lets the hive request
// changes on a pull request its author App opened: GitHub refuses that from
// the PR's own author (the 422 the author path downgrades to COMMENT). Merge,
// enqueue, update-branch and queue approvals stay on the author App.

// reviewerApproveAsCommentNote is the result note when the reviewer identity
// turned an APPROVE into a COMMENT. The reviewer App never approves: its
// approval would count toward branch protection as an independent review.
const reviewerApproveAsCommentNote = "APPROVE posted as COMMENT: the reviewer App identity never approves"

// reviewerDismissMessage is the dismissal message on the reviewer App's own
// standing change request once a later hive verdict clears it.
const reviewerDismissMessage = "Cleared by a later hive review of this pull request."

// postingReviewer returns the reviewer App client and login when reviews may
// be posted as the reviewer. That needs its bot login (identities.reviewer
// app_slug): without it the gates could not tell the reviewer's reviews from
// a stranger's (#20561), so the relay stays on the author App.
func (c *Client) postingReviewer() (*gh.Client, string, bool) {
	cl, login, ok := c.reviewerClient()
	login = strings.TrimSpace(login)
	if !ok || cl == nil || login == "" {
		return nil, "", false
	}
	return cl, login, true
}

// reviewPoster returns the client the review relay posts reviews with, its
// login and whether it is the reviewer App. Without a usable reviewer
// identity it is the author App client, exactly as before.
func (c *Client) reviewPoster() (*gh.Client, string, bool) {
	if cl, login, ok := c.postingReviewer(); ok {
		return cl, login, true
	}
	return c.client, strings.TrimSpace(c.appBotLogin), false
}

// verdictClearsChangeRequest reports whether a verdict report says the PR is
// clean: every perspective approves (or does not apply) with no findings and
// no decision asked. Such a verdict lifts the reviewer's own earlier change
// request. An empty or invalid report never does.
func verdictClearsChangeRequest(report string, set review.PerspectiveSet) bool {
	report = strings.TrimSpace(report)
	if report == "" {
		return false
	}
	reports, err := review.ValidateReportsFor([]byte(report), set)
	if err != nil || len(reports) == 0 {
		return false
	}
	for _, r := range reports {
		if r.DecisionRequested || len(r.Findings) > 0 {
			return false
		}
		if !r.NotApplicable && r.Verdict != review.VerdictApprove {
			return false
		}
	}
	return true
}

// dismissReviewerChangesRequested dismisses every standing CHANGES_REQUESTED
// review the reviewer App posted on the PR. A COMMENT does not lift a change
// request on GitHub, so without this a PR the reviewer later cleared would stay
// blocked by its own earlier request. Only the reviewer App's own reviews are
// touched, through the reviewer client; with no reviewer identity it does
// nothing.
func (c *Client) dismissReviewerChangesRequested(ctx context.Context, owner, repoName string, number int) error {
	cl, login, ok := c.postingReviewer()
	if !ok {
		return nil
	}
	opts := &gh.ListOptions{PerPage: 100}
	var standing []*gh.PullRequestReview
	for {
		reviews, resp, err := c.client.PullRequests.ListReviews(WithRESTCaller(ctx, "hive:reviewer_dismiss_own"), owner, repoName, number, opts)
		if err != nil {
			return fmt.Errorf("list reviews: %w", err)
		}
		for _, r := range reviews {
			if strings.EqualFold(safeGetLogin(r.GetUser()), login) && strings.EqualFold(r.GetState(), "CHANGES_REQUESTED") {
				standing = append(standing, r)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	for _, r := range standing {
		if _, _, err := cl.PullRequests.DismissReview(ctx, owner, repoName, number, r.GetID(), &gh.PullRequestReviewDismissalRequest{
			Message: gh.Ptr(reviewerDismissMessage),
		}); err != nil {
			return fmt.Errorf("dismiss review %d: %w", r.GetID(), err)
		}
		if c.logger != nil {
			c.logger.Info("review-request watcher: reviewer change request dismissed by a clearing verdict",
				slog.String("repo", owner+"/"+repoName), slog.Int("number", number),
				slog.Int64("review_id", r.GetID()))
		}
	}
	return nil
}

// clearReviewerChangesRequested runs the dismissal after a clearing verdict.
// A failure is logged, not retried through the request: the verdict is
// already recorded, and the next clearing verdict tries again.
func (c *Client) clearReviewerChangesRequested(ctx context.Context, owner, repoName string, number int) {
	if err := c.dismissReviewerChangesRequested(ctx, owner, repoName, number); err != nil && c.logger != nil {
		c.logger.Warn("review-request watcher: could not dismiss the reviewer's own change request",
			slog.String("repo", owner+"/"+repoName), slog.Int("number", number),
			slog.String("error", err.Error()))
	}
}
