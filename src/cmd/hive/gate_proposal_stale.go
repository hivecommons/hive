package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// gateProposalStaleSched throttles the stale gate-proposal sweep
// (github.SweepStaleGateProposals, hivecommons/hive#24267) to the
// hard-suppress reconcile cadence, the same pass the park re-check rides:
// both read every open issue parked at the needs-decision stage.
var gateProposalStaleSched = &hardSuppressReconcileGate{now: time.Now}

func runGateProposalStaleSweep(ctx context.Context, cfg *config.Config, ghClient *github.Client, logger *slog.Logger) {
	runGateProposalStaleSweepWith(ctx, cfg, ghClient, logger, gateProposalStaleSched)
}

// runGateProposalStaleSweepWith is runGateProposalStaleSweep with the
// schedule gate injected for tests. It returns without touching GitHub
// unless decisions.gate_proposal.stale_after is set to a positive duration:
// the sweep ships default-off (#24267), so an unconfigured hive keeps its
// current behavior exactly.
func runGateProposalStaleSweepWith(ctx context.Context, cfg *config.Config, ghClient *github.Client, logger *slog.Logger, gate *hardSuppressReconcileGate) {
	if cfg == nil || ghClient == nil {
		return
	}
	staleAfter := cfg.Decisions.GateProposal.StaleAfterDuration()
	if staleAfter <= 0 {
		return
	}
	if !gate.due(cfg.Issues.EffectiveHardSuppressReconcileInterval()) {
		return
	}
	result, err := ghClient.SweepStaleGateProposals(ctx, github.GateProposalSweepConfig{
		Repos:      ghClient.Repositories(),
		StaleAfter: staleAfter,
	})
	if err != nil {
		logger.Warn("gate-proposal stale sweep incomplete", "error", err)
	}
	if result != nil {
		logger.Info("gate-proposal stale sweep complete",
			"posted", result.Posted,
			"updated", result.Updated,
			"held", result.Held,
			"skipped", result.Skipped,
			"items", len(result.Items),
		)
	}
}
