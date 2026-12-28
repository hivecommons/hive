package github

import (
	"context"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"
)

// Which cancelled runs the hive re-runs by itself.
//
// A workflow run reads `cancelled` whoever or whatever stopped it, and the run
// itself does not say which. Its jobs do. GitHub writes an annotation on a job
// that a person or an app cancelled ("The run was canceled by @login."), and
// on one a newer run of the same concurrency group replaced ("Canceling since
// a higher priority waiting request for <group> exists"). A job that was cut
// off under it - the runner went away, a checkout hung until the job's time
// limit - carries neither: only "The operation was canceled." or the time
// limit's own sentence.
//
// So a cancelled run is re-run here only when at least one of its cancelled
// jobs ran and GitHub itself says it was cut off (annotationSaysCutOff), every
// cancelled job's annotations could be read in full, and none of them names
// who cancelled. A person's cancel stands, and so does a concurrency group's:
// its newer run is the one that counts. A cancel nothing explains is left
// alone: a run none of whose jobs ever started, or whose jobs carry no
// annotation or only a workflow's own, says nothing about why it ended, and
// "nobody is named" is not read as "nobody cancelled it".
//
// Checked against this repository's own runs on 2026-12-28: every job of a run
// a person cancelled carried "The run was canceled by @<login>." beside "The
// operation was canceled."; every job a newer run replaced carried the
// "higher priority waiting request" sentence beside it; a job that hit its
// timeout-minutes carried "The job has exceeded the maximum execution time of
// <d>" beside it. Some cancelled jobs carried none of these.
//
// The test reads the absence of GitHub's own sentence, which code in the pull
// request cannot remove; printing one of the sentences only keeps a run from
// being re-run. The re-run stays bounded by the run attempt
// (auto_merge.ci_rerun.max_per_head) and behind the write-back gate.

// cancelAttributions are the parts of an annotation, in lower case, that name
// a person, an app or a concurrency group as the one that cancelled the job.
var cancelAttributions = []string{"canceled by", "cancelled by", "higher priority waiting request"}

// cutOffSentences are the parts of an annotation, in lower case, with which
// GitHub says a job was stopped under it: the runner's own "The operation was
// canceled." and the job time limit's sentence.
var cutOffSentences = []string{"the operation was canceled", "the operation was cancelled", "exceeded the maximum execution time"}

// annotationSaysCutOff reports an annotation in which GitHub says the job was
// stopped while it ran.
func annotationSaysCutOff(msg string) bool {
	msg = strings.ToLower(msg)
	for _, part := range cutOffSentences {
		if strings.Contains(msg, part) {
			return true
		}
	}
	return false
}

// annotationNamesCanceller reports an annotation that says who cancelled.
func annotationNamesCanceller(msg string) bool {
	msg = strings.ToLower(msg)
	for _, part := range cancelAttributions {
		if strings.Contains(msg, part) {
			return true
		}
	}
	return false
}

// runCutOffNotCancelled reports a run that concluded `cancelled` because it
// was cut off, not because somebody chose to cancel it. annotations returns
// the annotation messages of one job and whether all of them were read; a job
// whose annotations were not all read leaves the run with a person.
func runCutOffNotCancelled(conclusion string, jobs []*gh.WorkflowJob, annotations func(jobID int64) ([]string, bool)) bool {
	if conclusion != sharedCIConclusionCancelled || annotations == nil {
		return false
	}
	ran := 0
	for _, job := range jobs {
		switch job.GetConclusion() {
		case "success", "skipped", "neutral":
			continue
		case sharedCIConclusionCancelled:
		default:
			// A job that failed needs a fix, not another run.
			return false
		}
		msgs, all := annotations(job.GetID())
		if !all {
			return false
		}
		for _, msg := range msgs {
			if annotationNamesCanceller(msg) {
				return false
			}
		}
		started, completed := job.GetStartedAt().Time, job.GetCompletedAt().Time
		if slices.ContainsFunc(msgs, annotationSaysCutOff) && !started.IsZero() && completed.After(started) {
			ran++
		}
	}
	return ran > 0
}

// splitCutOffCancels separates the cancelled runs that were cut off
// (runCutOffNotCancelled) from the rest. A run whose jobs cannot be listed, or
// that has more jobs than one page, stays with the rest, for a person.
func (c *Client) splitCutOffCancels(ctx context.Context, owner, repo string, cancelled []*gh.WorkflowRun) (cutOff, rest []*gh.WorkflowRun) {
	for _, run := range cancelled {
		jobs, resp, err := c.client.Actions.ListWorkflowJobsAttempt(ctx, owner, repo, run.GetID(), int64(run.GetRunAttempt()), &gh.ListOptions{PerPage: 100})
		if err != nil || jobs == nil || (resp != nil && resp.NextPage != 0) {
			rest = append(rest, run)
			continue
		}
		if runCutOffNotCancelled(run.GetConclusion(), jobs.Jobs, func(jobID int64) ([]string, bool) {
			return c.readJobAnnotations(ctx, owner, repo, jobID)
		}) {
			cutOff = append(cutOff, run)
			continue
		}
		rest = append(rest, run)
	}
	return cutOff, rest
}
