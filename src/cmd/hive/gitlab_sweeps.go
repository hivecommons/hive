package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/forgesweep"
)

// The GitLab automerge and close-on-merge sweeps (#22114) are the Forgejo
// sweeps (pkg/forgesweep) run through the GitLab adapter's forge.SweepAPI.
// startForgejoSweeps runs a GitLab pass after each Forgejo pass.

// newGitLabSweepAPI builds the GitLab client a sweep uses. It is a variable
// so tests can substitute a fake.
var newGitLabSweepAPI = forge.NewGitLabSweepAPI

// gitLabSweepAPIForRepo returns the GitLab client for repo, refusing when the
// gitlab token would go to another host (CheckForgeTokenHost) or no token is
// configured: both sweeps write.
func gitLabSweepAPIForRepo(cfg *config.Config, repo string) (forge.SweepAPI, error) {
	if cfg.ForgeKindForRepo(repo) != config.ForgeGitLab {
		return nil, fmt.Errorf("repo %q is not on gitlab", repo)
	}
	if err := cfg.CheckForgeTokenHost(repo); err != nil {
		return nil, err
	}
	token, source, err := cfg.GitLab.Credentials().Governor().Resolve()
	if err != nil {
		return nil, fmt.Errorf("gitlab token: %w", err)
	}
	if strings.TrimSpace(token) == "" {
		return nil, fmt.Errorf("%s is empty", source)
	}
	return newGitLabSweepAPI(token, forge.Options{
		BaseURL: cfg.ForgeURLForRepo(repo),
		Org:     cfg.Project.Org,
	})
}

// gitLabSweeperFor builds one pass's sweeper over the GitLab repos in cfg, or
// nil when there are none. It applies the same gates as the Forgejo sweeper
// (forgeSweepBlockingLabels, the write-back gate); GitLab has no contributor
// relay identity, so ContributorLogins stays empty.
func gitLabSweeperFor(cfg *config.Config, deps forgejoSweepDeps) *forgesweep.Sweeper {
	if cfg == nil {
		return nil
	}
	repos := cfg.GitLabSweepRepos()
	if len(repos) == 0 {
		return nil
	}
	logger := deps.Logger
	if logger != nil {
		logger = logger.With("forge", config.ForgeGitLab)
	}
	return &forgesweep.Sweeper{
		Repos:            repos,
		Org:              cfg.Project.Org,
		OnMerged:         deps.OnMerged,
		API:              func(repo string) (forge.SweepAPI, error) { return gitLabSweepAPIForRepo(cfg, repo) },
		AutoMergeEnabled: cfg.RepoAutoMergeEnabled,
		AutoMergeLabel:   cfg.Governor.Labels.AutoMerge,
		BlockingLabels:   forgeSweepBlockingLabels(cfg),
		MaxMerges:        cfg.AutoMerge.MaxMerges,
		Mutation:         deps.Mutation,
		Gate:             forgeSweepGate(cfg, deps.Gate),
		ForgeName:        "GitLab",
		Logger:           logger,
	}
}

// runGitLabSweepPass runs one automerge pass and, when issues.close_on_merge
// is on, one close-on-merge pass over the GitLab repos.
func runGitLabSweepPass(ctx context.Context, cfg *config.Config, deps forgejoSweepDeps) (merges []forgesweep.MergeOutcome, closes []forgesweep.CloseOutcome) {
	s := gitLabSweeperFor(cfg, deps)
	if s == nil {
		return nil, nil
	}
	if config.ForgeSweepsFor(config.ForgeGitLab).AutoMerge {
		merges = s.AutoMerge(ctx)
	}
	if config.ForgeSweepsFor(config.ForgeGitLab).CloseOnMerge && cfg.Issues.CloseOnMergeEnabled() {
		closes = s.CloseOnMerge(ctx)
	}
	return merges, closes
}

// safeGitLabSweepPass is runGitLabSweepPass with a panic turned into an
// error, so one bad pass never ends the loop.
func safeGitLabSweepPass(ctx context.Context, cfg *config.Config, deps forgejoSweepDeps) (merges []forgesweep.MergeOutcome, closes []forgesweep.CloseOutcome, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = errors.New(fmt.Sprint(r))
		}
	}()
	merges, closes = runGitLabSweepPass(ctx, cfg, deps)
	return merges, closes, nil
}
