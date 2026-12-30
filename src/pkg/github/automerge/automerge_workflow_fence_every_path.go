package automerge

// The workflow-file fence on every merge path (hivecommons/hive#28409).
//
// A pull request that edits a CI workflow or action file changes what "CI is
// green" means, so the hive says on it that it waits for an owner's approval
// of its head. Only the contributor lane kept that promise: the merge-request
// relay, the self-authored (with the trusted bots) and
// the trusted-author sweeps, the Tide pass and the merge train merged such a
// head once their own gates passed. All of them now ask this gate, which
// reads the same fence, scope and approvals as the contributor lane
// (contributorLaneMergeFence, workflowFenceReleased), so no two paths can
// disagree about a head.
//
// The author's role is not an approval, and neither is the hive's own
// authorship. The tests-removed fence stays the contributor lane's.
//
// One pull request is exempt: the promotion of one protected release branch
// into the next that carries only what the source branch already took
// (workflowFencePromotion). Its workflow edits passed this fence on their way
// into the source, and asking again would ask on every move of that branch.
//
// Two paths need no call here because they are an owner's approval of the
// exact head already: the queued lane merges only the head a trusted merger
// queued (latestHiveQueueApproval, isTrustedMerger), and the dashboard's
// merge-now is a merger's own click, refused when the head moved.

import (
	"context"
	"slices"
	"strings"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intent"
)

// workflowFenceConfigKey names the setting a relay refusal points at.
const workflowFenceConfigKey = "auto_merge.contributor_lane.workflow_fence_scope"

// workflowFenceGate returns "" when head may merge as far as the
// workflow-file fence goes, and contributorLaneReasonWorkflowPath while it
// edits a fenced workflow or action file no owner has approved on this head.
// When the complete changed-file list cannot be read it fails closed with
// contributorLaneReasonFilesEvidence and the error. An engine built without
// a contributor-lane policy has no fence to read; every engine that merges
// is built with one.
func (c *Engine) workflowFenceGate(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, head string) (string, error) {
	if c == nil || c.contributorLanePolicy == nil || pr == nil {
		return "", nil
	}
	files, err := ListChangedFiles(ctx, c.gh, owner, repo, pr)
	if err != nil {
		return contributorLaneReasonFilesEvidence, err
	}
	policy, number := c.currentContributorLanePolicy(), pr.GetNumber()
	reason := c.contributorLaneMergeFence(policy, owner, repo, number, head, files)
	if reason != contributorLaneReasonWorkflowPath {
		return "", nil
	}
	if c.workflowFencePromotion(ctx, displayRepo, owner, repo, pr, files) {
		return "", nil
	}
	verdict := c.contributorLaneVerdictFor(owner+"/"+repo, number, head)
	_, answered := c.trustedHumanApprovalForRequiresHuman(ctx, owner, repo, number, head, verdict)
	if _, released := c.workflowFenceReleased(ctx, displayRepo, owner, repo, pr, number, head, reason, policy, verdict, answered); released {
		return "", nil
	}
	if c.markTerminalHoldLogged(owner, repo, number, head, "workflow-fence:"+reason) {
		c.info("workflow-file fence holding merge until an owner approves this head", "repo", displayRepo, "pr", number, "head", head, "config", workflowFenceConfigKey)
	}
	return reason, nil
}

// botLoginSuffix ends every GitHub App's login; a person's cannot have it.
const botLoginSuffix = "[bot]"

// workflowFencePromotion reports whether pr is an exempt promotion: an
// auto_merge.promotions rule names it (its source and target branch, its head
// ref in this repository and its author), the author is an App and not a
// person, and hgithub.PromotionCarriesOnlySource proves that it brings no
// commit and no workflow or action content the protected source branch does
// not have. Anything unproven or unreadable keeps the fence.
func (c *Engine) workflowFencePromotion(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, files []intent.ChangedFile) bool {
	rules := c.promotionBranches
	if rules == nil {
		rules = c.promotions
	}
	if rules == nil || !strings.HasSuffix(strings.ToLower(hgithub.SafeGetLogin(pr.GetUser())), botLoginSuffix) {
		return false
	}
	rule, ok := hgithub.PromotionRuleFor(rules(owner+"/"+repo), owner, repo, pr)
	if !ok {
		return false
	}
	var fenced []string
	for _, f := range files {
		for _, name := range []string{f.Filename, strings.TrimSpace(f.PreviousFilename)} {
			if name != "" && intent.PathMatchesAny(name, contributorLaneWorkflowPaths) && !slices.Contains(fenced, name) {
				fenced = append(fenced, name)
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, promotionCheckTimeout)
	defer cancel()
	exempt, err := hgithub.PromotionCarriesOnlySource(ctx, c.gh, owner, repo, pr, rule, fenced)
	if err != nil {
		c.warn("workflow-file fence: could not prove the promotion carries only its source branch; keeping the fence", "repo", displayRepo, "pr", pr.GetNumber(), "source", rule.Source, "target", rule.Target, "error", err)
		return false
	}
	return exempt
}
