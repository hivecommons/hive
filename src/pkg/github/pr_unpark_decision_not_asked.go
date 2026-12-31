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

// takePRNoteOrReplyNotAsked handles a PR the hive is asking nothing on. It
// reports whether a trusted maintainer's `/hive note` waits there for
// tryUnparkPullRequest to record (hivecommons/hive#29138); any other
// `/hive decision` gets the reply of replyPRDecisionNotAsked. Comments are
// read only for a PR updated since cutoff.
func (c *Client) takePRNoteOrReplyNotAsked(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, opts IssueUnparkSweepOptions, result *IssueUnparkSweepResult) bool {
	if issue.GetComments() == 0 || issue.GetUpdatedAt().Time.Before(cutoff) {
		return false
	}
	replied, note, err := c.replyPRDecisionNotAsked(ctx, owner, repo, issue, cutoff, opts)
	if replied || err != nil {
		c.forgetUnparkRead(ctx, owner, repo, issue.GetNumber())
	}
	if err != nil {
		if c.logger != nil {
			c.logger.Warn("unpark sweep skipped PR decision reply", "repo", displayRepo, "pr", issue.GetNumber(), "error", err)
		}
		result.Skipped++
		return false
	}
	if replied {
		result.Replies++
	}
	return note
}

// isPRSendBackNote reports whether body, parsed as cmd, is a `/hive note`
// that asks for a change. A note that reads as an approval is not one: an
// approval answers a question, so it is taken only where one is open.
func isPRSendBackNote(body string, cmd unparkCommand) bool {
	fields := strings.Fields(firstNonEmptyLine(body))
	return cmd.Kind == unparkCommandDecision && len(fields) > 1 && strings.EqualFold(fields[1], string(unparkCommandNote)) &&
		prDecisionModeFor(cmd) == prDecisionChangesRequested
}

// renderPRNoteToAuthorReply is the reply for a `/hive note` recorded on a PR
// neither the hive nor a known clanker opened: it goes back to its author.
func renderPRNoteToAuthorReply(actor, head, author, note string) string {
	who := "its author"
	if a := strings.TrimPrefix(strings.TrimSpace(author), "@"); a != "" {
		who = "@" + a
	}
	return fmt.Sprintf("%s\nDirection recorded by @%s for %s. The hive treats it as a *changes requested* review on that head: the PR goes back to %s with the instruction below verbatim, and the usual rework and takeover rules apply from there. When a new head is pushed the review swarm re-reviews it.\n\n> %s",
		prDecisionHeadMarkerLine(head, prDecisionChangesRequested), actor, prHeadRef(head), who, strings.ReplaceAll(strings.TrimSpace(note), "\n", "\n> "))
}

// replyPRDecisionNotAsked answers a `/hive decision` on a PR the sweep reads
// none on: not at 085 or 070, and no review verdict asks a person about its
// head (prOpenDecisionQuestion). A `/hive note` that asks for a change needs
// no question: note is then true and tryUnparkPullRequest records it. For the
// rest nothing is recorded; the newest unanswered
// command gets one reply saying the hive is not asking and naming what works
// on the PR as it stands, instead of being dropped in silence. The bar is
// the decision path's: a person other than the hive (isHumanAuthor) with
// write access or above on the repository and the merger trust
// (opts.TrustedMerger). Anyone else, a bot, an edited or older comment, or
// a command an answered one supersedes gets no reply, as before. Only
// `/hive decision` comments cost a permission lookup.
func (c *Client) replyPRDecisionNotAsked(ctx context.Context, owner, repo string, issue *gh.Issue, cutoff time.Time, opts IssueUnparkSweepOptions) (replied, note bool, err error) {
	if opts.TrustedMerger == nil {
		return false, false, nil
	}
	comments, err := c.unparkComments(ctx, owner, repo, issue, cutoff)
	if err != nil {
		return false, false, err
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
				return false, false, nil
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
			// would contradict the record.
			continue
		}
		checked++
		actor := safeGetLogin(cm.GetUser())
		if !opts.TrustedMerger(actor) {
			continue
		}
		allowed, err := c.commenterMayUnpark(ctx, owner, repo, actor, false)
		if err != nil {
			return false, false, err
		}
		if !allowed {
			continue
		}
		if opts.HumanChangeRequests != nil && isPRSendBackNote(cm.GetBody(), cmd) {
			return false, true, nil
		}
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
			return false, false, err
		}
		return true, false, nil
	}
	return false, false, nil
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

// renderPRDecisionNotAskedReply is replyPRDecisionNotAsked's reply: nothing
// was recorded, when `/hive decision` is read, and the levers that work on
// the PR as it stands, in the help reply's words (renderPRHelpReplyFor).
// stage is the PR's stage label, "" when it has none. verdictAsks is
// whether the sweep reads review verdicts at all (a reviewer is configured,
// opts.PRDecisionAsked); without one only the stage labels admit a decision.
func renderPRDecisionNotAskedReply(stage string, selfAuthored, adoptedInPlace, verdictAsks bool) string {
	var b strings.Builder
	b.WriteString("Nothing was recorded: the hive is not asking a decision on this PR's current head")
	if stage = strings.TrimSpace(stage); stage != "" {
		fmt.Fprintf(&b, " (it is at `%s`)", stage)
	}
	fmt.Fprintf(&b, ", so `/hive decision` has no question to answer. It is read on a PR at `%s` or `%s`", PRNeedsDecisionStageLabel, stagelabels.Fixing.Label())
	if verdictAsks {
		b.WriteString(", or while the review swarm's verdict on the head asks a person to decide")
	}
	b.WriteString("; post it again then. What works now:\n\n")
	b.WriteString(renderPRApproveLever(""))
	switch {
	case selfAuthored:
		b.WriteString("- Leave a **changes requested** review, or reply `/hive note <what to change>`, and the hive pushes the fix to this PR.\n")
	case adoptedInPlace:
		b.WriteString("- The hive adopted this PR in place and is working its branch: the review swarm reviews each head it pushes, and if a head needs a person the hive asks here. Reply `/hive note <what to change>` to give its fixer an instruction.\n")
	default:
		b.WriteString(prChangesRequestedLeverNotHiveAuthored)
	}
	fmt.Fprintf(&b, "\nSee <%s>.", maintainerCommandsDocURL)
	return b.String()
}
