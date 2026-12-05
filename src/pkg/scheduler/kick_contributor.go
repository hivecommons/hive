package scheduler

import "strings"

// contributorPRBullet replaces the in-pod PR commands of ${GH_AUTH} in a
// contributor task (hivecommons/hive#21713).
const contributorPRBullet = "- To OPEN A PULL REQUEST, use the PR-opening path this assignment specifies.\n  "

// contributorNoPushNote is ghAuthNoPushNote without the in-pod tool name. The
// restriction itself stays.
const contributorNoPushNote = "- Your mode cannot push or open PRs: the push and PR relays refuse it. Do not run `gh pr create` or `git push`.\n"

// ForContributor rewrites ${GH_AUTH} in a rendered kick for a contributor
// task: contributor containers have no `hive-open-pr`. The PR title, issue
// citation and session notes rules are kept. A kick whose mode cannot push keeps
// that restriction, without naming the tool.
func (s *Scheduler) ForContributor(kick string) string {
	kick = strings.ReplaceAll(kick, ghAuthNoPushNote, contributorNoPushNote)
	block := s.ghAuthInstructions()
	rewritten := block
	// Each span runs from its first marker up to, not including, its second.
	for _, span := range []struct{ start, end, with string }{
		{ghAuthPRBulletStart, "PR title rule", contributorPRBullet},
		{"  Pass --issues <N>", "  Cite the issue correctly", ""},
		{"  Do NOT open PRs with the GitHub MCP", "- Session notes:", ""},
	} {
		start := strings.Index(rewritten, span.start)
		end := strings.Index(rewritten, span.end)
		if start >= 0 && end > start {
			rewritten = rewritten[:start] + span.with + rewritten[end:]
		}
	}
	return strings.ReplaceAll(kick, block, rewritten)
}
