package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/crux/logscrub"
	"github.com/hivecommons/hive/crux/sessiontaint"
	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/decisionpolicy"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/gfi"
	"github.com/hivecommons/hive/pkg/issueshape"
	"github.com/hivecommons/hive/pkg/prosefilter"
	"github.com/hivecommons/hive/pkg/prstatus"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// IssueRequestDir is where agents drop issue-create and comment requests. An
// agent's `gh issue create` (via the gh wrapper → hive-open-issue) writes a
// request file here INSTEAD of calling the GitHub API from the agent's shell.
// The hive's watcher performs the write with the App installation token —
// server-side, retried, and immune to the agent shell-tool timeouts, GHE
// secondary-rate-limit stalls, and multiline-command mangling that made direct
// `gh issue create` silently lose findings (root-caused live 2026-08-21: the
// sec-check agent's creates timed out mid-flight and the finding survived only
// as a bead).
const IssueRequestDir = "/var/run/hive-metrics/issue-requests"

// claimRollbackTimeout bounds the ownership-label rollback after a failed
// claim stage write. It runs on a context detached from the claim's own,
// which may already have expired (hivecommons/hive#24534).
const claimRollbackTimeout = 15 * time.Second

// issueRequestDirForTest lets tests point the watcher at a temp dir.
var issueRequestDirForTest string

func issueRequestDir() string {
	if issueRequestDirForTest != "" {
		return issueRequestDirForTest
	}
	return IssueRequestDir
}

// issueRequestPollInterval mirrors prRequestPollInterval: issue creation is not
// latency-critical (the agent has already recorded the finding and moved on).
// A var (not const) so tests can drive the real ticker loop quickly.
var issueRequestPollInterval = 10 * time.Second

// issueRetryBase and issueRetryMax bound the per-request retry backoff: a
// persistently failing issue request backs off exponentially so a
// poisoned-but-parseable request cannot hammer the forge every 10 seconds for
// the life of the pod. The PR-open and review watchers apply the same policy
// via the shared retryTracker (request_retry.go).
const (
	issueRetryBase         = 30 * time.Second
	issueRetryMax          = 15 * time.Minute
	issueRetryRateLimitMax = time.Hour
)

// issueRequestMaxAge is the give-up horizon: a request that still has not
// succeeded after this long is quarantined (.failed) with its last error, so
// the queue cannot grow without bound. 24h spans any plausible GHE outage
// while keeping the directory finite.
const issueRequestMaxAge = 24 * time.Hour

// issueRequestMaxIdenticalFailures is the shorter give-up horizon for a
// create ("issue" kind) that keeps failing with the IDENTICAL error string:
// eight consecutive identical failures on the exponential backoff above is
// roughly an hour, after which the same answer is not an outage, it is the
// request. The request is quarantined (.failed) with the path in an ERROR log
// so an operator finds it, instead of running out the 24h horizon.
const issueRequestMaxIdenticalFailures = 8

// issueReconcileMaxAttempts caps how many times one request may fail with the
// mutation journal's needs-reconciliation refusal before it is treated as
// permanent. The create path reconciles the journaled operation against the
// repo's open issues on every attempt (reconcileIssueCreate); three attempts
// that still cannot resolve it mean the lookup itself is failing, and the
// request should be quarantined for an operator rather than retried blind.
const issueReconcileMaxAttempts = 3

// IssueRequest is the JSON an agent writes to IssueRequestDir. Kind selects the
// operation: "issue" (default) creates an issue; "comment" posts a comment on
// an existing issue or PR (Number required); "claim" marks an issue as taken by
// the agent (Number required) — it applies a `hive/claimed-by-<agent>` LABEL
// rather than a GitHub assignee, because the hive authors as an App bot and App
// bots are not valid GitHub assignees (Issues.AddAssignees silently drops them);
// "close" closes an issue only after the reporter-confirmation gate passes or
// OverrideReason records an explicit maintainer override; "label" adds and/or
// removes plain labels on an existing issue or PR (Number required), refusing
// the hive-controlled labels listed in issue_request_label.go;
// "request_review" asks users and/or teams to review an existing PR (Number
// required), validated in issue_request_review.go; "edit_pr" replaces the
// title and/or body of a PR one of this hive's accounts opened (Number
// required), gated in issue_request_edit_pr.go.
type IssueRequest struct {
	Kind   string   `json:"kind,omitempty"` // "issue" (default) | "comment" | "claim" | "close" | "label" | "request_review" | "edit_pr"
	Repo   string   `json:"repo"`
	Title  string   `json:"title,omitempty"` // issue; edit_pr: the new PR title (empty leaves it)
	Body   string   `json:"body,omitempty"`
	Labels []string `json:"labels,omitempty"` // issue: labels to create with; label: labels to add
	Number int      `json:"number,omitempty"` // comment/claim/close/label/request_review/edit_pr: issue/PR number
	Agent  string   `json:"agent,omitempty"`
	// RemoveLabels are the labels a "label" request takes OFF the item. It may
	// be combined with Labels in one request (an add and a remove of the same
	// state change), and is ignored by every other kind.
	RemoveLabels []string `json:"remove_labels,omitempty"` // label only
	// Reviewers and TeamReviewers are the user logins and team slugs a
	// "request_review" request asks to review the PR. At least one is
	// required; both are ignored by every other kind.
	Reviewers     []string `json:"reviewers,omitempty"`      // request_review only
	TeamReviewers []string `json:"team_reviewers,omitempty"` // request_review only
	// OverrideReason is required to deliberately close a human-filed bug-family
	// issue before reporter confirmation (duplicate, not-a-bug, reporter asked).
	OverrideReason string `json:"override_reason,omitempty"` // close only
	StateReason    string `json:"state_reason,omitempty"`    // close only
	// Parent is an optional issue number in the same repo. When set on an
	// "issue" request, the watcher links the newly created issue to it as a
	// GitHub sub-issue (POST .../issues/{parent}/sub_issues) after creating it,
	// so a split-out child shows up on the parent's sub-issue list and
	// progress bar instead of only a "Part of #N" line in the body
	// (hivecommons/hive#9435). A failure to link does not fail the create.
	Parent int `json:"parent,omitempty"` // issue only
	// ParentRepo is the repo Parent lives in when it is not Repo
	// (hivecommons/hive#18680): a tracker in one managed repo whose child's
	// work lives in another. The child is filed in Repo — where its work
	// lives — and linked back in full cross-repo form (`Part of
	// owner/repo#N`, `<!-- hive:parent owner/repo#N -->`, and a native
	// cross-repo sub-issue link). Both repos must be managed by this hive;
	// when Repo is not, the child falls back to ParentRepo, so a child is
	// never filed in an unmanaged repo. Empty means Repo.
	ParentRepo string `json:"parent_repo,omitempty"` // issue only
	// BlockedBy lists issue numbers in the same repo that must close before
	// this one is ready. On an "issue" request the watcher records each as a
	// GitHub "blocked by" dependency of the new issue after creating it
	// (hivecommons/hive#9839), so a split's order lives where enumeration can
	// read it instead of only in prose. On a "comment" request it records
	// them on the existing issue: a park that defers to another issue's
	// decision names it, and the dashboard then counts one owner ask, not
	// two. A failed link does not fail the request; linked and failed
	// blockers are both reported in the result.
	BlockedBy []int `json:"blocked_by,omitempty"` // issue and comment
	// NeedsDecision parks the issue on a maintainer decision
	// (hivecommons/hive#11215). On an "issue" request the watcher adds the
	// hive's configured needs-decision label (hard_suppress_labels.
	// needs_decision) to the create itself, so an issue that asks the
	// maintainer to choose gets the "What to reply" notice and stays out of
	// the actionable queue whatever labels the agent named. On a "comment"
	// request it adds the same label to the existing item before posting the
	// comment, so a diagnosis that ends in an owner-only action reaches the
	// owner's inbox (hivecommons/hive#12329); that park needs the label op
	// in the lane's allowlist as well as comment, and refuses a pull-request
	// target (hivecommons/hive#12334). The label relay still refuses the
	// label itself: this flag is the only way an agent applies it.
	NeedsDecision bool `json:"needs_decision,omitempty"` // issue and comment
	// OwnerStep records a typed proposal; it does not authorize execution.
	OwnerStep *IssueOwnerStep `json:"owner_step,omitempty"` // requires NeedsDecision
	// WithdrawDecision takes back a decision park the requesting agent
	// placed itself (issue_park_withdraw.go): the comment says why, and the
	// watcher lifts the park and removes the "What to reply" notice. Like a
	// park it needs the label op in the lane's allowlist.
	WithdrawDecision bool `json:"withdraw_decision,omitempty"` // comment only
	// NoConsolidateReason is the caller's escape hatch from open-issue
	// consolidation (#14360): when set, the watcher files a new issue instead
	// of folding the request into an existing one, and records the reason.
	NoConsolidateReason string `json:"no_consolidate_reason,omitempty"` // issue only
	// BundleDirective is the decomposer's grouping instruction for the family
	// the new issue joins (issue only, requires Parent): "separate" (or its
	// author-facing synonym "parallel") stamps the separate marker on the
	// root so deliberately parallel children stay one PR each, while
	// "consolidate" - and the default, empty - stamps the consolidator's
	// marker so the family bundles into one work package from the moment the
	// children exist (hivecommons/hive#22364). The stamp never fails the
	// child's create, and a root already carrying a directive is left alone
	// unless the instruction is explicit.
	BundleDirective string `json:"bundle_directive,omitempty"` // issue only, requires parent
	// BlockedOnPR parks the issue on an open PR in the same repo
	// (hivecommons/hive#13093). On a "comment" request the watcher prefixes
	// the note with the blocked-on marker, strips @-mentions so the note
	// never pings the PR's author to do the hive's work, adds the `blocked`
	// label and removes `help wanted`. The blocked sweep lifts the label when
	// the PR merges or closes.
	BlockedOnPR int `json:"blocked_on_pr,omitempty"` // comment only
	// BlockedOnPRRepo names the repository of BlockedOnPR when it is not
	// Repo (`--blocked-on-pr owner/repo#n`); empty means Repo.
	BlockedOnPRRepo string `json:"blocked_on_pr_repo,omitempty"` // comment only
	// NotAgentWork is a scanner triage verdict that the issue is not agent
	// work (hivecommons/hive#18675): "not-a-defect", "needs-human" or
	// "needs-environment". On a "comment" request on an issue the watcher
	// posts the note once with the not-agent-work marker and parks the issue
	// on `needs-human`, so it leaves stage/010-actionable and the scanner's
	// work list; the same verdict again with no human comment since is
	// dropped (already_existed). A marker in the body is read the same way.
	NotAgentWork string `json:"not_agent_work,omitempty"` // comment only
	// Claim makes an "issue" request file AND claim the new issue for Agent
	// in one request (hivecommons/hive#17299): right after the create the
	// watcher performs the same claim a "claim" request does and takes
	// `help wanted` off, so an agent's own next step is never open to
	// others in between. Without it, the created issue carries a
	// filed-for-help marker and a later claim of it by Agent is refused.
	Claim bool `json:"claim,omitempty"` // issue only
	// ReadyBranch names a pushed branch that already carries the fix for the
	// issue being filed (hivecommons/hive#24890). The issue is stamped with
	// the ready-branch marker, so the contributor lane never advertises it
	// (hivecommons/hive#24891), and it is filed without the filed-for-help
	// marker, so the filer's claim to open the PR is admitted.
	ReadyBranch string `json:"ready_branch,omitempty"` // issue only
}

// IssueResponse is written next to a consumed request as <name>.result.json.
type IssueResponse struct {
	OK             bool   `json:"ok"`
	Number         int    `json:"number,omitempty"`
	URL            string `json:"url,omitempty"`
	AlreadyExisted bool   `json:"already_existed,omitempty"`
	// Consolidated reports that no issue was created because an OPEN
	// agent-filed issue already references exactly the same files (#9376):
	// the finding was posted there as a comment instead, so the two land in
	// one PR rather than two PRs that conflict. Number/URL name that issue.
	Consolidated bool `json:"consolidated,omitempty"`
	// ConsolidatedReason says what matched when Consolidated is set:
	// "subject", "file_set", "shared_refs", or "component:<path>" (#14360), so the agent can
	// tell a true twin from a weak shared-path fold.
	ConsolidatedReason string `json:"consolidated_reason,omitempty"`
	// ConsolidationSkippedReason names why the watcher filed a new issue
	// instead of folding: the request's no_consolidate_reason when the caller
	// asked (#14360), or the watcher-derived "parent" / "blocked_by" when the
	// request declared DAG placement and the file-set, component and
	// canonical-subject folds were skipped (#16065). The DAG-derived values
	// are reported only on a genuine create, never alongside Consolidated or
	// AlreadyExisted.
	ConsolidationSkippedReason string `json:"consolidation_skipped_reason,omitempty"`
	// RejectedDuplicate reports that no issue was created because a maintainer
	// recently closed an agent-filed issue covering the same file set as
	// not-planned or duplicate (#6463). Number/URL point at that closed issue
	// so the agent can read the rebuttal instead of re-litigating it.
	RejectedDuplicate bool   `json:"rejected_duplicate,omitempty"`
	Error             string `json:"error,omitempty"`
	At                string `json:"at"`
	// LabelsAdded and LabelsRemoved report what a "label" request changed, in
	// the order it was applied, so the agent can confirm the end state without
	// re-reading the item.
	LabelsAdded   []string `json:"labels_added,omitempty"`
	LabelsRemoved []string `json:"labels_removed,omitempty"`
	// ReviewersRequested and TeamReviewersRequested report who a
	// "request_review" request asked, after normalization.
	ReviewersRequested     []string `json:"reviewers_requested,omitempty"`
	TeamReviewersRequested []string `json:"team_reviewers_requested,omitempty"`
	// ReviewersAlreadyPending and TeamReviewersAlreadyPending report who was
	// skipped because their review request on the PR is still pending, so
	// asking again would only re-ping them for the same ask.
	ReviewersAlreadyPending     []string `json:"reviewers_already_pending,omitempty"`
	TeamReviewersAlreadyPending []string `json:"team_reviewers_already_pending,omitempty"`
	// Edited reports which fields an "edit_pr" request replaced ("title",
	// "body"), so the agent can confirm the edit without re-reading the PR.
	Edited []string `json:"edited,omitempty"`
	// ParentLinked reports that the created issue was linked as a GitHub
	// sub-issue of req.Parent. ParentLinkError carries the (non-fatal) reason
	// when a requested link did not succeed; the issue is still created OK.
	ParentLinked    bool   `json:"parent_linked,omitempty"`
	ParentLinkError string `json:"parent_link_error,omitempty"`
	// RootBundleDirective reports the decompose-time bundle directive the
	// watcher stamped on req.Parent's body when it filed this child
	// (github.BundleDirectiveConsolidate or Separate), so the family bundles
	// accordingly from the moment the children exist. Empty when the root
	// already carried a ruling; RootBundleDirectiveError carries the
	// (non-fatal) reason when no stamp could be made - the issue is still
	// created OK.
	RootBundleDirective      string `json:"root_bundle_directive,omitempty"`
	RootBundleDirectiveError string `json:"root_bundle_directive_error,omitempty"`
	// RepoFallbackFrom names the repo a cross-repo child asked to be filed
	// in when the hive does not manage it (hivecommons/hive#18680): the
	// child was filed in the parent's repo instead, which Number/URL name.
	RepoFallbackFrom string `json:"repo_fallback_from,omitempty"`
	// BlockedByLinked lists the req.BlockedBy numbers that were recorded as
	// GitHub "blocked by" dependencies of the created issue; BlockedByErrors
	// names each one that could not be, with the reason (#9839).
	BlockedByLinked []int    `json:"blocked_by_linked,omitempty"`
	BlockedByErrors []string `json:"blocked_by_errors,omitempty"`
	// Claimed reports that an "issue" request with Claim set also claimed
	// the issue it created (#17299). ClaimError names why it did not; the
	// issue is still created and the request is still OK, so the agent
	// reads it here instead of assuming the claim landed.
	Claimed    bool   `json:"claimed,omitempty"`
	ClaimError string `json:"claim_error,omitempty"`
	// RedirectedFrom is the issue a "claim" request asked for when the claim
	// landed on its work bundle's root instead (hivecommons/hive#22416):
	// Number is then the root. BundleChildren lists the children the root
	// claim covers, in implementation order, and BundleNote is the work
	// package instruction (one PR, a Fixes keyword per child). A claim on a
	// root that anchors a package reports the package without a redirect.
	RedirectedFrom int    `json:"redirected_from,omitempty"`
	BundleChildren []int  `json:"bundle_children,omitempty"`
	BundleNote     string `json:"bundle_note,omitempty"`
}

// IssueRequestAuthorizer mirrors PRRequestAuthorizer: it receives the claimed
// agent name, the request-file owning UID, and the request kind ("issue" or
// "comment"), and returns nil to authorize. A nil authorizer denies everything
// (fail closed).
type IssueRequestAuthorizer func(agent string, fileUID int, kind string) error

// issueRetryState tracks in-memory backoff per request path. Reset on pod
// restart — acceptable: a restart retries everything once, then backs off again.
type issueRetryState struct {
	attempts int
	nextTry  time.Time
	firstTry time.Time
	// lastErr and identical track the run of consecutive failures with the
	// same error string; reconcileFailures counts the needs-reconciliation
	// refusals. Both feed the shorter give-up horizons for a create.
	lastErr           string
	identical         int
	reconcileFailures int
}

// StartIssueRequestWatcher runs the loop that executes issue/comment requests
// dropped in IssueRequestDir. Same contract as StartPRRequestWatcher: returns
// immediately, runs until ctx cancel, nil client is a no-op (requests
// accumulate rather than silently dropping), nil authz fails closed.
//
// The returned channel closes when the watcher goroutine has exited (or
// immediately when it never starts), so callers — tests above all — can JOIN
// the loop after cancelling instead of sleeping and hoping: an unjoined
// watcher outliving its test races the test's global-seam restores.
func (c *Client) StartIssueRequestWatcher(ctx context.Context, authz IssueRequestAuthorizer, nowFn func() time.Time) <-chan struct{} {
	done := make(chan struct{})
	if c == nil {
		close(done)
		return done
	}
	c.issueAuthz = authz
	if nowFn == nil {
		nowFn = time.Now
	}
	// Shared with PrepareRequestDirs, which creates this queue unconditionally
	// at boot so findings can accumulate even before a watcher runs.
	dir := issueRequestDir()
	if !ensureRequestDir(c.logger, "issue", dir) {
		close(done)
		return done
	}
	// Capture the poll interval BEFORE spawning: the goroutine's first read of
	// the package-level interval races with a test's fastTick cleanup restoring
	// it (the race detector flagged exactly that on v4 CI). Reading it here is
	// sequenced with the caller, and the loop only ever needed it once anyway.
	interval := issueRequestPollInterval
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
				c.processIssueRequestsInDir(WithRESTCaller(ctx, "hive:issue_request_watcher"), nowFn, dir)
			}
		}
	}()
	c.logger.Info("issue-request watcher started", slog.String("dir", dir))
	return done
}

func (c *Client) processIssueRequests(ctx context.Context, nowFn func() time.Time) {
	c.processIssueRequestsInDir(ctx, nowFn, issueRequestDir())
}

func (c *Client) processIssueRequestsInDir(ctx context.Context, nowFn func() time.Time, dir string) {
	SweepSettledRequestFiles(c.logger, dir, SettledRequestTTL, nowFn())
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	// One pass shares a memory of the issues it creates, so a twin request
	// later in the same pass folds into them before the open-issue listing
	// shows them (#25187).
	ctx = withRecentIssueCreates(ctx)
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".result.json") {
			continue
		}
		path := filepath.Join(dir, name)
		c.handleOneIssueRequest(ctx, path, nowFn)
	}
}

// ProcessIssueRequestsOnce runs a single scan+process pass. Test/CLI entry point.
func (c *Client) ProcessIssueRequestsOnce(ctx context.Context) {
	if c == nil {
		return
	}
	c.processIssueRequests(ctx, time.Now)
}

func (c *Client) issueBackoffAllows(path string, nowFn func() time.Time) bool {
	c.issueRetryMu.Lock()
	defer c.issueRetryMu.Unlock()
	if c.issueRetries == nil {
		c.issueRetries = map[string]*issueRetryState{}
	}
	st := c.issueRetries[path]
	if st == nil {
		return true
	}
	return !nowFn().Before(st.nextTry)
}

// issueNoteFailure records a failed attempt and returns a non-empty reason
// when the request has exceeded a give-up horizon and should be quarantined:
// the 24h age horizon for every kind; for a create also
// issueRequestMaxIdenticalFailures consecutive identical errors and
// issueReconcileMaxAttempts needs-reconciliation refusals. An operator repo
// pause (issueRequestPaused) never gives up: it only schedules the backoff.
func (c *Client) issueNoteFailure(path, kind string, nowFn func() time.Time, err error) string {
	c.issueRetryMu.Lock()
	defer c.issueRetryMu.Unlock()
	if c.issueRetries == nil {
		c.issueRetries = map[string]*issueRetryState{}
	}
	now := nowFn()
	st := c.issueRetries[path]
	if st == nil {
		st = &issueRetryState{firstTry: now}
		c.issueRetries[path] = st
	}
	st.attempts++
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg == st.lastErr {
		st.identical++
	} else {
		st.lastErr, st.identical = msg, 1
	}
	if errors.Is(err, effects.ErrNeedsReconciliation) {
		st.reconcileFailures++
	} else {
		st.reconcileFailures = 0
	}
	backoff := issueRetryBase << uint(min(st.attempts-1, 30))
	if backoff > issueRetryMax || backoff <= 0 {
		backoff = issueRetryMax
	}
	if isRateLimitErr(err) {
		backoff = retryableGitHubDelay(err, now, backoff, issueRetryMax, issueRetryRateLimitMax)
	}
	st.nextTry = now.Add(backoff)
	if issueRequestPaused(err) {
		// An operator pause lifts on its own and repeats the identical
		// error every tick; neither the age nor the identical-error
		// horizon may quarantine a request that is only waiting
		// (hivecommons/hive#19400).
		return ""
	}
	switch {
	case now.Sub(st.firstTry) > issueRequestMaxAge:
		return "request exceeded retry horizon"
	case kind == "issue" && st.reconcileFailures >= issueReconcileMaxAttempts:
		return fmt.Sprintf("mutation journal could not be reconciled after %d attempts", st.reconcileFailures)
	case kind == "issue" && st.identical >= issueRequestMaxIdenticalFailures:
		return fmt.Sprintf("request failed %d consecutive times with the identical error", st.identical)
	}
	return ""
}

// quarantineFailedIssueRequest parks a request that can never succeed as
// <path>.failed with its result and ONE error log naming the path, so an
// operator can find and read it (see docs/hive-open-issue.md, "Retries").
func (c *Client) quarantineFailedIssueRequest(path string, req IssueRequest, kind, why string, resp IssueResponse, nowFn func() time.Time) {
	if resp.At == "" {
		resp.At = nowFn().UTC().Format(time.RFC3339)
	}
	resp.OK = false
	c.writeIssueResult(path, resp)
	_ = os.Rename(path, path+".failed")
	c.issueClearRetry(path)
	c.logger.Error("issue-request watcher: request cannot succeed, quarantined as .failed",
		slog.String("path", path+".failed"), slog.String("repo", req.Repo), slog.String("kind", kind),
		slog.String("agent", req.Agent), slog.String("why", why), slog.String("error", resp.Error))
}

func (c *Client) issueClearRetry(path string) {
	c.issueRetryMu.Lock()
	defer c.issueRetryMu.Unlock()
	delete(c.issueRetries, path)
	clearIssueRequestStuck(path)
}

func (c *Client) handleOneIssueRequest(ctx context.Context, path string, nowFn func() time.Time) {
	c.handleOneIssueRequestFrom(ctx, path, reviewRequestSource{}, nowFn)
}

// handleOneIssueRequestFrom is handleOneIssueRequest for a request from src.
// The zero source is the pod-local drop box. A sandbox spool's request
// (hivecommons/hive#18573) is attributed to the manifest's agent, skips the
// file-owner check its ingest already stood in for, and is authorized by the
// source's authorizer; every other gate is the same code.
func (c *Client) handleOneIssueRequestFrom(ctx context.Context, path string, src reviewRequestSource, nowFn func() time.Time) {
	if !c.issueBackoffAllows(path, nowFn) {
		return
	}
	data, fi, err := readUntrustedFile(path, requestMaxBytes)
	if err != nil {
		if errors.Is(err, errDropBoxFileRejected) {
			// A FIFO, symlink, or oversize drop can never become a valid
			// request; move it aside so it stops being scanned every tick.
			_ = os.Rename(path, path+".rejected")
			c.logger.Warn("issue-request watcher: REJECTED (unsafe file)",
				slog.String("path", path), slog.String("reason", err.Error()))
		}
		return // vanished between ReadDir and here
	}
	var req IssueRequest
	if err := json.Unmarshal(data, &req); err != nil {
		// A torn read is not a malformed request: leave it for the next tick
		// rather than destroying it. See quarantinable.
		if !quarantinable(path, nowFn()) {
			return
		}
		c.writeIssueResult(path, IssueResponse{OK: false, Error: "invalid JSON: " + err.Error(), At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".bad")
		c.issueClearRetry(path)
		c.logger.Warn("issue-request watcher: bad request file quarantined",
			slog.String("path", path), slog.String("error", err.Error()))
		return
	}
	// A sandbox spool's requests belong to the agent its manifest names,
	// whatever the file says.
	if src.agent != "" {
		req.Agent = src.agent
	}
	kind := strings.TrimSpace(strings.ToLower(req.Kind))
	if kind == "" {
		kind = "issue"
	}

	// Validate the request shape BEFORE authorizing or touching the API — a
	// structurally hopeless request can never succeed and must not retry.
	var shapeErr string
	switch kind {
	case "issue":
		if strings.TrimSpace(req.Repo) == "" || strings.TrimSpace(req.Title) == "" {
			shapeErr = "issue request requires repo and title"
		} else if reason := issueshape.ReportError(req.Title, req.Body); reason != "" {
			shapeErr = reason
		} else if placeholder, ok := issueUnsubstitutedTemplatePlaceholder(req.Title); ok {
			shapeErr = "issue request title contains unsubstituted template placeholder " + strconv.Quote(placeholder)
		} else if placeholder, ok := issueUnsubstitutedTemplatePlaceholder(req.Body); ok {
			shapeErr = "issue request body contains unsubstituted template placeholder " + strconv.Quote(placeholder)
		} else if list, ok := issueshape.UnchosenOptionList(req.Body); ok {
			shapeErr = "issue request body leaves the template's option list unchosen " + strconv.Quote(list) + "; pick one value"
		} else if issueBodyHasMisEscapedNewlines(req.Body) {
			shapeErr = "issue request body contains literal newline escape sequences; use real newlines or --body-file"
		}
	case "comment":
		if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Body) == "" {
			shapeErr = "comment request requires repo, number, and body"
		} else if placeholder, ok := issueUnsubstitutedTemplatePlaceholder(req.Body); ok {
			shapeErr = "comment request body contains unsubstituted template placeholder " + strconv.Quote(placeholder)
		} else if issueBodyHasMisEscapedNewlines(req.Body) {
			shapeErr = "comment request body contains literal newline escape sequences; use real newlines or --body-file"
		} else if reason := CommentFileReferenceError(req.Body); reason != "" {
			shapeErr = reason
		}
	case "claim", "close":
		if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Agent) == "" {
			shapeErr = kind + " request requires repo, number, and agent"
		}
	case "label":
		if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Agent) == "" {
			shapeErr = "label request requires repo, number, and agent"
		} else if len(normalizeLabelList(req.Labels)) == 0 && len(normalizeLabelList(req.RemoveLabels)) == 0 {
			shapeErr = "label request requires at least one label in labels or remove_labels"
		}
	case "request_review":
		if strings.TrimSpace(req.Repo) == "" || req.Number <= 0 || strings.TrimSpace(req.Agent) == "" {
			shapeErr = "request_review request requires repo, number, and agent"
		} else {
			shapeErr = reviewRequestShapeError(normalizeReviewers(req.Reviewers), normalizeTeamReviewers(req.TeamReviewers))
		}
	case "edit_pr":
		shapeErr = editPRShapeError(req)
	default:
		shapeErr = "unknown kind " + strconv.Quote(kind)
	}
	if shapeErr == "" {
		shapeErr = issueOwnerStepShapeError(req, kind)
	}
	if shapeErr == "" && req.WithdrawDecision && (kind != "comment" || req.NeedsDecision) {
		shapeErr = "withdraw_decision applies to a comment only and cannot be combined with needs_decision"
	}
	// The bundle directive is a decomposition instruction: it rules how the
	// WHOLE family groups, so it rides a child request and is refused
	// anywhere else, before authorization and before any GitHub call.
	if shapeErr == "" && strings.TrimSpace(req.BundleDirective) != "" {
		if kind != "issue" || req.Parent <= 0 {
			shapeErr = "bundle_directive requires a decomposition child: an issue create with parent"
		} else if _, dErr := NormalizeBundleDirective(req.BundleDirective); dErr != nil {
			shapeErr = dErr.Error()
		}
	}
	// A ready_branch the marker cannot carry is refused here, with an error in
	// the result file, instead of silently filing the issue for outside help
	// (hivecommons/hive#24890). An empty value is the field being absent.
	if shapeErr == "" && kind == "issue" {
		if rb := strings.TrimSpace(req.ReadyBranch); rb != "" && !gfi.ValidReadyBranch(rb) {
			shapeErr = "ready_branch is not a valid branch name: " + strconv.Quote(rb)
		}
	}
	if shapeErr != "" {
		c.writeIssueResult(path, IssueResponse{OK: false, Error: shapeErr, At: nowFn().UTC().Format(time.RFC3339)})
		_ = os.Rename(path, path+".bad")
		c.issueClearRetry(path)
		c.logger.Warn("issue-request watcher: malformed request quarantined",
			slog.String("path", path), slog.String("agent", req.Agent), slog.String("reason", shapeErr))
		return
	}
	// Cross-repo decomposition (hivecommons/hive#18680): resolve which
	// managed repo the child is filed in before the repository gate, so an
	// unmanaged child repo falls back to the parent's instead of being
	// refused, and an unmanaged parent repo is refused like any other.
	var repoFallbackFrom string
	if kind == "issue" && req.Parent > 0 && strings.TrimSpace(req.ParentRepo) != "" {
		if err := c.validateIssueRequestRepo(req.ParentRepo); err != nil {
			c.quarantineFailedIssueRequest(path, req, kind, "parent repository refused", IssueResponse{Error: err.Error()}, nowFn)
			return
		}
		repoFallbackFrom = c.resolveChildIssueRepo(&req)
		if repoFallbackFrom != "" {
			c.logger.Info("issue-request watcher: child repo is not managed by this hive; filing in the parent's repo",
				slog.String("requested_repo", repoFallbackFrom), slog.String("repo", req.Repo),
				slog.Int("parent", req.Parent), slog.String("agent", req.Agent))
		}
	}
	// The repository gate: an impossible, placeholder or out-of-scope repo
	// can never be written to, so it is quarantined now rather than retried
	// — still before authorization and before any GitHub call.
	if err := c.validateIssueRequestRepo(req.Repo); err != nil {
		c.quarantineFailedIssueRequest(path, req, kind, "repository refused", IssueResponse{Error: err.Error()}, nowFn)
		return
	}

	// Authorize with the same UID forge-resistance + agent-mode gate as the PR
	// watcher. A nil authorizer fails closed. Denials quarantine (.denied) —
	// retrying can never change policy. The UID is the owner of the inode the
	// bytes were read from (fi above), not a re-stat of the path.
	fileUID := fileOwnerUID(fi)
	authz := c.issueAuthz
	if src.agent != "" {
		// A staged spool file is owned by hive, so its UID proves nothing;
		// the MAC check at ingest did the proving. 0 is the authorizer's "no
		// owning UID" value.
		fileUID = 0
		authz = src.issueAuthz
	}
	if authz == nil {
		c.denyIssueRequest(path, req, "no authorizer configured (fail closed)", nowFn)
		return
	}
	if err := authz(req.Agent, fileUID, kind); err != nil {
		c.denyIssueRequest(path, req, err.Error(), nowFn)
		return
	}
	if err := c.issueRepoRefusal(req.Agent, req.Repo, kind); err != nil {
		c.denyIssueRequest(path, req, err.Error(), nowFn)
		return
	}
	// A comment that may park the item (--blocked-on-pr, or a not-agent-work
	// verdict) also adds a label, strips `help wanted` and parks the stage,
	// so it needs the label tier too: a comment-only grant (`converse`)
	// must not reach label writes through the comment branch
	// (hivecommons/hive#20351).
	if kind == "comment" && c.commentRequestMayPark(req) {
		if err := authz(req.Agent, fileUID, "label"); err != nil {
			c.denyIssueRequest(path, req, "comment refused: --blocked-on-pr or a not-agent-work verdict also labels and parks the item, which needs label permission: "+err.Error(), nowFn)
			return
		}
	}
	// Lane write allowlist (#9587), keyed on the now-authorized agent name.
	if reason, refused := c.refuseWrite(req.Agent, issueRequestWriteOp(kind), req.Repo, req.Number); refused {
		c.denyIssueRequest(path, req, reason, nowFn)
		return
	}
	// A comment that parks the item applies a hive-controlled label, so the
	// lane must hold the label op too: commenting on an issue and taking it
	// out of the actionable queue are different privileges (#12334).
	if kind == "comment" && (req.NeedsDecision || req.WithdrawDecision) {
		if reason, refused := c.refuseWrite(req.Agent, WriteOpLabel, req.Repo, req.Number); refused {
			c.denyIssueRequest(path, req, reason, nowFn)
			return
		}
	}

	// The hive fulfils issues, comments and claims with its own credentials,
	// bypassing the agent proxy. Enforce pause before any of those API calls.
	if c.RepoIsPaused(req.Repo) {
		c.denyIssueRequest(path, req, RepoPausedReason(req.Repo), nowFn)
		return
	}

	// Per-repo agent scope (#6204). Issue creation is not hard-denied at the
	// proxy the way PR-create and merge are, so the proxy DOES gate a direct
	// `gh issue create` — but a request fulfilled here is performed by the
	// hive, whose traffic is exempt from the forced-egress redirect. Gating
	// both paths is what makes the scope a scope rather than a suggestion, and
	// issue noise on repos that never wanted the agent is the specific cost
	// #6204 is about.
	if !c.AgentServesRepo(req.Agent, req.Repo) {
		c.denyIssueRequest(path, req, AgentRepoScopeReason(req.Agent, req.Repo), nowFn)
		return
	}

	// Content gate for the label relay: hive-controlled labels are refused in
	// both directions, before any GitHub call (#9587). Non-risk Hive-authored
	// decision parks are downgraded before the reserved-label gate so agents do
	// not self-park on engineering choices.
	addLabels := normalizeLabelList(req.Labels)
	originalAddLabels := append([]string(nil), addLabels...)
	removeLabels := normalizeLabelList(req.RemoveLabels)
	var issueDecisionDowngrade issueDecisionDowngrade
	// askFoldedInto is the earlier decision park this park was linked
	// "blocked by" because it asks the same decision (issue_ask_fold.go).
	var askFoldedInto int
	if kind == "label" && containsConfiguredDecisionParkLabel(addLabels, c.needsDecisionLabel()) {
		var dErr error
		issueDecisionDowngrade, dErr = c.issueDecisionDowngradeForLabel(ctx, req, addLabels)
		if dErr != nil {
			err = dErr
		} else if issueDecisionDowngrade.OwnPR > 0 {
			// The issue waits on the pull request; it is not back on offer.
			addLabels = removeDecisionParkLabels(addLabels, c.needsDecisionLabel())
		} else if issueDecisionDowngrade.Active {
			addLabels = replaceDecisionParkWithActionable(addLabels, c.needsDecisionLabel())
		}
	}
	if err != nil {
		// Retry lookup failures rather than silently choosing whether to park.
	} else if kind == "label" {
		reservedCheckAdd := addLabels
		if issueDecisionDowngrade.Active {
			reservedCheckAdd = removeDecisionParkLabels(originalAddLabels, c.needsDecisionLabel())
		}
		if reason, refused := c.reservedLabelRefusal(reservedCheckAdd, removeLabels); refused {
			c.denyIssueRequest(path, req, reason, nowFn)
			return
		}
	}

	meta := c.attributionMeta(req.Agent)
	body := c.relayBody(req.Agent, req.Body)
	// The agent's title is agent-authored text like the body: no em-dashes.
	req.Title = prosefilter.SanitizeTitle(req.Title)
	if kind == "issue" && req.Parent > 0 {
		// Machine-readable child → parent marker (hivecommons/hive#12857):
		// the sub-issue link below is best-effort and the ledger is
		// spoke-local, so the body carries the relation too. A cross-repo
		// child names its parent in full owner/repo#N form, in the marker
		// and in the "Part of" line (hivecommons/hive#18680).
		parentRepo := c.crossRepoParent(req)
		body = withCrossRepoParentReference(body, parentRepo, req.Parent)
		body = withParentMarker(body, parentRepo, req.Parent)
		// Role credit (hivecommons/hive#23629): a --parent child was split
		// out by the filing agent, so it is credited as the decomposer.
		// A credit marker in the agent's own text is dropped first: the
		// relay, not the filer, says who worked the item.
		body = WithCredit(stripCreditMarker(body), decomposerCredit(req.Agent))
	}
	if kind == "issue" {
		// An empty dedupe checklist is not an issue (hivecommons/hive#15381):
		// a pass that found nothing to act on goes to the hive's own log,
		// not to the maintainers' queue. Terminal, like a prior-art refusal.
		if f, isChecklist := ParseDedupeChecklistFindings(body); isChecklist && !f.Actionable() {
			refusal := "not filed: dedupe checklist has no actionable findings (" + f.Summary() + "); merge-order reminders, cross-links and checked-not-duplicates are notes, not work — report them in your kick output instead"
			c.recordWriteAudit(AuditActionAgentIssueEmptyAdvisoryRefused, meta,
				WriteTarget{Repo: req.Repo}, "findings", f.Summary())
			if c.priorArtFilingRecord != nil {
				c.priorArtFilingRecord("dedupe pass found nothing to act on: "+strings.TrimSpace(req.Title), f.Summary(), req.Agent, req.Repo)
			}
			c.logger.Info("issue-request watcher: refused empty dedupe advisory",
				slog.String("repo", req.Repo), slog.String("agent", req.Agent), slog.String("findings", f.Summary()))
			c.writeIssueResult(path, IssueResponse{OK: false, Error: refusal, At: nowFn().UTC().Format(time.RFC3339)})
			_ = os.Remove(path)
			c.issueClearRetry(path)
			return
		}
		// Prior-art filing verdict (hivecommons/hive#13879). A refusal is
		// terminal: retrying the same request cannot change the match.
		var refusal string
		var match priorArtMatch
		body, refusal, match = c.priorArtFilingVerdict(ctx, req, body)
		if refusal != "" {
			c.recordWriteAudit(AuditActionAgentIssuePriorArtRefused, meta,
				WriteTarget{Repo: req.Repo}, match.auditPairs()...)
			c.writeIssueResult(path, IssueResponse{OK: false, Error: refusal, At: nowFn().UTC().Format(time.RFC3339)})
			_ = os.Remove(path)
			c.issueClearRetry(path)
			return
		}
		// Repeat-breakdown guard (hivecommons/hive#21062): a parent whose
		// earlier breakdown still has open children is not split again.
		// Terminal like a prior-art refusal; an unreadable sub-issue list
		// lets the child through rather than stalling a breakdown.
		if req.Parent > 0 {
			requestedAt := nowFn()
			if fi != nil {
				requestedAt = fi.ModTime()
			}
			block, gErr := c.priorBreakdownChildren(ctx, req, requestedAt)
			if gErr != nil {
				c.logger.Warn("issue-request watcher: could not read the parent's sub-issues; repeat-breakdown guard skipped",
					slog.String("repo", req.Repo), slog.Int("parent", req.Parent), slog.String("error", gErr.Error()))
			} else if block.Blocked() {
				parentRepo := c.crossRepoParent(req)
				if parentRepo == "" {
					parentRepo = req.Repo
				}
				// A second agent breaking the parent down at the same time,
				// or one whose parent another principal has claimed
				// (hivecommons/hive#22614), is refused with the same audit
				// action, naming both agents.
				var refusal, reason string
				switch {
				case block.Sibling.Number > 0:
					// The duplicate-work rule (#23961): the child repeats an
					// open sibling of the same root.
					refusal = duplicateSiblingRefusal(parentRepo, req.Parent, block.Sibling, block.SiblingWhy)
					reason = "sibling_overlap"
				case block.ClaimRefusal != "":
					refusal = fmt.Sprintf("not filed: claim on %s#%d refused: %s", parentRepo, req.Parent, block.ClaimRefusal)
					reason = "parent_claim_refused"
				case block.ClaimHeld:
					refusal = concurrentBreakdownRefusal(parentRepo, req.Parent, block)
					reason = "parent_claimed"
				case block.Holder != "":
					refusal = concurrentBreakdownRefusal(parentRepo, req.Parent, block)
					reason = "concurrent_breakdown"
				default:
					refusal = repeatBreakdownRefusal(parentRepo, req.Parent, block.Open)
					reason = "earlier_breakdown"
				}
				extra := []string{"open_children", strconv.Itoa(len(block.Open)), "reason", reason, "requesting_agent", req.Agent}
				if block.Holder != "" {
					extra = append(extra, "holder", block.Holder)
				}
				if block.ClaimRefusal != "" {
					extra = append(extra, "claim_refusal", block.ClaimRefusal)
				}
				if block.Sibling.Number > 0 {
					extra = append(extra, "overlap", block.Sibling.String(), "overlap_by", block.SiblingWhy)
				}
				c.recordWriteAudit(AuditActionAgentIssueRepeatBreakdownRefused, meta,
					WriteTarget{Repo: parentRepo, Number: req.Parent}, extra...)
				c.logger.Info("issue-request watcher: breakdown guard refused a child request",
					slog.String("repo", req.Repo), slog.Int("parent", req.Parent), slog.Int("open_children", len(block.Open)),
					slog.String("agent", req.Agent), slog.String("holder", block.Holder), slog.String("reason", reason))
				c.writeIssueResult(path, IssueResponse{OK: false, Error: refusal, At: nowFn().UTC().Format(time.RFC3339)})
				_ = os.Remove(path)
				c.issueClearRetry(path)
				return
			}
		}
	}
	readyBranch := strings.TrimSpace(req.ReadyBranch)
	if kind == "issue" && gfi.ValidReadyBranch(readyBranch) && gfi.ReadyBranch(body) == "" {
		body = strings.TrimRight(body, "\n") + "\n\n" + gfi.ReadyBranchMarker(readyBranch)
	}
	// The marker in the final body is the single signal: the contributor lane
	// reads it (gfi.ReadyBranch), so the filed-for-help decision reads it too.
	if kind == "issue" && !req.Claim && req.Parent == 0 && gfi.ReadyBranch(body) == "" {
		// Filed unclaimed = filed for outside help (#17299): the filer's
		// later claim is refused by IssueStartBlockReason. --parent children
		// are the hive's own decomposition backlog, so they stay unmarked.
		// project.filed_for_help_release_after: off writes no marker
		// (hivecommons/hive#23105): a hive with no outside contributors
		// leaves its self-filed issues to the filer.
		if off, _ := c.filedForHelpRelease(); !off {
			body = withFiledForHelpMarker(body, req.Agent)
		}
	}
	if c.attributionTrailerOn() {
		body = AppendTrailer(body, meta)
	}

	resp := IssueResponse{At: nowFn().UTC().Format(time.RFC3339), RepoFallbackFrom: repoFallbackFrom}
	// #17298: a request that starts work on an issue (a claim, or a comment
	// announcing a start — the kick path for epic-driven work) is checked
	// against the same claim-target gate as hive-open-pr before any write,
	// and before notifyAgentStart books the start. An issue another principal
	// has claimed, or covered with an open PR, is refused with a policy
	// reason; a target that is a pull request is never refused (a start
	// comment on a PR starts no issue); a failed lookup fails closed and is
	// retried.
	startSignal := issueRequestStartSignal(kind, req.Body)
	if startSignal != "" {
		refusal, blocked, gateErr := c.issueRequestStartTargetBlock(ctx, req, nowFn())
		if gateErr != nil {
			resp.OK = false
			resp.Error = gateErr.Error()
			c.failIssueRequest(path, req, kind, resp, gateErr, nowFn)
			return
		}
		if blocked {
			c.noticePRRequestTargetRefusal(ctx, issueRequestStartTargetAction(kind), refusal)
			c.denyIssueRequest(path, req, issueRequestStartRefusedReason(kind, refusal), nowFn)
			return
		}
	}
	closedPR := false
	editPRBodySHA := "" // edit_pr: digest of the body written, for the audit entry
	switch kind {
	case "claim":
		var reason string
		reason, err = c.IssueStartBlockReason(ctx, req.Repo, req.Number, req.Agent)
		if err != nil {
			break // Retry a failed lookup; never claim on unknown labels.
		}
		if reason != "" {
			c.denyIssueRequest(path, req, "issue claim refused: "+reason, nowFn)
			return
		}
		// A claim right after a hive verification with nothing in between is
		// the re-verify loop, not new work (#12733). Deny it with the reason;
		// a lookup failure falls through to the claim.
		if verified, lookupErr := c.issueLatestCommentIsRecentVerification(ctx, req.Repo, req.Number, nowFn()); lookupErr != nil {
			c.logger.Warn("issue-request watcher: verification lookup before claim failed, claiming anyway",
				slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", lookupErr.Error()))
		} else if verified {
			c.denyIssueRequest(path, req, "issue claim refused: a hive agent verified this issue less than "+
				verificationClaimCooldown.String()+" ago and nothing has changed since; do not re-verify it, and open a PR without a claim if you intend to fix it", nowFn)
			return
		}
		// Correlation-first dispatch (#22416): a child whose work bundle is
		// formable is claimed as that bundle, on its root. Once the root is
		// claimed, req names it, so the start is booked on the root.
		bundle, bundled := c.claimBundleFor(ctx, req)
		if bundled && bundle.HeldFor != "" {
			c.denyIssueRequest(path, req, "issue claim refused: "+bundle.HeldFor+"; back off and pick other work", nowFn)
			return
		}
		if bundled && bundle.Root != req.Number {
			var redirected bool
			redirected, err = c.claimBundleRoot(ctx, req, bundle, nowFn)
			if err != nil {
				break
			}
			if redirected {
				resp.OK, resp.Number, resp.RedirectedFrom = true, bundle.Root, req.Number
				resp.BundleChildren, resp.BundleNote = bundle.Children, bundle.Note
				req.Number = bundle.Root
				break
			}
			bundled = false
		}
		err = c.claimIssueForAgent(ctx, req.Repo, req.Number, req.Agent, nowFn)
		if err == nil {
			resp.OK = true
			resp.Number = req.Number
			if bundled {
				resp.BundleChildren, resp.BundleNote = bundle.Children, bundle.Note
			}
		} else {
			var held *IssueClaimRefusalError
			if errors.As(err, &held) {
				// The atomic gate refused the claim. Leave the issue and
				// any competing holder's claim and label alone.
				c.denyIssueRequest(path, req, "issue claim refused: "+held.Error()+"; back off and pick other work", nowFn)
				return
			}
		}
	case "comment":
		// A verification marker already on the issue means this comment was
		// posted on an earlier kick: acknowledge it, do not post again
		// (#12733). A failed lookup posts — suppression only on evidence.
		if marker := verificationMarker(req.Body); marker != "" {
			found, lookupErr := c.IssueCommentsContain(ctx, req.Repo, req.Number, marker)
			if lookupErr != nil {
				c.logger.Warn("issue-request watcher: verification-marker lookup failed, posting anyway",
					slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("error", lookupErr.Error()))
			} else if found {
				c.logger.Info("issue-request watcher: verification marker already on issue, not re-posting",
					slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("agent", req.Agent), slog.String("marker", marker))
				resp.OK, resp.Number, resp.AlreadyExisted = true, req.Number, true
				break
			}
		}
		var withdraw *parkWithdrawal
		if req.WithdrawDecision {
			var refusal string
			refusal, withdraw, err = c.decisionParkWithdrawal(ctx, req)
			if err != nil {
				break
			}
			if refusal != "" {
				c.denyIssueRequest(path, req, refusal, nowFn)
				return
			}
			body = strings.TrimRight(body, "\n") + "\n\n" + parkWithdrawnMarker(req.Agent)
		}
		// parkLabel is the one label the relay adds after the note: `blocked`
		// for --blocked-on-pr, `needs-human` for a not-agent-work verdict
		// (hivecommons/hive#18675).
		var parkLabel string
		if req.BlockedOnPR > 0 {
			prRepo := req.Repo
			if r := strings.TrimSpace(req.BlockedOnPRRepo); r != "" {
				prRepo = r
			}
			settled, merged, pErr := c.pullRequestSettledDetails(ctx, prRepo, req.BlockedOnPR)
			if pErr != nil {
				if !githubStatusError(pErr, http.StatusNotFound) {
					err = pErr
					break
				}
				body = blockedTargetNotFoundNote(prRepo, req.BlockedOnPR, body)
			} else if settled {
				body = blockedTargetSettledNote(prRepo, req.BlockedOnPR, merged, body)
			} else {
				body = blockedNoteBody(prRepo, req.BlockedOnPR, body)
				parkLabel = BlockedLabel
			}
		}
		// Park first: a retry after a failed comment re-adds the label (a
		// no-op), while the reverse order would post the comment twice.
		// The park is for issues: a PR that needs a person is a review
		// verdict (requires_human), not a needs-decision label, and the
		// label would hard-suppress the PR from every queue. A failed
		// lookup retries; an unreadable target is never parked.
		if req.NeedsDecision {
			var isPR bool
			isPR, err = c.issueIsPullRequest(ctx, req.Repo, req.Number)
			if err != nil {
				break
			}
			if isPR {
				c.denyIssueRequest(path, req, fmt.Sprintf("needs_decision parks issues only: %s#%d is a pull request", req.Repo, req.Number), nowFn)
				return
			}
			// Same policy gate as the issue and label paths: under
			// `resolve` a non-risk Hive engineering question is not parked,
			// the comment records the decision and the owner-step marker is
			// withheld so the unpark menu does not offer `/hive done`.
			issueDecisionDowngrade = c.issueDecisionDowngradeForComment(ctx, req, body)
			// A re-park on a decision a maintainer already gave is refused
			// with the same guidance the label path gives; a failed lookup
			// takes the retry path like the claim gate. One let through on
			// a newer, different decision is submitted as such so the stale
			// `approved-direction` does not read as a standing one
			// (hivecommons/hive#16579). Without this gate the comment path
			// parked an issue the deriver keeps at 005-excluded (the
			// decision stands next to `needs-human`), the park verification
			// read that as "not applied", and the request retried until it
			// timed out (hivecommons/hive#27125).
			var reparkSuperseded bool
			if !issueDecisionDowngrade.Active {
				var reparkReason string
				var reparkRefused bool
				reparkReason, reparkRefused, reparkSuperseded, err = c.reparkDecisionRefusal(ctx, req.Repo, req.Number, []string{c.needsDecisionLabel()})
				if err != nil {
					break
				}
				if reparkRefused {
					c.denyIssueRequest(path, req, reparkReason, nowFn)
					return
				}
			}
			if !issueDecisionDowngrade.Active && len(req.BlockedBy) == 0 {
				if n := c.askFoldTarget(ctx, req.Repo, req.Number, body); n > 0 {
					req.BlockedBy, askFoldedInto = []int{n}, n
					body = appendAskFoldNote(body, n)
				}
			}
			// The one plain label this path adds: an operator-renamed
			// decision label for a park (not a stage spelling the engine
			// writes, so it goes on first, as the create path puts it in
			// the create's labels, #12329: the hard-suppress filter reads
			// it), or, for a workflow-only change handed to the lane that
			// can push it, the label that routes the issue there
			// (scheduler routeWorkflowsLane) while nothing parks it.
			_, decisionParkLabel, _ := c.partitionStageRequestLabels([]string{c.needsDecisionLabel()})
			plainLabel := ""
			switch {
			case !issueDecisionDowngrade.Active && !stagelabels.IsStageLabel(strings.ToLower(decisionParkLabel)):
				plainLabel = decisionParkLabel
			case issueDecisionDowngrade.Lane != "":
				plainLabel = WorkflowsLaneLabel
			}
			if plainLabel != "" {
				err = c.AddLabels(ctx, req.Repo, req.Number, []string{plainLabel})
			}
			if err == nil && !issueDecisionDowngrade.Active {
				// The park is a Parked fact for the stage engine, the same
				// path a `label` request takes: the engine derives and
				// writes the stage. A park let through on a newer, different
				// decision is submitted as ReparkedOnNewDecision so the
				// deriver clears the stale ack instead of standing down on
				// the old decision.
				if reparkSuperseded {
					err = c.StageFacts().ReparkedOnNewDecision(ctx, c.IssueStageRef(req.Repo, req.Number), decisionParkLabel)
				} else {
					err = c.StageFacts().Parked(ctx, c.IssueStageRef(req.Repo, req.Number), decisionParkLabel)
				}
				if err == nil {
					err = c.verifyIssueParkLanded(ctx, req.Repo, req.Number, decisionParkLabel)
				}
			}
		}
		// A note carrying the artifact form of the blocked-on marker parks
		// the issue waiting on input: `blocked`, which the sweep lifts once
		// the file is attached (hivecommons/hive#22011).
		if _, waits := ParseBlockedArtifactMarker(body); waits && parkLabel == "" && req.BlockedOnPR == 0 && err == nil {
			parkLabel = BlockedLabel
		}
		if err == nil && (withdraw == nil || !withdraw.posted) {
			commentBody := issueOwnerStepBody(body, req.NeedsDecision && !issueDecisionDowngrade.Active, req.OwnerStep)
			if issueDecisionDowngrade.workflows() {
				commentBody = appendWorkflowsHandoff(commentBody, issueDecisionDowngrade)
			} else if issueDecisionDowngrade.OwnPR > 0 {
				commentBody = strings.TrimSpace(strings.TrimRight(commentBody, "\n") + "\n\n" + issueDecisionDowngrade.Note)
			} else if issueDecisionDowngrade.Active {
				commentBody = appendHiveDecisionTaken(commentBody, issueDecisionDowngrade.Question)
			}
			commentBody = c.adoptedAwaitingCINote(ctx, req.Repo, req.Number, commentBody)
			// A not-agent-work triage verdict changes the issue's state, not
			// only its timeline, and is never repeated unchanged
			// (hivecommons/hive#18675). On a PR it is an ordinary comment.
			verdict, notAgentWork := notAgentWorkVerdictFor(req, body)
			notAgentWork = notAgentWork && req.BlockedOnPR == 0 && err == nil
			if notAgentWork {
				var park bool
				notAgentWork, park, err = c.relayNotAgentWorkNote(ctx, req, verdict, commentBody, &resp)
				if park {
					parkLabel = issueNeedsHumanLabel
				}
			}
			if notAgentWork {
				// Posted (or suppressed) above.
			} else if key := relayStatusNoteKey(commentBody); key != "" && (c.notificationsQuiet() || c.attentionPilot()) {
				// A one-line state note (awaiting-ci, parking, already fixed)
				// is a section of the item's status comment in quiet mode or
				// under the attention pilot.
				var created bool
				created, err = c.UpsertPRStatusSection(ctx, req.Repo, req.Number, key, commentBody)
				if err == nil && !created {
					c.noteCommentSuppressed()
				}
			} else if handled, scanErr := c.relayScannerNote(ctx, req, commentBody, &resp); handled || scanErr != nil {
				// A scanner CI-triage or rebase note on a PR is the one
				// scanner note per PR, silent when nothing changed
				// (hivecommons/hive#18451).
				err = scanErr
			} else if note, ok := OriginFooterNote(commentBody); ok && req.BlockedOnPR == 0 {
				// Free text whose only marker is the identity footer is an
				// agent note: one upserted comment per item, or a status
				// section in quiet mode (hivecommons/hive#17067).
				var created bool
				created, err = c.postOriginNote(ctx, req.Repo, req.Number, req.Agent, note, nowFn())
				if err == nil && !created {
					c.noteCommentSuppressed()
				}
			} else {
				err = c.CreateIssueCommentBudgeted(ctx, req.Repo, req.Number, commentBody)
			}

			if errors.Is(err, ErrIssueCommentBudget) {
				c.denyIssueRequest(path, req, "comment refused: "+err.Error()+"; this issue already received its daily quota of hive comments, nothing more is needed on it today", nowFn)
				return
			}
		}
		if err == nil && withdraw != nil {
			// After the comment, so the reason is on the issue before the
			// park lifts; a retry after a failed lift finds the comment up
			// (withdraw.posted) and only lifts.
			if label := c.renamedParkLabel(withdraw); label != "" {
				err = c.RemoveLabel(ctx, req.Repo, req.Number, label)
			}
			if err == nil {
				err = c.withdrawDecisionPark(ctx, req, withdraw)
			}
		}
		if err == nil && parkLabel != "" {
			// A worker's verdict that the issue is not agent work is a step
			// only a person can take (hivecommons/hive#27691): a plain wait.
			parkCtx := WithParkIntent(ctx, ParkIntent{
				Producer: "not-agent-work",
				Facts:    askpolicy.Facts{Kind: askpolicy.KindIssue, OwnerOnlyStep: notAgentWorkOwnerStep},
			})
			err = c.AddLabels(parkCtx, req.Repo, req.Number, []string{parkLabel})
			switch {
			case err != nil:
			case parkLabel == BlockedLabel:
				err = stripHelpWanted(ctx, c, req.Repo, req.Number)
			default:
				err = c.parkNotAgentWorkStage(ctx, req.Repo, req.Number)
			}
		}
		// Best-effort "blocked by" links on the existing issue, the
		// create's contract (#9839): never a failure of the comment.
		if err == nil && len(req.BlockedBy) > 0 {
			resp.BlockedByLinked, resp.BlockedByErrors = c.linkBlockedBy(ctx, req.Repo, req.Number, req.BlockedBy)
			for _, e := range resp.BlockedByErrors {
				c.logger.Warn("issue-request watcher: blocked-by link failed, comment still posted",
					slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("blocker", e))
			}
		}
		if err == nil {
			resp.OK = true
			resp.Number = req.Number
			if c.agentNote != nil {
				c.agentNote(req.Repo, req.Number, req.Agent, body)
			}
		}
	case "label":
		// A re-park on a decision a maintainer already gave is refused; a
		// failed lookup takes the retry path like the claim gate. One let
		// through on a newer, different decision is submitted as such so
		// the stale `approved-direction` does not read as a standing one.
		var reason string
		var refused, superseded bool
		// An issue blocked waiting on an artifact is not re-parked on a
		// person while the artifact is missing (hivecommons/hive#22011).
		reason, refused, err = c.waitingOnInputRefusal(ctx, req.Repo, req.Number, addLabels)
		if err != nil {
			break
		}
		if refused {
			c.denyIssueRequest(path, req, reason, nowFn)
			return
		}
		reason, refused, superseded, err = c.reparkDecisionRefusal(ctx, req.Repo, req.Number, addLabels)
		if err != nil {
			break
		}
		if refused {
			c.denyIssueRequest(path, req, reason, nowFn)
			return
		}
		// Adds first, then removes: a request that both adds and removes ends
		// in the state it asked for even when the same automation reads the
		// item in between. A failure leaves the request on the retry path; the
		// GitHub calls are idempotent (adding a present label and removing an
		// absent one are both no-ops), so a retry converges. Stage labels are
		// never written here: a park label is a Parked fact for the stage
		// engine (045 on an issue, 085 on a PR) and the downgrade's
		// stage/010-actionable an Unparked one; the engine re-reads the item
		// and writes exactly one stage.
		plainLabels, parkLabel, unpark := c.partitionStageRequestLabels(addLabels)
		// An agent-recordable label may not exist on the repo yet; create it
		// first so the add does not depend on GitHub creating it implicitly.
		for _, label := range plainLabels {
			if !agentRecordableHiveStateLabel(label) {
				continue
			}
			if err = c.EnsureIssueLabel(ctx, req.Repo, VerifiedOpenLabel, VerifiedOpenLabelColor, VerifiedOpenLabelDescription); err != nil {
				break
			}
		}
		if err == nil && len(plainLabels) > 0 {
			// Journaled against a fresh read: keyed on the labels alone, a
			// label added once and removed since dedupes as already applied
			// and never comes back (hivecommons/hive#22379).
			// A park label among these passed the one rule already
			// (issueDecisionDowngradeForLabel above asked it, and a park it
			// does not admit never reaches here), so the write carries the
			// rule's grant and is not dropped while the response says it
			// was added (hivecommons/hive#27691).
			err = c.AddLabelsFresh(askpolicy.WithGrant(ctx, askpolicy.Grant{Source: askpolicy.GrantSourceRule}), req.Repo, req.Number, plainLabels...)
		}
		if err == nil && issueHasLabel(plainLabels, VerifiedOpenLabel) {
			// The agent's verdict that the work is not finished supersedes
			// the done labels: projectbluefin/testsuite#1023 wore
			// hive/already-done next to a later hive/verified-open and the
			// inbox offered to close it. Best-effort: the verdict landed, and
			// the stage sweep settles a pair left behind
			// (reconcileDoneVerdictLabels).
			if rerr := c.RemoveLabelsFresh(ctx, req.Repo, req.Number, AlreadyDoneLabel, LikelyDoneLabel); rerr != nil && c.logger != nil { // writeback:solicited the agent's verified-open verdict
				c.logger.Warn("issue-request watcher: removing done labels after verified-open failed; the stage sweep retries", "repo", req.Repo, "number", req.Number, "error", rerr)
			}
		}
		if err == nil && unpark {
			err = c.StageFacts().Unparked(ctx, c.IssueStageRef(req.Repo, req.Number), req.Agent)
		}
		if err == nil && parkLabel != "" {
			if superseded {
				err = c.StageFacts().ReparkedOnNewDecision(ctx, c.IssueStageRef(req.Repo, req.Number), parkLabel)
			} else {
				err = c.StageFacts().Parked(ctx, c.IssueStageRef(req.Repo, req.Number), parkLabel)
			}
			if err == nil {
				err = c.verifyIssueParkLanded(ctx, req.Repo, req.Number, parkLabel)
			}
		}
		if err == nil {
			resp.LabelsAdded = addLabels
			for _, label := range removeLabels {
				if err = c.RemoveLabel(ctx, req.Repo, req.Number, label); err != nil {
					break
				}
				resp.LabelsRemoved = append(resp.LabelsRemoved, label)
			}
		}
		if err == nil && issueDecisionDowngrade.Active {
			// Pilot only: quiet mode leaves issue notes as standalone
			// comments (docs/notifications.md), so it keeps the raw note.
			if c.attentionPilot() {
				var created bool
				created, err = c.UpsertPRStatusSection(ctx, req.Repo, req.Number, prstatus.KeyIssueDecisionDowngrade, issueDecisionDowngrade.Note)
				if err == nil && !created {
					c.noteCommentSuppressed()
				}
			} else {
				err = c.CreateIssueCommentBudgeted(ctx, req.Repo, req.Number, issueDecisionDowngrade.Note)
			}
		}
		if err == nil {
			resp.OK = true
			resp.Number = req.Number
		}
	case "request_review":
		reviewers := normalizeReviewers(req.Reviewers)
		teams := normalizeTeamReviewers(req.TeamReviewers)
		var pendingUsers, pendingTeams []string
		reviewers, teams, pendingUsers, pendingTeams = c.dropPendingReviewers(ctx, req.Repo, req.Number, reviewers, teams)
		err = c.RequestReviewers(ctx, req.Repo, req.Number, reviewers, teams)
		if err == nil {
			resp.OK = true
			resp.Number = req.Number
			resp.ReviewersRequested = reviewers
			resp.TeamReviewersRequested = teams
			resp.ReviewersAlreadyPending = pendingUsers
			resp.TeamReviewersAlreadyPending = pendingTeams
		}
	case "edit_pr":
		// Authorship gate (#19399): only a PR one of this hive's accounts
		// opened, and not a merged one. A failed lookup takes the retry
		// path; it is never read as permission to edit.
		var currentBody, reason string
		var refused bool
		currentBody, reason, refused, err = c.editPRRefusal(ctx, req.Repo, req.Number)
		if err != nil {
			break
		}
		if refused {
			c.denyIssueRequest(path, req, reason, nowFn)
			return
		}
		var titlePtr, bodyPtr *string
		var edited []string
		if title := strings.TrimSpace(req.Title); title != "" {
			titlePtr = &title
			edited = append(edited, "title")
		}
		if strings.TrimSpace(req.Body) != "" {
			// body is the relay-filtered text plus the attribution trailer
			// (AppendTrailer is a no-op when the agent kept the PR's own).
			// A carried-fence marker the current body holds is re-added
			// when the rewrite dropped it: it is the only thing keeping an
			// adopted contributor PR out of unattended merge. A rewrite that
			// adds a marker the current body lacks is refused: only the
			// adoption path writes them, and a decoy placed ahead of the
			// real one must never reach the merge lanes.
			if introducesCarriedFenceMarker(currentBody, body) {
				c.denyIssueRequest(path, req, fmt.Sprintf("edit_pr refused: the new body of %s#%d carries a `%s` marker the current body does not; only the hive's adoption path writes these markers. Keep the existing markers verbatim and add none", req.Repo, req.Number, CarriedFenceMarkerPrefix), nowFn)
				return
			}
			body = preserveCarriedFenceMarkers(currentBody, body)
			bodyPtr = &body
			edited = append(edited, "body")
		}
		err = c.EditPullRequest(ctx, req.Repo, req.Number, titlePtr, bodyPtr)
		if err == nil {
			resp.OK = true
			resp.Number = req.Number
			resp.Edited = edited
			if bodyPtr != nil {
				editPRBodySHA = editPRBodyDigest(*bodyPtr)
			}
		}
	case "close":
		switch req.StateReason {
		case "", IssueStateReasonCompleted, "not_planned":
		default:
			c.denyIssueRequest(path, req, fmt.Sprintf("issue close refused: invalid state_reason %q; use completed or not_planned, or omit it", req.StateReason), nowFn)
			return
		}
		// An issue with an open sub-issue is not finished, so an agent may
		// not close it, with or without an override reason
		// (automated_close_open_subissues.go). A pull request is not
		// affected.
		var refusal string
		refusal, err = c.issueCloseRequestOpenSubIssuesRefusal(ctx, req.Repo, req.Number)
		if err != nil {
			break // Retry a failed read; never close on unknown sub-issues.
		}
		if refusal != "" {
			c.denyIssueRequest(path, req, refusal, nowFn)
			return
		}
		closeNote := ""
		if strings.TrimSpace(req.OverrideReason) != "" {
			// The agent's reason is agent-written text like a comment body:
			// the same relay filter and attribution trailer apply.
			closeNote = c.relayBody(req.Agent, req.OverrideReason)
			if c.attributionTrailerOn() {
				closeNote = AppendTrailer(closeNote, meta)
			}
		}
		closedPR, err = c.closeIssue(ctx, req.Repo, req.Number, IssueCloseOptions{
			OverrideReason: req.OverrideReason,
			StateReason:    req.StateReason,
			CloseComment:   closeNote,
		})
		if err == nil {
			resp.OK = true
			resp.Number = req.Number
			if !closedPR {
				// A close that leaves has-open-pr, hive/partially-addressed,
				// hive/verified-open or stage state behind contradicts the
				// closed issue (hivecommons/crux#175). Provenance labels
				// (agent/*, kind/*) stay.
				c.stripStaleVerifiedCloseLabels(ctx, req.Repo, req.Number)
			}
		}
	default: // "issue"
		var res CreateIssueResult
		createLabels, createBody, d := c.issueCreateLabels(ctx, req, body)
		if d.Active {
			issueDecisionDowngrade = d
		}
		if req.NeedsDecision && !issueDecisionDowngrade.Active && len(req.BlockedBy) == 0 {
			if n := c.askFoldTarget(ctx, req.Repo, 0, req.Title+"\n"+createBody); n > 0 {
				req.BlockedBy, askFoldedInto = []int{n}, n
				createBody = appendAskFoldNote(createBody, n)
			}
		}
		// A declared parent/blocked-by makes the request a distinct DAG node;
		// never fold it into a sibling that merely cites the same path (#16065).
		dagSkipReason := ""
		if req.Parent > 0 {
			dagSkipReason = "parent"
		} else if len(req.BlockedBy) > 0 {
			dagSkipReason = "blocked_by"
		}
		// issues.write_for_floor_tier: the models marker, and a note naming the
		// parts a weaker model would miss, go on a genuinely new work item
		// only (NewIssueBody). Never a refusal: the issue is always filed.
		tierVerdict := c.issueWritingFilingVerdict(req)
		res, err = c.createIssue(ctx, CreateIssueRequest{Repo: req.Repo, Title: req.Title, Body: issueOwnerStepBody(createBody, req.NeedsDecision && !issueDecisionDowngrade.Active, req.OwnerStep), Labels: createLabels, Origin: req.Agent, ConsolidateOpen: req.NoConsolidateReason == "", SkipSharedPathFold: dagSkipReason != "", NewIssueBody: tierVerdict.newIssueBody()})
		if err == nil && !res.AlreadyExisted && !res.Consolidated && !res.RejectedTwin {
			c.recordIssueWritingIncomplete(req, meta, res.Number, tierVerdict)
		}
		if req.NoConsolidateReason != "" {
			resp.ConsolidationSkippedReason = req.NoConsolidateReason
			c.logger.Info("issue-request watcher: consolidation skipped at the caller's request",
				slog.String("repo", req.Repo), slog.String("reason", req.NoConsolidateReason), slog.String("agent", req.Agent))
		} else if dagSkipReason != "" && err == nil && !res.Consolidated && !res.AlreadyExisted && !res.RejectedTwin {
			// Only a genuine create reports the skip: an exact-title reuse or
			// a rejected twin still applies, and the result must not claim
			// both a fold and a skipped fold.
			resp.ConsolidationSkippedReason = dagSkipReason
			c.logger.Info("issue-request watcher: file-set and component folds skipped, request declares DAG placement",
				slog.String("repo", req.Repo), slog.String("reason", dagSkipReason), slog.String("agent", req.Agent))
		}
		if err == nil && res.RejectedTwin {
			// Terminal, not retried: a maintainer already rejected this
			// finding, and no amount of retrying changes their verdict
			// (#6463). The result names the closed issue so the agent reads
			// the rebuttal instead of rephrasing the finding next kick.
			resp.OK = false
			resp.RejectedDuplicate = true
			resp.Number = res.Number
			resp.URL = res.URL
			resp.Error = fmt.Sprintf("not filed: a maintainer closed issue #%d (%s) as %q over the same file references within the last 30 days; do not re-file this finding — read the closure rationale and record the rejection instead", res.Number, res.URL, res.RejectedReason)
			c.recordWriteAudit(AuditActionAgentIssueRejectedDuplicate, meta,
				WriteTarget{Repo: req.Repo, Number: res.Number},
				"url", res.URL)
			c.writeIssueResult(path, resp)
			_ = os.Remove(path)
			c.issueClearRetry(path)
			c.logger.Info("issue-request watcher: create refused, maintainer-rejected twin exists",
				slog.String("repo", req.Repo), slog.Int("closed_issue", res.Number),
				slog.String("state_reason", res.RejectedReason), slog.String("agent", req.Agent))
			return
		}
		if err == nil {
			resp.OK = true
			resp.Number = res.Number
			resp.URL = res.URL
			resp.AlreadyExisted = res.AlreadyExisted
			resp.Consolidated = res.Consolidated
			resp.ConsolidatedReason = res.FoldReason
			if res.Consolidated && res.FoldRecorded {
				c.recordIssueFold(meta, req.Repo, req.Title, res)
			}
			// Best-effort GitHub sub-issue link (#9435): the child issue is
			// already created at this point, so a link failure (parent
			// missing, already at GitHub's sub-issue cap, transient API
			// error, …) is logged and surfaced in the result but never turns
			// a successful create into a failure or a retry.
			if req.Parent > 0 && !res.Consolidated && res.ID > 0 {
				parentRepo := c.crossRepoParent(req)
				linkRepo := req.Repo
				if parentRepo != "" {
					linkRepo = parentRepo
				}
				if linkErr := c.AddSubIssue(ctx, linkRepo, req.Parent, res.ID); linkErr != nil {
					resp.ParentLinkError = linkErr.Error()
					c.logger.Warn("issue-request watcher: sub-issue link failed, issue still created",
						slog.String("repo", req.Repo), slog.Int("number", res.Number),
						slog.Int("parent", req.Parent), slog.String("error", linkErr.Error()))
				} else {
					resp.ParentLinked = true
					// #9840: remember that the relay made this link, so the
					// child may inherit the parent's acknowledgement. Only
					// relay-made links are recorded; a sub-issue link anyone
					// adds later in the GitHub UI confers nothing.
					childOwner, childRepo := c.splitRepo(req.Repo)
					if recErr := RecordSplitParentRef("", childOwner+"/"+childRepo, res.Number, parentRepo, req.Parent, req.Agent); recErr != nil {
						c.logger.Warn("issue-request watcher: sub-issue linked but split-parent ledger write failed; child will not inherit acknowledgement",
							slog.String("repo", req.Repo), slog.Int("number", res.Number),
							slog.Int("parent", req.Parent), slog.String("error", recErr.Error()))
					}
				}
			}
			// Decompose-time bundle stamp (hivecommons/hive#22364): the child
			// just filed joins a family, so the family's grouping is ruled now,
			// on the root, and the dispatch-time bundler has the consolidator's
			// instruction from the moment the children exist. Best-effort like
			// the sub-issue link above: never a failure of the create.
			if req.Parent > 0 && !res.Consolidated {
				stamped, stampErr := c.stampRootBundleDirective(ctx, req)
				switch {
				case stampErr != nil:
					resp.RootBundleDirectiveError = stampErr.Error()
					c.logger.Warn("issue-request watcher: could not stamp the bundle directive on the root",
						slog.String("repo", req.Repo), slog.Int("parent", req.Parent),
						slog.String("agent", req.Agent), slog.String("error", stampErr.Error()))
				case stamped != "":
					resp.RootBundleDirective = stamped
					c.logger.Info("issue-request watcher: stamped the decompose-time bundle directive on the root",
						slog.String("repo", req.Repo), slog.Int("parent", req.Parent),
						slog.String("directive", stamped), slog.String("agent", req.Agent))
				}
				// Actor trail (hivecommons/hive#22377 follow-up): the child
				// was split out by the filing agent, so the monitor and the
				// PR note can name the decomposer next to the claimer.
				rootRepo := req.Repo
				if pr := c.crossRepoParent(req); pr != "" {
					rootRepo = pr
				}
				c.recordActorTrail(req.Repo, res.Number, claims.TrailEntry{
					Stage: claims.TrailStageFiled, Role: claims.TrailRoleDecomposer, Actor: req.Agent,
					At: nowFn(), RootRepo: rootRepo, Root: req.Parent,
				})
			}
			// Best-effort GitHub "blocked by" links (#9839), same contract as
			// the parent link: never a failure of the create.
			if len(req.BlockedBy) > 0 && !res.Consolidated && res.Number > 0 {
				resp.BlockedByLinked, resp.BlockedByErrors = c.linkBlockedBy(ctx, req.Repo, res.Number, req.BlockedBy)
				for _, e := range resp.BlockedByErrors {
					c.logger.Warn("issue-request watcher: blocked-by link failed, issue still created",
						slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("blocker", e))
				}
			}
			if req.Claim {
				resp.Claimed, resp.ClaimError = c.claimCreatedIssue(ctx, req, authz, fileUID, res, meta, nowFn)
			}
		}
	}

	if err != nil {
		resp.OK = false
		resp.Error = err.Error()
		c.failIssueRequest(path, req, kind, resp, err, nowFn)
		return
	}

	if startSignal != "" {
		c.notifyAgentStart(req.Agent, req.Repo, req.Number, startSignal)
	}

	// The agent gave the issue back in its own comment: release its claim now
	// instead of at the end of the claim's TTL. Read req.Body, not the posted
	// text, where the command is escaped (hivecommons/hive#25645).
	if kind == "comment" && c.issueClaimRelease != nil && agentUnclaimLine.MatchString(req.Body) {
		if c.issueClaimRelease(req.Repo, req.Number, req.Agent) {
			c.logger.Info("issue-request watcher: agent released its own issue claim",
				slog.String("repo", req.Repo), slog.Int("number", req.Number), slog.String("agent", req.Agent))
		}
	}

	// Notify agent activity hook for all successful relay writes.
	// This drives the dashboard's responsive agent-list indicators (hivecommons/hive#22386).
	c.notifyAgentActivity(req, kind, resp, nowFn())

	// Session taint (#18987), observe only. Recorded once per relay write
	// that completed, after every refusal, retry and dedupe gate, so the
	// would-act data never describes an action the hive then refused or
	// retried. A reused issue or comment published nothing new and is
	// skipped. The enforcement phases move this check before the write.
	if !resp.AlreadyExisted {
		switch kind {
		case "issue":
			c.observeSessionTaint(ctx, req.Agent, sessiontaint.SinkRelayIssue, req.Repo)
		case "comment":
			c.observeSessionTaint(ctx, req.Agent, sessiontaint.SinkRelayComment, req.Repo)
		}
	}

	action := AuditActionAgentIssueCreated
	switch kind {
	case "comment":
		action = AuditActionAgentCommentCreated
	case "claim":
		action = AuditActionIssueClaimed
	case "close":
		action = AuditActionIssueClosed
	case "label":
		action = AuditActionAgentLabelApplied
	case "request_review":
		action = AuditActionAgentReviewRequested
	case "edit_pr":
		action = AuditActionAgentPREdited
	}
	extra := []string{
		"url", resp.URL,
		"reused", strconv.FormatBool(resp.AlreadyExisted),
		"consolidated", strconv.FormatBool(resp.Consolidated),
		"override_reason", req.OverrideReason,
	}
	if resp.RedirectedFrom > 0 {
		extra = append(extra, "redirected_from", strconv.Itoa(resp.RedirectedFrom))
	}
	if kind == "comment" && req.NeedsDecision && !issueDecisionDowngrade.Active {
		extra = append(extra, "parked", c.needsDecisionLabel())
	}
	if kind == "comment" && req.WithdrawDecision {
		extra = append(extra, "withdrew_park", c.needsDecisionLabel())
	}
	if askFoldedInto > 0 {
		extra = append(extra, "folded_into", strconv.Itoa(askFoldedInto))
	}
	if kind == "label" {
		extra = []string{
			"added", strings.Join(resp.LabelsAdded, " "),
			"removed", strings.Join(resp.LabelsRemoved, " "),
		}
	}
	if kind == "request_review" {
		extra = []string{
			"reviewers", strings.Join(resp.ReviewersRequested, " "),
			"team_reviewers", strings.Join(resp.TeamReviewersRequested, " "),
			"already_pending", strings.Join(append(append([]string{}, resp.ReviewersAlreadyPending...), resp.TeamReviewersAlreadyPending...), " "),
		}
	}
	if kind == "edit_pr" {
		extra = []string{"edited", strings.Join(resp.Edited, " ")}
		if editPRBodySHA != "" {
			extra = append(extra, "body_sha256", editPRBodySHA)
		}
	}
	if closedPR {
		// The number was a pull request: this is the hive closing a PR
		// without merging it, counted apart from issue closes.
		action = AuditActionPRClosed
		extra = append(extra, "path", PRAuditPathRelay)
	}
	c.recordWriteAudit(action, meta, WriteTarget{Repo: req.Repo, Number: resp.Number}, extra...)
	if issueDecisionDowngrade.Lane != "" {
		c.recordWriteAudit(AuditActionAgentIssueDecisionResolved, meta, WriteTarget{Repo: req.Repo, Number: resp.Number},
			"policy", "workflows-handoff", "lane", issueDecisionDowngrade.Lane)
	} else if issueDecisionDowngrade.SelfPush {
		c.recordWriteAudit(AuditActionAgentIssueDecisionResolved, meta, WriteTarget{Repo: req.Repo, Number: resp.Number},
			"policy", "workflows-self-push", "lane", req.Agent)
	} else if issueDecisionDowngrade.OwnPR > 0 {
		c.recordWriteAudit(AuditActionAgentIssueDecisionResolved, meta, WriteTarget{Repo: req.Repo, Number: resp.Number},
			"policy", "own-open-pr", "pr", strconv.Itoa(issueDecisionDowngrade.OwnPR))
	} else if issueDecisionDowngrade.Active {
		c.recordWriteAudit(AuditActionAgentIssueDecisionResolved, meta, WriteTarget{Repo: req.Repo, Number: resp.Number},
			"policy", decisionpolicy.PolicyResolve, "question", issueDecisionDowngrade.Question)
	}
	c.writeIssueResult(path, resp)
	_ = os.Remove(path)
	c.issueClearRetry(path)
	if kind == "comment" && !resp.AlreadyExisted {
		// A deferral on a PR is a decision the activity monitor shows
		// ("Deferred · waiting on #N"), not an absence of pickup (#17347).
		c.recordPRDeferral(ctx, req, meta, resp.URL)
		c.notifyAgentAction(AgentAction{Agent: req.Agent, Kind: AgentActionComment, Repo: req.Repo, Number: resp.Number, At: nowFn()})
	}
	c.logger.Info("issue-request watcher: request completed",
		slog.String("repo", req.Repo), slog.String("kind", kind),
		slog.Int("number", resp.Number), slog.Bool("reused", resp.AlreadyExisted),
		slog.Bool("consolidated", resp.Consolidated),
		slog.String("agent", req.Agent))
}

// claimIssueForAgent is the write half of a claim, shared by the "claim"
// request and an "issue" request with Claim set. It first asks the ledger to
// record the claim atomically (IssueClaimCommit), then applies a namespaced
// ownership label (App bots can't be assignees), journaled against a fresh
// read so a second claim on an issue whose earlier label lapsed is written,
// not replayed (hivecommons/hive#12512). The stage — stage/020-claimed when
// the in-progress mark is on; 030 needs PR evidence — is a fact for the
// stage engine (see issue_inprogress.go).
func (c *Client) claimIssueForAgent(ctx context.Context, repo string, number int, agent string, nowFn func() time.Time) error {
	// The ledger is the atomic guard, and it runs BEFORE any forge write.
	// Autoscaled replicas of one lane (scanner, scanner-2, scanner-4 …) share
	// one demand snapshot, so two can see the same issue as free. The loser
	// must not write an ownership label or a stage: that label used to be the
	// only record of its "claim", so the issue ended up with one label per
	// replica and two replicas worked it. The gate is serialised by the
	// ledger's mutex: it admits the agent a kick already listed, or lists an
	// unheld issue to the first claimant, so exactly one replica wins and the
	// other finds the sibling's listing and backs off.
	recorded := false
	if c.issueClaimCommit != nil {
		won, holder, err := c.issueClaimCommit(ctx, repo, number, agent)
		if err != nil {
			return err
		}
		if !won {
			return &IssueClaimRefusalError{Holder: holder}
		}
		recorded = holder != IssueClaimUnrecorded
	}
	ownership := c.claimOwnershipLabel(agent)
	if err := c.AddLabelsFresh(ctx, repo, number, ownership); err != nil {
		return err
	}
	if err := c.submitInProgressFact(ctx, repo, number, agent, nowFn()); err != nil {
		// The ownership label and the claim stage go on together: a stage
		// write that failed must not leave the issue wearing a claim's label
		// at stage/010-actionable (hivecommons/hive#24247). The ledger claim
		// recorded above still stands, and Activity Detail renders it.
		// The rollback gets a budget of its own (hivecommons/hive#24534): a
		// stage write that failed by timing out leaves ctx expired, and the
		// rollback would then fail every time without reaching GitHub.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), claimRollbackTimeout)
		rerr := c.RemoveLabelsFresh(rctx, repo, number, ownership) // writeback:solicited rollback of the ownership label this claim just wrote
		cancel()
		if rerr != nil {
			c.logger.Warn("issue-request watcher: claim label rollback after stage write failure failed",
				slog.String("repo", repo), slog.Int("number", number), slog.String("agent", agent), slog.String("error", rerr.Error()))
		}
		return err
	}
	c.markInProgressStarted(ctx, repo, number, agent, nowFn())
	if !recorded {
		// A ledger-recorded claim's OnClaimed hook releases the marker
		// (cmd/hive githubClaimHooks). With no guard, or a guard that ran
		// without a ledger (claims disabled), no hook fires and this claim
		// is final here.
		c.ReleaseFiledForHelpForClaim(ctx, repo, number, agent)
	}
	return nil
}

// claimCreatedIssue claims the issue an "issue" request with Claim set just
// created (hivecommons/hive#17299), under the same authorization, allowlist
// and start gate as a "claim" request, then takes `help wanted` off: an
// issue its filer is working is not open for outside help. The create has
// already happened, so a failure never fails or retries the request; it is
// returned as the result's claim_error.
func (c *Client) claimCreatedIssue(ctx context.Context, req IssueRequest, authz IssueRequestAuthorizer, fileUID int, res CreateIssueResult, meta InvocationMeta, nowFn func() time.Time) (bool, string) {
	fail := func(why string) (bool, string) {
		c.logger.Warn("issue-request watcher: issue created but not claimed",
			slog.String("repo", req.Repo), slog.Int("number", res.Number),
			slog.String("agent", req.Agent), slog.String("reason", why))
		return false, "issue created but not claimed: " + why
	}
	if res.Consolidated {
		return fail(fmt.Sprintf("the request was folded into existing issue #%d as a comment; claim that issue with `hive-open-issue claim` if it is yours to work", res.Number))
	}
	if res.Number <= 0 {
		return fail("the create returned no issue number")
	}
	if strings.TrimSpace(req.Agent) == "" {
		return fail("the request names no agent")
	}
	if authz == nil {
		return fail("no authorizer configured (fail closed)")
	}
	if err := authz(req.Agent, fileUID, "claim"); err != nil {
		return fail(err.Error())
	}
	if reason, refused := c.refuseWrite(req.Agent, WriteOpClaim, req.Repo, res.Number); refused {
		return fail(reason)
	}
	reason, err := c.IssueStartBlockReason(ctx, req.Repo, res.Number, req.Agent)
	if err != nil {
		return fail(err.Error())
	}
	if reason != "" {
		return fail("issue claim refused: " + reason)
	}
	// The hub's ledger records the claim from this signal (SetAgentStartHook)
	// BEFORE the labels are written, so the atomic gate in claimIssueForAgent
	// sees the claim this request is about to record. It is not the plain
	// `claim` signal: the hub only ledgers a start on an issue a kick listed
	// to the agent, and nothing listed an issue the agent itself just filed,
	// so this signal says "treat the filing as the listing".
	c.notifyAgentStart(req.Agent, req.Repo, res.Number, AgentStartSignalFiledClaim)
	if err := c.claimIssueForAgent(ctx, req.Repo, res.Number, req.Agent, nowFn); err != nil {
		return fail(err.Error())
	}
	if err := stripHelpWanted(ctx, c, req.Repo, res.Number); err != nil {
		c.logger.Warn("issue-request watcher: claimed new issue but removing help wanted failed",
			slog.String("repo", req.Repo), slog.Int("number", res.Number), slog.String("error", err.Error()))
	}
	c.recordWriteAudit(AuditActionIssueClaimed, meta, WriteTarget{Repo: req.Repo, Number: res.Number}, "url", res.URL)
	return true, ""
}

type issueDecisionDowngrade struct {
	Active   bool
	Question string
	Note     string
	// Lane is set when the park is a workflow-only change handed to the
	// lane that can push it (workflowsHandoff), not a decision the hive took.
	Lane string
	// SelfPush is set when the parking lane's own token can push the
	// workflow change and the installation grants it (workflowsHandoff):
	// the park is refused and the issue stays with that lane.
	SelfPush bool
	// OwnPR is the hive's own open pull request that already closes the issue
	// (ownOpenPRDecisionDowngrade): the park is refused in its favour and no
	// decision was taken.
	OwnPR int
}

// workflows reports a workflow-only park the relay did not park: handed to
// another lane, or refused because the lane can push it itself.
func (d issueDecisionDowngrade) workflows() bool { return d.Lane != "" || d.SelfPush }

// A typed owner step (e.g. a release) proposes an action only a person
// with owner credentials can take, so it is owner-only by construction and
// never downgraded to a hive-taken decision, whatever the policy.
func (c *Client) issueDecisionDowngradeForCreate(ctx context.Context, req IssueRequest, body string) issueDecisionDowngrade {
	if !req.NeedsDecision || req.OwnerStep != nil || !hiveIssueRequestActor(req.Agent, req.Labels) {
		return issueDecisionDowngrade{}
	}
	if d := c.workflowsHandoff(ctx, req.Agent, req.Repo, req.Title, body); d.Active {
		return d
	}
	return c.issueDecisionDowngrade(req.Title, body)
}

// issueDecisionDowngradeForComment classifies a `comment --needs-decision`
// park on an existing issue. A comment always carries its own text, so the
// classification reads the comment body rather than the issue.
func (c *Client) issueDecisionDowngradeForComment(ctx context.Context, req IssueRequest, body string) issueDecisionDowngrade {
	if !req.NeedsDecision || req.OwnerStep != nil || !hiveIssueRequestActor(req.Agent, req.Labels) {
		return issueDecisionDowngrade{}
	}
	if d := c.workflowsHandoff(ctx, req.Agent, req.Repo, "", body); d.Active {
		return d
	}
	if d := c.issueDecisionDowngrade("", body); d.Active {
		return d
	}
	return c.ownOpenPRDecisionDowngrade(ctx, req.Repo, req.Number, "", body)
}

func (c *Client) issueDecisionDowngradeForLabel(ctx context.Context, req IssueRequest, addLabels []string) (issueDecisionDowngrade, error) {
	if !hiveIssueRequestActor(req.Agent, addLabels) {
		return issueDecisionDowngrade{}, nil
	}
	if decisionpolicy.EffectivePolicy(c.getAgentIssueDecisionPolicy()) == decisionpolicy.PolicyEscalate {
		return issueDecisionDowngrade{}, nil
	}
	text := strings.TrimSpace(req.Body)
	if text == "" {
		owner, name := c.splitRepo(req.Repo)
		issue, _, err := c.client.Issues.Get(ctx, owner, name, req.Number)
		if err != nil {
			return issueDecisionDowngrade{}, fmt.Errorf("checking issue decision policy: %w", err)
		}
		text = strings.TrimSpace(issue.GetTitle() + "\n" + issue.GetBody())
	}
	if d := c.issueDecisionDowngrade("", text); d.Active {
		return d, nil
	}
	return c.ownOpenPRDecisionDowngrade(ctx, req.Repo, req.Number, "", text), nil
}

func (c *Client) issueDecisionDowngrade(title, body string) issueDecisionDowngrade {
	if decisionpolicy.EffectivePolicy(c.getAgentIssueDecisionPolicy()) == decisionpolicy.PolicyEscalate {
		return issueDecisionDowngrade{}
	}
	text := strings.TrimSpace(title + "\n" + body)
	if !decisionpolicy.ResolvesWithoutHuman(text) {
		return c.oneRuleDecisionDowngrade(title, body)
	}
	question := decisionQuestionSummary(title, body)
	return issueDecisionDowngrade{Active: true, Question: question, Note: hiveDecisionDowngradeNote(question)}
}

func hiveIssueRequestActor(agent string, labels []string) bool {
	if strings.TrimSpace(agent) != "" {
		return true
	}
	for _, label := range labels {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(label)), "agent/") {
			return true
		}
	}
	return false
}

func decisionQuestionSummary(title, body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(strings.Trim(line, "*#>- "))
		lower := strings.ToLower(trimmed)
		for _, prefix := range []string{"question:", "decision:", "decision needed:", "what to decide:", "maintainer question:"} {
			if strings.HasPrefix(lower, prefix) {
				return strings.TrimSpace(trimmed[len(prefix):])
			}
		}
	}
	if strings.TrimSpace(title) != "" {
		return strings.TrimSpace(title)
	}
	for _, line := range strings.Split(body, "\n") {
		if trimmed := strings.TrimSpace(strings.Trim(line, "*#>- ")); trimmed != "" {
			return trimmed
		}
	}
	return "non-risk engineering question"
}

func appendHiveDecisionTaken(body, question string) string {
	line := "Decision taken by hive: Hive did not park this: engineering decision taken by hive — " + question + ". Owner may override with `/hive hold` or `needs-human`."
	body = strings.TrimRight(body, "\n")
	if body == "" {
		return line
	}
	if strings.Contains(body, "Decision taken by hive:") {
		return body
	}
	return body + "\n\n" + line
}

func hiveDecisionDowngradeNote(question string) string {
	return "Hive did not park this: engineering decision taken by hive — " + question + ". Owner may override with `/hive hold` or `needs-human`."
}

// dedupeTrackerTitlePrefix is the exact title opener of the dedupe agent's
// rolling checklist. Together with the agent/dedupe lane label it identifies a
// dedupe tracker; the body check below keeps a single actionable fix filed
// under that title from being buried as a tracker.
const dedupeTrackerTitlePrefix = "[dedupe] triage:"

// isDedupeTrackerRequest reports whether req is the dedupe agent's rolling
// tracker: the agent/dedupe lane, the exact `[dedupe] triage:` title opener,
// and a dedupe-checklist body that carries more than one task line. A body
// with one task line is one actionable change, not a tracker, so it
// classifies normally and is not buried.
func isDedupeTrackerRequest(req IssueRequest, body string) bool {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.Title)), dedupeTrackerTitlePrefix) {
		return false
	}
	if !issueHasLabel(req.Labels, dedupeAgentLabelName) {
		return false
	}
	if _, _, ok := parseDedupeChecklist(body); !ok {
		return false
	}
	return dedupeChecklistTaskLineCount(body) > 1
}

// dedupeChecklistTaskLineCount counts the checkbox task lines of a dedupe
// checklist body, ticked or open.
func dedupeChecklistTaskLineCount(body string) int {
	n := 0
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		if dedupeTaskLineDonePattern.MatchString(line) || dedupeTaskLineOpenPattern.MatchString(line) {
			n++
		}
	}
	return n
}

// issueCreateLabels is the label set and body a `needs_decision` issue
// request is created with: the configured decision park label, or — when
// the hive takes the engineering decision itself — stage/010-actionable in
// its place and the decision recorded in the body. The labels travel in
// the create call; the stage engine owns them from the first sweep on.
func (c *Client) issueCreateLabels(ctx context.Context, req IssueRequest, body string) (labels []string, createBody string, d issueDecisionDowngrade) {
	labels, createBody = req.Labels, body
	// Auto-filed noise classes are classified at filing time so they never
	// reach the decision inbox: a dedupe tracker is a rolling checklist the
	// hive works itself (the `triage/advisory` standing tracker), and an
	// operations-family infrastructure alert is operational work at 010.
	// Both drop a requested decision park; neither asks a person anything.
	if isDedupeTrackerRequest(req, createBody) {
		labels = removeDecisionParkLabels(labels, c.needsDecisionLabel())
		return appendLabelIfMissing(labels, dedupeAdvisoryLabelName), createBody, d
	}
	if operationalAlertTitle(req.Title) && isOperationalAlertFiler(req.Agent, req.Labels) {
		labels = removeDecisionParkLabels(labels, c.needsDecisionLabel())
		labels = appendLabelIfMissing(labels, operationsLaneLabelName)
		return appendLabelIfMissing(labels, stagelabels.Actionable.Label()), createBody, d
	}
	if hiveIssueRequestActor(req.Agent, req.Labels) && summaryAsksMaintainerDecision(body) {
		// A hive-filed issue whose Summary asks a maintainer to decide,
		// confirm or accept is parked on the configured decision label
		// (hivecommons/hive#21747). With --needs-decision the park is
		// never downgraded; without it, only an explicitly configured
		// "resolve" policy lifts it (hivecommons/hive#22304), and the
		// lift is recorded like any other downgrade: a Decision-taken
		// note in the body and the decision-resolved audit.
		if req.NeedsDecision || !c.summaryDecisionAskResolvedByPolicy(req.Title, body) {
			return appendLabelIfMissing(labels, c.needsDecisionLabel()), createBody, d
		}
		question := decisionQuestionSummary(req.Title, body)
		d = issueDecisionDowngrade{Active: true, Question: question, Note: hiveDecisionDowngradeNote(question)}
		return labels, appendHiveDecisionTaken(createBody, question), d
	}
	if !req.NeedsDecision {
		return labels, createBody, d
	}
	if d = c.issueDecisionDowngradeForCreate(ctx, req, createBody); d.Active {
		labels = removeDecisionParkLabels(labels, c.needsDecisionLabel())
		labels = appendLabelIfMissing(labels, stagelabels.Actionable.Label())
		if d.workflows() {
			if d.Lane != "" {
				labels = appendLabelIfMissing(labels, WorkflowsLaneLabel)
			}
			createBody = appendWorkflowsHandoff(createBody, d)
		} else {
			createBody = appendHiveDecisionTaken(createBody, d.Question)
		}
		return labels, createBody, d
	}
	return appendLabelIfMissing(labels, c.needsDecisionLabel()), createBody, d
}

func replaceDecisionParkWithActionable(labels []string, configured string) []string {
	labels = removeDecisionParkLabels(labels, configured)
	return appendLabelIfMissing(labels, stagelabels.Actionable.Label())
}

// partitionStageRequestLabels splits a `label` request's additions into the
// labels written as labels, the park label (if any) the request submits as
// a Parked fact, and whether it carries the downgrade's stage/010-actionable
// (an Unparked fact). The configured decision label and `needs-human` are
// both park labels AND labels the item wears (the engine does not write
// them), so they stay in the plain list too; the stage spellings (045, 085,
// 010) are the engine's alone.
func (c *Client) partitionStageRequestLabels(labels []string) (plain []string, park string, unpark bool) {
	configured := c.needsDecisionLabel()
	for _, label := range labels {
		name := strings.TrimSpace(label)
		if name == "" {
			continue
		}
		isPark := strings.EqualFold(name, configured) || strings.EqualFold(name, PRNeedsDecisionStageLabel) ||
			strings.EqualFold(name, NeedsDecisionStageLabel) || strings.EqualFold(name, issueNeedsHumanLabel)
		if isPark && park == "" {
			park = name
		}
		if strings.EqualFold(name, stagelabels.Actionable.Label()) {
			unpark = true
			continue
		}
		if stagelabels.IsStageLabel(strings.ToLower(name)) {
			continue
		}
		plain = append(plain, label)
	}
	return plain, park, unpark
}

func containsConfiguredDecisionParkLabel(labels []string, configured string) bool {
	configured = strings.TrimSpace(configured)
	for _, label := range labels {
		name := strings.TrimSpace(label)
		if configured != "" && strings.EqualFold(name, configured) {
			return true
		}
		if strings.EqualFold(name, PRNeedsDecisionStageLabel) {
			return true
		}
	}
	return false
}

// issueDecisionParkLabels are the decision-park spellings the resolve
// decision policy may downgrade to actionable. It is deliberately narrower
// than issueParkingLabels: needs-human and blocked are owner holds, not
// decisions Hive may take, so the downgrade must leave them in place for the
// reserved-label check to see.
var issueDecisionParkLabels = []string{NeedsDecisionStageLabel, legacyIssueNeedsDecisionStageLabel, issueNeedsDecisionLabel, issueNeedsDirectionLabel}

func removeDecisionParkLabels(labels []string, configured string) []string {
	out := labels[:0]
	for _, label := range labels {
		name := strings.TrimSpace(label)
		if name == "" {
			continue
		}
		if strings.EqualFold(name, strings.TrimSpace(configured)) {
			continue
		}
		drop := false
		for _, parking := range issueDecisionParkLabels {
			if strings.EqualFold(name, parking) {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, label)
		}
	}
	return out
}

// issueRequestWriteOp maps a validated issue-request kind to its write-surface
// operation name (#9587).
// commentRequestMayPark reports whether a comment request can take the
// comment branch's park path: a --blocked-on-pr target, or a not-agent-work
// verdict in the structured field or the body (raw or as relayed). It is
// decided on the request alone, before any GitHub call, so it is
// conservative: a verdict on a PR, or a blocked-on target that turns out
// settled, still counts.
func (c *Client) commentRequestMayPark(req IssueRequest) bool {
	if req.BlockedOnPR > 0 {
		return true
	}
	if _, ok := ParseBlockedArtifactMarker(req.Body); ok {
		return true
	}
	if _, ok := notAgentWorkVerdictFor(req, req.Body); ok {
		return true
	}
	_, ok := ParseNotAgentWorkMarker(c.relayBody(req.Agent, req.Body))
	return ok
}

func issueRequestWriteOp(kind string) string {
	switch kind {
	case "comment":
		return WriteOpComment
	case "claim":
		return WriteOpClaim
	case "close":
		return WriteOpCloseIssue
	case "label":
		return WriteOpLabel
	case "request_review":
		return WriteOpRequestReview
	case "edit_pr":
		return WriteOpEditPR
	default:
		return WriteOpCreateIssue
	}
}

func issueUnsubstitutedTemplatePlaceholder(text string) (string, bool) {
	return issueshape.UnsubstitutedTemplatePlaceholder(text)
}

func issueBodyHasMisEscapedNewlines(body string) bool {
	return issueshape.BodyHasMisEscapedNewlines(body)
}

// CommentFileReferenceError returns the refusal for a comment body that,
// once the gh-wrapper identity footer is set aside, is only an `@file`
// reference such as `@reply-6119971561.md` (hivecommons/hive#20789), and ""
// otherwise. The footer is stripped because a body relayed through the
// wrapper arrives with it appended, and the filename is still the whole of
// what the agent wrote. Every comment relay that posts without the wrapper
// (this watcher and the Forgejo spoke's forge request relay) calls it.
func CommentFileReferenceError(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if loc := attributionIdentityFooter.FindStringIndex(body); loc != nil {
		body = body[:loc[0]]
	}
	if !issueshape.FileReferenceBody(body) {
		return ""
	}
	return "comment request " + issueshape.FileReferenceMessage
}

// failIssueRequest is the retry path for a request whose GitHub call or
// lookup failed: a permanent failure is quarantined, anything else writes
// the result and leaves the file for the next tick with backoff until the
// stuck budget runs out.
func (c *Client) failIssueRequest(path string, req IssueRequest, kind string, resp IssueResponse, err error, nowFn func() time.Time) {
	if issueRequestFailureIsPermanent(err) {
		c.quarantineFailedIssueRequest(path, req, kind, "permanent failure", resp, nowFn)
		return
	}
	c.writeIssueResult(path, resp)
	if why := c.issueNoteFailure(path, kind, nowFn, err); why != "" {
		c.quarantineFailedIssueRequest(path, req, kind, why, resp, nowFn)
		return
	}
	c.logger.Warn("issue-request watcher: request failed, will retry with backoff",
		slog.String("repo", req.Repo), slog.String("kind", kind), slog.String("error", err.Error()))
	if issueRequestPaused(err) {
		// An operator pause is deliberate quiet, not a clogged queue.
		clearIssueRequestStuck(path)
		return
	}
	c.observeIssueRequestStuck(path, req.Repo, kind, err, nowFn())
}

func (c *Client) denyIssueRequest(path string, req IssueRequest, reason string, nowFn func() time.Time) {
	c.writeIssueResult(path, IssueResponse{OK: false, Error: "authorization denied: " + reason, At: nowFn().UTC().Format(time.RFC3339)})
	_ = os.Rename(path, path+".denied")
	c.issueClearRetry(path)
	c.logger.Warn("issue-request watcher: DENIED (policy)",
		slog.String("agent", req.Agent), slog.String("repo", req.Repo), slog.String("reason", reason))
}

func (c *Client) writeIssueResult(reqPath string, resp IssueResponse) {
	out := strings.TrimSuffix(reqPath, ".json") + ".result.json"
	if b, err := json.MarshalIndent(resp, "", "  "); err == nil {
		_ = writeRequestFile(out, b)
	}
}

// WriteIssueRequest drops a well-formed request file into dir (tests and
// in-process callers).
func WriteIssueRequest(dir string, req IssueRequest) (string, error) {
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

// CreateIssueResult is what CreateIssue returns.
type CreateIssueResult struct {
	Number int
	URL    string
	// ID is the issue's numeric database ID (distinct from Number, its
	// repo-scoped issue number). The sub-issues API takes this as
	// sub_issue_id, so callers linking a fresh child under a parent need it.
	ID int64
	// AlreadyExisted is true when an OPEN issue with the same exact title was
	// already present in the repo, so we returned it instead of creating a
	// duplicate. This makes the watcher's retry loop idempotent: a create that
	// succeeded server-side but crashed before the request file was consumed
	// (or an agent-side "timed out but actually created" ambiguity) never
	// yields a second issue.
	AlreadyExisted bool
	// RejectedTwin is true when no issue was created because a maintainer
	// recently closed an App-bot-filed issue with the same file-reference set
	// as not-planned/duplicate (#6463). Number/URL identify that closed issue
	// and RejectedReason carries its state_reason.
	RejectedTwin   bool
	RejectedReason string
	// Consolidated is true when no issue was created because an OPEN
	// App-bot-filed issue has the same file-reference set (#9376); the
	// finding was appended to it as a comment. AlreadyExisted is also true.
	Consolidated bool
	// FoldReason says what matched when Consolidated is set: "subject",
	// "file_set", "shared_refs", or "component:<path>" (#14360).
	FoldReason string
	// FoldRecorded is true when Consolidated and this call wrote the finding
	// onto the twin. A human-filed twin that already carries the
	// <!-- hive-finding-folded --> marker is reused silently (#11681): that
	// re-file is Consolidated but not FoldRecorded, so it is neither audited
	// nor counted as a fold (hivecommons/hive#24287).
	FoldRecorded bool
	// SameFileAs is the open issue CreateIssueRequest.FoldMatch refused to
	// fold into: it cites the same files but not the same finding, so a new
	// issue was created instead (#13906). 0 otherwise.
	SameFileAs int
	// SameFilePath is the path SameFileAs shares with this request when the
	// match was on one component path; "" for an equal file set, where every
	// cited path is shared.
	SameFilePath string
	// LabelsMissing lists the requested labels the create could not ensure
	// in the repository and filed the issue without (#25113). Nil when every
	// label was applied or when no issue was created.
	LabelsMissing []string
}

// CreateIssueRequest is what every hive issue-create path hands the central
// helper. Origin is required: it names the provenance label the issue carries:
// agent/<lane> for an agent lane, origin/<source> for a non-lane source. A
// label already in Labels that belongs to the non-lane origin family wins over
// Origin, and further origin/* entries are dropped.
type CreateIssueRequest struct {
	// Repo may be "owner/repo" or bare (owner defaults to the hive org).
	Repo   string
	Title  string
	Body   string
	Labels []string
	// Origin is the origin/<source> provenance source (without the prefix).
	// Agent-filed issues pass the agent name; it is reduced to its lane.
	Origin string
	// ConsolidateOpen turns on open-twin consolidation: a finding over the
	// same files as an open hive-filed issue is folded into it (#9376).
	ConsolidateOpen bool
	// RequireOpenLookup refuses to create when the open-issue lookup fails.
	// ExpectedOpenIssue pins an already previewed reuse to that open issue.
	RequireOpenLookup bool
	ExpectedOpenIssue int
	// SkipSharedPathFold suppresses the file-set, same-component and
	// canonical-subject folds (#16065) for a request that declares DAG
	// placement (--parent or --blocked-by): sibling children routinely share
	// a path and a title stem. createIssue sets it for a dedupe checklist too. The create's idempotency claim keys on the
	// exact title rather than the canonical stem for the same reason. The
	// exact-title and rejected-twin gates still apply.
	SkipSharedPathFold bool
	// FoldMatch, when set, narrows ConsolidateOpen: a file-set or
	// same-component twin is folded into only when FoldMatch accepts its
	// title and body. Sharing a file is not sharing a problem; a refused twin
	// is reported in CreateIssueResult.SameFileAs and the issue is created
	// (#13906). A canonical-subject match is gated the same way; an exact
	// title match is unaffected.
	FoldMatch func(title, body string) bool
	// IgnoreClosedTwin is a closed issue number the rejected-twin gate
	// (#6463) must not count as the twin. The review-backlog split sweep
	// files a folded finding out of a host that has just closed; a legacy
	// fold cited exactly the host's files, so a not_planned/duplicate host
	// would otherwise always be its own rejected twin and the split could
	// never be filed (#13914). The host's rejection is applied by the
	// caller's own eligibility rule; any other rejected twin still gates.
	IgnoreClosedTwin int
	// NewIssueBody, when set, rewrites the body of a genuinely new issue
	// only: it runs after the exact-title reuse, the rejected-twin gate and
	// the open-twin and component folds have all decided to create, so text
	// meant for a new issue never lands in a consolidation comment. The
	// relay uses it for the issues.write_for_floor_tier marker and note.
	NewIssueBody func(body string) string
}

// OriginLabel returns the provenance label this request resolves to: an
// existing origin/* label, else agent/<lane> for a known lane or
// origin/<Origin> for a non-lane source.
func (r CreateIssueRequest) OriginLabel() string {
	if label, ok := config.FirstOriginLabel(r.Labels); ok {
		return label
	}
	return config.OriginLabelForAgent(r.Origin)
}

// TitleFiler returns the agent or subsystem name the issue title is tagged
// with (`[<filer>] …`): the Origin's agent lane (`reviewer-2` → `reviewer`),
// else a non-lane origin/* label the caller chose (the convergence publisher
// filing through the forge seam), else the Origin source as written
// (`governor`, `selfreport`, `dashboard`), else the source of the resolved
// provenance label.
func (r CreateIssueRequest) TitleFiler() string {
	lane := config.OriginLaneFromAgent(r.Origin)
	if lane != "" && config.IsKnownOriginLane(lane) {
		return lane
	}
	for _, l := range r.Labels {
		if source := config.OriginSourceOf(l); source != "" && !config.IsKnownOriginLane(source) {
			return source
		}
	}
	if lane != "" {
		return lane
	}
	if source := config.OriginSourceOf(r.OriginLabel()); source != "" {
		return source
	}
	for _, l := range r.Labels {
		if source := config.OriginSourceOf(l); source != "" {
			return source
		}
	}
	return ""
}

// ErrOriginRequired is returned when a create carries no provenance label and
// names no Origin source.
var ErrOriginRequired = errors.New("CreateIssue: provenance is required (set Origin or pass an origin/* label)")

// CreateIssue creates an issue as the hive's App bot, ensuring requested labels
// exist first and deduping by exact open-issue title. Every issue gets
// exactly one provenance label (see CreateIssueRequest.Origin).
func (c *Client) CreateIssue(ctx context.Context, req CreateIssueRequest) (CreateIssueResult, error) {
	return c.createIssue(ctx, req)
}

// createIssue is the one create path. The agent issue-request watcher turns
// ConsolidateOpen on: agents file findings one at a time and cannot see each
// other's, so two findings about the same files become two issues, two PRs,
// and a merge conflict (#9376). Hive-internal callers (fleet report, review
// backlog, the convergence publisher through the forge seam, and the
// dashboard's ACMM gap issues) also turn it on.
func (c *Client) createIssue(ctx context.Context, req CreateIssueRequest) (CreateIssueResult, error) {
	return c.planOrCreateIssue(ctx, req, false)
}

// PreviewIssue runs the shared GitHub matching logic without creating an
// issue, changing labels, appending comments, or reserving a write claim.
// A zero Number with no error means the issue is eligible for creation.
func (c *Client) PreviewIssue(ctx context.Context, req CreateIssueRequest) (CreateIssueResult, error) {
	return c.planOrCreateIssue(ctx, req, true)
}

func (c *Client) planOrCreateIssue(ctx context.Context, req CreateIssueRequest, preview bool) (CreateIssueResult, error) {
	repo, title, body, consolidateOpen := req.Repo, req.Title, req.Body, req.ConsolidateOpen
	// A dedupe checklist cites every path its pairs touch, so a path fold
	// would bury the whole repo checklist in whichever finding shares one:
	// projectbluefin/actions#543, a data-loss bug, received the repo's
	// checklist as a "Folded finding" (10-24). It is filed on its own, like a
	// declared DAG node; an exact-title twin is still reused.
	if strings.Contains(body, dedupeChecklistMarkerPrefix) {
		req.SkipSharedPathFold = true
	}
	originLabel := req.OriginLabel()
	if originLabel == "" {
		return CreateIssueResult{}, ErrOriginRequired
	}
	labels := config.WithIssueOriginLabel(req.Labels, req.Origin)
	if c == nil || c.client == nil {
		return CreateIssueResult{}, ErrNoGitHubClient
	}
	owner, repoName := c.splitRepo(repo)
	// Before any API call: a structurally impossible repo (an unsubstituted
	// prompt placeholder like "<org>/<target-repo>") would otherwise cost a
	// dedupe lookup, one call per label, and a create — all 404 — and then be
	// retried on the watcher's backoff for up to 24h.
	if err := validateRepoRef(owner, repoName); err != nil {
		return CreateIssueResult{}, fmt.Errorf("CreateIssue: %w", err)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return CreateIssueResult{}, fmt.Errorf("CreateIssue: title is required")
	}
	// Every issue the hive files names its filer in the title (`[reviewer]
	// Review backlog (security): …`). Hive-internal filers and the watcher
	// both land here, so a caller cannot forget it; AgentIssueTitle is idempotent
	// for a title an agent already tagged, so a Spek publish's
	// `[spektacular] …` title keeps its producer tag.
	title = issueshape.AgentIssueTitle(req.TitleFiler(), title)
	// Same posture and same placement as validateRepoRef above: a request that
	// is still carrying its template cannot become a useful issue, and unlike a
	// bad repo ref it would SUCCEED, leaving a human to triage an empty report
	// (#7153). Checked before the dedupe lookup so a malformed title never
	// becomes the thing future filings dedupe against.
	if err := validateIssueTemplateFilled(title, body); err != nil {
		return CreateIssueResult{}, fmt.Errorf("CreateIssue: %w", permanentIssueRequestErrorf("%v", err))
	}
	if !preview {
		if leak, ok := c.scanCanaryText(title+"\n"+body, "hive-open-issue:"+repo); ok && c.canaryFailClosed {
			return CreateIssueResult{}, fmt.Errorf("ioscan canary leak detected: agent=%s source=%s", leak.Agent, leak.Source)
		}
	}
	title = logscrub.ScrubString(title)
	body = logscrub.ScrubString(body)

	// Per-repo path ignore list (#21574): a finding whose ONLY evidence is
	// out-of-scope paths is not filed. Checked before the dedupe lookup so a
	// suppressed finding costs no API call and never becomes a twin a later
	// legitimate finding folds into. A finding citing no files, or any single
	// in-scope file, is filed exactly as before.
	if refs := issueFileRefSet(title + "\n" + body); len(refs) > 0 {
		paths := make([]string, 0, len(refs))
		for p := range refs {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		if c.AllRepoPathsIgnored(repo, paths) {
			return CreateIssueResult{}, permanentIssueRequestErrorf(
				"every path this finding cites is on the repo's ignore_paths list (out of scope for this hive): %s", summarizePaths(paths))
		}
	}

	// Idempotency: list recent open issues and reuse an exact-title match.
	// Issues.ListByRepo is far fresher than the Search API (whose index can
	// lag minutes on GHE — useless against a 10s retry loop), but it can
	// still trail a create by seconds, so issues the current watcher pass
	// just created are checked ahead of the listing (#25187). The same scan also looks
	// for an open App-bot twin over the same file set, so consolidation
	// costs no extra API calls.
	var wantFiles map[string]bool
	if consolidateOpen {
		if len(c.hiveBotLogins()) > 0 {
			wantFiles = issueFileRefSet(title + "\n" + body)
		} else {
			// No App-bot identity (PAT auth, or app_slug unset): hive-filed
			// issues cannot be told from human ones, so twin, fold and
			// rejected-twin checks stay off rather than risk folding a
			// maintainer's issue. Say so instead of disabling silently.
			c.noBotIdentityWarned.Do(func() {
				c.logger.Warn("CreateIssue: no App-bot login configured, open-twin, component-fold and rejected-twin dedupe are disabled; set github.additional_bot_logins or use a GitHub App")
			})
		}
	}
	var fileSetTwin, componentTwin *gh.Issue
	var componentPath string
	var componentCount, componentClosed int
	var openComponent map[string]int
	var openComponentOldest map[string]*gh.Issue
	// A request that is itself a decision park may fold into the parked issue
	// its own lane already filed over the same files (#26428).
	parkedAsk := labelPresent(labels, c.needsDecisionLabel()) || labelPresent(labels, NeedsDecisionStageLabel)
	scan, err := c.scanOpenIssues(ctx, owner, repoName, title, body, wantFiles, originLabel, parkedAsk, req.FoldMatch)
	// A canonical-subject match is only as specific as the stem left after
	// stripping: every "Review backlog (<perspective>): …" title canonicalises
	// to the same stem, so FoldMatch gates it like a file-set or component
	// twin (#13906). The scan already applies that rule; this is a backstop.
	// An exact-title match is the same finding and stays unguarded.
	if err == nil && scan.subject != nil && req.FoldMatch != nil &&
		!issueshape.SameTitle(scan.subject.GetTitle(), title) &&
		!req.FoldMatch(scan.subject.GetTitle(), scan.subject.GetBody()) {
		scan.subject = nil
	}
	// A declared DAG node keeps only the exact-title match: sibling children
	// of one decomposition share a title stem ("<RFC>: child A/B") as readily
	// as they share a path (#16065).
	if err == nil && scan.subject != nil && req.SkipSharedPathFold &&
		!exactIssueTitleMatch(scan.subject.GetTitle(), title) {
		scan.subject = nil
	}
	if err != nil {
		if isRetryableGitHubError(err) {
			return CreateIssueResult{}, fmt.Errorf("CreateIssue: dedupe lookup failed with retryable error in %s/%s: %w", owner, repoName, err)
		}
		if preview || req.RequireOpenLookup || req.ExpectedOpenIssue != 0 {
			return CreateIssueResult{}, fmt.Errorf("CreateIssue: dedupe lookup failed in %s/%s: %w", owner, repoName, err)
		}
		c.logger.Warn("CreateIssue: dedupe lookup failed with terminal error, creating without dedupe",
			slog.String("repo", repoName), slog.String("reason_class", "terminal"), slog.String("error", err.Error()))
	} else if existing := scan.subject; existing != nil {
		if err := requireExpectedOpenIssue(req.ExpectedOpenIssue, existing.GetNumber()); err != nil {
			return CreateIssueResult{}, err
		}
		// A human-filed twin was not created by this hive, so the finding's
		// detail would otherwise vanish: leave it as a comment (#11576).
		if !preview && consolidateOpen && len(c.hiveBotLogins()) > 0 && !isHiveBotLogin(c.hiveBotLogins(), existing.GetUser().GetLogin()) {
			posted, err := c.commentOnHumanFiledTwin(ctx, owner, repoName, existing,
				subjectMatchFindingComment(title, body))
			if err != nil {
				return CreateIssueResult{}, err
			}
			return CreateIssueResult{Number: existing.GetNumber(), URL: existing.GetHTMLURL(), ID: existing.GetID(), AlreadyExisted: true, Consolidated: true, FoldReason: "subject", FoldRecorded: posted}, nil
		}
		c.logger.Info("CreateIssue: open issue with the same subject exists, reusing",
			slog.String("repo", repoName), slog.Int("number", existing.GetNumber()),
			slog.String("existing_title", existing.GetTitle()))
		return CreateIssueResult{Number: existing.GetNumber(), URL: existing.GetHTMLURL(), ID: existing.GetID(), AlreadyExisted: true}, nil
	} else {
		fileSetTwin = scan.fileSet
		componentTwin, componentPath, componentCount = scan.component, scan.componentPath, scan.componentCount
		openComponent, openComponentOldest = scan.componentCounts, scan.componentOldest
		if req.SkipSharedPathFold || findingBreaksBuild(title, body) {
			fileSetTwin, componentTwin, openComponent = nil, nil, nil
		}
	}

	// Rejected-finding gate (#6463): a maintainer who recently closed an
	// agent-filed issue over the same file set as not-planned/duplicate has
	// already answered this finding, however it is reworded this time. A
	// failed lookup files anyway — suppression only on positive evidence.
	if twin, err := c.findRejectedTwin(ctx, owner, repoName, title, body, req.IgnoreClosedTwin); err != nil {
		if preview || req.RequireOpenLookup {
			return CreateIssueResult{}, fmt.Errorf("CreateIssue: rejected-twin lookup failed in %s/%s: %w", owner, repoName, err)
		}
		c.logger.Warn("CreateIssue: rejected-twin lookup failed, proceeding to create",
			slog.String("repo", repoName), slog.String("error", err.Error()))
	} else if twin != nil {
		c.logger.Info("CreateIssue: refusing create, maintainer rejected an identical-file-set finding",
			slog.String("repo", repoName), slog.Int("closed_issue", twin.GetNumber()),
			slog.String("state_reason", twin.GetStateReason()))
		return CreateIssueResult{
			Number:         twin.GetNumber(),
			URL:            twin.GetHTMLURL(),
			RejectedTwin:   true,
			RejectedReason: twin.GetStateReason(),
		}, nil
	}

	// Open-twin consolidation (#9376): an open agent-filed issue over exactly
	// the same files already owns this work. A second issue would be picked up
	// by a second agent and become a second PR editing the same files, and
	// whichever merges first forces the other to rebase. Fold the finding into
	// the existing issue so one PR handles both.
	var sameFileAs int
	var sameFilePath string
	if fileSetTwin != nil && req.FoldMatch != nil && !req.FoldMatch(fileSetTwin.GetTitle(), fileSetTwin.GetBody()) {
		sameFileAs, fileSetTwin = fileSetTwin.GetNumber(), nil
	}
	if fileSetTwin != nil {
		if err := requireExpectedOpenIssue(req.ExpectedOpenIssue, fileSetTwin.GetNumber()); err != nil {
			return CreateIssueResult{}, err
		}
		if preview {
			return CreateIssueResult{Number: fileSetTwin.GetNumber(), URL: fileSetTwin.GetHTMLURL(), AlreadyExisted: true}, nil
		}
		comment := consolidatedFindingComment(title, body, wantFiles)
		recorded := true
		if !isHiveBotLogin(c.hiveBotLogins(), fileSetTwin.GetUser().GetLogin()) {
			posted, err := c.commentOnHumanFiledTwin(ctx, owner, repoName, fileSetTwin, comment)
			if err != nil {
				return CreateIssueResult{}, err
			}
			recorded = posted
		} else {
			item := c.WritebackItemForIssue(Issue{Number: fileSetTwin.GetNumber(), Author: safeGetLogin(fileSetTwin.GetUser()), Labels: issueLabelNames(fileSetTwin.Labels), CreatedAt: fileSetTwin.GetCreatedAt().Time})
			if d := c.WritebackAllowed(owner+"/"+repoName, item, writeback.KindGateComment, comment); !d.Allowed {
				return CreateIssueResult{}, fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
			}
			if err := c.CreateIssueComment(ctx, owner+"/"+repoName, fileSetTwin.GetNumber(), comment); err != nil { // writeback:gated
				return CreateIssueResult{}, fmt.Errorf("CreateIssue: consolidating into open issue #%d in %s/%s: %w", fileSetTwin.GetNumber(), owner, repoName, err)
			}
		}
		c.logger.Info("CreateIssue: consolidated finding into open issue over the same file set",
			slog.String("repo", repoName), slog.Int("number", fileSetTwin.GetNumber()),
			slog.String("existing_title", fileSetTwin.GetTitle()))
		return CreateIssueResult{Number: fileSetTwin.GetNumber(), URL: fileSetTwin.GetHTMLURL(), AlreadyExisted: true, Consolidated: true, FoldReason: "file_set", FoldRecorded: recorded}, nil
	}

	// Repeated owner ask without files (#28007): scanOpenIssues only sets
	// refTwin to a parked issue the hive's own bot filed for this lane.
	if twin := scan.refTwin; twin != nil && !req.SkipSharedPathFold && !findingBreaksBuild(title, body) &&
		(req.FoldMatch == nil || req.FoldMatch(twin.GetTitle(), twin.GetBody())) {
		if err := requireExpectedOpenIssue(req.ExpectedOpenIssue, twin.GetNumber()); err != nil {
			return CreateIssueResult{}, err
		}
		if preview {
			return CreateIssueResult{Number: twin.GetNumber(), URL: twin.GetHTMLURL(), AlreadyExisted: true}, nil
		}
		comment := repeatedAskComment(title, body, scan.refTwinShared)
		item := c.WritebackItemForIssue(Issue{Number: twin.GetNumber(), Author: safeGetLogin(twin.GetUser()), Labels: issueLabelNames(twin.Labels), CreatedAt: twin.GetCreatedAt().Time})
		if d := c.WritebackAllowed(owner+"/"+repoName, item, writeback.KindGateComment, comment); !d.Allowed {
			return CreateIssueResult{}, fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
		}
		if err := c.CreateIssueComment(ctx, owner+"/"+repoName, twin.GetNumber(), comment); err != nil { // writeback:gated
			return CreateIssueResult{}, fmt.Errorf("CreateIssue: adding a repeated ask to open issue #%d in %s/%s: %w", twin.GetNumber(), owner, repoName, err)
		}
		c.logger.Info("CreateIssue: added a repeated owner ask to the parked issue that already asks it",
			slog.String("repo", repoName), slog.Int("number", twin.GetNumber()))
		return CreateIssueResult{Number: twin.GetNumber(), URL: twin.GetHTMLURL(), AlreadyExisted: true, Consolidated: true, FoldReason: "shared_refs", FoldRecorded: true}, nil
	}

	// Same-component fold (#11239): exact file-set equality misses a stream
	// of variants against one file — each bypass cites the shared file plus
	// its own fixture or helper, so every set differs and every variant became
	// its own issue and PR. Once enough open agent-filed issues already cite a
	// path this finding also cites, the pattern is clear: fold the finding
	// into the oldest of them, which acts as the component's tracker.
	//
	// Open issues alone rarely reach the threshold in steady state: each
	// variant's PR merges and closes its issue before the next one is filed.
	// So when some open sibling exists but the open count falls short, App-bot
	// issues closed as completed within sameComponentClosedSiblingWindow count
	// too. The fold target is still the oldest OPEN sibling — a finding is
	// never folded into a closed issue, where nobody would act on it. With no
	// open sibling the finding files normally (no extra API call is made).
	// not_planned/duplicate closures never count: they belong to the
	// rejected-twin gate above.
	if componentTwin == nil && len(openComponent) > 0 {
		closed, err := c.recentlyCompletedComponentCounts(ctx, owner, repoName, wantFiles)
		if err != nil {
			c.logger.Warn("CreateIssue: recently-closed sibling lookup failed, folding on open issues only",
				slog.String("repo", repoName), slog.String("error", err.Error()))
		} else {
			componentTwin, componentPath, componentCount, componentClosed = pickFoldComponent(openComponent, closed, openComponentOldest)
		}
	}
	if componentTwin != nil && req.FoldMatch != nil && !req.FoldMatch(componentTwin.GetTitle(), componentTwin.GetBody()) {
		if sameFileAs == 0 {
			sameFileAs, sameFilePath = componentTwin.GetNumber(), componentPath
		}
		componentTwin = nil
	}
	if componentTwin != nil {
		if err := requireExpectedOpenIssue(req.ExpectedOpenIssue, componentTwin.GetNumber()); err != nil {
			return CreateIssueResult{}, err
		}
		if preview {
			return CreateIssueResult{Number: componentTwin.GetNumber(), URL: componentTwin.GetHTMLURL(), AlreadyExisted: true}, nil
		}
		if err := c.appendFoldedFinding(ctx, owner, repoName, componentTwin.GetNumber(),
			foldedComponentFindingComment(title, body, componentPath, componentCount, componentClosed)); err != nil {
			return CreateIssueResult{}, fmt.Errorf("CreateIssue: folding into open issue #%d in %s/%s: %w", componentTwin.GetNumber(), owner, repoName, err)
		}
		c.foldedTrackers.add(owner+"/"+repoName, componentTwin.GetNumber())
		c.logger.Info("CreateIssue: folded finding into the oldest open issue on the same component",
			slog.String("repo", repoName), slog.Int("number", componentTwin.GetNumber()),
			slog.String("path", componentPath), slog.Int("open_siblings", componentCount),
			slog.Int("recently_closed_siblings", componentClosed))
		return CreateIssueResult{Number: componentTwin.GetNumber(), URL: componentTwin.GetHTMLURL(), AlreadyExisted: true, Consolidated: true, FoldReason: "component:" + componentPath, FoldRecorded: true}, nil
	}

	if preview {
		return CreateIssueResult{}, nil
	}
	if err := requireExpectedOpenIssue(req.ExpectedOpenIssue, 0); err != nil {
		return CreateIssueResult{}, err
	}

	// Ensure labels exist. Retryable failures keep the whole request queued
	// because routing labels (agent/*) drive hive filtering, author-kind and
	// duplicate guards. Terminal label failures still degrade to unlabeled,
	// and so does any failure on a non-lane origin/* label: those origins are
	// never gates, so a label-API blip must not block the filing itself.
	var usable, missing []string
	for _, l := range labels {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if err := c.ensureCreateIssueLabel(ctx, owner, repoName, l); err != nil {
			if isRetryableGitHubError(err) && !IsOriginLabel(l) {
				return CreateIssueResult{}, fmt.Errorf("CreateIssue: could not ensure label %q in %s/%s due to retryable error: %w", l, owner, repoName, err)
			}
			reasonClass := "terminal"
			if isRetryableGitHubError(err) {
				reasonClass = "retryable"
			}
			c.logger.Warn("CreateIssue: could not ensure label, creating without it",
				slog.String("repo", repoName), slog.String("label", l), slog.String("reason_class", reasonClass), slog.String("error", err.Error()))
			missing = append(missing, l)
			continue
		}
		usable = append(usable, l)
	}

	if req.NewIssueBody != nil {
		body = req.NewIssueBody(body)
	}
	ghReq := &gh.IssueRequest{Title: gh.Ptr(title), Body: gh.Ptr(body)}
	if len(usable) > 0 {
		ghReq.Labels = &usable
	}
	var issue *gh.Issue
	claim := issueCreateClaimFor(owner+"/"+repoName, title, body, issueCreateNow(), req.SkipSharedPathFold)
	res, found := c.priorBucketIssueCreate(ctx, claim)
	if !found {
		create := func(ctx context.Context) (effects.Result, error) {
			var apiErr error
			issue, _, apiErr = c.client.Issues.Create(ctx, owner, repoName, ghReq)
			if apiErr != nil {
				if isDefiniteIssueRefusal(apiErr) {
					// GitHub understood and refused: the issue certainly
					// does not exist, so the journal must record NotApplied
					// (retry authorized) rather than Unknown (reconcile
					// first) — an Unknown left behind a 404 on a placeholder
					// repo fenced eleven identical requests for hours.
					return effects.Result{}, effects.NotApplied(apiErr)
				}
				return effects.Result{}, apiErr
			}
			return effects.Result{Provenance: issue.GetHTMLURL()}, nil
		}
		boundary := c.mutationBoundary()
		var err error
		res, err = effects.Execute(ctx, boundary, claim, create)
		if errors.Is(err, effects.ErrNeedsReconciliation) {
			res, err = c.reconcileIssueCreate(ctx, boundary, claim, owner, repoName, title, body, req.SkipSharedPathFold, create, err)
		}
		if err != nil {
			return CreateIssueResult{}, fmt.Errorf("creating issue in %s/%s: %w", owner, repoName, err)
		}
	}
	if issue == nil {
		// The mutation boundary replayed this create as already applied
		// (#11579): another filing of the same finding — same canonical
		// subject and file set, however the title was reworded (or, for a
		// declared DAG node, the same exact title, #16065) — landed
		// inside the idempotency window (this bucket or the previous one),
		// so the effect never ran and there is no API response. Hand back
		// the journaled issue rather than a zero number with a nil error; an
		// unparsable provenance is an error, never a fabricated result.
		number, parseErr := parseIssueNumberFromURL(res.Provenance)
		if parseErr != nil {
			return CreateIssueResult{}, fmt.Errorf("creating issue in %s/%s: replayed as already applied but recorded provenance %q is not an issue URL: %w", owner, repoName, res.Provenance, parseErr)
		}
		c.logger.Info("CreateIssue: create replayed as already applied, reusing the journaled issue",
			slog.String("repo", repoName), slog.Int("number", number))
		return CreateIssueResult{Number: number, URL: res.Provenance, AlreadyExisted: true, SameFileAs: sameFileAs, SameFilePath: sameFilePath}, nil
	}
	c.logger.Info("CreateIssue: issue created as the App bot",
		slog.String("repo", repoName), slog.Int("number", issue.GetNumber()))
	c.rememberCreatedIssue(ctx, owner, repoName, issue, title, body, usable, issueCreateNow())
	return CreateIssueResult{Number: issue.GetNumber(), URL: issue.GetHTMLURL(), ID: issue.GetID(), SameFileAs: sameFileAs, SameFilePath: sameFilePath, LabelsMissing: missing}, nil
}

func requireExpectedOpenIssue(expected, actual int) error {
	if expected != 0 && expected != actual {
		return fmt.Errorf("open issue match #%d changed; preview the gap again", expected)
	}
	return nil
}

// issueCreateUnknownTTL bounds how long an issue-create operation may sit
// unresolved (Planned/Unknown) in the mutation journal when reconciliation
// against GitHub keeps failing. Past it the entry is expired to NotApplied
// so the next attempt may run; the open-issue scan that precedes every
// create is the duplicate guard for that attempt. One hour outlasts any
// single GitHub incident while bounding how long identical requests can be
// fenced behind one ambiguous failure.
const issueCreateUnknownTTL = time.Hour

// exactIssueTitleMatch reports whether candidate is the same finding title as
// title, so the scan's exact-match gate and the DAG guard cannot drift.
func exactIssueTitleMatch(candidate, title string) bool {
	return candidate == title || issueshape.SameTitle(candidate, title) || reviewBacklogTitlesEqual(candidate, title)
}

// reconcileIssueCreate resolves an issue create the mutation journal holds as
// unresolved — an earlier attempt at the SAME logical operation errored
// ambiguously (network, 5xx) or was never acknowledged — from authoritative
// external state, then replays the create once. The authoritative state is
// the repo's open-issue list (fresher than Search, though it can still lag
// a create by seconds; the same scan createIssue runs before every create):
// an open twin by subject means the earlier attempt applied, and the
// journal records its URL without creating again;
// no twin means it did not, and the create retries under a fresh attempt.
//
// When the lookup itself fails the journal is asked to expire the entry if
// it is older than issueCreateUnknownTTL; a younger entry keeps the
// needs-reconciliation refusal (still wrapping effects.ErrNeedsReconciliation
// so the watcher counts the attempt and gives up after
// issueReconcileMaxAttempts).
//
// exactTitle mirrors CreateIssueRequest.SkipSharedPathFold (#16065): a
// declared DAG node counts only an exact-title twin as evidence that the
// earlier attempt applied, since a canonical-stem sibling is a different
// node, not this create.
func (c *Client) reconcileIssueCreate(ctx context.Context, boundary effects.Boundary, claim effects.Claim, owner, repoName, title, body string, exactTitle bool, create func(context.Context) (effects.Result, error), journalErr error) (effects.Result, error) {
	found, lookupErr := c.scanOpenIssues(WithRESTCaller(ctx, "hive:reconcile_issue_create"), owner, repoName, title, body, nil, "", false, nil)
	if lookupErr != nil {
		expired, expErr := effects.ExpireUnresolved(ctx, boundary, claim, issueCreateUnknownTTL)
		if expErr != nil {
			return effects.Result{}, fmt.Errorf("%w (reconciliation lookup failed: %v; expiry failed: %v)", journalErr, lookupErr, expErr)
		}
		// The boundary may already have expired the entry while refusing.
		expired = expired || errors.Is(journalErr, effects.ErrUnresolvedExpired)
		if !expired {
			return effects.Result{}, fmt.Errorf("%w (reconciliation lookup failed: %v)", journalErr, lookupErr)
		}
		c.logger.Warn("CreateIssue: unresolved create could not be reconciled and was expired past TTL; retrying",
			slog.String("repo", owner+"/"+repoName), slog.String("lookup_error", lookupErr.Error()))
		return effects.Execute(ctx, boundary, claim, create)
	}
	state := effects.ExternalState{}
	if existing := found.subject; existing != nil && (!exactTitle || exactIssueTitleMatch(existing.GetTitle(), title)) {
		state = effects.ExternalState{Applied: true, Provenance: existing.GetHTMLURL()}
	}
	if recErr := effects.Reconcile(ctx, boundary, claim, state); recErr != nil {
		return effects.Result{}, fmt.Errorf("%w (reconciliation failed: %v)", journalErr, recErr)
	}
	c.logger.Info("CreateIssue: reconciled unresolved create against the repo's open issues",
		slog.String("repo", owner+"/"+repoName), slog.Bool("applied", state.Applied), slog.String("url", state.Provenance))
	return effects.Execute(ctx, boundary, claim, create)
}

// issueCreateIdempotencyWindow bounds how long the mutation journal treats a
// second filing of the same finding as a replay of the first (#11579). The
// window exists to close the scan→create race — two agents whose dedupe scans
// both passed seconds apart — not to suppress a finding for good: a finding
// fixed, closed and genuinely re-introduced months later must file again,
// and the journal otherwise remembers an applied create forever. Within the
// window the open-issue scan and this key agree; past it the scan (open
// twins, rejected twins, same-component streams) is the only guard, as it
// was before.
const issueCreateIdempotencyWindow = 24 * time.Hour

// issueCreateNow is the clock the issue-create claims bucket on; tests pin
// it to place two filings on either side of a bucket boundary.
var issueCreateNow = time.Now

// scanOpenIssuesMaxPages bounds scanOpenIssues to the newest
// scanOpenIssuesMaxPages × 100 open issues (#11579, B.4). Agent-filed issues
// are recent by construction, and an unbounded scan of a busy repo would burn
// API budget on every create. The cost of the bound is known: in a repo with
// more open issues than the window, a tracker older than the window is
// invisible to the scan and a new variant files fresh. The guards that do not
// depend on the window are the rejected-twin gate (its own creator-filtered
// closed-issue query), the same-component fold (recently-closed siblings are
// queried separately) and the create claim (issueCreateClaim), which covers
// the scan→create race regardless of repo size.
const scanOpenIssuesMaxPages = 3

// issueCreateClaim is the effects claim guarding one issue create. It is
// keyed on the finding's canonical subject and file-reference set, not its
// exact title (#11579): a model-authored title varies between two agents
// filing the same finding seconds apart, so an exact-title key let both
// pass. The ledger claim (Target) serialises concurrent creators of one
// finding; the journal inputs make the second one a replay of the first.
//
// Body and labels are deliberately NOT inputs: the body is regenerated on
// every filing and the labels name the filing agent, and either would mint a
// fresh logical operation for what is the same finding. A title with no
// trustworthy canonical subject (see canonicalIssueSubject) and no file
// references falls back to the exact title, which is the pre-#11579 key.
func issueCreateClaim(repo, title, body string, now time.Time) effects.Claim {
	return issueCreateClaimFor(repo, title, body, now, false)
}

// issueCreateClaimFor is issueCreateClaim with the key selectable. With
// exactTitle set — a request that declares DAG placement
// (CreateIssueRequest.SkipSharedPathFold, #16065) — the subject is the exact
// title minus its `[<agent>]` tag, the same key the scan's exact-title gate
// compares on, rather than the canonical stem: sibling children "<RFC>:
// child A" and "<RFC>: child B" canonicalise alike and routinely cite the
// same file, so the canonical key would replay the second child's create as
// the first and hand back its sibling's number. The file set stays in the
// key so a retried create of one child is still a replay of itself.
func issueCreateClaimFor(repo, title, body string, now time.Time, exactTitle bool) effects.Claim {
	var subject string
	if exactTitle {
		subject = issueshape.StripAgentPrefix(title)
	} else {
		subject = canonicalIssueSubject(title)
	}
	if subject == "" {
		subject = strings.TrimSpace(title)
	}
	files := make([]string, 0)
	for f := range issueFileRefSet(title + "\n" + body) {
		files = append(files, f)
	}
	sort.Strings(files)
	fileSet := strings.Join(files, "\n")
	return effects.Claim{
		Repo:   repo,
		Kind:   effects.KindIssueCreate,
		Target: effects.StableDigest(subject, fileSet),
		Inputs: map[string]string{
			"subject": effects.StableDigest(subject),
			"files":   effects.StableDigest(fileSet),
			"window":  issueCreateIdempotencyBucket(now),
		},
	}
}

// issueCreateIdempotencyBucket is the issueCreateIdempotencyWindow-sized
// bucket now falls in, as a journal input: creates in the same bucket share a
// logical operation, creates in different buckets do not. Buckets are aligned
// to the Unix epoch (00:00Z for the 24h window), so two filings seconds apart
// can straddle a boundary; priorBucketIssueCreate covers that pair.
func issueCreateIdempotencyBucket(now time.Time) string {
	return strconv.FormatInt(now.UTC().Unix()/int64(issueCreateIdempotencyWindow/time.Second), 10)
}

// priorBucketIssueCreate reports the issue the previous idempotency bucket
// already journaled for claim's finding, if any (#11579). The bucket is
// epoch-aligned, so a filing at 23:59:59Z and its twin at 00:00:01Z are
// distinct logical operations and the journal's exact-ID replay alone would
// let the second one create. Probing the previous bucket's key — a read, no
// claim is taken and nothing runs — closes that straddle: any two filings
// less than issueCreateIdempotencyWindow apart are in the same bucket or in
// adjacent ones. A boundary that does not journal never reports a hit, so
// the create proceeds exactly as before.
func (c *Client) priorBucketIssueCreate(ctx context.Context, claim effects.Claim) (effects.Result, bool) {
	prior := claim
	prior.Inputs = make(map[string]string, len(claim.Inputs))
	for k, v := range claim.Inputs {
		prior.Inputs[k] = v
	}
	bucket, err := strconv.ParseInt(claim.Inputs["window"], 10, 64)
	if err != nil {
		return effects.Result{}, false
	}
	prior.Inputs["window"] = strconv.FormatInt(bucket-1, 10)
	res, ok := effects.LookupApplied(ctx, c.mutationBoundary(), prior)
	if !ok || strings.TrimSpace(res.Provenance) == "" {
		return effects.Result{}, false
	}
	return res, true
}

// issueURLPattern matches the "…/{owner}/{repo}/issues/{number}" tail of a
// GitHub issue URL, host-agnostic like prURLPattern.
var issueURLPattern = regexp.MustCompile(`[^/\s]+/[^/\s]+/issues/(\d+)`)

// parseIssueNumberFromURL extracts the issue number from a GitHub issue URL,
// the provenance the issue-create effect journals.
func parseIssueNumberFromURL(issueURL string) (int, error) {
	m := issueURLPattern.FindStringSubmatch(strings.TrimSpace(issueURL))
	if m == nil {
		return 0, fmt.Errorf("not a recognizable GitHub issue URL: %q", issueURL)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid issue number in URL %q", issueURL)
	}
	return n, nil
}

// openIssueMatches is what one scan of the recent open issues found.
type openIssueMatches struct {
	// subject is an exact-title match, else the oldest canonical-subject
	// match (see canonicalIssueSubject).
	subject *gh.Issue
	// fileSet is the oldest open issue (any author) whose file-reference set
	// equals the requested one. Only looked for when wantFiles is non-empty.
	fileSet *gh.Issue
	// refTwin is the oldest parked issue that asks the same owner decision as
	// a request that is itself a decision park, when neither cites a file:
	// they share refTwinShared item references (#28007).
	refTwin       *gh.Issue
	refTwinShared []string

	// component is the oldest App-bot-filed open issue citing componentPath,
	// a path the request also cites and that at least
	// sameComponentFoldThreshold such open issues cite (#11239).
	// componentCount is how many do.
	component      *gh.Issue
	componentPath  string
	componentCount int

	// componentCounts is, per non-ubiquitous path the request cites, how many
	// open App-bot-filed issues cite it; componentOldest is the oldest of
	// them. Kept so recently-closed siblings can top the counts up (#11239).
	componentCounts map[string]int
	componentOldest map[string]*gh.Issue
}

// sameComponentFoldThreshold is how many open App-bot-filed issues must
// already cite one path before a new finding citing it is folded into the
// oldest of them instead of filed (#11239). Below it, overlapping findings
// file normally: two issues touching one file is ordinary, a third is a
// stream.
const sameComponentFoldThreshold = 3

// highConfidenceFoldThreshold is the same threshold counted including the
// incoming finding (so one open sibling) for a high-confidence pair: the
// primary cited path is shared and the canonical subject tokens overlap
// heavily. Path-only overlap keeps sameComponentFoldThreshold.
const highConfidenceFoldThreshold = 2

// subjectOverlapMin is the Jaccard similarity of canonical subject tokens at
// which two titles count as the same finding.
const subjectOverlapMin = 0.6

// sameComponentClosedSiblingWindow is how far back an App-bot issue closed as
// completed still counts toward sameComponentFoldThreshold (#11239). Without
// it the count resets every time a variant's PR merges, and a one-bypass,
// one-issue, one-PR cadence never reaches the threshold.
const sameComponentClosedSiblingWindow = 14 * 24 * time.Hour

// sameComponentClosedMaxPages bounds the recently-closed sibling scan.
const sameComponentClosedMaxPages = 2

// ubiquitousFileRefs are paths so many unrelated findings mention in passing
// that sharing one says nothing about sharing a root cause.
//
// The list is static and ecosystem-level by design (#11579, B.5): it names
// files every repo has, not a given repo's own hot spots (a monolithic
// Containerfile, a renovate.json, a top-level config.yml). A repo-specific
// hot file therefore counts toward the same-component fold, so unrelated
// findings that each cite it alongside their real subject can be folded
// together once sameComponentFoldThreshold of them are open at once. The
// threshold is the mitigation: one or two shared citations never fold. A
// per-repo exclusion list is a config surface, deliberately out of scope
// here.
var ubiquitousFileRefs = map[string]bool{
	"README.md": true, "CHANGELOG.md": true, "CONTRIBUTING.md": true,
	"go.mod": true, "go.sum": true, "package.json": true, "package-lock.json": true,
	"pnpm-lock.yaml": true, "yarn.lock": true, "Cargo.toml": true, "Cargo.lock": true,
	"pyproject.toml": true, "requirements.txt": true,
}

// sharedCommandStems are the base names (without extension) of the generic
// project commands findings cite to say how they were measured or reproduced,
// e.g. scripts/coverage.sh. Findings about different files that all run the
// same coverage or lint command share nothing but the command, so it is not
// a component (#24892).
var sharedCommandStems = map[string]bool{
	"coverage": true, "test": true, "tests": true, "lint": true,
	"check": true, "ci": true, "build": true,
}

var sharedCommandExts = map[string]bool{".sh": true, ".bash": true, ".py": true}

func isUbiquitousFileRef(p string) bool {
	base := p[strings.LastIndex(p, "/")+1:]
	if ubiquitousFileRefs[base] {
		return true
	}
	if i := strings.LastIndex(base, "."); i > 0 {
		return sharedCommandExts[base[i:]] && sharedCommandStems[base[:i]]
	}
	return false
}

// scanOpenIssues scans up to the 3 most recent pages of open issues for an
// exact (whitespace-trimmed) title match, falling back to a canonical subject
// match so a finding re-filed with a different model-authored qualifier is
// recognised as the same finding. Exact matches win; otherwise the OLDEST
// canonical match that foldMatch accepts (any, when it is nil) is returned so
// repeats consolidate onto the original issue, not the newest copy. When
// wantFiles is non-empty the same pass also records the oldest open issue (bot-
// or human-filed) whose file-reference set equals it (#9376). Issues that cannot take a
// fold (see foldTargetEligible) are skipped for the file-set, pair and
// component matches, except that a request that is itself a decision park
// may still take the file-set fold into its own lane's parked twin
// (#26428). Bounded: agent-filed issues are recent by construction,
// and an unbounded scan of a busy repo would burn API budget on every create.
func (c *Client) scanOpenIssues(ctx context.Context, owner, repo, title, body string, wantFiles map[string]bool, originLabel string, parkedAsk bool, foldMatch func(title, body string) bool) (openIssueMatches, error) {
	wantCanonical := canonicalIssueSubject(title)
	botLogins := c.hiveBotLogins()
	wantPrimary, wantTokens := "", map[string]bool(nil)
	if len(wantFiles) > 0 {
		wantPrimary = primaryFileRef(title+"\n"+body, wantFiles)
		wantTokens = issueSubjectTokens(title)
	}
	var pairOldest *gh.Issue
	var found openIssueMatches
	// A parked ask that cites no file is matched on the issues and pull
	// requests it names instead. wantFiles is nil when consolidation is off.
	fullRepo := owner + "/" + repo
	var wantRefs map[string]bool
	if parkedAsk && wantFiles != nil && len(wantFiles) == 0 {
		wantRefs = citedItemRefs(fullRepo, title+"\n"+body)
	}
	componentCounts := make(map[string]int)
	componentOldest := make(map[string]*gh.Issue)
	opts := &gh.IssueListByRepoOptions{
		State:       "open",
		Sort:        "created",
		Direction:   "desc",
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	// Under a scan scope (#25075) the pages come from the context's shared
	// listing, so a batch of lookups over one repository lists it once.
	scope := issueScanScopeFrom(ctx)
	// Issues this watcher pass created moments ago are examined first: they are
	// the newest entries the listing will show once it catches up, and a
	// request in the same watcher pass as its twin must fold into it, not
	// create a duplicate (#25187). A number seen here is skipped when the
	// listing does show it, so no issue is counted twice.
	seen := map[int]bool{}
	// consider examines one open issue newest-first; it reports an exact
	// title match, which ends the scan.
	consider := func(is *gh.Issue) (exact bool) {
		if is.IsPullRequest() {
			return false
		}
		if n := is.GetNumber(); n != 0 {
			if seen[n] {
				return false
			}
			seen[n] = true
		}
		candidate := strings.TrimSpace(is.GetTitle())
		// Exact match ignores the leading `[<agent>]` tag so an issue
		// filed before titles carried the filer still dedupes its
		// prefixed re-filing instead of gaining a twin.
		if exactIssueTitleMatch(candidate, title) {
			return true
		}
		// Pages arrive newest-first, so overwriting leaves the oldest match.
		// foldMatch, when set, must accept it: a shared stem is not enough.
		if wantCanonical != "" && canonicalIssueSubject(candidate) == wantCanonical && (foldMatch == nil || foldMatch(is.GetTitle(), is.GetBody())) {
			found.subject = is
		}
		eligible := c.foldTargetEligible(is, originLabel)
		// One decision, one owner ask (#26428): a request that is itself
		// a decision park may take the exact file-set fold into a parked
		// issue its own lane filed. Such an issue never counts toward the
		// pair or the component stream.
		parkedTwin := !eligible && parkedAsk && c.parkedAskTwin(is, originLabel, botLogins)
		if text := candidate + "\n" + is.GetBody(); parkedTwin && len(wantRefs) > 0 && len(issueFileRefSet(text)) == 0 {
			if shared := sharedItemRefs(wantRefs, citedItemRefs(fullRepo, text)); len(shared) >= parkedAskSharedRefsMin {
				found.refTwin, found.refTwinShared = is, shared
			}
		}
		if len(wantFiles) > 0 && (eligible || parkedTwin) {
			have := issueFileRefSet(candidate + "\n" + is.GetBody())
			// Human-filed issues are fold targets for an exact file-set
			// match (#11576), but never count toward the high-confidence
			// pair or the component stream threshold, which measure
			// bot-filed variants.
			if equalFileRefSets(wantFiles, have) {
				found.fileSet = is
			}
			if parkedTwin {
				return false
			}
			if !isHiveBotLogin(botLogins, is.GetUser().GetLogin()) {
				return false
			}
			if wantPrimary != "" && have[wantPrimary] && primaryFileRef(candidate+"\n"+is.GetBody(), have) == wantPrimary &&
				subjectTokensOverlap(wantTokens, issueSubjectTokens(candidate)) {
				pairOldest = is
			}
			for p := range have {
				if wantFiles[p] && !isUbiquitousFileRef(p) {
					componentCounts[p]++
					componentOldest[p] = is
				}
			}
		}
		return false
	}
	for _, is := range recentIssueCreatesFrom(ctx).recent(owner, repo, issueCreateNow()) {
		if consider(is) {
			return openIssueMatches{subject: is}, nil
		}
	}
	for page := 1; page <= scanOpenIssuesMaxPages; page++ {
		opts.ListOptions.Page = page
		issues, more, err := c.listOpenIssuePage(ctx, owner, repo, opts, scope)
		if err != nil {
			return openIssueMatches{}, err
		}
		for _, is := range issues {
			if consider(is) {
				return openIssueMatches{subject: is}, nil
			}
		}
		if !more {
			break
		}
	}
	found.component, found.componentPath, found.componentCount, _ = pickFoldComponent(componentCounts, nil, componentOldest)
	if found.component == nil && pairOldest != nil {
		// High-confidence pair: same primary path and near-identical subject.
		found.component, found.componentPath, found.componentCount = pairOldest, wantPrimary, highConfidenceFoldThreshold-1
	}
	found.componentCounts, found.componentOldest = componentCounts, componentOldest
	return found, nil
}

// foldTargetEligible reports whether an open issue may receive a folded
// finding (#14360). A finding folded into an issue parked on a maintainer
// decision waits on that decision, and one folded into another agent lane's
// issue lands where nobody works it: an outreach issue that asks an admin to
// edit repo topics cites the files it describes, but no PR closes it. Either
// would hide a code-change finding, so such issues neither take folds nor
// count toward a component stream. originLabel is the request's provenance
// label; only an agent/<lane> origin is compared against the target's lane.
func (c *Client) foldTargetEligible(is *gh.Issue, originLabel string) bool {
	park := c.needsDecisionLabel()
	wantLane := ""
	if strings.HasPrefix(strings.ToLower(originLabel), agentLaneLabelPrefix) {
		wantLane = originLabel
	}
	for _, l := range is.Labels {
		name := strings.TrimSpace(l.GetName())
		if strings.EqualFold(name, park) {
			return false
		}
		for _, parking := range issueParkingLabels {
			if strings.EqualFold(name, parking) {
				return false
			}
		}
		// A covered or claimed issue already has a PR or an agent on its own
		// scope, and the claim gate refuses new work on it (#22570).
		if strings.EqualFold(name, CoveredByPRLabel) || strings.HasPrefix(strings.ToLower(name), claims.ClaimedByPrefix) {
			return false
		}
		if wantLane != "" && strings.HasPrefix(strings.ToLower(name), agentLaneLabelPrefix) && !strings.EqualFold(name, wantLane) {
			return false
		}
	}
	return true
}

// parkedAskTwin reports whether an open issue that foldTargetEligible
// refused may still take the exact file-set fold of a request that is itself
// a decision park (#26428). The hive's own bot filed it, it carries the
// request's own agent/<lane> label and no other lane's, it is parked on the
// decision label, no pull request covers it and nobody has claimed it.
func (c *Client) parkedAskTwin(is *gh.Issue, originLabel string, botLogins []string) bool {
	if !strings.HasPrefix(strings.ToLower(originLabel), agentLaneLabelPrefix) {
		return false
	}
	if !isHiveBotLogin(botLogins, is.GetUser().GetLogin()) {
		return false
	}
	park := c.needsDecisionLabel()
	parked, ownLane := false, false
	for _, l := range is.Labels {
		name := strings.TrimSpace(l.GetName())
		lower := strings.ToLower(name)
		switch {
		case strings.EqualFold(name, CoveredByPRLabel), strings.HasPrefix(lower, claims.ClaimedByPrefix):
			return false
		case strings.EqualFold(name, park), strings.EqualFold(name, NeedsDecisionStageLabel):
			parked = true
		case strings.HasPrefix(lower, agentLaneLabelPrefix):
			if !strings.EqualFold(name, originLabel) {
				return false
			}
			ownLane = true
		}
	}
	return parked && ownLane
}

// findingBreaksBuild reports whether a finding says the build or an update
// path is broken. Such a finding is never folded (#22570): it must stay
// claimable on its own, not wait behind an unrelated tracker.
func findingBreaksBuild(title, body string) bool {
	t := strings.ToLower(title + "\n" + body)
	for _, k := range []string{"fix(build)", "fails to build", "failing build", "build fails", "build is broken", "breaks the build", "update fails", "update path"} {
		if strings.Contains(t, k) {
			return true
		}
	}
	return false
}

// pickFoldComponent picks the shared path to fold into: among paths cited by
// at least one open sibling whose open plus recently-closed count reaches
// sameComponentFoldThreshold, the most-cited wins; ties go to the lexically
// smallest so the choice is deterministic. The target is always the oldest
// open sibling on that path.
func pickFoldComponent(open, closed map[string]int, oldest map[string]*gh.Issue) (target *gh.Issue, path string, openCount, closedCount int) {
	best := 0
	for p, n := range open {
		if n == 0 || oldest[p] == nil {
			continue
		}
		total := n + closed[p]
		if total < sameComponentFoldThreshold {
			continue
		}
		if total > best || (total == best && p < path) {
			target, path, openCount, closedCount, best = oldest[p], p, n, closed[p], total
		}
	}
	return target, path, openCount, closedCount
}

// recentlyCompletedComponentCounts counts, per non-ubiquitous path in
// wantFiles, the App-bot-filed issues closed as completed within
// sameComponentClosedSiblingWindow that cite it (#11239). Bounded to
// sameComponentClosedMaxPages pages of 100, filtered server-side by creator
// and since. not_planned/duplicate closures are skipped: a maintainer
// rejection is the rejected-twin gate's evidence, not a sign of a stream.
func (c *Client) recentlyCompletedComponentCounts(ctx context.Context, owner, repo string, wantFiles map[string]bool) (map[string]int, error) {
	botLogins := c.hiveBotLogins()
	counts := make(map[string]int)
	if len(botLogins) == 0 || len(wantFiles) == 0 {
		return counts, nil
	}
	cutoff := time.Now().Add(-sameComponentClosedSiblingWindow)
	for _, botLogin := range botLogins {
		if err := c.countClosedSiblingsBy(ctx, owner, repo, botLogin, cutoff, wantFiles, counts); err != nil {
			return nil, err
		}
	}
	return counts, nil
}

func (c *Client) countClosedSiblingsBy(ctx context.Context, owner, repo, botLogin string, cutoff time.Time, wantFiles map[string]bool, counts map[string]int) error {
	opts := &gh.IssueListByRepoOptions{
		State:       "closed",
		Creator:     botLogin,
		Sort:        "updated",
		Direction:   "desc",
		Since:       cacheableSince(cutoff), // the closed_at filter below keeps the exact cutoff
		ListOptions: gh.ListOptions{PerPage: 100},
	}
	for page := 1; page <= sameComponentClosedMaxPages; page++ {
		opts.ListOptions.Page = page
		issues, resp, err := c.client.Issues.ListByRepo(ctx, owner, repo, opts)
		if err != nil {
			return err
		}
		for _, is := range issues {
			if is.IsPullRequest() || is.GetUser().GetLogin() != botLogin {
				continue
			}
			if is.GetStateReason() != "completed" || is.GetClosedAt().Time.Before(cutoff) {
				continue
			}
			for p := range issueFileRefSet(is.GetTitle() + "\n" + is.GetBody()) {
				if wantFiles[p] && !isUbiquitousFileRef(p) {
					counts[p]++
				}
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
	}
	return nil
}

// hiveFindingFoldedMarker tags every comment that folds a finding into an
// existing issue, so a human-filed twin is commented on at most once.
const hiveFindingFoldedMarker = "<!-- hive-finding-folded -->"

// commentOnHumanFiledTwin folds a finding into a human-filed issue at most
// once. Scanner re-files are reworded across sweeps, so the body-digest claim
// cannot dedupe them; a marker already on the issue means the finding was
// recorded and this re-file reuses the issue silently. A failed lookup
// comments anyway — suppression only on positive evidence. posted reports
// whether this call wrote the comment.
func (c *Client) commentOnHumanFiledTwin(ctx context.Context, owner, repo string, twin *gh.Issue, comment string) (posted bool, err error) {
	found, err := c.IssueCommentsContain(ctx, owner+"/"+repo, twin.GetNumber(), hiveFindingFoldedMarker)
	if err != nil {
		c.logger.Warn("CreateIssue: folded-comment lookup on human-filed issue failed, commenting anyway",
			slog.String("repo", repo), slog.Int("number", twin.GetNumber()), slog.String("error", err.Error()))
	} else if found {
		c.logger.Info("CreateIssue: human-filed issue already carries a folded finding, reusing without another comment",
			slog.String("repo", repo), slog.Int("number", twin.GetNumber()))
		return false, nil
	}
	item := c.WritebackItemForIssue(Issue{Number: twin.GetNumber(), Author: safeGetLogin(twin.GetUser()), Labels: issueLabelNames(twin.Labels), CreatedAt: twin.GetCreatedAt().Time})
	if d := c.WritebackAllowed(owner+"/"+repo, item, writeback.KindGateComment, comment); !d.Allowed {
		return false, fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Detail)
	}
	if err := c.CreateIssueComment(ctx, owner+"/"+repo, twin.GetNumber(), comment); err != nil { // writeback:gated
		return false, fmt.Errorf("CreateIssue: commenting on human-filed issue #%d in %s/%s: %w", twin.GetNumber(), owner, repo, err)
	}
	return true, nil
}

// subjectMatchFindingComment renders a finding folded into a human-filed issue
// with the same canonical subject (#11576). File sets were never compared on
// this path, so the header claims only a subject match.
func subjectMatchFindingComment(title, body string) string {
	var b strings.Builder
	b.WriteString(hiveFindingFoldedMarker + "\n")
	b.WriteString("**Consolidated finding.** This was filed as a separate issue; it has the same subject as this one, so it was folded in here instead. Address it together with this issue.\n\n### ")
	b.WriteString(title)
	b.WriteString("\n\n")
	b.WriteString(stripFiledForHelpMarker(body))
	return b.String()
}

// consolidatedFindingComment renders a finding folded into an open issue that
// covers the same files (#9376). The header says why it is a comment rather
// than its own issue, so whoever picks the issue up handles both in one PR.
func consolidatedFindingComment(title, body string, files map[string]bool) string {
	paths := make([]string, 0, len(files))
	for f := range files {
		paths = append(paths, "`"+f+"`")
	}
	sort.Strings(paths)
	var b strings.Builder
	b.WriteString(hiveFindingFoldedMarker + "\n")
	b.WriteString("**Consolidated finding.** This was filed as a separate issue; it references exactly the same files as this one (")
	b.WriteString(strings.Join(paths, ", "))
	b.WriteString("), so it was folded in here instead. Address it in the same PR as this issue — two PRs editing the same files would conflict.\n\n### ")
	b.WriteString(title)
	b.WriteString("\n\n")
	b.WriteString(stripFiledForHelpMarker(body))
	return b.String()
}

// foldedComponentFindingComment renders a finding folded into the oldest open
// issue on a component that already has a stream of open findings (#11239).
// The marker lets tooling count folded variants; the header tells whoever
// works the tracker to fix the shared root cause rather than one more variant.
func foldedComponentFindingComment(title, body, path string, openSiblings, closedSiblings int) string {
	var b strings.Builder
	b.WriteString(hiveFindingFoldedMarker + "\n")
	b.WriteString("**Folded finding.** This was filed as a separate issue, but ")
	b.WriteString(strconv.Itoa(openSiblings))
	b.WriteString(" open agent-filed issue")
	if openSiblings != 1 {
		b.WriteString("s")
	}
	if closedSiblings > 0 {
		b.WriteString(" (plus ")
		b.WriteString(strconv.Itoa(closedSiblings))
		b.WriteString(" closed as completed in the last ")
		b.WriteString(strconv.Itoa(int(sameComponentClosedSiblingWindow / (24 * time.Hour))))
		b.WriteString(" days)")
	}
	b.WriteString(" already cite `")
	b.WriteString(path)
	b.WriteString("`, so it was folded into the oldest of them instead of opening another. Treat this issue as the tracker for that component: prefer one structural fix that covers every folded variant over a PR per variant.\n\n### ")
	b.WriteString(title)
	b.WriteString("\n\n")
	b.WriteString(stripFiledForHelpMarker(body))
	return b.String()
}

// foldedCommentMaxChars is how large one fold-trail comment may grow before a
// new one is started; GitHub rejects comment bodies over 65536 characters.
const foldedCommentMaxChars = 60000

// appendFoldedFinding records a same-component fold on the tracker issue
// without notifying its subscribers again (#12733): the newest existing
// <!-- hive-finding-folded --> comment that still has room is EDITED to carry
// the new finding as another section. GitHub does not notify on an edit, so
// a tracker that collects dozens of variants costs one notification, not one
// per variant. Only when no fold comment exists (or every one is full) is a
// new comment posted, through the per-issue budget. A failed comment list
// falls back to posting; a failed edit or post is returned so the request
// retries rather than dropping the finding.
func (c *Client) appendFoldedFinding(ctx context.Context, owner, repo string, number int, comment string) error {
	section := strings.TrimPrefix(comment, hiveFindingFoldedMarker+"\n")
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		c.logger.Warn("CreateIssue: fold-trail lookup failed, posting a new fold comment",
			slog.String("repo", repo), slog.Int("number", number), slog.String("error", err.Error()))
		return c.CreateIssueCommentBudgeted(ctx, owner+"/"+repo, number, comment)
	}
	for i := len(comments) - 1; i >= 0; i-- {
		cm := comments[i]
		if cm == nil || !strings.Contains(cm.GetBody(), hiveFindingFoldedMarker) {
			continue
		}
		if len(cm.GetBody())+len(section) > foldedCommentMaxChars {
			break
		}
		merged := cm.GetBody() + "\n\n---\n\n" + section
		if _, _, err := c.client.Issues.EditComment(ctx, owner, repo, cm.GetID(), &gh.IssueComment{Body: gh.Ptr(merged)}); err != nil {
			return fmt.Errorf("appending to fold comment %d: %w", cm.GetID(), err)
		}
		c.logger.Info("CreateIssue: appended folded finding to the existing fold comment",
			slog.String("repo", repo), slog.Int("number", number), slog.Int64("comment_id", cm.GetID()))
		return nil
	}
	err = c.CreateIssueCommentBudgeted(ctx, owner+"/"+repo, number, comment)
	if errors.Is(err, ErrIssueCommentBudget) {
		// The finding is folded either way; the forge trail resumes tomorrow.
		c.logger.Warn("CreateIssue: fold comment suppressed by the per-issue budget, finding folded silently",
			slog.String("repo", repo), slog.Int("number", number))
		return nil
	}
	return err
}

// verificationMarkerRE matches the agent-authored verification markers that
// follow the `<!-- hive-* -->` convention: `<!-- hive-466-verified -->`,
// `<!-- hive-verified -->`, `<!-- hive-verification: head=abc123 -->`. The
// whole marker, including any head SHA it carries, is the idempotence key, so
// a verification against a new head still posts.
var verificationMarkerRE = regexp.MustCompile(`<!--\s*hive-(?:[A-Za-z0-9_]+-)*verif(?:ied|ication)\b[^>]*-->`)

// verificationMarker returns the first verification marker in body, or "".
func verificationMarker(body string) string {
	return verificationMarkerRE.FindString(body)
}

// verificationClaimCooldown is how long after a hive verification comment a
// `claim` on the same issue is refused when nothing else happened since.
const verificationClaimCooldown = 24 * time.Hour

// issueLatestCommentIsRecentVerification reports whether the newest comment
// on the issue is a hive-bot verification posted within
// verificationClaimCooldown of now. Any later comment — a human reply, a
// fold, a PR link — is a state change and lets the claim through.
func (c *Client) issueLatestCommentIsRecentVerification(ctx context.Context, repo string, number int, now time.Time) (bool, error) {
	owner, repoName := c.splitRepo(repo)
	comments, err := c.listIssueComments(ctx, owner, repoName, number)
	if err != nil {
		return false, err
	}
	if len(comments) == 0 {
		return false, nil
	}
	last := comments[len(comments)-1]
	if last == nil || verificationMarker(last.GetBody()) == "" {
		return false, nil
	}
	if login := last.GetUser().GetLogin(); login != "" && !isHiveBotLogin(c.hiveBotLogins(), login) {
		return false, nil
	}
	if at := last.GetCreatedAt().Time; !at.IsZero() && now.Sub(at) > verificationClaimCooldown {
		return false, nil
	}
	return true, nil
}

func (c *Client) ensureCreateIssueLabel(ctx context.Context, owner, repo, name string) error {
	if IsOriginLabel(name) {
		return c.ensureOriginLabel(ctx, owner, repo, name)
	}
	if _, _, err := c.client.Issues.GetLabel(ctx, owner, repo, name); err == nil {
		return nil
	} else if ghErr, ok := err.(*gh.ErrorResponse); !ok || ghErr.Response == nil || ghErr.Response.StatusCode != http.StatusNotFound {
		return err
	}
	color := "8250df"
	description := "Created by Hive for agent-filed issue provenance"
	if def, ok := escalationIssueLabelDefinition(name); ok {
		color = def.color
		description = def.description
	}
	_, _, err := c.client.Issues.CreateLabel(ctx, owner, repo, &gh.Label{
		Name:        gh.Ptr(name),
		Color:       gh.Ptr(color),
		Description: gh.Ptr(clampLabelDescription(description)),
	})
	if ghErr, ok := err.(*gh.ErrorResponse); ok && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusUnprocessableEntity {
		if _, _, getErr := c.client.Issues.GetLabel(ctx, owner, repo, name); getErr == nil {
			return nil
		} else if isRetryableGitHubError(getErr) {
			return getErr
		}
	}
	return err
}

var subjectTokenSplitRE = regexp.MustCompile(`[^a-z0-9]+`)
var subjectTagRE = regexp.MustCompile(`^\s*\[[^\]]*\]\s*`)
var subjectParenRE = regexp.MustCompile(`\([^)]*\)`)

// issueSubjectTokens returns the distinctive lowercase words of a title's
// canonical subject: role prefix, parentheticals and numbers dropped.
func issueSubjectTokens(title string) map[string]bool {
	t := subjectTagRE.ReplaceAllString(title, "")
	t = subjectParenRE.ReplaceAllString(t, " ")
	if canon := canonicalIssueSubject(t); canon != "" {
		t = canon
	}
	out := make(map[string]bool)
	for _, w := range subjectTokenSplitRE.Split(strings.ToLower(t), -1) {
		if len(w) < 3 || strings.Trim(w, "0123456789") == "" {
			continue
		}
		out[w] = true
	}
	return out
}

// subjectTokensOverlap reports whether two token sets overlap heavily enough
// (Jaccard >= subjectOverlapMin, at least 2 shared tokens) to be one finding.
func subjectTokensOverlap(a, b map[string]bool) bool {
	shared := 0
	for w := range a {
		if b[w] {
			shared++
		}
	}
	union := len(a) + len(b) - shared
	return shared >= 2 && union > 0 && float64(shared)/float64(union) >= subjectOverlapMin
}

// primaryFileRef is the first non-ubiquitous path, in text order, that is in
// set: the file a finding is mainly about, as opposed to incidental mentions.
func primaryFileRef(text string, set map[string]bool) string {
	for _, tok := range fileRefTokenPattern.FindAllString(urlPattern.ReplaceAllString(text, " "), -1) {
		tok = lineSuffixPattern.ReplaceAllString(tok, "")
		if set[tok] && !isUbiquitousFileRef(tok) {
			return tok
		}
	}
	return ""
}
