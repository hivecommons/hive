package dashboard

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// A worker's failure report is not a finding about the issue
// (hivecommons/hive#27695). The gh wrapper tells a worker whose pull request
// the hive refused to print "no_work_needed - the hive claim is not live for
// <repo>#<n>". Read as "nothing left to do", that sentence became an offer to
// close an issue whose finished fix sat on a pushed branch. The hub reads it
// as what it is: this worker's turn ended without a pull request. The issue
// goes back on offer, and when the worker pushed its branch the hive opens the
// pull request from it (ghpkg.OpenPRForPushedBranch).

// workerFailureReportPattern matches a worker saying that its claim, its push
// or its pull request failed.
var workerFailureReportPattern = regexp.MustCompile(`(?i)(?:` +
	`\bclaim\b.{0,60}\b(?:not live|no longer live|lapsed|expired|revoked)\b|` +
	`\bno live (?:hive )?claim\b|` +
	`\bholds? no (?:live )?task\b|` +
	`\b(?:could not|couldn't|cannot|can't|unable to|failed to|not allowed to)\s+(?:open|create)\b.{0,40}\b(?:PR|pull request)\b|` +
	`\b(?:PR|pull request)\b.{0,40}\b(?:could not|couldn't|cannot|can't) be (?:opened|created)\b|` +
	`\brefused\b.{0,40}\b(?:open|create)\b.{0,20}\b(?:PR|pull request)\b|` +
	`\b(?:could not|couldn't|cannot|can't|unable to|failed to)\s+push\b|` +
	`\bpush\b.{0,60}\b(?:was |were |is |got )?(?:rejected|denied|refused|failed)\b` +
	`)`)

// settledReportPattern matches a report that says what settled the issue. Such
// a report stands, whatever else it mentions.
var settledReportPattern = regexp.MustCompile(`(?i)(?:` +
	`\balready\b.{0,30}\b(?:fixed|done|resolved|implemented|merged|covered|landed|shipped|closed)\b|` +
	`\bmerged (?:PR|pull request)\b|` +
	`\b(?:fixed|resolved|covered|implemented) (?:by|in)\b` +
	`)`)

// isWorkerFailureReport reports whether a "nothing left to do" reason is the
// worker's own failure to finish rather than a finding about the issue.
func isWorkerFailureReport(reason string) bool {
	return workerFailureReportPattern.MatchString(reason) && !settledReportPattern.MatchString(reason)
}

// pushedBranchPRTimeout bounds the forge calls of one openPushedBranchPR.
const pushedBranchPRTimeout = 60 * time.Second

// pushedBranchLookback is how far back a push is looked for when the start of
// the worker's task is not known.
const pushedBranchLookback = 24 * time.Hour

// openPushedBranchPR opens the pull request for a branch login pushed for
// repo#number since then and left without one. It does nothing while another
// holder has the issue: that claim is theirs to finish. Call it with go; it
// asks the forge.
func (h *ContributeWSHub) openPushedBranchPR(repo string, number int, login string, since time.Time) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil || login == "" || number <= 0 {
		return
	}
	if cfg := h.server.deps.Config; cfg != nil && !cfg.RepoOnGitHub(repo) {
		return
	}
	if h.claimsEnabled() {
		if l := h.claimsLedger(); l != nil {
			if c, held := l.Lookup(repo, number); held && !strings.EqualFold(c.Holder, login) {
				return
			}
		}
	}
	if since.IsZero() {
		since = time.Now().Add(-pushedBranchLookback)
	}
	ctx, cancel := context.WithTimeout(context.Background(), pushedBranchPRTimeout)
	defer cancel()
	res, branch, err := h.server.deps.GHClient.OpenPRForPushedBranch(ctx, repo, number, login, since,
		func(title, body string, labels []string) string {
			return taskBaseBranchForIssue(title, body, "", repo, upstreamBranch(), labels)
		})
	switch {
	case errors.Is(err, ghpkg.ErrPushedBranchNotOpened):
		h.logger.Info("[contribute-ws] pushed branch left without a pull request", "repo", repo, "number", number, "username", login, "branch", branch, "reason", err)
	case err != nil:
		h.logger.Warn("[contribute-ws] could not open the pull request for a pushed branch", "repo", repo, "number", number, "username", login, "branch", branch, "error", err)
	case branch != "":
		h.logger.Info("[contribute-ws] opened the pull request for a pushed branch", "repo", repo, "number", number, "username", login, "branch", branch, "pr", res.URL)
	}
}

// openPushedBranchPRForTask is openPushedBranchPR for a finished relay task,
// when that task was one GitHub issue.
func (h *ContributeWSHub) openPushedBranchPRForTask(task *WSTaskAssign, login string, since time.Time) {
	if task == nil || task.Kind != "issue" || task.ExternalID != "" || task.FinishPR != 0 {
		return
	}
	h.openPushedBranchPR(task.Repo, task.Number, login, since)
}

// regrantLapsedClaim records the issue's claim again for a worker that still
// holds the task but whose claim lapsed, so finished work can be opened by the
// worker that did it. The ledger decides: a claim another holder took stays
// theirs, and one that ended on purpose stays ended, as in
// rerecordClaimForLease.
func (h *ContributeWSHub) regrantLapsedClaim(c *ContributorConnection, task *WSTaskAssign) (claims.Claim, bool) {
	if task.Kind != "issue" || task.ExternalID != "" || h.contributorClaimReleased(identityOf(c), claims.Key(task.Repo, task.Number)) {
		return claims.Claim{}, false
	}
	res, err := h.recordContributorClaim(c, task.Repo, task.Number, true)
	if err != nil || (res.Outcome != claims.OutcomeClaimed && res.Outcome != claims.OutcomeRenewed && res.Outcome != claims.OutcomeTakenOver) {
		return claims.Claim{}, false
	}
	return res.Claim, true
}
