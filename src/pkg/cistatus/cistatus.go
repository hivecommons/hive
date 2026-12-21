// Package cistatus holds commit-CI reason predicates shared by pkg/github
// (which produces the reasons) and pkg/stageengine (which classifies them
// into PR stages). pkg/github imports pkg/stageengine, so the predicate
// cannot live in either without one copying the other
// (hivecommons/hive#13823).
//
// This package has no hive imports so anything may use it.
package cistatus

import "strings"

// ReasonIsPending reports whether a commit-CI skip reason means the checks
// are still running or not yet reported, as opposed to failing.
func ReasonIsPending(reason string) bool {
	return strings.HasPrefix(reason, "ci-reporting-stalled:") ||
		strings.HasPrefix(reason, "ci-reporting-unverified:") ||
		strings.HasSuffix(reason, "-pending") ||
		strings.HasPrefix(reason, "pending: ") ||
		strings.HasPrefix(reason, "required-check-missing:") ||
		strings.HasPrefix(reason, "required-check-missing-unpublished:")
}

const (
	// EventPullRequestTarget is the workflow event GitHub blocks by default in
	// public repositories from 2026-12-02.
	EventPullRequestTarget = "pull_request_target"
	// ConclusionStartupFailure is the conclusion of a workflow run that never
	// started a job.
	ConclusionStartupFailure = "startup_failure"
)

// BlockedPullRequestTargetRun reports whether a workflow run with this event
// and conclusion is the shape GitHub's default `pull_request_target` block
// leaves behind: a completed run of event pull_request_target, conclusion
// startup_failure, and zero jobs. Only event and conclusion are checked here
// (a startup_failure never starts a job); callers that need the zero-job
// guarantee, such as the merge CI gate, also check the job count. Such
// a run says nothing about the commit: it is neutral, never red, and never a
// reason to refuse a merge, file a "CI broken" issue, page an operator or
// dispatch a repair. Required checks are judged only by branch protection's
// required contexts, which report missing on their own if the blocked
// workflow was one of them.
func BlockedPullRequestTargetRun(event, conclusion string) bool {
	return strings.EqualFold(strings.TrimSpace(event), EventPullRequestTarget) &&
		strings.EqualFold(strings.TrimSpace(conclusion), ConclusionStartupFailure)
}
