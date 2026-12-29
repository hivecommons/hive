package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A worker's "nothing to change", or worker turns that ended without a commit,
// is a question only while something concrete still blocks the pull request. On a head that merges cleanly, with no red
// check and no change request, it is the answer: the fix is done, and the pull
// request goes on to review or the merge queue (hivecommons/hive#28236).

// simpleNothingLeftToFix reports that a worker found nothing to change on the
// row's current head, or that the turns on it are spent without a commit, and
// that the hive's own listing shows nothing to push for. The stage reason
// the row was queued for can predate the head, so a recorded conflict does not
// count here, nor a recorded red check once the listing has a newer CI result.
// A head the hive has not listed says nothing.
func (s *Server) simpleNothingLeftToFix(it StageTrackerItem, claims *clankerLaneClaimStore) bool {
	if it.Kind != "pr" || it.Head == "" || s.simpleWorkflowsFinding(it) != "" {
		return false // the last: a workflow change is owed that no worker can push
	}
	rec, ok := s.standingNoWork(claims, it.Repo, it.Number, it.Head)
	if ok && rec.Outcome != clankerLaneOutcomeNoWorkNeeded || !ok && !s.simpleHeadTurnsSpent(it) {
		return false
	}
	repo := s.canonicalLaneRepo(it.Repo)
	pr, listed := s.listedPR(repo, it.Number)
	if !listed || !strings.EqualFold(pr.HeadSHA, it.Head) {
		return false
	}
	sig := clankerLaneHeadSignalsOf(pr)
	if sig.Conflict || len(sig.ChangesRequestedBy) > 0 || len(sig.FailedSoFar) > 0 || len(sig.CutOff) > 0 ||
		(len(sig.Checks) > 0 && sig.Checks[0] == "failure") || stageTrackerRedOnHead(it) {
		return false
	}
	recorded := stageTrackerReworkDefects(StageTrackerItem{Head: it.Head, Reason: it.Reason, ReasonHead: it.ReasonHead})
	if recorded.CheckFailing && len(sig.Checks) == 0 && !pr.CIChecksRunning {
		return false // the listing has no CI result that says the recorded red is over
	}
	if req, stands := s.standingDirection(it); stands && !req.Delegated {
		return false // a person's instruction: only that person can say it is done
	}
	if a := it.ReviewActivity; a != nil && strings.EqualFold(a.Head, it.Head) {
		if a.State == reviewStateChangesRequested {
			return false
		}
		if a.State == reviewStateApproved {
			return true
		}
	}
	// No finished review to go by: a change request recorded for this head
	// counts.
	return !recorded.ChangesRequested
}

// standingDirection is the newest change request or `/hive decision` recorded
// for the row's current head; an approval is none.
func (s *Server) standingDirection(it StageTrackerItem) (review.HumanChangeRequest, bool) {
	req, ok := repoItemDecisionChangeRequests().For(s.canonicalLaneRepo(it.Repo), it.Number, it.Head)
	return req, ok && !req.IsApproval()
}

// simpleSettleNothingLeft puts away, on a head with nothing left to fix, what
// would keep the pull request waiting for a push nobody owes:
//
//   - The direction the hive gave itself ("make CI green"). While it stands the
//     lanes read it as a change request. A person's own instruction is never
//     taken back, and nothing is while a security flag stands.
//   - The count of spent turns. They were spent on something the head no longer
//     has, so a later conflict or red check starts at zero.
func (s *Server) simpleSettleNothingLeft(it StageTrackerItem, claims *clankerLaneClaimStore, store *stagelabels.Store, now time.Time) {
	if stageTrackerSentinelHeld(it) || !s.simpleNothingLeftToFix(it, claims) || !s.simpleReworkUnheld(it, now) {
		return
	}
	if s.simpleHeadTurnsSpent(it) {
		store.SetReworkRequeue(stagelabels.Key(s.canonicalLaneRepo(it.Repo), it.Number), stagelabels.ReworkRequeue{})
		s.logger.Info("simple workflow: spent turns cleared, the head has nothing left to fix", "repo", it.Repo, "number", it.Number, "head", it.Head)
	}
	req, stands := s.standingDirection(it)
	if !stands || !req.Delegated {
		return
	}
	if err := repoItemDecisionChangeRequests().Forget(req.Repo, req.Number, req.Source, req.SourceID); err != nil {
		s.logger.Warn("simple workflow: the hive's own answered direction was not closed", "repo", it.Repo, "number", it.Number, "error", err)
		return
	}
	s.logger.Info("simple workflow: the hive's own direction closed, nothing is left to change", "repo", it.Repo, "number", it.Number, "head", it.Head)
}
