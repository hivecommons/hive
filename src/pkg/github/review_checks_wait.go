package github

import "strings"

// ReviewWaitsForChecks reports whether the head's checks have not finished,
// so its review waits (review.spare_ci_pending, hivecommons/hive#27819). The
// planner, the reviewer lane and the relay offer all ask this one question.
//
// When the base's required checks are known, only they count: a slow
// optional check does not hold a review back, and a required check that has
// not reported yet does. When they are not known, any check the merge policy
// does not ignore counts while it runs. A definitely failed check is a
// different answer (ReviewBlockingChecks), and a repository with no checks
// has nothing to wait for.
//
// One head never waits here: a head whose workflow runs GitHub holds until a
// maintainer approves them. Its checks cannot start until somebody has looked
// at the change, so waiting for them would wait forever.
func (pr PullRequest) ReviewWaitsForChecks() bool {
	a := pr.CIActivity
	head := strings.TrimSpace(pr.HeadSHA)
	if a == nil || head == "" {
		return pr.reviewChecksRunningByStatus()
	}
	if !strings.EqualFold(strings.TrimSpace(a.Head), head) {
		// The checks on record belong to an earlier commit.
		return true
	}
	if a.WorkflowApproval != nil && a.WorkflowApproval.Pending > 0 {
		return false
	}
	if a.RequiredKnown && len(a.Required) > 0 {
		return a.requiredChecksUnfinished()
	}
	if len(a.Checks) == 0 {
		return pr.reviewChecksRunningByStatus()
	}
	for _, check := range a.Checks {
		if check.State != "completed" && !isIgnorableCICheck(check.Name) {
			return true
		}
	}
	return false
}

// reviewChecksRunningByStatus is the answer for a record that carries no
// per-check evidence: checks are running, or pending with at least one real
// check run seen.
func (pr PullRequest) reviewChecksRunningByStatus() bool {
	return pr.CIChecksRunning ||
		(strings.EqualFold(pr.CIStatus, ReviewQueueCIPending) && pr.CIRealCheckRunsKnown && pr.CIRealCheckRuns > 0)
}

// requiredChecksUnfinished reports whether a required check is still running
// or has not reported. Merge gates such as Tide are skipped: they wait for
// the review themselves. A required context that is absent while the commit
// statuses were not read may be a status the hive has not seen, so it counts
// only when no required check reported at all.
func (a *PRCIActivity) requiredChecksUnfinished() bool {
	missing, reported := false, false
	for _, name := range a.Required {
		if isMetaCheck(name) {
			continue
		}
		runs := a.ChecksForRequired(name)
		if len(runs) == 0 {
			missing = true
			continue
		}
		reported = true
		for _, run := range runs {
			if run.State != "completed" && run.State != "unknown" {
				return true
			}
		}
	}
	return missing && (a.StatusesKnown || !reported)
}
