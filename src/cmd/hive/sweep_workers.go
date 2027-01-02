package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/prnotice"
	"github.com/hivecommons/hive/pkg/rfcnotify"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// publishSweepConfig is called with cfgReloadMu held (or before the loop
// starts). Workers run on this snapshot and do not wait behind eval IO, but
// they are not cut off from the hive's live config (b.cfg). The client they
// are handed reads it through hooks applyGitHubClientConfigHooks installs,
// among them the serialized merge lane (SetSerializedLane with
// b.cfg.RepoMergeStrategy, and serializedLaneGate, whose merge lane checks
// b.cfg.RepoAutoMergeEnabled at the merge front). The automerge, sentinel,
// issue_unpark and good_first_issue jobs also pass b.cfg as live for the
// per-repository auto-merge switch (project.repo_policies[].auto_merge),
// which is on only while both the snapshot and b.cfg say on
// (repoAutoMergeEnabledFunc).
//
// The snapshot is republished when a governor cycle starts, when a file
// reload is applied, and after every config save (requestSweepConfigPublish):
// a dashboard or admin MCP Settings save, a hub heartbeat adoption, a pause,
// or the governor's own persist. A save made while no one holds cfgReloadMu
// republishes before it returns; one made while a governor cycle holds it is
// published when that cycle releases the lock (or reaches its persist), not
// at the next cycle. So a switch off applies at each lane's next repository
// and a switch on, like the rest of the owner's merge policy, as soon as the
// save is published. A snapshot that cannot be taken stores nil, and the
// workers skip their passes until one can.
//
// A save made after bootWatchersWith registers the observer but before the
// governor loop's first publish publishes early. The sweep workers and the
// release feed watcher start only after that first publish, so they are not
// switched on by it; the customers mention search, which reads b.cfg until
// a snapshot exists, reads the early copy instead.
//
// The copy is taken under the config save lock (SnapshotForPublish): it
// ranges over maps such as cfg.Agents, which Save and the SetXAndSave
// helpers write under that lock, and since it now runs right after a save on
// the saving goroutine it would otherwise race the next saver in a burst of
// pauses. The lock order is cfgReloadMu, then the save lock. No caller holds
// the save lock here: the after-save observer runs after the save lock is
// released, and the publish deferred in applyPendingReloadLocked runs after
// saveReloadedConfig has returned.
func (b *boot) publishSweepConfig() {
	// Cleared before the copy, so a save that lands while it is taken asks
	// again and is published by the next safe point.
	b.sweepConfigStale.Store(false)
	if b.cfg == nil {
		b.sweepConfig.Store(nil)
		return
	}
	cfg, err := b.cfg.SnapshotForPublish()
	if err != nil {
		b.logger.Error("cannot snapshot sweep configuration", "error", err)
		// Fail closed instead of continuing with an old write policy.
		b.sweepConfig.Store(nil)
		return
	}
	b.sweepConfig.Store(cfg)
}

// requestSweepConfigPublish is the config package's after-save observer
// (config.SetAfterSaveObserver): it runs on the saving goroutine once a save
// has written hive.yaml. Those saves never come back as a file reload (the
// save arms the watcher's SkipNext), so without this a change saved from the
// dashboard or the admin MCP reached the sweeps only at the next governor
// cycle.
//
// It never waits for cfgReloadMu, which a governor cycle holds for minutes.
// When the lock is free it publishes under it at once. When it is held, the
// request is left in sweepConfigStale and the holder publishes at its next
// safe point (applyPendingReloadLocked, run by unlockCfg and by the cycle's
// persist). The saver may hold locks of its own (a dashboard handler, the
// agent manager's pause callback), so it only publishes here: a reload or
// request that was parked while it held cfgReloadMu is applied by a fresh
// goroutine, as the watcher's own callback would.
func (b *boot) requestSweepConfigPublish() {
	b.sweepConfigStale.Store(true)
	if !b.cfgReloadMu.TryLock() {
		return
	}
	b.publishSweepConfig()
	b.cfgReloadMu.Unlock()
	if b.cfgWorkParked() {
		go func() {
			if b.cfgReloadMu.TryLock() {
				b.unlockCfg()
			}
		}()
	}
}

// publishRequestedSweepConfigLocked publishes the snapshot if a save asked
// for it while the lock was held. Caller holds cfgReloadMu.
func (b *boot) publishRequestedSweepConfigLocked() {
	if b.sweepConfigStale.Load() {
		b.publishSweepConfig()
	}
}

type sweepClass int

const (
	sweepEssential sweepClass = iota
	sweepUnstick
	sweepOptional
)

// String names the class in logs.
func (c sweepClass) String() string {
	switch c {
	case sweepEssential:
		return "essential"
	case sweepUnstick:
		return "unstick"
	case sweepOptional:
		return "optional"
	}
	return "unknown"
}

type sweepJob struct {
	name     string
	interval func(*config.Config) time.Duration
	class    sweepClass
	run      func(context.Context, *github.Client, *config.Config)
}

// runTagged runs the job with its GitHub REST calls attributed to
// "hive:<name>" in /api/gh-rate-limits. Calls a sweep already tags more
// narrowly keep their own name; before this, every untagged call from every
// sweep was reported as plain "hive".
func (j sweepJob) runTagged(ctx context.Context, gh *github.Client, cfg *config.Config) {
	j.run(github.WithRESTCaller(ctx, "hive:"+j.name), gh, cfg)
}

// sweepStartupSpread is the window the non-essential sweeps' first passes are
// spread across after a start. All workers start in the same second; on a
// cold ETag cache their first passes each listed every repo at once, all
// judged against one API budget reading, and a restart spent much of the
// hourly quota in minutes (2026-11-06). Spread out, later passes revalidate
// lists earlier ones fetched (a 304 is free) and see the budget they left.
const sweepStartupSpread = 5 * time.Minute

// sweepFirstDelays is each job's first-pass offset after start: zero for
// essential sweeps, evenly spaced inside sweepStartupSpread for the rest.
// Only the first pass moves; later passes keep each job's interval.
func sweepFirstDelays(jobs []sweepJob) []time.Duration {
	delays := make([]time.Duration, len(jobs))
	spread := 0
	for _, job := range jobs {
		if job.class != sweepEssential {
			spread++
		}
	}
	k := 0
	for i, job := range jobs {
		if job.class == sweepEssential {
			continue
		}
		k++
		delays[i] = sweepStartupSpread * time.Duration(k) / time.Duration(spread+1)
	}
	return delays
}

// runSweepWorker owns one job's state and timer. Its synchronous callback is
// the single-flight: there can never be two passes of this sweep in flight.
// Reset the heartbeat after IO so slow passes do not queue timer events.
// The short heartbeat also observes shortened intervals after config reload.
// The first pass waits firstDelay after start, never longer than one interval.
func runSweepWorker(ctx context.Context, job sweepJob, firstDelay time.Duration, snapshot func() *config.Config, newTicker func(time.Duration) loopTicker, now func() time.Time, fire func(*config.Config, uint64)) {
	ticker := newTicker(time.Second)
	defer ticker.Stop()
	started := now()
	var last time.Time
	var attempts uint64
	for {
		if ctx.Err() != nil {
			return
		}
		if cfg := snapshot(); cfg != nil {
			at := now()
			interval := job.interval(cfg)
			if last.IsZero() && at.Sub(started) >= min(firstDelay, interval) || !last.IsZero() && at.Sub(last) >= interval {
				last = at
				attempts++
				fire(cfg, attempts)
				ticker.Reset(time.Second)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.Chan():
		}
	}
}

func (b *boot) sweepJobs() []sweepJob {
	fixed := func(d time.Duration) func(*config.Config) time.Duration {
		return func(*config.Config) time.Duration { return d }
	}
	baseInterval := func(cfg *config.Config) time.Duration {
		if cfg.Governor.EvalIntervalS <= 0 {
			return 5 * time.Minute
		}
		return time.Duration(cfg.Governor.EvalIntervalS) * time.Second
	}
	// Initialize shared hook state before any worker starts.
	gfi, first, coverage, notify := b.gfiState(), b.firstTimerState(), b.rfcCoverageState(), b.rfcNotifyState()
	var unparkLast time.Time
	sharedCIIssues := github.NewSharedCIIssueTracker()
	return []sweepJob{
		{"automerge", fixed(autoMergeSweepInterval), sweepEssential, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			// Workers start before the first eval finishes. A nil snapshot
			// means the freshness guard would be absent, not fail closed.
			last := b.lastActionable.Load()
			if last == nil {
				return
			}
			ctx = github.WithIrreversibleGuard(ctx, gh.SnapshotFreshnessGuard(last, time.Now))
			runAutoMergeSweepIfDue(ctx, gh, cfg, b.cfg, b.dashSrv, nil, b.logger)
		}},
		{"supersession", fixed(supersessionSweepInterval), sweepUnstick, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runSupersessionSweepIfDue(ctx, gh, cfg, b.dashSrv, nil, b.logger)
		}},
		{"duplicate_fix", fixed(duplicateFixSweepInterval), sweepUnstick, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runDuplicateFixSweepIfDue(ctx, gh, cfg, b.dashSrv, nil, b.logger)
		}},
		// Acts on the dedupe agent's verified checklist findings
		// (hivecommons/hive#26376); off unless
		// scanner.act_on_dedupe_findings is set.
		{"dedupe_action", fixed(dedupeActionSweepInterval), sweepUnstick, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runDedupeActionSweepIfDue(ctx, gh, cfg, b.dashSrv, b.logger)
		}},
		// Trial merges for the early head comparison (#26264): local git on
		// a read-only mirror, no REST calls.
		{"pr_overlap_trials", fixed(prOverlapTrialsInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runPROverlapTrialsSweep(ctx, gh, cfg, b.logger)
		}},
		{"shared_ci_rerun", fixed(sharedCIRerunInterval), sweepUnstick, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runSharedCIRerunSweepIfDue(ctx, gh, cfg, b.dashSrv, nil, b.logger)
		}},
		// Detects branch-protection required contexts no workflow publishes
		// (hivecommons/pluk). Read-only: never edits protection.
		{"required_check_drift", fixed(requiredCheckDriftSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runRequiredCheckDriftSweepIfDue(ctx, gh, nil, b.logger)
		}},
		// Reconciles the live config against the persisted layers a restart
		// would boot from (hivecommons/hive#29523 section 3). Read-only: the
		// findings surface on the health summary and the Governor board.
		{"config_drift", fixed(configDriftSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runConfigDriftReconcileSweep(cfg, b.logger)
		}},
		{"red_main", fixed(redMainSweepInterval), sweepUnstick, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runRedMainSweepIfDue(ctx, gh, nil, b.logger)
		}},
		// Reads the last snapshot; files a [shared-ci] issue for a check
		// failing across a repository when no agent has.
		{"shared_ci_issues", fixed(sharedCIIssuesInterval), sweepUnstick, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runSharedCIIssuesSweep(ctx, gh, cfg, b.lastActionable.Load(), sharedCIIssues, b.dashSrv, b.logger)
		}},
		{"blocked_issues", fixed(blockedIssuesSweepInterval), sweepUnstick, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runBlockedIssuesSweepIfDue(ctx, gh, cfg, b.dashSrv, nil, b.logger)
		}},
		{"task_list", fixed(taskListSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runTaskListSweepIfDue(ctx, gh, b.dashSrv, nil, b.logger)
		}},
		{"duplicate", fixed(duplicateSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runDuplicateSweepIfDue(ctx, cfg, gh, b.dashSrv, nil, b.logger)
		}},
		// Keep the webhook-aware minimum/reconcile gates inside the unpark pass.
		{"issue_unpark", fixed(issueUnparkSweepWebhookInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runIssueUnparkSweepIfDue(ctx, gh, cfg, b.cfg, b.dashSrv, &unparkLast, b.logger)
		}},
		{"closed_issue_stage", fixed(closedIssueStageSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runClosedIssueStageSweepIfDue(ctx, gh, b.dashSrv, nil, b.logger)
		}},
		{"clarity_resume", fixed(clarityGateResumeSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runClarityGateResumeSweepIfDue(ctx, gh, cfg, b.dashSrv, nil, b.logger)
		}},
		{"prior_art_resume", fixed(priorArtGateResumeSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runPriorArtGateResumeSweepIfDue(ctx, gh, cfg, b.dashSrv, nil, b.logger)
		}},
		{"sentinel", fixed(sentinelSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runSentinelSweepIfDue(ctx, gh, cfg, b.cfg, b.dashSrv, nil, b.logger)
		}},
		{"legacy_fleet_report", fixed(legacyFleetReportSweepInterval), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runLegacyFleetReportSweepIfDue(ctx, gh, cfg, b.dashSrv, nil, b.logger)
		}},
		{"good_first_issue", func(cfg *config.Config) time.Duration { return cfg.GoodFirstIssue.IntervalOrDefault() }, sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runGoodFirstIssueSweepIfDue(ctx, gh, cfg, b.cfg, b.dashSrv, gfi, b.lastActionable.Load(), nil, b.logger)
		}},
		{"first_timer", baseInterval, sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runFirstTimerWelcome(ctx, gh, cfg, b.dashSrv, first, b.firstTimerKnownContributor, b.lastActionable.Load(), b.logger)
		}},
		{"rfc_existing", baseInterval, sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runRFCExistingCheck(ctx, newRFCCoverageForge(gh), cfg, b.dashSrv, coverage, b.lastActionable.Load(), b.logger)
		}},
		// Customers discovery (#18742) reads state the hive already holds and
		// is never handed the client: a pass makes no GitHub call.
		{"customers", fixed(customersSweepInterval), sweepOptional, func(ctx context.Context, _ *github.Client, cfg *config.Config) {
			b.runCustomersSweep(ctx, cfg)
		}},
		// Customers goal and satisfaction inference (#18742): opt-in, on the
		// meetings model route, suggestions only. Makes no GitHub call.
		{"customers_inference", fixed(customersInferenceInterval), sweepOptional, func(ctx context.Context, _ *github.Client, cfg *config.Config) {
			b.runCustomersInference(ctx, cfg)
		}},
		// Customers hub import (#19163): off unless
		// customers.hub_import.enabled and a hub registration. Posts only
		// salted hashes of confirmed customers' GitHub logins to the hub;
		// makes no GitHub call. Staleness expiry runs every pass.
		{"customers_hub_import", fixed(customersHubImportInterval), sweepOptional, func(ctx context.Context, _ *github.Client, cfg *config.Config) {
			b.runCustomersHubImport(ctx, cfg, "")
		}},
		// Customers enrichment (customers.enrichment): the public gitdm
		// snapshot, matched on the hive, and devstats on CNCF-project hives. Never handed the
		// GitHub client; with the sources off a pass only tidies.
		{"customers_enrichment", fixed(customersEnrichmentInterval), sweepOptional, func(ctx context.Context, _ *github.Client, cfg *config.Config) {
			b.runCustomersEnrichment(ctx, cfg)
		}},
		{"rfc_notify", fixed(rfcnotify.DefaultInterval + time.Second), sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runRFCNotifySweep(ctx, newRFCNotifySource(gh, notify), len(cfg.Project.Repos), cfg, b.dashSrv, notify, b.logger)
		}},
		// Operator PR notices (#25215): settle the parked stage notices whose
		// window has closed, re-checking each PR's current stage visit, and
		// send burst summaries. Fixed at 30s so a five-minute settle window
		// is honoured to the minute without a burst of timers.
		{"pr-notice-flush", fixed(prNoticeFlushInterval), sweepEssential, func(ctx context.Context, _ *github.Client, cfg *config.Config) {
			runPRNoticeFlush(cfg, b.logger)
		}},
		// Opt-in per repo (code_scanning.*); a pass with no enabled repo
		// makes no GitHub call.
		{"code_scanning", func(cfg *config.Config) time.Duration { return cfg.CodeScanning.IntervalOrDefault() }, sweepOptional, func(ctx context.Context, gh *github.Client, cfg *config.Config) {
			runCodeScanningSweep(ctx, gh, cfg, b.logger)
		}},
	}
}

func sweepBudgetSkipped(class sweepClass, decision evalBudgetDecision) bool {
	return class == sweepUnstick && decision.SkipUnstick || class == sweepOptional && decision.SkipOptional
}

// sweepBudgetSkipLog says in the log when the API budget sheds one sweep job
// and when the job runs again. A skipped pass used to leave no line at all,
// so a sweep that stood still for half an hour read the same as one that ran
// and found nothing. It writes one line per budget mode the job is shed in,
// not one per tick, and one when the job next runs. Each worker owns its log
// and calls it from its single-flight callback, so it needs no lock; it lives
// in memory and starts clean after a restart.
type sweepBudgetSkipLog struct {
	skipping bool
	mode     github.APIBudgetMode
	since    time.Time
}

// gate reports whether decision sheds job on this tick and logs the first
// shed tick in each budget mode. A tick skipped only by the optional cadence
// (governor.optional_sweep_every_n_cycles) in normal mode is not a budget
// skip and is not logged.
func (l *sweepBudgetSkipLog) gate(logger *slog.Logger, job sweepJob, decision evalBudgetDecision, now time.Time) bool {
	skipped := sweepBudgetSkipped(job.class, decision)
	if !skipped || decision.Mode == github.APIBudgetNormal {
		return skipped
	}
	if l.skipping && l.mode == decision.Mode {
		return true
	}
	if !l.skipping {
		l.since = now
	}
	l.skipping, l.mode = true, decision.Mode
	if logger != nil {
		logger.Info("governor sweep skipped for the GitHub API budget",
			"sweep", job.name, "class", job.class.String(), "mode", decision.Mode.String())
	}
	return true
}

// ran logs that job is running again after the budget shed it, with how long
// it was shed, and clears the log.
func (l *sweepBudgetSkipLog) ran(logger *slog.Logger, job sweepJob, now time.Time) {
	if !l.skipping {
		return
	}
	if logger != nil {
		logger.Info("governor sweep resumed after the GitHub API budget skip",
			"sweep", job.name, "class", job.class.String(), "last_mode", l.mode.String(),
			"skipped_s", int(now.Sub(l.since).Seconds()))
	}
	*l = sweepBudgetSkipLog{}
}

func (b *boot) startSweepWorkers() func() {
	ctx, cancel := context.WithCancel(b.ctx)
	var wg sync.WaitGroup
	jobs := b.sweepJobs()
	firstDelays := sweepFirstDelays(jobs)
	for i, job := range jobs {
		wg.Add(1)
		job.interval = apiBudgetPacedSweepInterval(job.interval)
		spawnBackgroundLoop(b.logger, "sweep-"+job.name, func() {
			defer wg.Done()
			var skipLog sweepBudgetSkipLog
			runSweepWorker(ctx, job, firstDelays[i], b.sweepConfig.Load, func(d time.Duration) loopTicker { return realTicker{time.NewTicker(d)} }, time.Now, func(cfg *config.Config, attempt uint64) {
				gh := b.currentGitHubClient()
				if gh == nil {
					return
				}
				decision := decideEvalBudgetWork(apiBudgetModeForClient(gh), cfg.Governor.OptionalSweepEveryNCycles, attempt)
				skipped := skipLog.gate(b.logger, job, decision, time.Now())
				if skipped {
					gh.RecordAPIBudgetSkippedSteps([]string{job.name})
				}
				started := time.Now()
				if b.dashSrv != nil {
					b.dashSrv.RecordSweepCadence(job.name, started, job.interval(cfg), !skipped, !skipped)
				}
				if skipped {
					return
				}
				skipLog.ran(b.logger, job, started)
				job.runTagged(ctx, gh, cfg)
				if b.dashSrv != nil {
					b.dashSrv.RecordSweepCadence(job.name, started, job.interval(cfg), true, false)
				}
				b.logger.Info("governor sweep complete", "sweep", job.name, "wall_s", time.Since(started).Seconds())
			})
		})
	}
	return func() { cancel(); wg.Wait() }
}

// prNoticeFlushInterval is the settle flusher's fixed cadence (#25215).
const prNoticeFlushInterval = 30 * time.Second

// runPRNoticeFlush settles and delivers due operator notices. It waits for a
// stage pass recorded since the engine started before trusting any pending
// item, so a notice that survived a restart is re-checked against a fresh
// stage read rather than the previous process's record.
func runPRNoticeFlush(cfg *config.Config, logger *slog.Logger) {
	engine := prNoticeEngine()
	if engine == nil {
		return
	}
	now := time.Now()
	if engine.StagePassPending() && stagePassedSince(stagelabels.Shared(), engine.StartedAt()) {
		engine.MarkStagePass(now)
	}
	res, err := engine.Flush(now, prNoticeStageLookup(cfg, time.Now))
	if err != nil {
		logger.Error("pr notices: flush failed", "error", err)
		return
	}
	if res.Delivered > 0 || res.Summaries > 0 || res.Suppressed > 0 || res.Failed > 0 {
		logger.Info("pr notices: flushed",
			"delivered", res.Delivered, "summaries", res.Summaries,
			"suppressed", res.Suppressed, "failed", res.Failed, "pending", res.Pending)
	}
}

// stagePassedSince reports whether the stage store has observed anything after
// since. The store moves LastSeen on every pass it makes, so this is how the
// flusher tells "the stage pass has run since this process started" from
// "these records were loaded from disk". O(n) is fine: it runs only until the
// engine has its first fresh pass, then StagePassPending is false.
func stagePassedSince(store *stagelabels.Store, since time.Time) bool {
	if store == nil || since.IsZero() {
		return false
	}
	for _, key := range store.Keys() {
		if rec, ok := store.Get(key); ok && rec.LastSeen.After(since) {
			return true
		}
	}
	return false
}

// prNoticeStageLookup builds the engine's stage lookup over the shared stage
// store, including the stalled health check. A PR the store does not know is
// reported unknown, which the engine treats as "not settled" so no notice is
// sent for a visit that cannot be confirmed.
func prNoticeStageLookup(cfg *config.Config, now func() time.Time) prnotice.StageLookup {
	store := stagelabels.Shared()
	var overrides map[string]time.Duration
	requireQuiet := true
	if cfg != nil {
		overrides = cfg.Governor.Labels.Stage.DwellOverrides()
		requireQuiet = cfg.Governor.Labels.Stage.Stalled.IsRequireQuiet()
	}
	if now == nil {
		now = time.Now
	}
	return func(key prnotice.Key) (prnotice.StageVisit, bool) {
		if store == nil {
			return prnotice.StageVisit{}, false
		}
		rec, ok := store.Get(stagelabels.Key(key.Repo, key.Number))
		if !ok {
			return prnotice.StageVisit{}, false
		}
		return prnotice.StageVisit{
			Stage:     rec.Stage.Slug(),
			EnteredAt: rec.EnteredAt,
			Stalled:   stagelabels.StalledWith(rec, overrides, now(), requireQuiet),
		}, true
	}
}
