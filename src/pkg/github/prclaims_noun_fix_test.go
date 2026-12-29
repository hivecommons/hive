package github

import "testing"

// A "fix" with an article or a possessive in front of it is a noun: the text
// talks about a repair and does not claim to close the issue named after it.
// The first line is from the body of hivecommons/hive#27700, which claimed the
// still-open #27711 this way; the second is modelled on hivecommons/hive#27651.
func TestParseClaimedIssuesNounFixIsNotAKeyword(t *testing.T) {
	for _, text := range []string{
		"never stuck, never an ask. One fix task and the re-run after the fix are #27711.",
		"the v6 fix is kept, and the fix v7's copy already carries is from #27408",
		"The follow-up to our fix is #12",
	} {
		if got := ParseClaimedIssues(text, "hivecommons/hive"); len(got) != 0 {
			t.Errorf("ParseClaimedIssues(%q) = %+v, want no closing claim: \"fix\" is a noun here", text, got)
		}
	}
}

// The forms that must keep claiming their issue.
func TestParseClaimedIssuesVerbFixStillClaims(t *testing.T) {
	for _, text := range []string{
		"Fixes the bug in #12",
		"fix the bug in #12",
		"Two changes that fix the bug in #12",
		"The fix closes #12",
		"The fix for the timeout resolves issue #12",
		"A fix for #12",
		"The fix #12",
	} {
		if got := ParseClaimedIssues(text, "hivecommons/hive"); len(got) != 1 || got[0].Issue != 12 {
			t.Errorf("ParseClaimedIssues(%q) = %+v, want one claim on #12", text, got)
		}
	}
}
