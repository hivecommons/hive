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

// timeLimitAnnotationPages bounds the pages of 100 annotations read per job.
const timeLimitAnnotationPages = 5

// runHitTimeLimit reports whether a run that concluded `cancelled` was cut off
// only by its jobs' own time limit. Every job that neither passed nor was
// skipped must be `cancelled` and carry GitHub's annotation saying so. A job a
// person, a newer push or a concurrency group cancelled has no such
// annotation. annotations returns the annotation messages of one job.
//
// The match is on text alone. The job's own code can write an annotation with
// the same words, and the API does not say who wrote one, so this trusts the
// workflows that run on the head. run_attempt still bounds the re-runs.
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
// has more jobs than one page, stays with the rest, for a person. So does one
// with a time-limit annotation past timeLimitAnnotationPages.
func (c *Client) splitTimeLimitRuns(ctx context.Context, owner, repo string, cancelled []*gh.WorkflowRun) (timedOut, rest []*gh.WorkflowRun) {
	for _, run := range cancelled {
		jobs, resp, err := c.client.Actions.ListWorkflowJobsAttempt(ctx, owner, repo, run.GetID(), int64(run.GetRunAttempt()), &gh.ListOptions{PerPage: 100})
		if err != nil || jobs == nil || (resp != nil && resp.NextPage != 0) {
			rest = append(rest, run)
			continue
		}
		if runHitTimeLimit(run.GetConclusion(), jobs.Jobs, func(jobID int64) []string {
			return c.jobAnnotationMessages(ctx, owner, repo, jobID)
		}) {
			timedOut = append(timedOut, run)
			continue
		}
		rest = append(rest, run)
	}
	return timedOut, rest
}

// jobAnnotationMessages returns the annotation messages of one job, nil when a
// page cannot be read.
func (c *Client) jobAnnotationMessages(ctx context.Context, owner, repo string, jobID int64) []string {
	var msgs []string
	opts := &gh.ListOptions{PerPage: 100}
	for page := 0; page < timeLimitAnnotationPages; page++ {
		anns, resp, err := c.client.Checks.ListCheckRunAnnotations(ctx, owner, repo, jobID, opts)
		if err != nil {
			return nil
		}
		for _, a := range anns {
			msgs = append(msgs, a.GetMessage())
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return msgs
}
