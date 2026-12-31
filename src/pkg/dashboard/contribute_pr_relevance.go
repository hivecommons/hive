package dashboard

import (
	"regexp"
	"slices"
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
const reportedPRUnrelatedReason = "PR predates the assignment and does not reference the dispatched issue"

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
// the task was assigned (minus reportedPRAssignmentSkew), and it does not say
// it is work on the issue (prTextReferencesIssue). A PR opened during the task, or
// an older PR that already says it is for this issue (a re-dispatch that
// pushes to the contributor's existing PR), keeps its verification. With no
// assignment time (an adopted task) or no creation time there is nothing to
// compare, so the PR is left alone.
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
	return !prTextReferencesIssue(pr, task.Repo, task.Number)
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

// prIssueRefRE matches a `#N` or `owner/repo#N` reference anywhere in a text.
var prIssueRefRE = regexp.MustCompile(`(?:^|[^\w./-])((?:[\w.-]+/[\w.-]+)?#[0-9]+)`)

// prBranchNumberRE matches whole numbers in a head branch name.
var prBranchNumberRE = regexp.MustCompile(`[0-9]+`)

// prIssueURLRE is an issue address, read as `owner/repo#N`.
var prIssueURLRE = regexp.MustCompile(`https?://[^\s/]+/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/issues/([0-9]+)[^\s)\]]*`)

// prStandsAloneRE is a description line that is only an issue reference, with at
// most a word such as "See" or "Issue:" in front of it.
var prStandsAloneRE = regexp.MustCompile(`(?im)^[\s>*+(\[#-]*?(?:(?:see|for|issues?|task|ticket)\s*:?\s+)?((?:[\w.-]+/[\w.-]+)?#[0-9]+)[\s)\].,;:!]*$`)

// prImplementsRE is "implements #N", which the claim parser does not read.
var prImplementsRE = regexp.MustCompile(`(?i)\b(?:implement(?:s|ed|ing)?|work(?:s|ing)? on)\b[^.\n#]{0,40}?((?:[\w.-]+/[\w.-]+)?#[0-9]+)`)

// prTextReferencesIssue reports whether the PR says it is work on issue n of
// repo: its title names the issue, its head branch carries n as a whole number
// (`scanner/fix-19985`), or its description closes the issue, refers to it the
// way a PR does (`Refs #n`, `Part of #n`, "implements #n"), or gives it a line
// of its own. A number inside a sentence about something else is not that:
// projectbluefin/testsuite#1783 said its remaining work "needs the workflow
// wiring (#1760)", was taken for #1760's fix, and closed it on merge
// (hivecommons/hive#29204). A reference that names another repository does not
// count.
func prTextReferencesIssue(pr ghpkg.PRVerification, repo string, n int) bool {
	num := strconv.Itoa(n)
	names := func(re *regexp.Regexp, text string) bool {
		return slices.ContainsFunc(re.FindAllStringSubmatch(text, -1), func(m []string) bool {
			named, number, _ := strings.Cut(m[1], "#")
			return number == num && (named == "" || repo == "" || strings.EqualFold(named, repo))
		})
	}
	if names(prIssueRefRE, prIssueURLRE.ReplaceAllString(pr.Title, "$1#$2")) || slices.Contains(prBranchNumberRE.FindAllString(pr.HeadRef, -1), num) {
		return true
	}
	body := prIssueURLRE.ReplaceAllString(pr.Body, "$1#$2")
	if _, closes := ghpkg.FindClosingKeywordReference(body, repo, repo, n); closes {
		return true
	}
	return slices.ContainsFunc(ghpkg.ParseReferencedIssues(body, repo), func(ref ghpkg.ClaimedRef) bool {
		return ref.Issue == n && strings.EqualFold(ref.Repo, repo)
	}) || names(prImplementsRE, body) || names(prStandsAloneRE, body)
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
		h.logger.Info("[contribute-ws] reported PR NOT counted for the task: it predates the assignment and does not reference the issue",
			"repo", task.Repo, "issue", task.Number, "pr_url", prURL, "username", username,
			"pr_created_at", pr.CreatedAt, "assigned_at", assignedAt)
	}
	pr.Verified = false
	pr.Reason = reportedPRUnrelatedReason
	return pr
}
