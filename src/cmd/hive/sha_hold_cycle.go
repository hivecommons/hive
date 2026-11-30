package main

import (
	"context"
	"log/slog"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// enforceSHAHoldForCycle runs the eval cycle's SHA-hold sweep. The sweep is
// GitHub-only: a forge-only hive runs the cycle with a nil client
// (runEvalCycle), so it is skipped at debug level there instead of logging
// "SHA hold enforcement failed" once per cycle for work that can never run
// (hivecommons/hive#20515).
func enforceSHAHoldForCycle(ctx context.Context, cfg *config.Config, ghClient *github.Client, logger *slog.Logger) {
	if ghClient == nil {
		logger.Debug("skipping SHA hold enforcement: no repository is on GitHub")
		return
	}
	shaResult, shaErr := ghClient.EnforceSHAHold(ctx, github.SHAHoldConfig{
		PrimaryRepo:     cfg.Project.PrimaryRepo,
		AIAuthor:        cfg.Project.AIAuthor,
		InternalAuthors: []string{"hivecommons-hive[bot]", "kubestellar-hive[bot]", "hivecommons-hive-ghe[bot]", "kubestellar-hive-ghe[bot]", "github-actions[bot]", "dependabot[bot]", "copilot-swe-agent[bot]"},
		// Trusted reporters get the soft needs-sha label, not the hard
		// hold (hivecommons/hive#12002).
		TrustedAssociations: cfg.Project.IssueFilter.ReporterTrust.EffectiveTrustedAssociations(),
		TrustedLabel:        cfg.Issues.EffectiveSHAHoldTrustedLabel(),
	})
	if shaErr != nil {
		logger.Warn("SHA hold enforcement failed", "error", shaErr)
		return
	}
	logger.Info("SHA hold enforcement complete",
		"held", shaResult.Held,
		"unheld", shaResult.Unheld,
		"softened", shaResult.Softened,
		"skipped", shaResult.Skipped,
	)
}
