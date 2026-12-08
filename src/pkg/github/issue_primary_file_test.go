package github

import "testing"

func TestIssuePrimaryFile(t *testing.T) {
	cases := []struct {
		title, body, want string
	}{
		{"fix effective models", "Edit src/pkg/dashboard/contribute_effective_models.go:42 and its test.", "src/pkg/dashboard/contribute_effective_models.go"},
		{"bump go.mod", "touch go.mod then pkg/a/b.go", "pkg/a/b.go"},
		{"no files here", "just prose about ast.parse", ""},
		{"see https://example.com/x/y.go", "", ""},
	}
	for _, c := range cases {
		if got := IssuePrimaryFile(c.title, c.body); got != c.want {
			t.Errorf("IssuePrimaryFile(%q, %q) = %q, want %q", c.title, c.body, got, c.want)
		}
	}
}
