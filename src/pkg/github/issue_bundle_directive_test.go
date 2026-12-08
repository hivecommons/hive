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
