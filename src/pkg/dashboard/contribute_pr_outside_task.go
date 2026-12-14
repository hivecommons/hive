package dashboard

import (
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/agentaudit"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// auditPROutsideTask records one contributor_pr_outside_task entry when the
// PR a contributor task reported closes an issue other than the task's own
// (hivecommons/hive#21282). The PR may live in any repository, so it is read
// from the lookup even when verification failed on the base repo, but only
// when the contributor authored it. Audit only: nothing is blocked.
func (h *ContributeWSHub) auditPROutsideTask(task *WSTaskAssign, prURL, username string, pr ghpkg.PRVerification) {
	if h == nil || h.server == nil || task == nil || task.Kind != "issue" || task.Number <= 0 || username == "" {
		return
	}
	if pr.Reason == reportedPRUnrelatedReason || !strings.EqualFold(pr.Author, username) || pr.BaseRepo == "" {
		return
	}
	var outside []string
	for _, ref := range ghpkg.ParseClaimedIssues(pr.Body, pr.BaseRepo) {
		if strings.EqualFold(ref.Repo, task.Repo) && ref.Issue == task.Number {
			return
		}
		outside = append(outside, ref.Repo+"#"+strconv.Itoa(ref.Issue))
	}
	if len(outside) == 0 {
		return
	}
	h.server.AgentAuditSink().Record("system", agentaudit.AuditContributorPROutsideTask, task.TaskID,
		agentaudit.Fields("task_issue", task.Repo+"#"+strconv.Itoa(task.Number), "pr", prURL,
			"closes", strings.Join(outside, ","), "contributor", username))
}
