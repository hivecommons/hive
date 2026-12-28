package github

import (
	"context"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// failedShardReportPrefix starts the error of a check that ran no test of its
// own and failed only to report that other jobs of its workflow failed. It is
// the wording hive's `coverage` and `test` jobs print, and the `derived` row
// of .github/scripts/ci-infra-signatures.tsv.
const failedShardReportPrefix = "Failing shard(s):"

// enrichDerivedBaseRed covers a failing check the base branch never runs.
// hive's `coverage` job is skipped on a push to the base, so it never reads
// red there, but it fails on every pull request while a test shard is red on
// the base. When a pull request's other failures are all base red and each
// remaining one only reports failed shards, those are the base's too. One
// failure of any other kind leaves the pull request with its author. One
// annotation listing per remaining check, only for a partly base-red PR.
func (c *Client) enrichDerivedBaseRed(ctx context.Context, prs []PullRequest) {
	for i := range prs {
		pr := &prs[i]
		if len(pr.BaseRedChecks) == 0 || pr.AllFailuresBaseRed() {
			continue
		}
		owner, repoName := c.splitRepo(pr.Repo)
		var derived []string
		all := true
		for j, check := range pr.FailingChecks {
			if slices.Contains(pr.BaseRedChecks, check) {
				continue
			}
			if j >= len(pr.FailingCheckRunIDs) || !c.onlyReportsFailedShards(ctx, owner, repoName, pr.FailingCheckRunIDs[j]) {
				all = false
				break
			}
			derived = append(derived, check)
		}
		if !all {
			continue
		}
		for _, check := range derived {
			pr.BaseRedChecks = addBaseRedCheck(pr.BaseRedChecks, check)
		}
	}
}

// onlyReportsFailedShards reports whether every failure annotation of the
// check run, the bare exit-code line aside, reports failed shards. No such
// annotation, or a failed read, is false: the check stays the author's.
func (c *Client) onlyReportsFailedShards(ctx context.Context, owner, repo string, runID int64) bool {
	if runID <= 0 {
		return false
	}
	anns, _, err := c.client.Checks.ListCheckRunAnnotations(WithRESTCaller(ctx, "hive:base_red_derived"), owner, repo, runID, &gh.ListOptions{PerPage: 50})
	if err != nil {
		return false
	}
	found := false
	for _, a := range anns {
		msg := strings.TrimSpace(a.GetMessage())
		if a.GetAnnotationLevel() != "failure" || exitCodeOnlyAnnotation.MatchString(msg) {
			continue
		}
		if !strings.HasPrefix(msg, failedShardReportPrefix) {
			return false
		}
		found = true
	}
	return found
}
