package github

import (
	"context"
	"strings"
	"sync"
)

// PR quality signals for the effective-models table (hivecommons/hive#22347):
// did CI pass on the PR's first push, and did a human other than the PR's
// author have to push commits to it. Both are measured alongside the rework
// stats (fetchPRRework) and cached with them.

// firstPushCICache remembers definitive first-push CI verdicts by
// "repo@sha". A head commit's CI result does not change once every check has
// completed, so an open PR re-measured on each pass costs no extra calls
// after the first verdict. Unknown verdicts are not cached.
var firstPushCICache sync.Map

// prFirstPushHead returns the SHA of the PR's first head commit: the last
// commit (GitHub lists them oldest first) authored at or before the PR was
// opened, else the oldest commit. "" when it cannot be told: no commits, or
// no creation time to compare against. Author time survives a rebase, so on
// a force-pushed branch this is the best available reading, not a proof.
func prFirstPushHead(pr PullRequest, commits []PRCommit) string {
	if len(commits) == 0 || pr.CreatedAt.IsZero() {
		return ""
	}
	head := ""
	for _, c := range commits {
		if c.SHA == "" || c.AuthoredAt.IsZero() || c.AuthoredAt.After(pr.CreatedAt) {
			continue
		}
		head = c.SHA
	}
	if head == "" {
		head = commits[0].SHA
	}
	return head
}

// firstPushCIVerdict folds a head's checks into a pass/fail verdict. nil
// (unknown) when no gating check reported, any is still pending, or a check
// is red without failing (cancelled, action_required, stale: typically a
// later push superseded the run). A failed or timed-out check is a fail;
// every check green is a pass.
func firstPushCIVerdict(s CommitChecksSummary) *bool {
	if s.Total == 0 || s.Pending > 0 {
		return nil
	}
	if len(s.Failed) > 0 {
		v := false
		return &v
	}
	if len(s.Red) > 0 || s.Green != s.Total {
		return nil
	}
	v := true
	return &v
}

// firstPushCIPassed reads the CI verdict on the PR's first head commit. Any
// read error leaves it unknown (nil), never a fail.
func (c *Client) firstPushCIPassed(ctx context.Context, pr PullRequest, commits []PRCommit) *bool {
	if c == nil || c.client == nil {
		return nil
	}
	sha := prFirstPushHead(pr, commits)
	if sha == "" {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(pr.Repo)) + "@" + sha
	if v, ok := firstPushCICache.Load(key); ok {
		b := v.(bool)
		return &b
	}
	owner, repoName := c.splitRepo(pr.Repo)
	summary, err := SummarizeCommitChecks(ctx, c.client, owner, repoName, sha)
	if err != nil {
		return nil
	}
	verdict := firstPushCIVerdict(summary)
	if verdict != nil {
		firstPushCICache.Store(key, *verdict)
	}
	return verdict
}

// prMaintainerCommits counts the commits on a PR's branch that a human other
// than the PR's author pushed before it merged. Ignored: bot commits
// ("[bot]" logins, e.g. formatters), merge commits (an "Update branch" merge
// changes nothing the agent wrote), commits carrying a hive attribution
// trailer (the agent's own, or a hive fixer's), and commits whose author
// could not be read. known is false when the PR author is unknown, so the
// count cannot be told apart from the author's own commits; the caller then
// keeps the PR out of the rate's denominator.
func prMaintainerCommits(pr PullRequest, commits []PRCommit) (count int, known bool) {
	author := strings.ToLower(strings.TrimSpace(pr.Author))
	if author == "" || len(commits) == 0 {
		return 0, false
	}
	for _, c := range commits {
		login := strings.ToLower(strings.TrimSpace(c.Author))
		if login == "" || login == author {
			continue
		}
		if strings.HasSuffix(login, "[bot]") || c.ParentCount > 1 {
			continue
		}
		if !pr.MergedAt.IsZero() && !c.AuthoredAt.IsZero() && c.AuthoredAt.After(pr.MergedAt) {
			continue
		}
		if _, ok := ParseAttributionTrailer(c.Message); ok {
			continue
		}
		count++
	}
	return count, true
}

// applyPRQualityStats stamps the commit-derived quality fields onto stats.
func applyPRQualityStats(stats *PRReworkStats, pr PullRequest, commits []PRCommit) {
	stats.MaintainerCommits, stats.MaintainerCommitsKnown = prMaintainerCommits(pr, commits)
}
