package github

import (
	"regexp"
	"strings"
)

// Issue-specification grades recorded per PR/run at claim time (#24046):
// specified (has acceptance criteria or permalinks), partial, or bare.
const (
	IssueSpecCodeGiven = "code_given"
	IssueSpecSpecified = "specified"
	IssueSpecPartial   = "partial"
	IssueSpecBare      = "bare"
	IssueSpecUnknown   = "unknown"
)

var (
	issueAcceptanceCriteriaRE = regexp.MustCompile(`(?im)(?:^|\n)\s{0,3}(?:#{1,6}\s*|\*{1,2})?acceptance(?:\s+criteria)?(?:\*{1,2})?\s*(?::|\n|$)|\bacceptance\s+criteria\b`)
	issuePermalinkRE          = regexp.MustCompile(`https?://[^\s)>]+/(?:(?:blob|tree)/[^\s)>]+#L\d+|(?:blob|commit)/[0-9a-fA-F]{7,40}(?:/[^\s)>]*)?)`)
	issueHeadingRE            = regexp.MustCompile(`(?m)^#{1,6}\s+\S`)
	issueListItemRE           = regexp.MustCompile(`(?m)^\s*(?:[-*+]|\d+\.)\s+\S`)
	issueCodeSpanRE           = regexp.MustCompile("`[^`\\n]+`")
	issueFileLineRE           = regexp.MustCompile(`[\w./-]+/[\w./-]+\.[A-Za-z0-9]{1,8}(?::\d+)?`)
)

// NormalizeIssueSpecification returns canonical "code_given", "specified",
// "partial", or "bare", or "" when v is empty or unrecognized.
func NormalizeIssueSpecification(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case IssueSpecCodeGiven:
		return IssueSpecCodeGiven
	case IssueSpecSpecified:
		return IssueSpecSpecified
	case IssueSpecPartial:
		return IssueSpecPartial
	case IssueSpecBare:
		return IssueSpecBare
	default:
		return ""
	}
}

// GradeIssueSpecification classifies an issue body into a coarse specification
// grade (#24046):
//   - "code_given": holds at least issueCodeGivenMinLines lines of program code
//   - "specified": has acceptance criteria or permalinks
//   - "partial": has structured context (headings, lists, code/file refs, or
//     multi-line detail) without acceptance criteria or permalinks
//   - "bare": short/unstructured request (including an empty body)
func GradeIssueSpecification(body string) string {
	norm := strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	if norm == "" {
		return IssueSpecBare
	}
	if issueCodeLines(norm) >= issueCodeGivenMinLines {
		return IssueSpecCodeGiven
	}
	if issueAcceptanceCriteriaRE.MatchString(norm) || issuePermalinkRE.MatchString(norm) {
		return IssueSpecSpecified
	}
	nonEmptyLines := 0
	for _, line := range strings.Split(norm, "\n") {
		if strings.TrimSpace(line) != "" {
			nonEmptyLines++
		}
	}
	if issueHeadingRE.MatchString(norm) ||
		issueListItemRE.MatchString(norm) ||
		issueCodeSpanRE.MatchString(norm) ||
		issueFileLineRE.MatchString(norm) ||
		len(norm) >= 150 ||
		nonEmptyLines >= 3 {
		return IssueSpecPartial
	}
	return IssueSpecBare
}

// issueCodeGivenMinLines is how many lines of program code make an issue
// count as giving the code. On the issues behind 845 merged PRs, 20 lines
// picked 169 issues, 2 of them wrongly, and missed 6.
const issueCodeGivenMinLines = 20

// issueCodeLanguages are the fence languages that hold program code. Shell
// blocks and blocks without a language are usually commands and logs.
var issueCodeLanguages = map[string]bool{
	"go": true, "js": true, "javascript": true, "ts": true, "typescript": true, "rust": true, "rs": true,
	"python": true, "py": true, "html": true, "css": true, "diff": true,
}

// issueCodeLines counts the non-empty lines in an issue's program-code fences.
func issueCodeLines(body string) int {
	n, open, counts := 0, false, false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if fence, ok := strings.CutPrefix(line, "```"); ok {
			open = !open
			counts = open && issueCodeLanguages[strings.ToLower(strings.TrimSpace(fence))]
			continue
		}
		if counts && line != "" {
			n++
		}
	}
	return n
}
