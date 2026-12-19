package dashboard

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// "Let <filer> work on this" (hivecommons/hive#24141). An agent that files an
// issue without --claim leaves `<!-- hive:filed-for-help <agent> -->` in its
// body, which refuses that agent's own claim (#17299) and parks a PR the
// agent opens against the issue at 085 (filed-for-help:). Before this the only
// way to hand one issue back was a hand edit of that hidden comment on
// GitHub. The decision `release-filed-for-help` posts an attributed note and
// drops the marker through ReleaseFiledForHelpByOperator. On an issue row it
// acts on the issue itself; on a PR row it acts on the issue the PR's park
// names, sent as `issue` (the same repository), and the merge gate's next pass
// reads the issue again and lets the PR through.
const (
	repoItemDecisionReleaseFiledForHelp = "release-filed-for-help"
	auditRepoItemDecisionReleaseFiled   = "repo_item_decision_release_filed_for_help"
	// rowActionReleasedToFiler is the row result of a release.
	rowActionReleasedToFiler = "released-to-filer"
	// filedForHelpReleaseShadow is how long the tracker trusts a release
	// over an issue body cached before it: long enough for the next issue
	// poll to read the edited body.
	filedForHelpReleaseShadow = time.Hour
)

func (s *Server) handleRepoItemReleaseFiledForHelp(ctx context.Context, w http.ResponseWriter, repoFull string, number int, itemType, user, comment string, issue int) {
	target := number
	if itemType == rowActionTargetPR {
		if issue <= 0 {
			jsonError(w, "releasing a pull request's filed-for-help park needs the issue it names (issue)", http.StatusBadRequest)
			return
		}
		if issue == number {
			jsonError(w, "issue: a pull request cannot be its own filed-for-help issue", http.StatusBadRequest)
			return
		}
		target = issue
	}
	if detail, paused := s.repoWritesPaused(repoFull); paused {
		jsonStatusResponse(w, http.StatusOK, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionReleaseFiledForHelp, Status: rowActionRefused,
			Result: &RowActionResult{Action: rowActionRefused, Target: rowActionTarget(repoFull, itemType, number),
				Outcome: "Release refused: repo paused — " + detail + ".",
				Next:    "Resume the repository to release it from the dashboard."}})
		return
	}
	filer, err := s.deps.GHClient.ReleaseFiledForHelpByOperator(ctx, repoFull, target, user, comment)
	switch {
	case errors.Is(err, ghpkg.ErrNotFiledForHelp):
		jsonError(w, "#"+strconv.Itoa(target)+" carries no filed-for-help marker; nothing to release", http.StatusConflict)
		return
	case errors.Is(err, ghpkg.ErrFiledForHelpIssueClosed):
		jsonError(w, "#"+strconv.Itoa(target)+" is closed; nothing to release", http.StatusConflict)
		return
	case errors.Is(err, ghpkg.ErrDecisionTargetIsPR):
		jsonError(w, "#"+strconv.Itoa(target)+" is a pull request; release the issue it names", http.StatusBadRequest)
		return
	case errors.Is(err, ghpkg.ErrFiledForHelpMarkerKept):
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	case err != nil:
		jsonError(w, err.Error(), http.StatusBadGateway)
		return
	}
	s.noteFiledForHelpReleased(repoFull, target, time.Now())
	s.audit.LogRecord(user, auditRepoItemDecisionReleaseFiled, auditDetail("repo", repoFull, "number", strconv.Itoa(number), "type", itemType, "issue", strconv.Itoa(target), "filer", filer), "", repoFull, number)
	jsonResponse(w, repoItemDecisionResponse{OK: true, Repo: repoFull, Number: number, Decision: repoItemDecisionReleaseFiledForHelp, Status: "released",
		Result: filedForHelpReleaseResult(repoFull, number, itemType, target, filer)})
}

// filedForHelpReleaseResult is the row result of a release: what changed on
// GitHub, and who moves next.
func filedForHelpReleaseResult(repoFull string, number int, itemType string, issue int, filer string) *RowActionResult {
	out := &RowActionResult{Action: rowActionReleasedToFiler, Target: rowActionTarget(repoFull, itemType, number)}
	ref := "#" + strconv.Itoa(issue)
	out.Outcome = "Released " + ref + " to `" + filer + "`: the filed-for-help marker is removed and a note naming you is on the issue."
	if itemType == rowActionTargetPR {
		out.Next = "The merge gate reads " + ref + " again on its next pass and stops holding this PR for it."
	} else {
		out.Next = "`" + filer + "` may claim it on its next pass; the row moves when it does."
	}
	return out
}

// filedForHelpReleaseKey keys a release by repository and issue.
func filedForHelpReleaseKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// noteFiledForHelpReleased remembers that a maintainer released repo#number
// at, so the tracker drops the marker from the row at once instead of when
// the next issue poll reads the edited body.
func (s *Server) noteFiledForHelpReleased(repo string, number int, at time.Time) {
	s.filedForHelpReleases.Store(filedForHelpReleaseKey(repo, number), at)
	s.invalidateStageTrackerCache()
}

// filedForHelpReleasedSince reports whether a maintainer released repo#number
// after the cached issue was read (updatedAt, GitHub's last activity on it;
// zero when unknown) and within filedForHelpReleaseShadow of now. An issue
// read after the release carries the body as it is now, whatever it says.
func (s *Server) filedForHelpReleasedSince(repo string, number int, updatedAt, now time.Time) bool {
	key := filedForHelpReleaseKey(repo, number)
	v, ok := s.filedForHelpReleases.Load(key)
	if !ok {
		return false
	}
	at, _ := v.(time.Time)
	if now.Sub(at) > filedForHelpReleaseShadow {
		s.filedForHelpReleases.Delete(key)
		return false
	}
	return updatedAt.IsZero() || updatedAt.Before(at)
}
