package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
	"github.com/hivecommons/hive/pkg/evidence/refactor"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/hotspot"
)

var refactorSweep struct {
	sync.Mutex
	last time.Time
}

// runRefactorFiler reprocesses the latest snapshot pair, including snapshots
// written before the feature was enabled or after a previous filing failure.
func runRefactorFiler(ctx context.Context, cfg *config.Config, stores map[string]*beads.Store, logger *slog.Logger) {
	if cfg == nil || !cfg.Evidence.IsEnabled() || !cfg.Evidence.Refactor.Enabled {
		return
	}
	if !refactorSweep.TryLock() {
		return
	}
	defer refactorSweep.Unlock()
	now := time.Now()
	if !refactorSweep.last.IsZero() && now.Sub(refactorSweep.last) < time.Hour {
		return
	}
	refactorSweep.last = now
	fileRefactorSnapshots(ctx, cfg, stores, logger, github.ReviewEvidenceRoot, hotspotStore(), now)
}

func fileRefactorSnapshots(ctx context.Context, cfg *config.Config, stores map[string]*beads.Store, logger *slog.Logger, root string, hotspots *hotspot.Store, now time.Time) {
	// The two refactor-bead filers share no dedupe or caps, so only one may run
	// (hivecommons/hive#21524: one open bead per function).
	if cfg.Evidence.Complexity.RefactorBeads {
		logger.Warn("refactor filer: skipped because evidence.complexity.refactor_beads is on; turn it off to use evidence.refactor")
		return
	}
	quality, ok := cfg.EnabledAgents()["quality"]
	store := stores["quality"]
	if !ok || store == nil || quality.BeadsDir == "" {
		logger.Warn("refactor filer: quality bead store unavailable")
		return
	}
	series, err := complexity.LoadSeries(root, 2)
	if err != nil {
		logger.Warn("refactor filer: loading snapshots failed", "error", err)
		return
	}
	managed := make(map[string]bool)
	for _, repo := range complexityRepos(cfg) {
		managed[repo] = true
	}
	for _, repo := range series {
		if ctx.Err() != nil {
			return
		}
		if !managed[repo.Repo] || len(repo.Snapshots) < 2 {
			continue
		}
		candidates := refactor.Diff(repo.Snapshots[0], repo.Snapshots[1], refactorChurn(hotspots, repo.Repo, now, time.Duration(cfg.Governor.HotspotWindowDaysOrDefault())*24*time.Hour))
		if len(candidates) == 0 {
			continue
		}
		created, err := refactor.File(store, refactor.FileOptions{
			Enabled: true, StoreDir: quality.BeadsDir,
			WeeklyCap: cfg.Evidence.Refactor.WeeklyCap, Now: now,
		}, candidates)
		if err != nil {
			logger.Warn("refactor filer: filing failed", "repo", repo.Repo, "error", err)
		} else if len(created) > 0 {
			logger.Info("refactor filer: filed quality beads", "repo", repo.Repo, "count", len(created))
		}
	}
}

// Count all observed PRs in the advisor's window, not only files that passed
// its hotspot thresholds. A low-churn regression still needs its actual rank.
func refactorChurn(store *hotspot.Store, repo string, now time.Time, window time.Duration) []hotspot.Hotspot {
	prs, _ := store.Snapshot(repo)
	counts := make(map[string]int)
	since := now.Add(-window)
	for _, pr := range prs {
		if !pr.ClosedAt.IsZero() && pr.ClosedAt.Before(since) {
			continue
		}
		seen := make(map[string]bool, len(pr.Files))
		for _, file := range pr.Files {
			if file != "" && !seen[file] {
				counts[file]++
				seen[file] = true
			}
		}
	}
	result := make([]hotspot.Hotspot, 0, len(counts))
	for file, count := range counts {
		result = append(result, hotspot.Hotspot{Repo: repo, File: file, PRs: count})
	}
	return result
}
