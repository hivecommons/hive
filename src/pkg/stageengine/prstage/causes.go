package prstage

import (
	"strings"

	"github.com/hivecommons/hive/pkg/oktotest"
)

// WorkflowApprovalCommand is the comment the hive posts to have the
// repository's ok-to-test workflow approve held workflow runs.
const WorkflowApprovalCommand = "/ok-to-test"

// FencedFileList names, in the notes a maintainer reads, the file classes
// the workflow-path fence holds: CI definitions, the workflow boundary
// guard's rule files, and the pinned workflow golden files (#28724 — the
// fence covered only CI definitions before it). The captions below, the
// automerge package's contributorLaneFencedFileList, the dashboard's
// decision popover and the delegate glossary's adopted-push-refused
// entry all read it, so a widened fence cannot leave one surface
// calling the held files "CI workflow files".
const FencedFileList = "CI workflow / action files, the workflow boundary guard's rule files, or pinned workflow golden files"

// Decision causes: the prose the 085 comment gives for a non-trust
// human-only lane reason. The automerge sweep renders them and the stage
// goldens expect them, so the wording lives here once (hivecommons/hive#15384).
const (
	CauseTestsRemoved      = "the PR removes tests, which the lane never merges unattended"
	CauseReporterTrustHold = "the reporter-trust hold is in place"
	// CauseEntryRung is the reason recorded on a pull request no lane had an
	// opinion about the first time a stage pass saw it: the pass places it on
	// the ladder's entry rung (050 review pending) from the facts it already
	// holds, rather than leaving it with no stage until a pass happens to
	// produce a lane opinion (hivecommons/hive#25848).
	CauseEntryRung      = "new: no lane opinion yet; placed on the entry rung by the stage-label pass"
	CauseHumanMergePath = "the PR touches a human-merge path (auto_merge.human_merge_paths)"
	// CauseAdoptersDecision: an ADOPTERS file changed (auto_merge.decision_gate).
	CauseAdoptersDecision = "the PR changes an ADOPTERS file, which only a person approves"
	// CauseHumanMergePathAwaitingApproval: the same refusal on a repository
	// listed in auto_merge.human_merge_owner_approval, where a trusted
	// merger's approval of the current head releases it.
	CauseHumanMergePathAwaitingApproval = "the PR touches a human-merge path (auto_merge.human_merge_paths): awaiting a trusted merger's approval of the current head, which on this repository (auto_merge.human_merge_owner_approval) releases the hive's needs-owner-merge label so it merges the PR once the other gates clear"
	// CauseHumanMergeRequired: the breaking-change title or the
	// needs-owner-merge label; the words the 090 chip and gate reuse.
	CauseHumanMergeRequired = "breaking change — owner merges"
	// CauseHumanMergeLabel: the same rule met on the needs-owner-merge label
	// alone, where nothing says which rule put it on (the human-merge-path
	// rule applies it, and a person may for a breaking change).
	CauseHumanMergeLabel      = "a person merges it: needs-owner-merge marks a human-merge path or a breaking change"
	CauseIntentUnauthorized   = "the merge intent could not be authorized"
	CauseApprovalDeskWithheld = "the approval desk withheld this merge"
	// CauseReviewOff: the contributor lane wants a reviewer verdict the hive
	// will never ask for (contributor-lane:review-off).
	CauseReviewOff = "the contributor lane needs a reviewer verdict (`auto_merge.contributor_lane.require_reviewer_verdict`), but this hive does not dispatch the review swarm (`review.require_approval` and `review.fan_out` must both be on), so no verdict will come for this head; a person merges it, or the owner turns the review swarm on or the verdict requirement off"
	// CauseWorkflowPathManual is the workflow-path fence read as a rule a
	// person merges around. The fence has held more than CI definitions
	// since #28724, so the caption names every class FencedFileList holds.
	CauseWorkflowPathManual = "the PR edits " + FencedFileList + ", which the lane never merges unattended"
	// CauseWorkflowPathAwaitingApproval is the same fence awaiting the
	// owner's explicit approval (hivecommons/hive#14664).
	CauseWorkflowPathAwaitingApproval = "the PR edits " + FencedFileList + ": awaiting owner approval — a hive owner / trusted merger's GitHub **Approve** review on the current head (or a `/hive decision approve` reply, typed on the PR or from the dashboard) releases the fence and the hive merges it; approval on an earlier head does not count unless the hive's own merge of the base branch is all that moved the head, so re-approve after a push"
)

// CauseWorkflowApprovalUntrusted is the cause when the repository's
// ok-to-test command belongs to Prow, which does not trust the Hive App.
func CauseWorkflowApprovalUntrusted() string {
	return "GitHub Actions is holding the workflow runs for approval and Hive cannot start them: `" + WorkflowApprovalCommand + "` on this repository belongs to Prow, which does not trust the Hive App. A maintainer must comment `" + WorkflowApprovalCommand + "` (and `/lgtm` + `/approve` for tide), or install `" + oktotest.WorkflowPath + "` (`hivectl ok-to-test-template`) so the repository GITHUB_TOKEN approves trusted same-repo bot runs on Hive's command."
}

// CauseWorkflowApprovalWorkflowMissing is the cause when runs stay held after
// the hive posted the command and the repository has no ok-to-test workflow.
func CauseWorkflowApprovalWorkflowMissing() string {
	return "GitHub Actions is still waiting after Hive posted `" + WorkflowApprovalCommand + "`. Install the self-contained `" + oktotest.WorkflowPath + "` below (or render it with `hivectl ok-to-test-template`) so the repository GITHUB_TOKEN can approve trusted same-repo bot runs, or manually approve the runs from the PR checks banner."
}

// CauseWorkflowApprovalRequired is the cause when runs are held and the hive
// has just posted the command.
func CauseWorkflowApprovalRequired() string {
	return "GitHub Actions is waiting for workflow approval. Hive posted `" + WorkflowApprovalCommand + "`; install `" + oktotest.WorkflowPath + "` (`hivectl ok-to-test-template`) if the runs do not start, or manually approve them from the PR checks banner."
}

// CauseWorkflowRunsHeld is the cause when GitHub holds the head's workflow
// runs for approval and the hive did not approve them (WorkflowRunsHeldPrefix):
// nothing the hive posts starts them, and its base refreshes would only make
// a new head whose runs are held again.
func CauseWorkflowRunsHeld(ids []string) string {
	runs := "the workflow runs"
	switch len(ids) {
	case 0:
	case 1:
		runs = "workflow run " + ids[0]
	default:
		runs = "workflow runs " + strings.Join(ids, ", ")
	}
	return "GitHub Actions is holding " + runs + " on this head for a maintainer's approval, and the hive's approval policy does not approve them on its own (an untrusted or fork head, or auto-approval is off). Until a maintainer reviews the change and clicks **Approve and run** in the PR's checks banner, no required check can report"
}

// CauseLaneReported is the fallback cause naming an unrecognised lane reason.
func CauseLaneReported(reason string) string {
	return "the lane reported `" + reason + "`"
}
