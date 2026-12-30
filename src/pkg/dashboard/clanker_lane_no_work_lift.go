package dashboard

import (
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/evidence"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

// What lifts a "nothing to change" withhold on an unmoved head
// (hivecommons/hive#26368).
//
// The finding is about the head as the worker saw it. A review that asks for
// changes afterwards, a conflict with the base, or a check that now ends
// differently is new information about the same head, and a fixer must see it.
// The record used to lift only when the head moved, and on these heads nobody
// was going to move it. A re-run that ends the same way is not new.

// clankerLaneHeadSignals is what the hive last listed for a head.
type clankerLaneHeadSignals struct {
	// Checks is the settled CI result: the status, then the failing checks.
	// Empty while any check still runs, which is no result.
	Checks []string `json:"checks,omitempty"`
	// CutOff are the checks that ended without a verdict (checksCutOff).
	CutOff []string `json:"cut_off,omitempty"`
	// FailedSoFar are the checks that had already failed while others still
	// ran. A report was made with these red, so they are not news when CI
	// settles (hivecommons/hive#27929).
	FailedSoFar []string `json:"failed_so_far,omitempty"`
	// Conflict is GitHub's merge conflict with the base.
	Conflict bool `json:"conflict,omitempty"`
	// ChangesRequestedBy are the logins whose latest review asks for changes.
	ChangesRequestedBy []string `json:"changes_requested_by,omitempty"`
}

func clankerLaneHeadSignalsOf(pr ghpkg.PullRequest) clankerLaneHeadSignals {
	sig := clankerLaneHeadSignals{Conflict: prConflictsWithBase(pr), CutOff: checksCutOff(pr)}
	status := strings.ToLower(strings.TrimSpace(pr.CIStatus))
	if !pr.CIChecksRunning && (status == "success" || status == "failure") {
		// The red that needs-human itself causes is not news about the head.
		failing := slices.Clone(ghpkg.WithoutHeldPolicyChecks(pr.Labels, pr.FailingChecks))
		if status == "failure" && len(failing) == 0 && len(pr.FailingChecks) > 0 {
			status = "success"
		}
		slices.Sort(failing)
		sig.Checks = append([]string{status}, slices.Compact(failing)...)
	}
	if pr.CIChecksRunning && status == "failure" {
		failed := slices.Clone(ghpkg.WithoutHeldPolicyChecks(pr.Labels, pr.FailingChecks))
		slices.Sort(failed)
		sig.FailedSoFar = slices.Compact(failed)
	}
	if pr.Protection != nil {
		sig.ChangesRequestedBy = slices.Clone(pr.Protection.ChangesRequestedBy)
		slices.Sort(sig.ChangesRequestedBy)
	}
	return sig
}

// newSignal names what now says since the record was written, "" for nothing.
func (rec clankerLaneNoWork) newSignal(now clankerLaneHeadSignals) string {
	var was clankerLaneHeadSignals
	if rec.Seen != nil {
		was = *rec.Seen
	}
	if now.Conflict && !was.Conflict {
		return "the pull request now conflicts with its base"
	}
	if rec.Seen == nil {
		return ""
	}
	for _, login := range now.ChangesRequestedBy {
		if !slices.Contains(was.ChangesRequestedBy, login) {
			return "a reviewer asked for changes"
		}
	}
	if len(was.Checks) == 0 && len(now.Checks) > 0 && now.Checks[0] == "failure" && !sawAllRed(was.FailedSoFar, now.Checks[1:]) {
		// The worker looked while CI still ran, so it never saw this red
		// (hivecommons/hive#26488).
		return "CI finished red after the worker looked"
	}
	if len(now.Checks) > 0 && len(was.Checks) > 0 && !slices.Equal(now.Checks, was.Checks) {
		return "a check result changed"
	}
	if len(was.CutOff) > 0 && now.CutOff != nil && len(now.CutOff) == 0 && len(now.Checks) > 0 {
		// The status read "success" beside the cancelled check all along.
		return "a check result changed"
	}
	return ""
}

// sawAllRed reports that every check in red had already failed when the
// record's first reading was taken. A reading with no failure saw nothing.
func sawAllRed(seen, red []string) bool {
	if len(seen) == 0 {
		return false
	}
	return !slices.ContainsFunc(red, func(name string) bool { return !slices.Contains(seen, name) })
}

// laneHeadIndex is the open pull requests of one status payload.
type laneHeadIndex struct {
	mu     sync.Mutex
	status *StatusPayload
	prs    map[string]ghpkg.PullRequest
}

// laneHeadIndexes is keyed by server so that Server needs no new field
// (its line numbers are cited by the API reference). One hive runs one.
var laneHeadIndexes sync.Map

func (s *Server) listedPR(repo string, number int) (ghpkg.PullRequest, bool) {
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return ghpkg.PullRequest{}, false
	}
	v, _ := laneHeadIndexes.LoadOrStore(s, &laneHeadIndex{})
	idx := v.(*laneHeadIndex)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.status != status {
		idx.status, idx.prs = status, map[string]ghpkg.PullRequest{}
		for _, r := range status.Repos {
			for _, held := range []bool{true, false} {
				for _, fp := range frontendRepoPRs(r, held) {
					idx.prs[authorOwnedLaneItemKey(r.Full, fp.pr.Number)] = fp.pr
				}
			}
		}
	}
	pr, ok := idx.prs[authorOwnedLaneItemKey(repo, number)]
	return pr, ok
}

// changesRequestedSince reports whether a maintainer's recorded change
// request or a reviewer verdict asking for changes on head is newer than at.
func (s *Server) changesRequestedSince(repo string, number int, head string, at time.Time) bool {
	if req, ok := review.DefaultHumanChangeRequests().Newest(repo, number); ok && req.RecordedAt.After(at) &&
		!strings.EqualFold(req.Kind, review.HumanChangeRequestKindApprove) {
		return true
	}
	verifier, err := s.reviewEvidenceVerifier()
	if err != nil {
		return false
	}
	bundle, err := ghpkg.LoadVerifiedReviewEvidence(ghpkg.ReviewEvidencePath("", repo, number, head), verifier)
	if err != nil || bundle == nil {
		return false
	}
	return bundleAsksForChangesSince(bundle, at)
}

func bundleAsksForChangesSince(bundle *evidence.Bundle, at time.Time) bool {
	for _, v := range trackerLatestBundleVerdicts(bundle) {
		if v.RecordedAt.After(at) && (v.Verdict == "changes_requested" || v.Verdict == "reject") {
			return true
		}
	}
	return false
}

// standingNoWork is the outcome recorded for repo#number at head, unless new
// information about the head lifted it. A superseded report lifts only when
// the head moves: its pull request is the hive's or the owner's to close.
func (s *Server) standingNoWork(claims *clankerLaneClaimStore, repo string, number int, head string) (clankerLaneNoWork, bool) {
	simple := s.simpleWorkflow()
	repo = s.canonicalLaneRepo(repo)
	rec, ok := claims.noWorkAtHead(repo, number, head)
	if ok && rec.Outcome == clankerLaneOutcomeUnmoved && !simple {
		return clankerLaneNoWork{}, false
	}
	if ok && simple && rec.At.Before(s.itemDecidedAt(repo, number)) {
		// A person decided after the worker reported: the report is answered.
		claims.liftNoWork(repo, number, rec)
		return clankerLaneNoWork{}, false
	}
	if !ok || rec.Outcome != clankerLaneOutcomeNoWorkNeeded {
		return rec, ok
	}
	if rec.Expired {
		return clankerLaneNoWork{}, false
	}
	why := ""
	pr, listed := s.listedPR(repo, number)
	if listed && strings.EqualFold(pr.HeadSHA, rec.HeadSHA) {
		now := clankerLaneHeadSignalsOf(pr)
		if why = rec.newSignal(now); why == "" && (rec.Seen == nil || (len(rec.Seen.Checks) == 0 && len(now.Checks) > 0)) {
			// Written before the hive kept what it saw, or while CI ran: the
			// first settled reading is what later ones are compared with.
			claims.noteNoWorkSeen(repo, number, rec, now)
		}
	}
	if why == "" && s.changesRequestedSince(repo, number, rec.HeadSHA, rec.At) {
		why = "a reviewer asked for changes"
	}
	if why == "" {
		// Where failing pull requests are offered again (simple_takeover.go), that
		// pause decides when.
		_, retries := s.prTakeoverLimit()
		if at, owed := s.noWorkReleaseAt(repo, number, rec); owed && !(simple && retries) && !claims.now().Before(at) {
			if claims.expireNoWork(repo, number, rec) {
				slog.Info("lane: nothing-to-change record expired, the pull request still needs work", "repo", repo, "pr", number, "head", rec.HeadSHA, "reports", max(rec.Reports, 1), "after", s.noWorkWindow(rec).String())
			}
			return clankerLaneNoWork{}, false
		}
		return rec, true
	}
	if claims.liftNoWork(repo, number, rec) {
		slog.Info("lane: nothing-to-change record lifted", "repo", repo, "pr", number, "head", rec.HeadSHA, "why", why)
	}
	return clankerLaneNoWork{}, false
}

// conflictSinceTurnsSpent reports that the head rec was written for conflicts
// with its base now and did not when its worker turns were spent. A record
// with no Seen is from a build that did not keep it: it lifts once, and the
// next one says what it saw.
func (s *Server) conflictSinceTurnsSpent(repo string, number int, rec clankerLaneNoWork) bool {
	pr, listed := s.listedPR(repo, number)
	return listed && strings.EqualFold(pr.HeadSHA, rec.HeadSHA) && prConflictsWithBase(pr) && (rec.Seen == nil || !rec.Seen.Conflict)
}

// changeNoWork applies fn to the record for repo#number if it is still rec's:
// the same head and time.
func (st *clankerLaneClaimStore) changeNoWork(repo string, number int, rec clankerLaneNoWork, fn func(key string, cur clankerLaneNoWork)) bool {
	if st == nil {
		return false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if unlock := st.lockLedgerLocked(); unlock != nil {
		defer unlock()
	}
	key := clankerLaneNoWorkKey(repo, number)
	cur, ok := st.noWork[key]
	if !ok || cur.HeadSHA != rec.HeadSHA || !cur.At.Equal(rec.At) {
		return false
	}
	fn(key, cur)
	st.laneSnapshots.invalidate()
	st.persistLocked()
	st.publishNoWorkLocked()
	return true
}

func (st *clankerLaneClaimStore) liftNoWork(repo string, number int, rec clankerLaneNoWork) bool {
	return st.changeNoWork(repo, number, rec, func(key string, _ clankerLaneNoWork) { delete(st.noWork, key) })
}

func (st *clankerLaneClaimStore) noteNoWorkSeen(repo string, number int, rec clankerLaneNoWork, seen clankerLaneHeadSignals) {
	st.changeNoWork(repo, number, rec, func(key string, cur clankerLaneNoWork) {
		cur.Seen = &seen
		st.noWork[key] = cur
	})
}

// publishNoWorkLocked hands the standing no_work_needed heads to the stage
// pass, which re-runs their red CI (auto_merge.ci_rerun). Callers hold st.mu.
func (st *clankerLaneClaimStore) publishNoWorkLocked() {
	heads := make(map[string]string, len(st.noWork))
	for key, rec := range st.noWork {
		if rec.Outcome == clankerLaneOutcomeNoWorkNeeded && !rec.Expired {
			heads[key] = rec.HeadSHA
		}
	}
	ghpkg.PublishNoChangeHeads(heads)
}
