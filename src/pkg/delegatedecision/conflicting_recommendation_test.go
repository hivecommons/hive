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
	if !strings.Contains(closed, "#642") || !strings.Contains(closed, "closed") {
		t.Errorf("closed-PR fact = %q, want #642 named closed", closed)
	}
	// Without a conflict neither fact appears.
	in.ConflictingRecommendation, in.RecommendedOptionClosedPRs = "", nil
	for _, f := range in.Facts() {
		if f.Label == "Recommendation conflict" || f.Label == "Closed PRs" {
			t.Errorf("fact %+v appears without a conflict", f)
		}
	}
}
