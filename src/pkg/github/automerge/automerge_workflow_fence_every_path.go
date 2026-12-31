package automerge

// The workflow-file fence on every merge path (hivecommons/hive#28409).
//
// A pull request that edits a CI workflow or action file changes what "CI is
// green" means, and — since #28724 — the fence also holds the workflow
// boundary guard's rule files, which set what that CI enforces, and the
// pinned workflow golden files, so the hive says on it that it waits for an
// owner's approval of its head. Only the contributor lane kept that promise:
// the merge-request relay, the self-authored (with the trusted bots) and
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
// into the next that carries only what the source branch already took, when
// that source's pull-request protection requires at least one approving
// review (workflowFencePromotion). Then its fenced-file edits passed this
// fence on their way into the source, and asking again would ask on every
// move of that branch. A source whose protection requires zero approvals —
// or one the hive cannot read — keeps the fence: the edit could have landed
// on the source with nobody approving it (hivecommons/hive#28621).
//
// Two paths need no call here because they are an owner's approval of the
// exact head already: the queued lane merges only the head a trusted merger
// queued (latestHiveQueueApproval, isTrustedMerger), and the dashboard's
// merge-now is a merger's own click, refused when the head moved.

import (
	"context"
	"slices"
	"strconv"
	"strings"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intent"
)

// workflowFenceConfigKey names the setting a relay refusal points at.
const workflowFenceConfigKey = "auto_merge.contributor_lane.workflow_fence_scope"

// workflowFenceGate returns "" when head may merge as far as the
// workflow-file fence goes, and contributorLaneReasonWorkflowPath while it
// edits a fenced file (contributorLaneWorkflowPaths: a CI workflow or
// action file, a workflow boundary guard rule file, or a pinned workflow
// golden file) no owner has approved on this head.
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
	exempt, promotionNote := c.workflowFencePromotion(ctx, displayRepo, owner, repo, pr, files)
	if exempt {
		return "", nil
	}
	verdict := c.contributorLaneVerdictFor(owner+"/"+repo, number, head)
	_, answered := c.trustedHumanApprovalForRequiresHuman(ctx, owner, repo, number, head, verdict)
	if _, released := c.workflowFenceReleased(ctx, displayRepo, owner, repo, pr, number, head, reason, policy, verdict, answered); released {
		return "", nil
	}
	if c.markTerminalHoldLogged(owner, repo, number, head, "workflow-fence:"+reason) {
		attrs := []any{"repo", displayRepo, "pr", number, "head", head, "config", workflowFenceConfigKey}
		if promotionNote != "" {
			attrs = append(attrs, "promotion", promotionNote)
		}
		c.info("workflow-file fence holding merge until an owner approves this head", attrs...)
	}
	return reason, nil
}

// botLoginSuffix ends every GitHub App's login; a person's cannot have it.
const botLoginSuffix = "[bot]"

// workflowFencePromotion reports whether pr is an exempt promotion: an
// auto_merge.promotions rule names it (its source and target branch, its head
// ref in this repository and its author), the author is an App and not a
// person, and hgithub.PromotionCarriesOnlySource proves that it brings no
// commit and no fenced-file content (contributorLaneWorkflowPaths: a CI
// workflow or action file, a boundary-guard rule file, or a pinned golden
// file) the protected source branch does not have, and that the source's
// protection requires at least one approving review. Anything unproven or
// unreadable keeps the fence. The note names
// which case applied — the source's approval requirement on the exempt side,
// the zero-approval source on the held side — once per head on the exempt
// side and for the hold log on the other.
func (c *Engine) workflowFencePromotion(ctx context.Context, displayRepo, owner, repo string, pr *gh.PullRequest, files []intent.ChangedFile) (bool, string) {
	rules := c.promotionBranches
	if rules == nil {
		rules = c.promotions
	}
	if rules == nil || !strings.HasSuffix(strings.ToLower(hgithub.SafeGetLogin(pr.GetUser())), botLoginSuffix) {
		return false, ""
	}
	rule, ok := hgithub.PromotionRuleFor(rules(owner+"/"+repo), owner, repo, pr)
	if !ok {
		return false, ""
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
	exempt, note, err := hgithub.PromotionCarriesOnlySource(ctx, c.gh, owner, repo, pr, rule, fenced)
	if err != nil {
		c.warn("workflow-file fence: could not prove the promotion carries only its source branch with an approving source; keeping the fence", "repo", displayRepo, "pr", pr.GetNumber(), "source", rule.Source, "target", rule.Target, "error", err)
		return false, ""
	}
	if exempt && c.memory().markOnce("workflow-fence:promotion-exempt:"+strings.ToLower(owner+"/"+repo)+"#"+strconv.Itoa(pr.GetNumber())+":"+strings.ToLower(strings.TrimSpace(pr.GetHead().GetSHA())), c.clock()) {
		c.info("workflow-file fence: promotion exempt, it carries only what its source branch already took", "repo", displayRepo, "pr", pr.GetNumber(), "head", pr.GetHead().GetSHA(), "source", rule.Source, "source_approvals", note)
	}
	return exempt, note
}
