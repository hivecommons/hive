package github

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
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
// covering-PR resolution reads, newest first. Most only mention the issue.
const blockedOwnerStepPRReads = 10

// blockedOwnerStepPushWindow is how long before its request a worker's push
// still counts as the work it reports. An older branch is someone's earlier,
// unfinished work.
const blockedOwnerStepPushWindow = 24 * time.Hour

// blockedOwnerStepRedispatchTarget is the one target of every redispatch: a
// worker that rewords its reason must not have the block lifted again.
const blockedOwnerStepRedispatchTarget = "offer"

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

// blockedStepAsk is one `<!-- hive:request step=… -->` marker, who left it and
// when.
type blockedStepAsk struct {
	step  itemblocker.HiveStep
	args  map[string]string
	login string
	at    time.Time
	// since, when set, is when the asking worker's task began: a push before
	// it is another turn's work.
	since time.Time
}

// stepAskForBlock returns the step request that belongs to the block whose
// owner-action marker is comments[owner] (oldest first), nil when there is
// none. A request stays in the thread for good, so one left for an earlier
// block must not answer this one. It belongs to this block when it is in the
// marker's own comment or a later one; or, because a worker comments first and
// its relay posts the marker when the worker's run ends, when a relay's marker
// follows it within relayRepeatWindow. A block marker or an unblocked note in
// between ends that block's requests.
func stepAskForBlock(comments []*gh.IssueComment, owner int) *blockedStepAsk {
	read := func(cm *gh.IssueComment) *blockedStepAsk {
		step, args, ok := itemblocker.ParseStepRequest(cm.GetBody())
		if !ok {
			return nil
		}
		return &blockedStepAsk{step: step, args: args, login: cm.GetUser().GetLogin(), at: cm.GetCreatedAt().Time}
	}
	for i := len(comments) - 1; i >= owner; i-- {
		if strings.Contains(comments[i].GetBody(), blockedUnblockedMarker) {
			return nil
		}
		if ask := read(comments[i]); ask != nil {
			return ask
		}
	}
	if !strings.Contains(comments[owner].GetBody(), relayMarkerFooter) {
		return nil
	}
	for i := owner - 1; i >= 0; i-- {
		body := comments[i].GetBody()
		if strings.Contains(body, blockedUnblockedMarker) || strings.Contains(body, "hive:blocked-on") ||
			comments[owner].GetCreatedAt().Sub(comments[i].GetCreatedAt().Time) > relayRepeatWindow {
			return nil
		}
		if ask := read(comments[i]); ask != nil {
			return ask
		}
	}
	return nil
}

// blockedOwnerStepFor reads the step a blocked owner-action report asks for:
// the step request that belongs to the block (stepAskForBlock) wins over the
// reason's own phrasing (blocker.HiveStepFor). ok is false when the report
// names no step of the hive's, or its reason names a person-only thing: no
// step request overrides that.
func blockedOwnerStepFor(reason string, ask *blockedStepAsk) (itemblocker.HiveStep, bool) {
	if itemblocker.NamesPersonOnly(reason) {
		return "", false
	}
	if ask != nil {
		return ask.step, true
	}
	return itemblocker.HiveStepFor(reason)
}

// takeBlockedOwnerStep is the executor the blocked sweep calls before it
// keeps an owner-action block: it asks the report for the hive's own step,
// takes it, lifts `blocked` and records what was done. It reports true when
// the step was taken and the block lifted; false keeps today's handling (the
// block stands, only `help wanted` is stripped).
func (c *Client) takeBlockedOwnerStep(ctx context.Context, t blockedIssueTarget, reason string, ask *blockedStepAsk, res *BlockedIssueResult, logger *slog.Logger) bool {
	if c == nil || c.client == nil {
		return false
	}
	if logger == nil {
		logger = slog.Default()
	}
	step, ok := blockedOwnerStepFor(reason, ask)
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
		if ask != nil {
			branch = strings.TrimPrefix(strings.TrimSpace(ask.args["branch"]), "refs/heads/")
		}
		if number, _, _, _, found := c.blockedOwnerCoveringPR(ctx, t); found {
			// An open pull request already covers the issue: the worker's
			// report is stale, and the step is done whoever took it.
			target = strconv.Itoa(number)
			if blockedOwnerStepWasTaken(t.repo, t.number, step, target) {
				return false
			}
			taken, what = true, fmt.Sprintf("#%d already covers this issue", number)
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
		if why := c.blockedOwnerBranchRefusal(ctx, t, branch, ask); why != "" {
			logger.Info("blocked sweep: owner-action PR not opened from a branch that is not the worker's own for this issue; keeping the block",
				"repo", t.repo, "issue", t.number, "branch", branch, "why", why)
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
		if out.AlreadyExisted {
			what = fmt.Sprintf("#%d already carries branch `%s`", out.Number, branch)
		}
	case itemblocker.HiveStepRedispatch:
		// The ordinary queue cannot verify that a worker's task credential
		// can close issues on this repository. Keep the existing block
		// rather than returning a close request to that same queue.
		if closeRedispatchRequested(reason, ask) {
			logger.Debug("blocked sweep: awaiting a close-capable worker",
				"repo", t.repo, "issue", t.number)
			return false
		}
		target = blockedOwnerStepRedispatchTarget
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
	// The step answers the worker's report, as a closed blocker does. Without
	// this the dashboard parks the issue for its owner on the same report
	// (hivecommons/hive#28042).
	c.noteBlockerClosedAt(t.repo, t.number, time.Now())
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

// closeRedispatchRequested accepts the explicit requirement and legacy
// verdict wording from prompt versions before the marker could name a
// permission. Match the close capability, not one sentence: relays may add
// articles or rephrase the handoff while the permission remains the blocker.
func closeRedispatchRequested(reason string, ask *blockedStepAsk) bool {
	if ask != nil && strings.EqualFold(strings.TrimSpace(ask.args["permission"]), "close-issue") {
		return true
	}
	reason = strings.ToLower(strings.Join(strings.Fields(reason), " "))
	return strings.Contains(reason, "close") &&
		strings.Contains(reason, "worker") &&
		(strings.Contains(reason, "permission") ||
			strings.Contains(reason, "can close") ||
			strings.Contains(reason, "able to close"))
}

// blockedOwnerCoveringPR resolves the issue's covering pull request: the
// newest open pull request in the same repository that says it closes the
// issue and whose author may make the hive act (stepAuthorTrusted). A
// cross-reference alone is only a mention, which any pull request can make. The block is often on the issue while the step is on its pull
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
		if !closeOnMergePRHasClosingKeyword(pr, fullRepo, fullRepo, t.number) || !c.stepAuthorTrusted(pr.GetUser(), pr.GetAuthorAssociation()) {
			continue
		}
		return pr.GetNumber(), pr.GetHead().GetSHA(), SafeGetLogin(pr.GetUser()), pr.GetHead().GetRef(), true
	}
	return 0, "", "", "", false
}

// blockedOwnerBranchRefusal says why the hive may not open a pull request from
// the branch a step request names, "" when it may. The name comes from a
// comment, so it must be the asking worker's own work for this issue: the
// branch name carries the issue's number, the branch is not protected (a
// release line), and every push GitHub recorded on it was made by the account
// that asked, none before ask.since and the newest of them recently. A read
// that fails refuses.
func (c *Client) blockedOwnerBranchRefusal(ctx context.Context, t blockedIssueTarget, branch string, ask *blockedStepAsk) string {
	if reason := invalidHeadReason(branch); reason != "" {
		return reason
	}
	if n, ok := issueFromBranchName(branch); !ok || n != t.number || DependencyBotBranch(branch, "") {
		return "the branch name does not carry the issue's number"
	}
	if ask == nil || ask.login == "" {
		return "the request has no author"
	}
	owner, name := c.splitRepo(t.repo)
	info, _, err := c.client.Repositories.GetBranch(ctx, owner, name, branch, 0)
	if err != nil {
		return "the branch could not be read: " + err.Error()
	}
	if info.GetProtected() {
		return "the branch is protected"
	}
	ref := "refs/heads/" + branch
	req, err := c.client.NewRequest(http.MethodGet, fmt.Sprintf("repos/%s/%s/activity?per_page=100&ref=%s", owner, name, url.QueryEscape(ref)), nil)
	if err != nil {
		return "the branch's pushes could not be read: " + err.Error()
	}
	var pushes []struct {
		Ref       string    `json:"ref"`
		Timestamp time.Time `json:"timestamp"`
		Actor     *gh.User  `json:"actor"`
	}
	if _, err := c.client.Do(ctx, req, &pushes); err != nil {
		return "the branch's pushes could not be read: " + err.Error()
	}
	var newest time.Time
	for _, p := range pushes {
		if p.Ref != ref {
			continue
		}
		if !strings.EqualFold(p.Actor.GetLogin(), ask.login) {
			return "another account pushed to the branch"
		}
		if !ask.since.IsZero() && !p.Timestamp.After(ask.since) {
			return "the branch was pushed to before this worker's task began"
		}
		if p.Timestamp.After(newest) {
			newest = p.Timestamp
		}
	}
	if newest.IsZero() {
		return "GitHub records no push to the branch"
	}
	if ask.at.Sub(newest) > blockedOwnerStepPushWindow {
		return "the branch was last pushed long before the request"
	}
	return ""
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
