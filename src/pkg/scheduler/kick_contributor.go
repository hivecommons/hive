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

// inPodCommands are the hive pod's relay commands (src/Dockerfile installs
// them in /usr/local/bin). The contributor image ships none of them.
var inPodCommands = []string{
	"hive-open-pr", "hive-open-issue", "hive-merge", "hive-review", "hive-topic",
	"hive-push-branch", "hive-clone", "hive-gh", "hive-status", "hive-step-done",
	"issue-coauthor",
}

// InPodCommandMarker stands in for an in-pod command name in a contributor
// render of a role kick.
const InPodCommandMarker = "<in-pod command>"

// contributorInPodNote heads a contributor role kick that named an in-pod
// command, so the agent knows what the marker means and what to do instead.
const contributorInPodNote = "NOTE: this role kick was written for an agent inside a hive pod. Each `" + InPodCommandMarker + "` below stands for a hive pod command that your container does not have: do not look for it or try to install it. Open your PR the way the assigned contributor task says. Skip any other step that needs such a command and name it in your final report.\n\n"

// ForContributorCommands replaces every in-pod command name left in a rendered
// role kick with InPodCommandMarker (hivecommons/hive#21713). Policy templates,
// operator overrides included, and other kick sections name these commands in
// free text, so no targeted rewrite can cover them all. File names such as
// `hive-open-pr.sh` or `hive-open-pr.md` are left alone. A kick that names no
// in-pod command is returned unchanged.
func ForContributorCommands(kick string) string {
	out, replaced := replaceInPodCommands(kick)
	if !replaced {
		return kick
	}
	return contributorInPodNote + out
}

func replaceInPodCommands(s string) (string, bool) {
	var b strings.Builder
	replaced := false
	i := 0
	for i < len(s) {
		if name := inPodCommandAt(s, i); name != "" {
			b.WriteString(InPodCommandMarker)
			i += len(name)
			replaced = true
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String(), replaced
}

// inPodCommandAt returns the in-pod command name that starts at s[i] as a
// whole word, or "" when there is none.
func inPodCommandAt(s string, i int) string {
	if i > 0 && (isCommandNameByte(s[i-1]) || s[i-1] == '.') {
		return ""
	}
	for _, name := range inPodCommands {
		if !strings.HasPrefix(s[i:], name) {
			continue
		}
		end := i + len(name)
		if end < len(s) && isCommandNameByte(s[end]) {
			continue
		}
		// A dot followed by a letter is a file extension, not the command.
		if end+1 < len(s) && s[end] == '.' && isASCIILetter(s[end+1]) {
			continue
		}
		return name
	}
	return ""
}

func isCommandNameByte(c byte) bool {
	return isASCIILetter(c) || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
