package dashboard

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// A head that needs only a re-run the hive may not start
// (hivecommons/hive#27866, hivecommons/hive#28298).
//
// Without Actions write GitHub answers the hive's re-run with 403, and the hive
// asks the repository's own ci-rerun-request.yml workflow instead
// (pkg/github/ci_rerun_request.go). Where that is not there or does not answer,
// a person has to press the button. No worker's turn helps such a head, so none
// is given. The row stands in the CI stage, says which permission is missing
// and what ends it, and offers two buttons: the failed run on GitHub, where the
// person re-runs it as themselves, and "Let hive decide", which asks once more.
//
// The dashboard cannot press Re-run for the person: its sign-in proves who they
// are, asks GitHub for no write access and keeps no token.
//
// A check that failed again after a re-run is no flake: the head is a worker's
// (ghpkg.CIFailedAgainAt) and nobody is asked for another re-run.

// rerunRefusedStep is the step only a person can take, for the one rule.
const rerunRefusedStep = "CI needs a re-run the hive is not allowed to start"

// withheldReasonRerunRefused is why no worker is offered such a head.
const withheldReasonRerunRefused = "ci_rerun_refused"

// simpleFactNeedsRerun is what the CI chevron of such a row says.
const simpleFactNeedsRerun = "needs a re-run"

const (
	rerunOnGitHubLabel = "Re-run on GitHub"
	// delegatedWouldRerun and delegatedRuleRerun name the step "Let hive
	// decide" takes on such a row.
	delegatedWouldRerun = "rerun-ci"
	delegatedRuleRerun  = "ci-rerun-again"
	rowActionCIRerun    = "ci-rerun"
)

// StageTrackerRerun is the button that opens the failed run on GitHub.
type StageTrackerRerun struct {
	URL   string `json:"url"`
	Label string `json:"label"`
}

// rerunRefusedOnHead reports a pull request whose current head is red, owes
// nothing else, and needs a re-run GitHub refused the hive.
func (s *Server) rerunRefusedOnHead(it StageTrackerItem) bool {
	if it.Kind != "pr" || !stageTrackerRedOnHead(it) {
		return false
	}
	if d := stageTrackerReworkDefects(it); d.Conflicting || d.ChangesRequested {
		return false
	}
	repo := s.canonicalLaneRepo(it.Repo)
	if len(ghpkg.CIFailedAgainAt(repo, it.Number, it.Head)) > 0 {
		return false
	}
	if !it.reasonOnOtherHead && it.Reason == prstage.StageReasonUnauthorizedPrefix+prstage.UnauthorizedStepRerunCI {
		return true
	}
	_, refused := ghpkg.CIRerunRefusedAt(repo, it.Number, it.Head)
	return refused
}

// rerunLink is the failed run on GitHub, or the pull request's checks when the
// run is not known. "" for a row without a link.
func (s *Server) rerunLink(it StageTrackerItem) string {
	pull := strings.TrimSuffix(strings.TrimSpace(it.URL), "/")
	repoURL, ok := strings.CutSuffix(pull, "/pull/"+strconv.Itoa(it.Number))
	if !ok {
		return ""
	}
	if r, found := ghpkg.CIRerunRefusedAt(s.canonicalLaneRepo(it.Repo), it.Number, it.Head); found && r.RunID > 0 {
		return repoURL + "/actions/runs/" + strconv.FormatInt(r.RunID, 10)
	}
	return pull + "/checks"
}

// stageTrackerSayRerun puts a row that waits for the owner's re-run in the CI
// stage, with its button. pr is the pull request the row shows.
func (s *Server) stageTrackerSayRerun(row *StageTrackerSimple, pr StageTrackerItem) {
	if row == nil || row.Outcome == nil || !pr.rerunRefused || row.Outcome.State != string(askpolicy.StateOwnerWait) {
		return
	}
	row.Stage, row.Fact = simpleStageCI, simpleFactNeedsRerun
	if link := s.rerunLink(pr); link != "" {
		row.Rerun = &StageTrackerRerun{URL: link, Label: rerunOnGitHubLabel}
	}
}

// delegatedRerunPlan is the preview of "Let hive decide" on such a row.
func delegatedRerunPlan(repoFull string, number int, itemType string, row *StageTrackerSimple) *delegatedDecisionPlan {
	return &delegatedDecisionPlan{
		Repo: repoFull, Number: number, Type: itemType,
		Would: delegatedWouldRerun, Rule: delegatedRuleRerun,
		Summary:      "Ask for the CI re-run once more.",
		Why:          askpolicy.PlainLogins(strings.TrimSpace(row.Outcome.Line)),
		Consequences: []string{"The hive re-runs the failed jobs, or says why it still cannot."},
		Alternatives: []StageTrackerDecisionOption{},
	}
}

// delegatedRerunOutcome is that step: the hive asks for the re-run again, as if
// it had never been refused. ok is false on any other pull request.
func (s *Server) delegatedRerunOutcome(ctx context.Context, in delegatedecision.Input, user string) (delegatedOutcome, bool) {
	if in.Kind != delegatedecision.KindPR {
		return delegatedOutcome{}, false
	}
	if row := s.trackerRowOutcome(in.Repo, in.Number, "pr"); row == nil || row.Rerun == nil {
		return delegatedOutcome{}, false
	}
	refusal, _ := ghpkg.CIRerunRefusedAt(in.Repo, in.Number, in.HeadSHA)
	result := RowActionResult{Target: rowActionTarget(in.Repo, rowActionTargetPR, in.Number), Rule: delegatedRuleRerun}
	d := delegatedecision.Decision{Rule: delegatedRuleRerun, Text: "Ask for the CI re-run once more.", Rationale: "only a re-run is missing", KeepsPark: true}
	finish := func(action, outcome, next string) (delegatedOutcome, bool) {
		result.Action, result.Outcome, result.Next, d.Text = action, outcome, next, outcome
		d.Verdict = delegatedecision.VerdictRefused
		if action == rowActionCIRerun {
			d.Verdict = delegatedecision.VerdictDirection
		}
		s.audit.LogRecord(user, auditRepoItemDecisionDelegated, auditDetail("repo", in.Repo, "number", strconv.Itoa(in.Number), "head", in.HeadSHA, "rule", d.Rule, "decision", outcome), "", in.Repo, in.Number)
		s.invalidateStageTrackerCache()
		return delegatedOutcome{Decision: &d, Result: &result}, true
	}
	if detail, paused := s.repoWritesPaused(in.Repo); paused {
		return finish(rowActionRefused, "CI was not re-run: "+detail, "Resume the repository, then ask again.")
	}
	out, err := s.deps.GHClient.RetryRefusedCIRerun(ctx, in.Repo, in.Number, in.HeadSHA, in.Author, s.autoActionMaxPerHead())
	if now, ok := ghpkg.CIRerunRefusedAt(in.Repo, in.Number, in.HeadSHA); ok {
		refusal = now
	}
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), err != nil:
		return finish(rowActionRefused, "CI was not re-run: GitHub could not be asked just now.", "The hive tries again by itself; you can also re-run it on GitHub.")
	case out.Rerun || out.Waiting:
		return finish(rowActionCIRerun, "The hive asked for the failed CI jobs to run again.", "The row follows the new run.")
	case out.Skipped == ghpkg.CIRerunSkippedFailedAgain:
		return finish(rowActionRefused, "CI red on "+strings.Join(out.Detail.Runs, ", ")+": it failed again after a re-run, so this is not a flake.", "The pull request goes back to a worker.")
	case out.Skipped == ghpkg.CIRerunSkippedForbidden:
		return finish(rowActionRefused, permissionBlockForStep(prstage.UnauthorizedStepRerunCI, in.Repo, refusal.NoWay).sentence(), "Nothing was changed.")
	}
	return finish(rowActionRefused, "CI was not re-run ("+out.Skipped+").", "The row is read again on the next refresh.")
}
