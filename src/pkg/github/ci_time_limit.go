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
// so the text alone is not trusted. The span check narrows forgery to a window
// rather than closing it: a job's `always()` and `cancelled()` steps keep
// running through GitHub's cancellation grace period (about five minutes)
// after a person cancels, and the recorded completed_at includes them, so
// hostile code that printed the annotation can pass the span check when the
// cancel lands within that window of the limit. The opt-in and the run_attempt
// budget bound what even that can cost. annotations returns the annotation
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
// agree, so the answer is never less than the limit that file gives. The file
// at the head is not always the one that governed the run, so the answer is a
// bound the span check compares against, not proof: a pull_request run
// executes the head merged into its base, so a base that raised a timeout
// after the head branched enforces a larger limit than this reads, and a
// pull_request_target run executes the base's copy while this reads the
// head's, so a head that differs can set the value outright. A smaller answer
// only weakens the span check toward trusting the annotation text (the review
// of hivecommons/hive#26947), which the opt-in and the run_attempt budget
// bound. It answers nil when the file cannot be read or names no job; a job
// that cannot be decoded is skipped alone, and a run of only that job stays
// with a person.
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
	// Jobs are decoded one at a time so that a job whose timeout-minutes is an
	// expression (`timeout-minutes: ${{ matrix.timeout }}`, which cannot read
	// as an int) or is otherwise unreadable is skipped alone: the workflow's
	// other jobs keep their limits, and a run of only the unreadable job stays
	// with a person. Decoding the whole file at once would return one type
	// error and disable the re-run for every job in it (the review of
	// hivecommons/hive#26947).
	var workflow struct {
		Jobs map[string]yaml.Node `yaml:"jobs"`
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
	for key, node := range workflow.Jobs {
		var job struct {
			Name           string `yaml:"name"`
			TimeoutMinutes *int   `yaml:"timeout-minutes"`
		}
		if err := node.Decode(&job); err != nil {
			continue
		}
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
	msgs, _ := c.readJobAnnotations(ctx, owner, repo, jobID)
	return msgs
}

// readJobAnnotations returns the annotation messages of one job. all is false
// when a page cannot be read (the messages are then nil) or when the job has
// more annotations than timeLimitAnnotationPages pages hold.
func (c *Client) readJobAnnotations(ctx context.Context, owner, repo string, jobID int64) (msgs []string, all bool) {
	opts := &gh.ListOptions{PerPage: 100}
	for page := 0; page < timeLimitAnnotationPages; page++ {
		anns, resp, err := c.client.Checks.ListCheckRunAnnotations(ctx, owner, repo, jobID, opts)
		if err != nil {
			return nil, false
		}
		for _, a := range anns {
			msgs = append(msgs, a.GetMessage())
		}
		if resp == nil || resp.NextPage == 0 {
			return msgs, true
		}
		opts.Page = resp.NextPage
	}
	return msgs, false
}
