package github

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Runner-shutdown CI re-run (hivecommons/hive#22622).
//
// A run a runner shutdown or a cancel cut off used to reach the
// contributor as an ordinary failing check, and the fix task answered it
// with an empty "ci: re-run after runner shutdown" commit: a new head that
// discards the run's cache and starts every workflow from scratch
// (observed on tuna-os/tuna-desktop, 2026-12-09: 71 queued workflow runs,
// most of them full ci runs on constituents nothing gated any more). This
// file is the deterministic answer: when every completed red run on the
// head was cancelled, re-run through the Actions API - failed jobs for a
// failed run, the workflow for a cancelled one (a cancelled run has no
// failed job for that endpoint, the same distinction the shared-CI re-run
// makes) - and never push.
//
// The re-run is an unsolicited write on a contributor's item, so it
// consults the write-back gate (KindCIRerun) exactly like the transient
// re-run: where the operator's policy does not grant the kind for a
// foreign item (the default needs the repo's level and review opt-in
// label, or a per-repo full mode), the re-run is skipped and the normal
// nudge proceeds - its prompt carries the no-retrigger instruction either
// way. It backs off for the forbidden TTL when GitHub refuses, and never
// acts for a PR an open stack PR carries: the stack gates the merge, so
// re-running the constituent's jobs only competes for runners (#22615).
// Nor does it re-run while the repository's runner queue is saturated
// (the CI pressure level published each eval cycle, #22649): a re-run
// there only lengthens the queue that cancelled the run, so the head is
// skipped as "queue-saturated" without spending its budget, the caller
// holds the contributor nudge, and a later pass re-runs it once the queue
// drains.
//
// RerunTransientCIHead extends the same re-run to a head whose every
// failing check the hive's own scanner triaged as transient
// (hivecommons/hive#22886): a step timeout concludes `failure`, so the
// cancelled-only test sent it to the contributor as a fix task the relay
// could only answer with "nothing to change".

// CIShutdownRerunSkippedQueueSaturated is the Skipped reason for a head
// whose re-run is deferred because the repository's runner queue is
// saturated. Unlike the other skips it is not a hand-off to the
// contributor: the caller holds the nudge, since the head is re-run on a
// later pass once the queue drains.
const CIShutdownRerunSkippedQueueSaturated = "queue-saturated"

// ciShutdownRerunMaxPerHead bounds how many API re-runs one head gets.
// Two covers the single retry that distinguishes a dead runner from a
// saturated queue; beyond that the contributor nudge resumes with the
// no-retrigger-commit instruction.
const ciShutdownRerunMaxPerHead = 2

// transientCIRerunMaxPerHead bounds RerunTransientCIHead: a head the
// hive triaged as transient is re-run once, like the fix loop's transient
// re-run for hive-agent PRs (cmd/hive transient_ci_rerun.go). A re-run that
// goes red again is a new failure for the contributor (or a fresh triage),
// not another re-run.
const transientCIRerunMaxPerHead = 1

// cancelledCheckRerunMaxPerHead bounds RerunCancelledCheckHead. A required
// check the runner cancelled once may be re-run once per head; if it is
// cancelled again the PR stays parked for a person instead of looping on
// API calls. Counted in the same per-head ledger as the other re-run causes.
const cancelledCheckRerunMaxPerHead = 1

// ciHeadRerunCause is what a head-level re-run answers: a runner shutdown
// (every red run cancelled), the hive's own transient triage of every
// failing check (hivecommons/hive#22886), or a cancelled or stale required
// check on an approved, otherwise-ready PR
// (hivecommons/forager#145).
type ciHeadRerunCause struct {
	// label names the cause in the write-back preview and errors.
	label string
	// caller tags the REST calls.
	caller string
	// maxPerHead is the cause's budget in the shared per-head ledger.
	maxPerHead int
	// anyRed re-runs the red runs whatever their conclusion; without it a
	// head with a non-cancelled red run is skipped as "not-shutdown".
	anyRed bool
	// staleRed counts GitHub's own `stale` conclusion among the red runs a
	// re-run may answer. Only the cancelled-required-check cause sets it: the
	// runner-shutdown path keeps its pre-existing cancelled-only meaning, so
	// a stale-only head there is not even listed red and the nudge proceeds
	// as it always did (the scope finding on #25815's second review).
	staleRed bool
	// timedOutRed lets a run that concluded timed_out be re-run like a
	// cancelled one: an optional check cut off by its time limit. With
	// keepCancelled it also re-runs a cancelled run GitHub says hit that limit.
	timedOutRed bool
	// attemptBound bounds the re-runs by GitHub's run_attempt instead of the
	// in-memory ledger (ci_head_rerun.go).
	attemptBound bool
	// keepCancelled leaves cancelled runs alone and re-runs only the others, so
	// that a person's cancel stands; timedOutRed excepts a time-limit cancel
	// (ci_head_rerun.go).
	keepCancelled bool
	// unassignedRunnerRed makes the cause read no job log: a red run is
	// re-runnable when its conclusion is eligible, or when it ended `failure`
	// only because GitHub never gave its jobs a runner
	// (runRedOnUnassignedRunner, hivecommons/hive#26444).
	unassignedRunnerRed bool
	// workerRequested states to the write-back gate that a worker the hive
	// handed the pull request to asked for this re-run
	// (writeback.Item.WorkerRequestedRerun). Only the no-change cause sets it.
	workerRequested bool
	// cutOffCancelRed lets a cause that keeps cancelled runs (keepCancelled)
	// re-run the ones nobody chose to cancel: a job of the run ran, and no
	// annotation GitHub wrote on its jobs names a person, an app or a
	// concurrency group as the one that cancelled it (ci_cut_off_cancel.go).
	cutOffCancelRed bool
	// conclusionOnly judges a red run by its conclusion alone: a `failure` is
	// a real failure and no job log is read to see whether git transport
	// caused it. The cut-off cause sets it, since it looks at every red head.
	conclusionOnly bool
}

var (
	ciRerunCauseShutdown       = ciHeadRerunCause{label: "runner shutdown", caller: "hive:ci_shutdown_rerun", maxPerHead: ciShutdownRerunMaxPerHead}
	ciRerunCauseTransient      = ciHeadRerunCause{label: "transient CI triage", caller: "hive:transient_ci_rerun", maxPerHead: transientCIRerunMaxPerHead, anyRed: true}
	ciRerunCauseCancelledCheck = ciHeadRerunCause{label: "cancelled required check", caller: "hive:cancelled_check_rerun", maxPerHead: cancelledCheckRerunMaxPerHead, staleRed: true}
)

// conclusionEligible reports whether a completed red run's conclusion may be
// answered with a re-run instead of a fix. `cancelled` — and, for a cause
// that counts it, GitHub's own `stale` — carries no verdict: nobody failed,
// and a re-run is the only answer that does not push a new head. A `failure`
// or `timed_out` never is: that needs a fixer, not another run.
func (cause ciHeadRerunCause) conclusionEligible(conclusion string) bool {
	if conclusion == sharedCIConclusionCancelled {
		return true
	}
	if cause.timedOutRed && conclusion == conclusionTimedOut {
		return true
	}
	return cause.staleRed && strings.EqualFold(conclusion, sharedCIConclusionStale)
}

// ciShutdownRerunHeadMemory bounds the per-head attempt ledger; the oldest
// entry is evicted first. Far above one governed repository's red heads.
const ciShutdownRerunHeadMemory = 1024

// CIShutdownRerunOutcome is what RerunShutDownCIHead (or
// RerunTransientCIHead) did about one head's runner-shutdown (or
// transient-triaged) CI failure.
type CIShutdownRerunOutcome struct {
	// Rerun is true when a re-run request reached GitHub for this head.
	Rerun bool
	// Waiting is true when a run on the head is still queued or in
	// progress (a re-run the hive or a fresh push started): the fix nudge
	// must wait, not push a new head over it.
	Waiting bool
	// Skipped names why no re-run happened: "carried" (an open stack PR
	// carries this PR), "no-failed-runs" (no Actions run backs the red
	// check: external CI, or already resolved - the nudge proceeds),
	// "not-shutdown" (a real failure is among the red runs),
	// "already-rerun" (the per-head budget is spent), "cancelled-run" (only
	// cancelled runs are left, bounded re-runs only), "queue-saturated"
	// (the repository's runner queue is saturated), "rerun-forbidden",
	// or the write-back gate's reason.
	Skipped string
	// Detail names the red runs; set only by the bounded re-runs of
	// ci_head_rerun.go.
	Detail *CIHeadRerunDetail
}

// ciShutdownRerunAttempt is one head's spent re-run budget.
type ciShutdownRerunAttempt struct {
	attempts int
	at       time.Time
}

var (
	ciShutdownRerunMu    sync.Mutex
	ciShutdownRerunHeads = map[string]ciShutdownRerunAttempt{}
)

// ciShutdownRerunKey is the attempt ledger's key: a contributor's new push
// is a new head and gets a fresh budget.
func ciShutdownRerunKey(repo string, number int, headSHA string) string {
	return repo + "#" + fmt.Sprint(number) + "@" + headSHA
}

// RerunShutDownCIHead answers a runner-shutdown CI failure on one head by
// re-running the failed jobs through the Actions API instead of letting a
// fix task push an empty retrigger commit. It re-runs only when every
// completed red run on the head was cancelled or failed on git transport
// (runRedOnGitTransport; a pure infrastructure failure), only when the PR
// still gates something (never for a PR an
// open stack PR carries, #22615), only while the repository's runner
// queue is not saturated, at most ciShutdownRerunMaxPerHead times per
// head, and only when the write-back gate allows the write. It never
// pushes a commit.
func (c *Client) RerunShutDownCIHead(ctx context.Context, repo string, number int, headSHA, author string) (CIShutdownRerunOutcome, error) {
	return c.rerunRedCIHead(ctx, repo, number, headSHA, author, ciRerunCauseShutdown)
}

// RerunTransientCIHead is RerunShutDownCIHead for a head whose every
// failing check the hive's own `hive-ci-transient` triage covers
// (PullRequest.TransientCITriaged, hivecommons/hive#22886): a step timeout
// or runner fault that concludes `failure`, not `cancelled`, which the
// runner-shutdown test skips as "not-shutdown". The triage stands in for
// that test, so the red runs are re-run whatever their conclusion, once
// per head (transientCIRerunMaxPerHead, counted in the same per-head
// ledger), behind the same stack-carry, write-back gate, forbidden,
// in-flight and runner-queue checks. Once that budget is spent the head is
// answered as RerunShutDownCIHead answers it, so a head whose red runs were
// all cancelled keeps that path's second attempt. It never pushes.
func (c *Client) RerunTransientCIHead(ctx context.Context, repo string, number int, headSHA, author string) (CIShutdownRerunOutcome, error) {
	out, err := c.rerunRedCIHead(ctx, repo, number, headSHA, author, ciRerunCauseTransient)
	if err == nil && out.Skipped == "already-rerun" {
		return c.rerunRedCIHead(ctx, repo, number, headSHA, author, ciRerunCauseShutdown)
	}
	return out, err
}

// RerunCancelledCheckHead answers a PR whose only remaining blocker is a
// required check (or run) GitHub concluded `cancelled` or `stale` by
// re-running the affected workflows through the Actions API. An approved,
// otherwise-ready PR has nobody to fix such a check — hivecommons/forager#145
// sat for hours on a cancelled `Accessibility gate (WebKitGTK)` job because
// nothing re-runs a cancelled job — so this path re-runs it instead of asking
// the author or a fixer for a new head.
//
// It never re-runs a `failure`/`timed_out` run (that needs a fixer) — a
// genuine failure is answered "not-shutdown" even while sibling runs on the
// head are still in flight, so it is never masked as a wait — never acts
// for a carried PR, a saturated runner queue or a write-back refusal, and
// is bounded to cancelledCheckRerunMaxPerHead per head. The caller records
// the wait as reason `check-cancelled:rerun`.
func (c *Client) RerunCancelledCheckHead(ctx context.Context, repo string, number int, headSHA, author string) (CIShutdownRerunOutcome, error) {
	return c.rerunRedCIHead(ctx, repo, number, headSHA, author, ciRerunCauseCancelledCheck)
}

// rerunRedCIHead is the re-run behind RerunShutDownCIHead,
// RerunTransientCIHead and RerunCancelledCheckHead; cause sets the budget,
// whether a non-cancelled red run stops it, and whether GitHub's own
// `stale` conclusion counts as a re-runnable red at all.
func (c *Client) rerunRedCIHead(ctx context.Context, repo string, number int, headSHA, author string, cause ciHeadRerunCause) (CIShutdownRerunOutcome, error) {
	if c == nil || c.client == nil {
		return CIShutdownRerunOutcome{}, ErrNoGitHubClient
	}
	owner, name := c.splitRepo(repo)
	repo = owner + "/" + name
	// The consolidator's inbound half (#22615): a carried PR gates nothing
	// while its stack is open, so its runner-shutdown failures are the
	// stack's to answer, not a re-run's.
	if _, carried := c.StackCarriedIn(repo, number); carried {
		return CIShutdownRerunOutcome{Skipped: "carried"}, nil
	}
	key := ciShutdownRerunKey(repo, number, headSHA)
	ciShutdownRerunMu.Lock()
	attempt, seen := ciShutdownRerunHeads[key]
	if seen && !cause.attemptBound && attempt.attempts >= cause.maxPerHead {
		ciShutdownRerunMu.Unlock()
		return CIShutdownRerunOutcome{Skipped: "already-rerun"}, nil
	}
	ciShutdownRerunMu.Unlock()
	item := writeback.Item{Number: number, IsPR: true, Author: author,
		HiveAuthored: author != "" && c.IsHiveAuthorLogin(author), WorkerRequestedRerun: cause.workerRequested}
	preview := fmt.Sprintf("re-run the failed jobs on %s#%d at %s (%s)", repo, number, shortSHA(headSHA), cause.label)
	if d := c.WritebackAllowed(repo, item, writeback.KindCIRerun, preview); !d.Allowed {
		return CIShutdownRerunOutcome{Skipped: d.Reason}, nil
	}
	// A head a worker called "nothing to change" is still read while the
	// repository's refusal stands: a person may have re-run it, and the same
	// checks failing again make it a worker's.
	noWay := c.noWayToRerun(ctx, owner, name)
	if noWay && !cause.workerRequested {
		return CIShutdownRerunOutcome{Skipped: CIRerunSkippedForbidden}, nil
	}
	runs, inFlight, err := c.ciShutdownHeadRuns(ctx, owner, name, headSHA, cause)
	if err != nil {
		return CIShutdownRerunOutcome{}, err
	}
	// The eligibility check comes before the in-flight wait: a real failure
	// among the red runs is known whatever else is in flight, so
	// "not-shutdown" must win over "waiting". The other order answered an
	// approved PR whose red was a genuine `failure` while a sibling run was
	// still settling with Waiting, and the caller recorded a re-run it never
	// took (the medium finding on #25815's second review).
	unassigned := map[int64]bool{}
	for _, run := range runs {
		if cause.unassignedRunnerRed {
			if cause.conclusionEligible(run.GetConclusion()) {
				continue
			}
			if !c.runRedOnUnassignedRunner(ctx, owner, name, run) {
				// A real failure is among the red runs: it needs a fix.
				return CIShutdownRerunOutcome{Skipped: "not-shutdown"}, nil
			}
			unassigned[run.GetID()] = true
			continue
		}
		if !cause.anyRed && !cause.conclusionEligible(run.GetConclusion()) && (cause.conclusionOnly || !c.runRedOnGitTransport(ctx, owner, name, run)) {
			// A real failure is among the red runs: the contributor's to
			// fix, not a re-run's.
			return CIShutdownRerunOutcome{Skipped: "not-shutdown"}, nil
		}
	}
	if inFlight > 0 {
		// A run on the head is still queued or in progress - the re-run
		// this path started, or a fresh push's first run. The fix nudge
		// must not push a new head over it.
		return CIShutdownRerunOutcome{Waiting: true}, nil
	}
	if len(runs) == 0 {
		// No Actions run backs the red check (external CI), or it already
		// resolved. Nothing for the re-run to act on and nothing to wait
		// on: the normal nudge proceeds.
		return CIShutdownRerunOutcome{Skipped: "no-failed-runs"}, nil
	}
	if cause.keepCancelled {
		rest, cancelled := splitCancelledRuns(runs)
		switch {
		case len(cancelled) == 0:
		case cause.cutOffCancelRed:
			// A run that was cut off, and that nobody chose to cancel, is
			// re-run; a person's cancel and a concurrency group's stand.
			cutOff, others := c.splitCutOffCancels(ctx, owner, name, cancelled)
			rest, cancelled = append(rest, cutOff...), others
		case cause.timedOutRed:
			// GitHub ends a run its own time limit cut off as `cancelled` too,
			// and says so on the job: that one is a timeout, not a person's.
			timedOut, others := c.splitTimeLimitRuns(ctx, owner, name, cancelled)
			rest, cancelled = append(rest, timedOut...), others
		}
		if len(rest) == 0 {
			return CIShutdownRerunOutcome{Skipped: CIRerunSkippedCancelled, Detail: ciHeadRerunDetail(cancelled)}, nil
		}
		runs = rest
	}
	if cause.workerRequested {
		if again := c.checksFailedAgain(ctx, owner, name, runs); len(again) > 0 {
			NoteCIFailedAgain(repo, number, headSHA, again)
			return CIShutdownRerunOutcome{Skipped: CIRerunSkippedFailedAgain, Detail: &CIHeadRerunDetail{Runs: again, RunID: runs[0].GetID()}}, nil
		}
		if noWay {
			NoteCIRerunRefused(repo, number, headSHA, c.ciRerunNoWay(repo), runs[0].GetID())
			return CIShutdownRerunOutcome{Skipped: CIRerunSkippedForbidden, Detail: ciHeadRerunDetail(runs)}, nil
		}
	}
	var detail *CIHeadRerunDetail
	if cause.attemptBound {
		detail = ciHeadRerunDetail(runs)
		due, waiting := ciRunsDue(runs, cause.maxPerHead, unassigned, time.Now())
		if len(due) == 0 && waiting {
			return CIShutdownRerunOutcome{Waiting: true, Detail: detail}, nil
		}
		if len(due) == 0 {
			return CIShutdownRerunOutcome{Skipped: CIRerunSkippedExhausted, Detail: detail}, nil
		}
		runs = due
	}
	// The runner queue gate (#22622): on a saturated queue (the 71-queued-
	// runs motivating case) a re-run only adds to the backlog. Checked
	// last, after the in-flight wait, so a head with a run still settling
	// keeps waiting; the budget is untouched, so the head is re-run on a
	// later pass once the queue drains.
	if CIPressureSaturatedFor(repo) {
		return CIShutdownRerunOutcome{Skipped: CIShutdownRerunSkippedQueueSaturated, Detail: detail}, nil
	}
	out := CIShutdownRerunOutcome{Detail: detail}
	for _, run := range runs {
		if err := c.rerunSharedCIRun(WithRESTCaller(ctx, cause.caller), owner, name, number, run); err != nil {
			if errors.Is(err, errCIRerunRequestLimit) {
				out.Skipped = CIRerunSkippedExhausted
				return out, nil
			}
			if isWriteForbiddenError(err) {
				c.markSharedCIRerunForbidden(repo)
				NoteCIRerunRefused(repo, number, headSHA, c.ciRerunNoWay(repo), run.GetID())
				out.Skipped = CIRerunSkippedForbidden
				return out, nil
			}
			return out, fmt.Errorf("re-running run %d of %s (%s): %w", run.GetID(), repo, cause.label, err)
		}
		out.Rerun = true
	}
	if out.Rerun {
		ClearCIRerunRefused(repo, number)
	}
	ciShutdownRerunMu.Lock()
	attempt.attempts++
	attempt.at = time.Now()
	ciShutdownRerunHeads[key] = attempt
	if len(ciShutdownRerunHeads) > ciShutdownRerunHeadMemory {
		oldestKey := ""
		var oldest time.Time
		for k, a := range ciShutdownRerunHeads {
			if oldestKey == "" || a.at.Before(oldest) {
				oldestKey, oldest = k, a.at
			}
		}
		delete(ciShutdownRerunHeads, oldestKey)
	}
	ciShutdownRerunMu.Unlock()
	return out, nil
}

// resetCIShutdownRerunLedgerForTest empties the per-head attempt ledger.
func resetCIShutdownRerunLedgerForTest() {
	ciShutdownRerunMu.Lock()
	defer ciShutdownRerunMu.Unlock()
	ciShutdownRerunHeads = map[string]ciShutdownRerunAttempt{}
}

// ciShutdownHeadRuns lists the workflow runs for one head SHA the way
// latestFailedWorkflowRuns does (newest per workflow, so a run cancelled by
// a later push or re-run stays out), and reports both the runs that
// completed red (failure, timed_out, cancelled, and stale only for a cause
// that counts it) and how many runs on the head are still queued or in
// progress. The in-flight count is what tells a re-run settling from a head
// whose red check no Actions run backs (external CI): the first waits, the
// second must fall through to the normal nudge.
func (c *Client) ciShutdownHeadRuns(ctx context.Context, owner, repo, sha string, cause ciHeadRerunCause) (red []*gh.WorkflowRun, inFlight int, err error) {
	if sha == "" {
		return nil, 0, nil
	}
	opts := &gh.ListWorkflowRunsOptions{HeadSHA: sha, ListOptions: gh.ListOptions{PerPage: 100}}
	latest := map[int64]*gh.WorkflowRun{}
	for page := 0; page < claimSearchMaxPages; page++ {
		list, resp, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, opts)
		if err != nil {
			return nil, 0, fmt.Errorf("listing workflow runs for %s/%s@%s: %w", owner, repo, sha, err)
		}
		if list != nil {
			for _, run := range list.WorkflowRuns {
				if run == nil || run.GetHeadSHA() != sha {
					continue
				}
				cur, ok := latest[run.GetWorkflowID()]
				if !ok || run.GetRunNumber() > cur.GetRunNumber() ||
					(run.GetRunNumber() == cur.GetRunNumber() && run.GetRunAttempt() > cur.GetRunAttempt()) {
					latest[run.GetWorkflowID()] = run
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	for _, run := range latest {
		switch run.GetStatus() {
		case "queued", "in_progress":
			inFlight++
			continue
		case "completed":
		default:
			continue
		}
		switch run.GetConclusion() {
		case "failure", "timed_out", sharedCIConclusionCancelled:
			red = append(red, run)
		case sharedCIConclusionStale:
			// Stale is red only for a cause that re-runs it (the
			// cancelled-required-check path); the runner-shutdown path
			// keeps reading a stale-only head as backed by no re-runnable
			// run, exactly as before that cause existed.
			if cause.staleRed {
				red = append(red, run)
			}
		}
	}
	sort.Slice(red, func(i, j int) bool { return red[i].GetID() < red[j].GetID() })
	return red, inFlight, nil
}
