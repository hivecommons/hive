package main

import (
	"context"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/forgesweep"
	"github.com/hivecommons/hive/pkg/github"
)

// The merged-ledger half of the forge closed sweep (#25602 part 2). The
// dashboard's closed sweep reconciles tracker rows and feeds the merged
// ledger from GitHub's closed list; a repository on another forge has no
// GitHub list to read, so nothing recorded a merge performed by anyone but
// the hive's own sweep (whose OnMerged audit covers part 1). cmd/hive owns
// the forge adapters, so it hands the dashboard a reader built over them
// (SetForgeAppInventoryFn pattern): the closure resolves the repo's forge,
// asks for its recently merged pull requests, and maps them onto the
// webhook snapshots recordMergedSnapshots already consumes.

// forgeMergedListerForRepo resolves a repo's forge the same way the
// enumeration does; a package var so tests can substitute a fake.
var forgeMergedListerForRepo = nonGitHubForgeForRepo

// recentlyMergedLister is the optional read the Forgejo and GitLab
// adapters expose; the plain Gitea adapter does not have it, and a forge
// that does not answer it simply contributes no merges to the ledger
// (an empty answer, not an error, so the sweep does not retry it).
type recentlyMergedLister interface {
	RecentlyMergedPulls(ctx context.Context, repo string, limit int) ([]forge.MergedPull, error)
}

// forgeClosedLister returns the closed-sweep reader for a hive's non-GitHub
// repos: one RecentlyMergedPulls call per repo, filtered to the sweep's
// `since` and mapped onto webhook snapshots. It answers merged pull
// requests only.
func forgeClosedLister(cfg *config.Config) func(ctx context.Context, repo string, since time.Time) ([]github.WebhookItemSnapshot, error) {
	return func(ctx context.Context, repo string, since time.Time) ([]github.WebhookItemSnapshot, error) {
		f, err := forgeMergedListerForRepo(cfg, repo)
		if err != nil {
			return nil, err
		}
		ml, ok := f.(recentlyMergedLister)
		if !ok {
			return nil, nil
		}
		pulls, err := ml.RecentlyMergedPulls(ctx, repo, forgesweep.DefaultMergedPullsScanned)
		if err != nil {
			return nil, err
		}
		out := make([]github.WebhookItemSnapshot, 0, len(pulls))
		for _, p := range pulls {
			// The adapters list most recently updated first; anything
			// merged before the sweep's `since` is last pass's news.
			if p.MergedAt.Before(since) {
				continue
			}
			updatedAt := p.MergedAt
			out = append(out, github.WebhookItemSnapshot{
				Repo:      repo,
				Number:    p.Number,
				IsPR:      true,
				State:     "closed",
				Merged:    true,
				Title:     p.Title,
				Author:    p.Author,
				URL:       p.URL,
				MergedAt:  p.MergedAt,
				UpdatedAt: updatedAt,
			})
		}
		return out, nil
	}
}
