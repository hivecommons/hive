package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// archivedRepoSource is what syncArchivedRepos needs from the GitHub client.
type archivedRepoSource interface {
	// Archived reports whether GitHub says owner/repo is archived.
	Archived(ctx context.Context, owner, repo string) (bool, error)
	// ForgetArchived drops the client's own memory that repo was archived.
	ForgetArchived(repo string)
}

// ghArchivedRepos is the live archivedRepoSource.
type ghArchivedRepos struct{ client *github.Client }

func (g ghArchivedRepos) Archived(ctx context.Context, owner, repo string) (bool, error) {
	record, _, err := g.client.GetRepo(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	return record.GetArchived(), nil
}

func (g ghArchivedRepos) ForgetArchived(repo string) { g.client.ForgetArchived(repo) }

// syncArchivedRepos reads each watched GitHub repo's archived flag into cfg,
// which pauses the archived ones and resumes the rest. It reads every watched
// repo, paused ones included, or an unarchive would never be seen. Repos on
// another forge are not checked.
func syncArchivedRepos(ctx context.Context, cfg *config.Config, source archivedRepoSource, logger *slog.Logger) {
	cfg.PruneArchivedRepos()
	for _, repo := range cfg.Project.Repos {
		if !cfg.RepoOnGitHub(repo) {
			continue
		}
		full := config.QualifyRepo(cfg.Project.Org, repo)
		owner, name, ok := strings.Cut(full, "/")
		if !ok || owner == "" || name == "" {
			continue
		}
		archived, err := source.Archived(ctx, owner, name)
		if err != nil {
			// A failed read says nothing either way: keep the last answer.
			logger.Debug("could not check whether repo is archived", "repo", full, "error", err)
			continue
		}
		if !archived {
			// A write refused as archived is remembered until restart, so
			// drop that memory too or an unarchived repo stays skipped.
			source.ForgetArchived(full)
			forgetArchivedAdvisoryRepo(cfg.Project.Org, full)
		}
		if !cfg.SetRepoArchived(repo, archived) {
			continue
		}
		if archived {
			logger.Info("repo is archived on GitHub, pausing it", "repo", full)
		} else {
			logger.Info("repo is no longer archived, resuming it", "repo", full)
		}
	}
}

// forgetArchivedAdvisoryRepo drops full from archivedAdvisoryRepos, however it
// was spelled when it was stored.
func forgetArchivedAdvisoryRepo(org, full string) {
	archivedAdvisoryRepos.Range(func(key, _ any) bool {
		if repo, ok := key.(string); ok && strings.EqualFold(config.QualifyRepo(org, repo), full) {
			archivedAdvisoryRepos.Delete(key)
		}
		return true
	})
}
