package dashboard

import (
	"fmt"
	"strings"
	"time"
)

// PreemptIssueCoveredByPR releases every in-flight contributor task on
// repo#number because an open PR by someone else now declares it fixes the
// issue, and hands each released session different work (the same yank
// PreemptContributorIssue performs for a claim takeover).
//
// Before this, the ledger stopped OFFERING the issue the moment the PR's
// webhook arrived, but a contributor already dispatched on it was never
// told: it kept working for minutes and opened a second PR for the same
// issue, which the merge queue then carried alongside the first
// (hivecommons/hive#15469 → #15470 by the owner, #15473 by the hive's
// own fixer eight minutes later). The contributor's OWN PR arrives
// through the same webhook and must not revoke the task it completes, so
// the session that PR belongs to is left alone.
//
// Whose session that is compares SESSIONS, not logins
// (hivecommons/hive#26375): the pull-request open permission the hive
// granted for this issue names the one session that may open it, so a
// second session of the same login — which the login comparison spared —
// is released with everyone else. Without a grant (a person's own PR, a
// relay that never asked) the author's login remains the only evidence,
// and the login comparison stands.
// Returns the number of sessions released.
func (h *ContributeWSHub) PreemptIssueCoveredByPR(repo string, number, pr int, prAuthor string) int {
	return h.preemptIssueCoveredByPR(repo, number, pr, prAuthor, false)
}

// PreemptIssueCoveredByHandPR is PreemptIssueCoveredByPR for a pull request a
// PERSON opened by hand: it carries none of the hive's agent markers, so no
// relay session opened it, whatever login it was opened under
// (hivecommons/hive#25982). The author exemption is therefore not applied:
// on a hive whose Clanker agents run under the owner's login, the owner's
// hand-opened PR and the agent session share one login, and the exemption
// read the owner's PR as the session's own and let the session go on to
// open a second PR for the same issue. A pull-request open grant does not
// spare the session either: it says the session may open a PR, not that this
// one is its own. The caller decides that the PR is a
// person's (cmd/hive preemptCoveredIssueTasks).
func (h *ContributeWSHub) PreemptIssueCoveredByHandPR(repo string, number, pr int, prAuthor string) int {
	return h.preemptIssueCoveredByPR(repo, number, pr, prAuthor, true)
}

func (h *ContributeWSHub) preemptIssueCoveredByPR(repo string, number, pr int, prAuthor string, byHand bool) int {
	if h == nil || number <= 0 || pr <= 0 {
		return 0
	}
	prAuthor = strings.TrimSpace(prAuthor)
	grant := h.prOpenGrantFor(repo, number)
	var targets []releaseTarget
	h.mu.RLock()
	for _, c := range h.connections {
		c.mu.Lock()
		match := c.currentTask != nil && c.currentTask.Number == number &&
			sameRepoSpelling(c.currentTask.Repo, repo) && (byHand || !connectionOwnsCoveringPR(c, prAuthor, grant))
		if match {
			released := *c.currentTask
			c.currentTask = nil
			c.currentPrompt = ""
			c.currentLabels = nil
			c.tokenMintedAt = time.Time{}
			c.pendingToken = ""
			c.credentialDelivered = false
			c.currentTaskGen = h.nextTaskGen()
			c.lastLeaseRenew = time.Time{}
			targets = append(targets, releaseTarget{conn: c, task: released})
		}
		c.mu.Unlock()
	}
	h.mu.RUnlock()
	if len(targets) == 0 {
		return 0
	}
	reason := fmt.Sprintf("preempted: open PR #%d already covers this issue", pr)
	if prAuthor != "" {
		reason = fmt.Sprintf("preempted: open PR #%d by @%s already covers this issue", pr, prAuthor)
	}
	released, _ := h.yankAndReassign(targets, reason, "preempted by an open PR covering the issue", "reassigned after PR cover")
	return released
}

// connectionOwnsCoveringPR reports whether the covering pull request is this
// session's own work, so it never preempts the task that produced it. With a
// pull-request open grant for the issue (hivecommons/hive#26375) the
// comparison is by SESSION: only the session the hive granted the open to
// owns the PR, and a second session under the same login does not. The grant
// names the worker's login too, and the PR author must match it — a PR by
// anyone else covers the issue without being the granted session's work.
// Without a grant the author's login is the only evidence and stands.
// Callers hold c.mu.
func connectionOwnsCoveringPR(c *ContributorConnection, prAuthor string, grant *prOpenGrant) bool {
	if c == nil {
		return false
	}
	if grant != nil && grant.HolderID != "" {
		if identityOf(c) != grant.HolderID {
			return false
		}
		// The granted session owns the PR only when the PR is its login's;
		// another author's PR covers the issue without being this session's.
		return grant.Login == "" || prAuthor == "" ||
			strings.EqualFold(strings.TrimSpace(grant.Login), prAuthor)
	}
	return connectionOwnsPRAuthor(c, prAuthor)
}

// connectionOwnsPRAuthor reports whether the session's GitHub account is the
// PR author (case-insensitively), so a contributor's own PR never preempts
// the task that produced it. Callers hold c.mu.
func connectionOwnsPRAuthor(c *ContributorConnection, prAuthor string) bool {
	if c == nil || c.profile == nil || prAuthor == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(c.profile.GitHubUsername), prAuthor)
}
