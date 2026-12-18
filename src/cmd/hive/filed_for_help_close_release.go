package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// filedForHelpCloseSched throttles the filed-for-help close-release sweep
// (github.SweepFiledForHelpOnClosedIssues, hivecommons/hive#24307) to the
// hard-suppress reconcile cadence, the same pass the park re-check and the
// stale gate-proposal sweep ride: all three read parked or closed issue
// listings.
var filedForHelpCloseSched = &hardSuppressReconcileGate{now: time.Now}

func runFiledForHelpCloseReleaseSweep(ctx context.Context, cfg *config.Config, ghClient *github.Client, logger *slog.Logger) {
	runFiledForHelpCloseReleaseSweepWith(ctx, cfg, ghClient, logger, filedForHelpCloseSched)
}

// runFiledForHelpCloseReleaseSweepWith is runFiledForHelpCloseReleaseSweep
// with the schedule gate injected for tests. It returns without touching
// GitHub unless decisions.filed_for_help.release_on_close is set: the sweep
// ships default-off (#24307), so an unconfigured hive keeps its current
// behavior exactly.
func runFiledForHelpCloseReleaseSweepWith(ctx context.Context, cfg *config.Config, ghClient *github.Client, logger *slog.Logger, gate *hardSuppressReconcileGate) {
	if cfg == nil || ghClient == nil {
		return
	}
	if !cfg.Decisions.FiledForHelp.ReleaseOnClose {
		return
	}
	if !gate.due(cfg.Issues.EffectiveHardSuppressReconcileInterval()) {
		return
	}
	result, err := ghClient.SweepFiledForHelpOnClosedIssues(ctx, github.FiledForHelpCloseSweepConfig{
		// ActiveRepositories, not Repositories: a paused repo gets no
		// marker stripped from it (#6203).
		Repos: ghClient.ActiveRepositories(),
	})
	if err != nil {
		logger.Warn("filed-for-help close-release sweep incomplete", "error", err)
	}
	if result != nil {
		logger.Info("filed-for-help close-release sweep complete",
			"released", result.Released,
			"held", result.Held,
			"skipped", result.Skipped,
			"items", result.Items,
		)
	}
}
