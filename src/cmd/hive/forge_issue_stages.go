package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stageengine"
	"github.com/hivecommons/hive/pkg/stagelabels"
	"github.com/hivecommons/hive/pkg/writeback"
)

// Keep the GitHub client's journal, write-back gate and timeline lookups
// on GitHub. Forge issues share the process store (under source-qualified
// keys), workflow bindings and counters, but have no GitHub client.
var forgeIssueStages struct {
	sync.Mutex
	cfg  *config.Config
	gate *writeback.Gate
	r    stageengine.Reconciler
}

func bindForgeStageGate(cfg *config.Config, gate *writeback.Gate) {
	forgeIssueStages.Lock()
	defer forgeIssueStages.Unlock()
	forgeIssueStages.cfg, forgeIssueStages.gate, forgeIssueStages.r = cfg, gate, nil
}

func forgeStageLabelerFor(cfg *config.Config, gate *writeback.Gate) func(stageengine.Ref) (stagelabels.Labeler, error) {
	return func(ref stageengine.Ref) (stagelabels.Labeler, error) {
		if gate == nil {
			return nil, fmt.Errorf("forge issue stages: no write-back gate")
		}
		repo := ref.FullRepo()
		if ref.Kind != stagelabels.IssueItem || !cfg.IsManagedRepo(repo) || cfg.IsRepoPaused(repo) || ref.Source != cfg.ForgeKindForRepo(repo) {
			return nil, fmt.Errorf("forge issue stages: not an active issue on %s: %s", ref.Source, ref)
		}
		f, err := nonGitHubForgeForRepo(cfg, repo)
		if err != nil {
			return nil, err
		}
		w, ok := f.(forge.IssueStageLabels)
		if !ok {
			return nil, fmt.Errorf("forge %s cannot label issues", ref.Source)
		}
		return w.OpenIssueLabeler(func(is forge.Issue) error {
			if is.CreatedAt.IsZero() {
				return fmt.Errorf("missing creation time for write-back backfill check on %s#%d", is.Repo, is.Number)
			}
			item := writeback.Item{Number: is.Number, Author: is.Author, Labels: is.Labels, CreatedAt: is.CreatedAt}
			d := gate.AllowedPreview(is.Repo, item, writeback.KindStageLabel, "reconcile issue stage labels")
			if !d.Allowed {
				return fmt.Errorf("%w: %s", writeback.ErrSuppressed, d.Reason)
			}
			return nil
		}), nil
	}
}

func forgeOnlyStageReconciler(cfg *config.Config, logger *slog.Logger) stageengine.Reconciler {
	forgeIssueStages.Lock()
	defer forgeIssueStages.Unlock()
	if forgeIssueStages.cfg != cfg || forgeIssueStages.gate == nil {
		return nil
	}
	if forgeIssueStages.r == nil {
		o := *stageEngineOptions(cfg, logger)
		o.Mode = stageEngineConfiguredMode(cfg)
		o.Writer = (*github.Client)(nil).StageWriterWithForges(forgeStageLabelerFor(cfg, forgeIssueStages.gate))
		forgeIssueStages.r = stageengine.New(o)
	}
	return forgeIssueStages.r
}

func syncForgeIssueStages(ctx context.Context, cfg *config.Config, client *github.Client, result *github.ActionableResult, logger *slog.Logger) {
	if result == nil || cfg == nil || (!cfg.AllReposOffGitHub() && !hiveMixesForges(cfg)) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, issueStageSyncTimeout)
	defer cancel()
	r := stageEngineReconciler(cfg, client, logger)
	if r == nil {
		return
	}
	if err := reconcileForgeIssueStages(ctx, cfg, result, r, stagelabels.Shared()); err != nil && ctx.Err() == nil {
		logger.Warn("forge issue stages: reconciliation failed; retrying next cycle", "error", err)
	}
}

func reconcileForgeIssueStages(ctx context.Context, cfg *config.Config, result *github.ActionableResult, r stageengine.Reconciler, store *stagelabels.Store) error {
	if !cfg.Governor.Labels.Stage.IsEnabled() {
		return nil
	}
	now := time.Now()
	dwell := cfg.Governor.Labels.Stage.DwellOverrides()
	var batch []stageengine.Facts
	seen := map[string]bool{}
	// External work sources can project a GitHub Projects issue number
	// into a repo that lives on another forge. Only the forge's own list
	// identifies an issue there. Work-detail buckets lack source identity.
	view := result
	if workSourceOverlayEnabled(cfg.Governor.WorkSource) {
		view = &github.ActionableResult{Hold: result.Hold}
		if workSourcePrimaryIsGitHub(cfg.Governor.WorkSource) {
			for _, is := range result.Issues.Items {
				if is.SourceType == "" {
					view.Issues.Items = append(view.Issues.Items, is)
				}
			}
		}
	}
	for _, in := range github.IssueStageInputs(view) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if cfg.RepoOnGitHub(in.Repo) || cfg.IsRepoPaused(in.Repo) || result.RepoStale(in.Repo) {
			continue
		}
		owner, name, ok := strings.Cut(in.Repo, "/")
		if !ok {
			owner, name = cfg.Project.Org, in.Repo
		}
		ref := stageengine.Ref{Source: cfg.ForgeKindForRepo(in.Repo), Owner: owner, Repo: name, Number: in.Number, Kind: stagelabels.IssueItem}
		if !cfg.IsManagedRepo(ref.FullRepo()) || seen[ref.Key()] {
			continue
		}
		seen[ref.Key()] = true
		batch = append(batch, github.ForgeIssueStageFacts(in, ref, store, dwell, now))
	}
	if len(batch) == 0 {
		return nil
	}
	r.(stageengine.ModeSwitch).SetMode(stageEngineConfiguredMode(cfg))
	_, err := r.ReconcileBatch(ctx, batch)
	return errors.Join(err, store.Save())
}
