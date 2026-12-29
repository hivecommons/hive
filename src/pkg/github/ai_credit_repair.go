package github

import (
	"regexp"
	"slices"
)

// The repair of commits that credit an AI tool (hivecommons/hive#28004).
//
// SquashSignoffCheck fails such a pull request, because a squash GitHub
// composes copies the lines onto the protected branch. No added commit can
// clear it: the message of a commit already on the branch has to change, so
// the one that owns the branch rewrites it. bin/lib/ai-trailers.sh rewrite
// changes messages only and is read from the base branch, never from the pull
// request.

// shellPlainRE is what a repository or branch name may hold to be put in a
// command an agent runs.
var shellPlainRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// AICreditRewritePipeline is the pipeline at the heart of the repair
// command: read ai-trailers.sh from the base branch and rewrite the commits
// above the head it names. Every copy of the instruction — the note built
// here, the check's failure message and the docs — carries it word for word;
// TestAICreditRepairNoteCopies guards them against drift.
const AICreditRewritePipeline = "git show FETCH_HEAD:bin/lib/ai-trailers.sh | bash -s -- rewrite FETCH_HEAD" // #nosec G101 -- a public shell command; "Credit" only looks like "cred"

// HasSquashSignoffCheck reports whether checks names SquashSignoffCheck.
func HasSquashSignoffCheck(checks []string) bool {
	return slices.ContainsFunc(checks, IsSquashSignoffCheck)
}

// AICreditRepairNote tells the owner of a branch how to clear
// SquashSignoffCheck when it failed on ai-attribution. source is the remote
// or URL the base branch is fetched from. It is one line, so a kick row can
// carry it. An unknown or unusual source or base leaves the command out.
func AICreditRepairNote(source, baseRef string) string {
	how := "reword those commits (git rebase --rebase-merges -i onto the base) and delete the lines"
	if shellPlainRE.MatchString(baseRef) && (source == "origin" || shellPlainRE.MatchString(trimHTTPS(source))) {
		how = "with the PR checked out at its current head, run `git fetch " + source + " " + baseRef +
			" && " + AICreditRewritePipeline + "` (it changes commit messages only: files, authors, dates and sign-offs stay; if the base has no such file, reword the commits and delete the lines)"
	}
	return "if the log of \"" + SquashSignoffCheck + "\" says ai-attribution, a commit credits an AI tool and no new commit can clear it: " + how +
		", then `git push --force-with-lease` to this PR's own branch. This is the one push that changes no file. " +
		"For a commit it reports as written as a tool, use `git commit --amend --reset-author -s` on that commit. Never do this on a branch that is not yours"
}

const httpsPrefix = "https://"

func trimHTTPS(source string) string {
	if len(source) > len(httpsPrefix) && source[:len(httpsPrefix)] == httpsPrefix {
		return source[len(httpsPrefix):]
	}
	return ""
}
