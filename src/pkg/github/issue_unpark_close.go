package github

import (
	"context"
	"regexp"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Only a leading close instruction is intercepted, not a quoted example or
// direction such as "do not close". This is a refusal, never authority to
// close an issue by interpreting prose (hivecommons/hive#22418).
// A bare "close" or "close this" counts when punctuation, a line break or the
// end of the text follows it, so "Close, superseded by #1551" is caught but
// "close this loop" is not.
var unparkCloseDecision = regexp.MustCompile(`(?i)^(?:please[,\s]+)?close(?:\s+(?:(?:this|the)\s+)?(?:umbrella\s+)?issue\b|\s+(?:it|as)\b|(?:\s+this)?[ \t]*(?:[.!,;:]|\r?\n|$)|-(?:superseded|duplicate|wontfix)\b)`)

func (c unparkCommand) RequestsIssueClose() bool {
	return c.Kind == unparkCommandDecision && unparkCloseDecision.MatchString(strings.TrimSpace(c.DecisionText()))
}

const unparkCloseDecisionReply = "Hive has not closed this issue: `/hive decision` records direction for agents, but does not execute close instructions. " +
	"This decision has not been approved or queued for agents; the issue stays open and its parking labels are unchanged.\n\n" +
	"To close it, reply `/hive close`, with a note after it if you want one (the same close as the dashboard row's **Close**), or use the dashboard's Decide menu: " +
	"**Close as superseded** (`decide:close-superseded`) for superseded or duplicate work, " +
	"or **Close as won't fix** (`decide:close-wontfix`). You can also close the issue directly on GitHub."

// refuseUnparkCloseDecision answers a close request made as `/hive decision`
// with unparkCloseDecisionReply. Nothing else changes.
func (c *Client) refuseUnparkCloseDecision(ctx context.Context, owner, repo string, number int, candidate *gh.IssueComment, result *IssueUnparkSweepResult) (bool, error) {
	if err := c.postUnparkReply(ctx, owner, repo, number, candidate.GetID(), unparkCloseDecisionReply); err != nil {
		return false, err
	}
	result.Replies++
	return true, nil
}
