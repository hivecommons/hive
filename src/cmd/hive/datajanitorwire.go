package main

import (
	"time"

	"github.com/hivecommons/hive/pkg/datajanitor"
)

// wireDataJanitor starts the periodic /data janitor (hivecommons/hive#20927).
// It is on by default; data.janitor.enabled: false turns it off, and
// data.janitor.dry_run logs what would be freed without deleting.
func (b *boot) wireDataJanitor() {
	j := b.cfg.Data.Janitor
	if j.Enabled != nil && !*j.Enabled {
		b.logger.Info("data janitor disabled by config")
		return
	}
	interval := time.Duration(j.IntervalHours) * time.Hour
	if interval <= 0 {
		interval = sessionPruneInterval
	}
	cfg := datajanitor.Config{
		Root:               agentHomesRoot,
		PVCBytes:           int64(j.PVCSizeGiB) << 30,
		GuardPercent:       j.GuardPercent,
		WorktreeMaxAgeDays: j.WorktreeMaxAgeDays,
		CacheMaxAgeDays:    j.CacheMaxAgeDays,
		LogMaxAgeDays:      j.LogMaxAgeDays,
		OrphanMaxAgeDays:   j.OrphanMaxAgeDays,
		DryRun:             j.DryRun,
		// Worktrees and clones with uncommitted or unpushed work are never removed.
		Referenced: datajanitor.HasUnsavedGitWork,
	}
	// No AgentExists hook is wired yet, so the orphan rule stays off.
	go datajanitor.Loop(cfg, interval, 10*time.Minute, make(chan struct{}), b.logger)
}
