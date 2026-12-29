package dashboard

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// "I will do it" on a step only a person can take (hivecommons/hive#27810).
//
// The press is recorded twice: a comment on the item says who takes the step,
// and the operator-action ledger keeps it for the row. While it is the newest
// thing a person did, the row asks nothing and waits for that person in one
// plain line. Another decision, a new head, or an issue that entered another
// stage since ends it.

const (
	repoItemDecisionOwnerWillDo      = "owner-will-do"
	auditRepoItemDecisionOwnerWillDo = "repo_item_decision_owner_will_do"
	// rowActionOwnerWillDo is the row result of the press.
	rowActionOwnerWillDo = "owner-will-do"
	// ownerWillDoStep completes askpolicy.OwnerWaitPrefix on the row.
	ownerWillDoStep = "you said you will do this"
)

func (s *Server) handleRepoItemOwnerWillDo(ctx context.Context, w http.ResponseWriter, repoFull string, number int, itemType, user string) {
	target := rowActionTarget(repoFull, itemType, number)
	if detail, paused := s.repoWritesPaused(repoFull); paused {
		jsonStatusResponse(w, http.StatusOK, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionOwnerWillDo, Status: rowActionRefused,
			Result: &RowActionResult{Action: rowActionRefused, Target: target, Outcome: "Not recorded: repo paused — " + detail + ".", Next: "Resume the repository, then say it again."}})
		return
	}
	note := strings.TrimPrefix(user, "@") + " will do this step. The hive waits for it and offers the item to nobody meanwhile."
	if err := s.deps.GHClient.CreateIssueComment(ctx, repoFull, number, note); err != nil { // writeback:solicited a maintainer pressed I will do it on this row
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	s.audit.LogRecord(user, auditRepoItemDecisionOwnerWillDo, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType), "", repoFull, number)
	s.invalidateStageTrackerCache()
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionOwnerWillDo, Status: "recorded",
		Result: &RowActionResult{Action: rowActionOwnerWillDo, Target: target, Outcome: "Recorded: you will do this step.", Next: "The row waits for you and asks nothing. Any other decision on it ends that."}})
}

// ownerWillDoIgnores are the ledger's actions that decide nothing.
var ownerWillDoIgnores = []string{operatorActionWatch, operatorActionUnwatch}

// stageTrackerOwnerWillDo reports that the last thing a person decided about
// the item is that they take the step themselves, and that it is still the
// same item: a pull request at that head, an issue in that stage.
func stageTrackerOwnerWillDo(it StageTrackerItem, actions []OperatorAction) bool {
	for _, a := range slices.Backward(actions) {
		if slices.Contains(ownerWillDoIgnores, a.Action) || a.Outcome == operatorActionOutcomeFailed || a.Outcome == operatorActionOutcomeNoOp {
			continue
		}
		switch {
		case a.Action != operatorActionOwnerWillDo:
			return false
		case it.Kind == "pr":
			return a.HeadSHA == "" || it.Head == "" || a.HeadSHA == it.Head
		}
		return !nextStepStageOutranAction(it, a.At)
	}
	return false
}

// stageTrackerApplyOwnerWillDo makes such a row wait for the owner: no
// decision pill, no buttons, and the one line. A hold outranks it.
func stageTrackerApplyOwnerWillDo(it *StageTrackerItem, row *StageTrackerSimple) {
	if !it.ownerWillDo || row.Marker == simpleMarkerHold {
		return
	}
	it.nextStep, it.nextStepMoved, it.nextStepAnswer = nil, nil, ""
	row.NeedsDecision, row.Approve, row.SendBack, row.WaitsFor, row.Security = false, "", false, "", false
	row.Answer, row.Actions, row.NoDelegate, row.nextStep = "", nil, true, nil
	row.Marker, row.Blocked, row.WhyFull = "", true, ""
	wait := askpolicy.OwnerWait{Kind: askpolicy.WaitOwnerOnlyStep, What: ownerWillDoStep}
	row.Why = wait.Line()
	// Set here too, so the line is drawn where the one rule does not run.
	row.Outcome = &StageTrackerOutcome{State: string(askpolicy.StateOwnerWait), Line: wait.Line()}
}

// stageTrackerAskKind is the rule's kind for a row.
func stageTrackerAskKind(it StageTrackerItem) askpolicy.ItemKind {
	if it.Kind == "pr" {
		return askpolicy.KindPR
	}
	return askpolicy.KindIssue
}
