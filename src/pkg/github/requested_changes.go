package github

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/reviewgate"
	"github.com/hivecommons/hive/pkg/writeback"
)

// HasOlderChangeRequest is the cheap candidate test, using the existing
// batched review read. A different commit alone never authorizes a write.
func (pr PullRequest) HasOlderChangeRequest() bool {
	f := pr.Protection
	if f == nil || pr.HeadSHA == "" {
		return false
	}
	if len(f.HumanChangeRequestHeads) == 0 {
		return f.LatestHumanReviewState == ReviewDecisionChangesRequested &&
			f.LatestHumanReviewCommit != "" && !strings.EqualFold(f.LatestHumanReviewCommit, pr.HeadSHA)
	}
	return slices.ContainsFunc(f.HumanChangeRequestHeads, func(head string) bool {
		return head != "" && !strings.EqualFold(head, pr.HeadSHA)
	})
}

// RequestedChanges reads the same standing opinions and permissions as the
// merge gate. Only the body and inline comments belonging to those reviews
// are points. Replies and comments from other reviews are not instructions.
// A missing review, unknown permission or truncated read cannot authorize
// dismissal. The planner may still check the points it can identify.
func (c *Client) RequestedChanges(ctx context.Context, pr PullRequest) (review.RequestedChanges, error) {
	points, complete, err := c.requestedChanges(ctx, pr)
	for i := range points {
		points[i].Partial = !complete
	}
	return points, err
}

func (c *Client) requestedChanges(ctx context.Context, pr PullRequest) (review.RequestedChanges, bool, error) {
	if c == nil || c.client == nil || pr.HeadSHA == "" || pr.Number <= 0 {
		return nil, false, nil
	}
	owner, repo := c.splitRepo(pr.Repo)
	ctx = WithRESTCaller(ctx, "hive:check_requested_changes")
	reviews, err := reviewgate.GitHubReviews(ctx, c.client, owner, repo, pr.Number)
	if err != nil {
		return nil, false, err
	}
	standing := reviewgate.Standing(reviews)
	blocks := reviewgate.Evaluate(ctx, reviews, reviewgate.GitHubWriter(c.client, owner, repo))
	var requests []reviewgate.Review
	complete := true
	for _, block := range blocks {
		rv := standing[strings.ToLower(block.Reviewer)]
		if block.PermissionUnverified || rv.ID <= 0 || rv.CommitID == "" || strings.EqualFold(rv.CommitID, pr.HeadSHA) ||
			!c.isTrustedHumanReviewAuthor(rv.Reviewer, rv.ReviewerType, rv.AuthorAssociation) {
			complete = false
			continue
		}
		requests = append(requests, rv)
	}
	if len(requests) == 0 {
		return nil, false, nil
	}
	// A base refresh alone cannot answer a request. Require a content
	// commit on the PR after the review, linked to the PR author's account.
	commits, all, err := ListPRRepositoryCommits(ctx, c.client, owner, repo, pr.Number)
	if err != nil || !all || len(commits) == 0 || commits[len(commits)-1].GetSHA() != pr.HeadSHA {
		return nil, false, err
	}
	inline, allInline, err := c.requestedInlineComments(ctx, owner, repo, pr.Number)
	if err != nil {
		return nil, false, err
	}
	complete = complete && allInline
	var points review.RequestedChanges
	for _, rv := range requests {
		pushed := slices.ContainsFunc(commits, func(commit *gh.RepositoryCommit) bool {
			return len(commit.Parents) < 2 && !rv.SubmittedAt.IsZero() &&
				prCommitTime(commit).After(rv.SubmittedAt) && strings.EqualFold(commit.GetAuthor().GetLogin(), pr.Author)
		})
		if !pushed {
			complete = false
			continue
		}
		before := len(points)
		points = appendRequestedPoints(points, rv, "body", rv.Body)
		for _, comment := range inline {
			if comment.GetPullRequestReviewID() == 0 {
				complete = false
			}
			if comment.GetPullRequestReviewID() != rv.ID {
				continue
			}
			if !strings.EqualFold(comment.GetUser().GetLogin(), rv.Reviewer) || comment.GetID() <= 0 || strings.TrimSpace(comment.GetBody()) == "" {
				complete = false
				continue
			}
			points = appendRequestedPoints(points, rv, strconv.FormatInt(comment.GetID(), 10), comment.GetBody())
		}
		if len(points) == before {
			complete = false
		}
	}
	return points, complete, nil
}

// The page cap matches the commit listing. False means GitHub had more.
func (c *Client) requestedInlineComments(ctx context.Context, owner, repo string, number int) ([]*gh.PullRequestComment, bool, error) {
	opts := &gh.PullRequestListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	var comments []*gh.PullRequestComment
	for range maxPRCommitPages {
		batch, resp, err := c.client.PullRequests.ListComments(ctx, owner, repo, number, opts)
		if err != nil {
			return nil, false, err
		}
		comments = append(comments, batch...)
		if resp == nil || resp.NextPage == 0 {
			return comments, true, nil
		}
		opts.Page = resp.NextPage
	}
	return comments, false, nil
}

var requestedListItem = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])\s+`)

// Preserve each explicit list item and its continuation lines. Free prose
// stays intact, so satisfying only one part of a paragraph never clears it.
func appendRequestedPoints(points review.RequestedChanges, rv reviewgate.Review, source, body string) review.RequestedChanges {
	var text string
	index := 0
	flush := func() {
		if text == "" {
			return
		}
		index++
		points = append(points, review.RequestedChange{
			ID:       fmt.Sprintf("%d:%s:%d", rv.ID, source, index),
			ReviewID: rv.ID, Reviewer: rv.Reviewer, ReviewedHead: rv.CommitID, Point: text,
		})
		text = ""
	}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			flush()
			continue
		}
		if requestedListItem.MatchString(line) {
			flush()
		}
		if text != "" {
			text += "\n"
		}
		text += line
	}
	flush()
	return points
}

// DismissCheckedChangeRequests runs only on a collected, merge-eligible
// review. It never grants approval or overrides the merge gate. The gate
// continues to read GitHub, including after a refused or partial dismissal.
func (c *Client) DismissCheckedChangeRequests(ctx context.Context, pr PullRequest, agg review.Aggregate, trustedMerger func(string) bool) error {
	if c == nil || c.client == nil || c.OneRuleMode() != config.OneRuleModeEnforce ||
		!c.OneRuleSettings().DismissStaleChangeRequest || c.RepoIsPaused(pr.Repo) ||
		pr.Draft || pr.FromFork || pr.HeadSHA == "" || pr.Author == "" || pr.Number <= 0 ||
		pr.CIStatus != "success" || pr.CIChecksRunning || len(pr.FailingGatingChecks()) > 0 ||
		pr.Mergeable != MergeableYes || agg.Verdict != review.VerdictApprove || !agg.MergeEligible ||
		agg.Repo != pr.Repo || agg.Number != pr.Number || agg.HeadSHA != pr.HeadSHA ||
		agg.BodyDigest == "" || agg.BodyDigest != pr.BodyDigest || !agg.RequestedChanges.AllDone() {
		return nil
	}
	owner, repo := c.splitRepo(pr.Repo)
	ctx = WithRESTCaller(ctx, "hive:dismiss_checked_change_request")
	if !c.IsHiveAuthorLogin(pr.Author) {
		if trustedMerger == nil || !trustedMerger(pr.Author) {
			return nil
		}
		writer, err := reviewgate.GitHubWriter(c.client, owner, repo)(ctx, pr.Author)
		if err != nil || !writer {
			return err
		}
	}
	live, complete, err := c.requestedChanges(ctx, pr)
	if err != nil {
		return err
	}
	if !complete {
		c.logger.Info("Checked change request not dismissed: not every standing request could be read", "repo", pr.Repo, "pr", pr.Number, "head", pr.HeadSHA)
		return nil
	}
	// A previous pass may have dismissed one review before another
	// dismissal failed. Match every remaining review in full.
	stillStanding := make(map[int64]bool)
	for _, point := range live {
		stillStanding[point.ReviewID] = true
	}
	expected := slices.DeleteFunc(slices.Clone(agg.RequestedChanges), func(p review.RequestedChange) bool {
		return !stillStanding[p.ReviewID]
	})
	if !expected.Covers(live) {
		return nil
	}
	reason := fmt.Sprintf("Hive checked head %s after the author's push. %s. Each point and its evidence are recorded in the review verdict.", pr.HeadSHA, agg.RequestedChanges.Summary())
	var lastID int64
	for _, point := range live {
		if point.ReviewID == lastID {
			continue
		}
		current, _, err := c.client.PullRequests.Get(ctx, owner, repo, pr.Number)
		if err != nil {
			return err
		}
		if current.GetState() != "open" || current.GetDraft() || current.GetMerged() || !current.GetMergeable() ||
			current.GetNumber() != pr.Number || current.GetHead().GetSHA() != pr.HeadSHA || !strings.EqualFold(current.GetUser().GetLogin(), pr.Author) ||
			current.GetHead().GetRepo().GetID() == 0 || current.GetHead().GetRepo().GetID() != current.GetBase().GetRepo().GetID() ||
			review.PullRequestBodyDigest(current.GetTitle(), current.GetBody()) != agg.BodyDigest {
			return nil
		}
		item := c.sentinelWritebackItem(current)
		if !(config.ReviewConfig{RequireLabels: c.reviewRequireLabels()}).AdmitsPRLabels(item.Labels) ||
			slices.ContainsFunc(item.Labels, func(label string) bool {
				return strings.EqualFold(label, "hold") || strings.EqualFold(label, "do-not-merge") ||
					strings.EqualFold(label, "needs-human") || strings.EqualFold(label, config.DefaultSentinelLabel)
			}) || !c.WritebackAllowed(pr.Repo, item, writeback.KindDismissStaleReview, reason).Allowed ||
			c.OneRuleMode() != config.OneRuleModeEnforce || !c.OneRuleSettings().DismissStaleChangeRequest || c.RepoIsPaused(pr.Repo) {
			return nil
		}
		_, resp, err := c.client.PullRequests.DismissReview(ctx, owner, repo, pr.Number, point.ReviewID,
			&gh.PullRequestReviewDismissalRequest{Message: gh.Ptr(reason)})
		c.noteWritebackOutcome(pr.Repo, resp, err)
		if err != nil {
			return err
		}
		lastID = point.ReviewID
		c.recordWriteAudit(AuditActionPRReviewDismissed, hiveWriteMeta(), WriteTarget{Repo: pr.Repo, Number: pr.Number},
			"review_id", strconv.FormatInt(point.ReviewID, 10), "head", pr.HeadSHA, "reviewer", point.Reviewer, "reason", reason)
	}
	return nil
}
