package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// gitTransportSignatures are git/HTTP transport failures that mean the runner
// never got the code, not that the code is wrong. Matched as substrings of
// lines normalised by DependencyBotRedNormalizeLine (lower case, digits -> 0).
var gitTransportSignatures = []string{
	"failed to connect to github.com port 0",
	"rpc failed; curl 0",
	"fatal: early eof",
	"fetch-pack: invalid index-pack output",
	"protocol error: bad pack header",
	"could not resolve host: github.com",
	"recv failure: connection reset by peer",
}

// apiRateLimitSignatures are failures of a workflow step that called the
// GitHub API after the workflow token's hourly budget was spent: the step read
// no evidence and judged no code, and the same job passes once the budget is
// back. 82 PRs opened in 30 minutes spent that budget on 2026-12-22, and every
// `native-queue-policy` and `changelog-fragment-guard` job that then failed
// with GitHub's "API rate limit exceeded for installation" was answered as a
// CI failure for a fixer who had nothing to fix. The first two are GitHub's
// own wording for the primary and the secondary limit; the last is how the
// repository's workflow scripts name a wait the limit outlasted
// (RateLimitExhausted in .github/scripts/native-queue-policy.cjs; a test there
// pins the wording). Matched like gitTransportSignatures, on lines whose
// "##[error]" prefix is already stripped.
var apiRateLimitSignatures = []string{
	"api rate limit exceeded for installation",
	"exceeded a secondary rate limit",
	"rate limited: the github api ",
}

// apiRateLimitLines reports whether any normalised log line carries an API
// rate-limit failure signature.
func apiRateLimitLines(lines []string) bool {
	for _, l := range lines {
		for _, sig := range apiRateLimitSignatures {
			if strings.Contains(l, sig) {
				return true
			}
		}
	}
	return false
}

// infraFailureLines reports whether the lines show a failure that is the CI
// infrastructure's and not the code's: git transport or an API rate limit.
func infraFailureLines(lines []string) bool {
	return gitTransportLines(lines) || apiRateLimitLines(lines)
}

// gitTransportLines reports whether any normalised log line carries a
// git-transport failure signature.
func gitTransportLines(lines []string) bool {
	for _, l := range lines {
		for _, sig := range gitTransportSignatures {
			if strings.Contains(l, sig) {
				return true
			}
		}
	}
	return false
}

// runRedOnGitTransport reports whether at least one failed job of the run's
// latest attempt failed on the CI infrastructure and not on the code: git
// transport (the runner could not fetch the repository) or a GitHub API rate
// limit (a workflow step's API call was refused). Any error reading jobs or
// logs answers false, so the normal nudge proceeds. Tests replace it through
// Client.gitTransportCheck.
func (c *Client) runRedOnGitTransport(ctx context.Context, owner, repo string, run *gh.WorkflowRun) bool {
	if c.gitTransportCheck != nil {
		return c.gitTransportCheck(ctx, owner, repo, run)
	}
	if run == nil || c.client == nil {
		return false
	}
	jobs, _, err := c.client.Actions.ListWorkflowJobsAttempt(ctx, owner, repo, run.GetID(), int64(run.GetRunAttempt()), &gh.ListOptions{PerPage: 100})
	if err != nil || jobs == nil {
		return false
	}
	for _, job := range jobs.Jobs {
		if job.GetConclusion() != "failure" {
			continue
		}
		lines, err := c.DependencyBotRedJobErrorLines(ctx, owner+"/"+repo, job.GetID())
		if err != nil || !lines.Read {
			continue
		}
		if infraFailureLines(lines.Lines) {
			return true
		}
	}
	return false
}

// runNeverGotRunner is a stub for hivecommons/hive#26444: it compiles and
// always answers false. The real function replaces it in the next commit.
func runNeverGotRunner(conclusion string, jobs []*gh.WorkflowJob, annotations func(jobID int64) []string) bool {
	return false
}
