package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
)

// MergeRequestDir is where agents drop merge requests. An agent that wants a PR
// merged writes a request file here INSTEAD of calling the GitHub MCP
// merge_pull_request tool (which issues a GraphQL mergePullRequest mutation that
// GitHub rejects for App installation tokens with "Resource not accessible by
// integration"). The hive's watcher merges the PR over REST with the App token,
// so the merge is authored by the App bot and uses the code path that actually
// works. This mirrors the hive-open-pr authorship relay.
const MergeRequestDir = "/var/run/hive-metrics/merge-requests"

// mergeRequestDirForTest lets tests point the watcher at a temp dir. Empty means
// use MergeRequestDir. Not for production use.
var mergeRequestDirForTest string

func mergeRequestDir() string {
	if mergeRequestDirForTest != "" {
		return mergeRequestDirForTest
	}
	return MergeRequestDir
}

// mergeRequestPollInterval is how often the watcher scans MergeRequestDir.
// Merges are more latency-sensitive than opens (an eligible PR should land
// quickly), but a tight loop risks GitHub secondary-rate-limits when a batch is
// pending, so keep it modest.
var mergeRequestPollInterval = 10 * time.Second

// mergeRequestMaxAttempts bounds retries on a transient merge failure before the
// request is quarantined. A PR that is genuinely un-mergeable (failing required
// checks, true conflict) must not be retried forever — that would burn API
// budget every tick. Non-terminal failures (branch behind, 405 "not mergeable
// yet") get a few tries; after this many the request is set aside with its last
// error recorded for an operator to see.
const mergeRequestMaxAttempts = 3

// MergeRequest is the JSON an agent writes to MergeRequestDir to ask the hive to
// merge a PR on its behalf. Repo may be "owner/repo" or a bare repo name.
// Method defaults to "squash"; forward-merge / top-up PRs (by branch, title,
// or head history) are always upgraded to
// "merge" by MergePR. ExpectSHA, when set, is passed as the required head SHA so a moved head fails the merge cleanly instead of merging an
// unexpected commit.
type MergeRequest struct {
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	Method    string `json:"method,omitempty"`
	ExpectSHA string `json:"expect_sha,omitempty"`
	Agent     string `json:"agent,omitempty"`
	// UpdateBranch, when true, syncs the PR branch with base before merging
	// (resolves the common "behind main" case). Default false: the caller
	// usually only sets this after a merge failed for "not mergeable".
	UpdateBranch bool `json:"update_branch,omitempty"`
}

// MergeResponse is written back next to a consumed request (as
// <name>.result.json) so the agent — or an operator debugging — can see what
// happened.
type MergeResponse struct {
	OK       bool   `json:"ok"`
	Number   int    `json:"number,omitempty"`
	SHA      string `json:"sha,omitempty"`
	Attempts int    `json:"attempts,omitempty"`
	// CIWaits counts consecutive polls the request has been parked on a
	// pending CI verdict (#6173). Unlike Attempts it is not a failure count:
	// it resets to zero once CI reports, and only mergeRequestMaxCIWaits
	// consecutive waits turn into a failed attempt.
	CIWaits int    `json:"ci_waits,omitempty"`
	Error   string `json:"error,omitempty"`
	// Queued marks an OK result for a PR that GitHub reports is already in
	// its merge queue: the queue merges it, so the request is satisfied but
	// nothing has merged yet and SHA is empty. Note says so in words.
	Queued bool   `json:"queued,omitempty"`
	Note   string `json:"note,omitempty"`
	At     string `json:"at"`
}

// MergeRequestAuthorizer decides whether a merge request may proceed. Like
// PRRequestAuthorizer it receives the claimed agent NAME and the UID that OWNS
// the request file, PLUS the merge TARGET (repo, number, expectSHA) so the
// authorization can be bound to the specific PR being landed. Returning nil
// authorizes. The caller implements the checks:
//
//  1. forge-resistance — the file UID must map to the claimed agent;
//  2. the ACMM merge-gate — the agent must be merge-capable (CanMerge) at the
//     hive's current level;
//  3. target-binding (F4, CWE-863) — expectSHA must be non-empty (an empty
//     expected SHA is a TOCTOU hole: "merge whatever HEAD is now"), and the
//     (repo, number) pair must currently appear in the governor's
//     merge-eligible list. Without (3) an injected L6 scanner could request
//     landing ANY reachable PR whose required checks pass, including its own.
//
// A nil authorizer DENIES everything (fail closed).
type MergeRequestAuthorizer func(agent string, fileUID int, repo string, number int, expectSHA string) error

// MergeReEngageFunc is Fix #2's re-engagement hook (see Client.mergeReEngage).
// Called when a merge attempt fails terminally because a code change can
// plausibly unblock it: a required check failed, or GitHub reports a merge
// conflict. It should surface the PR into the fix-loop work set and record the
// dispatch under a loop-safety cap keyed on the PR's current red/conflicted head
// SHA. It returns true when a fix was (re)dispatched and false when the cap is
// exhausted — the watcher logs accordingly. The repo is passed in whatever form
// the request used; the hook normalizes.
type MergeReEngageFunc func(repo string, number int) bool

// SetMergeReEngageHook installs the Fix #2 re-engagement hook. Safe to call
// once at startup before the watcher goroutine runs; a nil hook restores the
// original quarantine-only behavior.
func (c *Client) SetMergeReEngageHook(fn MergeReEngageFunc) {
	if c == nil {
		return
	}
	c.mergeReEngage = fn
}

// SetMergeReviewVerdictGate installs the merge-request watcher's review
// verdict gate (#13085): hold reports the review swarm's hold on a PR and
// releaser tells which logins may release it (a trusted merger). Safe to call
// once at startup before the watcher goroutine runs; a nil hold disables the
// gate.
func (c *Client) SetMergeReviewVerdictGate(hold ReviewVerdictHoldFunc, releaser func(login string) bool) {
	if c == nil {
		return
	}
	c.mergeReviewVerdictHold = hold
	c.mergeReviewHoldReleaser = releaser
}

// mergeRequestReviewHoldRefusal refuses a merge request for a PR whose latest
// decisive review verdict is requires_human or reject and that no trusted
// merger has released with an approving review or a `/hive approve` reply
// posted after the verdict — the hold the self-merge sweep has applied since
// #12374, on the relay an agent can reach regardless of
// review.require_approval (#13085). An error means the PR's reviews or
// comments could not be read; the caller fails closed through its retry path.
func (c *Client) mergeRequestReviewHoldRefusal(ctx context.Context, req MergeRequest) (string, error) {
	if c.mergeReviewVerdictHold == nil {
		return "", nil
	}
	owner, name := c.splitRepo(req.Repo)
	hold := c.mergeReviewVerdictHold(owner+"/"+name, req.Number)
	if !hold.Held {
		return "", nil
	}
	verdict := strings.TrimSpace(hold.Verdict)
	if verdict == "" {
		verdict = "requires_human"
	}
	if hold.RecordedAt.IsZero() {
		// An unreadable verdict ledger yields no timestamp; no approval can be proven to postdate it.
		return fmt.Sprintf("review verdict %s holds this PR for a person and its recording time is unknown, so no approval can release it (fail closed); a fresh review verdict must be recorded instead of replying %q", verdict, ReviewHoldReleaseCommand), nil
	}
	releaser := c.mergeReviewHoldReleaser
	if releaser == nil {
		releaser = func(string) bool { return false }
	}
	isPerson := func(u *gh.User) bool { return IsPersonLogin(u, c.AppBotLogin()) }
	release, released, err := FindReviewHoldRelease(WithRESTCaller(ctx, "hive:merge_request_watcher"), c.client, owner, name, req.Number, hold, isPerson, releaser)
	if err != nil {
		return "", fmt.Errorf("the review verdict %s holds this PR for a person but its reviews and comments could not be read to look for a release (fail closed): %w", verdict, err)
	}
	if released {
		c.logger.Info("merge-request watcher: review verdict hold released by a trusted merger",
			slog.String("repo", req.Repo), slog.Int("number", req.Number),
			slog.String("verdict", verdict), slog.String("by", release.By), slog.String("via", release.Via))
		return "", nil
	}
	on := ""
	if head := strings.TrimSpace(hold.HeadSHA); head != "" {
		on = " on " + shortSHA(head)
	}
	return fmt.Sprintf("review verdict %s%s holds this PR for a person; it merges only after a trusted merger approves it on GitHub or replies %q", verdict, on, ReviewHoldReleaseCommand), nil
}

// MergeRequestPolicyGate answers whether the lane policy lets the relay land
// repo#number at expectSHA. It returns "" to allow, a refusal naming the
// gate to deny terminally (the request is set aside as .denied, the reason
// goes to the result file and the audit trail), and an error when the
// evidence could not be read — the watcher then fails closed through its
// bounded retry path. The hive installs the auto-merge engine's
// RelayMergeRefusal here so an agent's merge request is held to the same
// contributor-lane policy (tier, soak, min_head_age, review verdict) the
// sweep enforces; the hive's own and trusted-author PRs answer only the
// current-base hold (auto_merge.require_current_base) on top of the relay's
// own checks.
type MergeRequestPolicyGate func(ctx context.Context, repo string, number int, expectSHA string) (refusal string, err error)

// SetMergeRequestPolicyGate installs the lane-policy gate. Call it before
// StartMergeRequestWatcher; a nil gate restores the ungated behaviour.
func (c *Client) SetMergeRequestPolicyGate(fn MergeRequestPolicyGate) {
	if c == nil {
		return
	}
	c.mergePolicyGate = fn
}

// ForgeMergeFunc merges repo#number on a non-GitHub forge (GitLab, Gitea) at
// the pinned head expectSHA with the requested method ("" = the relay default,
// squash). It is the forge-neutral counterpart of MergePR.
type ForgeMergeFunc func(ctx context.Context, repo string, number int, method, expectSHA string) error

// ForgeMergeSelector returns the merge function for repo when it lives on a
// non-GitHub forge, or nil when it is a GitHub repo and the relay's GitHub
// path (CI gate, lane policy, MergePR) applies unchanged.
type ForgeMergeSelector func(repo string) ForgeMergeFunc

// SetForgeMergeSelector installs the per-repo forge router for relayed
// merges. Call it before StartMergeRequestWatcher; nil keeps every repo on
// the GitHub path.
func (c *Client) SetForgeMergeSelector(fn ForgeMergeSelector) {
	if c == nil {
		return
	}
	c.forgeMergeSelector = fn
}

// SetNativeQueueOptedIn installs the auto_merge.native_merge_queue opt-in
// check (owner/repo and the PR's base branch, so a Bases allow-list that
// leaves the base out keeps the banner). On an opted-in base the auto-merge
// lanes enqueue the PR through GitHub's merge queue themselves, so the
// relay's merge-queue-required refusal there is expected and raises no
// operator banner. Call it before
// StartMergeRequestWatcher; nil raises the banner on every repo.
func (c *Client) SetNativeQueueOptedIn(fn func(repo, base string) bool) {
	if c == nil {
		return
	}
	c.nativeQueueOptedIn = fn
}

func (c *Client) repoNativeQueueOptedIn(repo, base string) bool {
	if c == nil || c.nativeQueueOptedIn == nil || base == "" {
		return false
	}
	owner, name := c.splitRepo(repo)
	return c.nativeQueueOptedIn(owner+"/"+name, base)
}

func (c *Client) forgeMergeFor(repo string) ForgeMergeFunc {
	if c == nil || c.forgeMergeSelector == nil {
		return nil
	}
	return c.forgeMergeSelector(repo)
}

// handleForgeMergeRequest lands an already-authorized merge request on a
// non-GitHub forge. The GitHub-only pre-merge gates (lane policy, check-run
// CI verification, changed-file listing) read the GitHub API and cannot be
// evaluated here, so this path relies on the governor's merge-eligible
// binding (enforced by the authorizer at the pinned head) and the forge's own
// merge refusal (not mergeable, head moved). A repo with human_merge_paths
// configured is refused outright: its changed files cannot be checked.
func (c *Client) handleForgeMergeRequest(ctx context.Context, path string, req MergeRequest, attempts int, merge ForgeMergeFunc, nowFn func() time.Time) {
	if len(c.humanMergePathsFor(req.Repo)) > 0 {
		c.denyMergeRequest(path, req, fmt.Sprintf("%s is set for %s but changed files cannot be checked on a non-GitHub forge (fail closed)", HumanMergePathsConfigKey, req.Repo), nowFn)
		return
	}
	method := strings.TrimSpace(req.Method)
	if method == "" {
		method = "squash"
	}
	if err := CheckIrreversible(ctx, req.Repo, req.Number, true); err != nil {
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	}
	if err := merge(ctx, req.Repo, req.Number, method, req.ExpectSHA); err != nil {
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	}
	c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts, At: nowFn().UTC().Format(time.RFC3339), OK: true, SHA: req.ExpectSHA})
	_ = os.Remove(path)
	c.clearMergeRequestState(req.Repo, req.Number)
	c.logger.Info("merge-request watcher: change request merged on forge",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("head_sha", req.ExpectSHA), slog.String("agent", req.Agent))
	c.RecordPRMergedAudit(req.Repo, req.Number, method, req.ExpectSHA, PRAuditPathRelay)
}

// isRequiredCheckMergeBlocker classifies a merge-attempt error string as
// "blocked by a failing/pending REQUIRED status check" versus a blocker a fix
// agent cannot resolve by pushing code (a true merge conflict or a permission
// error). GitHub returns 405 with a message like "Required status check ... is
// expected" / "... has not succeeded" when protection gates the merge. This is
// deliberately a coarse, GENERIC string match on GitHub's own protection
// vocabulary — it names NO specific check, linter, or language, so it works for
// any project's branch-protection rules. A conflict ("not mergeable", "merge
// conflict") or an auth error ("not accessible", "permission", "403") is NOT a
// re-engageable check failure and keeps the original quarantine path.
func isRequiredCheckMergeBlocker(errMsg string) bool {
	m := strings.ToLower(errMsg)
	// Unfixable-by-code blockers take precedence: never re-engage these.
	for _, deny := range []string{"merge conflict", "not accessible by integration", "permission", "403 forbidden", "status code: 403", "http 403", "must be a member"} {
		if strings.Contains(m, deny) {
			return false
		}
	}
	for _, want := range []string{"required status check", "required status checks", "changes must be made through a pull request", "expected", "has not succeeded", "checks have not"} {
		if strings.Contains(m, want) {
			return true
		}
	}
	return false
}

// mergeQueueRequiredReason is the classified reason recorded when the base
// branch's ruleset only accepts merges through GitHub's merge queue.
const mergeQueueRequiredReason = "repo requires merge queue; direct merge not possible — enqueue via merge queue or merge by hand"

// isMergeQueueRequiredMergeBlocker reports the 405 GitHub returns for a direct
// REST merge on a base branch whose ruleset requires a merge queue
// ("Repository rule violations found ... Changes must be made through the
// merge queue"). No retry of PUT /merge can succeed there
// (hivecommons/hive#16229); the automerge sweep classifies the same error as
// a skip reason (hivecommons/hive#14018).
func isMergeQueueRequiredMergeBlocker(errMsg string) bool {
	return strings.Contains(strings.ToLower(errMsg), "must be made through the merge queue")
}

// mergeRequestAlreadyQueuedNote is the result note for a request whose PR is
// already in GitHub's merge queue.
const mergeRequestAlreadyQueuedNote = "already queued: the pull request is in GitHub's merge queue, which merges it when the queue's checks pass; no direct merge was made"

// isAlreadyInMergeQueue reports the 405 GitHub returns for a direct REST
// merge of a PR that already has a merge queue entry ("Pull Request is in
// the merge queue."). The merge is already on its way, so the request is
// satisfied, not failed. Unlike isMergeQueueRequiredMergeBlocker (the
// ruleset refusal, "Changes must be made through the merge queue"), nobody
// has to enqueue anything.
func isAlreadyInMergeQueue(errMsg string) bool {
	return strings.Contains(strings.ToLower(errMsg), "pull request is in the merge queue")
}

func isConflictMergeBlocker(errMsg string) bool {
	m := strings.ToLower(errMsg)
	return strings.Contains(m, "merge conflict") ||
		strings.Contains(m, "not mergeable") ||
		strings.Contains(m, "mergeable state: dirty") ||
		strings.Contains(m, "cannot be automatically merged")
}

// StartMergeRequestWatcher runs a loop that merges PRs for request files dropped
// in MergeRequestDir. It returns immediately; the loop runs until ctx is
// cancelled. A nil client (no GitHub creds) makes this a no-op. authz enforces
// the per-agent ACMM merge-gate + forge-resistance AND the F4 target-binding
// (pinned SHA + merge-eligible membership); a nil authz fails closed. nowFn is
// injectable for tests; pass nil for time.Now.
//
// The returned channel closes when the watcher goroutine has exited (or
// immediately when it never starts), so callers — tests above all — can JOIN
// the loop after cancelling instead of sleeping and hoping: an unjoined
// watcher outliving its test races the test's global-seam restores.
func (c *Client) StartMergeRequestWatcher(ctx context.Context, authz MergeRequestAuthorizer, nowFn func() time.Time) <-chan struct{} {
	done := make(chan struct{})
	if c == nil {
		close(done)
		return done
	}
	c.mergeAuthz = authz
	if nowFn == nil {
		nowFn = time.Now
	}
	// Agents must be able to DROP request files here (hive-merge runs AS the
	// agent). Force group-write + setgid so agent-written files inherit the node
	// group — same rationale as the pr-request dir. The forge check still holds:
	// the watcher reads each file's OWNING UID.
	if !ensureRequestDir(c.logger, "merge", mergeRequestDir()) {
		close(done)
		return done
	}
	// Capture the poll interval BEFORE spawning: the goroutine's first read of
	// the package-level interval races with a test's fastTick cleanup restoring
	// it (the race detector flagged exactly that on v4 CI). Reading it here is
	// sequenced with the caller, and the loop only ever needed it once anyway.
	interval := mergeRequestPollInterval
	go func() {
		defer close(done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// A cancelled ctx can lose the select to an already-ready tick
				// (select picks randomly among ready cases), letting the loop
				// process one more scan after cancellation. Fail the tick
				// closed so cancel means no further processing.
				if ctx.Err() != nil {
					return
				}
				c.processMergeRequests(ctx, nowFn)
				c.revalidateMergeFailureAlerts(ctx, nowFn)
			}
		}
	}()
	c.logger.Info("merge-request watcher started", slog.String("dir", mergeRequestDir()))
	return done
}

func (c *Client) processMergeRequests(ctx context.Context, nowFn func() time.Time) {
	SweepSettledRequestFiles(c.logger, mergeRequestDir(), SettledRequestTTL, nowFn())
	entries, err := os.ReadDir(mergeRequestDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".result.json") {
			continue
		}
		path := filepath.Join(mergeRequestDir(), name)
		c.handleOneMergeRequest(ctx, path, nowFn)
	}
}

// refuseHeldMergeRequest ends a request for a held pull request. No retry lifts
// a hold; the agent asks again once it is off.
func (c *Client) refuseHeldMergeRequest(path string, req MergeRequest, held error, nowFn func() time.Time) {
	c.recordWriteAudit(AuditActionMergeRequestRefused, InvocationMeta{Agent: req.Agent},
		WriteTarget{Repo: req.Repo, Number: req.Number}, "sha", req.ExpectSHA, "reason", held.Error())
	c.denyMergeRequest(path, req, held.Error(), nowFn)
}

// ProcessMergeRequestsOnce runs a single scan+process pass. Test/CLI entry point.
func (c *Client) ProcessMergeRequestsOnce(ctx context.Context) {
	if c == nil {
		return
	}
	c.processMergeRequests(ctx, time.Now)
}

func (c *Client) handleOneMergeRequest(ctx context.Context, path string, nowFn func() time.Time) {
	data, fi, err := readUntrustedFile(path, requestMaxBytes)
	if err != nil {
		if errors.Is(err, errDropBoxFileRejected) {
			// A FIFO, symlink, or oversize drop can never become a valid
			// request; move it aside so it stops being scanned every tick.
			_ = os.Rename(path, path+".rejected")
			c.logger.Warn("merge-request watcher: REJECTED (unsafe file)",
				slog.String("path", path), slog.String("reason", err.Error()))
		}
		return // vanished between ReadDir and here — fine
	}
	var req MergeRequest
	if err := json.Unmarshal(data, &req); err != nil {
		// A torn read is not a malformed request: leave it for the next tick
		// rather than destroying it. See quarantinable.
		if !quarantinable(path, nowFn()) {
			return
		}
		c.writeMergeResult(path, MergeResponse{OK: false, Error: "invalid JSON: " + err.Error(), At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".bad")
		c.logger.Warn("merge-request watcher: bad request file quarantined",
			slog.String("path", path), slog.String("error", err.Error()))
		return
	}

	// AUTHORIZE before merging — same policy as a direct merge would need: the
	// request's agent must own the file AND be merge-capable at the hive's ACMM
	// level. A nil authorizer fails closed. The owning UID comes from the inode
	// the bytes were read from (fi above), not a re-stat of the path.
	fileUID := fileOwnerUID(fi)
	if c.mergeAuthz == nil {
		c.denyMergeRequest(path, req, "no authorizer configured (fail closed)", nowFn)
		return
	}
	if err := c.mergeAuthz(req.Agent, fileUID, req.Repo, req.Number, req.ExpectSHA); err != nil {
		c.denyMergeRequest(path, req, err.Error(), nowFn)
		return
	}
	// Lane write allowlist (#9587), keyed on the now-authorized agent name.
	if reason, refused := c.refuseWrite(req.Agent, WriteOpMergePR, req.Repo, req.Number); refused {
		c.denyMergeRequest(path, req, reason, nowFn)
		return
	}

	// Per-repo pause (#6203), on the same footing as the PR relay above and for
	// the same reason: `PUT /pulls/{n}/merge` is hard-denied at the proxy for
	// every mode, so this watcher is the only agent-reachable merge path and
	// the only place a pause can stop one. Checked before the optional
	// branch-update so a paused repo receives no write at all, not even the
	// head-branch push that "update branch" performs.
	if c.RepoIsPaused(req.Repo) {
		c.denyMergeRequest(path, req, RepoPausedReason(req.Repo), nowFn)
		return
	}

	// Per-repo agent scope (#6204), on the same footing as the PR relay and for
	// the same reason: `PUT /pulls/{n}/merge` is hard-denied at the proxy for
	// every mode, so this watcher is the only agent-reachable merge path and
	// the only place a scope can stop one. Checked before the optional
	// branch-update so an out-of-scope repo receives no write at all, not even
	// the head-branch push that "update branch" performs.
	if !c.AgentServesRepo(req.Agent, req.Repo) {
		c.denyMergeRequest(path, req, AgentRepoScopeReason(req.Agent, req.Repo), nowFn)
		return
	}

	// Durable per-PR+SHA state (/data, survives restarts and re-requests).
	// A request for a head that already exhausted its budget is refused with
	// the recorded reason instead of starting another poll cycle, except that
	// a CI-gate exhaustion is re-evaluated once first (below), and a head
	// parked on pending CI is not re-evaluated before its backoff elapses.
	now := nowFn()
	prState, tracked := c.mergeRequestState(req.Repo, req.Number, req.ExpectSHA)
	if tracked && prState.Exhausted && now.Sub(prState.At) < mergeRequestExhaustedRefusal {
		// A CI-gate verdict can be a gate false positive fixed since, or an
		// advisory check re-run green on the same head; a fork PR cannot get
		// a new SHA from the hive (#17606). Re-evaluate the gate once and
		// refuse only if it still blocks; other reasons refuse outright.
		fresh, reevaluated := c.reevaluateExhaustedCIGate(ctx, req, prState, now)
		if !reevaluated || fresh != "" {
			if fresh != "" {
				prState.Reason += "; re-evaluated: " + fresh
			}
			c.refuseExhaustedMergeRequest(path, req, prState, nowFn)
			return
		}
		c.clearMergeRequestState(req.Repo, req.Number)
	}
	if tracked && !prState.Exhausted && now.Before(prState.NextPollAt) {
		return
	}
	if tracked && prState.Exhausted {
		prState = mergeRequestPRState{}
	}

	// Track attempts across ticks by reading the prior result (if any) and
	// the durable PR+SHA state, whichever has seen more.
	attempts := max(priorMergeAttempts(path), prState.Attempts) + 1

	// A repo on a non-GitHub forge (project.repo_policies[].forge) merges
	// through that forge's adapter; the GitHub-API gates below do not apply.
	if merge := c.forgeMergeFor(req.Repo); merge != nil {
		c.handleForgeMergeRequest(ctx, path, req, attempts, merge, nowFn)
		return
	}
	// Human-merge paths (#11039): a PR touching a path listed in
	// auto_merge.human_merge_paths for its repo requires a person, whatever
	// agent asks, unless auto_merge.human_merge_pin_only is proven (#16265).
	// A match is terminal (the request is refused, the PR gets the
	// needs-owner-merge label, not a hold, and one marker comment); an
	// unknown changed-file list on
	// a configured repo fails closed through the bounded retry path. Checked
	// before the optional branch-update so a refused PR receives no push.
	if refusal, err := c.mergeRequestHumanMergePathRefusal(ctx, req); err != nil {
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	} else if refusal != "" {
		c.denyMergeRequest(path, req, refusal, nowFn)
		return
	}

	// Review verdict hold (#13085): a PR the review swarm holds for a person
	// is not merged on an agent's request until a trusted merger releases
	// it, whatever review.require_approval says. Checked before the optional
	// branch-update so a refused PR receives no push.
	if refusal, err := c.mergeRequestReviewHoldRefusal(ctx, req); err != nil {
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	} else if refusal != "" {
		c.denyMergeRequest(path, req, refusal, nowFn)
		return
	}
	owner, repoName := c.SplitRepo(req.Repo)
	destination, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, "hive:merge_destination"), owner, repoName, req.Number)
	if err != nil {
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	}

	// A PR parked on a person (needs-human, or a needs-decision parking
	// stage) is never landed on an agent's request, whatever its author,
	// its CI or the review verdict says (hivecommons/hive#27116: a
	// hive-authored PR parked with needs-human and stage/085 was landed
	// because none of the gates below reads these labels). The labels are
	// read live from the PR the fetch above just returned, so a stale
	// merge-eligible list cannot authorize a park that landed after it was
	// written, and a park a person lifted (directly, or through
	// /hive approve / /hive decision, which remove the labels) stops
	// refusing on the very next request. Checked before the destination
	// lease and the optional branch-update so a refused PR receives no
	// push. A denial is terminal: no retry lifts a person's park.
	if park := PersonParkLabel(issueLabelNames(destination.Labels)); park != "" {
		reason := fmt.Sprintf("label:%s parks this pull request on a person; the relay merges it only after the label is lifted (a person's, or a trusted merger's /hive approve or /hive decision), never on an agent's request", park)
		c.recordWriteAudit(AuditActionMergeRequestRefused, InvocationMeta{Agent: req.Agent},
			WriteTarget{Repo: req.Repo, Number: req.Number},
			"sha", req.ExpectSHA,
			"reason", reason)
		c.denyMergeRequest(path, req, reason, nowFn)
		return
	}
	// Nor one somebody holds, by any hold label (hivecommons/hive#28402). The
	// merge-eligible list the request was authorized by may be older.
	if err := c.MergeHoldRefusal(destination, false); err != nil {
		c.refuseHeldMergeRequest(path, req, err, nowFn)
		return
	}
	ctx, releaseDestination, err := AcquireDestinationMerge(ctx, DestinationMergeDirectory(), owner+"/"+repoName, destination.GetBase().GetRef())
	if err != nil {
		if !errors.Is(err, ErrDestinationMergeBusy) {
			c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		}
		return
	}
	defer releaseDestination()

	// A member of an open train pull request waits for it, before the
	// optional branch update moves its head (hivecommons/hive#26761). The
	// destination lease above keeps a train from opening in between.
	if train, held := c.TrainHold(owner+"/"+repoName, req.Number); held {
		c.parkMergeRequestForTrain(path, req, attempts, &TrainHoldError{Train: train, Number: req.Number}, nowFn)
		return
	}

	// A PR stacked on a person's PR head (#20635): merging it writes the
	// lane's commits onto the person's branch, which a squash merge of their
	// PR then ships under their name. A lane asked for this merge, so it is
	// refused whoever opened the stacked PR. Checked before the optional
	// branch-update so a refused PR receives no push. A failed lookup goes
	// through the bounded retry path, never merges.
	if reason, err := c.StackedOnPersonPRRefusal(ctx, owner, repoName, destination, false); err != nil {
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	} else if reason != "" {
		c.recordWriteAudit(AuditActionMergeRequestRefused, InvocationMeta{Agent: req.Agent},
			WriteTarget{Repo: req.Repo, Number: req.Number},
			"sha", req.ExpectSHA,
			"reason", reason)
		c.denyMergeRequest(path, req, reason, nowFn)
		return
	}

	// Lane policy: the contributor-lane gates the sweep enforces — tier,
	// soak, min_head_age, review verdict — apply to a relayed merge too
	// (hivecommons/docs#401 landed an untrusted-tier PR through this path
	// with none of them). A refusal is terminal and audited; unreadable
	// evidence fails closed through the bounded retry path. Checked before
	// the optional branch-update so a refused PR receives no push.
	if c.mergePolicyGate != nil {
		refusal, err := c.mergePolicyGate(ctx, req.Repo, req.Number, req.ExpectSHA)
		var hold *TrainHoldError
		if errors.As(err, &hold) {
			c.parkMergeRequestForTrain(path, req, attempts, hold, nowFn)
			return
		}
		if err != nil {
			c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
			return
		}
		if refusal != "" {
			c.recordWriteAudit(AuditActionMergeRequestRefused, InvocationMeta{Agent: req.Agent},
				WriteTarget{Repo: req.Repo, Number: req.Number},
				"sha", req.ExpectSHA,
				"reason", refusal)
			c.denyMergeRequest(path, req, refusal, nowFn)
			return
		}
	}

	// Merge strategy (#10889), decided from configuration alone before any
	// lane-specific GitHub call: a direct repo takes exactly the path below.
	// A hive-serialized repo keeps every gate above and below, skips the
	// unpinned branch update (the lane updates only its front PR, pinned to
	// the evaluated head) and merges only through the lane.
	laneStrategy, laneGate := c.SerializedLane()
	serialized := SerializedStrategy(laneStrategy, req.Repo)

	// Optional branch-update-first (resolves "behind main"). A failure here is
	// not fatal — the merge attempt below will surface the real blocker. A
	// dependency bot's branch is never updated: the bot rebases it itself,
	// and a hive merge commit would stop it doing so (DependencyBotBranch).
	if req.UpdateBranch && !serialized {
		headRef, author := destination.GetHead().GetRef(), SafeGetLogin(destination.GetUser())
		if DependencyBotBranch(headRef, author) {
			c.logger.Info("merge-request watcher: update-branch skipped; the branch belongs to a dependency bot (continuing to merge attempt)",
				slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("head_ref", headRef), slog.String("author", author))
		} else if d := c.ShouldSkipBaseSync(ctx, BaseSyncCandidate{
			Repo: req.Repo, Base: destination.GetBase().GetRef(), Number: req.Number,
			MergeState: destination.GetMergeableState(),
		}); d.Skip {
			// Queue-gated base (auto_merge.queue_aware_base_sync=enforce): the
			// merge queue re-tests on the current base, so a BEHIND-but-clean
			// PR needs no base sync (and the push would only restart its CI).
			c.logger.Info("merge-request watcher: update-branch skipped; "+d.Reason,
				slog.String("repo", req.Repo), slog.Int("number", req.Number))
		} else if err := c.UpdateBranch(ctx, req.Repo, req.Number); err != nil {
			c.logger.Info("merge-request watcher: update-branch failed (continuing to merge attempt)",
				slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", err.Error()))
		}
	}

	// POSITIVE CI confirmation before any merge is attempted (#6173). The
	// hive used to delegate this entirely to branch protection, which means
	// an unprotected base branch had no gate at all: a red PR, or one whose
	// workflows all died at startup with zero jobs and therefore zero check
	// runs, merged on request. Absent is not passing. A pending verdict parks
	// the request without consuming an attempt; red and unverified verdicts
	// are failed attempts that go through the same retry / exhaust /
	// re-engage path a GitHub-side refusal does.
	verdict, why, err := c.verifyMergeRequestCI(ctx, req.Repo, req.Number, req.ExpectSHA, now, prState.PendingSince)
	if err != nil {
		c.logCIVerdict(req, verdict, err.Error())
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	}
	verdict, why = c.maybeDowngradeNoCIVerdict(req, verdict, why)
	c.logCIVerdict(req, verdict, why)
	switch verdict {
	case mergeCIGreen:
	case mergeCIPending:
		waits := max(priorMergeCIWaits(path), prState.CIWaits) + 1
		since := prState.PendingSince
		if since.IsZero() {
			since = now
		}
		if waits < mergeRequestMaxCIWaits && now.Sub(since) < mergeRequestMaxCIWait {
			c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts - 1, CIWaits: waits, Error: why, At: now.UTC().Format(time.RFC3339)})
			c.putMergeRequestState(req.Repo, req.Number, mergeRequestPRState{
				SHA: req.ExpectSHA, Attempts: attempts - 1, CIWaits: waits,
				PendingSince: since, NextPollAt: now.Add(mergeCIPendingDelay(now.Sub(since))),
				Reason: why, At: now,
			})
			return
		}
		reason := fmt.Sprintf("%s (still pending after %d polls over %s)", why, waits, now.Sub(since).Round(time.Second))
		if attempts >= mergeRequestMaxAttempts {
			c.quarantineMergeRequest(ctx, path, req, attempts, verdict, reason, nowFn)
			return
		}
		c.recordMergeFailure(path, req, attempts, reason, nowFn)
		return
	case mergeCINeverCreated:
		// Terminal on the first verdict: no retry or wait can create the
		// check, and no code push from the fix loop can either, so the
		// request is quarantined now without the re-engage hook.
		c.quarantineMergeRequest(ctx, path, req, attempts, verdict, why, nowFn)
		return
	case mergeCIUnverified:
		// No CI evidence at all on the head. Early attempts retry, since a
		// workflow run can appear a moment after a push; the final one
		// quarantines through the classified path. A repo without CI (and
		// without the auto_merge.no_ci_ok opt-in) is target configuration,
		// not a hive defect, so it must not end in the generic WARN that
		// fleet self-reporting files as unclassified_error_repeated (#22684).
		if attempts >= mergeRequestMaxAttempts {
			c.quarantineMergeRequest(ctx, path, req, attempts, verdict, why, nowFn)
			return
		}
		c.recordMergeFailure(path, req, attempts, why, nowFn)
		return
	default:
		c.recordMergeFailure(path, req, attempts, why, nowFn)
		return
	}

	if serialized {
		c.mergeThroughLane(ctx, path, req, fileUID, attempts, laneGate, nowFn)
		return
	}

	res, err := c.MergePR(ctx, req.Repo, req.Number, req.Method, req.ExpectSHA)
	if err != nil {
		if held := (*MergeHoldError)(nil); errors.As(err, &held) {
			c.refuseHeldMergeRequest(path, req, held, nowFn)
			return
		}
		if isAlreadyInMergeQueue(err.Error()) {
			c.settleAlreadyQueuedMergeRequest(path, req, attempts, err.Error(), nowFn)
			return
		}
		if isMergeQueueRequiredMergeBlocker(err.Error()) {
			c.quarantineMergeQueueRequired(path, req, destination.GetBase().GetRef(), attempts, err.Error(), nowFn)
			return
		}
		// The merge train's last tested-tree check refused the merge
		// (hivecommons/hive#26341): the exact tree the base would have
		// afterwards has not passed the repository's listed checks. Like a
		// pending CI verdict this is a wait, not a failure — the stack
		// re-evaluates on its own clock, and the request asks again on the
		// next poll — so it parks without consuming an attempt or raising a
		// failure alert. Past the CI wait budget it becomes a failure, so a
		// member the stack will never serve does not wait forever.
		if reason, refused := mergeTrainStackRefusal(err); refused {
			since := prState.PendingSince
			if since.IsZero() {
				since = now
			}
			if now.Sub(since) < mergeRequestMaxCIWait {
				c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts - 1, Error: reason, At: nowFn().UTC().Format(time.RFC3339)})
				c.putMergeRequestState(req.Repo, req.Number, mergeRequestPRState{
					SHA: req.ExpectSHA, Attempts: attempts - 1, PendingSince: since,
					NextPollAt: now.Add(mergeCIPendingDelay(now.Sub(since))),
					Reason:     reason, At: now,
				})
				c.logger.Info("merge-request watcher: merge train stack refuses the merge; request waits for the stack",
					slog.String("repo", req.Repo), slog.Int("number", req.Number),
					slog.String("sha", req.ExpectSHA), slog.String("agent", req.Agent),
					slog.String("reason", reason))
				return
			}
			reason = fmt.Sprintf("%s (merge train stack still refusing after %s)", reason, now.Sub(since).Round(time.Second))
			c.recordMergeFailure(path, req, attempts, reason, nowFn)
			return
		}
		c.recordMergeFailure(path, req, attempts, err.Error(), nowFn)
		return
	}
	resp := MergeResponse{Number: req.Number, Attempts: attempts, At: nowFn().UTC().Format(time.RFC3339), OK: true, SHA: res.SHA}
	c.writeMergeResult(path, resp)
	_ = os.Remove(path)
	c.clearMergeRequestState(req.Repo, req.Number)
	c.logger.Info("merge-request watcher: PR merged by App bot",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("sha", res.SHA), slog.String("agent", req.Agent))
}

// mergeThroughLane hands a request that passed every relay gate to the
// serialized lane (#10889). Only the lane's front PR merges, after its final
// re-check; the relay's authorization (agent, file owner, the pinned SHA when
// the request carries one, and the merge-eligible list) is re-checked there
// for the exact head. A deferred or
// waiting request stays queued for the next tick without consuming an
// attempt: "not at the front of the lane" is expected, not an error.
func (c *Client) mergeThroughLane(ctx context.Context, path string, req MergeRequest, fileUID, attempts int, gate SerializedLaneGate, nowFn func() time.Time) {
	owner, repoName := c.splitRepo(req.Repo)
	fullRepo := owner + "/" + repoName
	authz := c.mergeAuthz
	expectSHA := strings.TrimSpace(req.ExpectSHA)
	res, err := RunSerializedLane(ctx, gate, LaneMergeRequest{
		Repo:   fullRepo,
		Number: req.Number,
		Path:   PRAuditPathRelay,
		Method: req.Method,
		Authorize: func(_ context.Context, head string) error {
			if expectSHA != "" && head != expectSHA {
				return fmt.Errorf("head %s is not the requested expect_sha %s", head, expectSHA)
			}
			return authz(req.Agent, fileUID, req.Repo, req.Number, head)
		},
	})
	switch {
	case err != nil, res.Outcome == LaneOutcomeLeft, res.Outcome == LaneOutcomeRefused:
		c.recordMergeFailure(path, req, attempts, res.Reason, nowFn)
	case res.Merged():
		c.RecordPRMergedAudit(fullRepo, req.Number, res.Method, res.SHA, PRAuditPathRelay)
		c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts, At: nowFn().UTC().Format(time.RFC3339), OK: true, SHA: res.SHA})
		_ = os.Remove(path)
		c.logger.Info("merge-request watcher: PR merged by App bot through the serialized lane",
			slog.String("repo", req.Repo), slog.Int("number", req.Number),
			slog.String("sha", res.SHA), slog.String("agent", req.Agent))
		c.clearMergeFailureAlertsAfterMerge(req.Repo, req.Number, res.Method)
	default:
		c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts - 1, Error: res.Reason, At: nowFn().UTC().Format(time.RFC3339)})
		c.logger.Info("merge-request watcher: request waiting in the serialized lane",
			slog.String("repo", req.Repo), slog.Int("number", req.Number),
			slog.String("outcome", res.Outcome), slog.String("reason", res.Reason))
	}
}

// recordMergeFailure writes the failed attempt's result and applies the retry
// / exhaust policy. It serves both a GitHub-side merge refusal and the
// watcher's own pre-merge CI gate (#6173), so a red-CI refusal is classified
// and re-engaged exactly like a branch-protection refusal would be.
func (c *Client) recordMergeFailure(path string, req MergeRequest, attempts int, errMsg string, nowFn func() time.Time) {
	now := nowFn()
	c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts, OK: false, Error: errMsg, At: now.UTC().Format(time.RFC3339)})
	c.putMergeRequestState(req.Repo, req.Number, mergeRequestPRState{SHA: req.ExpectSHA, Attempts: attempts, Exhausted: attempts >= mergeRequestMaxAttempts, Reason: errMsg, At: now})
	c.raiseMergeFailureAlert(req.Repo, req.Number, errMsg, req.ExpectSHA, req.Method)
	if attempts >= mergeRequestMaxAttempts {
		// Terminal: a PR that still won't merge after N tries is blocked by
		// something a retry can't fix. Fix #2: classify WHY. If the blocker
		// is a FAILED REQUIRED CHECK, do not just abandon it — re-engage the
		// fix loop (surface it into CI_FAILING via the hook) so an agent is
		// dispatched to fix the red check and push a new commit. Only a
		// genuinely-unfixable blocker (true conflict / permission) keeps the
		// quarantine-and-forget path. The hook's own cap prevents an infinite
		// re-engagement loop on a permanently-red PR.
		if c.mergeReEngage != nil && (isRequiredCheckMergeBlocker(errMsg) || isConflictMergeBlocker(errMsg)) {
			reEngaged := c.mergeReEngage(req.Repo, req.Number)
			// Quarantine the MERGE request either way (the merge cannot
			// succeed until the check goes green), but record that the fix
			// loop owns the PR now rather than that it was abandoned.
			_ = os.Rename(path, path+".exhausted")
			blocker := "failing required check"
			if isConflictMergeBlocker(errMsg) {
				blocker = "merge conflict"
			}
			if reEngaged {
				c.logger.Info("merge-request watcher: merge blocked by "+blocker+" — re-engaged fix loop",
					slog.String("repo", req.Repo), slog.Int("number", req.Number),
					slog.Int("attempts", attempts), slog.String("error", errMsg))
			} else {
				c.logger.Warn("merge-request watcher: merge blocked by "+blocker+" — re-engagement cap reached, escalation path owns it",
					slog.String("repo", req.Repo), slog.Int("number", req.Number),
					slog.Int("attempts", attempts), slog.String("error", errMsg))
			}
			return
		}
		// Unfixable blocker (true conflict / permission / no CI at all) —
		// quarantine so it stops burning API budget; the result file records
		// why, and the next kick can re-request if state changes.
		_ = os.Rename(path, path+".exhausted")
		c.logger.Warn("merge-request watcher: merge failed, giving up after max attempts",
			slog.String("repo", req.Repo), slog.Int("number", req.Number),
			slog.Int("attempts", attempts), slog.String("error", errMsg))
		return
	}
	c.logger.Info("merge-request watcher: merge failed, will retry",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.Int("attempts", attempts), slog.String("error", errMsg))
}

// quarantineMergeRequest sets aside a request when the CI gate is terminal:
// a required check was never created or pending CI exhausted the retry budget.
// It records exhaustion against the PR+SHA without calling the fix loop.
func (c *Client) quarantineMergeRequest(ctx context.Context, path string, req MergeRequest, attempts int, verdict mergeCIVerdict, reason string, nowFn func() time.Time) {
	now := nowFn()
	c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts, OK: false, Error: reason, At: now.UTC().Format(time.RFC3339)})
	c.putMergeRequestState(req.Repo, req.Number, mergeRequestPRState{SHA: req.ExpectSHA, Attempts: attempts, Exhausted: true, Reason: reason, At: now})
	c.raiseMergeFailureAlert(req.Repo, req.Number, reason, req.ExpectSHA, req.Method)
	_ = os.Rename(path, path+".exhausted")
	level, message := slog.LevelWarn, "merge-request watcher: merge cannot proceed on this head, quarantined without retry"
	if verdict == mergeCIPending {
		// CI can be slow without a hive defect. Keep the reason visible
		// without feeding this expected outcome to fleet self-reporting.
		level, message = slog.LevelInfo, "merge-request watcher: CI wait budget exhausted; request quarantined"
	}
	if verdict == mergeCIUnverified {
		// The head has no CI evidence at all and the repo has not opted into
		// auto_merge.no_ci_ok. The operator alert raised above carries the
		// remedy; this expected outcome stays out of fleet self-reporting.
		level, message = slog.LevelInfo, "merge-request watcher: no CI evidence on head after retries; request quarantined"
	}
	c.logger.LogAttrs(ctx, level, message,
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("sha", req.ExpectSHA), slog.String("reason", reason))
}

// quarantineMergeQueueRequired sets a request aside on the first
// merge-queue-required refusal, without spending the retry budget. Like
// quarantineMergeRequest it records the exhaustion against the PR+SHA, so a
// re-request for the same head is refused quietly and the classified message
// is logged once per head. It logs at INFO: the blocker is the target repo's
// configuration, not a hive defect, and a WARN per head would surface as an
// unclassified_error_repeated selfreport. On a repo (and base) opted into
// auto_merge.native_merge_queue the lanes enqueue the PR, so nobody has to
// act and no alert is raised; elsewhere it raises the operator alert
// (merge-queue-required) so the dashboard tells the operator to opt in,
// enqueue or merge by hand.
func (c *Client) quarantineMergeQueueRequired(path string, req MergeRequest, base string, attempts int, errMsg string, nowFn func() time.Time) {
	now := nowFn()
	reason := mergeQueueRequiredReason + ": " + errMsg
	c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: attempts, OK: false, Error: reason, At: now.UTC().Format(time.RFC3339)})
	c.putMergeRequestState(req.Repo, req.Number, mergeRequestPRState{SHA: req.ExpectSHA, Attempts: attempts, Exhausted: true, Reason: reason, At: now})
	optedIn := c.repoNativeQueueOptedIn(req.Repo, base)
	if !optedIn {
		c.raiseMergeFailureAlert(req.Repo, req.Number, reason, req.ExpectSHA, req.Method)
	}
	_ = os.Rename(path, path+".exhausted")
	c.logger.Info("merge-request watcher: "+mergeQueueRequiredReason,
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("sha", req.ExpectSHA), slog.Int("attempts", attempts),
		slog.String("base", base), slog.Bool("native_queue_opted_in", optedIn),
		slog.String("error", errMsg))
}

// settleAlreadyQueuedMergeRequest closes out a request whose PR GitHub
// reports is already in its merge queue. The queue merges it, so this is the
// success path without the merge: an OK result with Queued set, the request
// file and the per-PR state removed as after a merge, no attempt counted, no
// operator alert, one INFO line. If the PR later leaves the queue unmerged,
// a new request for it starts fresh.
func (c *Client) settleAlreadyQueuedMergeRequest(path string, req MergeRequest, attempts int, errMsg string, nowFn func() time.Time) {
	c.writeMergeResult(path, MergeResponse{OK: true, Queued: true, Number: req.Number, Attempts: attempts - 1, Note: mergeRequestAlreadyQueuedNote, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Remove(path)
	c.clearMergeRequestState(req.Repo, req.Number)
	c.logger.Info("merge-request watcher: PR is already in the merge queue, request satisfied without a direct merge",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("sha", req.ExpectSHA), slog.String("agent", req.Agent),
		slog.String("error", errMsg))
}

// refuseExhaustedMergeRequest answers a new request for a PR+SHA whose earlier
// request was already exhausted with the recorded reason, instead of starting
// another wait/retry cycle on a head that has not changed.
func (c *Client) refuseExhaustedMergeRequest(path string, req MergeRequest, prev mergeRequestPRState, nowFn func() time.Time) {
	hint := "push a new commit or merge it manually"
	if strings.HasPrefix(prev.Reason, mergeRequestCIGateReasonPrefix) {
		hint = "re-run the failing check and re-request, push a new commit, or merge it manually"
	}
	reason := fmt.Sprintf("refused: an earlier merge request for this PR was exhausted on the same head %s at %s (%s); %s",
		shortSHA(prev.SHA), prev.At.UTC().Format(time.RFC3339), prev.Reason, hint)
	c.writeMergeResult(path, MergeResponse{Number: req.Number, Attempts: prev.Attempts, OK: false, Error: reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".exhausted")
	c.logger.Info("merge-request watcher: refused re-request for a head already exhausted",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("sha", prev.SHA), slog.String("agent", req.Agent))
}

// reevaluateExhaustedCIGate re-runs the CI gate once for a PR+SHA exhausted
// on a CI-gate reason. reevaluated is false when the recorded reason is not a
// CI-gate verdict (conflict, permission, merge-queue-required) or the repo is
// on a non-GitHub forge. blocking is the fresh gate reason when the gate
// still does not pass, empty when it is now green.
func (c *Client) reevaluateExhaustedCIGate(ctx context.Context, req MergeRequest, prev mergeRequestPRState, now time.Time) (blocking string, reevaluated bool) {
	if !strings.HasPrefix(prev.Reason, mergeRequestCIGateReasonPrefix) || c.forgeMergeFor(req.Repo) != nil {
		return "", false
	}
	verdict, why, err := c.verifyMergeRequestCI(ctx, req.Repo, req.Number, req.ExpectSHA, now, time.Time{})
	if err != nil {
		c.logCIVerdict(req, verdict, err.Error())
		return err.Error(), true
	}
	verdict, why = c.maybeDowngradeNoCIVerdict(req, verdict, why)
	c.logCIVerdict(req, verdict, why)
	if verdict != mergeCIGreen {
		return why, true
	}
	c.logger.Info("merge-request watcher: exhausted head re-evaluated green, clearing the CI-gate exhaustion",
		slog.String("repo", req.Repo), slog.Int("number", req.Number),
		slog.String("sha", prev.SHA), slog.String("recorded_reason", prev.Reason))
	return "", true
}

func (c *Client) denyMergeRequest(path string, req MergeRequest, reason string, nowFn func() time.Time) {
	c.writeMergeResult(path, MergeResponse{OK: false, Number: req.Number, Error: "authorization denied: " + reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".denied")
	c.logger.Warn("merge-request watcher: DENIED (policy)",
		slog.String("agent", req.Agent), slog.String("repo", req.Repo),
		slog.Int("number", req.Number), slog.String("reason", reason))
}

// priorMergeAttempts reads the attempts count from a previously-written result
// file for this request, so retries accumulate across ticks. Returns 0 when no
// prior result exists or it can't be read.
func priorMergeAttempts(reqPath string) int {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	b, _, err := readUntrustedFile(out, requestMaxBytes)
	if err != nil {
		return 0
	}
	var prev MergeResponse
	if json.Unmarshal(b, &prev) != nil {
		return 0
	}
	return prev.Attempts
}

// priorMergeCIWaits reads the consecutive pending-CI wait count from the
// previously-written result file, so mergeRequestMaxCIWaits accrues across
// ticks. Returns 0 when no prior result exists or it can't be read.
func priorMergeCIWaits(reqPath string) int {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	b, _, err := readUntrustedFile(out, requestMaxBytes)
	if err != nil {
		return 0
	}
	var prev MergeResponse
	if json.Unmarshal(b, &prev) != nil {
		return 0
	}
	return prev.CIWaits
}

func (c *Client) writeMergeResult(reqPath string, resp MergeResponse) {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	if b, err := json.MarshalIndent(resp, "", "  "); err == nil {
		_ = writeRequestFile(out, b)
	}
}

// WriteMergeRequest is a helper (used by tests and any in-process caller) to drop
// a well-formed merge request file into MergeRequestDir.
func WriteMergeRequest(dir string, req MergeRequest) (string, error) {
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("%s-%d.json", sanitizeAgentName(req.Agent), time.Now().UnixNano())
	path := filepath.Join(dir, name)
	if err := writeRequestFile(path, b); err != nil {
		return "", err
	}
	return path, nil
}
