package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// "Give it back to agents" (hivecommons/hive#26501). An issue the ONE
// admission ladder withholds for issue_churn (#7995) — several pull requests
// already merged or closed on it — waits on a maintainer saying what is left.
// Before this the only way to hand it back was adding `hive: churn-triaged`
// by hand on GitHub, so the row's one-click answer was Close, which was wrong
// whenever work remained (crux#216). The decision `give-back-to-agents` posts
// an attributed note and applies the label the ladder itself reads, so the
// next pass offers the issue to agents again.
const (
	repoItemDecisionGiveBackToAgents = "give-back-to-agents"
	auditRepoItemDecisionGiveBack    = "repo_item_decision_give_back_to_agents"
	// rowActionGivenBackToAgents is the row result of the hand-back.
	rowActionGivenBackToAgents = "given-back-to-agents"
	// giveBackToAgentsLabelColor / …Desc shape the churn-triaged label
	// EnsureIssueLabel creates the first time it is applied.
	giveBackToAgentsLabelColor = "0e8a16"
	giveBackToAgentsLabelDesc  = "A maintainer dispositioned this issue's churn; agents may work it again"
)

func (s *Server) handleRepoItemGiveBackToAgents(ctx context.Context, w http.ResponseWriter, repoFull string, number int, itemType, user, comment string) {
	if itemType != rowActionTargetIssue {
		jsonError(w, "give-back-to-agents applies to issues only", http.StatusBadRequest)
		return
	}
	// A paused repo takes no hive writes, operator-initiated or not
	// (hivecommons/hive#15436): a 200 with a refused result, so the row's
	// toast and history badge say why instead of "HTTP 409".
	if detail, paused := s.repoWritesPaused(repoFull); paused {
		jsonStatusResponse(w, http.StatusOK, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionGiveBackToAgents, Status: rowActionRefused,
			Result: &RowActionResult{Action: rowActionRefused, Target: rowActionTarget(repoFull, itemType, number),
				Outcome: "Hand-back refused: repo paused — " + detail + ".",
				Next:    "Resume the repository to give this issue back to agents from the dashboard."}})
		return
	}
	if !s.issueHeldForChurn(repoFull, number) {
		s.handOwnerStepToAgent(ctx, w, repoFull, number, user, comment)
		return
	}
	if err := s.deps.GHClient.CreateIssueComment(ctx, repoFull, number, giveBackToAgentsNote(user, comment)); err != nil { // writeback:solicited a maintainer pressed Give it back to agents on this row
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	if err := s.deps.GHClient.EnsureIssueLabel(ctx, repoFull, churnTriagedMarker, giveBackToAgentsLabelColor, giveBackToAgentsLabelDesc); err != nil {
		jsonError(w, "ensuring the churn-triaged label: "+err.Error(), http.StatusBadGateway)
		return
	}
	if err := s.deps.GHClient.AddLabels(ctx, repoFull, number, []string{churnTriagedMarker}); err != nil { // writeback:solicited a maintainer pressed Give it back to agents on this row
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	s.audit.LogRecord(user, auditRepoItemDecisionGiveBack, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType, "label", churnTriagedMarker), "", repoFull, number)
	// The label is the fact the tracker's churn pass and the ladder both
	// read; drop the memoised payload so the row stops reading as withheld
	// on the next GET instead of after the next issue poll.
	s.invalidateStageTrackerCache()
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionGiveBackToAgents, Status: "given-back",
		Label: churnTriagedMarker,
		Result: &RowActionResult{Action: rowActionGivenBackToAgents, Target: rowActionTarget(repoFull, itemType, number),
			Outcome: "Given back to agents: `" + churnTriagedMarker + "` applied and a note naming you is on the issue.",
			Next:    "The hive offers this issue to agents again on its next pass; the row moves when one takes it."}})
}

// giveBackToAgentsNote is the attributed note the hand-back posts on the
// issue: who gave it back, what lifted, and what happens next.
func giveBackToAgentsNote(user, comment string) string {
	who := strings.TrimSpace(user)
	head := "A maintainer gave this issue back to agents from the Hive dashboard"
	if who != "" {
		head = strings.TrimPrefix(who, "@") + " gave this issue back to agents from the Hive dashboard"
	}
	note := head + ": the churn hold is lifted (`" + churnTriagedMarker + "`), so the hive offers it to agents again on its next pass."
	if c := strings.TrimSpace(comment); c != "" {
		note += "\n\n" + c
	}
	return note
}

// issueHeldForChurn reports an issue the board shows as withheld for its
// several merged or closed pull requests: the one hold the churn-triaged label
// lifts.
func (s *Server) issueHeldForChurn(repoFull string, number int) bool {
	it, ok := s.stageTrackerItemFor(repoFull, number)
	return ok && it.Kind == rowActionTargetIssue && (it.Withheld != nil && it.Withheld.Reason == contributorAdmissionReasonIssueChurn ||
		it.DecisionNeeded != nil && it.DecisionNeeded.BlockerReason == contributorAdmissionReasonIssueChurn)
}

// ownerStepToAgentDirection is the decision "Hand it to an agent with access"
// records: what the owner did, for the worker that takes the issue.
const ownerStepToAgentDirection = "the owner handed this step to an agent with access. Take it, or say what access is missing"

// handOwnerStepToAgent hands a step the hive left to its owner to an agent
// (hivecommons/hive#27810). It is a decision like any other: the park that
// holds the issue (`blocked`, `needs-human`, the needs-decision stage) comes
// off, the direction is on record for the worker that takes the issue, and a
// person's `hold` stays.
func (s *Server) handOwnerStepToAgent(ctx context.Context, w http.ResponseWriter, repoFull string, number int, user, comment string) {
	direction := ownerStepToAgentDirection
	if c := strings.TrimSpace(comment); c != "" {
		direction += ". " + c
	}
	login := strings.TrimPrefix(strings.TrimSpace(user), "@")
	_, err := s.deps.GHClient.RecordOperatorIssueHandOver(ctx, repoFull, number, login, direction)
	target := rowActionTarget(repoFull, rowActionTargetIssue, number)
	var held *ghpkg.DirectionHeldError
	switch {
	case errors.As(err, &held):
		jsonStatusResponse(w, http.StatusOK, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionGiveBackToAgents, Status: rowActionRefused,
			Result: &RowActionResult{Action: rowActionRefused, Target: target, Outcome: "Not handed to an agent: the issue is on hold (`" + held.Label + "`).", Next: "Release the hold, then hand it over again."}})
		return
	case errors.Is(err, ghpkg.ErrDirectionIssueClosed):
		jsonError(w, "issue is closed", http.StatusConflict)
		return
	case errors.Is(err, ghpkg.ErrDecisionTargetIsPR):
		jsonError(w, "give-back-to-agents applies to issues only", http.StatusBadRequest)
		return
	case err != nil:
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	s.audit.LogRecord(user, auditRepoItemDecisionGiveBack, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", rowActionTargetIssue, "decision", direction), "", repoFull, number)
	s.invalidateStageTrackerCache()
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionGiveBackToAgents, Status: "given-back", Label: ghpkg.HumanAckLabel,
		Result: &RowActionResult{Action: rowActionGivenBackToAgents, Target: target,
			Outcome: "Handed to an agent with access: what held the issue is lifted, and the note is on it.",
			Next:    "The hive offers this issue to workers on its next pass. A hold label, if it has one, stays."}})
}
