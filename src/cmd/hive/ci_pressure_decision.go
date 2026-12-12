package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/cipressure"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

const (
	ciPressureNormal    = github.CIPressureLevelNormal
	ciPressureBusy      = github.CIPressureLevelBusy
	ciPressureSaturated = github.CIPressureLevelSaturated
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
	return decideCIPressureProbe(cfg, github.CIPressureProbe{Queued: queued, OldestQueued: oldest})
}

// decideCIPressureProbe is decideCIPressure over a whole probe: under scope
// org the org-wide job thresholds (hivecommons/hive#22936) trip the level
// too, saturated before busy like the run thresholds. A zero jobs threshold
// (the default) never trips.
func decideCIPressureProbe(cfg config.CIPressureConfig, p github.CIPressureProbe) ciPressureDecision {
	d := ciPressureDecision{Level: ciPressureNormal, Mode: cfg.Mode}
	queued, oldest := p.Queued, p.OldestQueued
	jobs := cfg.Scope == config.CIPressureScopeOrg
	switch {
	case cfg.QueuedSaturated > 0 && queued >= cfg.QueuedSaturated:
		d.Level, d.Reason = ciPressureSaturated, "queued_saturated"
	case cfg.OldestQueuedSaturated > 0 && oldest >= cfg.OldestQueuedSaturated:
		d.Level, d.Reason = ciPressureSaturated, "oldest_queued_saturated"
	case jobs && cfg.QueuedJobsSaturated > 0 && p.QueuedJobs >= cfg.QueuedJobsSaturated:
		d.Level, d.Reason = ciPressureSaturated, "queued_jobs_saturated"
	case jobs && cfg.RunningJobsSaturated > 0 && p.RunningJobs >= cfg.RunningJobsSaturated:
		d.Level, d.Reason = ciPressureSaturated, "running_jobs_saturated"
	case cfg.QueuedBusy > 0 && queued >= cfg.QueuedBusy:
		d.Level, d.Reason = ciPressureBusy, "queued_busy"
	case cfg.OldestQueuedBusy > 0 && oldest >= cfg.OldestQueuedBusy:
		d.Level, d.Reason = ciPressureBusy, "oldest_queued_busy"
	case jobs && cfg.QueuedJobsBusy > 0 && p.QueuedJobs >= cfg.QueuedJobsBusy:
		d.Level, d.Reason = ciPressureBusy, "queued_jobs_busy"
	case jobs && cfg.RunningJobsBusy > 0 && p.RunningJobs >= cfg.RunningJobsBusy:
		d.Level, d.Reason = ciPressureBusy, "running_jobs_busy"
	}
	return d
}

// ciPressureProber is the one GitHub read the signal needs.
type ciPressureProber func(ctx context.Context, repo string, now time.Time) (github.CIPressureProbe, error)

// ciPressureAdmissionGate is the gate the saturation signal feeds; a seam for
// tests.
var ciPressureAdmissionGate = cipressure.Default

// observeCIPressure probes each repo (at most github.CIPressureProbeCalls list
// calls per repo), derives the level and publishes it for the repo card and
// /api/status. With scope org the repos' queues are summed and every repo
// carries the org-wide level. A repo whose probe fails keeps no entry.
//
// The same levels feed the saturated-mode admission gate (#22651) in enforce
// mode and clear it in observe and off. A repo that dropped out of the
// result stops gating at once.
func observeCIPressure(ctx context.Context, cfg config.CIPressureConfig, repos []string, probe ciPressureProber, now time.Time, logger *slog.Logger) map[string]github.CIPressureStatus {
	return observeCIPressureWithOrgJobs(ctx, cfg, repos, probe, nil, now, logger)
}

// ciPressureOrgJobsProber is the org-wide jobs read (hivecommons/hive#22936).
type ciPressureOrgJobsProber func(ctx context.Context, active []string, now time.Time) (github.CIPressureOrgJobs, error)

// observeCIPressureWithOrgJobs is observeCIPressure plus the org-wide jobs
// reading: under scope org with a jobs threshold set (cfg.OrgJobsProbe) the
// summed probe carries the org's queued and running jobs, so the hosted
// runner cap the hive's own repos cannot see trips the level. A nil orgJobs
// or a failed read leaves the job counts at zero.
func observeCIPressureWithOrgJobs(ctx context.Context, cfg config.CIPressureConfig, repos []string, probe ciPressureProber, orgJobs ciPressureOrgJobsProber, now time.Time, logger *slog.Logger) map[string]github.CIPressureStatus {
	if cfg.Mode == config.CIPressureModeOff {
		ciPressureAdmissionGate.SetLevels(nil, false)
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
		if orgJobs != nil && cfg.OrgJobsProbe() && len(probes) > 0 {
			if jobs, err := orgJobs(ctx, repos, now); err != nil {
				logger.Debug("ci pressure org jobs probe failed", "error", err)
			} else {
				sum.QueuedJobs, sum.RunningJobs = jobs.QueuedJobs, jobs.RunningJobs
				logger.Info("ci pressure org jobs", "queued_jobs", jobs.QueuedJobs, "running_jobs", jobs.RunningJobs,
					"repos_scanned", jobs.ReposScanned, "truncated", jobs.Truncated,
					"observed_at", jobs.ObservedAt.UTC().Format(time.RFC3339))
			}
		}
		for repo := range probes {
			probes[repo] = sum
		}
	}
	out := make(map[string]github.CIPressureStatus, len(probes))
	levels := make(map[string]string, len(probes))
	for repo, p := range probes {
		d := decideCIPressureProbe(cfg, p)
		out[repo] = github.CIPressureStatus{
			Level: d.Level, Queued: p.Queued, InProgress: p.InProgress,
			OldestQueuedAgeS: int64(p.OldestQueued / time.Second),
			ObservedAt:       now.UTC().Format(time.RFC3339),
			QueuedJobs:       p.QueuedJobs, RunningJobs: p.RunningJobs,
		}
		levels[repo] = d.Level
		logger.Info("ci pressure", "repo", repo, "level", d.Level, "reason", d.Reason,
			"queued", p.Queued, "in_progress", p.InProgress, "oldest_queued", p.OldestQueued.String(),
			"mode", d.Mode, "deferred", false)
	}
	ciPressureAdmissionGate.SetLevels(levels, cfg.Mode == config.CIPressureModeEnforce)
	return out
}

// ciPressureDeferredProducers names the speculative CI producers #22650
// parks for the cycle when governor.ci_pressure.mode is enforce and the
// level is busy or worse on the repo it would act on. Names that also name an API
// budget step (github.APIBudgetUnstickSteps) mean the same producer there.
var ciPressureDeferredProducers = []string{
	"stale_red_base_refresh",
	"held_pr_mergeability_refresh",
	"transient_ci_rerun",
	"shared_ci_rerun",
	"dependency_bot_rebase",
}

// ciPressureDeferral is the cycle's #22650 decision, shaped like
// evalBudgetDecision: Defer parks the speculative CI producers for the
// cycle, and SkippedSteps names them.
type ciPressureDeferral struct {
	Mode         string
	BusyOrWorse  bool
	Defer        bool
	SkippedSteps []string
}

// decideCIPressureDeferral is the pure deferral decision (#22650): enforce
// with the CI queue busy or worse defers the speculative CI producers for
// the cycle and logs each skip. observe and off defer nothing; observe logs
// the level only (observeCIPressure already does).
func decideCIPressureDeferral(mode string, busyOrWorse bool) ciPressureDeferral {
	d := ciPressureDeferral{Mode: mode, BusyOrWorse: busyOrWorse}
	if mode == config.CIPressureModeEnforce && busyOrWorse {
		d.Defer = true
		d.SkippedSteps = append(d.SkippedSteps, ciPressureDeferredProducers...)
	}
	return d
}

// ciPressureGate is one producer pass's #22650 decision, made per repo:
// enforce parks the producer on a repo whose own published level is busy or
// worse (github.CIPressureBusyOrWorseFor) and leaves the other repos running;
// observe logs where enforce would park. Each repo is decided and logged once
// per pass. The level is the last one the eval cycle published, so producers
// the sweep workers run between cycles see the same decision the publishing
// cycle would. A nil gate parks nothing.
type ciPressureGate struct {
	mode     string
	producer string
	logger   *slog.Logger
	decided  map[string]bool
}

func newCIPressureGate(cfg *config.Config, producer string, logger *slog.Logger) *ciPressureGate {
	mode := config.CIPressureModeOff
	if cfg != nil {
		mode = cfg.Governor.CIPressure().Mode
	}
	return &ciPressureGate{mode: mode, producer: producer, logger: logger, decided: map[string]bool{}}
}

// parked reports whether the producer is parked on repo this pass.
func (g *ciPressureGate) parked(repo string) bool {
	if g == nil || g.mode == config.CIPressureModeOff {
		return false
	}
	key := strings.ToLower(repo)
	if p, ok := g.decided[key]; ok {
		return p
	}
	d := decideCIPressureDeferral(g.mode, github.CIPressureBusyOrWorseFor(repo))
	g.decided[key] = d.Defer
	if g.logger != nil {
		switch {
		case d.Defer:
			g.logger.Info("ci pressure: producer parked for the cycle", "producer", g.producer, "repo", repo, "mode", d.Mode)
		case d.Mode == config.CIPressureModeObserve && d.BusyOrWorse:
			g.logger.Info("ci pressure: producer would be parked in enforce mode", "producer", g.producer, "repo", repo, "mode", d.Mode)
		}
	}
	return d.Defer
}

// allParked reports whether the producer is parked on every one of repos
// (false for none). A producer with a pass clock or sweep interval returns
// before spending it only then, so a hive whose every queue is backed up
// resumes on the first cycle after the level drops.
func (g *ciPressureGate) allParked(repos []string) bool {
	if len(repos) == 0 {
		return false
	}
	for _, repo := range repos {
		if !g.parked(repo) {
			return false
		}
	}
	return true
}

// ciPressureProducerSkipped is the one-repo form of ciPressureGate.parked.
func ciPressureProducerSkipped(cfg *config.Config, producer, repo string, logger *slog.Logger) bool {
	return newCIPressureGate(cfg, producer, logger).parked(repo)
}
