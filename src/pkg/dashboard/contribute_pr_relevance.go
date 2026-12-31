package dashboard

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// reportedPRAssignmentSkew is how far before the task's assignment a reported
// PR's GitHub creation time may fall and still count as opened for the task.
// It absorbs clock skew between the hub and GitHub; it is not a grace period
// for older work.
const reportedPRAssignmentSkew = 2 * time.Minute

// reportedPRUnrelatedReason is the PRVerification.Reason a completion's PR
// carries after unrelatedReportedPR downgraded it.
const reportedPRUnrelatedReason = "PR predates the assignment and does not claim the dispatched issue"

// unrelatedReportedPR reports whether a verified completion PR is not the work
// of the dispatched issue task (hivecommons/hive#19985).
//
// The relay scrapes the PR URL out of the agent's terminal output, and
// VerifyReportedPR only checks the base repo and the author. A contributor who
// reported "blocked: waits on my PR #19984" therefore had #19984, their own
// open PR for a different issue, verified as the task's PR. A verified PR
// overrides the blocked verdict, so the hub appended `Fixes #19985` to #19984,
// recorded it as #19985's covering PR and moved #19985 to covered-by-pr. When
// #19984 closed, the claim was released and the issue fell back to actionable
// (the tracker's `regressed`), with no `blocked` label.
//
// A PR is treated as unrelated only when both hold: GitHub created it before
// the task was assigned (minus reportedPRAssignmentSkew), and its text does
// not claim the issue as its work (prTextClaimsIssueForTask). A PR opened
// during the task, or an older PR that already says it is for this issue (a
// re-dispatch that pushes to the contributor's existing PR), keeps its
// verification. With no assignment time (an adopted task) or no creation time
// there is nothing to compare, so the PR is left alone.
//
// Claiming, not merely naming, is the bar for an older PR
// (hivecommons/hive#29204): a contributor's PR for issue A mentioned issue B
// in passing, as work that remains ("which needs the workflow wiring (#1760)
// or a manual run"), the relay scraped its URL into the completion for B, and
// because a bare `#N` counted as a reference the hub appended `Fixes #B` to
// it, recorded it as B's covering PR and shipped a verdict. When it merged,
// GitHub closed B with its work not done and a person had to reopen it. A PR
// that predates the task must say it is for the issue — a closing keyword, a
// reference idiom, a title mention, an issue URL or the branch number —
// before the hub credits it; a PR opened during the task still counts with
// any mention, or none at all (hivecommons/hive#14763).
func unrelatedReportedPR(pr ghpkg.PRVerification, task *WSTaskAssign, assignedAt time.Time) bool {
	if !pr.Verified || task == nil || task.Kind != "issue" || task.Number <= 0 {
		return false
	}
	if task.SourceType != "" && task.SourceType != "github" {
		return false
	}
	if assignedAt.IsZero() || pr.CreatedAt.IsZero() {
		return false
	}
	if !pr.CreatedAt.Before(assignedAt.Add(-reportedPRAssignmentSkew)) {
		return false
	}
	return !prTextClaimsIssueForTask(pr, task.Repo, task.Number)
}

// reportedPRBlockedReason is the PRVerification.Reason a completion's PR
// carries after dropPRBesideBlocked downgraded it.
const reportedPRBlockedReason = "PR predates the assignment and the worker reports blocked"

// dropPRBesideBlocked downgrades a verified completion PR that was there
// before the task when the worker reports blocked: a blocked worker did not
// open it, even when GitHub's clock puts it within reportedPRAssignmentSkew
// (hivecommons/hive#27924).
func dropPRBesideBlocked(task *WSTaskAssign, pr ghpkg.PRVerification, reported string, assignedAt time.Time) ghpkg.PRVerification {
	if reported != completionVerdictBlocked || !pr.Verified || pr.Merged || task == nil || task.Kind != "issue" {
		return pr
	}
	if assignedAt.IsZero() || pr.CreatedAt.IsZero() || !pr.CreatedAt.Before(assignedAt) {
		return pr
	}
	pr.Verified = false
	pr.Reason = reportedPRBlockedReason
	return pr
}

// blockedBesideDraft reports whether an issue task's worker left an unmerged
// draft and reported blocked.
func blockedBesideDraft(task *WSTaskAssign, pr ghpkg.PRVerification, reported string) bool {
	return reported == completionVerdictBlocked && pr.Verified && pr.NeverMerges && !pr.Merged && task != nil && task.Kind == "issue"
}

// prIssueRefRE matches `#N`, `owner/repo#N` and `.../owner/repo/issues/N`
// references, capturing the optional owner/repo and the number.
var prIssueRefRE = regexp.MustCompile(`(?:([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)#|(?:^|[^A-Za-z0-9_./-])#|([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/)([0-9]+)`)

// prBranchNumberRE matches whole numbers in a head branch name.
var prBranchNumberRE = regexp.MustCompile(`[0-9]+`)

// prTextReferencesIssue reports whether the PR's title or body names issue n
// of repo as `#n`, `repo#n` or a `repo/issues/n` URL, or its head branch
// carries n as a whole number (`scanner/fix-19985`). A reference that names
// another repository does not count.
func prTextReferencesIssue(pr ghpkg.PRVerification, repo string, n int) bool {
	num := strconv.Itoa(n)
	for _, text := range []string{pr.Title, pr.Body} {
		for _, m := range prIssueRefRE.FindAllStringSubmatch(text, -1) {
			if m[3] != num {
				continue
			}
			named := m[1]
			if named == "" {
				named = m[2]
			}
			if named == "" || repo == "" || strings.EqualFold(named, repo) {
				return true
			}
		}
	}
	for _, m := range prBranchNumberRE.FindAllString(pr.HeadRef, -1) {
		if m == num {
			return true
		}
	}
	return false
}

// prTextClaimsIssueForTask reports whether the PR's text says the issue is its
// work rather than mentioning it in passing (hivecommons/hive#29204). It does
// when the title or body carries a closing keyword for the issue
// (`Fixes #N`, also the bounded prose form), one of the reference idioms
// (`Refs #N`, `Part of #N`, …), a title mention of any form, an
// `owner/repo/issues/n` URL in the body, or the issue's number as a whole
// number in the head branch. A bare `#N` tucked into a body sentence about
// other work — "which needs the workflow wiring (#1760) or a manual run" —
// names the issue as work that remains, not as this PR's work, and does not
// count.
func prTextClaimsIssueForTask(pr ghpkg.PRVerification, repo string, n int) bool {
	if n <= 0 {
		return false
	}
	// URLs are stripped before the keyword parsers run, so a body whose only
	// link to the issue is its URL is checked separately below.
	text := pr.Title + "\n\n" + pr.Body
	if _, ok := ghpkg.FindClosingKeywordReference(text, repo, repo, n); ok {
		return true
	}
	for _, ref := range ghpkg.ParseReferencedIssues(text, repo) {
		if ref.Issue == n && strings.EqualFold(ref.Repo, repo) {
			return true
		}
	}
	// A title is short and written deliberately: any form of reference in it
	// counts, a bare `(#N)` included. In the body only a fully qualified
	// `owner/repo#N` or an issue URL does; a bare `#N` there is prose.
	if prTextMentionNamesIssue(pr.Title, repo, n, true) || prTextMentionNamesIssue(pr.Body, repo, n, false) {
		return true
	}
	num := strconv.Itoa(n)
	for _, m := range prBranchNumberRE.FindAllString(pr.HeadRef, -1) {
		if m == num {
			return true
		}
	}
	return false
}

// prTextMentionNamesIssue reports whether text references issue n of repo in
// the forms prIssueRefRE knows. anyForm also counts a bare `#N`; otherwise
// only a reference that names the repository (`owner/repo#N` or an
// `owner/repo/issues/n` URL) does, so a bare number inside body prose is left
// to the keyword checks of prTextClaimsIssueForTask.
func prTextMentionNamesIssue(text, repo string, n int, anyForm bool) bool {
	num := strconv.Itoa(n)
	for _, m := range prIssueRefRE.FindAllStringSubmatch(text, -1) {
		if m[3] != num {
			continue
		}
		named := m[1]
		if named == "" {
			named = m[2]
		}
		if named == "" && !anyForm {
			continue
		}
		if named == "" || repo == "" || strings.EqualFold(named, repo) {
			return true
		}
	}
	return false
}

// dropUnrelatedReportedPR downgrades a verified completion PR that
// unrelatedReportedPR rejects to unverified, so it earns no shipped verdict,
// no claim, no `Fixes #N` edit and no trust credit, and the relay's own
// verdict (blocked, needs-decision, no-work) stands.
func (h *ContributeWSHub) dropUnrelatedReportedPR(task *WSTaskAssign, pr ghpkg.PRVerification, prURL, username string, assignedAt time.Time) ghpkg.PRVerification {
	if !unrelatedReportedPR(pr, task, assignedAt) {
		return pr
	}
	if h != nil && h.logger != nil {
		// Info, not Warn (#23597): dropping a pane-scraped PR that predates
		// the assignment is the #19985 relevance guard working as designed
		// (e.g. a no_work_needed completion citing a merged PR the agent
		// researched), not a hub fault, and the downgrade is already recorded
		// on the task-run log, timeline and completion summary. At Warn, five
		// such completions in 10m tripped slogfeed's unclassified_error_repeated
		// self-report.
		h.logger.Info("[contribute-ws] reported PR NOT counted for the task: it predates the assignment and does not claim the issue",
			"repo", task.Repo, "issue", task.Number, "pr_url", prURL, "username", username,
			"pr_created_at", pr.CreatedAt, "assigned_at", assignedAt)
	}
	pr.Verified = false
	pr.Reason = reportedPRUnrelatedReason
	return pr
}
