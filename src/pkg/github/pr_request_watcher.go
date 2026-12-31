package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux/sessiontaint"
	"github.com/hivecommons/hive/pkg/askpolicy"
)

// PRRequestDir is where agents drop PR-open requests. An agent pushes its branch
// (the credential helper uses the App token, so the push is already the App
// identity) and then writes a request file here INSTEAD of running `gh pr
// create`. The hive's watcher opens the PR with the App token, so the PR is
// authored by the App bot — never the Copilot login user. This keeps PR
// authorship deterministic without touching Copilot's auth/entitlement.
const PRRequestDir = "/var/run/hive-metrics/pr-requests"

// prRequestDirForTest lets tests point the watcher at a temp dir. Empty means
// use PRRequestDir. Not for production use.
var prRequestDirForTest string

func prRequestDir() string {
	if prRequestDirForTest != "" {
		return prRequestDirForTest
	}
	return PRRequestDir
}

// prRequestPollInterval is how often the watcher scans PRRequestDir. PR opens
// are not latency-critical (the agent has already pushed and moved on), so a
// modest interval keeps the API/log noise low.
var prRequestPollInterval = 10 * time.Second

// PRRequest is the JSON an agent writes to PRRequestDir to ask the hive to open
// a PR on its behalf. Repo may be "owner/repo" or a bare repo name. Base is
// optional and normally omitted: an empty Base means "resolve the target
// repository's default branch" (CreatePR does this from the repo's own
// metadata, and FAILS THE REQUEST rather than guessing "main" if it can't) —
// set it only to target a non-default branch on purpose
// (kubestellar/hive#4928).
type PRRequest struct {
	Repo  string `json:"repo"`
	Head  string `json:"head"`
	Base  string `json:"base,omitempty"`
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Agent string `json:"agent,omitempty"`
	// IssueN declares the originating issue(s) this PR is for (hive-open-pr
	// --issues). When set, the watcher verifies the body actually references
	// each one (Fixes #N / Refs #N) and rejects the request otherwise — a
	// body that lost its issue line is lost content (see validatePRRequestBody).
	IssueN []int `json:"issues,omitempty"`
	// RunKey and PlanRef are long-running run trailers appended to implementation PR bodies.
	RunKey  string `json:"run_key,omitempty"`
	PlanRef string `json:"plan_ref,omitempty"`
	// Handoff is an optional compact summary of the reasoning behind the PR
	// (why, approach, rejected alternatives, repro, files touched). It is not
	// published anywhere: the PR follow-up feature (hivecommons/hive#9583)
	// keeps it beside the PR's session pointer and hands it to the fresh
	// session that picks up a follow-up once the authoring conversation is
	// gone. When absent, the hive extracts the same fields from the body's
	// section headings instead.
	Handoff *PRHandoff `json:"handoff,omitempty"`
}

// PRHandoff is the structured reasoning an agent may attach to a PR request.
// Every field is optional free text; consumers bound its size.
type PRHandoff struct {
	Why      string   `json:"why,omitempty"`
	Approach string   `json:"approach,omitempty"`
	Rejected string   `json:"rejected,omitempty"`
	Repro    string   `json:"repro,omitempty"`
	Files    []string `json:"files,omitempty"`
}

// IsZero reports whether h carries no content at all.
func (h *PRHandoff) IsZero() bool {
	if h == nil {
		return true
	}
	return strings.TrimSpace(h.Why) == "" && strings.TrimSpace(h.Approach) == "" &&
		strings.TrimSpace(h.Rejected) == "" && strings.TrimSpace(h.Repro) == "" && len(h.Files) == 0
}

// PRResponse is written back next to a consumed request (as <name>.result.json)
// so the agent — or an operator debugging — can see what happened.
type PRResponse struct {
	OK             bool   `json:"ok"`
	Number         int    `json:"number,omitempty"`
	URL            string `json:"url,omitempty"`
	AlreadyExisted bool   `json:"already_existed,omitempty"`
	// DuplicateTree says the returned PR was reused because it already carries
	// this request's exact content, not because it shares the head branch
	// (#5111). It is the difference between "your retry landed on the PR you
	// already opened" and "this change is already proposed as #N" — the second
	// is the one an agent must act on, by commenting on that PR rather than
	// filing again, so it is reported rather than folded into AlreadyExisted.
	DuplicateTree bool `json:"duplicate_tree,omitempty"`
	// DuplicateReason names why the PR-side guard redirected to an existing PR
	// (closes-issue, overlapping-files, merged-fix); the agent should comment on
	// or rebase onto that PR instead of filing again.
	DuplicateReason string `json:"duplicate_reason,omitempty"`
	// SelfAuthorized reports that the PR was held because its only tracked
	// rationale is an issue the hive filed and no human has acknowledged
	// (#5117). The PR was still opened; it just cannot merge until someone
	// signs off on the direction. Reported to the agent so it can go get that
	// sign-off rather than reading the hold as an unexplained failure.
	//
	// Never set together with DuplicateTree: see the precedence note in
	// handleOnePRRequest. A duplicate request opened no PR, so there is nothing
	// of this request's to have authorised.
	SelfAuthorized bool `json:"self_authorized,omitempty"`
	// ReporterTrustHeld is true when the #9665 reporter-trust gate held the
	// PR: its rationale traces to an issue filed by a reporter this hive does
	// not trust. Applied at every ACMM level, released only by a human.
	ReporterTrustHeld bool `json:"reporter_trust_held,omitempty"`
	// SignedCommit is the oid of the GitHub-signed commit the watcher re-authored
	// the head branch to before opening the PR (github.app_signed_commits). The
	// agent's own commits are no longer on the branch: this one carries their
	// messages. Empty when signing is off or was skipped.
	SignedCommit string `json:"signed_commit,omitempty"`
	// SignedSkipped says why the branch was NOT re-authored although signing is
	// on — a change the mutation cannot express, a branch that moved under us,
	// an API failure. The PR still opened on the agent's own unsigned commits,
	// so a `required_signatures` rule on the base will block it until a human
	// signs it; the reason is reported so the agent can say so rather than
	// reading the block as an unexplained failure.
	SignedSkipped string `json:"signed_skipped,omitempty"`
	Error         string `json:"error,omitempty"`
	At            string `json:"at"`
}

// PRRequestAuthorizer decides whether a PR-open request may proceed. It receives
// the agent NAME claimed in the request and the UID that OWNS the request file
// (from the file's stat), and returns nil to authorize or an error explaining
// the denial. This is where the two policy checks live, implemented by the
// caller (which has the manager + uid-map):
//
//  1. Forge-resistance: the fileUID must map to the claimed agent (an agent can
//     only speak for ITSELF — one agent, or any non-agent process, cannot drop a
//     request "as" another agent). The per-agent PR-request subdir is UID-owned,
//     so this is the same UID trust anchor the git credential helper uses.
//  2. ACMM write-gate: the agent must be push-capable at the hive's current ACMM
//     level (the same CanPush()/mode check that governs `gh pr create` today) —
//     an advisory-only agent must NOT be able to open a PR via this path.
//
// A nil authorizer DENIES everything (fail closed) — the watcher never opens a
// PR without an authorizer, so a wiring mistake cannot silently bypass policy.
type PRRequestAuthorizer func(agent string, fileUID int) error

// StartPRRequestWatcher runs a loop that opens PRs for request files dropped in
// PRRequestDir. It returns immediately; the loop runs until ctx is cancelled.
// A nil client (no GitHub creds) makes this a no-op: requests accumulate rather
// than being silently dropped, so the feature degrades to "nothing opens" not
// "opened as the wrong identity".
//
// authz enforces the per-agent ACMM write-gate + forge-resistance (see
// PRRequestAuthorizer). A nil authz fails closed (denies every request) — the
// watcher must never open a PR that hasn't been authorized against the same
// policy as the direct `gh pr create` path.
//
// holdLabel (F6) decides server-side, from the authoring agent and authoritative
// hive config (the ACMM level), whether a freshly-opened PR must carry the
// ready-for-review gate label (the literal "hold" before #18468). It is applied AFTER the PR is created, on the path that
// actually runs — unlike the gh-wrapper.sh tail, which was dead code (it sat
// after `exec hive-open-pr`), so hold-gated PRs were being opened unlabeled. A
// nil holdLabel means "never hold".
//
// nowFn is injectable for tests; pass nil for time.Now.
//
// The returned channel closes when the watcher goroutine has exited (or
// immediately when it never starts), so callers — tests above all — can JOIN
// the loop after cancelling instead of sleeping and hoping: an unjoined
// watcher outliving its test races the test's global-seam restores.
// PROpenedHook is notified when the watcher opens a NEW PR for an agent.
type PROpenedHook func(agent, repo string, number int, url string)
type PRRepoPolicyGate func(agent, repo string) error

// PROpenedDetail is everything the watcher knows about a PR it just opened
// for an agent: the PROpenedHook arguments plus the body it published and the
// request's optional handoff summary.
type PROpenedDetail struct {
	Agent   string
	Repo    string
	Number  int
	URL     string
	Title   string
	Body    string
	Handoff *PRHandoff
	// Author is the login GitHub recorded as the PR's opener and Head is the
	// branch it was opened from, so the duplicate-PR claim ledger can record
	// the PR's claims the moment it exists (hivecommons/hive#14472) instead
	// of waiting for the next scan.
	Author string
	Head   string
	// Issues are the issue numbers the request named (Fixes/Closes), so the
	// lifecycle timeline can mark pr_opened on each issue's journey.
	Issues []int
}

// PROpenedDetailHook is notified, like PROpenedHook, when the watcher opens a
// NEW PR for an agent, with the full PROpenedDetail.
type PROpenedDetailHook func(PROpenedDetail)

// SetPROpenedDetailHook installs (or with nil, removes) the detail hook. Safe
// to call before or after the watcher starts.
func (c *Client) SetPROpenedDetailHook(fn PROpenedDetailHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.prOpenedDetailHook.Store(nil)
		return
	}
	c.prOpenedDetailHook.Store(&fn)
}

// SetPROpenedHook installs (or with nil, removes) the PR-opened hook. Safe
// to call before or after the watcher starts.
func (c *Client) SetPROpenedHook(fn PROpenedHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.prOpenedHook.Store(nil)
		return
	}
	c.prOpenedHook.Store(&fn)
}

func (c *Client) SetPRRepoPolicyGate(fn PRRepoPolicyGate) {
	if c == nil {
		return
	}
	if fn == nil {
		c.prRepoPolicyGate.Store(nil)
		return
	}
	c.prRepoPolicyGate.Store(&fn)
}

// CheckPRRepoPolicy runs the installed PR repo policy gate (the per-repo
// effective-ACMM check on whether agent may open a PR on repo) and returns its
// refusal. It is the exact check the pr-request watcher applies before opening
// anything; exported so the wiring that installs the gate can prove a client
// (including one rebuilt after an App credential change, #9614) enforces it.
// Returns nil when no gate is installed or the client is nil.
func (c *Client) CheckPRRepoPolicy(agent, repo string) error {
	if c == nil {
		return nil
	}
	if gate := c.prRepoPolicyGate.Load(); gate != nil && *gate != nil {
		return (*gate)(agent, repo)
	}
	return nil
}

func (c *Client) StartPRRequestWatcher(ctx context.Context, authz PRRequestAuthorizer, holdLabel func(agent, repo string) bool, nowFn func() time.Time) <-chan struct{} {
	done := make(chan struct{})
	if c == nil {
		close(done)
		return done
	}
	c.prAuthz = authz
	c.prHoldLabel = holdLabel
	if nowFn == nil {
		nowFn = time.Now
	}
	// Shared with PrepareRequestDirs, which creates this queue unconditionally
	// at boot so requests can accumulate even before a watcher runs.
	dir := prRequestDir()
	if !ensureRequestDir(c.logger, "pr", dir) {
		close(done)
		return done
	}
	// Capture the poll interval BEFORE spawning: the goroutine's first read of
	// the package-level interval races with a test's fastTick cleanup restoring
	// it (the race detector flagged exactly that on v4 CI). Reading it here is
	// sequenced with the caller, and the loop only ever needed it once anyway.
	interval := prRequestPollInterval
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
				c.processPRRequestsInDir(WithRESTCaller(ctx, "hive:pr_request_watcher"), nowFn, dir)
				// Same goroutine as the open path, so the two never rewrite
				// one branch concurrently (#9364). Throttled internally and
				// a no-op unless github.app_signed_commits is on.
				c.maybeReconcileSignedCommits(ctx, nowFn())
			}
		}
	}()
	c.logger.Info("pr-request watcher started", slog.String("dir", dir))
	return done
}

// processPRRequests handles one scan of the request dir. Exported-in-spirit for
// tests via ProcessPRRequestsOnce.
func (c *Client) processPRRequests(ctx context.Context, nowFn func() time.Time) {
	c.processPRRequestsInDir(ctx, nowFn, prRequestDir())
}

func (c *Client) processPRRequestsInDir(ctx context.Context, nowFn func() time.Time, dir string) {
	SweepSettledRequestFiles(c.logger, dir, SettledRequestTTL, nowFn())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		// Only consume request files; skip our own .result.json outputs.
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".result.json") {
			continue
		}
		path := filepath.Join(dir, name)
		c.handleOnePRRequest(ctx, path, nowFn)
	}
}

// ProcessPRRequestsOnce runs a single scan+process pass. Test/CLI entry point.
func (c *Client) ProcessPRRequestsOnce(ctx context.Context) {
	if c == nil {
		return
	}
	c.processPRRequests(ctx, time.Now)
}

// ProcessPRRequestDirOnce runs one watcher pass over dir with authz as the
// request authorizer and nowFn as the clock — a StartPRRequestWatcher tick
// without the ticker. Test entry point for packages that drive the watcher
// end to end against their own clocks (pkg/dashboard's claimed-target
// regression, hivecommons/hive#17302). A nil nowFn is time.Now.
func (c *Client) ProcessPRRequestDirOnce(ctx context.Context, dir string, authz PRRequestAuthorizer, nowFn func() time.Time) {
	if c == nil {
		return
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	c.prAuthz = authz
	c.processPRRequestsInDir(ctx, nowFn, dir)
}

func (c *Client) handleOnePRRequest(ctx context.Context, path string, nowFn func() time.Time) {
	if !c.prRetries.allows(path, nowFn()) {
		return
	}
	data, fi, err := readUntrustedFile(path, requestMaxBytes)
	if err != nil {
		if errors.Is(err, errDropBoxFileRejected) {
			// A FIFO, symlink, or oversize drop can never become a valid
			// request; move it aside so it stops being scanned every tick.
			_ = os.Rename(path, path+".rejected")
			c.logger.Warn("pr-request watcher: REJECTED (unsafe file)",
				slog.String("path", path), slog.String("reason", err.Error()))
		}
		return // vanished between ReadDir and here — fine
	}
	var req PRRequest
	if err := json.Unmarshal(data, &req); err != nil {
		// A torn read is not a malformed request: leave it for the next tick
		// rather than destroying it. See quarantinable.
		if !quarantinable(path, nowFn()) {
			return
		}
		// A malformed request can never succeed; move it aside so it stops being
		// retried every tick, and leave a result explaining why.
		c.writePRResult(path, PRResponse{OK: false, Error: "invalid JSON: " + err.Error(), At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".bad")
		c.prRetries.clear(path)
		c.logger.Warn("pr-request watcher: bad request file quarantined",
			slog.String("path", path), slog.String("error", err.Error()))
		return
	}

	// AUTHORIZE before opening — the watcher must enforce the SAME policy as the
	// direct `gh pr create` path: the request's agent must own the file (an agent
	// can only speak for itself) AND be push-capable at the hive's ACMM level.
	// The owning UID comes from the inode the bytes were read from (fi above),
	// which the requester cannot forge without actually running as that UID. A
	// nil authorizer fails closed.
	fileUID := fileOwnerUID(fi)
	if c.prAuthz == nil {
		c.denyPRRequest(path, req, "no authorizer configured (fail closed)", nowFn)
		return
	}
	if err := c.prAuthz(req.Agent, fileUID); err != nil {
		c.denyPRRequest(path, req, err.Error(), nowFn)
		return
	}
	if err := c.CheckPRRepoPolicy(req.Agent, req.Repo); err != nil {
		c.denyPRRequest(path, req, err.Error(), nowFn)
		return
	}
	// Lane write allowlist (#9587). After the authorizer, which is what makes
	// req.Agent trustworthy; before any GitHub call. Audited as a refusal.
	if reason, refused := c.refuseWrite(req.Agent, WriteOpOpenPR, req.Repo, 0); refused {
		c.denyPRRequest(path, req, reason, nowFn)
		return
	}

	// Per-repo pause (#6203). Checked here, immediately after authorization and
	// before any GitHub call, because this relay is the ONLY way an agent can
	// open a PR: the proxy hard-denies direct POST /pulls for every mode, and
	// the hive's own fulfilment does not traverse the proxy. Without this gate
	// a paused repo still received agent PRs. It runs ahead of the claim and
	// content gates below so a request against a quiet repo is told the repo is
	// paused rather than being sent away to fix a request the hive would refuse
	// anyway — and so a paused repo spends no API quota on validation.
	if c.RepoIsPaused(req.Repo) {
		c.rejectPRRequest(path, req, "repo-pause", RepoPausedReason(req.Repo), nowFn)
		return
	}

	// Per-repo agent scope (#6204). Checked here before any GitHub call, because
	// this relay is the ONLY way an agent can open a PR: the proxy hard-denies
	// direct POST /pulls for every mode, and the hive's own fulfilment does not
	// traverse the proxy. Without this gate a specialist could open PRs on
	// repositories it was never defined for.
	if !c.AgentServesRepo(req.Agent, req.Repo) {
		c.rejectPRRequest(path, req, "repo-scope", AgentRepoScopeReason(req.Agent, req.Repo), nowFn)
		return
	}

	// Per-repo open-PRs mode (repo_policies[].open_prs). Same reasoning as
	// the two gates above: this relay is the only way an agent opens a PR,
	// so the mode is enforced here, before any GitHub call. For
	// workflow_only the gate checks the hive's own hand-off record for this
	// agent and repo (and the issues the request names), never PR text.
	if reason, refused := c.refuseOpenPRs(req.Agent, req.Repo, req.IssueN, "relay"); refused {
		c.rejectPRRequest(path, req, GateOpenPRs, reason, nowFn)
		return
	}

	// A head that can never be a branch (the literal HEAD of a detached
	// checkout, an empty or malformed name) is refused before any GitHub call:
	// no retry can fix it and every later gate would judge the wrong ref.
	if reason := invalidHeadReason(req.Head); reason != "" {
		c.rejectInvalidHead(path, req, (&errInvalidHead{head: req.Head, reason: reason}).Error(), nowFn)
		return
	}

	// Red-main circuit breaker (#13630): while a required check has been red
	// on the repo's default branch past its threshold, a new PR would be red
	// too, so only a PR that fixes main opens. Existing PRs never come
	// through here and issue filing is a separate relay; both keep going.
	if reason := c.redMainPRRequestRefusal(ctx, req, nowFn()); reason != "" {
		c.rejectPRRequest(path, req, "red-main", reason, nowFn)
		return
	}

	// Open-held-PR cap (#13645): once the repo holds max_open_held_prs open
	// hive PRs that still wait on a human, a new one only lengthens the
	// queue. Existing PRs never come through here and issue filing is a
	// separate relay; both keep going.
	if reason := c.openHeldPRCapRefusal(req.Repo); reason != "" {
		c.rejectPRRequest(path, req, "capacity", reason, nowFn)
		return
	}

	// Cheap local body checks first — before anything that spends API quota.
	// An empty body, or a body missing the reference to its declared
	// originating issue, is lost content (the observed failure: hive-open-pr
	// dropping --body-file shipped PRs whose whole body was the attribution
	// footer). Fail the request loudly rather than opening a content-less PR.
	if reason := c.validatePRRequestBody(req); reason != "" {
		c.rejectPRRequest(path, req, "body", reason, nowFn)
		return
	}
	// #17298: a closing reference to an issue another principal has claimed,
	// or covered with an open PR, is refused before the request books a start
	// on anything — epic-driven work never claims its target, so this is the
	// first point it is checked. A failed lookup fails closed (retried).
	refused, err := c.validatePRRequestTargets(ctx, req, nowFn())
	if err != nil {
		if reason, policy := prRequestPolicyReason(err); policy {
			for _, r := range refused {
				if !strings.EqualFold(r.Repo, req.Repo) && !c.AgentServesRepo(req.Agent, r.Repo) {
					continue
				}
				c.noticePRRequestTargetRefusal(ctx, prRequestTargetActionOpenPR, r)
			}
			c.rejectPRRequest(path, req, "claim", reason, nowFn)
			return
		}
		c.failPRRequest(path, req, err, nowFn)
		return
	}
	owner, name := c.prRequestRepo(req.Repo)
	target, filer, err := PRFiledForHelpTarget(ctx, c.client, owner+"/"+name, req.Title+"\n"+req.Body, func() string { return req.Agent }, c.filedForHelpReleased(nowFn()), req.IssueN...)
	if err != nil {
		c.failPRRequest(path, req, err, nowFn)
		return
	}
	if filer != "" {
		_, after := c.filedForHelpRelease()
		c.rejectPRRequest(path, req, "claim", target+": "+FiledForHelpRefusal(filer, req.Agent, false, after, time.Time{}, time.Time{}), nowFn)
		return
	}
	// #26434: the same refusal when the PR names no such issue but changes
	// a file that one of this lane's filed-for-help issues cites while someone
	// else holds that issue.
	if heldTarget, heldFiler, heldFile := c.prRequestHeldOverlap(ctx, owner, name, req, c.filedForHelpReleased(nowFn())); heldFiler != "" {
		_, after := c.filedForHelpRelease()
		c.rejectPRRequest(path, req, "claim", heldTarget+": "+FiledForHelpRefusal(heldFiler, req.Agent, false, after, time.Time{}, time.Time{})+". This pull request changes "+heldFile+", which that issue cites, and someone else holds the issue now, so the fix is theirs to deliver", nowFn)
		return
	}
	// #10527: an authorized PR request naming an issue is the agent's start
	// signal on it, whether or not the claim gates below let the PR open.
	for _, n := range req.IssueN {
		c.notifyAgentStart(req.Agent, req.Repo, n, AgentStartSignalPRRequest)
	}

	// Validate claims while the request is still at the server-side choke point.
	// Agents cannot bypass this by invoking a different CLI: direct POST /pulls
	// is denied by the proxy, and every supported path arrives here.
	title, body, err := c.validatePRRequestClaims(ctx, req)
	if err != nil {
		if reason, policy := prRequestPolicyReason(err); policy {
			c.rejectPRRequest(path, req, "claim", reason, nowFn)
			return
		}
		c.failPRRequest(path, req, err, nowFn)
		return
	}

	// Scan the candidate diff at the same choke point (#5114). The gate above
	// checks what the request SAYS; this one checks what the branch would
	// PUBLISH — agent and run metadata committed into files, which no change to
	// the request can make safe. Both run because a request can be honest about
	// a branch that is still unpublishable.
	if err := c.validatePRRequestContent(ctx, req); err != nil {
		var sameBranch *prSameBranchError
		if errors.As(err, &sameBranch) {
			c.rejectPRRequest(path, req, "head", sameBranch.Error(), nowFn)
			return
		}
		if reason, policy := prContentMetadataReason(err); policy {
			c.rejectPRRequest(path, req, "content", reason, nowFn)
			return
		}
		// A head cut from the wrong branch (hivecommons/hive#6807) is as
		// permanent as leaked metadata: retrying the same request can never
		// shrink the divergence — only re-cutting the branch can.
		if reason, policy := prBaseDriftReason(err); policy {
			c.rejectPRRequest(path, req, "base-drift", reason, nowFn)
			return
		}
		c.failPRRequest(path, req, err, nowFn)
		return
	}

	// Public outreach prose speaks for the project, so it gets a second gate at
	// the same choke point (#5115). The check above is about the request being
	// accurate; this one is about the project being able to stand behind what
	// the PR would publish — an unsupported capability claim with no evidence
	// record, or regulatory language.
	if reason, err := c.validateOutreachPRRequest(ctx, req); err != nil {
		c.failPRRequest(path, req, err, nowFn)
		return
	} else if reason != "" {
		c.rejectPRRequest(path, req, "outreach", reason, nowFn)
		return
	}

	// A base that is the head of a person's PR (#20634): a stacked PR merged
	// into it would ship the lane's work under the person's name when their
	// PR is squash-merged. Before the signed-commit rewrite and CreatePR, so
	// a refused request writes nothing. A failed lookup is retried.
	if reason, err := c.personPRBaseRefusal(ctx, req); err != nil {
		c.failPRRequest(path, req, err, nowFn)
		return
	} else if reason != "" {
		c.rejectPRRequest(path, req, GatePersonPRBase, reason, nowFn)
		return
	}

	// Enforce the PR-title convention in code instead of relying on prompt prose:
	// hivecommons/hive#7159 told agents that [<lane>] is not used for PRs, but
	// custom prompt overrides and model behavior still produced prefixed titles.
	// Moving a Conventional Commits-safe lane prefix here keeps issue-title
	// routing untouched while making every hive-open-pr request pass through the
	// same deterministic server-side choke point before GitHub sees it.
	// An emoji-convention title also loses its issue tags here, because the
	// hive's own PR Issue gate fails any "#123" in it (hivecommons/hive#26247).
	title = StripPRTitleIssueTags(NormalizePRTitleEmoji(NormalizePRTitle(title)))

	// Invocation-attribution trail (attribution.go): resolve what the hive
	// invoked for this agent, append the visible trailer to the PR body when
	// the toggle is on, and — below, on success — record the audit entry
	// unconditionally. This choke point covers every agent regardless of CLI,
	// because the proxy hard-denies direct POST /pulls.
	meta := c.attributionMeta(req.Agent)
	meta.RequestedBy = c.resolveRequestedBy(ctx, req.Repo, title, body, req.IssueN)
	body = AppendRunTrailers(body, req.RunKey, req.PlanRef)
	body = c.relayBody(req.Agent, body)
	if c.attributionTrailerOn() {
		body = AppendTrailer(body, meta)
	}

	// Per-repo path ignore list (#21574): refuse a PR whose every changed
	// path is out of scope. Checked before the signed-commit rewrite and
	// CreatePR because both are writes; an all-ignored change should create
	// nothing. A PR that also touches an in-scope path is left alone, so this
	// never changes the agent's claim or merge eligibility for real work. An
	// unreadable diff is not a refusal.
	if reason := c.PRPathIgnoreRefusal(ctx, req.Repo, req.Base, req.Head); reason != "" {
		c.rejectPRRequest(path, req, GatePathIgnore, reason, nowFn)
		return
	}

	// Signed commits (github.app_signed_commits): re-author the head branch
	// through createCommitOnBranch so the PR's commit is GitHub-signed and
	// authored by the App bot. After every gate above — they judged the branch
	// the agent pushed, and the rewrite changes nothing they judged (same tree,
	// same messages) — and before CreatePR, so the PR is born on the signed
	// commit. Never blocks the PR: a change the mutation cannot express, or an
	// API failure, falls back to the agent's own push with the reason reported.
	var signed signedCommitResult
	if c.prSignedCommits != nil && c.prSignedCommits() {
		signed = c.reauthorBranchSigned(ctx, req)
		if signed.Skipped != "" {
			c.logger.Warn("pr-request watcher: could not re-author the branch as a GitHub-signed commit; opening the PR on the agent's own commits",
				slog.String("repo", req.Repo), slog.String("head", req.Head),
				slog.String("agent", req.Agent), slog.String("reason", signed.Skipped))
		} else {
			c.logger.Info("pr-request watcher: head branch re-authored as one GitHub-signed commit by the App bot",
				slog.String("repo", req.Repo), slog.String("head", req.Head),
				slog.String("commit", signed.OID), slog.Int("replaced_commits", signed.Replaced),
				slog.String("agent", req.Agent))
		}
	}

	// Pipeline note (hivecommons/hive#23629 follow-up): a consolidation PR
	// carries the decomposer/consolidator trail visibly, from the same credit
	// marker and Fixes lines its body already holds. An ordinary PR body is
	// returned unchanged.
	body = WithPipelineNote(body)
	// Draft-first (hivecommons/hive#22937): on an opted-in repo the PR is
	// born a draft with the marker the ready sweep keys on. Off, this is
	// CreatePR with the body unchanged.
	create, body := c.draftFirstCreate(req.Repo, body)
	res, err := create(ctx, req.Repo, req.Head, req.Base, title, body)
	resp := PRResponse{
		At:            nowFn().UTC().Format(time.RFC3339),
		SignedCommit:  signed.OID,
		SignedSkipped: signed.Skipped,
	}
	if err != nil {
		c.failPRRequest(path, req, err, nowFn)
		return
	}
	// Session taint (#18987), observe only. Recorded once per PR this request
	// opened, after every gate; a reused or duplicate PR is not a new write.
	// The enforcement phases move this check before the write.
	if !res.AlreadyExisted && !res.IsDuplicate() {
		c.observeSessionTaint(ctx, req.Agent, sessiontaint.SinkRelayPR, req.Repo)
	}
	// Actor trail (hivecommons/hive#22377 follow-up): a PR carrying the
	// consolidator credit records the consolidate and carried stages on every
	// child it names, on the same ledger record the claim gate writes.
	c.recordConsolidationTrail(req.Repo, req.IssueN, body, res.Number, nowFn())
	resp.OK = true
	resp.Number = res.Number
	resp.URL = res.URL
	resp.AlreadyExisted = res.AlreadyExisted
	resp.DuplicateTree = res.DuplicateTree
	resp.DuplicateReason = res.DuplicateReason

	// F6: apply the ACMM gate label (ready-for-review; "hold" before #18468) server-side, from authoritative config, on
	// the path that actually runs. At hold-gated levels (L3/L4/L5) every
	// agent-opened PR must be human-approved before merge; the label is what the
	// merge gate keys on. The old gh-wrapper.sh `args+=("--label" "hold")` was
	// unreachable (it followed `exec hive-open-pr`), so those PRs were opened
	// unlabeled and the gate was inert. AddLabels is additive + idempotent, so it
	// is safe to (re)apply even when we reused an already-open PR.
	//
	// #5117 adds a second, level-independent reason to hold: the PR's only
	// tracked rationale is an issue the hive filed that nobody has acknowledged.
	// It is evaluated only when the level is NOT already holding — at a
	// hold-gated level every PR already waits for the human checkpoint this gate
	// exists to create, so asking GitHub about the issue would buy nothing.
	//
	// PRECEDENCE, #5111 over #5117 (and over the level gate). The other two ask
	// "may this agent's change proceed to merge?", which is a property of the PR
	// THIS REQUEST CREATED. DuplicateTree says this request created nothing: res
	// names a PR that already existed, and it may belong to another agent or to
	// a human. Labelling or commenting there acts on somebody else's PR, and a
	// "hold" stamped on it blocks a merge that has nothing to do with this
	// request. So the duplicate path takes neither hold reason.
	//
	// No governance is skipped by that ordering. The PR being pointed at went
	// through the self-authorisation gate when IT was opened through this same
	// path; and where it is a human's PR, hive has no standing to gate it at
	// all. Evaluating the gate here would additionally spend GitHub calls to
	// compute a hold that must not be applied.
	holdByLevel := c.prHoldLabel != nil && c.prHoldLabel(req.Agent, req.Repo)
	var selfAuth SelfAuthorization
	if !res.IsDuplicate() && !holdByLevel {
		if !c.selfAuthorizationHoldActive(req.Repo) {
			c.logSelfAuthorizationDisabledOnce(req.Repo, res.Number)
		} else {
			selfAuth = c.EvaluateSelfAuthorization(ctx, req.Repo, title, body, req.IssueN)
			resp.SelfAuthorized = selfAuth.Held
		}
	}
	// #9665 adds a third, level-independent reason to hold: the rationale
	// traces to an issue filed by a reporter this hive does not trust. Unlike
	// #5117 it IS evaluated at hold-gated levels too, because its notice is
	// what stops the level-hold release from lifting the label on promotion
	// to L6 — the whole point is that a stranger's request waits for a human
	// at every level. Same duplicate-tree precedence as the other two.
	//
	// The PR the watcher opened is the hive's own, so with the App login
	// known the gate skips it outright (hivecommons/hive#15020); the author
	// GitHub recorded is passed so a PAT-backed hive whose login is not in
	// the hive identity is still judged by what the gate can see.
	var reporter ReporterTrust
	if !res.IsDuplicate() && c.reporterTrustHoldActive(req.Repo) {
		prAuthor := strings.TrimSpace(res.Author)
		if prAuthor == "" {
			prAuthor = strings.TrimSpace(c.appBotLogin)
		}
		reporter = c.EvaluateReporterTrust(ctx, req.Repo, title, body, req.IssueN, prAuthor)
		resp.ReporterTrustHeld = reporter.Held
	}
	if !res.IsDuplicate() && (holdByLevel || selfAuth.Held || reporter.Held) {
		// The hive never applies `hold` itself (hivecommons/hive#18468): a
		// person's `hold` means hands-off, and the hive's own gates say who
		// acts next. The level gate's PR is done and waits for review; the
		// #5117 and #9665 gates wait for a human decision. Both labels block
		// merges exactly like `hold`.
		holdLabels := []string{ReadyForReviewLabelName()}
		if selfAuth.Held {
			holdLabels = []string{DecisionNeededLabelName()}
		}
		if reporter.Held {
			// A reporter-trust hold is a human-only decision at every level, so
			// it raises needs-human with the gate label (hivecommons/hive#10773).
			holdLabels = reporterTrustHoldLabels()
			reporter.OwnsNeedsHuman = !res.AlreadyExisted
		}
		// A label among these that parks the pull request on a person is
		// written only when the one rule admits it (hivecommons/hive#27691).
		// A reporter-trust or self-authorization hold is the
		// outside-contributor ask: the owner admits the person first.
		holdCtx := WithParkIntent(ctx, ParkIntent{
			Producer: "pr-open-hold",
			Facts:    askpolicy.Facts{Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, AuthorHold: selfAuth.Held || reporter.Held},
		})
		if lerr := c.AddLabels(holdCtx, req.Repo, res.Number, holdLabels); lerr != nil {
			// A missing hold label is a policy failure, not a cosmetic one. Keep
			// the request queued: the next bounded retry deduplicates the existing
			// PR and reapplies the label instead of silently declaring success.
			c.logger.Warn("pr-request watcher: PR opened but failed to apply hold label (hold-gated level)",
				slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("error", lerr.Error()))
			c.failPRRequest(path, req, fmt.Errorf("PR #%d opened but required hold label could not be applied: %w", res.Number, lerr), nowFn)
			return
		} else if selfAuth.Held {
			c.logger.Info("pr-request watcher: held PR — its only tracked rationale is an issue the hive filed and nobody acknowledged",
				slog.String("repo", req.Repo), slog.Int("number", res.Number),
				slog.String("rationale_repo", selfAuth.Repo), slog.Int("rationale_issue", selfAuth.Issue),
				slog.String("reason", selfAuth.Reason), slog.String("agent", req.Agent))
		} else if reporter.Held && !holdByLevel {
			c.logger.Info("pr-request watcher: held PR — its rationale traces to an issue from a reporter this hive does not trust",
				slog.String("repo", req.Repo), slog.Int("number", res.Number),
				slog.String("rationale_repo", reporter.Repo), slog.Int("rationale_issue", reporter.Issue),
				slog.String("reporter", reporter.Reporter), slog.String("association", reporter.Association),
				slog.String("needs_human_reason", reporter.NeedsHumanReason()),
				slog.String("agent", req.Agent))
		} else {
			c.logger.Info("pr-request watcher: applied hold label (hold-gated ACMM level)",
				slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("agent", req.Agent))
		}
		// Hive's local record of hold sources: a webhook re-read of the new
		// PR cannot read the level-gate notice below, and with no earlier
		// held row to carry from it listed the hold as `unknown`. Only the
		// gate's own label is recorded; a reporter-trust hold at a gated
		// level wears the decision label instead.
		if holdByLevel && !reporter.Held {
			owner, name := c.splitRepo(req.Repo)
			if err := RecordHoldSource(HoldKindPR, owner+"/"+name, res.Number, HoldSourceLevelGate); err != nil {
				c.logger.Debug("pr-request watcher: level-gate hold source not recorded",
					slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("error", err.Error()))
			}
		}
	}

	// Explain the hold on the PR itself, once, when we opened it. A "hold" with
	// no stated cause reads as a malfunction, and the person who has to clear it
	// needs to know what clears it. For level holds, the marked comment is also
	// the release provenance, so it must land before the request is settled.
	// Self-authorization notices remain best-effort courtesy: the label is the
	// enforcement, and a failed courtesy must not fail the request and send it
	// round the retry loop.
	if holdByLevel && !res.IsDuplicate() {
		if cerr := c.ensureLevelHoldNotice(ctx, req.Repo, res.Number, req.Agent); cerr != nil {
			c.logger.Warn("pr-request watcher: level-held PR but could not post the release marker",
				slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("agent", req.Agent), slog.String("error", cerr.Error()))
			c.failPRRequest(path, req, fmt.Errorf("PR #%d opened but required level-hold marker could not be posted: %w", res.Number, cerr), nowFn)
			return
		}
	} else if selfAuth.Held && !res.AlreadyExisted {
		if cerr := c.CreateIssueComment(ctx, req.Repo, res.Number, selfAuthorizationNotice(selfAuth)); cerr != nil {
			c.logger.Warn("pr-request watcher: held PR but could not post the explanation",
				slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("error", cerr.Error()))
		}
	}
	// The reporter-trust notice is posted whenever that gate held, even
	// alongside a level notice: it is the release provenance that tells the
	// L6 promotion path this hold is a human's to lift, so a level hold that
	// also carried a reporter-trust reason must not shed the label on
	// promotion. Best-effort like the #5117 notice — the label is the
	// enforcement, and the release path re-evaluates and re-posts if needed.
	if reporter.Held && !res.IsDuplicate() {
		c.recordReporterTrustEscalation(req.Repo, res.Number, reporter.escalationReason())
	}
	if reporter.Held && !res.IsDuplicate() && !res.AlreadyExisted {
		if cerr := c.CreateIssueComment(ctx, req.Repo, res.Number, reporterTrustNotice(reporter)); cerr != nil {
			c.logger.Warn("pr-request watcher: reporter-trust-held PR but could not post the explanation",
				slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("error", cerr.Error()))
		}
	}

	// Audit the creation UNCONDITIONALLY (not gated by the trailer toggle) —
	// this is the durable answer to "which backend/model produced this PR?".
	// A reused PR is recorded too (reused=true): the watcher may be
	// re-processing a request that partially succeeded, and the invocation
	// that produced the branch is the same.
	if hook := c.prOpenedHook.Load(); hook != nil && *hook != nil && !res.AlreadyExisted {
		// Progress surfaces (the Linear session emitter) learn about the PR
		// here, on the path that actually opened it. Own goroutine: an HTTP
		// post to a tracker must never delay consuming the request file.
		go (*hook)(req.Agent, req.Repo, res.Number, res.URL)
	}
	if hook := c.prOpenedDetailHook.Load(); hook != nil && *hook != nil && !res.AlreadyExisted {
		go (*hook)(PROpenedDetail{Agent: req.Agent, Repo: req.Repo, Number: res.Number, URL: res.URL, Title: title, Body: body, Handoff: req.Handoff, Author: res.Author, Head: req.Head, Issues: append([]int(nil), req.IssueN...)})
	}
	// The PR supersedes the pr-in-progress start mark on the issues it
	// names — the request's declared issues and every same-repo issue the
	// body closes: they move to stage/040-covered-by-pr, where the stage
	// reconciler keeps them while the PR is open (the PR's own stage is
	// narrated in the issue's stage reason, never written as its label).
	covered, partial := c.prCoveredIssues(req.Repo, body, req.IssueN)
	if res.DuplicateReason == DuplicateReasonOverlappingFiles {
		// The guard pointed at a PR that shares files with this request, not
		// issues: it does not cover them, so they are not staged under it
		// (projectbluefin/server#638 sat at 040 under an unrelated digest
		// bump until the reconciler noticed). The issues are told instead
		// and the refusal is logged at WARN, because the agent's own
		// hive-open-pr call returned before this ran and never sees it.
		// The WARN message is listed verbatim in
		// fleetreport.IsBenignMessage (hivecommons/hive#24331): it is the
		// guard coordinating agents, not a runtime defect, so it stays in
		// local logs. Keep the two strings in sync.
		blocked := append(append([]int(nil), covered...), partial...)
		c.logger.Warn("pr-request watcher: no PR opened - another hive agent's open PR edits an overlapping set of files; the branch stays on the remote",
			slog.String("repo", req.Repo), slog.String("head", req.Head), slog.String("agent", req.Agent),
			slog.Int("blocking_pr", res.Number), slog.Any("issues", blocked))
		if hook := c.prBlockedHook.Load(); hook != nil && *hook != nil {
			(*hook)(req.Agent, req.Repo, res.Number, blocked)
		}
		c.noteDuplicateGuardOnIssues(ctx, req, res.Number, blocked)
	} else {
		c.clearInProgressForPR(ctx, req.Repo, res.Number, covered)
		c.addressInProgressForPR(ctx, req.Repo, res.Number, partial)
	}
	c.recordWriteAudit(AuditActionAgentPRCreated, meta,
		WriteTarget{Repo: req.Repo, Number: res.Number},
		"author", res.Author,
		"url", res.URL,
		"reused", strconv.FormatBool(res.AlreadyExisted),
		"self_authorized", strconv.FormatBool(selfAuth.Held),
		"reporter_trust_held", strconv.FormatBool(reporter.Held),
		"reporter_login", reporter.Reporter,
		"reporter_association", reporter.Association,
		"needs_human_reason", reporter.NeedsHumanReason(),
		"duplicate_tree", strconv.FormatBool(res.DuplicateTree),
		"duplicate_reason", res.DuplicateReason)
	if !res.IsDuplicate() && !res.AlreadyExisted && (holdByLevel || selfAuth.Held || reporter.Held) {
		c.noteOpenHeldPROpened(req.Repo)
	}
	c.writePRResult(path, resp)
	// Success (or reuse of an existing PR) — consume the request so it isn't
	// reprocessed. A request that had failed before succeeding is the retry
	// policy working; say so, so the ERROR that opened the story has a
	// matching close in the same log.
	if failed := c.prRetries.attempts(path); failed > 0 {
		c.logger.Info("pr-request watcher: request succeeded on retry",
			slog.String("repo", req.Repo), slog.String("head", req.Head),
			slog.Int("failed_attempts", failed), slog.Int("number", res.Number))
	}
	_ = os.Remove(path)
	c.prRetries.clear(path)
	if res.IsDuplicate() {
		// Logged on its own line, not folded into the line below: this is the
		// outcome the issue asked to be able to count ("a queue that looks like
		// five problems when it is one"), and it should be findable without
		// parsing a boolean out of a success message.
		c.logger.Info("pr-request watcher: request carried content an open PR already proposes; reused it instead of opening a duplicate",
			slog.String("repo", req.Repo), slog.String("head", req.Head),
			slog.Int("number", res.Number), slog.String("agent", req.Agent))
	}
	c.logger.Info("pr-request watcher: PR opened by App bot",
		slog.String("repo", req.Repo), slog.String("head", req.Head),
		slog.Int("number", res.Number), slog.Bool("reused", res.AlreadyExisted),
		slog.Bool("duplicate_tree", res.DuplicateTree),
		slog.String("agent", req.Agent))
}

// failPRRequest records a transient validation or PR-creation failure. The
// request remains queued and is retried with the same bounded backoff used for
// all other forge failures.
//
// A missing base branch is not transient: no retry or push can create it, so
// it is rejected here whichever gate hit it. The title-artifact gate compares
// against the base before the content gate does, and a request with a wrong
// base reached the retry loop through it (hivecommons/hive#22746).
func (c *Client) failPRRequest(path string, req PRRequest, err error, nowFn func() time.Time) {
	if reason, missingBase := missingBaseReason(err); missingBase {
		c.rejectPRRequest(path, req, "base", reason, nowFn)
		return
	}
	resp := PRResponse{OK: false, Error: err.Error(), At: nowFn().UTC().Format(time.RFC3339)}
	c.writePRResult(path, resp)

	// #5343: an unpushed head ref is the one failure here whose visible symptom
	// points away from its cause. Log it at ERROR on its own line — this is
	// work an agent already completed and cannot publish, and it is invisible
	// in the fleet view because the agent's session ended healthy.
	//
	// Once per request, not once per retry (#16969): the retry exists so a
	// late push still lands, and re-logging the same request at ERROR every
	// tick turned ONE unpushed branch into a "5 in 10m" fleet report before
	// the branch arrived. Retries stay at INFO (below the fleet feed) so the
	// fleet report fires only when distinct requests fail the same way. The
	// message states what the watcher checked and what it saw — the ref, the
	// repository, and the push relay's own record — not an inferred cause.
	if reason, terminal := invalidHeadFailure(err, c.prRetries.attempts(path)+1); terminal {
		c.rejectInvalidHead(path, req, reason, nowFn)
		return
	}
	reason, missingHead := missingHeadReason(err)
	if missingHead {
		attempt := c.prRetries.attempts(path) + 1
		attrs := []any{
			slog.String("repo", req.Repo), slog.String("head", req.Head),
			slog.String("checked", missingHeadRemoteRef(req.Repo, req.Head)),
			slog.String("push_outcome", pushRelayOutcome(pushBranchRequestDir(), req.Head)),
			slog.Int("attempt", attempt),
			slog.String("agent", req.Agent), slog.String("diagnosis", reason),
		}
		if attempt == 1 {
			c.logger.Error("pr-request watcher: head branch is not on the remote", attrs...)
		} else {
			c.logger.Info("pr-request watcher: head branch still not on the remote, retrying", attrs...)
		}
	}
	var compareNotFound *errCompareNotFound
	ambiguousCompare := errors.As(err, &compareNotFound)
	if ambiguousCompare {
		// Classified failure: first sighting is ERROR (one fleet observation
		// per request), retries stay at INFO, below the fleet feed floor.
		attempt := c.prRetries.attempts(path) + 1
		attrs := []any{
			slog.String("repo", req.Repo), slog.String("head", req.Head),
			slog.Int("attempt", attempt), slog.String("agent", req.Agent),
			slog.String("error", err.Error()),
		}
		if attempt == 1 {
			c.logger.Error("pr-request watcher: compare returned 404 although head and base exist", attrs...)
		} else {
			c.logger.Info("pr-request watcher: compare still returns 404, retrying", attrs...)
		}
	}
	if c.prRetries.noteFailure(path, nowFn()) {
		_ = os.Rename(path, path+".failed")
		c.prRetries.clear(path)
		c.logger.Error("pr-request watcher: request exceeded retry horizon, quarantined",
			slog.String("path", path), slog.String("repo", req.Repo),
			slog.String("head", req.Head), slog.String("error", err.Error()))
		return
	}
	// The specific error above already reports this failure to the fleet.
	// Avoid a second, unclassified report for the same retry.
	if missingHead || ambiguousCompare {
		return
	}
	c.logger.Warn("pr-request watcher: request failed, will retry with backoff",
		slog.String("repo", req.Repo), slog.String("head", req.Head), slog.String("error", err.Error()))
}

// rejectPRRequest records a permanent policy mismatch and quarantines it. A
// changed request or branch is required to make it valid, so retrying the same
// file would only consume API quota and hide the actionable feedback.
//
// More than one gate shares this path, so gate names which one refused.
// Without it a quarantined request says only that something was rejected, and
// the gates have different remedies: correct the request, or change what the
// branch would publish.
func (c *Client) rejectPRRequest(path string, req PRRequest, gate, reason string, nowFn func() time.Time) {
	c.writePRResult(path, PRResponse{OK: false, Error: "PR " + gate + " rejected: " + reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".rejected")
	c.prRetries.clear(path)
	c.logger.Warn("pr-request watcher: REJECTED (policy)",
		slog.String("gate", gate),
		slog.String("agent", req.Agent), slog.String("repo", req.Repo),
		slog.String("head", req.Head), slog.String("reason", reason))
}

// rejectInvalidHead records a head that can never open a PR and quarantines the
// request (.rejected). It is logged at ERROR, once, so the fleet feed and the
// dashboard see it (fleetreport.ClassPRRequestHeadInvalid) instead of a WARN
// that repeats on every backoff.
func (c *Client) rejectInvalidHead(path string, req PRRequest, reason string, nowFn func() time.Time) {
	c.writePRResult(path, PRResponse{OK: false, Error: "PR head rejected: " + reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".rejected")
	c.prRetries.clear(path)
	c.logger.Error("pr-request watcher: head is not a pushable branch, request rejected",
		slog.String("agent", req.Agent), slog.String("repo", req.Repo),
		slog.String("head", req.Head), slog.String("reason", reason))
}

// denyPRRequest records an authorization failure and quarantines the request
// (renamed .denied) so it is not retried forever. A denied request is a policy
// event, not a transient error — retrying can never make an advisory agent
// push-capable or change who owns the file.
func (c *Client) denyPRRequest(path string, req PRRequest, reason string, nowFn func() time.Time) {
	c.writePRResult(path, PRResponse{OK: false, Error: "authorization denied: " + reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".denied")
	c.prRetries.clear(path)
	c.logger.Warn("pr-request watcher: DENIED (policy)",
		slog.String("agent", req.Agent), slog.String("repo", req.Repo),
		slog.String("head", req.Head), slog.String("reason", reason))
}

// statUID returns the UID that owns the request file. On the (Linux) container
// this is a real UID that a forging process cannot fake without running as it.
// data is unused but kept in the signature so a future non-stat proof (e.g. an
// embedded signed token) can slot in without touching call sites. The in-repo
// watchers do not use it: they take the owner from the FileInfo
// readUntrustedFile returns, so a path swapped for a symlink after the read
// cannot change whose request it is; this path stat remains for the exported
// forge-relay helper (RequestFileOwnerUID), whose callers read through their
// own sanctioned helpers.
func statUID(_ []byte, path string) int {
	fi, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return fileOwnerUID(fi)
}

func (c *Client) writePRResult(reqPath string, resp PRResponse) {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	if b, err := json.MarshalIndent(resp, "", "  "); err == nil {
		_ = writeRequestFile(out, b)
	}
}

// WritePRRequest is a helper (used by tests and any in-process caller) to drop a
// well-formed request file into PRRequestDir.
func WritePRRequest(dir string, req PRRequest) (string, error) {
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

func sanitizeAgentName(s string) string {
	if s == "" {
		return "agent"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "agent"
	}
	return b.String()
}
