package workflowmodel

import (
	"fmt"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/perspectives"
)

// The review half of the compiler (hivecommons/hive#28661): a workflow's
// spec.review.perspectives is normalised (lowercase, trimmed), refuses blanks
// and duplicates, and delegates the vocabulary rules to pkg/perspectives.
// Profile.ReviewPerspectives is the read side the review swarm resolves a
// repository's set through.

func TestCompileReviewPerspectives(t *testing.T) {
	m := techdocs(t)
	m.Spec.Review.Perspectives = []ReviewPerspective{
		{Name: "Security", Focus: "exploitable weaknesses"},
		{Name: "docs-currency"},
	}
	p, diags, err := Compile(m)
	if err != nil {
		t.Fatalf("%v\n%+v", err, diags)
	}
	names, focus, ok := p.ReviewPerspectives()
	if !ok {
		t.Fatal("ReviewPerspectives() ok = false, want true")
	}
	if len(names) != 2 || names[0] != "security" || names[1] != "docs-currency" {
		t.Fatalf("names = %v, want [security docs-currency]", names)
	}
	if focus["security"] != "exploitable weaknesses" {
		t.Fatalf("focus = %v", focus)
	}
	if _, has := focus["docs-currency"]; has {
		t.Fatalf("empty focus leaked into the map: %v", focus)
	}

	// A workflow that declares none reports none: the hive's own
	// review.perspectives setting applies.
	p, _, err = Compile(techdocs(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := p.ReviewPerspectives(); ok {
		t.Fatal("ReviewPerspectives() ok = true for a workflow that declares none")
	}
	var absent *Profile
	if _, _, ok := absent.ReviewPerspectives(); ok {
		t.Fatal("ReviewPerspectives() ok = true on a nil Profile")
	}
}

func TestCompileReviewPerspectiveRefusals(t *testing.T) {
	over := make([]ReviewPerspective, 0, perspectives.MaxPerspectives+1)
	over = append(over,
		ReviewPerspective{Name: "correctness"},
		ReviewPerspective{Name: "security"},
		ReviewPerspective{Name: "intent-alignment"},
		ReviewPerspective{Name: "style"},
		ReviewPerspective{Name: "docs-currency"},
	)
	for i := 0; i < perspectives.MaxPerspectives+1-5; i++ {
		over = append(over, ReviewPerspective{Name: fmt.Sprintf("extra-%d", i), Focus: "something to look for"})
	}
	cases := []struct {
		name string
		mut  func(m *Model)
		want string
	}{
		{"empty name", func(m *Model) {
			m.Spec.Review.Perspectives = []ReviewPerspective{{Name: "  "}}
		}, "empty name"},
		{"duplicate after normalisation", func(m *Model) {
			m.Spec.Review.Perspectives = []ReviewPerspective{{Name: "security"}, {Name: "Security"}}
		}, "duplicate review perspective"},
		{"custom perspective without focus", func(m *Model) {
			m.Spec.Review.Perspectives = []ReviewPerspective{{Name: "api-compatibility"}}
		}, "no focus text"},
		{"over the perspective limit", func(m *Model) {
			m.Spec.Review.Perspectives = over
		}, "over the limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := techdocs(t)
			tc.mut(m)
			p, diags, err := Compile(m)
			if err == nil || p != nil {
				t.Fatalf("compiled; diags %+v", diags)
			}
			found := false
			for _, d := range diags {
				if d.Code == CodeBadReviewPerspective && d.Severity == DiagError && strings.Contains(d.Detail, tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("want %s (%q) in %+v", CodeBadReviewPerspective, tc.want, diags)
			}
		})
	}
}
