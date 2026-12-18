package github

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// Push coalescing (hivecommons/hive#22652, part of #22640). A push to a PR
// whose required workflow run is still queued or running cancels that run
// (concurrency groups) or stacks another one behind it, and on a saturated
// runner pool the PR then waits again from the back of the queue. So the push
// relay PARKS such a push instead of performing it: the request file stays in
// the queue, its result says why, and the watcher re-checks it on a slower
// cadence and pushes once the run completes. Two pushes are never parked:
//
//   - one that answers a failure on that run: a required check on the PR head
//     has already failed, so the run's verdict is known and waiting buys
//     nothing;
//   - one that answers a review ask: the request declares answers=review.
//
// Coalescing is a pacing rule, not a write gate: a lookup that fails lets the
// push through (logged), and a park never outlives pushBranchParkMax.

// PushBranchAnswersReview is the PushBranchRequest.Answers value a push that
// answers a review ask declares; it is never parked behind an in-flight run.
const PushBranchAnswersReview = "review"

// pushBranchParkRecheck is how long a parked request waits before the
// watcher looks at its PR's runs again, so a parked push costs two list
// calls a minute rather than two per watcher tick.
var pushBranchParkRecheck = time.Minute

// pushBranchParkMax bounds how long one request stays parked. A run stuck in
// the queue for longer must not hold an agent's work forever; the push is
// then released whatever the run's state.
var pushBranchParkMax = 6 * time.Hour

// pushBranchMinIntervalEnv overrides pushBranchMinInterval with a Go duration
// ("10m"); "0" turns the per-PR pacing off.
const pushBranchMinIntervalEnv = "HIVE_PUSH_BRANCH_MIN_INTERVAL"

// defaultPushBranchMinInterval is the least time between two relay pushes to
// the same open PR branch. Every push is a new head and a full CI run, so a
// second push inside the window is parked and goes out with whatever commits
// the agent has added to the local branch by then (one head, not several).
const defaultPushBranchMinInterval = 10 * time.Minute

// pushBranchMinInterval is the effective pacing window.
func pushBranchMinInterval() time.Duration {
	v := strings.TrimSpace(os.Getenv(pushBranchMinIntervalEnv))
	if v == "" {
		return defaultPushBranchMinInterval
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return defaultPushBranchMinInterval
	}
	return d
}

// pushBranchLastPush records when the relay last pushed each repo@branch.
// In memory: a hive restart forgets it, which only lets one push through early.
var pushBranchLastPush sync.Map

func pushBranchPaceKey(repo, branch string) string { return strings.ToLower(repo) + "@" + branch }

func recordPushBranchPushed(repo, branch string, at time.Time) {
	pushBranchLastPush.Store(pushBranchPaceKey(repo, branch), at)
}

// pushBranchPaceWait returns how much of the pacing window is left for the
// branch, or 0 when it may be pushed now.
func pushBranchPaceWait(repo, branch string, now time.Time) time.Duration {
	window := pushBranchMinInterval()
	if window <= 0 {
		return 0
	}
	v, ok := pushBranchLastPush.Load(pushBranchPaceKey(repo, branch))
	if !ok {
		return 0
	}
	at, _ := v.(time.Time)
	if left := window - now.Sub(at); left > 0 {
		return left
	}
	return 0
}

// pushBranchRunState is what the park gate learns about the PR a branch heads.
type pushBranchRunState struct {
	// PR is the open PR whose head is the branch; 0 when there is none.
	PR int
	// HeadSHA is that PR's current head commit.
	HeadSHA string
	// InFlight names the required checks on HeadSHA that are queued or running.
	InFlight []string
	// Failed names the required checks on HeadSHA that already failed.
	Failed []string
}

// pushBranchRunCheck is the lookup behind the park gate. A variable so this
// package's older push-relay tests, whose fakes serve neither the PR listing
// nor check runs, run without it; the gate's own tests restore or replace it.
var pushBranchRunCheck = (*Client).pushBranchRunLookup

// pushBranchRunLookup reads the open PR headed by branch in owner/repo and
// the state of its required checks on the PR's head commit. The required set
// is the base branch's (branch protection, then rulesets, then config); when
// none is known, or it is empty, nothing is parked: the relay cannot tell the
// required run from advisory jobs, so the gate fails open as on a lookup
// error rather than holding a push behind a slow advisory check.
func (c *Client) pushBranchRunLookup(ctx context.Context, owner, repo, branch string) (pushBranchRunState, error) {
	var st pushBranchRunState
	if c == nil || c.client == nil {
		return st, ErrNoGitHubClient
	}
	ctx = WithRESTCaller(ctx, "hive:push_ci_park")
	prs, _, err := c.client.PullRequests.List(ctx, owner, repo, &gh.PullRequestListOptions{
		State:       "open",
		Head:        owner + ":" + branch,
		ListOptions: gh.ListOptions{PerPage: 5},
	})
	if err != nil {
		return st, fmt.Errorf("listing open PRs for %s/%s:%s: %w", owner, repo, branch, err)
	}
	var pr *gh.PullRequest
	for _, p := range prs {
		if p != nil && p.GetHead().GetRef() == branch {
			pr = p
			break
		}
	}
	if pr == nil {
		return st, nil
	}
	st.PR = pr.GetNumber()
	st.HeadSHA = pr.GetHead().GetSHA()
	if st.HeadSHA == "" {
		return st, nil
	}
	configSet, configKnown := c.configRequiredChecksForRepo(owner + "/" + repo)
	required, known := RequiredStatusCheckContexts(ctx, c.client, owner, repo, pr.GetBase().GetRef(), configSet, configKnown)
	if !known || len(required) == 0 {
		return st, nil
	}
	runs, err := c.listAllCheckRunsForRef(ctx, owner, repo, st.HeadSHA)
	if err != nil {
		return st, fmt.Errorf("listing check runs on %s/%s@%s: %w", owner, repo, st.HeadSHA, err)
	}
	st.InFlight, st.Failed = classifyPushBranchRuns(runs, required)
	return st, nil
}

// classifyPushBranchRuns splits the required check runs into in-flight
// (queued, waiting, pending or in progress) and failed names. Runs outside
// the required set are ignored.
func classifyPushBranchRuns(runs []*gh.CheckRun, required map[string]bool) (inFlight, failed []string) {
	seenIn, seenFail := map[string]bool{}, map[string]bool{}
	for _, cr := range runs {
		if cr == nil {
			continue
		}
		name := cr.GetName()
		if !required[name] {
			continue
		}
		switch ClassifyRequiredCheck(cr.GetStatus(), cr.GetConclusion()) {
		case CheckFailed:
			if !seenFail[name] {
				seenFail[name] = true
				failed = append(failed, name)
			}
		case CheckWait:
			if cr.GetStatus() != "completed" && !seenIn[name] {
				seenIn[name] = true
				inFlight = append(inFlight, name)
			}
		}
	}
	sort.Strings(inFlight)
	sort.Strings(failed)
	return inFlight, failed
}

// priorPushBranchResult reads the result previously written for a request.
func priorPushBranchResult(reqPath string) (PushBranchResponse, bool) {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	b, _, err := readUntrustedFile(out, requestMaxBytes)
	if err != nil {
		return PushBranchResponse{}, false
	}
	var prev PushBranchResponse
	if json.Unmarshal(b, &prev) != nil {
		return PushBranchResponse{}, false
	}
	return prev, true
}

// pushBranchParkedRecently reports that the request was parked less than
// pushBranchParkRecheck ago, so this tick skips it without any API call.
func pushBranchParkedRecently(reqPath string, now time.Time) bool {
	prev, ok := priorPushBranchResult(reqPath)
	if !ok || !prev.Parked {
		return false
	}
	at, err := time.Parse(time.RFC3339, prev.At)
	if err != nil {
		return false
	}
	return now.Sub(at) < pushBranchParkRecheck
}

// parkPushBranchIfRunInFlight applies push coalescing to one request. It
// returns true when the request was parked (the caller stops; the request
// file stays queued) and false when the push may go ahead.
func (c *Client) parkPushBranchIfRunInFlight(ctx context.Context, path string, req PushBranchRequest, owner, repoName, branch string, attempts int, nowFn func() time.Time) bool {
	if strings.EqualFold(strings.TrimSpace(req.Answers), PushBranchAnswersReview) {
		// Self-declared, so log it: overuse of the exemption shows on the
		// audit trail.
		c.logger.Info("push-branch-request watcher: push declares answers=review, not parking",
			slog.String("repo", req.Repo), slog.String("branch", branch), slog.String("agent", req.Agent))
		return false
	}
	now := nowFn()
	prev, _ := priorPushBranchResult(path)
	since := now
	if prev.Parked {
		if t, err := time.Parse(time.RFC3339, prev.ParkedSince); err == nil {
			since = t
		}
	}
	if prev.Parked && now.Sub(since) >= pushBranchParkMax {
		c.logger.Warn("push-branch-request watcher: park expired, releasing push",
			slog.String("repo", req.Repo), slog.String("branch", branch),
			slog.String("parked_since", prev.ParkedSince), slog.String("agent", req.Agent))
		return false
	}
	st, err := pushBranchRunCheck(c, ctx, owner, repoName, branch)
	if err != nil {
		c.logger.Warn("push-branch-request watcher: CI run lookup failed, not parking",
			slog.String("repo", req.Repo), slog.String("branch", branch), slog.String("error", err.Error()))
		return false
	}
	if st.PR != 0 && len(st.InFlight) == 0 && len(st.Failed) == 0 {
		// Pacing: a recent push to this PR already started a run; batch this
		// one with the next commits instead of adding another head.
		if left := pushBranchPaceWait(req.Repo, branch, now); left > 0 {
			c.writePushBranchResult(path, PushBranchResponse{
				OK: false, Parked: true, ParkedSince: since.UTC().Format(time.RFC3339),
				Branch: branch, Attempts: attempts - 1, At: now.UTC().Format(time.RFC3339),
				Error: fmt.Sprintf("parked: this branch was pushed less than %s ago; the hive pushes it in %s with any commits added since (one head per PR per window, %s). "+
					"A push answering a failed required check or a review ask is not paced.",
					pushBranchMinInterval().Round(time.Second), left.Round(time.Second), pushBranchMinIntervalEnv),
			})
			return true
		}
	}
	if st.PR == 0 || len(st.InFlight) == 0 {
		if prev.Parked {
			c.logger.Info("push-branch-request watcher: required run completed, releasing parked push",
				slog.String("repo", req.Repo), slog.String("branch", branch), slog.Int("pr", st.PR))
		}
		return false
	}
	if len(st.Failed) > 0 {
		c.logger.Info("push-branch-request watcher: push answers a failed required check, not parking",
			slog.String("repo", req.Repo), slog.String("branch", branch), slog.Int("pr", st.PR),
			slog.String("failed", strings.Join(st.Failed, ",")))
		return false
	}
	msg := fmt.Sprintf("parked: required check(s) %s on PR #%d head %s are queued or running; "+
		"the hive pushes this branch once the run completes (push coalescing, #22652). "+
		"A push answering a review ask may declare answers=review to skip the wait.",
		strings.Join(st.InFlight, ", "), st.PR, shortSHA(st.HeadSHA))
	c.writePushBranchResult(path, PushBranchResponse{
		OK: false, Parked: true, ParkedSince: since.UTC().Format(time.RFC3339),
		Branch: branch, Attempts: attempts - 1, Error: msg, At: now.UTC().Format(time.RFC3339),
	})
	if !prev.Parked {
		c.logger.Info("push-branch-request watcher: push parked behind in-flight required run",
			slog.String("repo", req.Repo), slog.String("branch", branch), slog.Int("pr", st.PR),
			slog.String("head", st.HeadSHA), slog.String("checks", strings.Join(st.InFlight, ",")),
			slog.String("agent", req.Agent))
	}
	return true
}
