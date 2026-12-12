package delegatedecision

import (
	"strings"
	"testing"
)

// projectbluefin/utah#920's three delivery options, as the dashboard reads
// them from the body.
var utah920Options = []Option{
	{Label: "1", Summary: "Carry a small set in the image: `gdb-headless`, `elfutils`, `sysprof-cli`."},
	{Label: "2", Summary: "A `ujust` recipe that installs the set on demand."},
	{Label: "3", Summary: "A `-dx`/debug flavor only, leaving the default image alone."},
}

func utah920Input() Input {
	return Input{Kind: KindIssue, Number: 920, Repo: "projectbluefin/utah",
		Title:  "Ship (or make one command away) gdb, sysprof-cli and elfutils for diagnosing shell hangs",
		Labels: []string{"kind/feature", LabelIssueNeedsDecision}, Options: utah920Options}
}

func TestCompetingOptionsWithoutARecommendationAreNotDecided(t *testing.T) {
	d := ApplyRails(Decide(utah920Input()), Rails{})
	if d.Verdict != VerdictRefused || d.Rule != RuleCompetingOptions || !d.KeepsPark {
		t.Fatalf("decision = %+v, want a refusal under %s", d, RuleCompetingOptions)
	}
	if len(d.Actions) != 0 {
		t.Fatalf("a refusal writes nothing, got actions %+v", d.Actions)
	}
	if want := "the issue asks a person to choose between 3 options (1, 2, 3) and recommends none"; !strings.HasPrefix(d.Rationale, want) {
		t.Errorf("rationale %q, want it to start %q", d.Rationale, want)
	}
	if d.Option != nil {
		t.Errorf("no option is chosen, got %+v", d.Option)
	}
}

func TestCompetingOptionsGoWithTheRecommendedOne(t *testing.T) {
	in := utah920Input()
	in.RecommendedOption = "2"
	d := ApplyRails(Decide(in), Rails{})
	if d.Verdict != VerdictApprove || d.Rule != RuleRecommendedOption {
		t.Fatalf("decision = %+v, want approve under %s", d, RuleRecommendedOption)
	}
	if d.Option == nil || d.Option.Label != "2" {
		t.Fatalf("option = %+v, want 2", d.Option)
	}
	want := "go with option 2: A `ujust` recipe that installs the set on demand."
	if d.Text != want {
		t.Errorf("text %q, want %q", d.Text, want)
	}
	// The recorded `/hive decision` carries the option, so the claiming
	// agent builds that one and not one it picks itself.
	var recorded string
	for _, a := range d.Actions {
		if a.Kind == ActionCommentDecision {
			recorded = a.Text
		}
	}
	if recorded != want {
		t.Errorf("recorded decision %q, want %q", recorded, want)
	}
	if body := CommentBody(d, "h1", "writer"); !strings.Contains(body, "option 2: A `ujust` recipe") {
		t.Errorf("decision comment does not name the option:\n%s", body)
	}
}

func TestCompetingOptionsOnlyApplyToARealChoice(t *testing.T) {
	in := utah920Input()
	in.Options = in.Options[:1]
	if d := Decide(in); d.Rule != "default-approve" {
		t.Errorf("one option is not a choice: rule %q, want default-approve", d.Rule)
	}
	in.Options = nil
	if d := Decide(in); d.Rule != "default-approve" {
		t.Errorf("no options: rule %q, want default-approve", d.Rule)
	}
	// A recommendation that names none of the options is no recommendation.
	in = utah920Input()
	in.RecommendedOption = "7"
	if d := Decide(in); d.Rule != RuleCompetingOptions {
		t.Errorf("unoffered recommendation: rule %q, want %s", d.Rule, RuleCompetingOptions)
	}
	// The LLM decider only ever replaces the reversible default; a choice
	// between options never reaches it.
	if IsReversibleDefault(Decide(utah920Input())) {
		t.Error("a competing-options refusal must not be handed to the LLM decider")
	}
}

// Change #2: an issue that offers options but marks exactly one recommended is
// approved for that option even without a separate recommendation line. In the
// observed cases (#25695, #25319, #1200, #837) the owner then replied
// "/hive approve" / "go with the recommendation", so the delegate reaching the
// same answer saves the round trip.
func TestCompetingOptionsGoWithTheSingleMarkedOption(t *testing.T) {
	in := utah920Input()
	in.Options = []Option{
		{Label: "1", Summary: "Carry a small set in the image."},
		{Label: "2", Summary: "A `ujust` recipe that installs the set on demand. (recommended)"},
		{Label: "3", Summary: "A `-dx`/debug flavor only."},
	}
	d := ApplyRails(Decide(in), Rails{})
	if d.Verdict != VerdictApprove || d.Rule != RuleRecommendedOption {
		t.Fatalf("decision = %+v, want approve under %s", d, RuleRecommendedOption)
	}
	if d.Option == nil || d.Option.Label != "2" {
		t.Fatalf("option = %+v, want 2", d.Option)
	}
	if !strings.Contains(d.Text, "option 2") {
		t.Errorf("decision text %q does not name the marked option", d.Text)
	}
}

// "Exactly one" is the bar: zero recommendations (console#25417) and two
// marked options are both still a person's choice.
func TestCompetingOptionsWithoutExactlyOneRecommendationAreRefused(t *testing.T) {
	// console#25417: two defensible options, no recommendation.
	if d := ApplyRails(Decide(utah920Input()), Rails{}); d.Verdict != VerdictRefused || d.Rule != RuleCompetingOptions || !d.KeepsPark {
		t.Fatalf("no recommendation = %+v, want a refusal under %s", d, RuleCompetingOptions)
	}
	in := utah920Input()
	in.Options = []Option{
		{Label: "A", Summary: "Keep the current pipeline (recommended)."},
		{Label: "B", Summary: "Replace it with the new one (preferred)."},
	}
	if d := Decide(in); d.Verdict != VerdictRefused || d.Rule != RuleCompetingOptions || d.Option != nil {
		t.Fatalf("two marked options = %+v, want a refusal with no option", d)
	}
}

// Change #2 guardrail: a cross-repo / out-of-scope close is never approved by
// the delegate, even when one option recommends it (Danathar/goodreads-mcp#1569).
func TestCompetingOptionsCrossRepoCloseStaysHuman(t *testing.T) {
	in := Input{Kind: KindIssue, Number: 1569, Title: "Fix lives in another repository",
		Options: []Option{
			{Label: "1", Summary: "Close this as out of scope; the fix lives in a different repo."},
			{Label: "2", Summary: "Add a compatibility shim here."},
		}, RecommendedOption: "1"}
	d := ApplyRails(Decide(in), Rails{})
	if d.Verdict != VerdictRefused || d.Rule != RuleCompetingOptions || !d.KeepsPark {
		t.Fatalf("cross-repo close = %+v, want a refusal that keeps the park", d)
	}
	for _, a := range d.Actions {
		switch a.Kind {
		case ActionCloseDuplicate, ActionCommentDecision, ActionApproveReview:
			t.Fatalf("cross-repo close must not write or approve: %+v", a)
		}
	}
}

// The reversibility rail: a recommended option that deletes or purges data is
// not approved.
func TestCompetingOptionsNeverApproveIrreversible(t *testing.T) {
	in := Input{Kind: KindIssue, Number: 77, Title: "Retire the old pipeline",
		Options: []Option{
			{Label: "1", Summary: "Delete the old pipeline and purge its data."},
			{Label: "2", Summary: "Keep it running read-only."},
		}, RecommendedOption: "1"}
	if d := Decide(in); d.Verdict != VerdictRefused || d.Rule != RuleCompetingOptions {
		t.Fatalf("irreversible option = %+v, want a refusal", d)
	}
}
