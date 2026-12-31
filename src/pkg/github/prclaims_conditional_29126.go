package github

import (
	"regexp"
	"slices"
	"strings"
)

// conditionalCloseKeyword is the closing-keyword alternation of
// conditionalClosePattern: the full inflected set claimRefPattern matches
// (close/closes/closed, fix/fixes/fixed, resolve/resolves/resolved), so an
// inflected conditional close ("Option A: closes #N") cannot slip past the
// stripper and arm the very claim the strip exists to prevent.
var conditionalCloseKeyword = `(?:` + strings.Join(closingKeywords, `|`) + `)`

// conditionalClosePattern is a closing keyword that names what would close an
// issue under a condition or a rejected alternative, not what this pull request
// does (hivecommons/hive#29126: "to choose option A …, drop the last sentence
// and close #28125"). The shapes are deliberately narrow: "should fix #12",
// "Implements option B: fixes #12" and "merging this would close #12" are
// ordinary claims. would/could/might count only when the same sentence also
// carries a condition or alternative word. The pattern has four capture
// groups, and their numbers are load-bearing for stripConditionalClose's
// replacement: groups 1 and 2 are the framing and the reference of the first
// four alternatives, and in the trailing-condition alternative ("would close
// #N if …") group 3 is the reference and group 4 the condition after it.
var conditionalClosePattern = regexp.MustCompile(`(?im)(?:(` +
	// "to choose option A …, close #N"
	`\b(?:choose|choosing|pick|picking|prefer|select)[ \t]+(?:option|alternative)\b[^.\n#]{0,100}?\b` + conditionalCloseKeyword + `\b` +
	// "Option A: close #N" at the start of a line
	`|^[ \t]*(?:[-*][ \t]+)?(?:\*\*)?(?:option|alternative)[ \t]+\w+(?:\*\*)?[ \t]*:(?:\*\*)?[ \t]*\b` + conditionalCloseKeyword + `\b` +
	// "if …, this would close #N", "Option A would close #N"
	`|\b(?:if|unless|otherwise|option|alternative|alternatively|instead|only)\b[^.!?\n#]{0,100}?\b(?:would|could|might)[ \t]+(?:(?:also|then|instead)[ \t]+)?\b` + conditionalCloseKeyword + `\b` +
	// "would instead close #N"
	`|\b(?:would|could|might)[ \t]+instead[ \t]+\b` + conditionalCloseKeyword + `\b` +
	`)[ \t]*:?[ \t]+((?:[\w.-]+/[\w.-]+)?#\d+)` +
	// "would close #N if …"
	`|\b(?:would|could|might)[ \t]+(?:(?:also|then)[ \t]+)?\b` + conditionalCloseKeyword + `[ \t]*:?[ \t]+((?:[\w.-]+/[\w.-]+)?#\d+)` +
	`([ \t]*,?[ \t]+(?:if|unless|instead|otherwise)\b))`)

// stripConditionalClose drops the keyword of a conditional close so it arms
// nothing hive does. It is not part of stripClosingFalsePositiveText: GitHub
// does close on these words, so GitHubClosingRefs must keep reporting them for
// the merge gates, and ClosingContradictions refuses the merge. The
// replacement keeps the reference but plants a full stop in front of it: both
// halves of claimKeywordGap (the trailer separator and the bounded prose gap)
// stop at a '.', so a closing keyword earlier in the sentence cannot reach the
// kept reference — "Fix the crash and, if it works, this would close #12"
// must not strip to a residual firm claim.
func stripConditionalClose(text string) string {
	return conditionalClosePattern.ReplaceAllString(text, `.${2}${3}${4}`)
}

// closesOnlyConditionally reports whether the body's every GitHub-form close
// of repo#issue sits in conditional prose (conditionalClosePattern): the words
// would make GitHub close the issue on merge, but the PR names the close only
// as a condition or a rejected option.
func closesOnlyConditionally(body, repo string, issue int) bool {
	if !slices.Contains(GitHubClosingRefs(body, repo), issue) {
		return false
	}
	firm := stripConditionalClose(stripClosingFalsePositiveText(body))
	return !slices.Contains(GitHubClosingRefs(firm, repo), issue)
}
