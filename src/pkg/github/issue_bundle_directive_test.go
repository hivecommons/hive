package github

import "testing"

// A maintainer directive on a decomposed root is the grouping instruction
// (#22364): consolidate bundles the whole family, separate keeps every child
// its own package, and anything ambiguous or absent leaves the default
// overlap rule in force.

func TestParseBundleDirectiveMarkers(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"consolidate marker", "Family tracker.\n\n<!-- hive:bundle consolidate -->\n", BundleDirectiveConsolidate},
		{"separate marker", "<!-- hive:bundle separate -->", BundleDirectiveSeparate},
		{"last marker wins", "<!-- hive:bundle consolidate -->\n\nruling changed:\n\n<!-- hive:bundle separate -->", BundleDirectiveSeparate},
		{"unknown instruction is not a directive", "<!-- hive:bundle sideways -->", ""},
		{"malformed marker", "<!-- hive:bundle consolidate", ""},
		{"no directive", "just a family tracker body", ""},
		{"empty body", "", ""},
	}
	for _, c := range cases {
		if got := ParseBundleDirective(c.body); got != c.want {
			t.Errorf("%s: ParseBundleDirective = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestParseBundleDirectiveProseForm(t *testing.T) {
	// The plain-language ruling a maintainer already writes by hand, as on
	// the effective-models family's root (#22310): honored without
	// reformatting once it is on the root.
	consolidate := "Dispatch directive for the effective-models family:\n\n" +
		"CONSOLIDATE. The children of these roots overwhelmingly edit the same file. " +
		"Implement them as ONE PR PER ROOT, each PR carrying the Fixes keywords for " +
		"that root's children together."
	if got := ParseBundleDirective(consolidate); got != BundleDirectiveConsolidate {
		t.Fatalf("prose consolidate: ParseBundleDirective = %q, want %q", got, BundleDirectiveConsolidate)
	}

	separate := "Dispatch directive: implement these one PR per child; the files " +
		"are unrelated and the reviews must stay independent."
	if got := ParseBundleDirective(separate); got != BundleDirectiveSeparate {
		t.Fatalf("prose separate: ParseBundleDirective = %q, want %q", got, BundleDirectiveSeparate)
	}

	// Prose naming both instructions is ambiguous, not a directive: the
	// default overlap rule decides.
	ambiguous := "Dispatch directive: do not consolidate; also not one PR per child."
	if got := ParseBundleDirective(ambiguous); got != "" {
		t.Fatalf("ambiguous prose: ParseBundleDirective = %q, want empty", got)
	}

	// Directive words without the "dispatch directive" framing are ordinary
	// issue prose, not a ruling.
	ordinary := "consolidate the helpers while you are in there"
	if got := ParseBundleDirective(ordinary); got != "" {
		t.Fatalf("ordinary prose: ParseBundleDirective = %q, want empty", got)
	}
}

// A freeze marker on the root stops a held bundle growing (#22411); the
// last freeze/unfreeze marker wins, and it never reads as a grouping
// directive.
func TestParseBundleFreeze(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"freeze marker", "Family tracker.\n\n<!-- hive:bundle freeze -->", true},
		{"unfreeze after freeze", "<!-- hive:bundle freeze -->\n<!-- hive:bundle unfreeze -->", false},
		{"freeze after unfreeze", "<!-- hive:bundle unfreeze -->\n<!-- hive:bundle freeze -->", true},
		{"freeze alongside consolidate", "<!-- hive:bundle consolidate -->\n<!-- hive:bundle freeze -->", true},
		{"prose is not a freeze", "please freeze this bundle", false},
		{"no marker", "", false},
	}
	for _, c := range cases {
		if got := ParseBundleFreeze(c.body); got != c.want {
			t.Errorf("%s: ParseBundleFreeze = %v, want %v", c.name, got, c.want)
		}
	}
	if got := ParseBundleDirective("<!-- hive:bundle freeze -->"); got != "" {
		t.Fatalf("a freeze marker parsed as grouping directive %q", got)
	}
	if got := ParseBundleDirective("<!-- hive:bundle consolidate -->\n<!-- hive:bundle freeze -->"); got != BundleDirectiveConsolidate {
		t.Fatalf("freeze must not override consolidate: got %q", got)
	}
}

// The marker the decomposition path stamps is exactly the marker the parser
// reads: what BundleDirectiveMarker writes, ParseBundleDirective honors.
func TestBundleDirectiveMarkerRoundTrip(t *testing.T) {
	for _, directive := range []string{BundleDirectiveConsolidate, BundleDirectiveSeparate} {
		marker := BundleDirectiveMarker(directive)
		if marker == "" {
			t.Fatalf("BundleDirectiveMarker(%q) is empty", directive)
		}
		if got := ParseBundleDirective("Family tracker.\n\n" + marker); got != directive {
			t.Fatalf("marker %q parses as %q, want %q", marker, got, directive)
		}
	}
	if got := BundleDirectiveMarker("sideways"); got != "" {
		t.Fatalf("BundleDirectiveMarker of an unknown directive = %q, want empty", got)
	}
}

// A decompose request's instruction maps onto the canonical directives:
// separate and its author-facing synonym parallel both mean separate, and
// anything else is refused.
func TestNormalizeBundleDirective(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"consolidate", BundleDirectiveConsolidate},
		{"CONSOLIDATE", BundleDirectiveConsolidate},
		{" separate ", BundleDirectiveSeparate},
		{"Parallel", BundleDirectiveSeparate},
	}
	for _, c := range cases {
		got, err := NormalizeBundleDirective(c.raw)
		if err != nil || got != c.want {
			t.Errorf("NormalizeBundleDirective(%q) = %q, %v; want %q", c.raw, got, err, c.want)
		}
	}
	if _, err := NormalizeBundleDirective("sideways"); err == nil {
		t.Errorf("NormalizeBundleDirective of an unknown value must be an error")
	}
}
