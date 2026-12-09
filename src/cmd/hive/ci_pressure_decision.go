package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const (
	ciPressureNormal    = "normal"
	ciPressureBusy      = "busy"
	ciPressureSaturated = "saturated"
)

type ciPressureDecision struct {
	Level  string
	Mode   string
	Defer  bool // always false in this slice: observe only
	Reason string
}

// decideCIPressure is the pure level derivation (hivecommons/hive#22649),
// shaped like decideEvalBudgetWork: either threshold reaching its saturated
// bound is saturated, else either reaching its busy bound is busy. A zero
// threshold never trips. Nothing is deferred in any mode yet.
func decideCIPressure(cfg config.CIPressureConfig, queued int, oldest time.Duration) ciPressureDecision {
	d := ciPressureDecision{Level: ciPressureNormal, Mode: cfg.Mode}
	switch {
	case cfg.QueuedSaturated > 0 && queued >= cfg.QueuedSaturated:
		d.Level, d.Reason = ciPressureSaturated, "queued_saturated"
	case cfg.OldestQueuedSaturated > 0 && oldest >= cfg.OldestQueuedSaturated:
		d.Level, d.Reason = ciPressureSaturated, "oldest_queued_saturated"
	case cfg.QueuedBusy > 0 && queued >= cfg.QueuedBusy:
		d.Level, d.Reason = ciPressureBusy, "queued_busy"
	case cfg.OldestQueuedBusy > 0 && oldest >= cfg.OldestQueuedBusy:
		d.Level, d.Reason = ciPressureBusy, "oldest_queued_busy"
	}
	return d
}

// ciPressureProber is the one GitHub read the signal needs.
type ciPressureProber func(ctx context.Context, repo string, now time.Time) (github.CIPressureProbe, error)

// observeCIPressure probes each repo (at most github.CIPressureProbeCalls list
// calls per repo), derives the level and publishes it for the repo card and
// /api/status. With scope org the repos' queues are summed and every repo
// carries the org-wide level. A repo whose probe fails keeps no entry.
func observeCIPressure(ctx context.Context, cfg config.CIPressureConfig, repos []string, probe ciPressureProber, now time.Time, logger *slog.Logger) map[string]github.CIPressureStatus {
	if cfg.Mode == config.CIPressureModeOff {
		return nil
	}
	probes := make(map[string]github.CIPressureProbe, len(repos))
	for _, repo := range repos {
		p, err := probe(ctx, repo, now)
		if err != nil {
			logger.Debug("ci pressure probe failed", "repo", repo, "error", err)
			continue
		}
		probes[repo] = p
	}
	if cfg.Scope == config.CIPressureScopeOrg {
		var sum github.CIPressureProbe
		for _, p := range probes {
			sum.Queued += p.Queued
			sum.InProgress += p.InProgress
			sum.OldestQueued = max(sum.OldestQueued, p.OldestQueued)
		}
		for repo := range probes {
			probes[repo] = sum
		}
	}
	out := make(map[string]github.CIPressureStatus, len(probes))
	for repo, p := range probes {
		d := decideCIPressure(cfg, p.Queued, p.OldestQueued)
		out[repo] = github.CIPressureStatus{
			Level: d.Level, Queued: p.Queued, InProgress: p.InProgress,
			OldestQueuedAgeS: int64(p.OldestQueued / time.Second),
			ObservedAt:       now.UTC().Format(time.RFC3339),
		}
		logger.Info("ci pressure", "repo", repo, "level", d.Level, "reason", d.Reason,
			"queued", p.Queued, "in_progress", p.InProgress, "oldest_queued", p.OldestQueued.String(),
			"mode", d.Mode, "deferred", false)
	}
	return out
}
