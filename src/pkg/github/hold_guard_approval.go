package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/holdguard"
	"github.com/hivecommons/hive/pkg/reviewgate"
)

// HoldGuardApproved reports whether the current decision-needed label can be
// attributed to the hold guard and a trusted human has since approved head.
// Missing or ambiguous history is not evidence of ownership.
func (c *Client) HoldGuardApproved(ctx context.Context, repo string, number int, head string, eventID int64, trusted func(string) bool) (bool, error) {
	if c == nil || c.client == nil || strings.TrimSpace(c.appBotLogin) == "" || strings.TrimSpace(head) == "" || eventID < 0 || trusted == nil {
		return false, nil
	}
	owner, name := c.splitRepo(repo)
	label := DecisionNeededLabelName()
	var latest, previous *gh.IssueEvent
	opts := &gh.ListOptions{PerPage: 100}
	for {
		events, resp, err := c.client.Issues.ListIssueEvents(ctx, owner, name, number, opts)
		if err != nil {
			return false, err
		}
		if resp == nil {
			return false, nil
		}
		for _, ev := range events {
			if ev == nil || !strings.EqualFold(ev.GetLabel().GetName(), label) || (ev.GetEvent() != "labeled" && ev.GetEvent() != "unlabeled") {
				continue
			}
			if ev.GetCreatedAt().IsZero() {
				return false, nil
			}
			if latest == nil || ev.GetCreatedAt().After(latest.GetCreatedAt().Time) {
				previous, latest = latest, ev
			} else if ev.GetCreatedAt().Equal(latest.GetCreatedAt()) {
				return false, nil
			} else if previous == nil || ev.GetCreatedAt().After(previous.GetCreatedAt().Time) {
				previous = ev
			} else if ev.GetCreatedAt().Equal(previous.GetCreatedAt()) {
				return false, nil
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if latest == nil || latest.GetEvent() != "labeled" || !strings.EqualFold(latest.GetActor().GetLogin(), c.appBotLogin) || !isBotUser(latest.GetActor()) {
		return false, nil
	}
	if eventID != 0 && latest.GetID() != eventID {
		return false, nil
	}
	comments, err := c.listIssueComments(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	var notice *gh.IssueComment
	for _, comment := range comments {
		if comment == nil || !strings.Contains(comment.GetBody(), holdguard.CommentHeadingPhrase) {
			continue
		}
		at := comment.GetCreatedAt().Time
		if at.IsZero() || at.After(latest.GetCreatedAt().Time) || (eventID == 0 && at.Equal(latest.GetCreatedAt().Time)) || (previous != nil && !at.After(previous.GetCreatedAt().Time)) {
			continue
		}
		// Without a recorded transition, only a nearby, unedited notice can
		// attribute a legacy label write. A recorded event also covers a
		// retried label write after an earlier successful notice.
		if (eventID == 0 && latest.GetCreatedAt().Sub(at) > time.Minute) || !comment.GetUpdatedAt().Time.Equal(at) || !c.isTrustedAppBotCommentAuthor(comment) || !isBotUser(comment.GetUser()) || notice != nil {
			return false, nil
		}
		notice = comment
	}
	if notice == nil {
		return false, nil
	}
	var reviews []*gh.PullRequestReview
	opts = &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := c.client.PullRequests.ListReviews(ctx, owner, name, number, opts)
		if err != nil {
			return false, err
		}
		if resp == nil {
			return false, nil
		}
		reviews = append(reviews, page...)
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	input := make([]reviewgate.Review, 0, len(reviews))
	for i, rv := range reviews {
		if rv == nil {
			return false, nil
		}
		state := reviewgate.NormalizeState(rv.GetState(), false)
		if (state == reviewgate.StateApproved || state == reviewgate.StateChangesRequested || state == reviewgate.StateDismissed) && rv.GetSubmittedAt().IsZero() {
			return false, nil
		}
		input = append(input, reviewgate.Review{ID: int64(i), Reviewer: rv.GetUser().GetLogin(), State: rv.GetState(), SubmittedAt: rv.GetSubmittedAt().Time})
	}
	for _, standing := range reviewgate.Standing(input) {
		rv := reviews[standing.ID]
		user := rv.GetUser()
		if standing.State == reviewgate.StateApproved && user != nil && strings.EqualFold(user.GetType(), "User") && !isBotUser(user) && !c.isHiveAccount(user) && trusted(user.GetLogin()) && strings.EqualFold(strings.TrimSpace(rv.GetCommitID()), strings.TrimSpace(head)) && rv.GetSubmittedAt().After(notice.GetCreatedAt().Time) {
			return true, nil
		}
	}
	return false, nil
}

// HoldGuardHeadApproval returns the trusted merger whose standing GitHub
// approval is of exactly head. Unlike HoldGuardApproved it needs no guard
// notice: it is read before a re-hold, when a moved head would otherwise be
// treated as drift. Fails closed on missing data.
func (c *Client) HoldGuardHeadApproval(ctx context.Context, repo string, number int, head string, trusted func(string) bool) (string, bool, error) {
	head = strings.TrimSpace(head)
	if c == nil || c.client == nil || head == "" || trusted == nil {
		return "", false, nil
	}
	owner, name := c.splitRepo(repo)
	var reviews []*gh.PullRequestReview
	opts := &gh.ListOptions{PerPage: 100}
	for {
		page, resp, err := c.client.PullRequests.ListReviews(ctx, owner, name, number, opts)
		if err != nil {
			return "", false, err
		}
		if resp == nil {
			return "", false, nil
		}
		reviews = append(reviews, page...)
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	input := make([]reviewgate.Review, 0, len(reviews))
	for i, rv := range reviews {
		if rv == nil {
			return "", false, nil
		}
		state := reviewgate.NormalizeState(rv.GetState(), false)
		if (state == reviewgate.StateApproved || state == reviewgate.StateChangesRequested || state == reviewgate.StateDismissed) && rv.GetSubmittedAt().IsZero() {
			return "", false, nil
		}
		input = append(input, reviewgate.Review{ID: int64(i), Reviewer: rv.GetUser().GetLogin(), State: rv.GetState(), SubmittedAt: rv.GetSubmittedAt().Time})
	}
	for _, standing := range reviewgate.Standing(input) {
		rv := reviews[standing.ID]
		user := rv.GetUser()
		if standing.State == reviewgate.StateApproved && user != nil && strings.EqualFold(user.GetType(), "User") && !isBotUser(user) && !c.isHiveAccount(user) && trusted(user.GetLogin()) && strings.EqualFold(strings.TrimSpace(rv.GetCommitID()), head) {
			return user.GetLogin(), true, nil
		}
	}
	return "", false, nil
}

// HoldGuardHeadStillHeld rechecks the live head and label immediately before
// release. Label writes are not conditional in the GitHub API.
func (c *Client) HoldGuardHeadStillHeld(ctx context.Context, repo string, number int, head string) (bool, error) {
	if c == nil || c.client == nil || head == "" {
		return false, nil
	}
	owner, name := c.splitRepo(repo)
	pr, _, err := c.client.PullRequests.Get(ctx, owner, name, number)
	if err != nil {
		return false, err
	}
	if pr == nil || pr.GetState() != "open" || pr.GetHead().GetSHA() != head {
		return false, nil
	}
	for _, label := range pr.Labels {
		if strings.EqualFold(label.GetName(), DecisionNeededLabelName()) {
			return true, nil
		}
	}
	return false, nil
}

// HoldGuardLabelEvent reads the latest decision-needed transition. A missing
// event is distinct from an unreadable or ambiguous event history.
func (c *Client) HoldGuardLabelEvent(ctx context.Context, repo string, number int) (int64, bool, bool, error) {
	if c == nil || c.client == nil || strings.TrimSpace(c.appBotLogin) == "" {
		return 0, false, false, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	opts := &gh.ListOptions{PerPage: 100}
	var latest *gh.IssueEvent
	for {
		events, resp, err := c.client.Issues.ListIssueEvents(ctx, owner, name, number, opts)
		if err != nil {
			return 0, false, false, err
		}
		if resp == nil {
			return 0, false, false, fmt.Errorf("missing label event response")
		}
		for _, ev := range events {
			if ev == nil || !strings.EqualFold(ev.GetLabel().GetName(), DecisionNeededLabelName()) || (ev.GetEvent() != "labeled" && ev.GetEvent() != "unlabeled") {
				continue
			}
			if ev.GetID() <= 0 || ev.GetCreatedAt().IsZero() {
				return 0, false, false, fmt.Errorf("incomplete label event")
			}
			if latest == nil || ev.GetCreatedAt().After(latest.GetCreatedAt().Time) {
				latest = ev
			} else if ev.GetCreatedAt().Equal(latest.GetCreatedAt()) {
				return 0, false, false, fmt.Errorf("ambiguous label events")
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	if latest == nil {
		return 0, false, false, nil
	}
	own := strings.EqualFold(latest.GetActor().GetLogin(), c.appBotLogin) && isBotUser(latest.GetActor())
	return latest.GetID(), latest.GetEvent() == "labeled", own, nil
}
