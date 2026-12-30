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
// or its pull request failed. A claim or a push must be the worker's own ("the
// hive claim", "git push"): an issue may itself be about claims or pushes, and
// "by design: an expired claim is released" is a finding.
var workerFailureReportPattern = regexp.MustCompile(`(?i)(?:` +
	`\b(?:hive(?:['’]s)?|my)\s+claim\b.{0,60}\b(?:not live|no longer live|lapsed|expired|revoked)\b|` +
	`\bno live (?:hive )?claim\b|` +
	`\bholds? no (?:live )?task\b|` +
	`\b(?:could not|couldn't|cannot|can't|unable to|failed to|not allowed to)\s+(?:open|create)\b.{0,40}\b(?:PR|pull request)\b|` +
	`\b(?:PR|pull request)\b.{0,40}\b(?:could not|couldn't|cannot|can't) be (?:opened|created)\b|` +
	`\brefused\b.{0,40}\b(?:open|create)\b.{0,20}\b(?:PR|pull request)\b|` +
	`\b(?:could not|couldn't|cannot|can't|unable to|failed to)\s+push\b|` +
	`(?:^\W*|\b(?:git|my)\s+)push\b.{0,60}\b(?:was |were |is |got )?(?:rejected|denied|refused|failed)\b` +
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

// pushedBranchLookback is how far back a push under the worker's own account is
// looked for when the hive does not know when it gave the worker the issue.
const pushedBranchLookback = 24 * time.Hour

// openPushedBranchPR opens the pull request for a branch login pushed for
// repo#number since then and left without one. since is when the hive gave
// login the issue (issueTaskStart); zero means it is not known to have, and
// then only pushes under login's own account count. It does nothing while another
// holder has the issue: that claim is theirs to finish. Call it with go; it
// asks the forge.
func (h *ContributeWSHub) openPushedBranchPR(repo string, number int, login string, since time.Time) {
	// hivecommons/hive#28202: a temporary forge failure used to end the one
	// try. Retry it a few times so finished work still gets its pull request.
	for attempt := 0; ; attempt++ {
		if !h.openPushedBranchPROnce(repo, number, login, since) || attempt >= len(pushedBranchRetryDelays) {
			return
		}
		time.Sleep(pushedBranchRetryDelays[attempt])
	}
}

// pushedBranchRetryDelays is the wait before each retry of openPushedBranchPR
// after a forge failure; a variable so tests shorten it.
var pushedBranchRetryDelays = []time.Duration{30 * time.Second, 2 * time.Minute, 5 * time.Minute, 15 * time.Minute}

// openPushedBranchPROnce is one try of openPushedBranchPR; it reports whether
// the forge failed in a way a later try may get past.
func (h *ContributeWSHub) openPushedBranchPROnce(repo string, number int, login string, since time.Time) (retry bool) {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil || login == "" || number <= 0 {
		return false
	}
	if cfg := h.server.deps.Config; cfg != nil && !cfg.RepoOnGitHub(repo) {
		return false
	}
	if h.claimsEnabled() {
		if l := h.claimsLedger(); l != nil {
			if c, held := l.Lookup(repo, number); held && !strings.EqualFold(c.Holder, login) {
				return false
			}
		}
	}
	ownTask := !since.IsZero()
	if !ownTask {
		since = time.Now().Add(-pushedBranchLookback)
	}
	ctx, cancel := context.WithTimeout(context.Background(), pushedBranchPRTimeout)
	defer cancel()
	res, branch, err := h.server.deps.GHClient.OpenPRForPushedBranch(ctx, repo, number, login, since, ownTask,
		func(title, body string, labels []string) string {
			return taskBaseBranchForIssue(title, body, "", repo, upstreamBranch(), labels)
		})
	switch {
	case errors.Is(err, ghpkg.ErrPushedBranchNotOpened):
		h.logger.Info("[contribute-ws] pushed branch left without a pull request", "repo", repo, "number", number, "username", login, "branch", branch, "reason", err)
	case err != nil && res.Number > 0:
		h.logger.Warn("[contribute-ws] opened the pull request for a pushed branch without its level hold; add the hold by hand", "repo", repo, "number", number, "username", login, "branch", branch, "pr", res.URL, "error", err)
	case err != nil:
		h.logger.Warn("[contribute-ws] could not open the pull request for a pushed branch", "repo", repo, "number", number, "username", login, "branch", branch, "error", err)
		return true
	case branch != "":
		h.logger.Info("[contribute-ws] opened the pull request for a pushed branch", "repo", repo, "number", number, "username", login, "branch", branch, "pr", res.URL)
	}
	return false
}

// issueAssignment is the relay session the hub last gave an issue to, and when.
type issueAssignment struct {
	HolderID string
	At       time.Time
}

// noteIssueAssigned records that c was just given task's issue. The record
// outlives the task, so a worker that lost it can still be told from one that
// never had it (issueTaskStart). It is kept in memory only: after a restart a
// worker counts as not having had the issue.
func (h *ContributeWSHub) noteIssueAssigned(c *ContributorConnection, task *WSTaskAssign, now time.Time) {
	holder := identityOf(c)
	if task == nil || task.Kind != "issue" || task.Number <= 0 || holder == "" {
		return
	}
	key := claims.Key(h.canonicalRepoKey(task.Repo), task.Number)
	h.issueAssignmentMu.Lock()
	defer h.issueAssignmentMu.Unlock()
	if h.issueAssignments == nil {
		h.issueAssignments = make(map[string]issueAssignment)
	}
	for k, a := range h.issueAssignments {
		if now.Sub(a.At) > pushedBranchLookback {
			delete(h.issueAssignments, k)
		}
	}
	h.issueAssignments[key] = issueAssignment{HolderID: holder, At: now}
}

// issueTaskStart is when the hub gave c the issue, or the zero time when it did
// not or when another session got the issue later. known is the start the
// caller has from the task itself; it is used when the hub has no record.
func (h *ContributeWSHub) issueTaskStart(c *ContributorConnection, repo string, number int, known time.Time) time.Time {
	key := claims.Key(h.canonicalRepoKey(repo), number)
	h.issueAssignmentMu.Lock()
	defer h.issueAssignmentMu.Unlock()
	a, ok := h.issueAssignments[key]
	switch {
	case !ok:
		return known
	case a.HolderID != identityOf(c):
		return time.Time{}
	}
	return a.At
}

// openPushedBranchPRAfterRefusal is openPushedBranchPR for a worker without a
// task that was refused a pull request. The issue is the one the worker named,
// so what counts is what the hub gave it, not what it says. A claim taken from
// the worker on purpose gets no pull request.
func (h *ContributeWSHub) openPushedBranchPRAfterRefusal(c *ContributorConnection, repo string, number int) {
	if h.contributorClaimWithdrawn(c, repo, number) {
		return
	}
	h.openPushedBranchPR(repo, number, contributorUsername(c), h.issueTaskStart(c, repo, number, time.Time{}))
}

// openPushedBranchPRForTask is openPushedBranchPR for a finished relay task,
// when that task was one GitHub issue and its claim was not taken from the
// worker on purpose.
func (h *ContributeWSHub) openPushedBranchPRForTask(c *ContributorConnection, task *WSTaskAssign, since time.Time) {
	if task == nil || task.Kind != "issue" || task.ExternalID != "" || task.FinishPR != 0 || h.contributorClaimWithdrawn(c, task.Repo, task.Number) {
		return
	}
	h.openPushedBranchPR(task.Repo, task.Number, contributorUsername(c), since)
}

// regrantLapsedClaim records the issue's claim again for a worker that still
// holds the task but whose claim lapsed, so finished work can be opened by the
// worker that did it. The ledger decides: a claim another holder took stays
// theirs, and one that ended on purpose stays ended, as in
// rerecordClaimForLease.
//
// unknown is true when the hive could not tell whether the claim is the
// worker's (the record failed), as opposed to knowing it is not
// (hivecommons/hive#28202).
func (h *ContributeWSHub) regrantLapsedClaim(c *ContributorConnection, task *WSTaskAssign) (claim claims.Claim, ok, unknown bool) {
	if task.Kind != "issue" || task.ExternalID != "" || h.contributorClaimReleased(identityOf(c), claims.Key(task.Repo, task.Number)) {
		return claims.Claim{}, false, false
	}
	res, err := h.recordContributorClaim(c, task.Repo, task.Number, true)
	if err != nil {
		return claims.Claim{}, false, true
	}
	if res.Outcome != claims.OutcomeClaimed && res.Outcome != claims.OutcomeRenewed && res.Outcome != claims.OutcomeTakenOver {
		return claims.Claim{}, false, false
	}
	return res.Claim, true, false
}
