package github

import "testing"

// The dispatch-time work bundling (#22364) reuses the PR-overlap guard's
// file-set computation through the exported wrappers. These tests pin the
// overlap rule exactly where the guard states it: identical sets or one
// contained in the other, never a single shared path, never an empty set.

func TestFileRefSetsOverlap(t *testing.T) {
	models := map[string]bool{"src/pkg/dashboard/contribute_effective_models.go": true}
	modelsAndTest := map[string]bool{
		"src/pkg/dashboard/contribute_effective_models.go":      true,
		"src/pkg/dashboard/contribute_effective_models_test.go": true,
	}
	other := map[string]bool{"src/pkg/other/thing.go": true}
	partial := map[string]bool{
		"src/pkg/dashboard/contribute_effective_models.go": true,
		"src/pkg/dashboard/unrelated.go":                   true,
	}

	cases := []struct {
		name string
		a, b map[string]bool
		want bool
	}{
		{"identical sets", models, models, true},
		{"first contains second", modelsAndTest, models, true},
		{"second contains first", models, modelsAndTest, true},
		{"partial overlap is not overlap", modelsAndTest, partial, false},
		{"disjoint sets", models, other, false},
		{"empty first", map[string]bool{}, models, false},
		{"empty second", models, map[string]bool{}, false},
	}
	for _, c := range cases {
		if got := FileRefSetsOverlap(c.a, c.b); got != c.want {
			t.Errorf("%s: FileRefSetsOverlap = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestIssueFileRefSetAndPrimaryFileRef(t *testing.T) {
	text := "Rows in src/pkg/dashboard/contribute_effective_models.go need a " +
		"column added in src/pkg/dashboard/contribute_effective_models_test.go; " +
		"see also CONTRIBUTING.md."
	set := IssueFileRefSet(text)
	if !set["src/pkg/dashboard/contribute_effective_models.go"] ||
		!set["src/pkg/dashboard/contribute_effective_models_test.go"] {
		t.Fatalf("IssueFileRefSet = %v, want both cited paths", set)
	}
	if got := IssuePrimaryFileRef(text); got != "src/pkg/dashboard/contribute_effective_models.go" {
		t.Fatalf("IssuePrimaryFileRef = %q, want the first cited path in text order", got)
	}
	// A ubiquitous path is never THE primary file: a finding citing only
	// CONTRIBUTING.md is not mainly about CONTRIBUTING.md.
	if got := IssuePrimaryFileRef("see CONTRIBUTING.md for the rules"); got != "" {
		t.Fatalf("IssuePrimaryFileRef of a ubiquitous-only citation = %q, want empty", got)
	}
	if got := IssuePrimaryFileRef("no paths here"); got != "" {
		t.Fatalf("IssuePrimaryFileRef with no citations = %q, want empty", got)
	}
}
