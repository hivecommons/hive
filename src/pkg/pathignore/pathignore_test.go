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

func TestSortedReturnsSortedPatterns(t *testing.T) {
	patterns := []string{"zebra/**", "alpha/*", "middle/**"}
	got := Sorted(patterns)
	want := []string{"alpha/*", "middle/**", "zebra/**"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Sorted = %v, want %v", got, want)
	}
	// Input is not modified
	if strings.Join(patterns, ",") != "zebra/**,alpha/*,middle/**" {
		t.Fatalf("input was modified: %v", patterns)
	}
}

func TestNormalizePathEdgeCases(t *testing.T) {
	// Empty string and whitespace-only return empty
	if normalizePath("") != "" {
		t.Errorf("normalizePath('') = %q, want empty", normalizePath(""))
	}
	if normalizePath("   ") != "" {
		t.Errorf("normalizePath('   ') = %q, want empty", normalizePath("   "))
	}
	// Path with .. segment returns empty
	if normalizePath("a/../b") != "" {
		t.Errorf("normalizePath('a/../b') = %q, want empty", normalizePath("a/../b"))
	}
	if normalizePath("../outside") != "" {
		t.Errorf("normalizePath('../outside') = %q, want empty", normalizePath("../outside"))
	}
	// Normal paths are preserved (with normalization)
	if normalizePath("/a/b") != "a/b" {
		t.Errorf("normalizePath('/a/b') = %q, want 'a/b'", normalizePath("/a/b"))
	}
	if normalizePath("./a/b") != "a/b" {
		t.Errorf("normalizePath('./a/b') = %q, want 'a/b'", normalizePath("./a/b"))
	}
	if normalizePath(`a\b`) != "a/b" {
		t.Errorf("normalizePath('a\\b') = %q, want 'a/b'", normalizePath(`a\b`))
	}
}

func TestProtectedEdgeCases(t *testing.T) {
	// Empty path is protected
	if !Protected("") {
		t.Error("Protected('') = false, want true")
	}
	// Path without slash that is not in protectedRootNames is not protected
	if Protected("random-file.txt") {
		t.Error("Protected('random-file.txt') = true, want false")
	}
	// .git directory is protected
	if !Protected(".git/config") {
		t.Error("Protected('.git/config') = false, want true")
	}
	if !Protected(".git") {
		t.Error("Protected('.git') = false, want true")
	}
	// Root metadata files are protected (case insensitive)
	for _, name := range []string{"readme.md", "README.MD", "License", "CODEOWNERS", "Contributing.md"} {
		if !Protected(name) {
			t.Errorf("Protected(%q) = false, want true", name)
		}
	}
	// Same names in subdirectories are not protected
	for _, name := range []string{"docs/readme.md", "src/LICENSE", "build/CODEOWNERS"} {
		if Protected(name) {
			t.Errorf("Protected(%q) = true, want false", name)
		}
	}
}

func TestAllWildcardSegmentsEdgeCases(t *testing.T) {
	// Empty string: strings.Split("", "/") returns [""] which is not * or **
	if allWildcardSegments("") {
		t.Error("allWildcardSegments('') = true, want false")
	}
	// Single star
	if !allWildcardSegments("*") {
		t.Error("allWildcardSegments('*') = false, want true")
	}
	// Double star
	if !allWildcardSegments("**") {
		t.Error("allWildcardSegments('**') = false, want true")
	}
	// Mixed segments returns false
	if allWildcardSegments("*/foo") {
		t.Error("allWildcardSegments('*/foo') = true, want false")
	}
	if allWildcardSegments("foo/**") {
		t.Error("allWildcardSegments('foo/**') = true, want false")
	}
	// Multiple wildcard segments
	if !allWildcardSegments("*/*") {
		t.Error("allWildcardSegments('*/*') = false, want true")
	}
	if !allWildcardSegments("**/**") {
		t.Error("allWildcardSegments('**/**') = false, want true")
	}
}

func TestCompileRejectsControlCharacters(t *testing.T) {
	// Patterns with control characters in the MIDDLE (not trimmed by TrimSpace)
	// are rejected. Leading/trailing whitespace is trimmed first.
	for _, pat := range []string{"app\x00s", "app\ns", "app\rs"} {
		_, err := Compile([]string{pat})
		if err == nil {
			t.Errorf("Compile(%q) succeeded, want error", pat)
		}
		if !strings.Contains(err.Error(), "single path pattern") {
			t.Errorf("Compile(%q) error = %q, want 'single path pattern'", pat, err)
		}
	}
	// Leading/trailing control chars are trimmed and accepted
	m := mustCompile(t, "  apps/sandbox/**  ")
	if !m.Match("apps/sandbox/x.yaml") {
		t.Error("leading/trailing whitespace should be trimmed")
	}
}

func TestCompileRejectsRegexpCompileError(t *testing.T) {
	// globToRegexp passes a class the regex parser rejects through verbatim, so a
	// reversed range survives every earlier guard in compileOne and must be
	// rejected by regexp.Compile, wrapped as an "invalid pattern" error.
	_, err := Compile([]string{"[z-a]"})
	if err == nil {
		t.Fatal("Compile([z-a]) succeeded, want an invalid-pattern error")
	}
	if !strings.Contains(err.Error(), "invalid pattern") {
		t.Errorf("Compile([z-a]) error = %q, want it to mention %q", err, "invalid pattern")
	}
}

func TestGlobToRegexpUnclosedClass(t *testing.T) {
	// Unclosed character class is treated as literal bracket (quoted)
	reStr, err := globToRegexp("src/[abc")
	if err != nil {
		t.Fatalf("globToRegexp('src/[abc') error: %v", err)
	}
	// The [ should be quoted as \[
	if !strings.Contains(reStr, `\[`) {
		t.Errorf("globToRegexp('src/[abc') = %q, expected quoted bracket", reStr)
	}
}

func TestMatchPatternNamesTheFirstMatchingEntry(t *testing.T) {
	m, err := Compile([]string{"apps/sandbox/**", "personal-*"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		path, pattern string
		ok            bool
	}{
		{"apps/sandbox/a.go", "apps/sandbox/**", true},
		{"clusters/personal-shop/m.yaml", "personal-*", true},
		{"apps/business/main.go", "", false},
		{".github/workflows/ci.yml", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := m.MatchPattern(tc.path)
		if got != tc.pattern || ok != tc.ok {
			t.Errorf("MatchPattern(%q) = %q, %v; want %q, %v", tc.path, got, ok, tc.pattern, tc.ok)
		}
		if m.Match(tc.path) != ok {
			t.Errorf("Match(%q) disagrees with MatchPattern", tc.path)
		}
	}
	var empty *Matcher
	if p, ok := empty.MatchPattern("apps/sandbox/a.go"); ok || p != "" {
		t.Fatalf("nil matcher matched %q", p)
	}
}

// A committed .hiveignore (#22189): comments and blank lines are skipped,
// an invalid line is reported and left out without dropping the others, and
// a duplicate is kept once.
func TestParseFile(t *testing.T) {
	content := "# out of scope for the hive\n\n  apps/sandbox/**  \r\n#personal-*\npersonal-*\n**\n!apps/keep/**\n.github/**\npersonal-*\n"
	patterns, invalid := ParseFile(content)
	if want := []string{"apps/sandbox/**", "personal-*"}; strings.Join(patterns, ",") != strings.Join(want, ",") {
		t.Fatalf("patterns = %q, want %q", patterns, want)
	}
	if len(invalid) != 3 {
		t.Fatalf("invalid = %+v, want 3 entries", invalid)
	}
	wantLines := []int{6, 7, 8}
	for i, inv := range invalid {
		if inv.Line != wantLines[i] || inv.Err == nil {
			t.Errorf("invalid[%d] = %+v, want line %d with an error", i, inv, wantLines[i])
		}
	}
}

func TestParseFileEmpty(t *testing.T) {
	for _, content := range []string{"", "\n\n", "# only a comment\n", "   \n# x\n"} {
		patterns, invalid := ParseFile(content)
		if patterns != nil || invalid != nil {
			t.Errorf("ParseFile(%q) = %q, %+v; want nothing", content, patterns, invalid)
		}
	}
}

// The committed .hiveignore can never ignore itself (#22189): a pattern
// naming it is refused at Compile, ParseFile drops it as invalid, and
// Protected reports it at the root.
func TestHiveignoreProtectsItself(t *testing.T) {
	for _, name := range []string{".hiveignore", ".HiveIgnore"} {
		if !Protected(name) {
			t.Errorf("Protected(%q) = false, want true", name)
		}
	}
	for _, pat := range []string{".hiveignore", ".hive*", "*ignore"} {
		if _, err := Compile([]string{pat}); err == nil {
			t.Errorf("Compile(%q) accepted a pattern matching .hiveignore", pat)
		}
	}
	patterns, invalid := ParseFile(".hiveignore\napps/sandbox/**\n")
	if len(patterns) != 1 || patterns[0] != "apps/sandbox/**" || len(invalid) != 1 || invalid[0].Line != 1 {
		t.Errorf("ParseFile = %q, %+v; want only apps/sandbox/** kept and line 1 invalid", patterns, invalid)
	}
}

func TestCharacterClassesNeverMatchSlash(t *testing.T) {
	// hivecommons/hive#29327: a caret-negated class and a positive class
	// naming "/" (directly or through a range) used to cross a directory
	// boundary; every class spelling must behave like "[!...]".
	for _, pat := range []string{
		"apps/a[^0-9]b.yaml",
		"apps/a[!0-9]b.yaml",
		"apps/a[x/]b.yaml",
		"apps/a[.-0]b.yaml",
		"apps/a[/]b.yaml",
	} {
		m := mustCompile(t, pat)
		if m.Match("apps/a/b.yaml") {
			t.Errorf("%q matched apps/a/b.yaml across a directory boundary", pat)
		}
	}
	cases := []struct {
		pat, path string
		want      bool
	}{
		{"apps/a[^0-9]b.yaml", "apps/axb.yaml", true},
		{"apps/a[^0-9]b.yaml", "apps/a5b.yaml", false},
		{"apps/a[x/]b.yaml", "apps/axb.yaml", true},
		{"apps/a[.-0]b.yaml", "apps/a.b.yaml", true},
		{"apps/a[.-0]b.yaml", "apps/a0b.yaml", true},
		// A backslash is a path separator in both patterns and paths, so
		// "[\]" is "[/]" and must not cross the boundary either.
		{`apps/a[\]b.yaml`, `apps/a\b.yaml`, false},
	}
	for _, c := range cases {
		if got := mustCompile(t, c.pat).Match(c.path); got != c.want {
			t.Errorf("Compile(%q).Match(%q) = %v, want %v", c.pat, c.path, got, c.want)
		}
	}
}

func TestTrailingDoubleStarConsumesBothStars(t *testing.T) {
	// hivecommons/hive#29327: "**" not followed by "/" must not translate
	// its second "*" again as "[^/]*".
	got, err := globToRegexp("apps/**")
	if err != nil {
		t.Fatalf("globToRegexp(apps/**) error: %v", err)
	}
	if got != "apps/.*" {
		t.Errorf("globToRegexp(apps/**) = %q, want %q", got, "apps/.*")
	}
}
