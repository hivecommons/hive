package upstreamwatch

import (
	"slices"
	"strings"
	"testing"
)

func TestIsFixTitle(t *testing.T) {
	cases := map[string]bool{
		"🐛 fix: crash on empty input":    true,
		"🐛 bug: crash":                   true,
		":bug: crash":                    true,
		"fix: crash":                     true,
		"fix(api)!: crash":               true,
		"Hotfix: crash":                  true,
		"[core] 🐛 fix: crash":            true,
		"✨ fix: crash":                   true,
		"✨ feature: add thing":           false,
		"🌱 chore: bump":                  false,
		"fixup the thing":                false,
		"docs: fix typo":                 false,
		"refactor(fix): rename the file": false,
	}
	for title, want := range cases {
		if got := isFixTitle(title); got != want {
			t.Errorf("isFixTitle(%q) = %v, want %v", title, got, want)
		}
	}
}

func TestLinkedIssue(t *testing.T) {
	cases := []struct {
		body string
		want int
	}{
		{"Fixes #12", 12},
		{"This closes: #4 for good", 4},
		{"Resolved me/widgets#5", 5},
		{"Fixes other/widgets#9", 0},
		{"Fixes other/widgets#9 and closes #3", 3},
		{"Refs #3", 0},
		{"", 0},
	}
	for _, tc := range cases {
		if got := linkedIssue(tc.body, "me/widgets"); got != tc.want {
			t.Errorf("linkedIssue(%q) = %d, want %d", tc.body, got, tc.want)
		}
	}
}

func TestIsCodePath(t *testing.T) {
	cases := map[string]bool{
		"pkg/a.go":                 true,
		"src/lib/util.ts":          true,
		"Makefile":                 true,
		"README.md":                false,
		"pkg/README":               false,
		"docs/setup.txt":           false,
		"CHANGELOG":                false,
		"changelog.d/added-1.md":   false,
		"pkg/a_test.go":            false,
		"web/app.spec.ts":          false,
		"tests/fixture.json":       false,
		"pkg/testdata/in.txt":      false,
		"lib/test_util.py":         false,
		".github/workflows/ci.yml": false,
		".claude/sessions/x.md":    false,
		".gitlab-ci.yml":           false,
		"Jenkinsfile":              false,
	}
	for p, want := range cases {
		if got := isCodePath(p); got != want {
			t.Errorf("isCodePath(%q) = %v, want %v", p, got, want)
		}
	}
}

func mustHunks(t *testing.T, patch ...string) []hunk {
	t.Helper()
	h, err := parseHunks(strings.Join(patch, "\n"))
	if err != nil {
		t.Fatalf("parseHunks: %v", err)
	}
	return h
}

func TestApplyHunks(t *testing.T) {
	change := []string{
		"@@ -2,3 +2,3 @@ func x",
		" b",
		"-c",
		"+C",
		" d",
	}
	cases := []struct {
		name    string
		src     []string
		reverse bool
		want    []string
		bad     int
	}{
		{name: "in place", src: []string{"a", "b", "c", "d", "e"}, want: []string{"a", "b", "C", "d", "e"}},
		{name: "offset by added lines", src: []string{"x", "y", "a", "b", "c", "d"}, want: []string{"x", "y", "a", "b", "C", "d"}},
		{name: "context differs", src: []string{"a", "b", "c", "D", "e"}, bad: 1},
		{name: "whitespace is not ignored", src: []string{"a", "b ", "c", "d"}, bad: 1},
		{name: "reverse finds the change", src: []string{"a", "b", "C", "d"}, reverse: true, want: []string{"a", "b", "c", "d"}},
		{name: "reverse of unchanged fails", src: []string{"a", "b", "c", "d"}, reverse: true, bad: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hunks := mustHunks(t, change...)
			if tc.reverse {
				hunks[0] = hunks[0].reversed()
			}
			got, bad := applyHunks(tc.src, hunks)
			if bad != tc.bad || (tc.bad == 0 && !slices.Equal(got, tc.want)) {
				t.Errorf("applyHunks = %q, bad hunk %d; want %q, bad hunk %d", got, bad, tc.want, tc.bad)
			}
		})
	}
}

// A hunk at the start of the file must match there, and one without
// trailing context must match at the end, as git apply requires.
func TestApplyHunksAnchors(t *testing.T) {
	head := mustHunks(t, "@@ -1,2 +1,2 @@", "-a", "+A", " b")
	if _, bad := applyHunks([]string{"x", "a", "b"}, head); bad != 1 {
		t.Error("start-of-file hunk matched away from the start")
	}
	if got, bad := applyHunks([]string{"a", "b", "c"}, head); bad != 0 || !slices.Equal(got, []string{"A", "b", "c"}) {
		t.Errorf("start-of-file hunk = %q, %d", got, bad)
	}
	tail := mustHunks(t, "@@ -2,2 +2,3 @@", " b", " c", "+d")
	if _, bad := applyHunks([]string{"a", "b", "c", "z"}, tail); bad != 1 {
		t.Error("end-of-file hunk matched before the end")
	}
	if got, bad := applyHunks([]string{"a", "b", "c"}, tail); bad != 0 || !slices.Equal(got, []string{"a", "b", "c", "d"}) {
		t.Errorf("end-of-file hunk = %q, %d", got, bad)
	}
}

func TestParseHunksRejectsMalformed(t *testing.T) {
	for _, patch := range []string{
		"@@ -1,3 +1,3 @@\n a\n-b\n+B",
		"@@ -1 +1 @@\n-a\n-b\n+c",
		"@@ -1 +1 @@\n*a",
	} {
		if _, err := parseHunks(patch); err == nil {
			t.Errorf("parseHunks(%q) accepted a malformed patch", patch)
		}
	}
	h, err := parseHunks("@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n\\ No newline at end of file")
	if err != nil || len(h) != 1 || len(h[0].lines) != 2 {
		t.Errorf("no-newline markers: %+v, %v", h, err)
	}
}

func TestCheckFileStatuses(t *testing.T) {
	upstream := map[string]string{"a.go": "one\ntwo\n", "old.go": "x\n"}
	read := func(p string) (upstreamFile, error) {
		c, ok := upstream[p]
		return upstreamFile{content: c, exists: ok}, nil
	}
	cases := []struct {
		name             string
		file             ChangedFile
		forward, reverse bool
		why              string
	}{
		{name: "added, absent upstream", file: ChangedFile{Path: "new.go", Status: "added", Patch: "@@ -0,0 +1 @@\n+n"}, forward: true},
		{name: "added, upstream has the same file", file: ChangedFile{Path: "a.go", Status: "added", Patch: "@@ -0,0 +1,2 @@\n+one\n+two"}, reverse: true, why: "already exists upstream"},
		{name: "added, upstream has another file", file: ChangedFile{Path: "a.go", Status: "added", Patch: "@@ -0,0 +1 @@\n+other"}, why: "already exists upstream"},
		{name: "removed, same upstream", file: ChangedFile{Path: "a.go", Status: "removed", Patch: "@@ -1,2 +0,0 @@\n-one\n-two"}, forward: true},
		{name: "removed, gone upstream", file: ChangedFile{Path: "gone.go", Status: "removed", Patch: "@@ -1 +0,0 @@\n-g"}, reverse: true, why: "does not exist upstream"},
		{name: "removed, upstream differs", file: ChangedFile{Path: "a.go", Status: "removed", Patch: "@@ -1 +0,0 @@\n-one"}, why: "differs"},
		{name: "renamed without changes", file: ChangedFile{Path: "new.go", PreviousPath: "old.go", Status: "renamed"}, forward: true},
		{name: "renamed, upstream already renamed", file: ChangedFile{Path: "a.go", PreviousPath: "gone.go", Status: "renamed"}, reverse: true, why: "already exists upstream"},
		{name: "binary modification", file: ChangedFile{Path: "a.go", Status: "modified", Changes: 0}, why: "no textual diff"},
		{name: "unknown status", file: ChangedFile{Path: "a.go", Status: "copied", Patch: "@@ -0,0 +1 @@\n+n"}, why: `file status "copied"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := checkFile(tc.file, read)
			if err != nil {
				t.Fatalf("checkFile: %v", err)
			}
			if v.forward != tc.forward || v.reverse != tc.reverse || !strings.Contains(v.why, tc.why) {
				t.Errorf("verdict = %+v, want forward %v reverse %v why containing %q", v, tc.forward, tc.reverse, tc.why)
			}
		})
	}
}
