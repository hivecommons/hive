package github

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// timeLimitAnnotation is how the annotation GitHub writes on a job it stopped
// at the job's timeout-minutes begins, in lower case. The whole message is
// "The job has exceeded the maximum execution time of 1h0m0s".
const timeLimitAnnotation = "the job has exceeded the maximum execution time of"

// runHitTimeLimit reports whether a run that concluded `cancelled` was cut off
// only by its jobs' own time limit. Every job that neither passed nor was
// skipped must be `cancelled` and carry GitHub's annotation saying so. A job a
// person, a newer push or a concurrency group cancelled has no such
// annotation. annotations returns the annotation messages of one job.
func runHitTimeLimit(conclusion string, jobs []*gh.WorkflowJob, annotations func(jobID int64) []string) bool {
	if conclusion != sharedCIConclusionCancelled || annotations == nil {
		return false
	}
	cutOff := 0
	for _, job := range jobs {
		switch job.GetConclusion() {
		case "success", "skipped", "neutral":
			continue
		case sharedCIConclusionCancelled:
		default:
			return false
		}
		said := false
		for _, msg := range annotations(job.GetID()) {
			if strings.Contains(strings.ToLower(msg), timeLimitAnnotation) {
				said = true
				break
			}
		}
		if !said {
			return false
		}
		cutOff++
	}
	return cutOff > 0
}

// splitTimeLimitRuns separates the cancelled runs GitHub says hit their time
// limit from the rest. A run whose jobs or annotations cannot be read, or that
// has more jobs than one page, stays with the rest, for a person.
func (c *Client) splitTimeLimitRuns(ctx context.Context, owner, repo string, cancelled []*gh.WorkflowRun) (timedOut, rest []*gh.WorkflowRun) {
	for _, run := range cancelled {
		jobs, resp, err := c.client.Actions.ListWorkflowJobsAttempt(ctx, owner, repo, run.GetID(), int64(run.GetRunAttempt()), &gh.ListOptions{PerPage: 100})
		if err != nil || jobs == nil || (resp != nil && resp.NextPage != 0) {
			rest = append(rest, run)
			continue
		}
		if runHitTimeLimit(run.GetConclusion(), jobs.Jobs, func(jobID int64) []string {
			anns, _, err := c.client.Checks.ListCheckRunAnnotations(ctx, owner, repo, jobID, &gh.ListOptions{PerPage: 20})
			if err != nil {
				return nil
			}
			var msgs []string
			for _, a := range anns {
				msgs = append(msgs, a.GetMessage())
			}
			return msgs
		}) {
			timedOut = append(timedOut, run)
			continue
		}
		rest = append(rest, run)
	}
	return timedOut, rest
}
