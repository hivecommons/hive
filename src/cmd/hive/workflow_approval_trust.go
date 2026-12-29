package main

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/github"
)

// auditHeldCIPrefix opens the audit action of a decision about held workflow
// runs: held_ci_approved, held_ci_refused, held_ci_left_to_a_person.
const auditHeldCIPrefix = "held_ci_"

// workflowApprovalTrust gives the held-run sweep the hive's trusted bots, the
// sensitive paths of a repository (the sentinel's, and security.sensitive_paths)
// and the audit log (hivecommons/hive#27841).
func workflowApprovalTrust(cfg *config.Config, dashSrv *dashboard.Server) github.WorkflowApprovalTrust {
	sentinelPaths := sentinelRepoSensitivePathsFunc(cfg)
	trust := github.WorkflowApprovalTrust{
		TrustedBots: cfg.AutoMerge.TrustedBotAuthorSet(),
		SensitivePaths: func(repo string) []string {
			return append(append([]string{}, sentinelPaths(repo)...), cfg.Security.SensitivePaths...)
		},
	}
	if dashSrv != nil {
		trust.Audit = func(d github.WorkflowApprovalDecision) {
			detail := fmt.Sprintf("head=%s author=%s runs=%v", d.Head, d.Author, d.RunIDs)
			if d.Why != "" {
				detail += " why=" + d.Why
			}
			dashSrv.AuditLogRecord("hive", auditHeldCIPrefix+strings.ReplaceAll(d.Outcome, "-", "_"), detail, "", d.Repo, d.Number)
		}
	}
	return trust
}
