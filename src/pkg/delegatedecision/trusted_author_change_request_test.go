package delegatedecision

import (
	"strings"
	"testing"
)

// Rule 3 of hivecommons/hive#27736: the asker and the person a note would
// go to are never the same person. A change request on a trusted author's
// own pull request — the owner's own PR — is posted by the hive itself,
// never addressed to its author.
func TestTrustedAuthorsChangeRequestIsNotAddressedToTheAuthor(t *testing.T) {
	in := Input{
		Repo: "hivecommons/hive", Number: 27736, Kind: KindPR, Author: "clubanderson", OwnerAuthor: true, TrustedAuthor: true,
		CIGreen: true, HeadReviewVerdict: "changes_requested",
	}
	d, ok := ReturnToAuthor(in)
	if !ok || d.Verdict != VerdictDirection || d.Rule != RuleTrustedAuthorChangeRequest {
		t.Fatalf("decision = %+v ok=%v, want the change request posted by the hive itself", d, ok)
	}
	if strings.Contains(d.Text, "clubanderson") || strings.Contains(d.Text, "@") {
		t.Fatalf("the text addresses the author or carries an at-mention: %q", d.Text)
	}
	if !strings.Contains(d.Text, "the hive posts the change request itself") {
		t.Fatalf("the text must say the hive posts the change request itself: %q", d.Text)
	}
	if !strings.Contains(d.Text, "address the changes the hive's review requested on this head") {
		t.Fatalf("the text must name the change request: %q", d.Text)
	}

	// What the head itself needs rides along in the same voice: no addressee.
	conflict := in
	conflict.Conflicting = true
	d, ok = ReturnToAuthor(conflict)
	if !ok || d.Rule != RuleTrustedAuthorChangeRequest {
		t.Fatalf("a head that also needs a rebase: %+v ok=%v", d, ok)
	}
	if strings.Contains(d.Text, "clubanderson") || !strings.Contains(d.Text, "rebase onto the base branch") {
		t.Fatalf("the fix list must survive without an addressee: %q", d.Text)
	}

	// A maintainer's standing GitHub change request is the same case.
	byName := in
	byName.HeadReviewVerdict = ""
	byName.ChangesRequestedBy = []string{"maintainer"}
	if d, ok := ReturnToAuthor(byName); !ok || d.Rule != RuleTrustedAuthorChangeRequest || strings.Contains(d.Text, "clubanderson") {
		t.Fatalf("a maintainer's change request on a trusted author's PR: %+v ok=%v", d, ok)
	}

	// A writer on the repository who is not one of this hive's owners is a
	// trusted author too: the rule is about trust, not the owner list.
	writer := in
	writer.OwnerAuthor = false
	if d, ok := ReturnToAuthor(writer); !ok || d.Rule != RuleTrustedAuthorChangeRequest {
		t.Fatalf("a writer's own PR: %+v ok=%v", d, ok)
	}

	// An untrusted human author keeps the addressed note: they are not the
	// asker, so the note goes to them as before (hivecommons/hive#15202).
	untrusted := in
	untrusted.OwnerAuthor, untrusted.TrustedAuthor = false, false
	untrusted.HumanAuthor = true
	if d, ok := ReturnToAuthor(untrusted); !ok || d.Rule != RuleReturnToAuthor || !strings.Contains(d.Text, "clubanderson: ") {
		t.Fatalf("an untrusted author keeps the addressed note: %+v ok=%v", d, ok)
	}

	// Run reaches the same rule through the whole policy, with the rails
	// and the no-mention pass applied.
	if d := Run(in); d.Rule != RuleTrustedAuthorChangeRequest || strings.Contains(d.Text+d.Rationale, "@") {
		t.Fatalf("Run = %+v", d)
	}
}
