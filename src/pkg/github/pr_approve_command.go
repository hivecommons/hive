package github

import (
	"context"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// replyPRApproveCommand answers at most one unanswered `/hive approve` per PR
// per pass. The merge engine explains eligibility without authorizing a merge,
// and this reply never touches a label. A command that lifts needs-human
// (approveLiftsNeedsHuman) is left unanswered here, because the reply marks it
// as answered and tryUnparkPullRequest would then never act on it. Replies
// share the issue command's durable, author-checked ID marker. Only comments
// updated since the cutoff are read: a command older than that is ignored
// anyway, and Hive's reply is always newer than the command it answers, so the
// dedup markers stay visible.
func (c *Client) replyPRApproveCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, opts IssueUnparkSweepOptions) (bool, error) {
	comments, err := c.unparkComments(ctx, owner, repo, issue, cutoff)
	if err != nil {
		return false, err
	}
	answered := c.answeredUnparkCommentIDs(comments)
	for _, cm := range comments {
		if cm == nil || cm.GetID() <= 0 || answered[cm.GetID()] || strings.EqualFold(cm.GetUser().GetLogin(), c.AppBotLogin()) || cm.GetCreatedAt().Time.Before(cutoff) || !IsReviewHoldReleaseCommand(cm.GetBody()) {
			continue
		}
		lifts, err := c.approveLiftsNeedsHuman(ctx, owner, repo, issue, cm, opts)
		if err != nil {
			return false, err
		}
		if lifts {
			return false, nil
		}
		body, err := opts.PRApproveReply(ctx, displayRepo, issue.GetNumber(), cm)
		if err != nil {
			return false, err
		}
		if body == "" {
			continue
		}
		if err := c.postUnparkReply(ctx, owner, repo, issue.GetNumber(), cm.GetID(), body); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// approveLiftsNeedsHuman reports whether cm is a `/hive approve` that
// tryUnparkPullRequest answers by lifting needs-human
// (releaseHiveNeedsHumanOnPR). It asks what that path asks: a trusted merger
// who may answer in this repository, an unedited command on the first line,
// and a hive-authored PR at 085 or 070 that wears needs-human. The permission
// is read last, so any other command costs no extra request.
func (c *Client) approveLiftsNeedsHuman(ctx context.Context, owner, repo string, issue *gh.Issue, cm *gh.IssueComment, opts IssueUnparkSweepOptions) (bool, error) {
	login := safeGetLogin(cm.GetUser())
	if opts.TrustedMerger == nil || !opts.TrustedMerger(login) || !c.isHumanAuthor(cm.GetUser()) || cm.GetUpdatedAt().Time.After(cm.GetCreatedAt().Time) {
		return false, nil
	}
	if command, ok := parseUnparkCommand(cm.GetBody()); !ok || command.Kind != unparkCommandApprove {
		return false, nil
	}
	labels := issueLabelNames(issue.Labels)
	parked := labelPresent(labels, PRNeedsDecisionStageLabel) || labelPresent(labels, stagelabels.Fixing.Label())
	selfAuthored := c.isHiveAccount(issue.GetUser()) || labelPresent(labels, authorkind.Hive.Label())
	if !parked || !selfAuthored || !c.hasNeedsHumanLabel(labels) {
		return false, nil
	}
	return c.commenterMayUnpark(ctx, owner, repo, login, false)
}
