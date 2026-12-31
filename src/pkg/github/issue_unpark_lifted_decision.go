package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// A park the hive lifts itself (the blocked sweep's unblock once the PR the
// issue waited on merges) leaves the "What to reply" notice on the issue,
// and the notice invites `/hive note <your instructions>` (parsed as
// `/hive decision <your instructions>`). The issue is
// no longer parked, so tryUnparkIssue never read the reply: no answer, no
// audit row, and the decision was lost (hivecommons/hive#23115,
// projectbluefin/media-writer#474). The sweep now answers a `/hive decision`
// on an open issue that is not parked but still carries the hive's notice.
// It records the text as direction for the agent that works the issue,
// applies `approved-direction` as a parked decision does, and replies once.
// No stage fact is submitted: the issue was already un-parked, and a claimed
// issue keeps its stage.

// tryNotParkedIssueCommand answers the commands an issue that is not parked
// still takes: `/hive hold` first, wherever the hive advertises it as the
// owner's override (hivecommons/hive#27697), `/hive wait-for-run` on a
// self-closing workflow issue (hivecommons/hive#22381), then, off
// label-driven repos, `/hive decision` where the hive lifted the park and
// left its notice. Any other command there is left alone, as before.
func (c *Client) tryNotParkedIssueCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, labelDriven bool, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	if acted, err := c.tryHoldCommand(ctx, displayRepo, owner, repo, issue, cutoff, result); acted || err != nil {
		return acted, err
	}
	if acted, err := c.tryWaitForRunCommand(ctx, displayRepo, owner, repo, issue, cutoff, result); acted || err != nil {
		return acted, err
	}
	if acted, err := c.tryRFCApproval(ctx, displayRepo, owner, repo, issue, cutoff, result, audit); acted || err != nil {
		return acted, err
	}
	if labelDriven {
		return false, nil
	}
	return c.tryLiftedParkDecision(ctx, displayRepo, owner, repo, issue, cutoff, result, audit)
}

// tryLiftedParkDecision answers `/hive decision` on an issue that is not
// parked but carries the hive's unpark notice. The decision takes the parked
// path's dispatch (answerDecisionVerb); only plain direction differs, since
// there is no park label to clear (recordLiftedParkDecision). Any other
// command there is left alone, as before.
//
// Option 2 of hivecommons/hive#23115 asked for this on unclaimed issues only.
// There is deliberately no claim check: the notice invited the decision
// whoever holds the issue, silence on a claimed issue is the same bug, and
// the answer moves neither the stage nor the claim.
func (c *Client) tryLiftedParkDecision(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	candidate, command, err := c.liftedParkDecisionCandidate(ctx, owner, repo, issue, cutoff)
	if err != nil || candidate == nil {
		return false, err
	}
	if command.Kind == unparkCommandRefusedAIAuthor {
		return c.refuseUnparkAIAuthor(ctx, displayRepo, owner, repo, issue.GetNumber(), candidate, result)
	}
	if command.Kind != unparkCommandDecision {
		return false, nil
	}
	result.Seen++
	if handled, acted, err := c.answerDecisionVerb(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit); handled {
		return acted, err
	}
	return c.recordLiftedParkDecision(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit)
}

// liftedParkDecisionCandidate returns the newest eligible command on an issue
// that carries the hive's unpark notice. It reads comments only for an issue
// with comments updated inside the command window, and checks the
// commenter's permission only when an unanswered `/hive decision` is among
// them.
func (c *Client) liftedParkDecisionCandidate(ctx context.Context, owner, repo string, issue *gh.Issue, cutoff time.Time) (*gh.IssueComment, unparkCommand, error) {
	if issue.GetComments() <= 0 {
		return nil, unparkCommand{}, nil
	}
	if updated := issue.GetUpdatedAt().Time; !updated.IsZero() && updated.Before(cutoff) {
		return nil, unparkCommand{}, nil
	}
	comments, err := c.unparkComments(ctx, owner, repo, issue, time.Time{})
	if err != nil || !c.carriesUnparkNotice(comments) {
		return nil, unparkCommand{}, err
	}
	answered := c.answeredUnparkCommentIDs(comments)
	isDecision := func(cmd unparkCommand) bool { return cmd.Kind == unparkCommandDecision }
	if !hasPendingUnparkCommand(comments, answered, cutoff, isDecision) {
		return nil, unparkCommand{}, nil
	}
	return c.eligibleUnparkCommand(ctx, owner, repo, comments, answered, cutoff, false, nil, false)
}

// recordLiftedParkDecision records direction on an issue that is no longer
// parked: `approved-direction`, one reply and the un-park audit row, as a
// parked decision gets. No park label comes off and no stage fact is
// submitted, so a claimed or in-progress issue keeps its stage.
func (c *Client) recordLiftedParkDecision(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	labels := issueLabelNames(issue.Labels)
	if !labelPresent(labels, HumanAckLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil { // writeback:solicited follows a maintainer's `/hive decision` command
			return false, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	}
	actor := safeGetLogin(candidate.GetUser())
	decision := unparkCommandDecisionText(command)
	reply := renderLiftedParkDecisionReply(actor, decision, c.unparkIssueFilterNote(labels, nil))
	if err := c.postIssueDecisionReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
		return false, err
	}
	notifyItemRefresh(owner+"/"+repo, number, false)
	result.Replies++
	if audit != nil {
		audit(IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: decision, CommentURL: candidate.GetHTMLURL(), Command: string(command.Kind)})
	}
	if c.logger != nil {
		c.logger.Info("decision recorded on an issue no longer parked",
			"repo", displayRepo, "issue", number, "actor", actor, "decision", decision)
	}
	return true, nil
}

// carriesUnparkNotice reports whether the hive posted its unpark notice on
// the issue: the "What to reply" menu, or the self-clearing wait's rewrite
// of it.
func (c *Client) carriesUnparkNotice(comments []*gh.IssueComment) bool {
	for _, cm := range comments {
		if cm != nil && c.isHiveAccount(cm.GetUser()) && strings.Contains(cm.GetBody(), unparkNoticeMarker) {
			return true
		}
	}
	return false
}

// renderLiftedParkDecisionReply records a decision on an issue that is no
// longer parked. It carries unparkAcceptedMarker, as the parked reply does,
// so the menu reads the decision as answered.
func renderLiftedParkDecisionReply(actor, decision, filterNote string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n"+unparkLiftedDecisionReplyLead+"%s. Decision: %s\n\n", unparkAcceptedMarker, actor, decision)
	fmt.Fprintf(&b, "This issue is no longer parked, so no parking label came off. `%s` is applied and the agent that works this issue follows this direction; any `hold` label is left exactly as it was.", HumanAckLabel)
	if filterNote != "" {
		b.WriteString("\n\n" + filterNote)
	}
	return b.String()
}
