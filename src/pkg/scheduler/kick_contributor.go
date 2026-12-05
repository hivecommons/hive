package scheduler

import (
	"regexp"
	"strings"
)

// contributorPRBullet replaces the in-pod PR commands of ${GH_AUTH} in a
// contributor task (hivecommons/hive#21713).
const contributorPRBullet = "- To OPEN A PULL REQUEST, use the PR-opening path this assignment specifies.\n  "

// contributorNoPushNote is ghAuthNoPushNote without the in-pod tool name. The
// restriction itself stays.
const contributorNoPushNote = "- Your mode cannot push or open PRs: the push and PR relays refuse it. Do not run `gh pr create` or `git push`.\n"

// contributorPRPath names the PR-opening path where a role policy template, or
// an operator override of one, names `hive-open-pr`.
const contributorPRPath = "the PR-opening path this assignment specifies"

// contributorRelayNote covers the other in-pod relay commands, whose steps have
// no single contributor equivalent to substitute.
const contributorRelayNote = "CONTRIBUTOR CONTAINER: the in-pod hive relay commands named below (such as hive-open-issue, hive-merge, hive-review and hive-push-branch) are not installed here. Where a step needs one, follow the assigned contributor task instead; if it gives no way to do that step, skip it and say so in your reply. This grants no permission, and every restriction below still applies.\n\n"

var (
	// A command line, with its backslash continuations.
	inPodPRCommandLine = regexp.MustCompile(`(?m)^([ \t]*)hive-open-pr[ \t](?:[^\n]*\\\n)*[^\n]*`)
	// An inline code span holding the command, with or without arguments.
	inPodPRCodeSpan = regexp.MustCompile("`hive-open-pr(?:[ \t][^`\n]*)?`")
	// The bare name. File names such as hive-open-pr.md are left alone.
	inPodPRName  = regexp.MustCompile(`(^|[^\w./-])hive-open-pr($|[^\w./-]|\.(?:\s|$))`)
	inPodRelayed = regexp.MustCompile(`(^|[^\w./-])hive-(?:open-issue|merge|review|push-branch|gh|clone|topic)($|[^\w./-]|\.(?:\s|$))`)
)

// ForContributor rewrites ${GH_AUTH} in a rendered kick for a contributor
// task: contributor containers have no `hive-open-pr`. The PR title, issue
// citation and session notes rules are kept. A kick whose mode cannot push keeps
// that restriction, without naming the tool.
//
// The rest of the kick (policy templates and their operator overrides) then has
// `hive-open-pr` replaced too, and a note is prepended when it names any other
// in-pod relay command.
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
	kick = strings.ReplaceAll(kick, block, rewritten)
	kick = inPodPRCommandLine.ReplaceAllString(kick, "${1}<open the PR with "+contributorPRPath+">")
	kick = inPodPRCodeSpan.ReplaceAllString(kick, contributorPRPath)
	kick = inPodPRName.ReplaceAllString(kick, "${1}"+contributorPRPath+"${2}")
	if inPodRelayed.MatchString(kick) {
		kick = contributorRelayNote + kick
	}
	return kick
}
