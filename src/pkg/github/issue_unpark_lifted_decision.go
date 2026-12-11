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
// and the notice invites `/hive decision <your instructions>`. The issue is
// no longer parked, so tryUnparkIssue never read the reply: no answer, no
// audit row, and the decision was lost (hivecommons/hive#23115,
// projectbluefin/media-writer#474). The sweep now answers a `/hive decision`
// on an open issue that is not parked but still carries the hive's notice.
// It records the text as direction for the agent that works the issue,
// applies `approved-direction` as a parked decision does, and replies once.
// No stage fact is submitted: the issue was already un-parked, and a claimed
// issue keeps its stage.

// unparkLiftedDecisionReplyLead opens the reply recording a decision on an
// issue that is no longer parked. Verified close reads it back like the
// un-park leads (isUnparkAcceptedReply).
const unparkLiftedDecisionReplyLead = "Direction recorded from @"

// tryLiftedParkDecision answers `/hive decision` on an issue that is not
// parked but carries the hive's unpark notice. Any other command there is
// left alone, as before. It reads comments only for an issue with comments
// updated inside the command window, and checks the commenter's permission
// only when an unanswered `/hive decision` is among them.
func (c *Client) tryLiftedParkDecision(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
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
	if !c.carriesUnparkNotice(comments) {
		return false, nil
	}
	answered := c.answeredUnparkCommentIDs(comments)
	pending := false
	for _, cm := range comments {
		if cm == nil || answered[cm.GetID()] || cm.GetCreatedAt().Time.Before(cutoff) {
			continue
		}
		if cmd, ok := parseUnparkCommand(cm.GetBody()); ok && cmd.Kind == unparkCommandDecision {
			pending = true
			break
		}
	}
	if !pending {
		return false, nil
	}
	candidate, command, err := c.eligibleUnparkCommand(ctx, owner, repo, comments, answered, cutoff, false, nil, false)
	if err != nil || candidate == nil {
		return false, err
	}
	number := issue.GetNumber()
	actor := safeGetLogin(candidate.GetUser())
	switch {
	case command.Kind == unparkCommandRefusedAIAuthor:
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkAIAuthorRefusal(actor)); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	case command.Kind != unparkCommandDecision:
		return false, nil
	}
	result.Seen++
	labels := issueLabelNames(issue.Labels)
	switch {
	case command.RequestsIssueClose():
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), unparkCloseDecisionReply); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	case command.WaitsForRun():
		return c.recordWaitForRunDecision(ctx, displayRepo, owner, repo, issue, candidate, command, result, audit)
	case command.NoAgentWork():
		return c.recordNoAgentWorkDecision(ctx, displayRepo, owner, repo, number, labels, candidate, command, result)
	}
	if !labelPresent(labels, HumanAckLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{HumanAckLabel}); err != nil { // writeback:solicited follows a maintainer's `/hive decision` command
			return false, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", HumanAckLabel)
	}
	decision := unparkCommandDecisionText(command)
	reply := renderLiftedParkDecisionReply(actor, decision, c.unparkIssueFilterNote(labels, nil))
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
		return false, err
	}
	notifyItemRefresh(owner+"/"+repo, number, false)
	result.Replies++
	if audit != nil {
		audit(IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: decision, CommentURL: candidate.GetHTMLURL()})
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
