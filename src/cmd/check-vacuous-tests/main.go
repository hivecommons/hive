// Command check-vacuous-tests is the ratchet gate for tests that assert
// nothing (hivecommons/hive#28798).
//
// A `func TestXxx(t *testing.T)` whose body (closures included) makes no
// t.Error*/t.Fatal*/t.Fail* call and passes no testing handle to any other
// call reports green whatever the code under test does. The gate flags every
// such function unless it is
//
//   - marked on purpose with a `// vacuous: <reason>` comment inside the
//     function (race-detector smoke tests, panic-contract tests), or
//   - listed in the baseline, which only ever shrinks: a new finding fails.
//
// Usage (from src/): go run ./cmd/check-vacuous-tests [-baseline file] [-write] [root]
//
// Baseline format: one "<path> <TestName>" per line, path relative to root,
// optionally followed by "# reason". Blank lines and # lines are ignored.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var vacuousMarker = regexp.MustCompile(`//\s*vacuous:\s*\S`)

// Finding identifies one assert-nothing test.
type Finding struct {
	Path string
	Name string
	Line int
}

func (f Finding) key() string { return f.Path + " " + f.Name }

// Scan parses every *_test.go under root and returns the vacuous tests.
func Scan(root string) ([]Finding, error) {
	var out []Finding
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "node_modules", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		fs, err := FindVacuous(filepath.ToSlash(rel), src)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, fs...)
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].key() < out[j].key() })
	return out, err
}

// FindVacuous returns the unmarked assert-nothing tests in one Go source file.
func FindVacuous(name string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []Finding
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || fn.Recv != nil || !isTestFunc(fn) {
			continue
		}
		if hasMarker(fset, file, fn) || asserts(fn) {
			continue
		}
		out = append(out, Finding{Path: name, Name: fn.Name.Name, Line: fset.Position(fn.Pos()).Line})
	}
	return out, nil
}

func isTestFunc(fn *ast.FuncDecl) bool {
	n := fn.Name.Name
	if !strings.HasPrefix(n, "Test") || (len(n) > 4 && n[4] >= 'a' && n[4] <= 'z') {
		return false
	}
	// Only `func TestXxx(t *testing.T)` is run by go test; a *testing.B or
	// testing.TB parameter is a wrong signature the test binary never
	// executes, so it is out of this gate's scope.
	if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	f := fn.Type.Params.List[0]
	if len(f.Names) != 1 {
		return false
	}
	star, ok := f.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == "testing" && sel.Sel.Name == "T"
}

// testingParams returns the names of *testing.T / *testing.B / testing.TB params.
func testingParams(ft *ast.FuncType) []string {
	var names []string
	if ft.Params == nil {
		return nil
	}
	for _, f := range ft.Params.List {
		var typ ast.Expr = f.Type
		if star, ok := typ.(*ast.StarExpr); ok {
			typ = star.X
		}
		sel, ok := typ.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "testing" {
			continue
		}
		if sel.Sel.Name != "T" && sel.Sel.Name != "TB" && sel.Sel.Name != "B" {
			continue
		}
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
	}
	return names
}

func hasMarker(fset *token.FileSet, file *ast.File, fn *ast.FuncDecl) bool {
	start, end := fn.Pos(), fn.End()
	if fn.Doc != nil {
		start = fn.Doc.Pos()
	}
	for _, cg := range file.Comments {
		if cg.End() < start || cg.Pos() > end {
			continue
		}
		for _, c := range cg.List {
			if vacuousMarker.MatchString(c.Text) {
				return true
			}
		}
	}
	return false
}

// asserts reports whether the function can fail: a t.Error*/Fatal*/Fail* call,
// or any call that receives a testing handle (an assert helper). Closures are
// included, with their own handle names.
func asserts(fn *ast.FuncDecl) bool {
	handles := map[string]bool{}
	for _, n := range testingParams(fn.Type) {
		handles[n] = true
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			for _, h := range testingParams(lit.Type) {
				handles[h] = true
			}
		}
		return true
	})
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && handles[id.Name] {
				m := sel.Sel.Name
				if strings.HasPrefix(m, "Error") || strings.HasPrefix(m, "Fatal") || strings.HasPrefix(m, "Fail") {
					found = true
					return false
				}
			}
		}
		for _, a := range call.Args {
			if id, ok := a.(*ast.Ident); ok && handles[id.Name] {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

// ReadBaseline parses the baseline into a set of "<path> <TestName>" keys.
func ReadBaseline(r io.Reader) (map[string]bool, error) {
	set := map[string]bool{}
	sc := bufio.NewScanner(r)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.Index(line, "#"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, fmt.Errorf("baseline line %d: want \"<path> <TestName>\", got %q", n, sc.Text())
		}
		k := f[0] + " " + f[1]
		if set[k] {
			return nil, fmt.Errorf("baseline line %d: duplicate entry %s", n, k)
		}
		set[k] = true
	}
	return set, sc.Err()
}

// Evaluate splits findings into new violations and stale baseline keys.
func Evaluate(found []Finding, base map[string]bool) (fresh []Finding, stale []string) {
	seen := map[string]bool{}
	for _, f := range found {
		seen[f.key()] = true
		if !base[f.key()] {
			fresh = append(fresh, f)
		}
	}
	for k := range base {
		if !seen[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(stale)
	return fresh, stale
}

func main() {
	os.Exit(run(os.Args[1:]))
}

// run is main's body, split out so the gate's own tests can drive every exit
// path in-process (the cmd/flue-fixture shape: main() stays the single
// statement the package's tests do not execute). The exit codes keep their
// meaning: 0 green, 1 new assert-nothing test, 2 unusable input.
func run(args []string) int {
	flags := flag.NewFlagSet("check-vacuous-tests", flag.ContinueOnError)
	baseline := flags.String("baseline", ".vacuous-tests-baseline.txt", "baseline file")
	write := flags.Bool("write", false, "rewrite the baseline from current findings (seeding only)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	root := "."
	if flags.NArg() > 0 {
		root = flags.Arg(0)
	}
	found, err := Scan(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "::error::", err)
		return 2
	}
	if *write {
		var b strings.Builder
		b.WriteString("# Grandfathered assert-nothing tests (hivecommons/hive#28798). The list may only shrink:\n")
		b.WriteString("# fix the test (make it fail when the code breaks) and delete its line, or mark a\n")
		b.WriteString("# deliberate smoke test with `// vacuous: <reason>` in the function instead.\n")
		for _, f := range found {
			fmt.Fprintf(&b, "%s %s\n", f.Path, f.Name)
		}
		if err := os.WriteFile(*baseline, []byte(b.String()), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "::error::", err)
			return 2
		}
		fmt.Printf("wrote %d entries to %s\n", len(found), *baseline)
		return 0
	}
	fh, err := os.Open(*baseline)
	if err != nil {
		fmt.Fprintln(os.Stderr, "::error::", err)
		return 2
	}
	base, err := ReadBaseline(fh)
	fh.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "::error::", err)
		return 2
	}
	fresh, stale := Evaluate(found, base)
	for _, k := range stale {
		fmt.Printf("::notice::baseline entry %q no longer matches a vacuous test; delete its line to lower the ratchet\n", k)
	}
	for _, f := range fresh {
		fmt.Printf("::error file=src/%s,line=%d::%s asserts nothing: it has no t.Error*/t.Fatal*/t.Fail* call and passes t to no helper. Make it fail when the behavior breaks, or add `// vacuous: <reason>` if that is deliberate (#28798)\n", f.Path, f.Line, f.Name)
	}
	if len(fresh) > 0 {
		return 1
	}
	fmt.Printf("ok: %d grandfathered, 0 new assert-nothing tests\n", len(base))
	return 0
}
