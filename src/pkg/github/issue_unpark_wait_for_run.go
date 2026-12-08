package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/stageengine"
)

// A self-closing workflow issue (gfi.ClosesOnNextRun) can also wait on its
// workflow's next run with no fix merged at all: the owner decides to leave
// it until a later scheduled run passes and the workflow closes it, for
// example when the failing finding cannot be amended and only ages out of
// the workflow's window (hivecommons/hive#22381, Danathar/zfs-aurora-complex#414).
// The owner records that decision with `/hive wait-for-run [why]` (or
// `/hive decision wait-for-run [why]`); the hive's reply carries
// ClosesOnNextRunWaitMarker, and the issue enumerator reads that reply back
// (Issue.WaitForRunDecidedAt) so the issue is withheld exactly like the
// merged-fix wait: off the agent and contributor queues and shown under
// Waiting on another item, until a maintainer comments again.

// unparkWaitForRunVerb is the `/hive` verb that records the decision.
const unparkWaitForRunVerb = "wait-for-run"

// ClosesOnNextRunWaitMarker tags the hive's reply that records a
// maintainer's decision to leave a self-closing workflow issue for its
// workflow's next run (hivecommons/hive#22381).
const ClosesOnNextRunWaitMarker = "<!-- hive:waits-for-next-run -->"

// unparkWaitForRunUnmarkedReply answers `/hive wait-for-run` on an issue the
// decision cannot apply to: only a bot or App's issue carrying the marker is
// closed by its own workflow.
const unparkWaitForRunUnmarkedReply = "`/hive wait-for-run` applies only to an issue a bot or GitHub App opened with `" + gfi.ClosesOnNextRunMarker + "` on a line of its own in the body: that workflow closes it after its next passing run. This issue has no such marker, so nothing changed. To keep agents off it, reply `/hive decision no-work <why>` or add `hold`."

// WaitsForRun reports whether the command records a decision to leave a
// self-closing workflow issue for its workflow's next run: `/hive
// wait-for-run [why]`, or `/hive decision wait-for-run [why]`.
func (c unparkCommand) WaitsForRun() bool {
	if c.Kind != unparkCommandDecision {
		return false
	}
	words := strings.Fields(c.Decision)
	return len(words) > 0 && strings.EqualFold(strings.TrimRight(words[0], decisionApprovalWordPunct), unparkWaitForRunVerb)
}

// waitForRunDecision is the recorded decision: the plain-words wait plus
// whatever the maintainer wrote after the verb.
func (c unparkCommand) waitForRunDecision() string {
	decision := "leave it for the workflow's next run"
	if words := strings.Fields(c.Decision); len(words) > 1 {
		decision += ": " + strings.Join(words[1:], " ")
	}
	return decision
}

// ClosesOnNextRunWaitDecided reports whether a self-closing workflow issue
// waits on its workflow's next run because a maintainer decided so, with no
// merged fix needed (hivecommons/hive#22381). waitDecidedAt is
// Issue.WaitForRunDecidedAt: the enumerator leaves it zero when there is no
// recorded decision or a maintainer commented after it.
func ClosesOnNextRunWaitDecided(closesOnNextRun bool, waitDecidedAt time.Time) bool {
	return closesOnNextRun && !waitDecidedAt.IsZero()
}

// tryWaitForRunCommand answers `/hive wait-for-run` on a self-closing
// workflow issue that is not parked (an actionable one, say). Any other
// command on such an issue is left alone, as before. It reads comments only
// for a marked issue with comments, and checks the commenter's permission
// only when an unanswered wait-for-run command is among them.
func (c *Client) tryWaitForRunCommand(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, cutoff time.Time, result *IssueUnparkSweepResult) (bool, error) {
	if issue.GetComments() <= 0 || !gfi.ClosesOnNextRun(safeGetLogin(issue.GetUser()), issue.GetBody()) {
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
	pending := false
	for _, cm := range comments {
		if cm == nil || answered[cm.GetID()] || cm.GetCreatedAt().Time.Before(cutoff) {
			continue
		}
		if cmd, ok := parseUnparkCommand(cm.GetBody()); ok && cmd.WaitsForRun() {
			pending = true
			break
		}
	}
	if !pending {
		return false, nil
	}
	candidate, command, err := c.eligibleUnparkCommand(ctx, owner, repo, comments, answered, cutoff, false, nil, false)
	if err != nil || candidate == nil || !command.WaitsForRun() {
		return false, err
	}
	result.Seen++
	return c.recordWaitForRunDecision(ctx, displayRepo, owner, repo, issue, candidate, command, result, nil)
}

// recordWaitForRunDecision answers `/hive wait-for-run`. On a self-closing
// workflow issue it clears the hive's park labels the way `/hive decision`
// does when the issue is parked, then posts the reply carrying
// ClosesOnNextRunWaitMarker that the enumerator reads back. On any other
// issue it changes nothing and says why.
func (c *Client) recordWaitForRunDecision(ctx context.Context, displayRepo, owner, repo string, issue *gh.Issue, candidate *gh.IssueComment, command unparkCommand, result *IssueUnparkSweepResult, audit func(IssueUnparkEvent)) (bool, error) {
	number := issue.GetNumber()
	actor := safeGetLogin(candidate.GetUser())
	if !gfi.ClosesOnNextRun(safeGetLogin(issue.GetUser()), issue.GetBody()) {
		if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), unparkWaitForRunUnmarkedReply); err != nil {
			return false, err
		}
		result.Replies++
		return true, nil
	}
	decision := command.waitForRunDecision()
	labels := issueLabelNames(issue.Labels)
	parked := c.hasParkingLabel(labels)
	var removed []string
	hasNeedsHuman := false
	needsHuman := unparkNeedsHumanOutcome{}
	if parked {
		hasNeedsHuman = c.hasNeedsHumanLabel(labels)
		if hasNeedsHuman {
			needsHuman = c.needsHumanOutcome(ctx, owner, repo, number, nil)
		}
		var err error
		if removed, err = c.clearIssueParkingLabels(ctx, owner, repo, number, labels, actor, needsHuman.lift); err != nil {
			return false, err
		}
	}
	reply := renderWaitForRunReply(actor, decision, parked, removed, hasNeedsHuman, needsHuman)
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), reply); err != nil {
		return false, err
	}
	notifyItemRefresh(owner+"/"+repo, number, false)
	if parked {
		event := IssueUnparkEvent{Repo: displayRepo, Number: number, Actor: actor, Decision: decision, CommentURL: candidate.GetHTMLURL()}
		result.Unparked = append(result.Unparked, event)
		if audit != nil {
			audit(event)
		}
	} else {
		result.Replies++
	}
	if c.logger != nil {
		c.logger.Info("wait-for-run decision recorded; its workflow closes the issue after the next run passes",
			"repo", displayRepo, "issue", number, "actor", actor, "unparked", parked)
	}
	return true, nil
}

// renderWaitForRunReply records a wait-for-run decision. A parked issue's
// reply opens like every accepted un-park (unparkAcceptedMarker and
// unparkAcceptedReplyLead) and names the labels that came off; both carry
// ClosesOnNextRunWaitMarker and say what the wait does and what ends it.
func renderWaitForRunReply(actor, decision string, parked bool, removed []string, needsHuman bool, outcome unparkNeedsHumanOutcome) string {
	var b strings.Builder
	if parked {
		fmt.Fprintf(&b, "%s\n%s\n"+unparkAcceptedReplyLead+"%s. Decision: %s\n\n", unparkAcceptedMarker, ClosesOnNextRunWaitMarker, actor, decision)
		cleared := "No parking label was left to remove"
		if len(removed) > 0 {
			cleared = quoteLabels(removed) + " removed"
		}
		fmt.Fprintf(&b, "%s and `%s` is applied; any `hold` label is left exactly as it was.", cleared, HumanAckLabel)
		switch {
		case !needsHuman || outcome.lift:
		case outcome.applier == stageengine.NeedsHumanApplierPerson:
			fmt.Fprintf(&b, " `%s` stays (added by @%s): the issue stays held for a person until a person removes that label.", issueNeedsHumanLabel, outcome.actor)
		default:
			fmt.Fprintf(&b, " `%s` stays (Hive could not read who added it): the issue stays held for a person until a person removes that label.", issueNeedsHumanLabel)
		}
		b.WriteString("\n\n")
	} else {
		fmt.Fprintf(&b, "%s\nRecorded: @%s decided this issue waits for its workflow. Decision: %s\n\n", ClosesOnNextRunWaitMarker, actor, decision)
	}
	b.WriteString("Its workflow closes it after the next run passes, so Hive does not offer it to agents or contributors and shows it under **Waiting on another item** until then. A new comment from a maintainer puts it back in the queue.")
	return b.String()
}
