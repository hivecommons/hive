package github

import (
	"regexp"
	"slices"
)

// conditionalClosePattern is a closing keyword that names what would close an
// issue under a condition or a rejected alternative, not what this pull request
// does (hivecommons/hive#29126: "to choose option A …, drop the last sentence
// and close #28125"). The shapes are deliberately narrow: "should fix #12",
// "Implements option B: fixes #12" and "merging this would close #12" are
// ordinary claims. would/could/might count only when the same sentence also
// carries a condition or alternative word. Group 1 is the framing, group 2 the
// reference, group 3 a condition that follows the reference.
var conditionalClosePattern = regexp.MustCompile(`(?im)(?:(` +
	// "to choose option A …, close #N"
	`\b(?:choose|choosing|pick|picking|prefer|select)[ \t]+(?:option|alternative)\b[^.\n#]{0,100}?\b(?:close|fix|resolve)\b` +
	// "Option A: close #N" at the start of a line
	`|^[ \t]*(?:[-*][ \t]+)?(?:\*\*)?(?:option|alternative)[ \t]+\w+(?:\*\*)?[ \t]*:(?:\*\*)?[ \t]*(?:close|fix|resolve)\b` +
	// "if …, this would close #N", "Option A would close #N"
	`|\b(?:if|unless|otherwise|option|alternative|alternatively|instead|only)\b[^.!?\n#]{0,100}?\b(?:would|could|might)[ \t]+(?:(?:also|then|instead)[ \t]+)?(?:close|fix|resolve)\b` +
	// "would instead close #N"
	`|\b(?:would|could|might)[ \t]+instead[ \t]+(?:close|fix|resolve)\b` +
	`)[ \t]*:?[ \t]+((?:[\w.-]+/[\w.-]+)?#\d+)` +
	// "would close #N if …"
	`|\b(?:would|could|might)[ \t]+(?:(?:also|then)[ \t]+)?(?:close|fix|resolve)[ \t]*:?[ \t]+((?:[\w.-]+/[\w.-]+)?#\d+)` +
	`([ \t]*,?[ \t]+(?:if|unless|instead|otherwise)\b))`)

// stripConditionalClose drops the keyword of a conditional close so it arms
// nothing hive does. It is not part of stripClosingFalsePositiveText: GitHub
// does close on these words, so GitHubClosingRefs must keep reporting them for
// the merge gates, and ClosingContradictions refuses the merge.
func stripConditionalClose(text string) string {
	return conditionalClosePattern.ReplaceAllString(text, "${2}${3}${4}")
}

// closesOnlyConditionally reports whether every GitHub-form closing keyword
// body aims at repo#issue sits in conditional prose (conditionalClosePattern).
func closesOnlyConditionally(body, repo string, issue int) bool {
	if !slices.Contains(GitHubClosingRefs(body, repo), issue) {
		return false
	}
	firm := stripConditionalClose(stripClosingFalsePositiveText(body))
	return !slices.Contains(GitHubClosingRefs(firm, repo), issue)
}
