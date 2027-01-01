package dashboard

import (
	"fmt"
	"log/slog"
	"strings"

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

// bundleTaskPromptSection tells a contributor that claimed a decomposed root
// what its work package is (hivecommons/hive#22408): the same package the
// hive's implementing lanes render for that family (scheduler.WorkBundle) -
// the root claim covers every bundled child, the children are implemented
// together in dependency order, and the ONE PR carries a closing keyword for
// each child. Children are named by number only; the agent reads each one
// itself, as it reads the root.
func bundleTaskPromptSection(repoFull string, root int, w scheduler.WorkBundle) string {
	if len(w.Children) == 0 {
		return ""
	}
	order := make([]string, 0, len(w.Children))
	reads := make([]string, 0, len(w.Children))
	for _, child := range w.Children {
		order = append(order, fmt.Sprintf("#%d", child.Number))
		reads = append(reads, fmt.Sprintf("'gh issue view %d --repo %s --comments'", child.Number, repoFull))
	}
	return fmt.Sprintf(" This task is a WORK PACKAGE: #%d is a decomposed root and %d of its child issues were bundled with it at dispatch (%s)."+
		" Your claim on #%d covers the whole bundle; do not claim the children separately."+
		" Read every child with its comments (%s) and implement them together in this order, dependencies first: %s."+
		" Open ONE PR for the whole bundle; its body must carry a closing keyword for EVERY child: %s.",
		root, len(w.Children), w.Reason, root, strings.Join(reads, ", "), strings.Join(order, " -> "), w.FixesKeywords())
}
