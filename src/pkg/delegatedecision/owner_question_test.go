package delegatedecision

import (
	"strings"
	"testing"
)

// "Let hive decide" never relays a question the review put to the owner to
// the pull request's author (hivecommons/hive#27691, the #27723 case).
func TestReviewersOwnerQuestionIsNotRelayedToTheAuthor(t *testing.T) {
	const question = "@clubanderson should every kick allow a keyword `gh search` for duplicates before filing?"
	in := Input{
		Repo: "hivecommons/hive", Number: 27723, Kind: KindPR, Author: "sam", HumanAuthor: true, TrustedAuthor: true,
		CIGreen: true, ReviewerRequiresHuman: true, ReviewerFinding: "the reviewer marked this change high-risk", Question: question,
	}
	d, ok := ReturnToAuthor(in)
	if !ok || d.Rule != RuleOwnerQuestion || !d.KeepsPark {
		t.Fatalf("decision = %+v ok=%v, want the owner's question kept for the owner", d, ok)
	}
	if strings.Contains(d.Text, "@") || strings.Contains(d.Text, "the reviewer asked") || strings.Contains(d.Text, "sam") {
		t.Fatalf("the text relays the question to the author, or carries an at-mention: %q", d.Text)
	}
	if !strings.Contains(d.Text, "clubanderson should every kick allow") {
		t.Fatalf("the text must state the question: %q", d.Text)
	}

	// What the head itself needs still goes to its author, without the question.
	red := in
	red.CIGreen, red.Conflicting = false, true
	d, ok = ReturnToAuthor(red)
	if !ok || d.Rule == RuleOwnerQuestion || strings.Contains(d.Text, "should every kick allow") {
		t.Fatalf("a head that needs a fix: %+v ok=%v, want the fix sent back without the owner's question", d, ok)
	}

	// A question with no "requires a person" verdict behind it is unchanged.
	asked := in
	asked.ReviewerRequiresHuman = false
	if d, ok := ReturnToAuthor(asked); !ok || d.Rule == RuleOwnerQuestion {
		t.Fatalf("a reviewer's plain question: %+v ok=%v, want it handled as before", d, ok)
	}
}
