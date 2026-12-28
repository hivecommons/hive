package github

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"

	itemblocker "github.com/hivecommons/hive/pkg/blocker"
)

// A block the hive lifts by taking the step itself
// (hivecommons/hive#27719).
//
// A contributor's session could not re-run a failed workflow run — its
// tooling refuses the write — so it printed `HIVE_VERDICT: blocked — a
// maintainer must rerun ci on GitHub`, the relay recorded the owner-action
// marker, and the pull request sat for over an hour behind a block nothing
// was ever going to lift: the hive has the permission the session lacks.
// The rule: a block or worker report whose content is "X needs to be done
// and I am not allowed to do it", where X is one of the hive's own automatic
// steps (re-run a failed, cancelled or timed-out job; rebase or update from
// base; open a pull request from a pushed branch; re-dispatch to a worker
// that has the permission), is not a block and not an owner action. The
// blocked sweep asks blocker.HiveStepFor, takes the step — on the issue's
// covering pull request when it names one, the block often being on the
// issue while the step is on its pull request — lifts `blocked` and records
// what it did. An owner-action block stays legitimate only for what a person
// must physically do (a secret, a certificate, a real call, a submission to
// an outside service): HiveStepFor refuses those.
//
// The steps are bounded by the paths that take them. A re-run is bounded by
// GitHub's own run_attempt (RerunNoChangeHead, the write the gate already
// allows a worker to ask for, writeback.ReasonWorkerRequestedRerun); a
// re-run of a run that waits for a maintainer's approval is never listed and
// never approved here, so an untrusted author's held first run stays the
// early outside-contributor ask. An update from base is GitHub's own
// update-branch, which answers an up-to-date branch with a refusal rather
// than a second merge commit. A pull request is opened through CreatePR,
// whose own dedupe refuses a second PR for the same head.

// blockedOwnerStepRerunMaxPerHead bounds the re-runs this path asks for per
// workflow run, counted by GitHub's own run_attempt (ci_head_rerun.go): one
// re-run tells a flake from a failure, a second confirms it. It matches
// writeback's DefaultCIRerunMaxPerHead rationale.
const blockedOwnerStepRerunMaxPerHead = 2

// blockedOwnerStepPRReads bounds how many cross-referenced pull requests one
// covering-PR resolution reads, newest first.
const blockedOwnerStepPRReads = 3

// blockedOwnerStepsTaken bounds the loop: the steps the sweep has taken for
// one issue on one target (a head, a branch, a reason), so a worker
// re-blocking with the same report does not take the same step on the same
// target twice in this process. A new head, branch or reason re-arms it. A
// step whose label removal failed is not remembered: the next pass repeats
// it, bounded by the step's own path, and lifts the block. Package-level like
// the sweep's other memories: the hive rebuilds its client on App credential
// changes.
var blockedOwnerStepsTaken sync.Map // "repo#issue|step|target" -> time.Time

func blockedOwnerStepKey(repo string, number int, step itemblocker.HiveStep, target string) string {
	return strings.ToLower(strings.TrimSpace(repo)) + "#" + strconv.Itoa(number) + "|" + string(step) + "|" + strings.ToLower(strings.TrimSpace(target))
}

// rememberBlockedOwnerStep records a taken step for the bound above.
func rememberBlockedOwnerStep(repo string, number int, step itemblocker.HiveStep, target string) {
	blockedOwnerStepsTaken.Store(blockedOwnerStepKey(repo, number, step, target), time.Now())
}

// blockedOwnerStepWasTaken reports the bound's answer for this target.
func blockedOwnerStepWasTaken(repo string, number int, step itemblocker.HiveStep, target string) bool {
	_, seen := blockedOwnerStepsTaken.Load(blockedOwnerStepKey(repo, number, step, target))
	return seen
}

// resetBlockedOwnerStepsForTest forgets every remembered step.
func resetBlockedOwnerStepsForTest() {
	blockedOwnerStepsTaken.Range(func(k, _ any) bool {
		blockedOwnerStepsTaken.Delete(k)
		return true
	})
}

// blockedOwnerStepFor reads the step a blocked owner-action report asks for:
// the newest `<!-- hive:request step=… -->` marker a worker left in the
// issue's comments wins (the structured ask); without one, the reason's own
// phrasing is read (blocker.HiveStepFor). ok is false when the report names
// no step of the hive's, or names a person-only thing.
func blockedOwnerStepFor(reason string, bodies []string) (step itemblocker.HiveStep, args map[string]string, ok bool) {
	for i := len(bodies) - 1; i >= 0; i-- {
		if s, a, found := itemblocker.ParseStepRequest(bodies[i]); found {
			return s, a, true
		}
	}
	s, found := itemblocker.HiveStepFor(reason)
	return s, nil, found
}

// takeBlockedOwnerStep is the executor the blocked sweep calls before it
// keeps an owner-action block: it asks the report for the hive's own step,
// takes it, lifts `blocked` and records what was done. It reports true when
// the step was taken and the block lifted; false keeps today's handling (the
// block stands, only `help wanted` is stripped).
func (c *Client) takeBlockedOwnerStep(ctx context.Context, t blockedIssueTarget, reason string, bodies []string, res *BlockedIssueResult, logger *slog.Logger) bool {
	if c == nil || c.client == nil {
		return false
	}
	if logger == nil {
		logger = slog.Default()
	}
	step, args, ok := blockedOwnerStepFor(reason, bodies)
	if !ok {
		return false
	}
	target := ""
	taken := false
	what := ""
	switch step {
	case itemblocker.HiveStepRerunCI, itemblocker.HiveStepRebase:
		// The step is on the issue's covering pull request: resolve that
		// first. Without one there is nothing to re-run or update, so the
		// block keeps today's handling.
		number, headSHA, author, headRef, found := c.blockedOwnerCoveringPR(ctx, t)
		if !found {
			logger.Info("blocked sweep: an owner-action step named no pull request to take it on; keeping the block",
				"repo", t.repo, "issue", t.number, "step", string(step), "reason", reason)
			return false
		}
		target = headSHA
		if blockedOwnerStepWasTaken(t.repo, t.number, step, target) {
			return false
		}
		if step == itemblocker.HiveStepRerunCI {
			out, err := c.RerunNoChangeHead(ctx, t.repo, number, headSHA, author, blockedOwnerStepRerunMaxPerHead)
			if err != nil {
				logger.Warn("blocked sweep: owner-action re-run failed; keeping the block",
					"repo", t.repo, "issue", t.number, "pr", number, "error", err)
				return false
			}
			// Rerun: the jobs were re-run. Waiting: a re-run this path
			// started is still in flight (a pass after a failed label
			// removal reads this). Anything else — the budget spent, the
			// gate's refusal, no failed runs — leaves the block a person's.
			if !out.Rerun && !out.Waiting {
				logger.Info("blocked sweep: owner-action re-run not taken; keeping the block",
					"repo", t.repo, "issue", t.number, "pr", number, "skipped", out.Skipped)
				return false
			}
			taken, what = true, fmt.Sprintf("the failed jobs on #%d were re-run by the hive itself", number)
		} else {
			if DependencyBotBranch(headRef, author) {
				// A dependency bot rebases its own branch; a merge commit of
				// the hive's would stop it doing so.
				logger.Info("blocked sweep: owner-action rebase refused; the branch belongs to a dependency bot",
					"repo", t.repo, "issue", t.number, "pr", number, "head_ref", headRef)
				return false
			}
			err := c.UpdateBranch(ctx, t.repo, number)
			if err != nil {
				if IsBaseRefreshAwaitingAdmission(err) {
					// A deferral, not a refusal: a later pass takes it.
					return false
				}
				if ClassifyBranchUpdateError(err, false) == BranchUpdateUpToDate {
					// The report is stale: the branch already carries its
					// base, so the step is done.
					taken, what = true, fmt.Sprintf("#%d already carries its base branch", number)
					break
				}
				logger.Warn("blocked sweep: owner-action update-branch failed; keeping the block",
					"repo", t.repo, "issue", t.number, "pr", number, "error", err)
				return false
			}
			taken, what = true, fmt.Sprintf("#%d was updated from its base branch by the hive itself", number)
		}
	case itemblocker.HiveStepOpenPRFromBranch:
		branch := ""
		if args != nil {
			branch = strings.TrimSpace(args["branch"])
		}
		if number, _, _, _, found := c.blockedOwnerCoveringPR(ctx, t); found {
			// An open pull request already covers the issue: the worker's
			// report is stale, and the step is done whoever took it.
			target, taken, what = strconv.Itoa(number), true, fmt.Sprintf("#%d already covers this issue", number)
			break
		}
		if branch == "" {
			logger.Info("blocked sweep: an owner-action open-PR step named no branch; keeping the block",
				"repo", t.repo, "issue", t.number, "reason", reason)
			return false
		}
		if blockedOwnerStepWasTaken(t.repo, t.number, step, branch) {
			return false
		}
		title, body := c.blockedOwnerPRWords(ctx, t, branch)
		out, err := c.CreatePR(ctx, t.repo, branch, "", title, body)
		if err != nil {
			logger.Warn("blocked sweep: owner-action PR not opened; keeping the block",
				"repo", t.repo, "issue", t.number, "branch", branch, "error", err)
			return false
		}
		target = branch
		taken = true
		what = fmt.Sprintf("the hive opened #%d from branch `%s` itself", out.Number, branch)
	case itemblocker.HiveStepRedispatch:
		// The step is the re-offer itself: lifting `blocked` returns the
		// issue to the queue, where the claim machinery offers it to a
		// worker — the next one may have the permission this one lacked.
		target = itemblocker.NormalizeReason(reason)
		if blockedOwnerStepWasTaken(t.repo, t.number, step, target) {
			return false
		}
		taken, what = true, "the issue was put back on offer to workers by the hive itself"
	default:
		return false
	}
	if !taken {
		return false
	}
	if err := c.unblockIssue(ctx, t.repo, t.number); err != nil {
		res.Errors++
		logger.Warn("blocked sweep: unblock after an owner-action step failed",
			"repo", t.repo, "issue", t.number, "step", string(step), "error", err)
		return false
	}
	// Remembered only once the block is off: a pass after a failed label
	// removal must still be able to lift it.
	rememberBlockedOwnerStep(t.repo, t.number, step, target)
	c.forgetBlockedOwner(t.repo, t.number)
	note := blockedUnblockedMarker + "\nUnblocked: " + what +
		". A worker reported this as needing a person (\"" + cleanBlockedOwnerReason(reason) +
		"\"); that is a step the hive takes itself, not an owner action."
	if admission := c.unblockAdmission(t.labels); admission != "" {
		note += " " + admission
	}
	c.postUnblockedNote(ctx, t.repo, t.number, note, logger)
	res.OwnerSteps++
	logger.Info("blocked sweep: took an owner-action step itself and lifted the block",
		"repo", t.repo, "issue", t.number, "step", string(step), "reason", reason)
	return true
}

// blockedOwnerCoveringPR resolves the issue's covering pull request: the
// newest open pull request in the same repository that cross-references the
// issue. The block is often on the issue while the step is on its pull
// request, so the step is taken there. At most blockedOwnerStepPRReads pull
// requests are read, newest first; a read that fails or finds a closed pull
// request moves to the next.
func (c *Client) blockedOwnerCoveringPR(ctx context.Context, t blockedIssueTarget) (number int, headSHA, author, headRef string, ok bool) {
	owner, name := c.splitRepo(t.repo)
	fullRepo := owner + "/" + name
	events, _, err := c.client.Issues.ListIssueTimeline(ctx, owner, name, t.number, &gh.ListOptions{PerPage: filedForHelpTakenPerPage})
	if err != nil {
		return 0, "", "", "", false
	}
	var candidates []int
	for _, event := range events {
		if event == nil || !strings.EqualFold(event.GetEvent(), "cross-referenced") {
			continue
		}
		src := event.GetSource()
		if src == nil || src.Issue == nil || !src.Issue.IsPullRequest() || !timelineSourceInRepo(src.Issue, fullRepo) {
			continue
		}
		if n := src.Issue.GetNumber(); n > 0 {
			candidates = append(candidates, n)
		}
	}
	reads := 0
	for i := len(candidates) - 1; i >= 0; i-- {
		if reads >= blockedOwnerStepPRReads {
			break
		}
		reads++
		pr, _, err := c.client.PullRequests.Get(ctx, owner, name, candidates[i])
		if err != nil || pr == nil || !strings.EqualFold(pr.GetState(), "open") || pr.GetMerged() {
			continue
		}
		return pr.GetNumber(), pr.GetHead().GetSHA(), SafeGetLogin(pr.GetUser()), pr.GetHead().GetRef(), true
	}
	return 0, "", "", "", false
}

// blockedOwnerPRWords is the title and body of the pull request the hive
// opens from a worker's pushed branch: the issue's own title when it can be
// read, and a body that closes the issue and says why the hive opened it.
func (c *Client) blockedOwnerPRWords(ctx context.Context, t blockedIssueTarget, branch string) (string, string) {
	owner, name := c.splitRepo(t.repo)
	title := ""
	if issue, _, err := c.client.Issues.Get(ctx, owner, name, t.number); err == nil && issue != nil {
		title = strings.TrimSpace(issue.GetTitle())
	}
	if title == "" {
		title = "Work from branch " + branch + " for #" + strconv.Itoa(t.number)
	}
	body := "Closes #" + strconv.Itoa(t.number) + "\n\n" +
		"Opened by the hive from branch `" + branch + "`: a worker pushed this branch and reported it could not open the pull request itself (hivecommons/hive#27719)."
	return title, body
}
