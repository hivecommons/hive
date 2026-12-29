package github

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// A direction typed in the dashboard on an issue that is not parked
// (hivecommons/hive#25980).
//
// RecordOperatorIssueDecision answers a park: with no parking label on the
// issue it returns ErrIssueNotParked, the dashboard answered 409 "issue is
// not waiting on a decision", and the operator-action ledger booked the
// text the owner had typed as a no-op. On 2026-12-21 three directions were
// lost that way. A direction on an open issue is an instruction whether or
// not the hive asked a question first, so it is recorded exactly as the
// un-park sweep records a `/hive decision` on an issue whose park it lifted
// itself (recordLiftedParkDecision): `approved-direction` applied, one
// reply carrying the accepted marker and the decision line, no park label
// touched and no stage fact submitted. The enumeration then reads the reply
// back as the issue's standing direction, the stage derivation makes the
// issue work on it (withStandingDirection), and the agent that takes the
// issue gets the text in its prompt.
//
// Two cases are refused, each with a reason the dashboard shows: a closed
// issue (nothing will work it) and a held issue (a hold outranks a
// direction, so recording one would promise work the hive will not start).

// ErrDirectionIssueClosed is returned when a direction is given on a closed
// issue: no agent works a closed issue, so the direction would be recorded
// and never followed.
var ErrDirectionIssueClosed = errors.New("issue is closed")

// ErrIssueParked is returned by RecordOperatorIssueDirection when the issue
// carries a parking label after all: the park's own path
// (RecordOperatorIssueDecision) answers it, clearing the labels.
var ErrIssueParked = errors.New("issue is parked on a decision")

// DirectionHeldError is returned when a direction is given on an issue that
// is not parked and carries a hold label: the hold keeps the issue out of
// every lane, so the direction would be recorded and never followed. Label
// is the hold label found.
type DirectionHeldError struct {
	Label string
}

func (e *DirectionHeldError) Error() string {
	return fmt.Sprintf("issue is on hold (%s)", e.Label)
}

// RecordOperatorIssueDirection records a maintainer's direction, typed in
// the dashboard, on an open issue that carries no parking label. The caller
// has verified that actor may give a direction on repo (the same bar
// RecordOperatorIssueDecision's caller applies) and calls this only after
// RecordOperatorIssueDecision returned ErrIssueNotParked; an issue that has
// been parked in between is sent back there with ErrIssueParked. It never
// clears a label, never touches `hold`, and submits no stage fact: a claimed
// or in-progress issue keeps its stage and its holder reads the direction.
func (c *Client) RecordOperatorIssueDirection(ctx context.Context, repo string, number int, actor, direction string) (IssueUnparkEvent, error) {
	return c.recordOperatorIssueDirection(ctx, repo, number, actor, direction, asWritten)
}

func (c *Client) recordOperatorIssueDirection(ctx context.Context, repo string, number int, actor, direction string, wording func(string) string) (IssueUnparkEvent, error) {
	if c == nil || c.client == nil {
		return IssueUnparkEvent{}, ErrNoGitHubClient
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		return IssueUnparkEvent{}, fmt.Errorf("RecordOperatorIssueDirection: actor is required")
	}
	direction = strings.TrimSpace(direction)
	if direction == "" {
		return IssueUnparkEvent{}, fmt.Errorf("RecordOperatorIssueDirection: direction text is required")
	}
	owner, name := c.splitRepo(repo)
	if err := validateRepoRef(owner, name); err != nil {
		return IssueUnparkEvent{}, fmt.Errorf("RecordOperatorIssueDirection: %w", err)
	}
	if number <= 0 {
		return IssueUnparkEvent{}, fmt.Errorf("RecordOperatorIssueDirection: issue number is required")
	}
	issue, _, err := c.client.Issues.Get(ctx, owner, name, number)
	if err != nil {
		return IssueUnparkEvent{}, fmt.Errorf("reading %s#%d before direction: %w", repo, number, err)
	}
	if issue.IsPullRequest() {
		return IssueUnparkEvent{}, ErrDecisionTargetIsPR
	}
	if strings.EqualFold(issue.GetState(), "closed") {
		return IssueUnparkEvent{}, ErrDirectionIssueClosed
	}
	labels := issueLabelNames(issue.Labels)
	if hasIssueParkingLabel(labels) {
		return IssueUnparkEvent{}, ErrIssueParked
	}
	if hold := issueHoldLabel(IssueStageInput{Labels: labels, Held: c.IsHeldLabels(labels)}); hold != "" {
		return IssueUnparkEvent{}, &DirectionHeldError{Label: hold}
	}
	ackAdded := false
	if !labelPresent(labels, HumanAckLabel) {
		if _, _, err := c.client.Issues.AddLabelsToIssue(ctx, owner, name, number, []string{HumanAckLabel}); err != nil { // writeback:solicited follows a maintainer's dashboard direction
			return IssueUnparkEvent{}, fmt.Errorf("adding %s to %s/%s#%d: %w", HumanAckLabel, owner, name, number, err)
		}
		ackAdded = true
		c.recordWriteAudit(AuditActionHiveLabelApplied, hiveWriteMeta(),
			WriteTarget{Repo: owner + "/" + name, Number: number}, "label", HumanAckLabel)
	}
	body := renderOperatorDirectionReply(actor, direction, c.unparkIssueFilterNote(labels, nil))
	if err := c.postIssueDecisionReply(ctx, owner, name, number, operatorDecisionMarkerID, wording(body)); err != nil {
		// Without the reply the direction is not on record: the label alone
		// would read as a decision nobody can find, so it comes back off.
		if ackAdded {
			if rmErr := c.RemoveLabel(ctx, repo, number, HumanAckLabel); rmErr != nil { // writeback:solicited rollback of the operator's direction
				err = fmt.Errorf("%w; removing %s: %v", err, HumanAckLabel, rmErr)
			}
		}
		return IssueUnparkEvent{}, err
	}
	event := IssueUnparkEvent{Repo: owner + "/" + name, Number: number, Actor: actor, Decision: direction}
	if c.logger != nil {
		c.logger.Info("direction recorded from the dashboard on an issue that was not parked",
			"repo", event.Repo, "issue", number, "actor", actor, "decision", direction)
	}
	notifyItemRefresh(event.Repo, number, false)
	return event, nil
}

// renderOperatorDirectionReply is the one reply a dashboard direction on an
// issue that was not parked leaves. It carries unparkAcceptedMarker and the
// "Decision:" line, as every recorded decision does, so the enumeration
// reads it as the issue's standing direction.
func renderOperatorDirectionReply(actor, direction, filterNote string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n"+unparkLiftedDecisionReplyLead+"%s. Decision: %s\n\n", unparkAcceptedMarker, actor, direction)
	fmt.Fprintf(&b, "This issue was not parked, so no parking label came off. `%s` is applied and the hive offers the issue to an agent with this direction until a pull request opened after it covers the issue; any `hold` label is left exactly as it was.", HumanAckLabel)
	if filterNote != "" {
		b.WriteString("\n\n" + filterNote)
	}
	b.WriteString("\n\n_Recorded from the hive dashboard._")
	return b.String()
}
