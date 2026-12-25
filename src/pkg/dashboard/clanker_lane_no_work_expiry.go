package dashboard

import (
	"strings"
	"time"
)

// How long one worker's "nothing to change" report may withhold a pull request
// that still needs work (hivecommons/hive#26488).
//
// The report used to stand until the head moved. On a returned pull request
// nobody else is going to move it: hive#26133 sat 18 hours behind a report
// written while its CI still ran, and buzzsaw#329 19 hours behind one that said
// only that the worker may not push to another author's branch. The wait is the
// one an online contributor already gets to push before the hive moves on,
// governor.labels.stage.contributor_grace_online (default 2h). Every further
// report on the same head doubles it, up to clankerLaneNoWorkWindowMax, so a
// head that really needs nothing costs a turn a day at most.

const clankerLaneNoWorkWindowMax = 24 * time.Hour

// noWorkWindow is how long rec withholds its head.
func (s *Server) noWorkWindow(rec clankerLaneNoWork) time.Duration {
	window := s.stageTrackerAdoptionClock().GraceOnline
	limit := max(window, clankerLaneNoWorkWindowMax)
	for n := 1; n < rec.Reports && window < limit; n++ {
		window *= 2
	}
	return min(window, limit)
}

// noWorkReleaseAt is when rec stops withholding its head. owed is false when
// the hive's own listing of the pull request shows nothing left to repair (or
// does not show that head): the report then stands until something changes.
func (s *Server) noWorkReleaseAt(repo string, number int, rec clankerLaneNoWork) (at time.Time, owed bool) {
	if rec.Outcome != clankerLaneOutcomeNoWorkNeeded || s.simpleWorkflow() {
		// In the simple workflow the report asks the owner; no clock ends it.
		return time.Time{}, false
	}
	pr, listed := s.listedPR(repo, number)
	if !listed || !strings.EqualFold(pr.HeadSHA, rec.HeadSHA) {
		return time.Time{}, false
	}
	now := clankerLaneHeadSignalsOf(pr)
	red := len(now.Checks) > 0 && now.Checks[0] == "failure"
	if !now.Conflict && !red && len(now.ChangesRequestedBy) == 0 && !s.changesRequestedSince(repo, number, rec.HeadSHA, time.Time{}) {
		return time.Time{}, false
	}
	return rec.At.Add(s.noWorkWindow(rec)), true
}

// expireNoWork stops rec from withholding its head and keeps its count.
func (st *clankerLaneClaimStore) expireNoWork(repo string, number int, rec clankerLaneNoWork) bool {
	return st.changeNoWork(repo, number, rec, func(key string, cur clankerLaneNoWork) {
		cur.Expired = true
		st.noWork[key] = cur
	})
}

// liftNoWorkForRelease drops whatever nothing-to-push outcome withholds the
// pull request, because an operator released it to every worker.
func (s *Server) liftNoWorkForRelease(repo string, number int) {
	claims, repo := s.clankerLaneClaims(), s.canonicalLaneRepo(repo)
	if rec, ok := claims.noWorkAtHead(repo, number, ""); ok {
		claims.liftNoWork(repo, number, rec)
	}
}
