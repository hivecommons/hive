package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// rowActionCIAllowed is the row result of a person letting held CI run.
const rowActionCIAllowed = "ci-allowed"

// handlePullRequestAllowCI answers "Allow CI to run on this pull request?":
// it approves the workflow runs GitHub holds on the head the person was shown
// (github.Client.AllowHeldWorkflowRuns). A refusal comes back as the row's
// result, so the person reads what to do instead.
func (s *Server) handlePullRequestAllowCI(ctx context.Context, w http.ResponseWriter, repoFull string, number int, user, head string) {
	target := rowActionTarget(repoFull, "pr", number)
	answer := func(status string, result RowActionResult) {
		result.Target = target
		jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionAllowCI, Status: status, Head: head, Result: &result})
	}
	if detail, paused := s.repoWritesPaused(repoFull); paused {
		answer(rowActionRefused, RowActionResult{Action: rowActionRefused, Outcome: "CI was not started: " + detail, Next: "Resume the repository, then allow CI again."})
		return
	}
	runs, err := s.deps.GHClient.AllowHeldWorkflowRuns(ctx, repoFull, number, head)
	outcome := "allowed"
	if err != nil {
		outcome = err.Error()
	}
	s.audit.LogRecord(user, auditRepoItemDecisionAllowCI, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "head", head, "runs", fmt.Sprint(runs), "outcome", outcome), "", repoFull, number)
	switch {
	case err == nil:
		s.invalidateStageTrackerCache()
		answer(rowActionCIAllowed, RowActionResult{Action: rowActionCIAllowed, Outcome: "CI allowed: " + plural(len(runs), "held run") + " approved as you asked.", Next: "GitHub starts the runs. Nothing is approved for merge; the row asks again only if this pull request needs you when it is ready."})
	case errors.Is(err, ghpkg.ErrHeldRunsHeadMoved), errors.Is(err, ghpkg.ErrNoHeldRuns), errors.Is(err, ghpkg.ErrHeldRunsRefused), errors.Is(err, ghpkg.ErrPullRequestClosed):
		answer(rowActionRefused, RowActionResult{Action: rowActionRefused, Outcome: "CI was not started: " + err.Error() + ".", Next: "The row is read again on the next refresh."})
	default:
		jsonError(w, "allowing CI: "+err.Error(), http.StatusBadGateway)
	}
}
