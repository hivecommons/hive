package github

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
)

// reviewBody27723 is the review the hive posted on hivecommons/hive#27723: no
// defect found, and a policy question for the owner.
const reviewBody27723 = "**Decision needed:** @clubanderson should every kick allow a keyword `gh search` for duplicates before filing, unless the agent's policy forbids it?\n" +
	"\n" +
	"The change does what it says, and I found no defect. It routes to a maintainer only because it loosens a rule every agent kick carries.\n" +
	"\n" +
	"<!-- hive-verdict: needs-decision -->\n" +
	"<!-- hive-decision-question: @clubanderson should every kick allow a keyword `gh search` for duplicates before filing, unless the agent's policy forbids it? -->\n" +
	"<!-- hive-decision-risk: high -->\n"

// A review that ends on a question for the owner asks the owner that
// question (hivecommons/hive#27691): the ask's reason is the question, with no
// at-mention, and nothing is sent back to the author.
func TestReviewOwnerQuestion27723IsAskedOfTheOwner(t *testing.T) {
	requested, question := reviewDecisionRequestFromBody(reviewBody27723)
	if !requested || !strings.HasPrefix(question, "@clubanderson should every kick allow") {
		t.Fatalf("the review's question was not read: %v %q", requested, question)
	}
	facts := askpolicy.Facts{
		Kind: askpolicy.KindPR, Author: askpolicy.TrustTrusted, CI: askpolicy.CIGreen,
		ReviewRequiresPerson: true, ReviewOwnerQuestion: question,
	}
	o := askpolicy.Resolve(facts, nil)
	if !o.Asks() || o.Ask.Kind != askpolicy.AskIssueChoice {
		t.Fatalf("outcome = %+v, want the owner asked a choice", o)
	}
	if strings.Contains(o.Line(), "@") {
		t.Fatalf("the line shown carries an at-mention: %q", o.Line())
	}
	if want := "clubanderson should every kick allow a keyword `gh search` for duplicates before filing, unless the agent's policy forbids it?"; o.Line() != want {
		t.Fatalf("the why-line must be the reviewer's question:\n got %q\nwant %q", o.Line(), want)
	}
	if o.Step != nil {
		t.Fatalf("nothing is sent back to the author: %+v", o.Step)
	}
}
