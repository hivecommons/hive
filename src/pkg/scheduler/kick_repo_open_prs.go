package scheduler

import (
	"fmt"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
)

// repoOpenPRsKickNotes is the kick's line for each listed repo whose open-PRs
// mode (project.repo_policies[].open_prs, or project.open_prs: false) limits
// pull requests. Empty when every repo is on. The hive's PR relays enforce
// the mode; this tells the agent before it spends a session on a branch.
func repoOpenPRsKickNotes(cfg *config.Config, org string, repos []string) string {
	if cfg == nil {
		return ""
	}
	if !cfg.Project.PRsAllowed() {
		if len(repos) == 0 {
			return ""
		}
		return "🚫 PRs are off for this hive (project.open_prs: false): do not open pull requests in any repo (hive-open-pr refuses them). Analyse, comment, and file findings as issues instead.\n"
	}
	var b strings.Builder
	for _, repo := range repos {
		full := config.QualifyRepo(org, repo)
		switch cfg.RepoOpenPRsMode(full) {
		case config.RepoOpenPRsOff:
			fmt.Fprintf(&b, "🚫 PRs are off for %s: do not open pull requests there (hive-open-pr refuses them). Analyse, comment, and file findings as issues instead.\n", full)
		case config.RepoOpenPRsWorkflowOnly:
			fmt.Fprintf(&b, "🔒 %s accepts only workflow hand-off PRs: open a pull request there only for a workflow hand-off the hive gave you (a kick headed \"Workflow hand-off\"). For your own cadence work (coverage gaps, test hardening and the like), file findings as issues instead; hive-open-pr refuses those PRs.\n", full)
		}
		// Draft-first (hivecommons/hive#22937): the relay opens the PR as a
		// draft and the hive marks it ready once the head settles.
		if cfg.RepoOpenPRsMode(full) != config.RepoOpenPRsOff && cfg.RepoDraftFirst(full) {
			fmt.Fprintf(&b, "📝 %s uses draft-first PRs: hive-open-pr opens your PR as a draft, and the hive marks it ready for review once its head has not moved for %s, which starts the full CI run once. Push the finished work together and do not mark the PR ready yourself.\n", full, cfg.DraftFirstSettleDuration())
		}
	}
	return b.String()
}
