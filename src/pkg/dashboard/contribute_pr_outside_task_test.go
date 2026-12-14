package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/agentaudit"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

func countOutsideTaskAudit(t *testing.T, hub *ContributeWSHub) int {
	t.Helper()
	n := 0
	for _, e := range srvAuditEntries(t, hub) {
		if e.Action == agentaudit.AuditContributorPROutsideTask {
			n++
		}
	}
	return n
}

func TestAuditPROutsideTask(t *testing.T) {
	task := &WSTaskAssign{TaskID: "task-1", Kind: "issue", Repo: "org/a", Number: 941}
	pr := func(base, body string) ghpkg.PRVerification {
		return ghpkg.PRVerification{Author: "contrib", BaseRepo: base, Body: body}
	}
	tests := []struct {
		name string
		pr   ghpkg.PRVerification
		want int
	}{
		{"closes another issue in another repo", pr("org/b", "Fixes #424"), 1},
		{"closes another issue in the task repo", pr("org/a", "Closes #7"), 1},
		{"closes the task issue", pr("org/a", "Closes #941"), 0},
		{"no closing reference", pr("org/b", "Refs #5"), 0},
		{"other author", ghpkg.PRVerification{Author: "someone", BaseRepo: "org/b", Body: "Fixes #424"}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hub, _ := covK2Hub(t)
			hub.auditPROutsideTask(task, "https://github.com/"+tc.pr.BaseRepo+"/pull/1", "contrib", tc.pr)
			if got := countOutsideTaskAudit(t, hub); got != tc.want {
				t.Fatalf("contributor_pr_outside_task entries = %d, want %d", got, tc.want)
			}
		})
	}
}
