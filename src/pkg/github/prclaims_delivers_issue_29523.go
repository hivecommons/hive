package github

import (
	"regexp"
	"strings"
)

// deliversIssueURLPattern matches the "Delivers issue" idiom some agents emit
// where the closing grammar wants a keyword: "Delivers issue:
// https://github.com/owner/repo/issues/161" (hivecommons/hive#29523, vexa#161).
// The idiom asserts the work complete exactly like "Fixes #N", but names the
// issue as a URL — which stripClosingFalsePositiveText blanks before any
// keyword can reach it — so normalizeDeliversIssueClaims rewrites the URL form
// into the cross-repo reference shape a closing keyword takes, while URLs are
// still present. Any forge host is accepted, matching issueOrPRLinkPattern;
// the /issues/ path segment is what makes the link an issue rather than a PR.
var deliversIssueURLPattern = regexp.MustCompile(
	`(?i)\bdeliver(?:s|ed|ing)?\b[ \t]+(?:the[ \t]+|an?[ \t]+)?issues?\b[ \t]*:?[ \t]*https?://[^\s/]+/([\w.-]+)/([\w.-]+)/issues/(\d+)`)

// deliversIssueRefPattern is the same idiom with the issue as a plain
// reference: "Delivers issue #161", "Delivers issue: owner/repo#161". Only the
// trailer separator may sit between the idiom and the reference (same line,
// optional colon): "Delivers issue tracker overhaul (#123)" is a title, not a
// claim, and "Delivers the dashboard for issue #123" has prose in the gap.
var deliversIssueRefPattern = regexp.MustCompile(
	`(?i)\bdeliver(?:s|ed|ing)?\b[ \t]+(?:the[ \t]+|an?[ \t]+)?issues?\b[ \t]*:?[ \t]*((?:[\w.-]+/[\w.-]+)?#\d+)`)

// normalizeDeliversIssueClaims rewrites the "Delivers issue" idiom into the
// closing grammar ("closes owner/repo#N"), so every consumer of
// ParseClaimedIssues and FindClosingKeywordReference — the claim ledger, the
// merged-PR close propagation, the dashboard's linked-PR badge — treats a
// "Delivers issue" PR exactly like a "Fixes #N" one. GitHub does not
// auto-close on the idiom (it is not in GitHub's keyword set), which is why
// vexa#161's merged PR left its issue open; recognising the claim is what lets
// the close-propagation pass verify and close it instead of a human.
func normalizeDeliversIssueClaims(text string) string {
	if !strings.Contains(strings.ToLower(text), "deliver") {
		return text
	}
	text = deliversIssueURLPattern.ReplaceAllString(text, "closes $1/$2#$3")
	return deliversIssueRefPattern.ReplaceAllString(text, "closes $1")
}

// prepareClaimText is the shared pre-processing of both claim readers
// (ParseClaimedIssues and FindClosingKeywordReference), so the two grammars
// cannot disagree. Code spans and fences are blanked first — a quoted
// "Delivers issue" idiom is an example, not a claim — then the idiom is
// rewritten into the closing grammar while issue URLs are still present, and
// finally the remaining false positives and conditional closes are stripped.
func prepareClaimText(text string) string {
	return stripConditionalClose(stripClosingFalsePositiveText(normalizeDeliversIssueClaims(stripMarkdownCode(text))))
}
