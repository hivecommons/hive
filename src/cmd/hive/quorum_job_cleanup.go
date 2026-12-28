package main

import (
	"context"
	"log/slog"

	"github.com/hivecommons/hive/crux/kubejob"
)

// quorumJobReapAuditAction is the audit-log action of one removed Quorum Job.
const quorumJobReapAuditAction = "quorum_job_reaped"

// quorumJobRemover is the part of kubejob.Launcher the boot cleanup uses.
type quorumJobRemover interface {
	RemoveLeftoverQuorumJobs(ctx context.Context) ([]string, error)
}

// newQuorumJobRemover builds the boot cleanup's remover. Tests replace it so
// a test run on a cluster-hosted CI runner never touches real Jobs.
var newQuorumJobRemover = func() quorumJobRemover { return &kubejob.Launcher{} }

// startLeftoverQuorumJobRemoval removes, in the background, the Quorum Jobs
// left in hive's namespace with nothing to manage them (#27251). Quorum pod
// mode (meetings.quorum.mode) does not exist yet, so it is off at every boot;
// the change that adds it must not call this when the mode is pod.
func startLeftoverQuorumJobRemoval(ctx context.Context, audit func(user, action, detail, agent string), logger *slog.Logger) {
	go removeLeftoverQuorumJobs(ctx, newQuorumJobRemover(), audit, logger)
}

// removeLeftoverQuorumJobs logs and audits each Job it removes.
func removeLeftoverQuorumJobs(ctx context.Context, remover quorumJobRemover, audit func(user, action, detail, agent string), logger *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, sandboxJobSweepTimeout)
	defer cancel()
	removed, err := remover.RemoveLeftoverQuorumJobs(ctx)
	for _, job := range removed {
		logger.Warn("audit: removed leftover quorum job", "job", job)
		if audit != nil {
			audit(sandboxJobSweepAuditUser, quorumJobReapAuditAction, "job="+job, "")
		}
	}
	if err != nil {
		logger.Warn("leftover quorum job removal incomplete", "error", err)
	}
}
