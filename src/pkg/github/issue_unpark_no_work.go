package github

import (
	"context"
	"fmt"
	"strings"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// NoAgentWorkHoldLabel records a maintainer's decision to leave an issue open
// without offering it as agent work. Unlike the human-owned `hold` label, this
// label is applied by the no-work command and removed by a maintainer.
const NoAgentWorkHoldLabel = "hold/no-agent-work"

func (c unparkCommand) noWorkReason() (string, bool) {
	if c.Kind != unparkCommandDecision {
		return "", false
	}
	text := c.DecisionText()
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "no-work") {
		return "", false
	}
	return strings.TrimSpace(text[len(fields[0]):]), true
}

func parseIssueNoWorkCommand(body string) (unparkCommand, bool) {
	cmd, ok := parseUnparkCommand(body)
	if !ok {
		cmd, ok = parseUnparkProseDecision(body)
	}
	if !ok {
		return unparkCommand{}, false
	}
	_, noWork := cmd.noWorkReason()
	return cmd, noWork
}

func hasPendingIssueNoWorkCommand(comments []*gh.IssueComment, answered map[int64]bool) bool {
	for _, comment := range comments {
		if comment == nil || answered[comment.GetID()] {
			continue
		}
		if _, ok := parseIssueNoWorkCommand(comment.GetBody()); ok {
			return true
		}
	}
	return false
}

// holdIssueForNoWork adds the durable hold before clearing the old decision
// labels, so neither the contributor gate nor a later claim release can turn
// the accepted decision into work.
func (c *Client) holdIssueForNoWork(ctx context.Context, owner, repo string, number int) error {
	issue, _, err := c.client.Issues.Get(ctx, owner, repo, number)
	if err != nil {
		return fmt.Errorf("reading %s/%s#%d before no-work decision: %w", owner, repo, number, err)
	}
	if issue.IsPullRequest() || strings.EqualFold(issue.GetState(), "closed") {
		return fmt.Errorf("no-work decision requires an open issue")
	}
	labels := issueLabelNames(issue.Labels)
	if !labelPresent(labels, NoAgentWorkHoldLabel) {
		if err := c.EnsureIssueLabel(ctx, owner+"/"+repo, NoAgentWorkHoldLabel, "d93f0b", "A maintainer decided there is no agent work; remove this label to let Hive act."); err != nil {
			return fmt.Errorf("ensuring %s: %w", NoAgentWorkHoldLabel, err)
		}
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{NoAgentWorkHoldLabel}); err != nil { // writeback:solicited follows a maintainer's accepted decision
			return fmt.Errorf("adding %s to %s/%s#%d: %w", NoAgentWorkHoldLabel, owner, repo, number, err)
		}
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + repo, Number: number}, "label", NoAgentWorkHoldLabel)
	}
	notifyItemRefresh(owner+"/"+repo, number, false)

	removable := append([]string{HumanAckLabel, issueNeedsHumanLabel}, unparkRemovableLabels...)
	for _, label := range removable {
		if !labelPresent(labels, label) || stagelabels.IsStageLabel(label) {
			continue
		}
		if err := c.removeIssueLabel(ctx, owner, repo, number, label); err != nil {
			return err
		}
	}
	return c.StageFacts().Parked(ctx, c.IssueStageRef(owner+"/"+repo, number), NoAgentWorkHoldLabel)
}

func renderNoWorkDecisionReply(actor string, command unparkCommand) string {
	return fmt.Sprintf("No agent work, decided by @%s. Decision: %s\n\n`%s` keeps this issue open and out of agent work. A maintainer can remove that label to let Hive reconsider it; other holds are unchanged.",
		actor, command.DecisionText(), NoAgentWorkHoldLabel)
}

const noWorkReasonReply = "To leave this issue open without agent work, reply `/hive decision no-work <why>` with a reason. No labels were changed."

const noWorkLabelDrivenReply = "This repository is label-driven, so no labels were changed. To keep the issue open without agent work, a maintainer can create `hold/no-agent-work` if needed, apply it, and remove `approved-direction` if present; project-owned parking labels remain under the repository's control."

const noWorkHeldReply = "This issue is held by `hold/no-agent-work`. A maintainer must remove that label before Hive can follow a new direction; no labels were changed."
