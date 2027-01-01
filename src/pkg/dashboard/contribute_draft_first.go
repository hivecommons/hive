package dashboard

import (
	"context"
	"strings"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// Draft-first for relay contributors (hivecommons/hive#22937). On a
// draft_first repo the task prompt asks the contributor to open its PR as a
// draft and leave it a draft; the verified task_complete is the contributor
// saying the work is finished, so the hub marks the PR ready for review
// then. With draft_first off for the repo this does nothing.

// taskPromptDraftFirst reports whether PRs for repo start as drafts.
func (h *ContributeWSHub) taskPromptDraftFirst(repo string) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	return h.server.deps.Config.RepoDraftFirst(repo)
}

// markDraftFirstReadyOnCompletion marks the task's verified PR ready for
// review when its repo is on draft_first and the PR is still a draft nobody
// has moved between draft and ready. Best effort, off the read loop.
func (h *ContributeWSHub) markDraftFirstReadyOnCompletion(task *WSTaskAssign, prURL string) {
	if task == nil || strings.TrimSpace(prURL) == "" || !h.taskPromptDraftFirst(task.Repo) {
		return
	}
	if task.SourceType != "" && task.SourceType != "github" {
		return
	}
	if h.server.deps.GHClient == nil {
		return
	}
	ref, err := ghpkg.ParsePRURL(prURL)
	if err != nil || !strings.EqualFold(ref.FullName(), task.Repo) {
		return
	}
	if h.server.deps.Config.IsRepoPaused(task.Repo) {
		return
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, prAttributionReconcileTimeout)
	defer cancel()
	outcome, err := h.server.deps.GHClient.MarkDraftFirstReady(ctx, task.Repo, ref.Number, "")
	if err != nil {
		h.logger.Warn("[contribute-ws] draft-first: could not mark the completed task's PR ready for review",
			"repo", task.Repo, "pr_url", prURL, "error", err.Error())
		return
	}
	if outcome == ghpkg.DraftFirstReadied {
		h.logger.Info("[contribute-ws] draft-first: task complete; marked its PR ready for review",
			"repo", task.Repo, "pr_url", prURL)
	}
}

// taskPromptReadyHint is the prompt's instruction on draft versus ready. Off
// draft-first it is the long-standing "open it ready" rule; on a draft_first
// repo (hivecommons/hive#22937) the PR opens as a draft and the hub marks it
// ready when the task completes, so the repository's full PR suite runs once
// on the finished head.
func taskPromptReadyHint(draftFirst bool) string {
	if draftFirst {
		return "This repository uses draft-first PRs: open the PR as a draft ('gh pr create --draft') " +
			"and do not mark it ready yourself. Push all of your finished work before you report done; " +
			"hive marks the PR ready for review when you report the task complete, which starts the " +
			"repository's full CI once on the finished head. "
	}
	return "Open it ready for review, not as a draft (do not pass --draft): a draft " +
		"is auto-labelled do-not-merge/work-in-progress and cannot merge. If a PR " +
		"is already open as a draft, mark it ready for review. "
}
