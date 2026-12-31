package github

import (
	"slices"
	"testing"
)

// The sentence from hive#28126 that closed #28125 on merge, although the PR
// named that close as the option it did not take (hivecommons/hive#29126).
const hive28126Body = "- **Disposition (option B of #28078):** funnel health gets a standing signal. Merging this records that decision; to choose option A (record only), drop the last sentence and close #28125.\n\n## Related issues\n\nCloses #28078\n"

func TestConditionalClosingProseIsNotAClaim(t *testing.T) {
	const repo = "hivecommons/hive"
	for _, body := range []string{
		hive28126Body,
		"To choose option A, drop the sentence and close #28125.",
		"If you prefer alternative 2, resolve #28125 by hand.",
		"Option A: close #28125",
		"- **Option A:** close #28125 as not planned.",
		"Recording it only would close #28125.",
		"Dropping the guard instead could also resolve hivecommons/hive#28125.",
		"If we only record it, this would close #28125.",
		"That would close #28125 if we took the other route.",
		// Inflected keywords are conditional prose too, not claims the
		// stripper misses (claimRefPattern matches the full set).
		"Option A: closes #28125",
		"To choose option B, fixes #28125 as a side effect.",
		// A closing keyword earlier in the sentence must not reach the
		// reference the strip keeps: the planted full stop ends the prose
		// gap, so no residual firm claim survives (review of #29137).
		"Fix the crash and, if it works, this would close #28125.",
		"Resolves the symptom, and choosing option A instead fixes #28125.",
	} {
		for _, ref := range ParseClaimedIssues(body, repo) {
			if ref.Issue == 28125 {
				t.Errorf("ParseClaimedIssues(%q) claims #28125", body)
			}
		}
		if frag, ok := FindClosingKeywordReference(body, repo, repo, 28125); ok {
			t.Errorf("FindClosingKeywordReference(%q) = %q, want none", body, frag)
		}
		// GitHub still closes on the keyword, so the merge gate must refuse.
		if got := ClosingContradictions(body, repo); !slices.Equal(got, []int{28125}) {
			t.Errorf("ClosingContradictions(%q) = %v, want [28125]", body, got)
		}
		if !bodySaysIssueStaysOpen(body, repo, 28125) {
			t.Errorf("bodySaysIssueStaysOpen(%q) = false", body)
		}
		if !prLeavesIssueOpen(body, repo, repo, 28125) {
			t.Errorf("prLeavesIssueOpen(%q) = false", body)
		}
		if out, ok := rewriteRefsIssueLinkToClosing(body+"\n\nRefs #28125", repo, 28125); ok {
			t.Errorf("rewriteRefsIssueLinkToClosing(%q) armed the close: %q", body, out)
		}
	}
}

func TestUnconditionalClosingProseStaysAClaim(t *testing.T) {
	const repo = "hivecommons/hive"
	for _, body := range []string{
		"Closes #12",
		"This should fix #12",
		"Merging this would close #12.",
		"This could fix #12",
		"If the cache is cold the request fails. This might resolve #12",
		"Implements option B: fixes #12",
		"Users can now choose option A in the menu. Fixes #12",
		"Adds a dropdown to select a model and fix #12",
		"Option A would close #12.\n\nCloses #12",
	} {
		if _, ok := FindClosingKeywordReference(body, repo, repo, 12); !ok {
			t.Errorf("FindClosingKeywordReference(%q) found nothing", body)
		}
		if got := ClosingContradictions(body, repo); got != nil {
			t.Errorf("ClosingContradictions(%q) = %v, want none", body, got)
		}
	}
}
