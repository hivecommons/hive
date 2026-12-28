package github

import (
	"context"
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
// A cancelled run is re-run here only by the two optional-run causes (timed out
// or stale, and never got a runner), and only when GitHub's annotation on every
// cancelled job says the job hit its time limit and the job ran at least the
// timeout-minutes its workflow gives it (ci_time_limit.go). The no-change path
// leaves every cancelled run alone. The run itself does not say who or what
// cancelled it: a person, a concurrency group and a job's own timeout-minutes
// all read `cancelled`. A person's cancel must stand, so every other cancelled
// run is left to a person.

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
	ciRerunCauseNoChange           = ciHeadRerunCause{label: "a worker found nothing to change", caller: "hive:no_change_rerun", anyRed: true, staleRed: true, attemptBound: true, keepCancelled: true, workerRequested: true}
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
// as needing no change, at most maxPerHead times each. A cancelled run is left
// as it is. It never pushes. The worker asked for the re-run, so the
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
