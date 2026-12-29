package github

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// ReviewCheckLimits bound how long a review waits for a head's checks
// (review.checks_max_wait and review.no_checks_wait).
type ReviewCheckLimits struct {
	// Max is how long checks that are running, missing or unreadable hold a
	// review back; zero or negative means for as long as they are.
	Max time.Duration
	// NoChecks is how long a head with no check at all waits for one to
	// appear, so a snapshot taken right after a push does not read as "this
	// repository has no CI".
	NoChecks time.Duration
}

// ReviewCheckWait is whether a head's review waits for its checks, and why.
type ReviewCheckWait struct {
	Waiting bool
	// Cause names what the head waits for, or what was still unfinished when
	// the wait ran out (Overdue). Empty when the checks are finished.
	Cause string
	// Since is when the hive first saw the head; zero when it did not record
	// that.
	Since time.Time
	// Overdue is true when the review starts although Cause still holds.
	Overdue bool
}

// Reason is one sentence for the row, the queue and the log.
func (w ReviewCheckWait) Reason(now time.Time) string {
	if w.Cause == "" {
		return ""
	}
	age := ""
	if !w.Since.IsZero() {
		age = fmt.Sprintf(" for %s", now.Sub(w.Since).Truncate(time.Minute))
	}
	if w.Overdue {
		return "reviewed without finished checks: " + w.Cause + age
	}
	return "review waits for the checks: " + w.Cause + age
}

// ReviewCheckWait decides whether the head's review waits for its checks
// (review.spare_ci_pending, hivecommons/hive#27819). The planner, the reviewer
// lane and the relay offer all ask this one question, through
// LiveReviewCheckWait.
//
// When the base's required checks are known, only they count: a slow optional
// check does not hold a review back, and a required check that has not
// reported does. When they are not known, any check the merge policy does not
// ignore counts while it runs. A definitely failed check is a different answer
// (ReviewBlockingChecks).
//
// A head whose checks somebody must approve first (GitHub's held workflow
// runs, or Prow's needs-ok-to-test) does not wait for the checks that cannot
// start, because they may never start until the change has been looked at. It
// still waits for the ones that are running.
func (pr PullRequest) ReviewCheckWait(limits ReviewCheckLimits, now time.Time) ReviewCheckWait {
	since := pr.headSeenOr()
	cause, limit := pr.unfinishedChecks(limits)
	out := ReviewCheckWait{Cause: cause, Since: since}
	if cause == "" {
		return out
	}
	if cause == reviewCheckCauseNone || cause == reviewCheckCauseUnread {
		// Absence of evidence only holds a head whose age is known.
		if since.IsZero() {
			return ReviewCheckWait{}
		}
	}
	if cause == reviewCheckCauseNone && (limit <= 0 || now.Sub(since) >= limit) {
		// Nothing appeared in time: the repository has no CI for this head.
		return ReviewCheckWait{}
	}
	out.Overdue = limit > 0 && !since.IsZero() && now.Sub(since) >= limit
	out.Waiting = !out.Overdue
	return out
}

const (
	reviewCheckCauseNone    = "no check has started yet"
	reviewCheckCauseUnread  = "the checks could not be read"
	reviewCheckCauseNewHead = "a new commit's checks have not been read yet"
	reviewCheckCauseRunning = "checks still running"
)

// unfinishedChecks names what is unfinished on the head, or "", and the limit
// that applies to it.
func (pr PullRequest) unfinishedChecks(limits ReviewCheckLimits) (string, time.Duration) {
	a := pr.CIActivity
	if a == nil {
		switch {
		case pr.CIChecksRunning, pr.CIStatus == ReviewQueueCIPending && pr.CIRealCheckRuns > 0:
			return reviewCheckCauseRunning, limits.Max
		case pr.CIRealCheckRunsKnown && pr.CIRealCheckRuns == 0:
			return pr.noChecks(limits)
		case !pr.CIRealCheckRunsKnown && (pr.CIStatus == "" || pr.CIStatus == ReviewQueueCIPending):
			return reviewCheckCauseUnread, limits.Max
		}
		return "", 0
	}
	if !strings.EqualFold(strings.TrimSpace(a.Head), strings.TrimSpace(pr.HeadSHA)) {
		return reviewCheckCauseNewHead, limits.Max
	}
	if a.RequiredKnown && len(a.Required) > 0 {
		return pr.unfinishedRequiredChecks(), limits.Max
	}
	real := 0
	for _, check := range a.Checks {
		if isMetaCheck(check.Name) {
			continue
		}
		real++
		if check.State != "completed" && !isIgnorableCICheck(check.Name) {
			return reviewCheckCauseRunning + ": " + check.Name, limits.Max
		}
	}
	if real == 0 {
		return pr.noChecks(limits)
	}
	return "", 0
}

func (pr PullRequest) noChecks(limits ReviewCheckLimits) (string, time.Duration) {
	if pr.checksNeedApproval() {
		return "", 0
	}
	return reviewCheckCauseNone, limits.NoChecks
}

// unfinishedRequiredChecks names the required check that is still running or
// has not reported. Merge gates such as Tide are skipped: they wait for the
// review themselves. A required context that is absent while the commit
// statuses were not read may be a status the hive has not seen, so it counts
// only when no required check reported at all.
func (pr PullRequest) unfinishedRequiredChecks() string {
	a := pr.CIActivity
	missing, reported := "", false
	for _, name := range a.Required {
		if isMetaCheck(name) {
			continue
		}
		runs := a.ChecksForRequired(name)
		if len(runs) == 0 {
			if missing == "" {
				missing = name
			}
			continue
		}
		reported = true
		for _, run := range runs {
			if run.State != "completed" && run.State != "unknown" {
				return reviewCheckCauseRunning + ": " + name
			}
		}
	}
	if missing == "" || (reported && !a.StatusesKnown) || pr.checksNeedApproval() {
		return ""
	}
	return "required check not reported: " + missing
}

// Prow's trigger plugin puts needs-ok-to-test on a pull request whose jobs it
// will not start until a member comments /ok-to-test, and swaps it for
// ok-to-test then.
const (
	prowNeedsOKToTestLabel = "needs-ok-to-test"
	prowOKToTestLabel      = "ok-to-test"
)

// checksNeedApproval reports whether checks on this head cannot start until
// somebody approves them, on GitHub or in Prow.
func (pr PullRequest) checksNeedApproval() bool {
	if a := pr.CIActivity; a != nil && a.WorkflowApproval != nil && a.WorkflowApproval.Pending > 0 {
		return true
	}
	needs := false
	for _, l := range pr.Labels {
		switch strings.ToLower(strings.TrimSpace(l)) {
		case prowOKToTestLabel:
			return false
		case prowNeedsOKToTestLabel:
			needs = true
		}
	}
	return needs
}

// headSeenOr is when the hive first saw this head, else the pull request's
// last update, which is never earlier than the push, else its creation.
func (pr PullRequest) headSeenOr() time.Time {
	for _, at := range []time.Time{pr.HeadSeenAt, pr.UpdatedAt} {
		if !at.IsZero() {
			return at
		}
	}
	return pr.CreatedAt
}

// reviewHeadSeenPruneAfter drops heads no enumeration has listed this long.
const reviewHeadSeenPruneAfter = 7 * 24 * time.Hour

// reviewHeadSightings remembers when each head was first listed. It is in
// memory: after a restart a head's clock starts from the pull request's last
// update, which can only make a wait longer, by at most one limit.
var reviewHeadSightings = struct {
	sync.Mutex
	first, last map[string]time.Time
}{first: map[string]time.Time{}, last: map[string]time.Time{}}

// StampReviewHeadSeen sets HeadSeenAt on each pull request: the last update
// GitHub reported when the hive first listed the head, or that moment itself
// when the update is absent or ahead of this host's clock. Later comments and
// labels do not move it.
func StampReviewHeadSeen(prs []PullRequest, now time.Time) {
	s := &reviewHeadSightings
	s.Lock()
	defer s.Unlock()
	for i := range prs {
		pr := &prs[i]
		if pr.HeadSHA == "" {
			continue
		}
		key := strings.ToLower(fmt.Sprintf("%s#%d@%s", pr.Repo, pr.Number, pr.HeadSHA))
		if s.first[key].IsZero() {
			s.first[key] = now
			if !pr.UpdatedAt.IsZero() && pr.UpdatedAt.Before(now) {
				s.first[key] = pr.UpdatedAt
			}
		}
		s.last[key] = now
		pr.HeadSeenAt = s.first[key]
	}
	for key, at := range s.last {
		if now.Sub(at) > reviewHeadSeenPruneAfter {
			delete(s.last, key)
			delete(s.first, key)
		}
	}
}
