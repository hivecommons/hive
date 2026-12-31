package github

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// shapeGrowthDir holds the reviewed growth of the github package shape, one
// file per pull request, in the spirit of changelog.d/ and the dashboard's
// pkg/dashboard/shape_growth_test.go. Every growing PR used to edit the same
// constants and the same comment tail in shape_admission_test.go, so any two
// of them conflicted however unrelated they were. Two files never do, and
// because the entries are added up, two PRs that each grow a count by one are
// still both accounted for once both merge.
const shapeGrowthDir = "testdata/shape_admission.d"

// shapeGrowthFormat is the help every failure prints.
const shapeGrowthFormat = `add src/pkg/github/` + shapeGrowthDir + `/<issue-or-pr>-<slug>.txt with one line per count that grows and then the reason, for example:

set-methods +1
root-files +1
Why this belongs on Client or in the package root and not in a subpackage.

The counts are fields, set-methods and root-files. Do not edit the baseline constants.`

var (
	shapeGrowthName = regexp.MustCompile(`^[0-9]+-[a-z0-9]+(-[a-z0-9]+)*\.txt$`)
	shapeGrowthLine = regexp.MustCompile(`^(fields|set-methods|root-files) ([+-][1-9][0-9]*)$`)
)

// readShapeGrowth adds up every entry in dir. A missing directory is zero
// growth: git keeps no empty directory, so it exists only once an entry does.
func readShapeGrowth(fsys fs.FS, dir string) (clientShape, error) {
	var total clientShape
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return total, nil
	}
	if err != nil {
		return total, err
	}
	for _, e := range entries {
		if e.IsDir() || !shapeGrowthName.MatchString(e.Name()) {
			return total, fmt.Errorf("%s: name must be <issue-or-pr>-<slug>.txt", e.Name())
		}
		data, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return total, err
		}
		growth, err := parseShapeGrowth(string(data))
		if err != nil {
			return total, fmt.Errorf("%s: %w", e.Name(), err)
		}
		total.clientField += growth.clientField
		total.clientSetMeth += growth.clientSetMeth
		total.rootGoFiles += growth.rootGoFiles
	}
	return total, nil
}

// parseShapeGrowth reads one entry: count lines first, then the reason.
func parseShapeGrowth(text string) (clientShape, error) {
	var growth clientShape
	seen := map[string]bool{}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for len(lines) > 0 {
		m := shapeGrowthLine.FindStringSubmatch(strings.TrimSpace(lines[0]))
		if m == nil {
			break
		}
		if seen[m[1]] {
			return growth, fmt.Errorf("%s is listed twice", m[1])
		}
		seen[m[1]] = true
		n, err := strconv.Atoi(m[2])
		if err != nil {
			return growth, err
		}
		switch m[1] {
		case "fields":
			growth.clientField = n
		case "set-methods":
			growth.clientSetMeth = n
		case "root-files":
			growth.rootGoFiles = n
		}
		lines = lines[1:]
	}
	// Everything from the first non-count line on is the reason, so a count
	// line there means the entry is malformed: reject it rather than let a
	// count hide inside the reason.
	for _, line := range lines {
		if shapeGrowthLine.MatchString(strings.TrimSpace(line)) {
			return growth, errors.New("all counts must come before the reason")
		}
	}
	if len(seen) == 0 {
		return growth, errors.New("the first line must be a count, such as \"set-methods +1\"")
	}
	if strings.TrimSpace(strings.Join(lines, "\n")) == "" {
		return growth, errors.New("the reason after the counts is missing")
	}
	return growth, nil
}

// admittedGithubShape is the frozen baseline plus every reviewed entry.
func admittedGithubShape(t *testing.T, root string) clientShape {
	t.Helper()
	growth, err := readShapeGrowth(os.DirFS(root), shapeGrowthDir)
	if err != nil {
		t.Fatalf("%s/%v\n\n%s", shapeGrowthDir, err, shapeGrowthFormat)
	}
	return clientShape{
		clientField:   baselineClientFields + growth.clientField,
		clientSetMeth: baselineClientSetMethods + growth.clientSetMeth,
		rootGoFiles:   baselineRootGoFiles + growth.rootGoFiles,
	}
}

func TestGithubShapeGrowthEntriesAddUp(t *testing.T) {
	got, err := readShapeGrowth(fstest.MapFS{
		"d/1-one.txt":     {Data: []byte("set-methods +1\nroot-files +1\nReason one.\n")},
		"d/2-two.txt":     {Data: []byte("set-methods +2\nfields +1\n\nReason two,\non two lines.\n")},
		"d/3-shrinks.txt": {Data: []byte("root-files -3\nMoved to a subpackage.\n")},
	}, "d")
	if err != nil {
		t.Fatal(err)
	}
	if want := (clientShape{clientField: 1, clientSetMeth: 3, rootGoFiles: -2}); got != want {
		t.Errorf("growth = %+v, want %+v", got, want)
	}

	got, err = readShapeGrowth(fstest.MapFS{}, "d")
	if err != nil || got != (clientShape{}) {
		t.Errorf("missing directory = %+v, %v; want zero growth", got, err)
	}
}

func TestGithubShapeGrowthRejectsMalformedEntries(t *testing.T) {
	const valid = "set-methods +1\nReason.\n"
	for _, tc := range []struct{ desc, name, body string }{
		{"name without a number", "slug.txt", valid},
		{"wrong extension", "1-slug.md", valid},
		{"no counts", "1-slug.txt", "Reason only.\n"},
		{"unknown count", "1-slug.txt", "methods +1\nReason.\n"},
		{"unsigned count", "1-slug.txt", "set-methods 1\nReason.\n"},
		{"zero count", "1-slug.txt", "set-methods +0\nReason.\n"},
		{"count listed twice", "1-slug.txt", "set-methods +1\nset-methods +1\nReason.\n"},
		{"count after the reason", "1-slug.txt", "set-methods +1\nReason.\nfields +1\n"},
		{"no reason", "1-slug.txt", "set-methods +1\n"},
		{"empty", "1-slug.txt", ""},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			if _, err := readShapeGrowth(fstest.MapFS{"d/" + tc.name: {Data: []byte(tc.body)}}, "d"); err == nil {
				t.Errorf("%s %q was accepted", tc.name, tc.body)
			}
		})
	}
}
