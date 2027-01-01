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

// HasPostingReviewer reports whether reviews are posted as the reviewer App.
func (c *Client) HasPostingReviewer() bool {
	_, _, ok := c.postingReviewer()
	return ok
}

// cleanReportHead returns the head SHA a verdict report is clean for: every
// perspective of set has a report, each approves (or does not apply) with no
// findings and no decision asked, none is a review head's raw report, and all
// name the same head. ok is false otherwise, and for an empty or invalid
// report.
func cleanReportHead(report string, set review.PerspectiveSet) (string, bool) {
	report = strings.TrimSpace(report)
	if report == "" {
		return "", false
	}
	reports, err := review.ValidateReportsFor([]byte(report), set)
	if err != nil || len(reports) == 0 {
		return "", false
	}
	covered := map[review.Perspective]bool{}
	head := ""
	for _, r := range reports {
		if r.DecisionRequested || len(r.Findings) > 0 {
			return "", false
		}
		if !r.NotApplicable && r.Verdict != review.VerdictApprove {
			return "", false
		}
		if strings.TrimSpace(r.Head) != "" && !r.Decided {
			return "", false
		}
		sha := strings.TrimSpace(r.HeadSHA)
		if sha == "" || (head != "" && !review.SameHeadSHA(head, sha)) {
			return "", false
		}
		head = sha
		covered[r.Perspective] = true
	}
	for _, p := range set.List() {
		if !covered[p] {
			return "", false
		}
	}
	return head, true
}

// verdictClearsOnCurrentHead reports whether report is clean for every
// perspective on the PR's current head (cleanReportHead). The head is read
// fresh; a read failure never clears.
func (c *Client) verdictClearsOnCurrentHead(ctx context.Context, repo string, number int, report string) bool {
	head, ok := cleanReportHead(report, c.perspectivesForRepo(repo))
	if !ok || c == nil || c.client == nil {
		return false
	}
	owner, repoName := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:reviewer_clear_head"), owner, repoName, number)
	if err != nil {
		return false
	}
	current := strings.TrimSpace(pr.GetHead().GetSHA())
	return current != "" && review.SameHeadSHA(current, head)
}

// dismissReviewerChangesRequested dismisses every standing CHANGES_REQUESTED
// review the reviewer App posted on the PR. The caller has checked that the
// verdict is clean for every perspective on the current head (an earlier
// head's request is superseded by it). A COMMENT does not lift a change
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
