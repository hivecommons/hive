package main

import (
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/workflowmodel"
	"github.com/hivecommons/hive/pkg/workflowmodel/hivedefault"
	wfstore "github.com/hivecommons/hive/pkg/workflowmodel/store"
)

// The central stage engine (ADR-0025, hivecommons/hive#12999) is built once
// per process: one stageengine.Options every sweep hands to
// Client.StageReconciler, so the PR sweep (automerge.Options.StageEngine)
// and the issue sweep (SyncIssueStageLabelsWith) share the reconciler the
// first call built over the client's single StageWriter and the shared
// stagelabels store. The PR-B adapters are its derivers and the process
// counters its metrics. governor.labels.stage.engine.mode is re-read before every sweep
// (syncStageEngineMode), so a dashboard PUT or a hive.yaml reload flips the
// mode on the next pass without a restart.
//
// The out-of-cycle fact sink (Client.StageFacts, plan PR-D) is deliberately
// not this reconciler: a submitted fact must land a label whatever the
// sweeps' mode, so it runs enforce over the same StageWriter, Store and
// counters; the sweeps' mode gates derivation of the whole fleet.
var stageEngine struct {
	once sync.Once
	opts *stageengine.Options
}

// stageEngineOptions returns the process's one stageengine.Options. The
// mode is the configured one at first call; later changes go through
// syncStageEngineMode, never by rebuilding.
func stageEngineOptions(cfg *config.Config, logger *slog.Logger) *stageengine.Options {
	stagelabels.SetMoveRetention(cfg.StageHistoryRetention())
	stageEngine.once.Do(func() {
		if logger == nil {
			logger = slog.Default()
		}
		var wf *wfstore.Store
		if cfg != nil {
			wf = wfstore.Open(wfstore.Root(cfg.Data.WorkflowsDir))
		}
		stageEngine.opts = &stageengine.Options{
			Mode:        stageEngineConfiguredMode(cfg),
			Store:       stagelabels.Shared(),
			Issue:       github.IssueDeriver(),
			PR:          stageengine.PRDeriver(),
			Logger:      logger,
			Metrics:     stageengine.DefaultCounters(),
			WorkflowFor: stageEngineWorkflowFor(cfg, wf, logger),
		}
		if cfg != nil {
			stageEngine.opts.WorkflowProvisioned = wf
			stageEngine.opts.WorkflowLabelGC = func() bool { return cfg.Workflow.LabelGCEnabled() }
			// Per workflow, else the hive's value (hivecommons/hive#28680).
			stageEngine.opts.WorkflowLabelGCFor = func(workflow string) bool { return cfg.Workflow.LabelGCEnabledFor(workflow) }
			stageEngine.opts.StickyLabels = stageengine.OpenStickyLabels(filepath.Join(wfstore.Root(cfg.Data.WorkflowsDir), stageengine.StickyLabelFile))
			stageEngine.opts.StickyLabelRemoval = func() bool { return cfg.Workflow.StickyLabelRemovalEnabled() }
			stageEngine.opts.StickyLabelRemovalFor = func(workflow string) bool { return cfg.Workflow.StickyLabelRemovalEnabledFor(workflow) }
			stageEngine.opts.FollowUpsEnabledFor = func(workflow string) bool { return cfg.Workflow.FollowUpActionsEnabledFor(workflow) }
			// governor.labels.stage.debounce (hivecommons/hive#22942), read
			// live so a reload takes effect on the next pass.
			stageEngine.opts.StageLabelDebounce = func() time.Duration { return cfg.Governor.Labels.Stage.StageLabelDebounce() }
		}
	})
	return stageEngine.opts
}

// stageEngineWorkflowFor resolves the workflow model bound to a repository
// (hivecommons/hive#17620). cfg is read on every call — hive.yaml reloads
// and dashboard binding edits mutate it in place — so a binding or the
// workflow.enabled flag takes effect on the next derivation. A bound model
// that is missing or no longer compiles is logged once per key and stops its
// own repository (workflowmodel.StoppedProfile): nobody chose hive-default
// for it. A binding to hive-default itself never stops: its version moves with
// the hive, and an older one still means the built-in workflow. That is also
// what an unbound repository follows: beside the workflow path (nil) while
// workflow.unbound_path is on, through the shipped bundle once it is off
// (hivecommons/hive#28655).
func stageEngineWorkflowFor(cfg *config.Config, st *wfstore.Store, logger *slog.Logger) func(owner, repo string) *workflowmodel.Profile {
	if cfg == nil || st == nil {
		return nil
	}
	var warned sync.Map
	bundle := sync.OnceValue(hivedefault.Profile)
	builtIn := func() *workflowmodel.Profile {
		if cfg.Workflow.UnboundPathEnabled() {
			return nil
		}
		return bundle()
	}
	return func(owner, repo string) *workflowmodel.Profile {
		if !cfg.Workflow.IsEnabled() {
			return nil
		}
		full := repo
		if owner != "" {
			full = owner + "/" + repo
		}
		b, ok := cfg.WorkflowBindingFor(full)
		if !ok {
			return builtIn()
		}
		p, err := st.Profile(b.Name, b.Version)
		if err != nil {
			if wfstore.IsBuiltin(b.Name) {
				return builtIn()
			}
			if _, dup := warned.LoadOrStore(b.Key()+"|"+err.Error(), true); !dup && logger != nil {
				logger.Warn("workflow binding unusable; the repository is stopped until it is fixed", "repo", full, "workflow", b.Key(), "err", err)
			}
			return workflowmodel.StoppedProfile(b.Name, b.Version, err)
		}
		// A workflow that names a role policy the hive does not have must
		// not run (hivecommons/hive#28663): an agent would run without its
		// rules. The repository is stopped, like any other unusable
		// binding, not silently run on the hive's own policies.
		if p.DeclaresRolePolicies() {
			if err := workflowmodel.CheckRolePolicies(p.RolePolicies, func(name string) bool { return scheduler.PolicyTemplateExists(cfg, name) }); err != nil {
				if _, dup := warned.LoadOrStore(b.Key()+"|"+err.Error(), true); !dup && logger != nil {
					logger.Warn("workflow names a role policy the hive does not have; the repository is stopped until it is fixed", "repo", full, "workflow", b.Key(), "err", err)
				}
				return workflowmodel.StoppedProfile(b.Name, b.Version, err)
			}
		}
		return p
	}
}

func stageEngineConfiguredMode(cfg *config.Config) stageengine.Mode {
	if cfg == nil {
		return config.DefaultStageEngineMode
	}
	return cfg.Governor.Labels.Stage.Engine.EffectiveMode()
}

// stageEngineReconciler returns the shared reconciler for client, building
// it on the first call (cmd/hive's boot calls this once so the instance
// exists before either sweep runs).
func stageEngineReconciler(cfg *config.Config, client *github.Client, logger *slog.Logger) stageengine.Reconciler {
	if cfg.AllReposOffGitHub() {
		return forgeOnlyStageReconciler(cfg, logger)
	}
	if client == nil {
		return nil
	}
	if hiveMixesForges(cfg) {
		client.SetStageLabelerFor(forgeStageSelector(cfg, client.WritebackGate()))
	}
	return client.StageReconciler(stagelabels.Shared(), stageEngineOptions(cfg, logger), logger)
}

// syncStageEngineMode applies the configured mode to the shared reconciler.
// Called before each sweep and from the config reload handler; the
// reconciler logs one WARN per actual transition.
func syncStageEngineMode(cfg *config.Config, client *github.Client, logger *slog.Logger) {
	if sw, ok := stageEngineReconciler(cfg, client, logger).(stageengine.ModeSwitch); ok && sw != nil {
		sw.SetMode(stageEngineConfiguredMode(cfg))
	}
}

// stageEngineStatus is the dashboard's stageEngine status block.
func stageEngineStatus(cfg *config.Config, client *github.Client, logger *slog.Logger) stageengine.Status {
	r := stageEngineReconciler(cfg, client, logger)
	st := stageengine.StatusOf(r, stageengine.DefaultCounters())
	if st.Mode == "" {
		st.Mode = stageEngineConfiguredMode(cfg).String()
	}
	return st
}
