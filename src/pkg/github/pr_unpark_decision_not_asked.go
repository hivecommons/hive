package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/authorkind"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// This file is the not-asked branch of the PR decision path
// (tryUnparkPullRequest): what SweepIssueUnparkCommands does with a
// `/hive decision` on a PR it reads no decision question on (not at
// stage/085-needs-decision or stage/070-fixing, and no review verdict asking
// a person about its head). It lives apart from pr_unpark_decision.go so
// neither file grows past its file-size ratchet baseline.

// replyOrRoutePRDecisionNotAsked reads the newest `/hive decision` on a PR
// the sweep reads no question on, and says whether the sweep should hand it
// to the decision path anyway. A decision carrying a direction
// (prDecisionChangesRequested) is work to hand out
// (hivecommons/hive#29138): it returns true, and the caller falls through to
// tryUnparkPullRequest, which records it against the live head and routes it
// by the normal rework and takeover rules. Anything else (an approval with
// no question to answer, or no command at all) gets the one reply saying the
// hive is not asking (postPRDecisionNotAskedReply), and it returns false.
// Read only for a PR commented on lately, as the approve reply is.
func (c *Client) replyOrRoutePRDecisionNotAsked(ctx context.Context, displayRepo, owner, repoName string, issue *gh.Issue, cutoff time.Time, opts IssueUnparkSweepOptions, result *IssueUnparkSweepResult) bool {
	if issue.GetComments() == 0 || issue.GetUpdatedAt().Time.Before(cutoff) {
		return false
	}
	cm, cmd, found, err := c.newestUnansweredPRDecision(ctx, owner, repoName, issue, cutoff, opts)
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("unpark sweep skipped PR decision reply", "repo", displayRepo, "pr", issue.GetNumber(), "error", err)
		}
		result.Skipped++
		return false
	}
	if !found {
		return false
	}
	if prDecisionModeFor(cmd) == prDecisionChangesRequested {
		return true
	}
	replied, err := c.postPRDecisionNotAskedReply(ctx, owner, repoName, issue, cm, opts)
	if replied || err != nil {
		c.forgetUnparkRead(ctx, owner, repoName, issue.GetNumber())
	}
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("unpark sweep skipped PR decision reply", "repo", displayRepo, "pr", issue.GetNumber(), "error", err)
		}
		result.Skipped++
	} else if replied {
		result.Replies++
	}
	return false
}

// newestUnansweredPRDecision is the newest `/hive decision` comment (what
// `/hive note` parses as) on a PR the sweep reads no question on, held to
// the decision path's bar: a person other than the hive (isHumanAuthor)
// with write access or above on the repository and the merger trust
// (opts.TrustedMerger), recent and unedited, not already answered and not
// already recorded from this comment (the reply that acknowledged it failed
// to post, or it was routed another way). found is false when there is no
// such command; an error means the comments or the commenter's permission
// could not be read. Only `/hive decision` comments cost a permission
// lookup.
func (c *Client) newestUnansweredPRDecision(ctx context.Context, owner, repo string, issue *gh.Issue, cutoff time.Time, opts IssueUnparkSweepOptions) (*gh.IssueComment, unparkCommand, bool, error) {
	if opts.TrustedMerger == nil {
		return nil, unparkCommand{}, false, nil
	}
	comments, err := c.unparkComments(ctx, owner, repo, issue, cutoff)
	if err != nil {
		return nil, unparkCommand{}, false, err
	}
	answered := c.answeredUnparkCommentIDs(comments)
	checked := 0
	for i := len(comments) - 1; i >= 0 && checked < unparkCandidateLimit; i-- {
		cm := comments[i]
		if cm == nil || cm.GetID() <= 0 {
			continue
		}
		if answered[cm.GetID()] {
			if isUnparkWatermarkCommand(cm.GetBody()) {
				return nil, unparkCommand{}, false, nil
			}
			continue
		}
		created := cm.GetCreatedAt().Time
		if created.Before(cutoff) || cm.GetUpdatedAt().Time.After(created) {
			continue
		}
		cmd, ok := parseUnparkCommand(cm.GetBody())
		if !ok || cmd.Kind != unparkCommandDecision || !c.isHumanAuthor(cm.GetUser()) || isHiveSelfDecisionComment(cm.GetBody()) {
			continue
		}
		if prDecisionCommentRecorded(opts.HumanChangeRequests, owner+"/"+repo, issue.GetNumber(), cm.GetID()) {
			// Recorded already (the reply that acknowledged it failed to
			// post, or it was routed another way): "nothing was recorded"
			// would contradict the record, and a direction taken again
			// would repeat work the record already queued.
			continue
		}
		checked++
		actor := safeGetLogin(cm.GetUser())
		if !opts.TrustedMerger(actor) {
			continue
		}
		allowed, err := c.commenterMayUnpark(ctx, owner, repo, actor, false)
		if err != nil {
			return nil, unparkCommand{}, false, err
		}
		if !allowed {
			continue
		}
		return cm, cmd, true, nil
	}
	return nil, unparkCommand{}, false, nil
}

// postPRDecisionNotAskedReply posts the one reply a `/hive decision` gets on
// a PR the hive is not asking about when its text is not a direction for the
// fix lane (an approval, hivecommons/hive#13041): nothing is recorded, and
// the maintainer learns why and what works on the PR as it stands, instead
// of being dropped in silence.
func (c *Client) postPRDecisionNotAskedReply(ctx context.Context, owner, repo string, issue *gh.Issue, cm *gh.IssueComment, opts IssueUnparkSweepOptions) (bool, error) {
	labels := issueLabelNames(issue.Labels)
	stage := ""
	for _, l := range labels {
		if stagelabels.IsStageLabel(strings.TrimSpace(l)) {
			stage = strings.TrimSpace(l)
			break
		}
	}
	selfAuthored := c.isHiveAccount(issue.GetUser()) || labelPresent(labels, authorkind.Hive.Label())
	reply := renderPRDecisionNotAskedReply(stage, selfAuthored, labelPresent(labels, stagelabels.AdoptedByHive.Label()), opts.PRDecisionAsked != nil)
	if err := c.postUnparkReply(ctx, owner, repo, issue.GetNumber(), cm.GetID(), reply); err != nil {
		return false, err
	}
	return true, nil
}

// prDecisionCommentRecorded reports whether store holds a decision recorded
// from the comment with id on repo#number, whatever head it was for. A
// store that cannot look one up answers false.
func prDecisionCommentRecorded(store review.HumanChangeRequestStore, repo string, number int, id int64) bool {
	lookup, ok := store.(interface {
		Lookup(repo string, number int, source string, sourceID int64) (review.HumanChangeRequest, bool)
	})
	if !ok || lookup == nil {
		return false
	}
	_, found := lookup.Lookup(repo, number, review.HumanChangeRequestSourceDecision, id)
	return found
}

// renderPRDecisionNotAskedReply is postPRDecisionNotAskedReply's reply:
// nothing was recorded, when `/hive decision` is read, and the levers that
// work on the PR as it stands, in the help reply's words
// (renderPRHelpReplyFor).
// stage is the PR's stage label, "" when it has none. verdictAsks is
// whether the sweep reads review verdicts at all (a reviewer is configured,
// opts.PRDecisionAsked); without one only the stage labels admit a decision.
func renderPRDecisionNotAskedReply(stage string, selfAuthored, adoptedInPlace, verdictAsks bool) string {
	var b strings.Builder
	b.WriteString("Nothing was recorded: the hive is not asking a decision on this PR's current head")
	if stage = strings.TrimSpace(stage); stage != "" {
		fmt.Fprintf(&b, " (it is at `%s`)", stage)
	}
	fmt.Fprintf(&b, ", so this approval has no question to answer. An approval is read on a PR at `%s` or `%s`", PRNeedsDecisionStageLabel, stagelabels.Fixing.Label())
	if verdictAsks {
		b.WriteString(", or while the review swarm's verdict on the head asks a person to decide")
	}
	b.WriteString("; post it again then. A direction (`/hive note <what to change>`) is work the hive takes on any open pull request. What works now:\n\n")
	b.WriteString(renderPRApproveLever(""))
	switch {
	case selfAuthored:
		b.WriteString("- Leave a **changes requested** review and the hive pushes the fix to this PR.\n")
	case adoptedInPlace:
		b.WriteString("- The hive adopted this PR in place and is working its branch: the review swarm reviews each head it pushes, and if a head needs a person the hive asks here.\n")
	default:
		b.WriteString(prChangesRequestedLeverNotHiveAuthored)
	}
	fmt.Fprintf(&b, "\nSee <%s>.", maintainerCommandsDocURL)
	return b.String()
}
