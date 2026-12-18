package github

import (
	"regexp"
	"strings"
)

// Revert-reference parsing for the effective-models 14-day revert rate
// (hivecommons/hive#22348). GitHub's generated revert PRs reference the
// original in their body ("Reverts #N", same repository, or "Reverts
// owner/repo#N", cross-repository). The body itself is deliberately not kept
// on PullRequest (see HiveAttributed), so the reference is parsed once at
// enumeration, exactly like Supersedes, and stored as the raw "#N" or
// "owner/repo#N" spelling.

// prRevertsRE matches the reference GitHub's revert PRs write: "Reverts #12"
// or "Reverts org/repo#12", case-insensitive.
var prRevertsRE = regexp.MustCompile(`(?i)Reverts\s+((?:[A-Za-z0-9_.-]+/)?[A-Za-z0-9_.-]+)?#([0-9]+)`)

// PRRevertsReference returns the first pull request a PR body declares it
// reverts, as the raw "#N" (same repository) or "owner/repo#N"
// (cross-repository) spelling, or "" when it declares none.
func PRRevertsReference(body string) string {
	m := prRevertsRE.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	slug := strings.TrimSpace(m[1])
	if slug != "" && !strings.Contains(slug, "/") {
		// A bare word before #N is not a repository slug; treat the whole
		// match as unparsed rather than guess a repo.
		return ""
	}
	return strings.TrimSpace(m[1]) + "#" + m[2]
}
