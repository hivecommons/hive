package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// IssueEvent is one entry of an issue's timeline, reduced to the fields the
// claim escalation and verify-once gates (#10527) read to decide whether
// anything moved.
type IssueEvent struct {
	// Event is GitHub's timeline event name: "labeled", "cross-referenced",
	// "referenced", "assigned", "closed", ...
	Event string
	// At is when the event happened.
	At time.Time
	// Label is the label name on labeled / unlabeled events.
	Label string
	// SourcePR is the referencing pull request's number on a cross-referenced
	// event whose source is a pull request; 0 otherwise.
	SourcePR int
	// SourceRepo is the referencing pull request's lowercased "owner/name"
	// when GitHub reported it; empty otherwise.
	SourceRepo string
	// SourceIssue is the referencing issue's number on a cross-referenced
	// event whose source is an issue and not a pull request; 0 otherwise.
	SourceIssue int
	// SourceOpen reports that the referencing pull request or issue was open
	// when the timeline was read (GitHub embeds its current state), and
	// SourceAuthor is the login that opened it.
	SourceOpen   bool
	SourceAuthor string
	// CommitID is the referencing commit on a referenced event.
	CommitID string
	// Actor is the login that caused the event (the commenter on a
	// "commented" event); empty when GitHub names none.
	Actor string
	// ActorIsBot reports that Actor is a bot or GitHub App account, so the
	// verify-once gate (#10527) can tell the hive's own comments from a
	// reporter or maintainer acting.
	ActorIsBot bool
	// Body is the comment text on a "commented" event.
	Body string
}

// IssueTimelineSince returns the issue's timeline events that happened after
// since, oldest first. Events without a timestamp (commits and reviews on a
// pull request's timeline) are skipped.
func (c *Client) IssueTimelineSince(ctx context.Context, repo string, number int, since time.Time) ([]IssueEvent, error) {
	if c == nil {
		return nil, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	return collectPages(
		func(opts *gh.ListOptions) ([]*gh.Timeline, *gh.Response, error) {
			return c.client.Issues.ListIssueTimeline(ctx, owner, repoName, number, opts)
		},
		func(t *gh.Timeline) (IssueEvent, bool) { return issueEventFrom(t, since) },
	)
}

func issueEventFrom(t *gh.Timeline, since time.Time) (IssueEvent, bool) {
	if t == nil || t.CreatedAt == nil || !t.CreatedAt.After(since) {
		return IssueEvent{}, false
	}
	ev := IssueEvent{Event: t.GetEvent(), At: t.CreatedAt.Time, CommitID: t.GetCommitID(), Body: t.GetBody()}
	if t.Label != nil {
		ev.Label = t.Label.GetName()
	}
	if src := t.GetSource(); src != nil && src.Issue != nil {
		if src.Issue.IsPullRequest() {
			ev.SourcePR = src.Issue.GetNumber()
			ev.SourceRepo = strings.ToLower(src.Issue.GetRepository().GetFullName())
		} else {
			ev.SourceIssue = src.Issue.GetNumber()
		}
		ev.SourceOpen = strings.EqualFold(src.Issue.GetState(), "open")
		ev.SourceAuthor = src.Issue.GetUser().GetLogin()
	}
	actor := t.GetActor()
	if actor == nil {
		actor = t.GetUser()
	}
	if actor != nil {
		ev.Actor = actor.GetLogin()
		ev.ActorIsBot = strings.EqualFold(actor.GetType(), "Bot") || strings.HasSuffix(strings.ToLower(ev.Actor), "[bot]")
	}
	return ev, true
}
