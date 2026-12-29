package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/delegatedecision"
)

// Rule 3 of hivecommons/hive#27736: a change request on a trusted author's
// own pull request is never addressed to its author, who is the owner
// reading the dialog. The preview says the hive posts the change request
// itself; "Send back to its author" is gone from that case.
func TestDelegatedPlanTrustedAuthorChangeRequestIsNotSentToTheAuthor(t *testing.T) {
	in := delegatedecision.Input{
		Repo: "hivecommons/hive", Number: 27736, Kind: delegatedecision.KindPR,
		Author: "clubanderson", OwnerAuthor: true, TrustedAuthor: true,
		CIGreen: true, HeadReviewVerdict: "changes_requested",
	}
	d := delegatedecision.Decide(in)
	if d.Verdict != delegatedecision.VerdictDirection || d.Rule != delegatedecision.RuleTrustedAuthorChangeRequest {
		t.Fatalf("verdict %s rule %s", d.Verdict, d.Rule)
	}
	summary, next := delegatedPlanWording(in, d)
	if summary != "Post the change request itself on #27736 — address the changes the hive's review requested on this head." {
		t.Fatalf("summary %q", summary)
	}
	if len(next) != 2 {
		t.Fatalf("then items %v", next)
	}
	for _, text := range append([]string{summary}, next...) {
		if strings.Contains(text, "clubanderson") || strings.Contains(text, "back to its author") || strings.Contains(text, "@") {
			t.Errorf("%q addresses the author or relays a note to them", text)
		}
		for _, jargon := range []string{"Hive would", "park", "audit marker", "stage", "ladder", "/hive decision"} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(jargon)) {
				t.Errorf("%q leaks %q", text, jargon)
			}
		}
	}
	// A head that also needs a rebase keeps both items in the one sentence.
	in.Conflicting = true
	summary, _ = delegatedPlanWording(in, delegatedecision.Decide(in))
	if summary != "Post the change request itself on #27736 — rebase onto the base branch, address the changes the hive's review requested on this head." {
		t.Fatalf("summary with a rebase %q", summary)
	}
}
