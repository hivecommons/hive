package github

import (
	"context"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"gopkg.in/yaml.v3"
)

// timeLimitAnnotation is how the annotation GitHub writes on a job it stopped
// at the job's timeout-minutes begins, in lower case. The whole message is
// "The job has exceeded the maximum execution time of 1h0m0s".
const timeLimitAnnotation = "the job has exceeded the maximum execution time of"

// timeLimitAnnotationPages bounds the pages of 100 annotations read per job.
const timeLimitAnnotationPages = 5

// defaultJobTimeout is the timeout-minutes GitHub gives a job whose workflow
// does not set one.
const defaultJobTimeout = 360 * time.Minute

// runHitTimeLimit reports whether a run that concluded `cancelled` was cut off
// only by its jobs' own time limit. Every job that neither passed nor was
// skipped must be `cancelled`, carry GitHub's annotation saying so, and have
// run at least the timeout-minutes its workflow gives it. A job a person, a
// newer push or a concurrency group cancelled has no such annotation, and is
// stopped before its limit fires besides: the runner enforces timeout-minutes
// and GitHub records the timestamps, while a job's own code can print an
// annotation with GitHub's words (the security review of hivecommons/hive#26947),
// so the text alone is not trusted. annotations returns the annotation
// messages of one job, timeout its timeout-minutes; either answering false
// leaves the run with a person.
func runHitTimeLimit(conclusion string, jobs []*gh.WorkflowJob, annotations func(jobID int64) []string, timeout func(job *gh.WorkflowJob) (time.Duration, bool)) bool {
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
		limit, known := timeout(job)
		started, completed := job.GetStartedAt().Time, job.GetCompletedAt().Time
		if !known || started.IsZero() || completed.IsZero() || completed.Sub(started) < limit {
			return false
		}
		cutOff++
	}
	return cutOff > 0
}

// splitTimeLimitRuns separates the cancelled runs GitHub says hit their time
// limit from the rest. A run whose jobs or annotations cannot be read, that
// has more jobs than one page, or whose workflow file does not say what its
// jobs' timeout-minutes is, stays with the rest, for a person. So does one
// with a time-limit annotation past timeLimitAnnotationPages.
func (c *Client) splitTimeLimitRuns(ctx context.Context, owner, repo string, cancelled []*gh.WorkflowRun) (timedOut, rest []*gh.WorkflowRun) {
	for _, run := range cancelled {
		jobs, resp, err := c.client.Actions.ListWorkflowJobsAttempt(ctx, owner, repo, run.GetID(), int64(run.GetRunAttempt()), &gh.ListOptions{PerPage: 100})
		if err != nil || jobs == nil || (resp != nil && resp.NextPage != 0) {
			rest = append(rest, run)
			continue
		}
		timeouts := c.workflowJobTimeouts(ctx, owner, repo, run)
		if runHitTimeLimit(run.GetConclusion(), jobs.Jobs, func(jobID int64) []string {
			return c.jobAnnotationMessages(ctx, owner, repo, jobID)
		}, timeouts) {
			timedOut = append(timedOut, run)
			continue
		}
		rest = append(rest, run)
	}
	return timedOut, rest
}

// workflowJobTimeouts answers the timeout-minutes the run's workflow gives a
// job, read on the first ask from the workflow file at the run's own head
// commit, so a run whose cancelled jobs carry no time-limit annotation costs
// no extra request. A job is matched by the name GitHub reports for it, with
// the matrix tail " (...)" dropped. A job that cannot be matched, or whose
// file cannot be read or parsed, answers false: the run stays with a person.
func (c *Client) workflowJobTimeouts(ctx context.Context, owner, repo string, run *gh.WorkflowRun) func(*gh.WorkflowJob) (time.Duration, bool) {
	var (
		once   sync.Once
		byName map[string]time.Duration
	)
	return func(job *gh.WorkflowJob) (time.Duration, bool) {
		once.Do(func() { byName = c.readWorkflowJobTimeouts(ctx, owner, repo, run) })
		if byName == nil {
			return 0, false
		}
		name := job.GetName()
		if limit, ok := byName[name]; ok {
			return limit, true
		}
		if i := strings.LastIndex(name, " ("); i > 0 {
			limit, ok := byName[name[:i]]
			return limit, ok
		}
		return 0, false
	}
}

// readWorkflowJobTimeouts reads the workflow file at the run's head commit -
// from the fork's repository when the head is one - and maps every name a job
// of it can report, its key, its name, and that name with the matrix tail
// dropped, to the timeout-minutes it runs under, the largest one where names
// agree, so the answer is never less than the limit the file gives. A
// pull_request run executes the head merged into its base, so a head that
// does not carry the workflow file itself reads the timeouts of the commit it
// branched from: only a base that raised a timeout after that can make the
// answer smaller than the limit the job ran under, and the head's author
// cannot choose that. It answers nil when anything cannot be read.
func (c *Client) readWorkflowJobTimeouts(ctx context.Context, owner, repo string, run *gh.WorkflowRun) map[string]time.Duration {
	if c == nil || c.client == nil || run == nil || run.GetPath() == "" || run.GetHeadSHA() == "" {
		return nil
	}
	fileOwner, fileRepo := owner, repo
	if head := run.GetHeadRepository(); head != nil {
		if login := head.GetOwner().GetLogin(); login != "" {
			fileOwner = login
		}
		if name := head.GetName(); name != "" {
			fileRepo = name
		}
	}
	file, _, _, err := c.client.Repositories.GetContents(ctx, fileOwner, fileRepo, run.GetPath(), &gh.RepositoryContentGetOptions{Ref: run.GetHeadSHA()})
	if err != nil || file == nil {
		return nil
	}
	text, err := file.GetContent()
	if err != nil {
		return nil
	}
	var workflow struct {
		Jobs map[string]struct {
			Name           string `yaml:"name"`
			TimeoutMinutes *int   `yaml:"timeout-minutes"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(text), &workflow); err != nil || len(workflow.Jobs) == 0 {
		return nil
	}
	byName := map[string]time.Duration{}
	remember := func(name string, limit time.Duration) {
		if old, ok := byName[name]; !ok || limit > old {
			byName[name] = limit
		}
	}
	for key, job := range workflow.Jobs {
		limit := defaultJobTimeout
		if job.TimeoutMinutes != nil {
			if *job.TimeoutMinutes <= 0 {
				continue
			}
			limit = time.Duration(*job.TimeoutMinutes) * time.Minute
		}
		remember(key, limit)
		if job.Name != "" {
			remember(job.Name, limit)
			if i := strings.LastIndex(job.Name, " ("); i > 0 {
				remember(job.Name[:i], limit)
			}
		}
	}
	return byName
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
