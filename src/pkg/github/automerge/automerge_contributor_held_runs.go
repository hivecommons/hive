package automerge

// Held workflow runs on registry-trusted contributor PRs (#14519).
//
// GitHub's fork-approval policy holds a first-time contributor's
// `pull_request` runs in `action_required`; nothing starts them until a person
// clicks "Approve and run". automerge_held_runs.go deliberately never nudges a
// human-authored lane. The one exception is here: an author the operator
// placed in this hive's contributor registry at a tier the lane accepts for
// MERGING (require_tiers) is trusted to land the change, so holding their CI
// is pure drag (hivecommons/docs#481 sat 17h). The lane approves those runs
// once per head with the App token when, and only when, the registry path
// admitted the author and the lane's own CI reason is
// `required-check-missing:<ctx>`, or `ci-unverified` with every
// `pull_request` run on the head held (a branch whose required checks the
// hive cannot read). Claim-marker, auto-promotion and association
// admissions stay untouched.

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intent"
)

const (
	// contributorHeldRunsApprovedMarkerPrefix tags the one audit comment the
	// lane posts after approving a head's held runs.
	contributorHeldRunsApprovedMarkerPrefix = "<!-- hive:contributor-held-runs-approved"
	// contributorHeldRunsCIUnverified is the commit-CI reason for a head with
	// no CI evidence while its required checks are unknown or known-empty.
	contributorHeldRunsCIUnverified = "ci-unverified"
)

// approveHeldRunsForRegistryTrusted approves the `action_required` workflow
// runs for a contributor-lane head once, when the author was admitted by the
// registry path and the lane stopped at reason `required-check-missing:<ctx>`,
// or at `ci-unverified` while every `pull_request` run GitHub has for the
// head is held: with the required set unreadable or known-empty, no CI
// evidence ever appears until someone approves, so the lane would wait
// forever on a contributor the operator already trusts.
// It refuses for any other admission path, when the toggle is off, when the
// PR carries the sentinel or an exclude label, or when the diff touches CI
// definitions. It returns the run ids it approved (nil when it did nothing)
// and the lane reason to report: the input reason, or
// `unauthorized:approve-workflow-runs` while the App lacks `actions: write`
// for this head (hivecommons/hive#14589) — GitHub answers 403 "Resource not
// accessible by integration", the PR is marked via markUnauthorized, and the
// mark holds until the head's required checks exist or the head changes.
// The pass and any refusal live in the process-wide hgithub.HeldRunApprovals
// ledger, not on the engine: the sweep builds a new engine every tick, and
// an engine-local map let a refused head be re-POSTed on every sweep. A
// refused head is not tried again until it changes or the App gains
// `actions: write`. Held runs GitHub's approve endpoint never accepts
// (approvableHeldRun) are not sent at all. Under a read-only
// integration/observe context the pass is skipped entirely: the probe's
// transport refuses the approve POST, and a fresh private ledger per probe
// meant that refusal warned on every probe pass (#23791).
func (c *Engine) approveHeldRunsForRegistryTrusted(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, number int, headSHA string, claim contributorClaimMatch, policy ContributorLanePolicy, files []intent.ChangedFile, reason string) ([]int64, string) {
	if c == nil || c.gh == nil || pr == nil || headSHA == "" {
		return nil, reason
	}
	if !policy.ApproveHeldRunsForRegistryTrusted || !claim.admittedByRegistry() {
		return nil, reason
	}
	if !contributorHeldRunsReason(reason) {
		return nil, reason
	}
	labels := labelNames(pr.Labels)
	if c.sentinelLabelPresent(labels) || policy.excludedLabel(labels) != "" || c.labelBlockReason(labels, false) != "" {
		return nil, reason
	}
	// Unscoped on purpose: approving held runs decides what code runs in CI,
	// so every workflow / action edit stays a person's call whatever
	// workflow_fence_scope narrows the merge fence to.
	if contributorLaneTouchesWorkflowFiles(files) {
		return nil, reason
	}
	fullRepo := owner + "/" + repo
	if refused, ok := c.heldRuns.Refused(fullRepo, number, headSHA); ok {
		// GitHub refused this head's approvals before. Keep reporting the
		// blocker without another POST: the refusal stands until the head
		// changes or the App gains `actions: write`.
		level, known := c.actionsPermission(ctx)
		if !c.heldRuns.ReleaseOnGrant(fullRepo, number, headSHA, level, known) {
			return nil, unauthorizedReason(unauthorizedStepApproveWorkflowRuns)
		}
		c.info("contributor-lane retrying held-run approval: the App now holds actions: write", "repo", displayRepo, "pr", number, "head", headSHA, "refused_runs", refused)
	} else if c.heldRuns.Attempted(fullRepo, number, headSHA) {
		// Already approved (or tried to) on this head.
		return nil, reason
	}
	missing := ""
	if strings.HasPrefix(reason, requiredCheckMissingPrefix) {
		missing = strings.TrimPrefix(reason, requiredCheckMissingPrefix)
	}
	if hgithub.IntegrationReadOnly(ctx) {
		// The read-only integration/observe probe refuses the approve
		// POST locally, and every probe pass runs on a fresh private
		// ledger, so attempting it here warned on every probe and
		// self-reported upstream as unclassified_error_repeated
		// (#23791). Approving is a write-capable lane's step: skip
		// without claiming the head, exactly as clearUnauthorized
		// leaves its label removal to a write-capable lane.
		c.debug("contributor-lane held-run approval left to a write-capable lane", "repo", displayRepo, "pr", number, "head", headSHA, "context", missing)
		return nil, reason
	}
	runs, _, err := c.gh.Actions.ListRepositoryWorkflowRuns(hgithub.WithRESTCaller(ctx, "hive:contributor_lane_automerge_sweep"), owner, repo, &gh.ListWorkflowRunsOptions{
		HeadSHA:     headSHA,
		Event:       "pull_request",
		ListOptions: gh.ListOptions{PerPage: workflowRunsPageSize},
	})
	if err != nil || runs == nil {
		c.warn("contributor-lane could not list workflow runs for held-run approval", "repo", displayRepo, "pr", number, "head", headSHA, "error", err)
		return nil, reason
	}
	headRepo := contributorLaneHeadRepo(pr, owner, repo)
	held := heldWorkflowRunsForHead(runs.WorkflowRuns, headRepo)
	if len(held) == 0 {
		return nil, reason
	}
	if missing == "" && len(held) != len(workflowRunsForHeadRepo(runs.WorkflowRuns, headRepo)) {
		// ci-unverified with some run already started or finished: the
		// evidence gap is not the approval hold, so leave it alone.
		return nil, reason
	}
	// GitHub approves only fork pull_request runs (or runs the Actions bot
	// queued); any other held run answers 403 on every try, so it is never
	// sent. Those runs stay a person's click on the checks banner.
	held = approvableHeldRuns(held, fullRepo)
	if len(held) == 0 {
		return nil, reason
	}
	// Claim before calling the API: a partial failure must not be retried
	// every tick against the same head. The ledger is process-wide, so the
	// claim holds across the sweep's one-shot engines.
	if !c.heldRuns.Claim(fullRepo, number, headSHA) {
		return nil, reason
	}
	author := hgithub.SafeGetLogin(pr.GetUser())
	var approved, forbidden []int64
	for _, run := range held {
		if err := c.approveWorkflowRun(ctx, owner, repo, run.GetID()); err != nil {
			if isResourceNotAccessible(err) {
				forbidden = append(forbidden, run.GetID())
				continue
			}
			c.warn("contributor-lane could not approve held workflow run", "repo", displayRepo, "pr", number, "head", headSHA, "author", author, "tier", claim.RegistryTier, "run_id", run.GetID(), "workflow", run.GetName(), "context", missing, "error", err)
			continue
		}
		approved = append(approved, run.GetID())
	}
	if len(forbidden) > 0 && len(approved) == 0 {
		sort.Slice(forbidden, func(i, j int) bool { return forbidden[i] < forbidden[j] })
		level, known := c.actionsPermission(ctx)
		c.heldRuns.RecordRefusal(fullRepo, number, headSHA, forbidden, level, known)
		return nil, c.markUnauthorized(ctx, displayRepo, owner, repo, pr, number, headSHA, unauthorizedStepApproveWorkflowRuns, unauthorizedPermissionActionsWrite, approveWorkflowRunsHumanAction(owner, repo, missing, forbidden))
	}
	if len(approved) == 0 {
		return nil, reason
	}
	sort.Slice(approved, func(i, j int) bool { return approved[i] < approved[j] })
	c.info("contributor-lane approved held runs", "repo", displayRepo, "pr", number, "head", headSHA, "author", author, "tier", claim.RegistryTier, "run_ids", approved, "context", missing)
	if err := c.commentContributorHeldRunsApproved(ctx, owner, repo, number, headSHA, author, claim.RegistryTier, approved); err != nil {
		c.warn("contributor-lane held-run approval audit comment failed", "repo", displayRepo, "pr", number, "head", headSHA, "error", err)
	}
	return approved, reason
}

// contributorHeldRunsReason reports whether a lane CI reason is one the
// held-run approver acts on.
func contributorHeldRunsReason(reason string) bool {
	return strings.HasPrefix(reason, requiredCheckMissingPrefix) || reason == contributorHeldRunsCIUnverified
}

// approveWorkflowRun is POST /repos/{owner}/{repo}/actions/runs/{run_id}/approve.
// go-github v72 has no binding for it.
func (c *Engine) approveWorkflowRun(ctx context.Context, owner, repo string, runID int64) error {
	path := fmt.Sprintf("repos/%s/%s/actions/runs/%d/approve", owner, repo, runID)
	req, err := c.gh.NewRequest(http.MethodPost, path, nil)
	if err != nil {
		return err
	}
	_, err = c.gh.Do(hgithub.WithRESTCaller(ctx, "hive:contributor_lane_automerge_sweep"), req, nil)
	return err
}

// contributorLaneHeadRepo is the full name of the PR head's repository
// (the fork for a fork PR), falling back to the base repository.
func contributorLaneHeadRepo(pr *gh.PullRequest, owner, repo string) string {
	if pr.GetHead() != nil && pr.GetHead().GetRepo() != nil {
		if name := strings.TrimSpace(pr.GetHead().GetRepo().GetFullName()); name != "" {
			return name
		}
	}
	return owner + "/" + repo
}

// workflowRunsForHeadRepo returns the runs whose head repository is headRepo.
func workflowRunsForHeadRepo(runs []*gh.WorkflowRun, headRepo string) []*gh.WorkflowRun {
	var out []*gh.WorkflowRun
	for _, run := range runs {
		if run != nil && run.GetHeadRepository() != nil && strings.EqualFold(run.GetHeadRepository().GetFullName(), headRepo) {
			out = append(out, run)
		}
	}
	return out
}

// heldWorkflowRunsForHead returns the runs waiting on approval whose head
// repository is headRepo. Unlike heldSameRepoWorkflowRuns the expected head
// repository may be a fork: the PR author's registry tier, not the head's
// origin, is what admits the approval.
func heldWorkflowRunsForHead(runs []*gh.WorkflowRun, headRepo string) []*gh.WorkflowRun {
	var held []*gh.WorkflowRun
	for _, run := range runs {
		if run == nil || !strings.EqualFold(run.GetConclusion(), workflowRunConclusionActionRequired) {
			continue
		}
		if run.GetHeadRepository() == nil || !strings.EqualFold(run.GetHeadRepository().GetFullName(), headRepo) {
			continue
		}
		held = append(held, run)
	}
	return held
}

// approvableHeldRuns keeps the held runs GitHub's approve endpoint
// accepts: a `pull_request` run whose head repository is a fork of
// baseRepo, or a run the Actions bot queued. GitHub answers any other run
// with 403 "This run is not from a fork pull request or queued by the
// Actions bot", forever. The fork test compares repositories rather than
// reading head_repository.fork, which is true for any repository that is
// itself a fork (projectbluefin/dakota-iso is).
func approvableHeldRuns(runs []*gh.WorkflowRun, baseRepo string) []*gh.WorkflowRun {
	var out []*gh.WorkflowRun
	for _, run := range runs {
		if approvableHeldRun(run, baseRepo) {
			out = append(out, run)
		}
	}
	return out
}

func approvableHeldRun(run *gh.WorkflowRun, baseRepo string) bool {
	if run == nil || run.GetID() <= 0 {
		return false
	}
	if strings.EqualFold(run.GetTriggeringActor().GetLogin(), githubActionsBotLogin) {
		return true
	}
	if run.GetEvent() != "pull_request" {
		return false
	}
	head := strings.TrimSpace(run.GetHeadRepository().GetFullName())
	return head != "" && !strings.EqualFold(head, baseRepo)
}

// actionsPermission reads the App installation's `actions` grant; known
// is false when the transport cannot read it.
func (c *Engine) actionsPermission(ctx context.Context) (string, bool) {
	if c == nil || c.installationPermission == nil {
		return "", false
	}
	return c.installationPermission(ctx, "actions")
}

// contributorHeldRunsApprovedComment is the audit comment body; the marker
// line carries the head so a reader can tell which push it covered.
func contributorHeldRunsApprovedComment(headSHA, author, tier string, runIDs []int64) string {
	ids := make([]string, 0, len(runIDs))
	for _, id := range runIDs {
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	author = strings.TrimPrefix(author, "@")
	return fmt.Sprintf("%s head=%s author=%s tier=%s runs=%s -->\nHive approved the workflow runs GitHub was holding for approval on this head (run %s) because @%s is registry-trusted at tier `%s`, which the contributor lane accepts for unattended merge. CI, reviewer verdict, diff fences, soak, holds and branch protection still apply before anything merges.",
		contributorHeldRunsApprovedMarkerPrefix, strings.ToLower(headSHA), author, tier, strings.Join(ids, ","), strings.Join(ids, ", "), author, tier)
}

// commentContributorHeldRunsApproved posts the audit comment once per head:
// an existing marker for this head on the PR, or a prior effects claim,
// suppresses it.
func (c *Engine) commentContributorHeldRunsApproved(ctx context.Context, owner, repo string, number int, headSHA, author, tier string, runIDs []int64) error {
	if c == nil || c.gh == nil || number <= 0 {
		return nil
	}
	comments, err := c.listIssueComments(ctx, owner, repo, number)
	if err != nil {
		return err
	}
	marker := contributorHeldRunsApprovedMarkerPrefix + " head=" + strings.ToLower(headSHA)
	for _, comment := range comments {
		if comment != nil && strings.HasPrefix(comment.GetBody(), marker) {
			return nil
		}
	}
	body := contributorHeldRunsApprovedComment(headSHA, author, tier, runIDs)
	_, err = effects.Execute(ctx, c.mutation, effects.Claim{
		Repo:   owner + "/" + repo,
		Kind:   effects.KindIssueComment,
		Target: strconv.Itoa(number),
		Actor:  "automerge",
		Inputs: map[string]string{"head_sha": headSHA, "body": effects.StableDigest(contributorHeldRunsApprovedMarkerPrefix)},
	}, func(ctx context.Context) (effects.Result, error) {
		comment, _, apiErr := c.gh.Issues.CreateComment(hgithub.WithRESTCaller(ctx, "hive:contributor_lane_automerge_sweep"), owner, repo, number, &gh.IssueComment{Body: gh.Ptr(body)})
		if apiErr != nil {
			return effects.Result{}, effects.NotApplied(apiErr)
		}
		c.noteOwnStageComment(owner, repo, number)
		return effects.Result{Provenance: comment.GetHTMLURL()}, nil
	})
	return err
}
