package delegatedecision

import (
	"strings"
	"testing"
)

// hivecommons/hive#26502: a person with write access recommended differently
// after the text the recommendation was read from. The delegate must not
// approve the older recommendation; it leaves the choice to a person and
// says why.
func TestCompetingOptionsRefusedOnConflictingRecommendation(t *testing.T) {
	in := utah920Input()
	in.RecommendedOption = "2"
	in.ConflictingRecommendation = "a later comment by @alice (write access) recommends option 3 while the park text recommends option 2 (https://example.com/c9)"
	d := ApplyRails(Decide(in), Rails{})
	if d.Verdict != VerdictRefused || d.Rule != RuleCompetingOptions || !d.KeepsPark {
		t.Fatalf("decision = %+v, want a refusal under %s", d, RuleCompetingOptions)
	}
	if len(d.Actions) != 0 || d.Option != nil {
		t.Fatalf("a refusal writes nothing and chooses nothing, got actions %+v option %+v", d.Actions, d.Option)
	}
	if !strings.HasPrefix(d.Rationale, "a later comment by @alice (write access) recommends option 3") ||
		!strings.Contains(d.Rationale, "the hive does not pick between them for you") {
		t.Errorf("rationale %q, want the conflict and the refusal to pick", d.Rationale)
	}

	// The conflict also refuses when the park text recommends none: the
	// later comment is the only recommendation, and acting on a comment's
	// parse is a person's call, not the delegate's.
	in.RecommendedOption = ""
	d = ApplyRails(Decide(in), Rails{})
	if d.Verdict != VerdictRefused || d.Rule != RuleCompetingOptions {
		t.Fatalf("decision = %+v, want a refusal under %s", d, RuleCompetingOptions)
	}
}

// The preview says what the conflict is, and that the recommended option
// points at a closed PR.
func TestFactsNameConflictAndClosedPRs(t *testing.T) {
	in := utah920Input()
	in.RecommendedOption = "2"
	in.ConflictingRecommendation = "a later comment by @alice (write access) recommends option 3 while the park text recommends option 2 (https://example.com/c9)"
	in.RecommendedOptionClosedPRs = []int{642}
	var conflict, closed string
	for _, f := range in.Facts() {
		switch f.Label {
		case "Recommendation conflict":
			conflict = f.Value
		case "Closed PRs":
			closed = f.Value
		}
	}
	if !strings.Contains(conflict, "recommends option 3 while the park text recommends option 2") {
		t.Errorf("conflict fact = %q, want the difference", conflict)
	}
	if want := "the recommended option names #642, which is closed"; closed != want {
		t.Errorf("closed-PR fact = %q, want %q (the singular verb)", closed, want)
	}
	// Two closed PRs read back in order with the plural verb, so the
	// is/are choice is asserted, not just executed (#17349).
	in.RecommendedOptionClosedPRs = []int{642, 706}
	closed = ""
	for _, f := range in.Facts() {
		if f.Label == "Closed PRs" {
			closed = f.Value
		}
	}
	if want := "the recommended option names #642, #706, which are closed"; closed != want {
		t.Errorf("closed-PR fact = %q, want %q (the plural verb)", closed, want)
	}
	in.RecommendedOptionClosedPRs = []int{642}
	// Without a conflict neither fact appears.
	in.ConflictingRecommendation, in.RecommendedOptionClosedPRs = "", nil
	for _, f := range in.Facts() {
		if f.Label == "Recommendation conflict" || f.Label == "Closed PRs" {
			t.Errorf("fact %+v appears without a conflict", f)
		}
	}
}
