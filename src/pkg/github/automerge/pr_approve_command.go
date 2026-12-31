package automerge

import (
	"context"
	"strings"

	gh "github.com/google/go-github/v72/github"
	hgithub "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/intent"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// prApproveReleaseHint names what a trusted merger's `/hive approve` does on
// a pull request: the merge lanes read it, exactly like a GitHub Approve
// review on the head, as the release of a `requires_human` verdict
// (FindReviewHoldRelease, hivecommons/hive#13087).
const prApproveReleaseHint = "a trusted merger's `/hive approve` posted after the swarm's `requires_human` verdict releases that hold on the current head"

// prApproveNeedsHumanNote says whether a `needs-human` label still blocks the
// PR: the verdict release does not touch it (hivecommons/hive#13309).
func prApproveNeedsHumanNote(labels []string) string {
	if !hasLabelFold(labels, "needs-human") {
		return "No `needs-human` label blocks this PR."
	}
	return "`needs-human` still blocks this PR: on a hive-authored PR parked at `" + stagelabels.NeedsDecision.Label() + "` the un-park sweep lifts it when Hive added it, and a `needs-human` a person added stays until a person removes it."
}

// PRApproveReply describes what a `/hive approve` reply on a pull request
// means to the existing merge lanes (hivecommons/hive#13087). It is
// deliberately read-only: acknowledging a command is neither a merge
// authorization nor a label change. The lane still evaluates every gate on
// its next pass.
func (c *Engine) PRApproveReply(ctx context.Context, displayRepo string, number int, comment *gh.IssueComment) (string, error) {
	if !c.ready() {
		return "", hgithub.ErrNoGitHubClient
	}
	owner, repo := c.transport.SplitRepo(displayRepo)
	pr, _, err := c.gh.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		return "", err
	}
	if pr.GetState() != "open" {
		return "`/hive approve` was not applied: this PR is no longer open.", nil
	}
	author := hgithub.SafeGetLogin(pr.GetUser())
	actor := hgithub.SafeGetLogin(comment.GetUser())
	head := strings.TrimSpace(pr.GetHead().GetSHA())
	_, self := c.sweepLaneForAuthor(author)
	trustedPolicy := c.currentTrustedAuthorPolicy()
	trustedAuthor := trustedPolicy.repoAllowed(displayRepo) && c.trustedAuthorDecision(author, trustedPolicy.RequireRole).Allowed
	contributor := !self && !trustedAuthor && c.currentContributorLanePolicy().repoAllowed(displayRepo)
	if !c.isPersonLogin(comment.GetUser()) {
		return "`/hive approve` was not applied: a bot cannot release a person's review hold.", nil
	}
	// Every lane releases a requires_human hold only on a trusted merger's
	// Approve review (mergeReviewGate), so an acknowledgement to anyone else
	// would be ineffective on any of them.
	if contributor || self || trustedAuthor {
		if trusted, configured := c.isTrustedMerger(actor); !configured || !trusted {
			if strings.EqualFold(actor, author) {
				return "`/hive approve` was not applied: a contributor cannot release their own PR unless they are a trusted merger. Ask the owner or another trusted merger to submit a GitHub **Approve** review for the current head.", nil
			}
			return "`/hive approve` was not applied: you are not a trusted merger for this hive. Ask the owner or a trusted merger to submit a GitHub **Approve** review for the current head.", nil
		}
	}
	if !c.repoAutoMergeAllowed(displayRepo) || (!self && !trustedAuthor && !contributor) {
		return "`/hive approve` cannot enable an automerge lane for this PR. A maintainer must merge it manually after checking the remaining requirements.", nil
	}
	if contributor && !verdictNeedsHuman(stageDetail{Verdict: c.contributorLaneVerdictFor(owner+"/"+repo, number, head), VerdictKnown: true}) {
		return "`/hive approve` cannot override this contributor-lane verdict: only a recorded `requires_human` decision can be released, and only by a trusted merger's GitHub **Approve** review. Resolve the review findings or ask a maintainer to review and merge manually.", nil
	}
	// Read paths only for a command that could matter to a hold. These are
	// the same manual-only rules as the lanes, without their label/comment
	// writes.
	// The same per-head re-check the lanes apply, so the reply never names
	// a carried fence the current diff no longer trips.
	if fence := carriedFenceReason(pr.GetBody()); fence != "" && !c.carriedFenceDropped(ctx, displayRepo, owner, repo, pr, fence) {
		return "`/hive approve` acknowledged, but this PR carries a diff fence from the contributor PR it supersedes, which its lane requires a person to merge manually. The command cannot override that rule; a maintainer must review and merge it.", nil
	}
	patterns := c.currentHumanMergePaths(owner + "/" + repo)
	if contributor || len(patterns) > 0 || c.contributorLanePolicy != nil {
		files, err := ListChangedFiles(ctx, c.gh, owner, repo, pr)
		if err != nil {
			return "", err
		}
		// The lane's own merge fence, scoped the same way
		// (automerge_workflow_fence_scope.go). The other lanes share its
		// workflow-file part only (workflowFenceGate).
		diffReason := ""
		if contributor || c.contributorLanePolicy != nil {
			diffReason = c.contributorLaneMergeFence(c.currentContributorLanePolicy(), owner, repo, number, head, files)
		}
		if !contributor && diffReason != contributorLaneReasonWorkflowPath {
			diffReason = ""
		}
		// The same pin-only exception the sweep lanes apply (#16266), so the
		// reply never contradicts what the lane will do on its next pass.
		matches := intent.HumanMergePathMatches(files, patterns)
		if exempt, _ := c.humanMergePinOnlyExempt(ctx, owner, repo, pr, files, matches); exempt {
			matches = nil
		}
		// The owner-approval release lifts only the workflow-path fence; a head
		// that also removes tests stops at tests-removed, so it gets the manual
		// caption below rather than a promise the lane will merge it.
		// Off the contributor lane that same approval also answers a
		// human-merge path on a repository that lets an owner's approval
		// release it, so it is the one to name there too.
		oneApproval := len(matches) == 0 || (!contributor && c.humanMergeOwnerApprovalEnabled(owner+"/"+repo))
		if oneApproval && diffReason == contributorLaneReasonWorkflowPath && (!contributor || contributorLaneTestsRemovedReason(files) == "") && c.currentContributorLanePolicy().OwnerApprovalReleasesWorkflowFence {
			return "`/hive approve` acknowledged, but it does not release this PR's fence: the PR edits " + contributorLaneFencedFileList + ", which the hive merges only on a hive owner's explicit approval of the current head (`" + stagelabels.ShortSHA(head) + "`). That is a trusted merger's GitHub **Approve** review, or a `/hive decision approve` reply (typed here or from the Hive dashboard), and either one also answers a `requires_human` review verdict on that head; the owner of their own PR, whom GitHub refuses as a reviewer, replies `/hive decision approve`. The lane merges once CI and the other gates are clear. Approval on an earlier head carries over only the hive's own merge of the base branch, never another push.", nil
		}
		if len(matches) > 0 && diffReason == "" && c.humanMergeOwnerApprovalEnabled(owner+"/"+repo) {
			return c.humanMergeOwnerApprovalReply(ctx, owner, repo, pr, head)
		}
		if len(matches) > 0 || diffReason != "" {
			return "`/hive approve` acknowledged, but this PR changes files that its lane requires a person to merge manually. The command cannot override that rule; a maintainer must review and merge it.", nil
		}
	}
	return "`/hive approve` acknowledged: " + prApproveReleaseHint + " (`" + stagelabels.ShortSHA(head) + "`) on the lane's next pass, exactly as a GitHub **Approve** review for that head does. " + prApproveNeedsHumanNote(labelNames(pr.Labels)) + " Author admission, hold labels, CI, soak and all other merge gates still apply. This reply does not mean the PR has merged.", nil
}
