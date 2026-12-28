package dashboard

import (
	"context"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// acceptFinishedDraftPR credits a worker with the draft pull request the hub
// told it to finish (unfinishedDraftPromptSection, hivecommons/hive#26549).
//
// Such a pull request was opened by an earlier task, often by another
// contributor, so the two checks a completion normally passes both refuse it:
// VerifyReportedPR compares the author with the worker, and the relay drops a
// pull request created before the task started and reports none. A worker that
// finished the draft and marked it ready was booked idle, as if it had
// produced nothing.
//
// The hub therefore reads the pull request it named itself (task.FinishPR),
// whatever the relay reported. All of these must hold, or pr and prURL come
// back unchanged:
//   - the completion has no verified pull request and is a plain idle, so a
//     no_work_needed, blocked or wrong_base conclusion stands;
//   - the assignment told this worker to finish a draft;
//   - that pull request is in the task's repository, and is open or merged;
//   - it is no longer a draft and has no do-not-merge label. It was a draft
//     when the hub handed the task out, so this is the sign of finished work.
func (h *ContributeWSHub) acceptFinishedDraftPR(task *WSTaskAssign, pr ghpkg.PRVerification, prURL, username, verdict string) (ghpkg.PRVerification, string) {
	if pr.Verified || task == nil || task.Kind != "issue" || task.FinishPR <= 0 || verdict != completionVerdictIdle {
		return pr, prURL
	}
	if forge := strings.TrimSpace(task.Forge); forge != "" && forge != config.ForgeGitHub {
		return pr, prURL
	}
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.GHClient == nil {
		return pr, prURL
	}
	ctx := h.server.deps.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	finishURL := fmt.Sprintf("https://github.com/%s/pull/%d", task.Repo, task.FinishPR)
	got := h.server.deps.GHClient.VerifyReportedPR(ctx, task.Repo, finishURL, username)
	if !got.Verified && !got.AuthorMismatch {
		return pr, prURL
	}
	if got.NeverMerges || (!got.Merged && !strings.EqualFold(got.State, "open")) {
		return pr, prURL
	}
	got.Verified = true
	got.AuthorMismatch = false
	got.Reason = ""
	if h.logger != nil {
		h.logger.Info("[contribute-ws] completion credited with the draft pull request the task was told to finish",
			"repo", task.Repo, "issue", task.Number, "pr_url", finishURL, "author", got.Author, "username", username)
	}
	return got, finishURL
}

// setLeaseFinishPR records on the lease which draft pull request the task was
// told to finish, so a task resumed after a reconnect or a hub restart is
// still credited with it. A failed save is only logged: the lease in memory
// keeps the number.
func (h *ContributeWSHub) setLeaseFinishPR(identity, taskID string, number int) {
	if h == nil || identity == "" || taskID == "" || number <= 0 {
		return
	}
	h.leaseMu.Lock()
	defer h.leaseMu.Unlock()
	l := h.leases[leaseKey(identity, taskID)]
	if l == nil {
		return
	}
	l.finishPR = number
	if err := h.saveLeasesLocked(); err != nil {
		h.logger.Warn("[contribute-ws] lease finish-PR number not persisted", "task", taskID, "error", err)
	}
}
