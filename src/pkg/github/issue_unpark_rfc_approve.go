package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// An RFC or proposal at stage/018-open-for-discussion is never parked, so the
// un-park sweep skipped it and a maintainer's `/hive approve` got no reply
// and no `approved-direction` (hivecommons/hive#24121). The Spek RFC release
// sweep reads `approved-direction` as the recorded decision, so the RFC was
// never released. The sweep now answers `/hive approve` and `/hive decision`
// on an open issue that is open for discussion: it applies
// `approved-direction`, replies once and leaves the stage to the engine.

// tryRFCApproval records an eligible maintainer's `/hive approve` or
// `/hive decision` on an open-for-discussion issue that carries no
// `approved-direction` yet. A commenter without write access gets nothing, as
// on a parked issue.
func (c *Client) tryRFCApproval(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	labels := issueLabelNames(issue.Labels)
	if issueDiscussionSignal(labels, issue.GetTitle()) == "" {
		return false, nil
	}
	if issue.GetComments() <= 0 {
		return false, nil
	}
	if updated := issue.GetUpdatedAt().Time; !updated.IsZero() && updated.Before(cutoff) {
		return false, nil
	}
	comments, err := c.unparkComments(ctx, owner, repo, issue, time.Time{})
	if err != nil {
		return false, err
	}
	answered := c.answeredUnparkCommentIDs(comments)
	isApproval := func(cmd unparkCommand) bool {
		return cmd.Kind == unparkCommandApprove || cmd.Kind == unparkCommandDecision
	}
	if !hasPendingUnparkCommand(comments, answered, cutoff, isApproval) {
		return false, nil
	}
	candidate, command, err := c.eligibleUnparkCommand(ctx, owner, repo, comments, answered, cutoff, false, nil, false)
	if err != nil || candidate == nil {
		return false, err
	}
	if command.Kind == unparkCommandRefusedAIAuthor {
		return c.refuseUnparkAIAuthor(ctx, displayRepo, owner, repo, issue.GetNumber(), candidate, result)
	}
	if !isApproval(command) {
		return false, nil
	}
	result.Seen++
	if command.Kind == unparkCommandDecision {
		if handled, acted, err := c.answerDecisionVerb(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit); handled {
			return acted, err
		}
	}
	return c.recordRFCApproval(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit)
}

// recordRFCApproval applies `approved-direction` and posts one reply. No stage
// fact is submitted: the stage engine moves the issue off 018 itself.
func (c *Client) recordRFCApproval(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil { // writeback:solicited follows a maintainer's `/hive approve` command
		return false, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
	}
	c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
		WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	actor := safeGetLogin(candidate.GetUser())
	decision := command.DecisionText()
	if decision == "" {
		decision = "approve"
	}
	if err := c.postIssueDecisionReply(ctx, owner, repo, number, candidate.GetID(), renderRFCApprovalReply(actor, decision)); err != nil {
		return false, err
	}
	notifyItemRefresh(owner+"/"+repo, number, false)
	result.Replies++
	if audit != nil {
		audit(IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: decision, CommentURL: candidate.GetHTMLURL()})
	}
	if c.logger != nil {
		c.logger.Info("RFC approved while open for discussion",
			"repo", displayRepo, "issue", number, "actor", actor)
	}
	return true, nil
}

// renderRFCApprovalReply carries unparkAcceptedMarker, as the other accepted
// replies do, so the menu reads the command as answered.
func renderRFCApprovalReply(actor, decision string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n"+unparkRFCApprovalReplyLead+"%s. Decision: %s\n\n", unparkAcceptedMarker, actor, decision)
	fmt.Fprintf(&b, "This issue is open for discussion, so no parking label came off. `%s` is applied: a Spek RFC is released by the next release sweep, and the stage follows from the label.", HumanAckLabel)
	return b.String()
}
