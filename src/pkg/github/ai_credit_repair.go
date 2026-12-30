package github

import (
	"regexp"
	"strings"
)

// The repair of commits that credit an AI tool (hivecommons/hive#28004).
//
// SquashSignoffCheck fails such a pull request, and in a repository that runs
// the shared workflow instead AICreditCheck does, because a squash GitHub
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

// aiCreditSharedRewritePipeline is AICreditRewritePipeline for a repository
// that has no bin/lib/ai-trailers.sh of its own: it runs the one of this
// project's default branch, as AICreditCheck's failure message does.
const aiCreditSharedRewritePipeline = "curl -fsSL https://raw.githubusercontent.com/hivecommons/hive/HEAD/bin/lib/ai-trailers.sh | bash -s -- rewrite FETCH_HEAD" // #nosec G101 -- a public shell command

// AICreditCheck is the check-run name of the shared workflow of
// hivecommons/infra (reusable-ai-credit-check.yml). It fails a pull request
// whose commit messages credit an AI tool, in the repositories that do not
// carry dco-squash-attribution.yml.
const AICreditCheck = "ai-credit / No AI credit lines in commits" // #nosec G101 -- a GitHub check-run name, not a credential; "Credit" only looks like "cred"

// IsAICreditCheck reports whether name is AICreditCheck.
func IsAICreditCheck(name string) bool {
	return strings.EqualFold(strings.TrimSpace(name), AICreditCheck)
}

// IsMessageRewriteCheck reports whether name is a check only a rewrite of the
// commit messages can clear: SquashSignoffCheck or AICreditCheck.
func IsMessageRewriteCheck(name string) bool {
	return IsSquashSignoffCheck(name) || IsAICreditCheck(name)
}

// MessageRewriteCheck is the first of checks that IsMessageRewriteCheck
// accepts, by its canonical name, or "". The name goes into commands' prose,
// so what the forge reported is never passed on.
func MessageRewriteCheck(checks []string) string {
	for _, name := range checks {
		switch {
		case IsSquashSignoffCheck(name):
			return SquashSignoffCheck
		case IsAICreditCheck(name):
			return AICreditCheck
		}
	}
	return ""
}

// AICreditFailure opens the sentence that says when check, a name
// MessageRewriteCheck returned, is red because of a credit line.
// SquashSignoffCheck has other reasons to fail; AICreditCheck has none.
func AICreditFailure(check string) string {
	if IsAICreditCheck(check) {
		return "\"" + AICreditCheck + "\" is red because"
	}
	return "if the log of \"" + SquashSignoffCheck + "\" says ai-attribution,"
}

// AICreditRepairNote tells the owner of a branch how to clear check, a name
// MessageRewriteCheck returned, when a commit credits an AI tool. source is
// the remote or URL the base branch is fetched from. It is one line, so a
// kick row can carry it. An unknown or unusual source or base leaves the
// command out.
func AICreditRepairNote(check, source, baseRef string) string {
	pipeline, noScript := AICreditRewritePipeline, "; if the base has no such file, reword the commits and delete the lines"
	if IsAICreditCheck(check) {
		pipeline, noScript = aiCreditSharedRewritePipeline, ""
	}
	how := "reword those commits (git rebase --rebase-merges -i onto the base) and delete the lines"
	if shellPlainRE.MatchString(baseRef) && (source == "origin" || shellPlainRE.MatchString(trimHTTPS(source))) {
		how = "with the PR checked out at its current head, run `git fetch " + source + " " + baseRef +
			" && " + pipeline + "` (it changes commit messages only: files, authors, dates and sign-offs stay" + noScript + ")"
	}
	return AICreditFailure(check) + " a commit credits an AI tool and no new commit can clear it: " + how +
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
