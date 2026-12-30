package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/datajanitor"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/tokens"
)

// Collector caches persisted on the /data PVC so a pod roll resumes from
// the last-known counts instead of nil (#2329).
const (
	fleetStatsPersistPath = "/data/fleet-stats.json"
	activityPersistPath   = "/data/activity.json"
	repoCostPersistPath   = "/data/repo-cost.json"
	launchCostPersistPath = "/data/launch-cost.json"
	savedBoardPath        = "/data/activity-monitor-board.json"
)

// ctxCollector is the shape shared by every ctx-bound dashboard collector
// bootCollectors starts (metrics, fleet stats, activity, repo cost).
type ctxCollector interface{ Start(ctx context.Context) }

// pvcPersister is the shape shared by the collectors that cache on the PVC.
type pvcPersister interface{ EnablePersistence(path string) }

// bootCollectorsDeps are bootCollectors' long-lived effects (#7571, step 2):
// the collector goroutines, the PVC persistence enables (each reads its
// cache from disk), the bot-login lookup that reaches GitHub when ai_author
// is unset, and the cached-actionable read. Collector construction and the
// refreshDashboard closure run for real.
type bootCollectorsDeps struct {
	startTokenCollector    func(c *tokens.Collector, stop <-chan struct{})
	startCollector         func(ctx context.Context, name string, c ctxCollector)
	enablePersistence      func(name string, p pvcPersister, path string)
	lookupTokenLogin       func(token, apiURL string) (string, error)
	startContributeMetrics func(ctx context.Context, srv *dashboard.Server)
	// startClankerScaleHistory runs the per-group scale sampler for the
	// "All agents" sparklines (hivecommons/hive#28700). Nil by default: the
	// generic defaults cannot reach the deps-held store, so bootCollectors
	// itself wires the real loop (and tests leave it nil to start nothing).
	startClankerScaleHistory func(ctx context.Context, srv *dashboard.Server)
	startCompliancePosture   func(ctx context.Context, srv *dashboard.Server)
	readLastActionable       func() ([]byte, error)
	// savedBoardPath is where the activity monitor is saved for the next
	// process. Empty (as in tests) saves and shows nothing.
	savedBoardPath string
	// startDataJanitor runs the /data janitor loop. Nil (as in tests) wires
	// the janitor for /api/status but never starts a loop over the real /data.
	startDataJanitor func(ctx context.Context, j *datajanitor.Janitor)
}

// defaultBootCollectorsDeps takes the daemon's logger so the loops it
// starts are named and panic-attributed (#26055, extended to every spawn
// path in #28086): a panic in a collector or the data janitor is logged
// with the loop's name, panic value and stack before the process dies as
// it always did. startContributeMetrics and startCompliancePosture spawn
// inside the dashboard package, which carries its own guard.
func defaultBootCollectorsDeps(logger *slog.Logger) bootCollectorsDeps {
	return bootCollectorsDeps{
		startTokenCollector: func(c *tokens.Collector, stop <-chan struct{}) {
			spawnBackgroundLoop(logger, "token-collector", func() { c.Start(stop) })
		},
		startCollector: func(ctx context.Context, name string, c ctxCollector) {
			spawnBackgroundLoop(logger, name, func() { c.Start(ctx) })
		},
		enablePersistence: func(_ string, p pvcPersister, path string) { p.EnablePersistence(path) },
		lookupTokenLogin: func(token, apiURL string) (string, error) {
			botUser, err := github.ValidateToken(token, apiURL)
			if err != nil {
				return "", err
			}
			return botUser.Login, nil
		},
		startContributeMetrics: func(ctx context.Context, srv *dashboard.Server) { srv.StartContributeMetrics(ctx) },
		startCompliancePosture: func(ctx context.Context, srv *dashboard.Server) { srv.StartCompliancePosture(ctx) },
		readLastActionable:     func() ([]byte, error) { return os.ReadFile(lastActionablePath) },
		savedBoardPath:         savedBoardPath,
		startDataJanitor: func(ctx context.Context, j *datajanitor.Janitor) {
			spawnBackgroundLoop(logger, "data-janitor", func() { j.Start(ctx) })
		},
	}
}
