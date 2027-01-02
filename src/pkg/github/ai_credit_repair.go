package github

import (
	"context"
	"regexp"
	"strings"

	"github.com/hivecommons/hive/pkg/prosefilter"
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
// project's repository, as AICreditCheck's failure message does. The script is
// fetched at an immutable commit (aiCreditSharedScriptRef), checked against the
// digest held here (aiCreditSharedScriptSHA256) and only then run; it is never
// piped from a moving ref into a shell (hivecommons/hive#29616). To move the
// pin, change both constants together: the digest is the sha256 of
// bin/lib/ai-trailers.sh at that commit.
const aiCreditSharedRewritePipeline = "f=$(mktemp) && curl -fsSL -o \"$f\" https://raw.githubusercontent.com/hivecommons/hive/" + aiCreditSharedScriptRef + "/bin/lib/ai-trailers.sh && echo \"" + aiCreditSharedScriptSHA256 + "  $f\" | sha256sum -c - && bash \"$f\" rewrite FETCH_HEAD" // #nosec G101 -- a public shell command

const (
	aiCreditSharedScriptRef    = "a985d3a73e7a568db264484a75287592f9e8e704"
	aiCreditSharedScriptSHA256 = "1c889eccd1da95172b756c24e7b55f530da012f45cf24379f0c691f959299edc" // #nosec G101 -- the public sha256 of bin/lib/ai-trailers.sh at aiCreditSharedScriptRef, an integrity digest, not a credential; "Credit" only looks like "cred"
)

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

// FailsOnAICreditLine reports whether check is one of p's AICreditLineChecks:
// a failing check a commit of p's own branch credits an AI tool for. Such a
// red is p's own commit messages — no change to the base branch, a workflow
// or the runner can clear it — so it is never evidence of a failure shared
// with other pull requests or with the base (hivecommons/hive#29016).
func (p PullRequest) FailsOnAICreditLine(check string) bool {
	for _, name := range p.AICreditLineChecks {
		if strings.EqualFold(strings.TrimSpace(name), strings.TrimSpace(check)) {
			return true
		}
	}
	return false
}

// aiCreditLineChecks returns the failing checks of failing that a commit of
// pr's own branch credits an AI tool for, to be stamped as
// PullRequest.AICreditLineChecks. The AI credit check fails only for that;
// for the squash sign-off check, which fails for other reasons too, the
// branch's commit messages are read and a commit carrying an AI attribution
// line settles it. nil when no message-rewrite check fails, when the branch
// carries no such line, or when the commits could not be read — the red then
// keeps its ordinary handling.
func (c *Client) aiCreditLineChecks(ctx context.Context, pr *PullRequest, failing []string) []string {
	var out []string
	for _, name := range failing {
		if IsAICreditCheck(name) {
			out = append(out, name)
			continue
		}
		if IsSquashSignoffCheck(name) && c.branchCommitsCreditAnAITool(ctx, pr) {
			out = append(out, name)
		}
	}
	return out
}

// branchCommitsCreditAnAITool reports whether a commit on pr's branch
// carries an AI tool attribution line — what the squash sign-off check reads
// the same commits for. A failed read is false: the check's red then keeps
// its ordinary handling instead of being called the PR's own on no evidence.
func (c *Client) branchCommitsCreditAnAITool(ctx context.Context, pr *PullRequest) bool {
	commits, err := c.ListPRCommits(WithRESTCaller(ctx, "hive:ai_credit_lines"), pr.Repo, pr.Number)
	if err != nil {
		c.logger.Debug("AI credit line lookup failed; the failing check keeps its ordinary handling", "repo", pr.Repo, "pr", pr.Number, "error", err)
		return false
	}
	for _, commit := range commits {
		if len(prosefilter.AIAttributionLines(commit.Message)) > 0 {
			return true
		}
	}
	return false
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
