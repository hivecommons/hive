package dashboard

import (
	"log/slog"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/scheduler"
	"github.com/hivecommons/hive/pkg/worksource"
)

// bundleHeldIssueKeys is correlation-first dispatch for the contributor relay
// (hivecommons/hive#22416): the correlated children of every root that active
// holds - another contributor's lease, a hub agent's or a person's claim - are
// born held for that root's bundle, so the relay never hands one out as
// individual work. A child that would not bundle with a sibling stays free.
//
// The relay reads holds only; the hub-side kick additionally treats a root
// with an open bundle PR as held, which needs the PR snapshot the relay does
// not carry.
func bundleHeldIssueKeys(logger *slog.Logger, repos []FrontendRepo, active map[string]bool) map[string]string {
	if len(active) == 0 {
		return nil
	}
	var issues []ghpkg.Issue
	for _, repo := range repos {
		if len(repo.ActionableIssues) == 0 {
			continue
		}
		forEachActionableIssue(logger, "[contribute-ws]", repo.Full, repo.ActionableIssues, func(issue map[string]any, ref worksource.Ref) {
			if ref.Number <= 0 {
				return
			}
			issues = append(issues, ghpkg.Issue{
				Repo:   ref.Repo,
				Number: ref.Number,
				Title:  stringFromAny(issue["title"]),
				Body:   stringFromAny(issue["body"]),
			})
		})
	}
	return scheduler.BundleHeldChildren(issues, func(repo string, root int, _ []ghpkg.Issue) (string, bool) {
		key := worksource.Ref{Repo: repo, Number: root}.Key()
		return "root held", active[key]
	})
}
