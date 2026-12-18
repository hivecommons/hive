package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/hivecommons/hive/pkg/beads"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/evidence/complexity"
	"github.com/hivecommons/hive/pkg/evidence/refactorbeads"
)

// withRefactorBeads hangs the refactor-bead filer off r, routing beads to the
// quality lane's store. A nil runner stays nil.
func (b *boot) withRefactorBeads(r *complexity.Runner) *complexity.Runner {
	if r != nil {
		r.OnWritten = refactorBeadsHook(b.cfg, r.Root, func() *beads.Store { return b.beadStores[refactorbeads.Agent] }, hotspotChurn, b.logger)
	}
	return r
}

// refactorBeadsHook is the complexity runner's OnWritten hook: when
// evidence.complexity.refactor_beads is on, it diffs the new snapshot against
// the repo's previous one and files capped, deduped refactor beads into the
// quality lane's store (hivecommons/hive#21517). The flag is read on every
// call, so the hook is a no-op while it is off.
func refactorBeadsHook(cfg *config.Config, root string, store func() *beads.Store, churn func(repo, file string) int, logger *slog.Logger) func(context.Context, complexity.Snapshot) {
	return func(_ context.Context, cur complexity.Snapshot) {
		if cfg == nil || !cfg.Evidence.Complexity.RefactorBeads {
			return
		}
		st := store()
		if st == nil {
			logger.Warn("refactor beads not filed: no quality lane bead store", "repo", cur.Repo)
			return
		}
		prev, ok, err := complexity.Previous(root, cur.Repo, cur.Month)
		if err != nil {
			logger.Warn("refactor beads not filed: previous snapshot unreadable", "repo", cur.Repo, "error", err)
			return
		}
		if !ok {
			return
		}
		f := &refactorbeads.Filer{
			Store:     st,
			WeeklyCap: cfg.Evidence.Complexity.RefactorBeadsWeeklyCapOrDefault(),
			Churn:     churn,
			Logf:      func(format string, args ...any) { logger.Info(fmt.Sprintf(format, args...)) },
		}
		f.File(prev, cur)
	}
}

// hotspotChurn counts the PRs in the merge-hotspot store's window that
// touched file, the churn factor of a refactor bead's priority.
func hotspotChurn(repo, file string) int {
	prs, _ := hotspotStore().Snapshot(repo)
	n := 0
	for _, pr := range prs {
		for _, f := range pr.Files {
			if f == file {
				n++
				break
			}
		}
	}
	return n
}
