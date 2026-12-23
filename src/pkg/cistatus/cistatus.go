// Package cistatus holds commit-CI reason predicates shared by pkg/github
// (which produces the reasons) and pkg/stageengine (which classifies them
// into PR stages). pkg/github imports pkg/stageengine, so the predicate
// cannot live in either without one copying the other
// (hivecommons/hive#13823).
//
// This package imports no package that imports it back, so anything may use
// it. Its one non-stdlib dependency is pkg/checkdrift, itself a leaf.
package cistatus

import (
	"strings"

	"github.com/hivecommons/hive/pkg/checkdrift"
)

// ReasonIsPending reports whether a commit-CI skip reason means the checks
// are still running or not yet reported, as opposed to failing.
func ReasonIsPending(reason string) bool {
	return strings.HasPrefix(reason, "ci-reporting-stalled:") ||
		strings.HasPrefix(reason, "ci-reporting-unverified:") ||
		strings.HasSuffix(reason, "-pending") ||
		strings.HasPrefix(reason, "pending: ") ||
		IsRequiredCheckMissing(reason)
}

const (
	// RequiredCheckMissingPrefix is the commit-CI reason for a required
	// context with no result on the head.
	RequiredCheckMissingPrefix = "required-check-missing:"
	// RequiredCheckMissingUnpublishedPrefix is the same reason when the
	// required-check drift guard found that no workflow publishes the
	// context. It is a refinement of RequiredCheckMissingPrefix, so every
	// consumer of the bare prefix must match it too.
	RequiredCheckMissingUnpublishedPrefix = "required-check-missing-unpublished:"
)

// CutRequiredCheckMissing returns the missing context named by a
// required-check-missing reason, in either its bare or its drift-refined
// (`-unpublished`) form, and whether the reason had that shape. A reason
// without either prefix cuts to the empty string, never to itself.
func CutRequiredCheckMissing(reason string) (string, bool) {
	if missing, ok := strings.CutPrefix(reason, RequiredCheckMissingUnpublishedPrefix); ok {
		return missing, true
	}
	if missing, ok := strings.CutPrefix(reason, RequiredCheckMissingPrefix); ok {
		return missing, true
	}
	return "", false
}

// IsRequiredCheckMissing reports whether reason is a required-check-missing
// reason in either form (see CutRequiredCheckMissing).
func IsRequiredCheckMissing(reason string) bool {
	_, ok := CutRequiredCheckMissing(reason)
	return ok
}

// RequiredCheckMissingReason returns the required-check-missing reason for
// the missing context, refined to the -unpublished form when the checkdrift
// snapshot has proved no workflow publishes it for repo (owner/repo). It is
// the one constructor for the reason, so the drift refinement cannot be
// forgotten at a construction site (hivecommons/hive#25813 review).
func RequiredCheckMissingReason(repo, missing string) string {
	if checkdrift.Unsatisfiable(repo, missing) {
		return RequiredCheckMissingUnpublishedPrefix + missing
	}
	return RequiredCheckMissingPrefix + missing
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
