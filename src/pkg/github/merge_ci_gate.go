package github

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"

	"github.com/hivecommons/hive/pkg/cistatus"
)

// mergeRequestCIGateReasonPrefix starts every reason the watcher's pre-merge
// CI gate (verifyMergeRequestCI) records; the exhausted-head re-evaluation
// keys off it.
const mergeRequestCIGateReasonPrefix = "ci gate: "

func ciGateReason(format string, args ...any) string {
	return mergeRequestCIGateReasonPrefix + fmt.Sprintf(format, args...)
}

// mergeCIVerdict is the merge-request watcher's pre-merge CI verdict (#6173).
//
// Before this gate existed the watcher issued MergePR unconditionally and could
// merge a PR whose checks failed, or that never produced a check at all. The
// production case that surfaced this: every workflow on the head SHA concluded
// `failure` with ZERO jobs (startup failures), so the commit had zero check
// runs, an empty status rollup, and looked clean to anything that asks "is a
// check failing?". Absent is not passing. A merge now requires POSITIVE
// confirmation: at least one status/check run exists on the head SHA, every
// gating one has concluded success (neutral/skipped acceptable), no required
// check is still unreported, and no workflow run on the SHA has failed or is
// still running without having produced a job.
type mergeCIVerdict int

const (
	// mergeCIGreen: evidence present and every gating check succeeded.
	mergeCIGreen mergeCIVerdict = iota
	// mergeCIPending: CI is still reporting. Wait (do not fail the request).
	mergeCIPending
	// mergeCIRed: a gating check or an opaque workflow run failed. Refuse.
	mergeCIRed
	// mergeCIUnverified: zero statuses, zero check runs, zero workflow runs
	// on the head SHA. GitHub has no verdict at all, so neither does the
	// hive. Refuse (unless the repo is opted in via auto_merge.no_ci_ok).
	mergeCIUnverified
	// mergeCINeverCreated: a required check has no status or check run on
	// the head, nothing else on the head is queued or in progress, and the
	// head is older than mergeCIMissingRequiredGrace. The check will never
	// appear (typically the PR was opened with a token that cannot trigger
	// workflows), so waiting or retrying cannot help, and neither can a code
	// push from the fix loop. Refuse terminally.
	mergeCINeverCreated
)

// mergeCIMissingRequiredGrace is how old a head must be before a required
// check that was never created, with nothing else in flight, is judged
// terminal rather than pending. A var so tests can shorten it.
var mergeCIMissingRequiredGrace = 30 * time.Minute

func (v mergeCIVerdict) String() string {
	switch v {
	case mergeCIGreen:
		return "green"
	case mergeCIPending:
		return "pending"
	case mergeCIRed:
		return "red"
	case mergeCIUnverified:
		return "unverified"
	case mergeCINeverCreated:
		return "never-created"
	}
	return fmt.Sprintf("mergeCIVerdict(%d)", int(v))
}

// mergeRequestMaxCIWaits bounds how many pending-CI polls a request may sit
// through in mergeCIPending before it is treated as a failed attempt. A
// pending verdict deliberately does NOT consume one of the
// mergeRequestMaxAttempts retries (CI that is merely slow is not a merge
// failure), but "required check never got created" must not park a request
// forever either. Polls back off per PR+SHA (mergeCIPendingBackoff), so
// mergeRequestMaxCIWait bounds the same wait in wall-clock time.
const mergeRequestMaxCIWaits = 360

// workflowRunsPerPage is the page size for the head-SHA workflow-run listing.
// A single PR head rarely has more than a handful of runs; one page is ample.
const workflowRunsPerPage = 100

// workflowRunFailureConclusions are the workflow-run conclusions that mean
// "CI said no" even when the run produced no job (and therefore no check
// run). startup_failure is the canonical zero-job case; action_required
// (a fork PR awaiting approval) and timed_out are equally not a pass.
var workflowRunFailureConclusions = map[string]bool{
	"failure":         true,
	"timed_out":       true,
	"startup_failure": true,
	"action_required": true,
}

// SetMergeRequestPolicy installs the per-repo merge-request policy sets
// (#6281 compatibility): allowUnprotectedBase is accepted as a deprecated no-op
// so existing configs keep loading; noCIOK repos have the "unverified" CI verdict
// — zero statuses, check runs, and workflow runs — downgraded to green. Keys are
// lowercase "owner/repo" and/or bare repo names, as produced by
// config.AutoMergeConfig.AllowUnprotectedBaseSet / NoCIOKSet. nil/empty clears a
// set. Safe to call repeatedly on config reload; the watcher goroutine reads
// through mergePolicyMu.
func (c *Client) SetMergeRequestPolicy(allowUnprotectedBase, noCIOK map[string]bool) {
	if c == nil {
		return
	}
	c.mergePolicyMu.Lock()
	defer c.mergePolicyMu.Unlock()
	c.allowUnprotectedBaseRepos = normalizeRepoSet(c.org, allowUnprotectedBase)
	c.noCIAllowedRepos = normalizeRepoSet(c.org, noCIOK)
}

func (c *Client) repoAllowsUnprotectedBase(owner, name string) bool {
	if c == nil {
		return false
	}
	c.mergePolicyMu.RLock()
	defer c.mergePolicyMu.RUnlock()
	return c.repoInMergePolicySet(owner+"/"+name, c.allowUnprotectedBaseRepos)
}

func (c *Client) repoNoCIOK(owner, name string) bool {
	if c == nil {
		return false
	}
	c.mergePolicyMu.RLock()
	defer c.mergePolicyMu.RUnlock()
	return c.repoInMergePolicySet(owner+"/"+name, c.noCIAllowedRepos)
}

// verifyMergeRequestCI computes the pre-merge CI verdict for a merge request.
// repo may be "owner/repo" or a bare name (resolved against c.org, like
// MergePR). expectSHA, when set, is the SHA whose CI is judged; when empty the
// PR's current head is used. now is the watcher's clock, used to age the head
// for the never-created required-check verdict. firstSeen is the watcher's
// clock when it first parked this head on a pending verdict (zero on the
// first poll); min_head_age falls back to it when GitHub's head time is ahead
// of the host clock (#16143). Without expectSHA that wait state is never
// persisted, so the gate keeps its own first observation of the resolved head
// instead (#16152). The returned reason is a human-readable
// explanation suitable for the result file and the log. A non-nil error means
// the verdict could not be computed (API failure) and the caller must treat
// that as a failed attempt, never as a pass.
func (c *Client) verifyMergeRequestCI(ctx context.Context, repo string, number int, expectSHA string, now, firstSeen time.Time) (mergeCIVerdict, string, error) {
	if c == nil || c.client == nil {
		return mergeCIUnverified, "no GitHub client", ErrNoGitHubClient
	}
	owner, name := splitRepo(repo)
	if owner == "" {
		owner = c.org
	}
	pr, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:merge_request_ci_gate"), owner, name, number)
	if err != nil {
		return mergeCIUnverified, ciGateReason("fetching PR"), fmt.Errorf(mergeRequestCIGateReasonPrefix+"fetching PR %s/%s#%d: %w", owner, name, number, err)
	}
	headSHA := pr.GetHead().GetSHA()
	baseBranch := pr.GetBase().GetRef()
	sha := strings.TrimSpace(expectSHA)
	if sha == "" {
		sha = headSHA
	}
	if sha == "" {
		return mergeCIUnverified, ciGateReason("PR has no head SHA"), fmt.Errorf(mergeRequestCIGateReasonPrefix+"PR %s/%s#%d has no head SHA", owner, name, number)
	}
	if headSHA != "" && !strings.EqualFold(sha, headSHA) {
		// The commit the governor judged eligible is no longer the PR head.
		// MergePR's pinned-SHA merge would 409 anyway; refusing here means the
		// CI of the WRONG commit is never what authorizes a merge.
		return mergeCIRed, ciGateReason("head moved: request pinned %s but PR head is %s", shortSHA(sha), shortSHA(headSHA)), nil
	}

	cfgSet, cfgKnown := c.configRequiredChecksForRepo(owner + "/" + name)
	required, requiredKnown, fromConfig, _, _ := RequiredStatusCheckContextsDetailedWithSource(ctx, c.client, owner, name, baseBranch, cfgSet, cfgKnown)
	actualRequired, actualKnown := required, requiredKnown && !fromConfig
	noServerBackstop := actualKnown && len(required) == 0
	if noServerBackstop {
		// GitHub reports both "branch not protected" and "protected but no
		// required checks" as a known empty set. For the merge-request watcher
		// that must not mean "ignore failing CI": absent required-check config
		// falls back to Hive's positive evidence gate so red/pending non-meta
		// checks still block on protected and unprotected branches alike.
		required, requiredKnown = nil, false
	}
	// Workflow runs are the evidence that survives a zero-job failure. A run
	// whose jobs exist is already represented by its check runs (which the
	// required-set / ignore-list logic below judges); a run with NO jobs is
	// opaque, and an opaque failure is a failure, an opaque in-flight run is
	// pending. Completed runs that are not failures (success, cancelled,
	// skipped) carry no verdict of their own here.
	opaque, err := c.opaqueWorkflowRuns(ctx, owner, name, sha)
	if err != nil {
		return mergeCIUnverified, ciGateReason("workflow-runs"), fmt.Errorf(mergeRequestCIGateReasonPrefix+"listing workflow runs for %s/%s@%s: %w", owner, name, shortSHA(sha), err)
	}
	var expected map[string]bool
	if !requiredKnown {
		if ref, _ := LatestMergedPRHead(ctx, c.client, owner, name, baseBranch); ref != "" {
			expected, _ = ExpectedCommitChecksFromRef(ctx, c.client, owner, name, ref)
			// A workflow whose pull_request_target run is blocked on THIS head
			// will never produce the checks it gave the reference commit.
			expected = dropBlockedPullRequestTargetChecks(ctx, c.client, owner, name, ref, expected, opaque.blockedTargetWorkflows)
		}
	}
	// headPushedAt feeds requiredCheckNeverCreated, whose terminal verdict
	// must never age a head early, so it stays the never-earlier-than-push
	// updated_at. updated_at also bumps on every label/comment write, so while
	// it would hold min_head_age the head commit's committer date is consulted
	// and wins when earlier (#12557); a failed lookup keeps updated_at, which
	// can only over-hold.
	var headPushedAt time.Time
	if updatedAt := pr.GetUpdatedAt(); !updatedAt.IsZero() {
		headPushedAt = updatedAt.Time
	}
	minHeadAge := c.configuredAutoMergeMinHeadAge()
	minHeadAgeFrom := headPushedAt
	if minHeadAge > 0 && !headPushedAt.IsZero() && now.Sub(headPushedAt) < minHeadAge {
		if at, err := HeadCommitPushedAt(ctx, c.client, owner, name, sha, pr); err == nil && at.Before(minHeadAgeFrom) {
			minHeadAgeFrom = at
		}
	}
	if minHeadAge > 0 && firstSeen.IsZero() && strings.TrimSpace(expectSHA) == "" {
		firstSeen = c.mergeRequestHeadFirstSeen(owner+"/"+name, number, sha, now)
	}
	st, err := EvaluateCommitCI(ctx, c.client, owner, name, sha, CommitCIOptions{
		PRNumber:                number,
		Required:                required,
		RequiredKnown:           requiredKnown,
		RequiredKnownFromConfig: fromConfig,
		FailOnAnyFailedCheck:    true,
		NoServerBackstop:        noServerBackstop,
		ExpectedChecks:          expected,
		MinHeadAge:              minHeadAge,
		HeadPushedAt:            minHeadAgeFrom,
		HeadFirstSeenAt:         firstSeen,
	})
	if err != nil {
		return mergeCIUnverified, mergeRequestCIGateReasonPrefix + st.Reason, fmt.Errorf(mergeRequestCIGateReasonPrefix+"%s for %s/%s@%s: %w", st.Reason, owner, name, shortSHA(sha), err)
	}
	if cfgKnown && actualKnown {
		c.warnRequiredChecksMismatch(owner, name, cfgSet, actualRequired, st.Observed)
	}
	if st.HeadTimeAheadBy > 0 {
		c.info("merge-request CI head time ahead of host clock; min_head_age not evaluable from it, measured from first observation", "repo", owner+"/"+name, "pr", number,
			"sha", sha, "ahead_by", st.HeadTimeAheadBy.Round(time.Second), "first_seen", firstSeen, "green", st.Green, "reason", st.Reason)
	}
	if len(st.Reporting) > 0 {
		c.info("merge-request CI reporting observation", "repo", owner+"/"+name, "pr", number,
			"head", sha, "observations", st.Reporting)
	}
	if !st.Green && (strings.HasPrefix(st.Reason, "pending: head pushed ") || (strings.HasPrefix(st.Reason, "pending: ") && strings.HasSuffix(st.Reason, " has not started"))) {
		c.info("merge-request CI gate blocked fresh or incomplete head", "repo", owner+"/"+name, "pr", number, "sha", sha, "reason", st.Reason)
	}

	if len(opaque.targetStartupFailures) > 0 {
		// A zero-job startup_failure of a pull_request_target run is what
		// GitHub's default block of that event (public repositories, from
		// 2026-12-02) leaves behind. It is neutral: never red, never a reason
		// to refuse, whether or not the base has required checks. Required
		// checks are judged only by branch protection's required contexts
		// (MissingRequired above), which report missing on their own if the
		// blocked workflow was one of them. Counting it red refused every
		// merge in unprotected repositories with any pull_request_target
		// automation (hivecommons/hive#19038 follow-up).
		c.info("merge-request CI gate ignoring zero-job startup_failure pull_request_target run(s): blocked event, neutral",
			"repo", owner+"/"+name, "pr", number, "sha", sha, "runs", opaque.targetStartupFailures)
	}

	switch {
	case len(opaque.failed) > 0:
		return mergeCIRed, ciGateReason("required status check has not succeeded: workflow run(s) %s concluded failure without producing a job (zero check runs)", strings.Join(opaque.failed, ", ")), nil
	case !st.Green && !commitCIReasonIsPending(st.Reason):
		return mergeCIRed, ciGateReason("required status check has not succeeded (%s)", st.Reason), nil
	case requiredCheckNeverCreated(st, opaque, headPushedAt, now):
		// The reason deliberately avoids GitHub's protection vocabulary so
		// isRequiredCheckMergeBlocker never routes it to the fix loop: no
		// code push can create a check whose workflow cannot be triggered.
		return mergeCINeverCreated, ciGateReason("required check %s was never created on %s and nothing on the head is queued or in progress after %s (the PR author's token likely cannot trigger workflows); a human must re-trigger CI or merge it", quotedNames(st.MissingRequired), shortSHA(sha), mergeCIMissingRequiredGrace), nil
	case !st.Green:
		return mergeCIPending, ciGateReason("CI still running (%s)", st.Reason), nil
	case len(st.MissingRequired) > 0:
		return mergeCIPending, ciGateReason("required check(s) not yet reported on %s: %s", shortSHA(sha), strings.Join(st.MissingRequired, ", ")), nil
	case len(opaque.pending) > 0:
		return mergeCIPending, ciGateReason("workflow run(s) %s still in flight without a job yet", strings.Join(opaque.pending, ", ")), nil
	case len(opaque.actionRequired) > 0:
		return mergeCIRed, forkRunApprovalReason(owner, name, opaque.actionRequired, pullRequestIsFromFork(pr)), nil
	case st.Evidence == 0:
		// Per-repo no-CI opt-in (#6281): a repo with genuinely no CI (docs-
		// only, config-only) can never produce evidence, so "unverified"
		// would refuse it forever. Only the explicit auto_merge.no_ci_ok
		// opt-in downgrades this — and ONLY this — verdict; red and pending
		// are never downgraded, and the default stays refuse.
		if c.repoNoCIOK(owner, name) {
			return mergeCIGreen, ciGateReason("no CI evidence on %s, permitted by explicit auto_merge.no_ci_ok opt-in for %s/%s", shortSHA(sha), owner, name), nil
		}
		return mergeCIUnverified, ciGateReason("no commit statuses, check runs, or workflow runs found on %s - absent CI is not passing", shortSHA(sha)), nil
	}
	green := ciGateReason("%d status/check run(s) on %s, all gating checks succeeded", st.Evidence, shortSHA(sha))
	if len(opaque.heldButVerified) > 0 {
		green += fmt.Sprintf("; held run(s) %s ignored: the same workflow(s) succeeded on this head under another event", strings.Join(opaque.heldButVerified, ", "))
	}
	return mergeCIGreen, green, nil
}

func (c *Client) warnRequiredChecksMismatch(owner, repo string, declared, actual, observed map[string]bool) {
	if c == nil {
		return
	}
	missing := requiredChecksMismatchNames(declared, actual, observed)
	if len(missing) == 0 {
		return
	}
	key := strings.ToLower(owner + "/" + repo)
	c.requiredChecksMu.Lock()
	if c.requiredChecksMismatchWarned == nil {
		c.requiredChecksMismatchWarned = make(map[string]bool)
	}
	if c.requiredChecksMismatchWarned[key] {
		c.requiredChecksMu.Unlock()
		return
	}
	c.requiredChecksMismatchWarned[key] = true
	c.requiredChecksMu.Unlock()
	c.warn("automerge required_checks override does not match repo protection", "repo", owner+"/"+repo, "declared", requiredChecksSortedKeys(declared), "actual", requiredChecksSortedKeys(actual), "using", "actual", "mismatch", missing)
}

func requiredChecksMismatchNames(declared, actual, observed map[string]bool) []string {
	out := make([]string, 0)
	for name := range declared {
		if !actual[name] && !observed[name] {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

func requiredChecksSortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

type opaqueWorkflowRunResult struct {
	failed []string
	// targetStartupFailures lists zero-job `startup_failure` runs of event
	// `pull_request_target`: the shape GitHub's default block of that event
	// leaves behind (hivecommons/hive#19038). Neutral: the caller logs them
	// and never counts them as failed.
	targetStartupFailures []string
	// blockedTargetWorkflows are the workflow IDs of targetStartupFailures.
	blockedTargetWorkflows map[int64]bool
	actionRequired         []string
	// heldButVerified lists action_required runs whose workflow already
	// succeeded on the same head under another event; reported, not gating.
	heldButVerified []string
	pending         []string
	// inFlight counts every latest workflow run on the SHA whose status is
	// not completed, with or without jobs.
	inFlight int
	// earliest is the earliest run_started_at/created_at among the listed
	// runs (zero when none).
	earliest time.Time
}

// requiredCheckNeverCreated reports whether a missing required check can be
// judged terminal: nothing on the head (status, check run of any kind, or
// workflow run) is still running, and the head has existed for longer than
// mergeCIMissingRequiredGrace. The head's age is measured from the earliest
// evidence that postdates the push (CI activity or the PR's updated_at), so
// it can only be underestimated; with no timestamp at all it is not judged.
func requiredCheckNeverCreated(st CommitCIState, opaque opaqueWorkflowRunResult, headPushedAt, now time.Time) bool {
	if len(st.MissingRequired) == 0 || st.InFlight > 0 || opaque.inFlight > 0 || len(opaque.pending) > 0 {
		return false
	}
	var oldest time.Time
	for _, at := range []time.Time{st.EarliestActivity, opaque.earliest, headPushedAt} {
		if !at.IsZero() && (oldest.IsZero() || at.Before(oldest)) {
			oldest = at
		}
	}
	if oldest.IsZero() || now.IsZero() {
		return false
	}
	return now.Sub(oldest) >= mergeCIMissingRequiredGrace
}

func quotedNames(names []string) string {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		quoted = append(quoted, strconv.Quote(name))
	}
	return strings.Join(quoted, ", ")
}

// opaqueWorkflowRuns lists the workflow runs for sha and returns those that
// failed, await fork-PR approval, or remain in flight without a job. Runs that
// produced jobs speak through their check runs and are not listed.
func (c *Client) opaqueWorkflowRuns(ctx context.Context, owner, repo, sha string) (opaqueWorkflowRunResult, error) {
	runs, _, err := c.client.Actions.ListRepositoryWorkflowRuns(ctx, owner, repo, &gh.ListWorkflowRunsOptions{
		HeadSHA:     sha,
		ListOptions: gh.ListOptions{PerPage: workflowRunsPerPage},
	})
	if err != nil {
		return opaqueWorkflowRunResult{}, err
	}
	if runs == nil {
		return opaqueWorkflowRunResult{}, nil
	}
	var out opaqueWorkflowRunResult
	latest := latestWorkflowRunsByWorkflowAndEvent(runs.WorkflowRuns)
	succeeded := workflowsWithSuccessfulRun(latest)
	for _, run := range latest {
		if run == nil {
			continue
		}
		status, conclusion := run.GetStatus(), run.GetConclusion()
		if status == "completed" && conclusion == "action_required" && succeeded[run.GetWorkflowID()] {
			// The held run has a twin on the same head that already ran to
			// success under another event (a GITHUB_TOKEN-opened PR whose
			// pull_request runs GitHub holds for approval while the opener
			// dispatches the same workflows by workflow_dispatch, #13818).
			// The workflow's verdict is on the head through that twin's
			// check runs; the held copy adds no evidence and must not block.
			out.heldButVerified = append(out.heldButVerified, fmt.Sprintf("%q(%d)", run.GetName(), run.GetID()))
			continue
		}
		started := run.GetRunStartedAt().Time
		if started.IsZero() {
			started = run.GetCreatedAt().Time
		}
		if !started.IsZero() && (out.earliest.IsZero() || started.Before(out.earliest)) {
			out.earliest = started
		}
		if status != "completed" {
			out.inFlight++
		}
		isActionRequired := status == "completed" && conclusion == "action_required"
		isFailure := status == "completed" && workflowRunFailureConclusions[conclusion] && !isActionRequired
		isTargetStartup := isFailure && cistatus.BlockedPullRequestTargetRun(run.GetEvent(), conclusion)
		isPending := status != "completed"
		if !isFailure && !isActionRequired && !isPending {
			continue
		}
		jobs, _, jerr := c.client.Actions.ListWorkflowJobs(ctx, owner, repo, run.GetID(), &gh.ListWorkflowJobsOptions{
			ListOptions: gh.ListOptions{PerPage: 1},
		})
		if jerr != nil {
			return opaqueWorkflowRunResult{}, jerr
		}
		if jobs != nil && jobs.GetTotalCount() > 0 {
			continue // visible through its check runs
		}
		label := fmt.Sprintf("%q(%d)", run.GetName(), run.GetID())
		switch {
		case isActionRequired:
			out.actionRequired = append(out.actionRequired, label)
		case isTargetStartup:
			out.targetStartupFailures = append(out.targetStartupFailures, label)
			if out.blockedTargetWorkflows == nil {
				out.blockedTargetWorkflows = make(map[int64]bool)
			}
			out.blockedTargetWorkflows[run.GetWorkflowID()] = true
		case isFailure:
			out.failed = append(out.failed, label)
		default:
			out.pending = append(out.pending, label)
		}
	}
	return out, nil
}

type workflowRunIdentity struct {
	workflowID int64
	event      string
}

func latestWorkflowRunsByWorkflowAndEvent(runs []*gh.WorkflowRun) []*gh.WorkflowRun {
	if len(runs) == 0 {
		return nil
	}
	latest := make(map[workflowRunIdentity]*gh.WorkflowRun, len(runs))
	for _, run := range runs {
		if run == nil {
			continue
		}
		key := workflowRunIdentity{workflowID: run.GetWorkflowID(), event: run.GetEvent()}
		if prev := latest[key]; prev == nil || workflowRunIsNewer(run, prev) {
			latest[key] = run
		}
	}
	out := make([]*gh.WorkflowRun, 0, len(latest))
	for _, run := range latest {
		out = append(out, run)
	}
	return out
}

func workflowRunIsNewer(candidate, current *gh.WorkflowRun) bool {
	candidateStarted := candidate.GetRunStartedAt().Time
	currentStarted := current.GetRunStartedAt().Time
	if candidateStarted.IsZero() {
		candidateStarted = candidate.GetCreatedAt().Time
	}
	if currentStarted.IsZero() {
		currentStarted = current.GetCreatedAt().Time
	}
	switch {
	case candidateStarted.After(currentStarted):
		return true
	case currentStarted.After(candidateStarted):
		return false
	default:
		return candidate.GetID() > current.GetID()
	}
}

// workflowsWithSuccessfulRun returns the workflow IDs that have a completed,
// successful run among runs (any event).
func workflowsWithSuccessfulRun(runs []*gh.WorkflowRun) map[int64]bool {
	out := make(map[int64]bool)
	for _, run := range runs {
		if run != nil && run.GetStatus() == "completed" && run.GetConclusion() == "success" {
			out[run.GetWorkflowID()] = true
		}
	}
	return out
}

// pullRequestIsFromFork reports whether the PR head lives in a different
// repository than its base. GitHub holds workflow runs for approval on fork
// PRs AND on same-repo PRs opened by a bot the approval policy treats as a
// new contributor (github-actions[bot] via GITHUB_TOKEN), and the operator
// message must name which it is (#13818).
func pullRequestIsFromFork(pr *gh.PullRequest) bool {
	head, base := pr.GetHead().GetRepo().GetFullName(), pr.GetBase().GetRepo().GetFullName()
	return head != "" && base != "" && !strings.EqualFold(head, base)
}

func forkRunApprovalReason(owner, repo string, labels []string, fromFork bool) string {
	if fromFork {
		return ciGateReason("fork PR workflow runs are awaiting maintainer approval (action_required): %s. Approve the runs or relax the repo setting at https://github.com/%s/%s/settings/actions (Approval for running fork pull request workflows)", strings.Join(labels, ", "), owner, repo)
	}
	return ciGateReason("same-repo PR workflow runs are awaiting maintainer approval (action_required): %s. The PR is not from a fork; GitHub holds runs for PRs opened by a bot token (GITHUB_TOKEN) under the fork-PR approval policy. Approve the runs, have the opener dispatch the required workflows on the branch, or relax the repo setting at https://github.com/%s/%s/settings/actions (Approval for running fork pull request workflows)", strings.Join(labels, ", "), owner, repo)
}

// logCIVerdict records the gate's decision for the operator with the same
// fields the rest of the watcher uses.
func (c *Client) logCIVerdict(req MergeRequest, verdict mergeCIVerdict, reason string) {
	attrs := []any{
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("agent", req.Agent), slog.String("verdict", verdict.String()),
		slog.String("reason", reason),
	}
	switch verdict {
	case mergeCIGreen:
		c.logger.Info("merge-request watcher: CI positively confirmed, proceeding to merge", attrs...)
	case mergeCIPending:
		c.logger.Info("merge-request watcher: CI not yet confirmed, waiting", attrs...)
	default:
		c.logger.Warn("merge-request watcher: REFUSED to merge, CI not confirmed", attrs...)
	}
}

// shortSHAPrefixLen is the abbreviated commit length used in gate messages.
const shortSHAPrefixLen = 12

func shortSHA(sha string) string {
	if len(sha) <= shortSHAPrefixLen {
		return sha
	}
	return sha[:shortSHAPrefixLen]
}
