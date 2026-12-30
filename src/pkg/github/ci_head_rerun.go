package github

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Bounded re-runs for heads nobody will push to (hivecommons/hive#26368,
// hivecommons/hive#26370).
//
// Two kinds of red head have no one to fix them. A worker reported that the
// pull request needs no change and the red run is noise, and an optional
// check timed out. Both used to wait for a person to press
// "Re-run jobs". Where auto_merge.ci_rerun is on, the stage pass asks for the
// re-run here, behind the same write-back gate, stack-carry, in-flight and
// runner-queue checks as the other re-runs (rerunRedCIHead).
//
// The bound is GitHub's own run_attempt, not process memory: a hive restart
// does not hand a head a fresh budget, and a re-run a person started counts.
//
// A person's cancel must stand, and the run itself does not say who or what
// cancelled it: a person, a concurrency group, a runner that went away and a
// job's own timeout-minutes all read `cancelled`. Its jobs' annotations do.
// The two optional-run causes (timed out or stale, and never got a runner)
// re-run a cancelled run only when GitHub's annotation on every cancelled job
// says the job hit its time limit and the job ran at least the timeout-minutes
// its workflow gives it (ci_time_limit.go). The re-run a worker asked for, and
// the one for a head whose every red run was cut off, re-run a cancelled run
// when a job of it ran and no annotation names who cancelled it
// (ci_cut_off_cancel.go). Every other cancelled run is left to a person.

const (
	// CIRerunSkippedExhausted is the Skipped reason of a head whose re-run
	// budget is spent: a person has to look at the run.
	CIRerunSkippedExhausted = "already-rerun"
	// CIRerunSkippedCancelled is the Skipped reason of a head whose only red
	// runs left were cancelled, by a person for all the hive can tell.
	CIRerunSkippedCancelled = "cancelled-run"
	// CIRerunSkippedForbidden is the Skipped reason when GitHub refused the
	// re-run because the App installation lacks Actions write.
	CIRerunSkippedForbidden = "rerun-forbidden"

	// CIRerunSkippedFailedAgain is the Skipped reason of a head whose re-run
	// failed on the same checks as the attempt before it: a real failure, which
	// a worker fixes and no further re-run answers.
	CIRerunSkippedFailedAgain = "failed-again"

	// ciHeadRerunSettle is how long after a re-run request the head reads as
	// waiting whatever the run listing says: GitHub's listing still shows the
	// finished attempt for a moment.
	ciHeadRerunSettle = 2 * time.Minute
	// ciHeadRerunRecheckAfter is how long a head that was not re-run keeps
	// that answer before its runs are listed again, so a parked head costs one
	// listing per interval and not one per stage pass.
	ciHeadRerunRecheckAfter = 10 * time.Minute

	// ciUnassignedRunnerMaxReruns bounds the re-runs of one run that never got
	// a runner, where max_per_head is lower. Such an attempt ran no code and
	// used no runner time, so it says nothing about the pull request. GitHub's
	// shortage of a runner type lasts for hours.
	ciUnassignedRunnerMaxReruns = 8
	// ciUnassignedRunnerSpacing is how long after a re-run that never got a
	// runner the next one is asked for. The first re-run is not delayed.
	ciUnassignedRunnerSpacing = 3 * time.Hour

	conclusionTimedOut = "timed_out"
)

var (
	ciRerunCauseNoChange           = ciHeadRerunCause{label: "a worker found nothing to change", caller: "hive:no_change_rerun", anyRed: true, staleRed: true, attemptBound: true, keepCancelled: true, workerRequested: true, cutOffCancelRed: true}
	ciRerunCauseUnfinishedOptional = ciHeadRerunCause{label: "unfinished optional check", caller: "hive:unfinished_check_rerun", staleRed: true, timedOutRed: true, attemptBound: true, keepCancelled: true}
)

// CIHeadRerunDetail describes the red runs a bounded re-run judged.
type CIHeadRerunDetail struct {
	// Runs are the red workflow runs' names.
	Runs []string
	// RunID is the first red run, for a link.
	RunID int64
}

type ciHeadRerunMemo struct {
	out CIShutdownRerunOutcome
	at  time.Time
}

var (
	ciHeadRerunMu    sync.Mutex
	ciHeadRerunMemos = map[string]ciHeadRerunMemo{}
)

// RerunNoChangeHead re-runs the red workflow runs on a head a worker reported
// as needing no change, at most maxPerHead times each. A cancelled run is
// re-run only when it was cut off and nobody chose to cancel it
// (ci_cut_off_cancel.go). It never pushes. The worker asked for the re-run, so the
// write-back gate does not ask for an opt-in label on a pull request the hive
// did not open (writeback.ReasonWorkerRequestedRerun, hivecommons/hive#27632).
//
// Only a run that already ran on the head and ended failure, timed out or
// stale is restarted (ciShutdownHeadRuns). A run that waits for a maintainer's
// approval (action_required) is never listed and nothing here approves one, so
// a fork's first run is not started this way.
func (c *Client) RerunNoChangeHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (CIShutdownRerunOutcome, error) {
	return c.rerunHeadBounded(ctx, repo, number, headSHA, author, maxPerHead, ciRerunCauseNoChange)
}

// RerunUnfinishedOptionalHead re-runs the workflow runs on a head that ended
// timed out or stale, or that GitHub cancelled at a job's time limit, at most
// maxPerHead times. Any other cancelled run is left as it is, and so is a whole
// head with a real failure among its red runs: that needs a fix. It never
// pushes.
func (c *Client) RerunUnfinishedOptionalHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (CIShutdownRerunOutcome, error) {
	return c.rerunHeadBounded(ctx, repo, number, headSHA, author, maxPerHead, ciRerunCauseUnfinishedOptional)
}

// ciRerunCauseCutOff is the cause of RerunCutOffHead.
var ciRerunCauseCutOff = ciHeadRerunCause{label: "every red run was cut off", caller: "hive:cut_off_rerun", staleRed: true, timedOutRed: true, attemptBound: true, keepCancelled: true, cutOffCancelRed: true, conclusionOnly: true}

// RerunCutOffHead re-runs the red workflow runs on a head nobody asked about
// when none of them failed: every one ended timed out or stale, or cancelled
// without anybody choosing to cancel it (ci_cut_off_cancel.go). There is
// nothing on such a head for a worker or the author to fix. A head with a run
// that concluded `failure` is left whole, and so is a run a person or a
// concurrency group cancelled. At most maxPerHead times each; it never pushes.
// Nobody asked for this re-run, so the write-back gate asks for what it asks
// of any re-run on a pull request the hive did not open.
func (c *Client) RerunCutOffHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (CIShutdownRerunOutcome, error) {
	return c.rerunHeadBounded(ctx, repo, number, headSHA, author, maxPerHead, ciRerunCauseCutOff)
}

// ciRerunCauseBotPR is the cause of RerunBotPRHead.
var ciRerunCauseBotPR = ciHeadRerunCause{label: "red CI on a bot's pull request", caller: "hive:bot_pr_rerun", anyRed: true, staleRed: true, attemptBound: true, keepCancelled: true}

// RerunBotPRHead re-runs the failed jobs of the red workflow runs on a head
// another bot opened, at most maxPerHead times each. The hive pushes nothing to
// such a branch and the bot does not look at its CI, so the re-run is the only
// thing that can clear a transient failure before the bot's next run. A
// cancelled run is left as it is. It never pushes (hivecommons/hive#27329).
func (c *Client) RerunBotPRHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (CIShutdownRerunOutcome, error) {
	return c.rerunHeadBounded(ctx, repo, number, headSHA, author, maxPerHead, ciRerunCauseBotPR)
}

// ciRerunCauseUnassignedRunner is the cause of RerunUnassignedRunnerHead.
var ciRerunCauseUnassignedRunner = ciHeadRerunCause{label: "optional run never got a runner", caller: "hive:unassigned_runner_rerun", staleRed: true, timedOutRed: true, attemptBound: true, keepCancelled: true, unassignedRunnerRed: true}

// RerunUnassignedRunnerHead re-runs the failed jobs of the workflow runs on a
// head that ended `failure` only because GitHub never gave their jobs a runner
// (runRedOnUnassignedRunner), spaced and bounded as ciRunsDue says, together
// with any timed-out or stale run beside them, and any run GitHub cancelled at
// a job's time limit, told by its annotation and its recorded span
// (ci_time_limit.go), at most maxPerHead times each.
// Any other cancelled run is left as it is, and so is a whole head with any
// other failure among its red runs: that needs a fix. It never pushes
// (hivecommons/hive#26444).
func (c *Client) RerunUnassignedRunnerHead(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int) (CIShutdownRerunOutcome, error) {
	return c.rerunHeadBounded(ctx, repo, number, headSHA, author, maxPerHead, ciRerunCauseUnassignedRunner)
}

func (c *Client) rerunHeadBounded(ctx context.Context, repo string, number int, headSHA, author string, maxPerHead int, cause ciHeadRerunCause) (CIShutdownRerunOutcome, error) {
	if c == nil || c.client == nil {
		return CIShutdownRerunOutcome{}, ErrNoGitHubClient
	}
	if maxPerHead <= 0 || headSHA == "" {
		return CIShutdownRerunOutcome{Skipped: "rerun-off"}, nil
	}
	owner, name := c.splitRepo(repo)
	key := strings.ToLower(ciShutdownRerunKey(owner+"/"+name, number, headSHA)) + "|" + cause.caller
	now := time.Now()
	ciHeadRerunMu.Lock()
	memo, ok := ciHeadRerunMemos[key]
	ciHeadRerunMu.Unlock()
	if ok {
		switch age := now.Sub(memo.at); {
		case memo.out.Rerun && age < ciHeadRerunSettle:
			return CIShutdownRerunOutcome{Waiting: true, Detail: memo.out.Detail}, nil
		case memo.out.Skipped != "" && age < ciHeadRerunRecheckAfter:
			return memo.out, nil
		case memo.out.Waiting && memo.out.Detail != nil && age < ciHeadRerunRecheckAfter:
			// Waiting for the next try at a runner, not for a run in flight
			// (that wait names no runs).
			return memo.out, nil
		}
	}
	cause.maxPerHead = maxPerHead
	out, err := c.rerunRedCIHead(ctx, repo, number, headSHA, author, cause)
	if err != nil {
		// Remembered like a skip, so a run GitHub refuses to re-run for a
		// reason of its own (too old, workflow gone) is not asked every pass.
		out = CIShutdownRerunOutcome{Skipped: "rerun-failed", Detail: out.Detail}
	}
	ciHeadRerunMu.Lock()
	if len(ciHeadRerunMemos) >= ciShutdownRerunHeadMemory {
		for k, m := range ciHeadRerunMemos {
			if now.Sub(m.at) >= ciHeadRerunRecheckAfter {
				delete(ciHeadRerunMemos, k)
			}
		}
	}
	ciHeadRerunMemos[key] = ciHeadRerunMemo{out: out, at: now}
	ciHeadRerunMu.Unlock()
	if out.Rerun {
		noteCIHeadRerun(CIHeadRerunEvent{Repo: owner + "/" + name, Number: number, HeadSHA: headSHA, Cause: cause.label, Caller: cause.caller, Detail: out.Detail, At: now})
	}
	return out, err
}

// ciRunsDue keeps the runs that may be re-run now under maxPerHead re-runs.
// run_attempt is 1 for a run never re-run. A run in unassigned (keyed by run
// ID) never got a runner: it has its own bound, and after its first re-run the
// next one waits ciUnassignedRunnerSpacing from the end of the last attempt.
// waiting reports that such a run will be due later.
func ciRunsDue(runs []*gh.WorkflowRun, maxPerHead int, unassigned map[int64]bool, now time.Time) (due []*gh.WorkflowRun, waiting bool) {
	for _, run := range runs {
		limit := maxPerHead
		if unassigned[run.GetID()] {
			limit = max(maxPerHead, ciUnassignedRunnerMaxReruns)
		}
		if run.GetRunAttempt() > limit {
			continue
		}
		if unassigned[run.GetID()] && run.GetRunAttempt() > 1 && now.Sub(run.GetUpdatedAt().Time) < ciUnassignedRunnerSpacing {
			waiting = true
			continue
		}
		due = append(due, run)
	}
	return due, waiting
}

// splitCancelledRuns separates the runs that ended cancelled from the rest.
func splitCancelledRuns(runs []*gh.WorkflowRun) (rest, cancelled []*gh.WorkflowRun) {
	for _, run := range runs {
		if strings.EqualFold(run.GetConclusion(), sharedCIConclusionCancelled) {
			cancelled = append(cancelled, run)
			continue
		}
		rest = append(rest, run)
	}
	return rest, cancelled
}

func ciHeadRerunDetail(runs []*gh.WorkflowRun) *CIHeadRerunDetail {
	d := &CIHeadRerunDetail{}
	for _, run := range runs {
		name := strings.TrimSpace(run.GetName())
		if name == "" {
			name = "run " + strconv.FormatInt(run.GetID(), 10)
		}
		d.Runs = append(d.Runs, name)
		if d.RunID == 0 {
			d.RunID = run.GetID()
		}
	}
	return d
}

// resetCIHeadRerunMemosForTest forgets every remembered answer.
func resetCIHeadRerunMemosForTest() {
	ciHeadRerunMu.Lock()
	defer ciHeadRerunMu.Unlock()
	ciHeadRerunMemos = map[string]ciHeadRerunMemo{}
	ciHeadRerunPending = nil
	ciHeadRerunLast = map[string]CIHeadRerunEvent{}
}

// CIHeadRerunEvent is one bounded re-run the hive started on a head.
type CIHeadRerunEvent struct {
	// Repo is "owner/name".
	Repo    string
	Number  int
	HeadSHA string
	// Cause says in words why the hive re-ran; Caller is the same as a fixed
	// token ("hive:cut_off_rerun").
	Cause  string
	Caller string
	// Detail names the runs that were re-run.
	Detail *CIHeadRerunDetail
	At     time.Time
}

// Runs are the names of the runs the event re-ran.
func (e CIHeadRerunEvent) Runs() []string {
	if e.Detail == nil {
		return nil
	}
	return e.Detail.Runs
}

// ciHeadRerunEventMemory bounds the events kept for the dashboard to record.
// Far above the re-runs between two of its sweeps.
const ciHeadRerunEventMemory = 256

var (
	// ciHeadRerunPending are the events nobody recorded yet; ciHeadRerunLast
	// is the newest event per pull request. Both are guarded by ciHeadRerunMu.
	ciHeadRerunPending []CIHeadRerunEvent
	ciHeadRerunLast    = map[string]CIHeadRerunEvent{}
)

func noteCIHeadRerun(e CIHeadRerunEvent) {
	ciHeadRerunMu.Lock()
	defer ciHeadRerunMu.Unlock()
	ciHeadRerunPending = append(ciHeadRerunPending, e)
	if over := len(ciHeadRerunPending) - ciHeadRerunEventMemory; over > 0 {
		ciHeadRerunPending = append([]CIHeadRerunEvent(nil), ciHeadRerunPending[over:]...)
	}
	if len(ciHeadRerunLast) >= ciShutdownRerunHeadMemory {
		for k, old := range ciHeadRerunLast {
			if e.At.Sub(old.At) >= ciHeadRerunRecheckAfter {
				delete(ciHeadRerunLast, k)
			}
		}
	}
	ciHeadRerunLast[noChangeHeadKey(e.Repo, e.Number)] = e
}

// TakeCIHeadRerunEvents returns the bounded re-runs started since the last
// call, oldest first, and forgets them. The dashboard records each on its
// pull request and in the audit log.
func TakeCIHeadRerunEvents() []CIHeadRerunEvent {
	ciHeadRerunMu.Lock()
	defer ciHeadRerunMu.Unlock()
	out := ciHeadRerunPending
	ciHeadRerunPending = nil
	return out
}

// LastCIHeadRerun is the newest bounded re-run the hive started on repo
// ("owner/repo") #number at exactly head, since this process started.
func LastCIHeadRerun(repo string, number int, head string) (CIHeadRerunEvent, bool) {
	ciHeadRerunMu.Lock()
	defer ciHeadRerunMu.Unlock()
	e, ok := ciHeadRerunLast[noChangeHeadKey(repo, number)]
	if !ok || head == "" || !strings.EqualFold(e.HeadSHA, strings.TrimSpace(head)) {
		return CIHeadRerunEvent{}, false
	}
	return e, true
}

var (
	noChangeHeadsMu sync.RWMutex
	noChangeHeads   = map[string]string{}
)

func noChangeHeadKey(repo string, number int) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number)
}

// PublishNoChangeHeads replaces the set of pull request heads a worker
// reported as needing no change, keyed "owner/repo#number" (case
// insensitive). The dashboard's lane ledger is the durable record; the stage
// pass reads this copy through NoChangeReportedAt.
func PublishNoChangeHeads(heads map[string]string) {
	next := make(map[string]string, len(heads))
	for key, head := range heads {
		next[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(head)
	}
	noChangeHeadsMu.Lock()
	noChangeHeads = next
	noChangeHeadsMu.Unlock()
}

// NoChangeReportedAt reports whether a worker's "nothing to change" stands
// for repo ("owner/repo") #number at exactly head.
func NoChangeReportedAt(repo string, number int, head string) bool {
	head = strings.TrimSpace(head)
	if head == "" {
		return false
	}
	noChangeHeadsMu.RLock()
	defer noChangeHeadsMu.RUnlock()
	return strings.EqualFold(noChangeHeads[noChangeHeadKey(repo, number)], head)
}

var (
	cutOffHeadsMu sync.RWMutex
	cutOffHeads   = map[string]string{}
)

// PublishCutOffHeads replaces the set of pull request heads whose every red
// check ended without a verdict (cancelled, timed out, stale) and none failed,
// keyed "owner/repo#number" (case insensitive). The dashboard reads it off the
// pull request listing; the stage pass reads this copy through
// CutOffReportedAt, so that it lists a head's runs only where there is
// something for RerunCutOffHead to judge.
func PublishCutOffHeads(heads map[string]string) {
	next := make(map[string]string, len(heads))
	for key, head := range heads {
		next[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(head)
	}
	cutOffHeadsMu.Lock()
	cutOffHeads = next
	cutOffHeadsMu.Unlock()
}

// CutOffReportedAt reports whether the listing shows repo ("owner/repo")
// #number at exactly head with every red check cut off and none failed.
func CutOffReportedAt(repo string, number int, head string) bool {
	head = strings.TrimSpace(head)
	if head == "" {
		return false
	}
	cutOffHeadsMu.RLock()
	defer cutOffHeadsMu.RUnlock()
	return strings.EqualFold(cutOffHeads[noChangeHeadKey(repo, number)], head)
}

// checksFailedAgain names the jobs that failed in the last two attempts of a
// red run. A failure that comes back is not a flake. A run on its first attempt
// names none, and neither does one whose jobs cannot be read: the re-run then
// goes on as before.
func (c *Client) checksFailedAgain(ctx context.Context, owner, repo string, runs []*gh.WorkflowRun) []string {
	var again []string
	for _, run := range runs {
		attempt := run.GetRunAttempt()
		if attempt < 2 || run.GetConclusion() != "failure" {
			continue
		}
		last, err := c.failedJobNames(ctx, owner, repo, run.GetID(), attempt)
		if err != nil || len(last) == 0 {
			continue
		}
		before, err := c.failedJobNames(ctx, owner, repo, run.GetID(), attempt-1)
		if err != nil {
			continue
		}
		for _, name := range last {
			if slices.Contains(before, name) && !slices.Contains(again, name) {
				again = append(again, name)
			}
		}
	}
	return again
}

// failedJobNames lists the jobs that ended failure in one attempt of a run.
func (c *Client) failedJobNames(ctx context.Context, owner, repo string, runID int64, attempt int) ([]string, error) {
	var names []string
	opts := &gh.ListOptions{PerPage: 100}
	for {
		jobs, resp, err := c.client.Actions.ListWorkflowJobsAttempt(ctx, owner, repo, runID, int64(attempt), opts)
		if err != nil {
			return nil, err
		}
		for _, j := range jobs.Jobs {
			if j.GetConclusion() == "failure" {
				names = append(names, j.GetName())
			}
		}
		if resp == nil || resp.NextPage == 0 {
			return names, nil
		}
		opts.Page = resp.NextPage
	}
}
