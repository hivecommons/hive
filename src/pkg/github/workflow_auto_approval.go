package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Auto-approval of GitHub's "approve and run workflows" gate
// (hivecommons/hive#16603). EnrichCIStatus detects gated runs on a pending
// head (hivecommons/hive#16599); SweepWorkflowApprovals, right after it,
// approves the ones a trust policy covers, at most once per PR head.

const workflowApprovalRESTCaller = "hive:workflow_auto_approval"

// workflowApprovalAttemptTTL bounds the ledger: an entry no sweep has
// touched for this long belongs to a merged, closed or superseded head.
const workflowApprovalAttemptTTL = 24 * time.Hour

type workflowApprovalKey struct {
	repo   string
	number int
	head   string
}

type workflowApprovalAttempt struct {
	attempted        bool
	deniedCounted    bool
	permissionDenied bool
	// policyDenied: the last pass found no run on the head the hive will
	// approve (untrusted head, or auto-approval off), so a person must.
	policyDenied bool
	// why is the reason a person must allow the runs (WorkflowApprovalWhy*),
	// diff what the head changes and diffReads how often reading it failed.
	why       string
	diff      *WorkflowApprovalDiff
	diffReads int
	// allowed: a person let the runs start from the dashboard.
	allowed bool
	seen    time.Time
}

// workflowApprovalLedger is the process-local record of approval passes,
// one entry per PR head, plus the /api/status counters.
type workflowApprovalLedger struct {
	mu       sync.Mutex
	attempts map[workflowApprovalKey]workflowApprovalAttempt
	status   WorkflowApprovalsStatus
	// stageStore is where owner admissions are read from; nil means the
	// process-wide stagelabels.Shared(). Tests inject their own.
	stageStore *stagelabels.Store
}

// WorkflowApprovalsStatus is /api/status.workflow_approvals: decisions
// since the process started.
type WorkflowApprovalsStatus struct {
	Approved         int                    `json:"approved"`
	Denied           int                    `json:"denied"`
	PermissionErrors int                    `json:"permission_errors"`
	Last             *WorkflowApprovalEvent `json:"last,omitempty"`
}

// WorkflowApprovalEvent is the most recent approval decision.
type WorkflowApprovalEvent struct {
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	Head    string    `json:"head"`
	RunID   int64     `json:"run_id"`
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
}

// WorkflowApprovalsStatus returns a copy of the approval counters.
func (c *Client) WorkflowApprovalsStatus() WorkflowApprovalsStatus {
	if c == nil {
		return WorkflowApprovalsStatus{}
	}
	c.workflowApprovals.mu.Lock()
	defer c.workflowApprovals.mu.Unlock()
	out := c.workflowApprovals.status
	if out.Last != nil {
		last := *out.Last
		out.Last = &last
	}
	return out
}

// touchLocked returns the head's entry, marking it live, and evicts
// superseded heads of the same PR and entries older than the TTL.
func (l *workflowApprovalLedger) touchLocked(key workflowApprovalKey, now time.Time) workflowApprovalAttempt {
	if l.attempts == nil {
		l.attempts = map[workflowApprovalKey]workflowApprovalAttempt{}
	}
	for other, entry := range l.attempts {
		if other == key {
			continue
		}
		if (other.repo == key.repo && other.number == key.number) || now.Sub(entry.seen) >= workflowApprovalAttemptTTL {
			delete(l.attempts, other)
		}
	}
	attempt := l.attempts[key]
	attempt.seen = now
	l.attempts[key] = attempt
	return attempt
}

// touch marks the head live and returns its entry as it was.
func (l *workflowApprovalLedger) touch(key workflowApprovalKey, now time.Time) workflowApprovalAttempt {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.touchLocked(key, now)
}

// markDeniedCounted notes that the head's denials went into the counters,
// so a later pass over the same head does not count them again.
func (l *workflowApprovalLedger) markDeniedCounted(key workflowApprovalKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	attempt := l.attempts[key]
	attempt.deniedCounted = true
	l.attempts[key] = attempt
}

// setPolicyDenied records whether the head's last pass left every gated run
// to a person, and why. first is true when that is new for the head.
func (l *workflowApprovalLedger) setPolicyDenied(key workflowApprovalKey, denied bool, why string) (first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	attempt, ok := l.attempts[key]
	if !ok {
		return false
	}
	first = denied && (!attempt.policyDenied || attempt.why != why)
	attempt.policyDenied, attempt.why = denied, why
	l.attempts[key] = attempt
	return first
}

// claim takes the head's one approval pass. It returns false when another
// pass (a concurrent cycle, or an earlier one on the same head) already
// has it; the once-per-head invariant lives here, not with callers.
func (l *workflowApprovalLedger) claim(key workflowApprovalKey) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	attempt := l.attempts[key]
	if attempt.attempted {
		return false
	}
	attempt.attempted = true
	l.attempts[key] = attempt
	return true
}

// release gives the head's pass back after a transient failure, so the next
// sweep retries it. deniedCounted and permissionDenied are kept: a retry
// neither re-counts denials nor forgets a recorded refusal.
func (l *workflowApprovalLedger) release(key workflowApprovalKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	attempt, ok := l.attempts[key]
	if !ok {
		return
	}
	attempt.attempted = false
	l.attempts[key] = attempt
}

func (l *workflowApprovalLedger) record(key workflowApprovalKey, runID int64, outcome string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch outcome {
	case "approved":
		l.status.Approved++
	case "denied":
		l.status.Denied++
	case "permission_error":
		l.status.PermissionErrors++
		attempt := l.attempts[key]
		attempt.permissionDenied = true
		l.attempts[key] = attempt
	}
	l.status.Last = &WorkflowApprovalEvent{Repo: key.repo, Number: key.number, Head: key.head, RunID: runID, Outcome: outcome, At: time.Now().UTC()}
}

func (c *Client) workflowApprovalKey(repo string, number int, head string) workflowApprovalKey {
	owner, name := c.splitRepo(repo)
	return workflowApprovalKey{repo: owner + "/" + name, number: number, head: head}
}

// workflowApprovalWithLedger carries a recorded permission refusal and a
// recorded policy denial onto the head's probe, so the "needs workflow
// approval" caption and the held-runs park hold on every cycle, including
// the ones that skip the sweep. The cached probe is shared and never
// mutated.
func (c *Client) workflowApprovalWithLedger(repo string, number int, head string, wa *PRWorkflowApproval) *PRWorkflowApproval {
	if c == nil || wa == nil {
		return wa
	}
	key := c.workflowApprovalKey(repo, number, head)
	c.workflowApprovals.mu.Lock()
	attempt := c.workflowApprovals.attempts[key]
	c.workflowApprovals.mu.Unlock()
	if !attempt.permissionDenied && !attempt.policyDenied && attempt.diff == nil {
		return wa
	}
	out := *wa
	out.PermissionDenied = out.PermissionDenied || attempt.permissionDenied
	out.Denied = out.Denied || attempt.policyDenied
	if attempt.why != "" {
		out.Why = attempt.why
	}
	if attempt.diff != nil {
		out.Diff = attempt.diff
	}
	return &out
}

// markWorkflowApprovalDenied records on the ledger and on pr's activity
// that the hive will not approve the head's gated runs, so this cycle's
// stage pass and later ones park the PR for a person (HeldWorkflowRunIDs).
func (c *Client) markWorkflowApprovalDenied(ctx context.Context, pr *PullRequest, key workflowApprovalKey, why string, trust WorkflowApprovalTrust) {
	first := c.workflowApprovals.setPolicyDenied(key, true, why)
	// The person asked is told what the head changes: read once per head.
	c.readWorkflowApprovalDiff(ctx, pr, key, trust)
	if first {
		trust.audit(WorkflowApprovalDecision{Repo: key.repo, Number: key.number, Head: key.head, Author: pr.Author, RunIDs: pr.CIActivity.WorkflowApproval.RunIDs, Outcome: WorkflowApprovalLeftToPerson, Why: why})
	}
	c.overlayWorkflowApproval(pr)
}

// overlayWorkflowApproval copies what the ledger knows of the head onto pr's
// activity, never onto the shared probe.
func (c *Client) overlayWorkflowApproval(pr *PullRequest) {
	if pr.CIActivity == nil || pr.CIActivity.WorkflowApproval == nil {
		return
	}
	wa := c.workflowApprovalWithLedger(pr.Repo, pr.Number, pr.HeadSHA, pr.CIActivity.WorkflowApproval)
	if wa == pr.CIActivity.WorkflowApproval {
		return
	}
	activity := cloneCIActivity(pr.CIActivity)
	activity.WorkflowApproval = wa
	pr.CIActivity = activity
}

// workflowApprovalTrusted is the trust policy: a person admitted this very
// head (workflowApprovalAdmitted), or the PR author or the run's triggering
// actor is the hive's App or in the allowlist. A trusted author covers
// every gated run on the head, since the code under test is theirs.
//
// Trusting the App as triggering actor covers heads the App pushed itself
// (its own PRs, rebases and review-fix commits), and only when the run's
// head repository is the base repository (headInBase). The login alone
// does not prove the push came from this hive: if the App is public, a
// contributor can install it on their fork, and pushes from that
// installation carry the same `<slug>[bot]` login. Fork heads therefore
// never earn trust on the actor path. Trust is per head, not per
// repository: a contributor PR later pushed by the App earns no trust for
// the heads the contributor pushed.
func workflowApprovalTrusted(author, actor, app string, headInBase, admitted bool, actors []string) bool {
	if admitted {
		return true
	}
	for i, login := range []string{author, actor} {
		login = strings.TrimSpace(login)
		if login == "" {
			continue
		}
		isActor := i == 1
		if app != "" && strings.EqualFold(login, app) && (!isActor || headInBase) {
			return true
		}
		for _, trusted := range actors {
			if strings.EqualFold(login, strings.TrimSpace(trusted)) {
				return true
			}
		}
	}
	return false
}

// workflowRunApprovable says whether a gated run belongs to this PR head
// and may be approved at all. The event filter lives here, not in the
// shared probe, so the #16599 caption still counts every gated run
// (hivecommons/hive#16682): only `pull_request` runs are approved, never
// `pull_request_target` or other events that run with repository secrets.
// headRepo is checked only when known.
func workflowRunApprovable(run *gh.WorkflowRun, number int, head, headRepo string) bool {
	if run == nil || run.GetID() <= 0 || run.GetEvent() != "pull_request" || !strings.EqualFold(run.GetHeadSHA(), head) {
		return false
	}
	if headRepo != "" && !strings.EqualFold(run.GetHeadRepository().GetFullName(), headRepo) {
		return false
	}
	if len(run.PullRequests) == 0 {
		return true
	}
	for _, linked := range run.PullRequests {
		if linked.GetNumber() == number {
			return true
		}
	}
	return false
}

func workflowTriggeringActor(run *gh.WorkflowRun) string {
	if login := run.GetTriggeringActor().GetLogin(); login != "" {
		return login
	}
	return run.GetActor().GetLogin()
}

func (c *Client) workflowApprovalHeld(labels []string) bool {
	return c.isHeld(labels) || c.isExempt(labels) || c.sentinelBlockedLabel(labels) != ""
}

// workflowApprovalAdmitted reports whether a person's approval admitted
// exactly this head: the stage record's admission (hivecommons/hive#15136),
// which the dashboard Approve writes for a verified owner or merger and
// which a new push drops. The automerge label on its own never counts: it
// is not bound to a head and says nothing about who applied it, so a
// contributor admitted at one head could otherwise push another with
// edited workflow files and have its runs approved without a human click.
func (c *Client) workflowApprovalAdmitted(repo string, number int, head string) bool {
	if c == nil || strings.TrimSpace(head) == "" {
		return false
	}
	store := c.workflowApprovals.stageStore
	if store == nil {
		store = stagelabels.Shared()
	}
	rec, ok := store.Get(stagelabels.Key(repo, number))
	return ok && rec.Admission(head) != ""
}

// splitTrustedWorkflowRuns partitions the approvable gated runs by policy.
// baseRepo is the PR's own "owner/name".
func (c *Client) splitTrustedWorkflowRuns(runs []*gh.WorkflowRun, number int, head, headRepo, baseRepo, author string, admitted bool, actors []string, bots map[string]bool) (trusted, denied []*gh.WorkflowRun) {
	app := c.AppBotLogin()
	for _, run := range runs {
		if !workflowRunApprovable(run, number, head, headRepo) {
			continue
		}
		headInBase := baseRepo != "" && strings.EqualFold(run.GetHeadRepository().GetFullName(), baseRepo)
		if workflowApprovalTrusted(author, workflowTriggeringActor(run), app, headInBase, admitted, actors) || (headInBase && bots[strings.ToLower(strings.TrimSpace(author))]) {
			trusted = append(trusted, run)
		} else {
			denied = append(denied, run)
		}
	}
	return trusted, denied
}

// SweepWorkflowApprovals approves gated workflow runs that EnrichCIStatus
// found on the PRs' heads, when policy trusts them, at most once per PR
// head. Call it right after EnrichCIStatus on the same slice. A 403/404 is
// recorded once and surfaces as PermissionDenied instead of being retried;
// any other failure (5xx, network, rate limit, cancellation) gives the pass
// back so the next sweep retries the head. A head the hive will not approve
// (no trusted run, or auto-approval off) is marked Denied, so the stage pass
// parks it for a person instead of naming whatever the lane said next.
//
// trust adds the hive's trusted bots, on a branch of the base repository only,
// and the sensitive-path check: whoever wrote it, a head that changes a
// workflow file or a sensitive path is left to a person, unless a person
// already admitted that exact head (hivecommons/hive#27841).
func (c *Client) SweepWorkflowApprovals(ctx context.Context, prs []PullRequest, policy config.GovernorCIConfig, with ...WorkflowApprovalTrust) {
	if c == nil || c.client == nil {
		return
	}
	var trust WorkflowApprovalTrust
	if len(with) > 0 {
		trust = with[0]
	}
	enabled := policy.AutoApproveWorkflowsEnabled()
	actors := policy.WorkflowApprovalActors()
	for i := range prs {
		pr := &prs[i]
		a := pr.CIActivity
		if a == nil || a.WorkflowApproval == nil || a.WorkflowApproval.Pending <= 0 || !strings.EqualFold(a.Head, pr.HeadSHA) {
			continue
		}
		if pr.Draft || pr.HeadSHA == "" || pr.Number <= 0 || (pr.State != "" && pr.State != "open") {
			continue
		}
		key := c.workflowApprovalKey(pr.Repo, pr.Number, pr.HeadSHA)
		if c.workflowApprovalHeld(pr.Labels) || c.RepoIsPaused(key.repo) {
			continue
		}
		wa := a.WorkflowApproval
		previous := c.workflowApprovals.touch(key, time.Now())
		if !enabled {
			// Auto-approval is off: every gated run is a person's.
			c.markWorkflowApprovalDenied(ctx, pr, key, WorkflowApprovalWhyOff, trust)
			continue
		}
		if previous.attempted {
			continue
		}
		admitted := c.workflowApprovalAdmitted(key.repo, pr.Number, pr.HeadSHA)
		// This first split only counts denials off the listing; its trusted
		// set is discarded and recomputed after the fresh PR read below.
		trusted, denied := c.splitTrustedWorkflowRuns(wa.runs, pr.Number, pr.HeadSHA, "", key.repo, pr.Author, admitted, actors, trust.TrustedBots)
		if len(denied) > 0 && !previous.deniedCounted {
			c.workflowApprovals.markDeniedCounted(key)
			for _, run := range denied {
				c.workflowApprovals.record(key, run.GetID(), "denied")
			}
		}
		if len(trusted) == 0 {
			c.markWorkflowApprovalDenied(ctx, pr, key, WorkflowApprovalWhyAuthor, trust)
			continue
		}
		if !admitted {
			// Read the diff before the head is re-read below, so what was
			// checked is the head that runs.
			why, retry := c.workflowApprovalDiffBlocks(ctx, pr, key, trust)
			if retry {
				continue
			}
			if why != "" {
				c.markWorkflowApprovalDenied(ctx, pr, key, why, trust)
				continue
			}
		}
		c.workflowApprovals.setPolicyDenied(key, false, "")
		owner, name := c.splitRepo(pr.Repo)
		// The listing may be a cycle old. Re-read head, author and labels
		// before letting the head run with the repository's CI rights.
		fresh, _, err := c.client.PullRequests.Get(WithRESTCaller(ctx, workflowApprovalRESTCaller), owner, name, pr.Number)
		if err != nil || fresh == nil || fresh.GetState() != "open" || fresh.GetDraft() || fresh.GetHead().GetSHA() != pr.HeadSHA {
			continue
		}
		labels := labelNames(fresh.Labels)
		headRepo := fresh.GetHead().GetRepo().GetFullName()
		if c.workflowApprovalHeld(labels) || headRepo == "" {
			continue
		}
		trusted, _ = c.splitTrustedWorkflowRuns(wa.runs, pr.Number, pr.HeadSHA, headRepo, key.repo, fresh.GetUser().GetLogin(), admitted, actors, trust.TrustedBots)
		if len(trusted) == 0 {
			// The fresh read showed a fork head or another author: no run
			// the listing trusted is trusted after all.
			c.markWorkflowApprovalDenied(ctx, pr, key, WorkflowApprovalWhyAuthor, trust)
			continue
		}
		item := c.WritebackItemForPR(*pr)
		item.Author, item.Labels = fresh.GetUser().GetLogin(), labels
		if !c.WritebackAllowed(key.repo, item, writeback.KindCIRerun, "approve gated workflow runs").Allowed {
			continue
		}
		// Claim before the first POST: neither a concurrent cycle nor an
		// unchanged head repeats the pass. Only a transient failure gives
		// it back (below).
		if !c.workflowApprovals.claim(key) {
			continue
		}
		var approved, refusedRuns []int64
		transient := false
		for _, run := range trusted {
			err := c.approveWorkflowRun(ctx, owner, name, run.GetID())
			if err == nil {
				approved = append(approved, run.GetID())
				c.workflowApprovals.record(key, run.GetID(), "approved")
				c.logger.Info("approved gated workflow run", "repo", key.repo, "pr", pr.Number, "head", pr.HeadSHA, "run_id", run.GetID(), "actor", workflowTriggeringActor(run))
				continue
			}
			if workflowApprovalPermissionRefused(err) {
				refusedRuns = append(refusedRuns, run.GetID())
				c.workflowApprovals.record(key, run.GetID(), "permission_error")
				c.logger.Warn("workflow approval refused; needs workflow approval on GitHub (App lacks actions: write?)", "repo", key.repo, "pr", pr.Number, "head", pr.HeadSHA, "run_id", run.GetID(), "error", err)
				c.workflowApprovals.setWhy(key, WorkflowApprovalWhyRefused)
				c.readWorkflowApprovalDiff(ctx, pr, key, trust)
				c.overlayWorkflowApproval(pr)
				break
			}
			transient = true
			c.logger.Warn("failed to approve gated workflow run; retrying next sweep", "repo", key.repo, "pr", pr.Number, "head", pr.HeadSHA, "run_id", run.GetID(), "error", err)
		}
		if transient && len(refusedRuns) == 0 {
			c.workflowApprovals.release(key)
		}
		decision := WorkflowApprovalDecision{Repo: key.repo, Number: pr.Number, Head: pr.HeadSHA, Author: item.Author}
		if len(refusedRuns) > 0 {
			decision.RunIDs, decision.Outcome, decision.Why = refusedRuns, WorkflowApprovalRefused, WorkflowApprovalWhyRefused
			trust.audit(decision)
		}
		if len(approved) > 0 {
			decision.RunIDs, decision.Outcome, decision.Why = approved, WorkflowApprovalApproved, ""
			trust.audit(decision)
			// Let the next cycle observe the runs starting.
			forgetWorkflowApproval(pr.Repo, pr.HeadSHA)
		}
	}
}

// workflowApprovalPermissionRefused reports whether an approve POST failed
// because the token may not approve runs here: a plain 403/404 API error.
// go-github types rate-limit 403s as *RateLimitError/*AbuseRateLimitError,
// not *ErrorResponse, so those count as transient like 5xx, network errors
// and cancellation.
func workflowApprovalPermissionRefused(err error) bool {
	var apiErr *gh.ErrorResponse
	return errors.As(err, &apiErr) && apiErr.Response != nil &&
		(apiErr.Response.StatusCode == http.StatusForbidden || apiErr.Response.StatusCode == http.StatusNotFound)
}

// approveWorkflowRun calls POST /repos/{o}/{r}/actions/runs/{id}/approve,
// which go-github v72 does not bind.
func (c *Client) approveWorkflowRun(ctx context.Context, owner, repo string, runID int64) error {
	req, err := c.client.NewRequest(http.MethodPost, fmt.Sprintf("repos/%s/%s/actions/runs/%d/approve", owner, repo, runID), nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(WithRESTCaller(ctx, workflowApprovalRESTCaller), req, nil)
	c.noteWritebackOutcome(owner+"/"+repo, resp, err)
	return err
}
