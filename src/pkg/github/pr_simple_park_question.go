package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// SimpleParkQuestionPrefix opens the comment the simple workflow's loop guard
// posts right after it adds needs-human to an item no worker can move
// (dashboard.simpleUnmovedComment). The guard writes no stage label, so this
// comment is how the un-park sweep knows that the hive asked a question.
const SimpleParkQuestionPrefix = "Needs decision: workers could not move this."

// simpleParkAskedAt is when the simple workflow's loop guard asked a person
// about this pull request, or zero when no such question is open. All of these
// must hold:
//
//   - needs-human is on the pull request now;
//   - one of the hive's own accounts added it last;
//   - the hive's question comment is not older than that label.
//
// So a needs-human that a person added, or that the hive added for another
// reason, is not a question `/hive decision` answers here. Only a pull request
// commented on since cutoff is read. An unreadable thread or timeline is an
// error: nothing is recorded and a later pass tries again.
func (c *Client) simpleParkAskedAt(ctx context.Context, owner, repo string, issue *gh.Issue, labels []string, cutoff time.Time) (time.Time, error) {
	if !labelPresent(labels, issueNeedsHumanLabel) || issue.GetComments() == 0 || issue.GetUpdatedAt().Time.Before(cutoff) {
		return time.Time{}, nil
	}
	comments, err := c.unparkComments(ctx, owner, repo, issue, time.Time{})
	if err != nil {
		return time.Time{}, err
	}
	var askedAt time.Time
	for _, cm := range comments {
		if cm == nil || !c.isHiveAccount(cm.GetUser()) || !strings.HasPrefix(strings.TrimSpace(cm.GetBody()), SimpleParkQuestionPrefix) {
			continue
		}
		if at := cm.GetCreatedAt().Time; at.After(askedAt) {
			askedAt = at
		}
	}
	if askedAt.IsZero() {
		return time.Time{}, nil
	}
	events, err := c.unparkLabelEvents(ctx, owner, repo, issue)
	if err != nil {
		return time.Time{}, err
	}
	added, ok := lastLabeledEvent(events, issueNeedsHumanLabel)
	if !ok || !c.isHiveAccount(added.Actor) || added.At.After(askedAt) {
		return time.Time{}, nil
	}
	return askedAt, nil
}
