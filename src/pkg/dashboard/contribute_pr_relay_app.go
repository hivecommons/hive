package dashboard

import (
	"strings"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// acceptRelayAppTokenPR counts a completion PR that failed verification only
// because GitHub names the hive's App bot as its author, when it is this
// task's own PR (hivecommons/hive#25717).
//
// A contributor relay that pushes with the task token the hub minted opens
// its PR as the App, so the author login can never be the contributor's, and
// VerifyReportedPR's author check booked every such completion as an idle,
// no-PR run: no shipped verdict, no claim, no PR credit, and the feed and the
// claim ledger said "completed without a PR".
//
// Every one of these must hold, or the PR stays unverified:
//   - only the author check failed (the PR exists and its base repo is the
//     task's), as VerifyReportedPR reports with AuthorMismatch;
//   - the author is this hive's App bot login;
//   - the task is a GitHub issue task with a known assignment time, and
//     GitHub created the PR during it (from the assignment, less
//     reportedPRAssignmentSkew), so an older App PR cannot be claimed;
//   - the PR's title, body or head branch names the task's issue;
//   - the hive's record of the PRs its own agents opened does not list it, so
//     a hive lane's PR is never credited to a contributor.
func (h *ContributeWSHub) acceptRelayAppTokenPR(task *WSTaskAssign, pr ghpkg.PRVerification, prURL string, assignedAt time.Time) ghpkg.PRVerification {
	if pr.Verified || !pr.AuthorMismatch || task == nil || task.Kind != "issue" || task.Number <= 0 {
		return pr
	}
	if task.SourceType != "" && task.SourceType != "github" {
		return pr
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return pr
	}
	client := h.server.deps.GHClient
	bot := strings.TrimSpace(client.AppBotLogin())
	if bot == "" || !strings.EqualFold(pr.Author, bot) {
		return pr
	}
	if assignedAt.IsZero() || pr.CreatedAt.IsZero() || pr.CreatedAt.Before(assignedAt.Add(-reportedPRAssignmentSkew)) {
		return pr
	}
	if !prTextReferencesIssue(pr, task.Repo, task.Number) {
		return pr
	}
	ref, err := ghpkg.ParsePRURL(prURL)
	if err != nil || client.RelayOpenedPR(ref.FullName(), ref.Number) {
		return pr
	}
	pr.Verified = true
	pr.AuthorMismatch = false
	pr.Reason = ""
	if h.logger != nil {
		h.logger.Info("[contribute-ws] reported PR verified: the relay opened it with the hive's App token",
			"repo", task.Repo, "issue", task.Number, "pr_url", prURL, "author", pr.Author,
			"pr_created_at", pr.CreatedAt, "assigned_at", assignedAt)
	}
	return pr
}
