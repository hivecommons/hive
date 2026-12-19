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
// latest attempt failed on git transport (the runner could not fetch the
// repository). Any error reading jobs or logs answers false, so the normal
// nudge proceeds. Tests replace it through Client.gitTransportCheck.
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
		if gitTransportLines(lines.Lines) {
			return true
		}
	}
	return false
}
