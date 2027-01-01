package testutil

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// The package-shape admission ratchet (hivecommons/hive#29366).
//
// pkg/dashboard (#28368) and pkg/github (#29107) each got a shape admission
// test only after an architect finding traced their growth by hand, so every
// other package could grow without bound, CI-green, until someone filed the
// next finding. This test closes that gap once for the whole root module: it
// walks every package directory under src/ and gates every package above a
// floor, so a package gets the ratchet the moment it crosses the floor rather
// than after a finding.
//
// A package is gated when it has more than shapeFloor non-test .go files in
// its root, when any named type in its root has more than shapeFloor methods,
// or when it already carries entries under testdata/shape_admission.d. For a
// gated package the test counts:
//
//   - root-files: non-test .go files directly in the package root;
//   - <Type>.methods: methods with a <Type> receiver (pointer or value,
//     generic or not) in those files, for every type above the floor or
//     named in an entry;
//   - <Type>.fields: fields on that type when it is a struct (each name in
//     `a, b int` counts, an embedded field counts once).
//
// The admitted shape is the sum of the package's own entry files under
// testdata/shape_admission.d — there are no baseline constants at all, so a
// growing PR never edits a shared line: it adds one file next to the code it
// grows, and two growing PRs both count once both merge. The first entry of
// every package is its baseline, pinned by this PR as
// <issue>-baseline.txt. A package that crosses the floor with no entries
// fails with the exact baseline file to add, which is the review-visible
// moment the package's shape is admitted.
//
// Shrinking always passes (and is logged); subpackages are separate packages
// and are measured on their own, so moving code out always improves the
// numbers. pkg/dashboard and pkg/github keep their own admission tests, whose
// entry format counts other things (Set* methods only, a fixed Server or
// Client type), so this walker skips them. The nested Crux module (src/crux,
// absent on v7) is out of scope, as are testdata, vendor and dot-directories
// and files that do not parse.

// shapeFloor is the size above which a package or a type is gated.
const shapeFloor = 50

// shapeEntriesDir holds a package's admitted shape, relative to the package.
const shapeEntriesDir = "testdata/shape_admission.d"

// shapeOwnRatchet lists packages, relative to src/, whose own
// shape_admission_test.go already gates them with a different entry format.
var shapeOwnRatchet = map[string]bool{
	"pkg/dashboard": true,
	"pkg/github":    true,
}

var (
	shapeEntryName = regexp.MustCompile(`^[0-9]+-[a-z0-9]+(-[a-z0-9]+)*\.txt$`)
	shapeEntryLine = regexp.MustCompile(`^(root-files|[A-Za-z_][A-Za-z0-9_]*\.(?:methods|fields)) ([+-][1-9][0-9]*)$`)
)

// typeShape is what the walker counts for one named type.
type typeShape struct {
	methods  int
	fields   int
	isStruct bool
}

// pkgShape is what the walker counts for one package root.
type pkgShape struct {
	rootFiles int
	types     map[string]typeShape
}

// shapeAdmission is the sum of a package's entries: "root-files" and
// "<Type>.methods" / "<Type>.fields" keys to their admitted counts.
type shapeAdmission map[string]int

func TestPackageShapeAdmission(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("src/go.mod not found from %s: %v", root, err)
	}
	gated := 0
	err := filepath.WalkDir(root, ratchetWalk(root, func(p string, d fs.DirEntry, _ error) error {
		if !d.IsDir() {
			return nil
		}
		if p != root && skipShapeDir(p, d.Name()) {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if shapeOwnRatchet[rel] {
			return nil
		}
		shape, err := measurePackageShape(p)
		if err != nil {
			return err
		}
		admitted, has, err := readShapeAdmission(os.DirFS(p), shapeEntriesDir)
		if err != nil {
			t.Errorf("src/%s/%s/%v\n\n%s", rel, shapeEntriesDir, err, shapeEntryHelp(rel))
			return nil
		}
		problems, shrank, isGated := checkPackageShape(shape, admitted, has)
		if isGated {
			gated++
		}
		for _, problem := range problems {
			t.Errorf("src/%s: %s\n\n%s\n\nRefs hivecommons/hive#29366.", rel, problem, shapeEntryHelp(rel))
		}
		if len(shrank) > 0 {
			t.Logf("src/%s shrank below its admitted shape (%s): add an entry with negative counts to src/%s/%s so the ratchet only tightens.",
				rel, strings.Join(shrank, ", "), rel, shapeEntriesDir)
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	// The module holds two dozen packages above the floor; finding none
	// means the walk silently saw nothing.
	if gated == 0 {
		t.Fatal("no package was gated: the walk did not see the source tree")
	}
}

// skipShapeDir reports whether a directory below src/ is outside the walk.
func skipShapeDir(p, name string) bool {
	switch {
	case strings.HasPrefix(name, "_"), name == "testdata", name == "vendor", name == "node_modules":
		return true
	}
	// A nested module (src/crux) is its own module and out of scope.
	_, err := os.Stat(filepath.Join(p, "go.mod"))
	return err == nil
}

// measurePackageShape counts the non-test .go files directly in dir and the
// methods and struct fields of the named types declared in them.
func measurePackageShape(dir string) (pkgShape, error) {
	shape := pkgShape{types: map[string]typeShape{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return shape, err
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, e.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			// A file that does not parse is in no build, so it is in no
			// package's shape either (the wire-contract ratchet's rule).
			continue
		}
		shape.rootFiles++
		for _, decl := range f.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				if decl.Tok != token.TYPE {
					continue
				}
				for _, spec := range decl.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok {
						continue
					}
					ty := shape.types[ts.Name.Name]
					ty.isStruct = true
					for _, fld := range st.Fields.List {
						if len(fld.Names) == 0 {
							ty.fields++ // embedded field
						} else {
							ty.fields += len(fld.Names)
						}
					}
					shape.types[ts.Name.Name] = ty
				}
			case *ast.FuncDecl:
				if decl.Recv == nil || len(decl.Recv.List) != 1 {
					continue
				}
				if name := shapeReceiverType(decl.Recv.List[0].Type); name != "" {
					ty := shape.types[name]
					ty.methods++
					shape.types[name] = ty
				}
			}
		}
	}
	return shape, nil
}

// shapeReceiverType returns a receiver's base type name for `T`, `*T`,
// `T[K]` and `*T[K, V]`.
func shapeReceiverType(expr ast.Expr) string {
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	switch e := expr.(type) {
	case *ast.IndexExpr:
		expr = e.X
	case *ast.IndexListExpr:
		expr = e.X
	}
	if id, ok := expr.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// readShapeAdmission adds up every entry in dir. A missing directory means
// the package has no admitted shape yet (has is false).
func readShapeAdmission(fsys fs.FS, dir string) (admitted shapeAdmission, has bool, err error) {
	admitted = shapeAdmission{}
	entries, err := fs.ReadDir(fsys, dir)
	if errors.Is(err, fs.ErrNotExist) {
		return admitted, false, nil
	}
	if err != nil {
		return admitted, false, err
	}
	for _, e := range entries {
		if e.IsDir() || !shapeEntryName.MatchString(e.Name()) {
			return admitted, false, fmt.Errorf("%s: name must be <issue-or-pr>-<slug>.txt", e.Name())
		}
		data, err := fs.ReadFile(fsys, path.Join(dir, e.Name()))
		if err != nil {
			return admitted, false, err
		}
		counts, err := parseShapeEntry(string(data))
		if err != nil {
			return admitted, false, fmt.Errorf("%s: %w", e.Name(), err)
		}
		for k, n := range counts {
			admitted[k] += n
		}
		has = true
	}
	return admitted, has, nil
}

// parseShapeEntry reads one entry: count lines first, then the reason.
func parseShapeEntry(text string) (map[string]int, error) {
	counts := map[string]int{}
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for len(lines) > 0 {
		m := shapeEntryLine.FindStringSubmatch(strings.TrimSpace(lines[0]))
		if m == nil {
			break
		}
		if _, dup := counts[m[1]]; dup {
			return nil, fmt.Errorf("%s is listed twice", m[1])
		}
		n, err := strconv.Atoi(m[2])
		if err != nil {
			return nil, err
		}
		counts[m[1]] = n
		lines = lines[1:]
	}
	// Everything from the first non-count line on is the reason, so a count
	// line there means the entry is malformed: reject it rather than let a
	// count hide inside the reason.
	for _, line := range lines {
		if shapeEntryLine.MatchString(strings.TrimSpace(line)) {
			return nil, errors.New("all counts must come before the reason")
		}
	}
	if len(counts) == 0 {
		return nil, errors.New(`the first line must be a count, such as "root-files +1" or "HubServer.methods +1"`)
	}
	if strings.TrimSpace(strings.Join(lines, "\n")) == "" {
		return nil, errors.New("the reason after the counts is missing")
	}
	return counts, nil
}

// checkPackageShape compares one package's measured shape to its admitted
// one. It returns one problem per count that grew, the counts that shrank,
// and whether the package is gated at all.
func checkPackageShape(shape pkgShape, admitted shapeAdmission, has bool) (problems, shrank []string, gated bool) {
	tracked := map[string]bool{}
	for name, ty := range shape.types {
		if ty.methods > shapeFloor {
			tracked[name] = true
		}
	}
	for key := range admitted {
		if name, _, ok := strings.Cut(key, "."); ok {
			tracked[name] = true
		}
	}
	gated = has || shape.rootFiles > shapeFloor || len(tracked) > 0
	if !gated {
		return nil, nil, false
	}

	measured := map[string]int{"root-files": shape.rootFiles}
	for name := range tracked {
		ty := shape.types[name]
		measured[name+".methods"] = ty.methods
		if ty.isStruct {
			measured[name+".fields"] = ty.fields
		}
	}
	for key := range admitted {
		if _, ok := measured[key]; !ok {
			measured[key] = 0 // the type is gone or is no longer a struct
		}
	}
	keys := make([]string, 0, len(measured))
	for key := range measured {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	if !has {
		var baseline strings.Builder
		for _, key := range keys {
			fmt.Fprintf(&baseline, "%s +%d\n", key, measured[key])
		}
		return []string{fmt.Sprintf(
			"the package crossed the shape floor (more than %d root files, or a type with more than %d methods) "+
				"and has no admitted shape. Prefer splitting new work into a subpackage; if this shape is "+
				"intentional, admit it by adding %s/<issue-or-pr>-baseline.txt with these counts and then the reason:\n\n%s",
			shapeFloor, shapeFloor, shapeEntriesDir, baseline.String())}, nil, true
	}

	for _, key := range keys {
		got, want := measured[key], admitted[key]
		switch {
		case got > want:
			problems = append(problems, fmt.Sprintf("%s grew to %d (admitted %d). %s",
				key, got, want, shapeGrowthAdvice(key)))
		case got < want:
			shrank = append(shrank, fmt.Sprintf("%s %d/%d", key, got, want))
		}
	}
	return problems, shrank, true
}

// shapeGrowthAdvice says where the growth belongs instead.
func shapeGrowthAdvice(key string) string {
	if key == "root-files" {
		return "Place the new feature in a subpackage instead of another file in the package root."
	}
	name, count, _ := strings.Cut(key, ".")
	return fmt.Sprintf("New behaviour belongs in a subpackage reached from %s through a small interface, "+
		"not more %s on the everything-type.", name, count)
}

// shapeEntryHelp is the help every failure prints.
func shapeEntryHelp(rel string) string {
	return `If the growth is intentional and reviewed, add src/` + rel + `/` + shapeEntriesDir +
		`/<issue-or-pr>-<slug>.txt with one line per count that grows and then the reason, for example:

root-files +1
HubServer.methods +2
Why this belongs in the package root and not in a subpackage.

The counts are root-files, <Type>.methods and <Type>.fields. Never edit another PR's entry.`
}

func TestPackageShapeWalkerCounts(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("srv.go", "package x\n"+
		"type Big struct {\n"+
		"	A, B string\n"+ // 2 fields
		"	*C\n"+ // embedded, 1 field
		"}\n"+
		"type Gen[K comparable, V any] struct{ m map[K]V }\n"+
		"type Named int\n"+
		"func (b *Big) Foo() {}\n"+
		"func (b Big) Bar() {}\n"+
		"func (g *Gen[K, V]) Get() {}\n"+
		"func (n Named) String() string { return \"\" }\n"+
		"func free() {}\n")
	write("extra.go", "package x\nfunc (b *Big) Qux() {}\n")
	write("srv_test.go", "package x\nfunc (b *Big) InTest() {}\ntype Big struct{ Z int }\n")
	write("sub/inner.go", "package sub\nfunc (b *Big) InSub() {}\n")
	write("notes.txt", "not go\n")

	shape, err := measurePackageShape(root)
	if err != nil {
		t.Fatal(err)
	}
	if shape.rootFiles != 2 {
		t.Errorf("rootFiles = %d, want 2 (non-test .go files in the root only)", shape.rootFiles)
	}
	want := map[string]typeShape{
		"Big":   {methods: 3, fields: 3, isStruct: true},
		"Gen":   {methods: 1, fields: 1, isStruct: true},
		"Named": {methods: 1},
	}
	for name, w := range want {
		if got := shape.types[name]; got != w {
			t.Errorf("%s = %+v, want %+v", name, got, w)
		}
	}
	if len(shape.types) != len(want) {
		t.Errorf("types = %v, want only %v", shape.types, want)
	}
}

func TestPackageShapeCheck(t *testing.T) {
	big := typeShape{methods: shapeFloor + 1, fields: 10, isStruct: true}
	small := typeShape{methods: 3, fields: 2, isStruct: true}
	admitted := shapeAdmission{"root-files": 60, "Big.methods": shapeFloor + 1, "Big.fields": 10}

	// Under the floor with no entries: not gated.
	if p, _, g := checkPackageShape(pkgShape{rootFiles: shapeFloor, types: map[string]typeShape{"S": small}}, shapeAdmission{}, false); g || p != nil {
		t.Errorf("small package: gated=%v problems=%v, want ungated", g, p)
	}
	// Over the floor with no entries: fails with the baseline to add.
	p, _, g := checkPackageShape(pkgShape{rootFiles: 3, types: map[string]typeShape{"Big": big}}, shapeAdmission{}, false)
	if !g || len(p) != 1 || !strings.Contains(p[0], "Big.fields +10\nBig.methods +51\nroot-files +3\n") {
		t.Errorf("unadmitted big type: gated=%v problems=%q, want the baseline counts", g, p)
	}
	// At the admitted shape: passes.
	if p, s, _ := checkPackageShape(pkgShape{rootFiles: 60, types: map[string]typeShape{"Big": big, "S": small}}, admitted, true); p != nil || s != nil {
		t.Errorf("admitted shape: problems=%v shrank=%v, want none", p, s)
	}
	// Growth in each count fails once per count.
	grown := big
	grown.methods++
	grown.fields++
	if p, _, _ := checkPackageShape(pkgShape{rootFiles: 61, types: map[string]typeShape{"Big": grown}}, admitted, true); len(p) != 3 {
		t.Errorf("grown shape: problems=%q, want 3", p)
	}
	// A second type crossing the floor in an admitted package fails.
	if p, _, _ := checkPackageShape(pkgShape{rootFiles: 60, types: map[string]typeShape{"Big": big, "Other": big}}, admitted, true); len(p) != 2 {
		t.Errorf("new big type: problems=%q, want Other.methods and Other.fields", p)
	}
	// Shrinking, including a tracked type that dropped under the floor or
	// vanished, passes and is reported.
	if p, s, _ := checkPackageShape(pkgShape{rootFiles: 59, types: map[string]typeShape{"Big": small}}, admitted, true); p != nil || len(s) != 3 {
		t.Errorf("shrunk shape: problems=%v shrank=%v, want none and 3", p, s)
	}
	if p, s, _ := checkPackageShape(pkgShape{rootFiles: 60, types: map[string]typeShape{}}, admitted, true); p != nil || len(s) != 2 {
		t.Errorf("vanished type: problems=%v shrank=%v, want none and 2", p, s)
	}
}

func TestPackageShapeEntriesAddUp(t *testing.T) {
	got, has, err := readShapeAdmission(fstest.MapFS{
		"d/29366-baseline.txt": {Data: []byte("root-files +271\nHubServer.methods +799\nHubServer.fields +159\nBaseline.\n")},
		"d/2-grow.txt":         {Data: []byte("HubServer.methods +2\nroot-files +1\n\nReason,\non two lines.\n")},
		"d/3-shrink.txt":       {Data: []byte("root-files -3\nMoved to a subpackage.\n")},
	}, "d")
	if err != nil || !has {
		t.Fatalf("has=%v err=%v", has, err)
	}
	want := shapeAdmission{"root-files": 269, "HubServer.methods": 801, "HubServer.fields": 159}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("admitted = %v, want %v", got, want)
	}
	got, has, err = readShapeAdmission(fstest.MapFS{}, "d")
	if err != nil || has || len(got) != 0 {
		t.Errorf("missing directory = %v, %v, %v; want no admitted shape", got, has, err)
	}
}

func TestPackageShapeRejectsMalformedEntries(t *testing.T) {
	const valid = "root-files +1\nReason.\n"
	for _, tc := range []struct{ desc, name, body string }{
		{"name without a number", "slug.txt", valid},
		{"wrong extension", "1-slug.md", valid},
		{"no counts", "1-slug.txt", "Reason only.\n"},
		{"unknown count", "1-slug.txt", "Server.handlers +1\nReason.\n"},
		{"count without a type", "1-slug.txt", "methods +1\nReason.\n"},
		{"unsigned count", "1-slug.txt", "root-files 1\nReason.\n"},
		{"zero count", "1-slug.txt", "root-files +0\nReason.\n"},
		{"count listed twice", "1-slug.txt", "root-files +1\nroot-files +1\nReason.\n"},
		{"count after the reason", "1-slug.txt", "root-files +1\nReason.\nT.fields +1\n"},
		{"no reason", "1-slug.txt", "root-files +1\n"},
		{"empty", "1-slug.txt", ""},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			if _, _, err := readShapeAdmission(fstest.MapFS{"d/" + tc.name: {Data: []byte(tc.body)}}, "d"); err == nil {
				t.Errorf("%s %q was accepted", tc.name, tc.body)
			}
		})
	}
}
