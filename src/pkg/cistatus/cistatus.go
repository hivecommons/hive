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
	return strings.HasPrefix(reason, CIReportingStalledPrefix) ||
		strings.HasPrefix(reason, CIReportingUnverifiedPrefix) ||
		strings.HasSuffix(reason, "-pending") ||
		strings.HasPrefix(reason, "pending: ") ||
		IsRequiredCheckMissing(reason)
}

// ReasonAwaitsCheck reports whether a commit-CI reason means the head is
// still waiting on a check result: the checks are running, queued or not
// yet reported — ReasonIsPending's set, plus the required-check-pending
// reasons, which ReasonIsPending does not spell — minus the one member of
// that set whose check has provably stopped. A check whose reporting could
// not be read (ci-reporting-unverified:) stays in — an API refusal or an
// unverified re-run says nothing about whether the check finished, so what
// a running check keeps it keeps too — while a confirmed reporting stall
// (ci-reporting-stalled:) is out: a terminal workflow still reporting an
// unfinished blocking check, past the propagation grace, is not running
// and cannot finish without an owner-authorized rerun, so it ends what a
// running check keeps (the fix-task keep of hivecommons/hive#27141).
func ReasonAwaitsCheck(reason string) bool {
	if strings.HasPrefix(reason, CIReportingStalledPrefix) {
		return false
	}
	return ReasonIsPending(reason) || strings.HasPrefix(reason, RequiredCheckPendingPrefix)
}

const (
	// CIReportingStalledPrefix opens the reason pkg/github's ciReportingReason
	// writes for a confirmed stall: a terminal workflow still reporting an
	// unfinished blocking check, past the propagation grace.
	CIReportingStalledPrefix = "ci-reporting-stalled:"
	// CIReportingUnverifiedPrefix opens the reason pkg/github's
	// ciReportingReason writes when a check's reporting could not be
	// verified: an API refusal on the head or workflow-run read, or a re-run
	// whose owning workflow is not yet verified. The check's state is
	// unknown, never green or red.
	CIReportingUnverifiedPrefix = "ci-reporting-unverified:"
	// RequiredCheckPendingPrefix opens the reason pkg/github/commit_ci.go
	// writes for a required check that is still running on the head. It is
	// ReasonIsPending's missing member: the reason does not end in
	// "-pending" once the check's name follows the colon, so the stage
	// engine spells it out beside cistatus.ReasonIsPending
	// (derive_pr_classify.go), and so does ReasonAwaitsCheck.
	RequiredCheckPendingPrefix = "required-check-pending:"
)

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
