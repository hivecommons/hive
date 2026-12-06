package pathignore

import (
	"regexp"
	"strings"
	"testing"
)

func mustRegexp(t *testing.T, expr string) *regexp.Regexp {
	t.Helper()
	re, err := regexp.Compile(expr)
	if err != nil {
		t.Fatalf("regexp.Compile(%q): %v", expr, err)
	}
	return re
}

func mustCompile(t *testing.T, patterns ...string) *Matcher {
	t.Helper()
	m, err := Compile(patterns)
	if err != nil {
		t.Fatalf("Compile(%v): %v", patterns, err)
	}
	return m
}

func TestEmptyMatcherIsNoOp(t *testing.T) {
	paths := []string{"apps/personal-shop/manifest.yaml", ".github/workflows/ci.yml", "README.md"}

	for _, m := range []*Matcher{nil, mustCompile(t)} {
		if !m.Empty() {
			t.Fatal("empty matcher reports non-empty")
		}
		if m.Match("apps/personal-shop/manifest.yaml") {
			t.Fatal("empty matcher ignored a path")
		}
		got := m.Filter(paths)
		if len(got) != len(paths) {
			t.Fatalf("Filter returned %d paths, want %d", len(got), len(paths))
		}
		for i := range got {
			if got[i] != paths[i] {
				t.Fatalf("Filter changed path %d: %q -> %q", i, paths[i], got[i])
			}
		}
		if ignored := m.Ignored(paths); ignored != nil {
			t.Fatalf("Ignored returned %v for an empty matcher", ignored)
		}
	}
}

func TestMatchesGitignoreStyleGlobs(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    bool
	}{
		// Bare name matches a path segment at any depth, and a directory
		// match ignores everything below it.
		{"personal-*", "apps/personal-shop/manifest.yaml", true},
		{"personal-*", "clusters/prod/apps/personal-lab/kustomization.yaml", true},
		{"personal-*", "apps/business/main.go", false},
		{"*.log", "deep/nested/build.log", true},
		{"*.log", "deep/nested/build.log.bak", false},

		// A slash anchors at the repository root.
		{"apps/sandbox/**", "apps/sandbox/manifest.yaml", true},
		{"apps/sandbox/**", "apps/sandbox/a/b/c.yaml", true},
		{"apps/sandbox/**", "other/apps/sandbox/manifest.yaml", false},
		{"/vendor", "vendor/modules.txt", true},
		{"/vendor", "pkg/vendor/modules.txt", false},

		// A trailing slash names a directory.
		{"generated/", "generated/api.pb.go", true},
		{"generated/", "deep/generated/api.pb.go", true},

		// ** crosses separators; * and ? do not.
		{"a/**/b", "a/b", true},
		{"a/**/b", "a/x/y/b", true},
		{"a/*/b", "a/x/b", true},
		{"a/*/b", "a/x/y/b", false},
		{"src/file?.go", "src/file1.go", true},
		{"src/file?.go", "src/file11.go", false},
		{"src/[ab].go", "src/a.go", true},
		{"src/[!a].go", "src/b.go", true},
		{"src/[!a].go", "src/a.go", false},

		// Normalized input forms.
		{"apps/sandbox/**", "./apps/sandbox/x.yaml", true},
		{"apps/sandbox/**", "/apps/sandbox/x.yaml", true},
		{"apps/sandbox/**", `apps\sandbox\x.yaml`, true},
		{"café/**", "café/naïve.yaml", true},
		{"apps/*.yaml", "apps/café.yaml", true},
	}
	for _, tc := range cases {
		m := mustCompile(t, tc.pattern)
		if got := m.Match(tc.path); got != tc.want {
			t.Errorf("Match(%q, %q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}

func TestProtectedPathsAreNeverIgnored(t *testing.T) {
	// Even a pattern that would match these cannot ignore them: compile
	// rejects the broad shapes, and runtime Match refuses per-path.
	m := &Matcher{rules: []rule{{pattern: "hand-built", re: mustRegexp(t, `.*`)}}}
	for _, p := range []string{
		".github/workflows/ci.yml",
		".github/CODEOWNERS",
		".github",
		"README.md",
		"LICENSE",
		"SECURITY.md",
		"CODEOWNERS",
		".gitignore",
	} {
		if m.Match(p) {
			t.Errorf("protected path %q was ignored", p)
		}
	}
	if !Protected(".github/workflows/release.yaml") {
		t.Error("Protected(.github/**) = false")
	}
	if Protected("apps/personal-shop/manifest.yaml") {
		t.Error("Protected() called an ordinary path protected")
	}
	// Root metadata is protected only at the root; a same-named file in a
	// subdirectory is ordinary content and remains ignorable.
	if Protected("docs/README.md") {
		t.Error("Protected(docs/README.md) = true; only the root file is metadata")
	}
}

func TestCompileRejectsInvalidAndOverbroad(t *testing.T) {
	cases := []struct {
		pattern string
		want    string
	}{
		{"", "must not be empty"},
		{"   ", "must not be empty"},
		{"**", "too broad"},
		{"*", "too broad"},
		{"/", "too broad"},
		{".", "too broad"},
		{"**/*", "too broad"},
		{"*/*", "too broad"},
		{"/*", "too broad"},
		{"!apps/sandbox/**", "negation is not supported"},
		{"../outside/**", "escape the repository root"},
		{"a//b", "empty path segment"},
		{".github/**", "protected path"},
		{".github/workflows/*.yml", "protected path"},
		{"*.md", "protected path"}, // would match README.md / SECURITY.md
		{"README.md", "protected path"},
	}
	for _, tc := range cases {
		_, err := Compile([]string{tc.pattern})
		if err == nil {
			t.Errorf("Compile(%q) succeeded, want an error", tc.pattern)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Compile(%q) error = %q, want it to mention %q", tc.pattern, err, tc.want)
		}
	}
}

func TestFilterPreservesOrderAndReturnsOnlyInScope(t *testing.T) {
	m := mustCompile(t, "apps/sandbox/**", "personal-*")
	in := []string{
		"apps/business/main.go",
		"apps/sandbox/manifest.yaml",
		"clusters/prod/personal-lab/app.yaml",
		".github/workflows/ci.yml",
		"docs/guide.md",
	}
	got := m.Filter(in)
	want := []string{"apps/business/main.go", ".github/workflows/ci.yml", "docs/guide.md"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Filter = %v, want %v", got, want)
	}
	ignored := m.Ignored(in)
	wantIgnored := []string{"apps/sandbox/manifest.yaml", "clusters/prod/personal-lab/app.yaml"}
	if strings.Join(ignored, ",") != strings.Join(wantIgnored, ",") {
		t.Fatalf("Ignored = %v, want %v", ignored, wantIgnored)
	}
}

func TestPatternsRoundTrip(t *testing.T) {
	m := mustCompile(t, "apps/sandbox/**", "personal-*")
	got := m.Patterns()
	if strings.Join(got, ",") != "apps/sandbox/**,personal-*" {
		t.Fatalf("Patterns = %v", got)
	}
}
