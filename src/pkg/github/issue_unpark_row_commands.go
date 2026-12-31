package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// The row-action comment commands (hivecommons/hive#27697): the dashboard's
// row menu offers five verbs — approve, let the hive decide, send back with
// a note, close, hold — and the comment commands are the same set. `/hive
// note <text>` is parsed as `/hive decision <text>` (issue_unpark_command.go),
// so this file carries the other two: `/hive close` and `/hive hold`.

// holdLabelForCommands is the label `/hive hold` applies: the hive's own
// hold label as SetCanonicalHoldLabel recorded it, or the plain `hold` when
// no hive id is configured — the same label the dashboard's Hold button
// writes (CanonicalHiveHoldLabel), so a comment hold and a click hold are
// indistinguishable to every reader.
func (c *Client) holdLabelForCommands() string {
	if label := c.CanonicalHoldLabel(); label != "" {
		return label
	}
	return CanonicalHiveHoldLabel("")
}

// holdIssueByCommand answers `/hive hold [note]`, the row action Hold: the
// hive's own hold label goes on and agents stay off the item until a person
// removes that label. Nothing else changes — parking labels stay exactly as
// they were, so a parked issue stays parked and an actionable one keeps its
// stage; the hold is the override the hive names when it takes an
// engineering decision itself (issue_request_watcher.go) and the way a
// maintainer keeps agents off an item through a decision. A note that states a
// condition the hive can check (`until #N`) makes it a wait the hive ends
// itself instead (issue_hold_until.go).
func (c *Client) holdIssueByCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, mayUnpark bool, result *IssueUnparkSweepResult) (bool, error) {
	number := issue.GetNumber()
	actor := safeGetLogin(candidate.GetUser())
	label := c.holdLabelForCommands()
	self := BlockedRef{Repo: owner + "/" + repo, Number: number}
	until, untilWhy, err := c.holdUntilTargets(ctx, self, issue.IsPullRequest(), parseHoldUntil(self.Repo, command.Decision))
	if err != nil {
		return false, err
	}
	// A failure to pre-create the label is not fatal: adding a missing
	// label creates it, as labelAndCloseSupersededPR relies on.
	if err := c.EnsureIssueLabel(ctx, owner+"/"+repo, label, "8250df", "Hive dashboard hold: agents will not act on this item until an operator removes this label."); err != nil && c.logger != nil {
		c.logger.Warn("unpark: could not ensure the hold label before /hive hold", "repo", displayRepo, "issue", number, "label", label, "error", err)
	}
	if err := c.AddLabels(ctx, owner+"/"+repo, number, []string{label}); err != nil { // writeback:solicited follows a maintainer's `/hive hold` command
		return false, fmt.Errorf("applying `%s` for /hive hold on %s/%s#%d: %w", label, owner, repo, number, err)
	}
	c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
		WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", label)
	if len(until) > 0 {
		err = c.holdIssueUntil(ctx, owner, repo, issue, candidate, label, command.Decision, until, mayUnpark)
	} else {
		err = c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderUnparkHoldReply(actor, label, command.Decision)+holdUntilHint(command.Decision, untilWhy))
	}
	if err != nil {
		return false, err
	}
	notifyItemRefresh(owner+"/"+repo, number, issue.IsPullRequest())
	result.Replies++
	// displayRepo, not owner+"/"+repo: RecordHeldByCommand keys the
	// operator-action ledger by the string the dashboard reads it back with
	// (the row's own repo name), which diverges on an org-shorthand repo.
	result.Held = append(result.Held, IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: command.Decision})
	if c.logger != nil {
		c.logger.Info("item held by maintainer command",
			"repo", displayRepo, "item", number, "actor", actor, "label", label, "note", command.Decision)
	}
	return true, nil
}

// renderUnparkHoldReply records a hold. It names the label applied and says
// what releases it, so the reply is the instruction a person reading the
// item needs.
func renderUnparkHoldReply(actor, label, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Held: @%s put this on hold", actor)
	if note != "" {
		fmt.Fprintf(&b, " - %s", note)
	}
	fmt.Fprintf(&b, ". `%s` is applied and agents stay off this item until a person removes that label. Parking labels and everything else are left exactly as they were; removing `%s` releases it.", label, label)
	return b.String()
}

// tryHoldCommand answers `/hive hold` on an issue that is not parked: the
// hive advertises the command there as the override when it takes an
// engineering decision itself, so it must work wherever the advertisement
// landed. It reads comments only for an issue with comments updated inside
// the command window — the same read tryLiftedParkDecision already makes —
// and checks the commenter's permission only when an unanswered hold is
// among them.
func (c *Client) tryHoldCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, result *IssueUnparkSweepResult) (bool, error) {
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
	acted, err := c.answerPendingHold(ctx, displayRepo, owner, repo, issue, comments, c.answeredUnparkCommentIDs(comments), cutoff, false, false, result)
	if acted {
		result.Seen++
	}
	return acted, err
}

// answerPendingHold applies the hold pendingHoldCommand finds, if any. Every
// path of the sweep runs it before it reads the newest command. mayUnpark: a
// hold with a checkable condition also answers a parked issue's question; false
// where the park labels are the repository's own.
func (c *Client) answerPendingHold(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, comments []*gh.IssueComment, answered map[int64]bool, cutoff time.Time, allowTriage, mayUnpark bool, result *IssueUnparkSweepResult) (bool, error) {
	candidate, command, err := c.pendingHoldCommand(ctx, owner, repo, comments, answered, cutoff, allowTriage)
	if err != nil || candidate == nil {
		return false, err
	}
	if command.Kind == unparkCommandRefusedAIAuthor {
		return c.refuseUnparkAIAuthor(ctx, displayRepo, owner, repo, issue.GetNumber(), candidate, result)
	}
	return c.holdIssueByCommand(ctx, displayRepo, owner, repo, issue, candidate, command, mayUnpark, result)
}

// pendingHoldCommand returns the newest unanswered `/hive hold` from someone
// allowed to give one, under eligibleUnparkCommand's checks but whatever
// other commands surround it: a stop command must not be lost because a
// newer command was read, or answered, first. Only a newer hold that was
// applied supersedes it, so a hold a person has since released is not put
// back by an older duplicate. Each commenter's permission is looked up once,
// so repeated holds from someone without access cannot use up the limit.
func (c *Client) pendingHoldCommand(ctx context.Context, owner, repo string, comments []*gh.IssueComment, answered map[int64]bool, cutoff time.Time, allowTriage bool) (*gh.IssueComment, unparkCommand, error) {
	denied := map[string]bool{}
	for i := len(comments) - 1; i >= 0 && len(denied) < unparkCandidateLimit; i-- {
		cm := comments[i]
		if cm == nil {
			continue
		}
		cmd, ok := parseUnparkCommand(cm.GetBody())
		if !ok || cmd.Kind != unparkCommandHold {
			continue
		}
		human := c.isHumanAuthor(cm.GetUser())
		if answered[cm.GetID()] {
			if human {
				break
			}
			continue
		}
		created := cm.GetCreatedAt().Time
		if created.Before(cutoff) || cm.GetUpdatedAt().Time.After(created) {
			continue
		}
		if !human {
			if c.isAIAuthorUser(cm.GetUser()) {
				return cm, unparkCommand{Kind: unparkCommandRefusedAIAuthor}, nil
			}
			continue
		}
		login := strings.ToLower(safeGetLogin(cm.GetUser()))
		if isHiveSelfDecisionComment(cm.GetBody()) || denied[login] {
			continue
		}
		allowed, err := c.commenterMayUnpark(ctx, owner, repo, login, allowTriage)
		if err != nil {
			return nil, unparkCommand{}, err
		}
		if !allowed {
			denied[login] = true
			continue
		}
		return cm, cmd, nil
	}
	return nil, unparkCommand{}, nil
}

// closePRByCommand answers `/hive close [note]` on a pull request the
// un-park sweep reads, the row action Close: the pull request closes and
// the stage engine strips its stage labels, exactly as a superseded close
// does. It stands on the merger trust every other PR command needs.
func (c *Client) closePRByCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, opts IssueUnparkSweepOptions, result *IssueUnparkSweepResult) (bool, error) {
	number := issue.GetNumber()
	actor := safeGetLogin(candidate.GetUser())
	closed := "closed"
	if _, _, err := c.client.Issues.Edit(ctx, owner, repo, number, &gh.IssueRequest{State: &closed}); err != nil { // writeback:solicited follows a maintainer's `/hive close` command
		return false, fmt.Errorf("closing %s/%s#%d with `/hive close`: %w", owner, repo, number, err)
	}
	if err := c.StageFacts().Closed(ctx, c.IssueStageRef(owner+"/"+repo, number)); err != nil {
		if c.logger != nil {
			c.logger.Warn("unpark: stage labels not cleared after /hive close", "repo", displayRepo, "pr", number, "error", err)
		}
	}
	note := strings.TrimSpace(command.Decision)
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), renderPRClosedByCommandReply(actor, note)); err != nil {
		return false, err
	}
	notifyItemRefresh(owner+"/"+repo, number, true)
	// Command names the command the sweep answered, as the issue-side close
	// does, so the un-parked hook counts this close as that person's
	// decision in the adjudicator's track record (hivecommons/hive#28820).
	event := IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: note, CommentURL: candidate.GetHTMLURL(), Command: string(command.Kind)}
	result.Closed = append(result.Closed, event)
	if opts.ClosedAudit != nil {
		opts.ClosedAudit(event)
	}
	if c.logger != nil {
		c.logger.Info("pull request closed by maintainer command", "repo", displayRepo, "pr", number, "actor", actor, "note", note)
	}
	return true, nil
}

// renderPRClosedByCommandReply records a `/hive close` on a pull request.
func renderPRClosedByCommandReply(actor, note string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Closed: @%s closed this pull request with `/hive close`", actor)
	if note != "" {
		fmt.Fprintf(&b, " - %s", note)
	}
	b.WriteString(". The branch stays as it is; anyone with write access can reopen it or push to it again.")
	return b.String()
}
