package main

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/proverlap"
)

// Trial-merge pass (hivecommons/hive#26264). The head comparison's levels
// are predictions until a trial merge measures them, and a trial merge needs
// the commits: this sweep keeps a read-only local mirror of each watched
// repository that has compared heads (one git fetch per pass, the git
// protocol and not the REST budget), merges every compared head onto the
// base tip, trials the pairs the file index relates and the trains the
// comparison shows, and stores the results keyed by the base tip they were
// made against. The stage tracker's next build upgrades the measured pairs
// to `conflict` or lowers them to `same-file`, and fills the trains'
// `consolidation.trial_merge`. Nothing pushes from the mirror and nothing
// here calls the REST API.

// prOverlapTrialsInterval is the minimum spacing between trial-merge passes.
// A pass is local git work bounded by max_per_pass merge-tree runs plus one
// incremental fetch; 15 minutes keeps the measurements within one base push
// of the present on an active repository.
const prOverlapTrialsInterval = 15 * time.Minute

// prOverlapTrialPass runs one repository's measurement pass; a var so the
// sweep's gating can be tested without a git remote (the pass itself is
// pkg/proverlap's, tested there against one).
var prOverlapTrialPass = func(ctx context.Context, merger *proverlap.TrialMerger, repo, url string, env []string, store *proverlap.Store, opts proverlap.Options, budget int) (proverlap.TrialPassStats, error) {
	merger.Env = env
	return merger.Pass(ctx, repo, url, store, opts, budget)
}

// prOverlapTrialsStarved is set while the host cannot start git processes
// (proverlap.IsProcessStartFailure). The first such pass logs a WARN; later
// ones log at INFO until a pass gets past the failure, so one stretch of
// host process exhaustion is one WARN and not a WARN per repository per
// pass, which self-reported as unclassified_error_repeated
// (hivecommons/hive#27260).
var prOverlapTrialsStarved atomic.Bool

// runPROverlapTrialsSweep runs one trial-merge pass over every configured
// repository the comparison has heads for.
func runPROverlapTrialsSweep(ctx context.Context, ghClient *github.Client, cfg *config.Config, logger *slog.Logger) {
	if ghClient == nil || cfg == nil || logger == nil {
		return
	}
	runPROverlapTrials(ctx, ghClient, cfg, prOverlapStore(), logger)
}

// runPROverlapTrials is the sweep over store: the settings gate it, and a
// repository the comparison has no heads for costs nothing.
func runPROverlapTrials(ctx context.Context, ghClient *github.Client, cfg *config.Config, store *proverlap.Store, logger *slog.Logger) {
	if ghClient == nil || cfg == nil || logger == nil || store == nil {
		return
	}
	pcfg := cfg.AutoMerge.PROverlap
	if !pcfg.IsEnabled() || !pcfg.TrialMerge.IsEnabled() {
		return
	}
	merger := &proverlap.TrialMerger{
		Root:     pcfg.TrialMerge.EffectiveMirrorDir(),
		MaxBytes: pcfg.TrialMerge.EffectiveMaxMirrorSizeBytes(),
		Log:      logger.Debug,
	}
	opts := prOverlapAnalyzeOptions(pcfg)
	budget := pcfg.TrialMerge.EffectiveMaxPerPass()
	for _, configured := range ghClient.Repositories() {
		// The recorder files heads under owner/name; a configured bare name
		// resolves against the client's organization the same way.
		owner, name := ghClient.SplitRepo(configured)
		repo := owner + "/" + name
		if len(store.CurrentHeads(repo)) == 0 {
			continue
		}
		dir, err := merger.Dir(repo)
		if err != nil {
			logger.Warn("pr overlap trials: skipping repository", "repo", repo, "error", err)
			continue
		}
		url, env, err := ghClient.GitReadEnv(ctx, repo, dir)
		if err != nil {
			logger.Warn("pr overlap trials: no git remote for repository", "repo", repo, "error", err)
			continue
		}
		stats, err := prOverlapTrialPass(ctx, merger, repo, url, env, store, opts, budget)
		if proverlap.IsProcessStartFailure(err) {
			// The host is out of processes or memory: every further git
			// run this pass would fail the same way and add to the load.
			// Stop here; the next pass retries.
			const msg = "pr overlap trials: host cannot start git; skipping the rest of this pass"
			if prOverlapTrialsStarved.CompareAndSwap(false, true) {
				logger.Warn(msg, "repo", repo, "error", err)
			} else {
				logger.Info(msg, "repo", repo, "error", err)
			}
			return
		}
		prOverlapTrialsStarved.Store(false)
		if err != nil {
			logger.Warn("pr overlap trials: pass failed", "repo", repo, "error", err)
			continue
		}
		if stats.Runs > 0 || stats.Skipped > 0 {
			logger.Info("pr overlap trials: pass complete", "repo", repo,
				"heads", stats.Heads, "skipped", stats.Skipped, "pairs", stats.Pairs, "trains", stats.Trains, "runs", stats.Runs)
		}
	}
}
