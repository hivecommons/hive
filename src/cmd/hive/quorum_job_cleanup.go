package main

import (
	"context"
	"log/slog"

	"github.com/hivecommons/hive/crux/kubejob"
	"github.com/hivecommons/hive/pkg/config"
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
// left in hive's namespace with nothing to manage them (#27251). It runs at
// every boot with the Quorum pod mode off; with the mode on it must not: the
// pod start's takeover lists the hive-quorum-* Jobs itself, replaces the
// stale ones and waits out a live manager's, so reaping here would race that
// start. The mode check is Config.QuorumPodModeActive, the same predicate the
// gate uses, so a reap can never disagree with the gate about whether the
// mode is on.
func startLeftoverQuorumJobRemoval(ctx context.Context, cfg *config.Config, audit func(user, action, detail, agent string), logger *slog.Logger) {
	if cfg.QuorumPodModeActive() {
		if logger != nil {
			logger.Info("[meetings] leftover quorum job removal skipped: the quorum pod mode's start owns the hive-quorum-* jobs")
		}
		return
	}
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
