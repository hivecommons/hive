package github

import (
	"strings"
	"time"
)

// reviewChecksSettle is how long after its last check finished a head waits
// when the required checks are not known: a workflow registers its next job
// only once the one before it is done.
const reviewChecksSettle = 30 * time.Second

const (
	reviewCheckCauseFailed  = "a check failed since the last full read"
	reviewCheckCauseSettled = "checks finished a moment ago, more may start"
)

// LiveReviewCheckWait is ReviewCheckWait on the newest check results the hive
// holds for the head: the last listing with every check GitHub delivered since
// laid over it, which is what the activity monitor counts. The enumeration
// snapshot alone is minutes old, so a head whose checks have finished would
// stay withheld and the reviewer pool would be sized on work that is already
// there but not offered (hivecommons/hive#28031).
//
// Deliveries alone cannot show that a head is finished, because they name only
// the checks that have reported. Without a listing of the head the snapshot
// decides.
func (pr PullRequest) LiveReviewCheckWait(repo string, limits ReviewCheckLimits, now time.Time) ReviewCheckWait {
	live, listed := sharedCIEvidence().listedEvidence(repo, pr.HeadSHA, pr.CIActivity)
	if !listed {
		return pr.ReviewCheckWait(limits, now)
	}
	snapshot := pr
	pr.CIActivity = live
	wait := pr.ReviewCheckWait(limits, now)
	if wait.Waiting {
		return wait
	}
	// The snapshot has not judged this failure, so the row does not read as red
	// yet. The next full read sends it to rework.
	if name := pr.failureUnseenBy(snapshot.CIActivity); name != "" {
		return ReviewCheckWait{Waiting: true, Cause: reviewCheckCauseFailed + ": " + name, Since: wait.Since}
	}
	if wait.Cause == "" && !(live.RequiredKnown && len(live.Required) > 0) &&
		now.Sub(live.lastCheckFinished()) < reviewChecksSettle && snapshot.ReviewCheckWait(limits, now).Waiting {
		return ReviewCheckWait{Waiting: true, Cause: reviewCheckCauseSettled, Since: wait.Since}
	}
	return wait
}

// failureUnseenBy names a failed check that holds a review back and that the
// snapshot's own check list does not carry as finished, or "".
func (pr PullRequest) failureUnseenBy(snapshot *PRCIActivity) string {
	a := pr.CIActivity
	seen := func(check PRActivityCheck) bool {
		if snapshot == nil || !strings.EqualFold(snapshot.Head, a.Head) {
			return false
		}
		for _, old := range snapshot.Checks {
			if old.State != "completed" || !sameCheckIdentity(old, check) || old.Conclusion != check.Conclusion {
				continue
			}
			if old.ID == check.ID || old.ID == 0 || check.ID == 0 {
				return true
			}
		}
		return false
	}
	checks := a.Checks
	if a.RequiredKnown && len(a.Required) > 0 {
		checks = nil
		for _, name := range a.Required {
			checks = append(checks, a.ChecksForRequired(name)...)
		}
	}
	for _, check := range checks {
		if check.State != "completed" || !checkConclusionIsRed(check.Conclusion) || seen(check) ||
			isMetaCheck(check.Name) || IsSquashSignoffCheck(check.Name) {
			continue
		}
		if len(withoutHeldPolicyChecks(pr.Labels, nonIgnorableChecks([]string{check.Name}))) > 0 {
			return check.Name
		}
	}
	return ""
}

// lastCheckFinished is when the newest finished check ended; zero when none
// says.
func (a *PRCIActivity) lastCheckFinished() time.Time {
	var last time.Time
	for _, check := range a.Checks {
		if check.State == "completed" && !isMetaCheck(check.Name) && check.Since != nil && check.Since.After(last) {
			last = *check.Since
		}
	}
	return last
}
