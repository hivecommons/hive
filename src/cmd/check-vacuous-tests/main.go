// Command check-vacuous-tests is the ratchet gate for tests that assert
// nothing (hivecommons/hive#28798).
//
// A `func TestXxx(t *testing.T)` whose body (closures included) makes no
// t.Error*/t.Fatal*/t.Fail* call and passes no testing handle to a helper that
// can fail reports green whatever the code under test does. A helper of the
// test's own directory is read, transitively, for a failure call; one the gate
// cannot read (another package's, a method, a closure) is assumed to assert;
// one whose doc comment carries `// setup-only: <reason>` never counts, for
// harness helpers whose t.Fatal fires only when the fixture itself breaks
// (hivecommons/hive#29365). The gate flags every such function unless it is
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

var (
	vacuousMarker   = regexp.MustCompile(`//\s*vacuous:\s*\S`)
	setupOnlyMarker = regexp.MustCompile(`(?m)^\s*setup-only:\s*\S`)
)

// Finding identifies one assert-nothing test.
type Finding struct {
	Path string
	Name string
	Line int
}

func (f Finding) key() string { return f.Path + " " + f.Name }

// Scan parses every *_test.go under root and returns the vacuous tests. Each
// directory is one resolution scope: a helper a test passes t to is looked up
// among the top-level functions of every .go file in the test's directory.
func Scan(root string) ([]Finding, error) {
	dirs := map[string][]string{}
	var order []string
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
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		dir := filepath.Dir(p)
		if _, ok := dirs[dir]; !ok {
			order = append(order, dir)
		}
		dirs[dir] = append(dirs[dir], p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []Finding
	for _, dir := range order {
		var srcs []sourceFile
		for _, p := range dirs[dir] {
			src, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			rel, _ := filepath.Rel(root, p)
			srcs = append(srcs, sourceFile{name: filepath.ToSlash(rel), src: src})
		}
		fs, err := findVacuousDir(srcs)
		if err != nil {
			return nil, err
		}
		out = append(out, fs...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key() < out[j].key() })
	return out, nil
}

type sourceFile struct {
	name string
	src  []byte
}

// FindVacuous returns the unmarked assert-nothing tests in one Go source file,
// resolving helpers among that file's own top-level functions.
func FindVacuous(name string, src []byte) ([]Finding, error) {
	return findVacuousDir([]sourceFile{{name: name, src: src}})
}

// findVacuousDir checks the tests of one directory's files. Non-test files
// only contribute helper declarations; a file that does not parse is an error
// only when it is a _test.go file the gate must read.
func findVacuousDir(srcs []sourceFile) ([]Finding, error) {
	fset := token.NewFileSet()
	c := newChecker()
	type parsed struct {
		name string
		file *ast.File
	}
	var tests []parsed
	for _, s := range srcs {
		file, err := parser.ParseFile(fset, s.name, s.src, parser.ParseComments)
		isTest := strings.HasSuffix(s.name, "_test.go")
		if err != nil {
			if isTest {
				return nil, fmt.Errorf("%s: %w", s.name, err)
			}
			continue
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Body != nil {
				c.funcs[fn.Name.Name] = append(c.funcs[fn.Name.Name], fn)
				c.pkg[fn] = file.Name.Name
			}
		}
		if isTest {
			tests = append(tests, parsed{s.name, file})
		}
	}
	var out []Finding
	for _, t := range tests {
		for _, decl := range t.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Recv != nil || !isTestFunc(fn) {
				continue
			}
			if hasMarker(fset, t.file, fn) || c.asserts(t.file.Name.Name, fn.Type, fn.Body) {
				continue
			}
			out = append(out, Finding{Path: t.name, Name: fn.Name.Name, Line: fset.Position(fn.Pos()).Line})
		}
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

// checker decides whether a function body can fail its test. It resolves the
// helpers a testing handle is handed to among one directory's top-level
// functions, so a setup helper that only calls t.Helper/t.Cleanup no longer
// stands in for an assertion (hivecommons/hive#29365).
type checker struct {
	funcs map[string][]*ast.FuncDecl
	pkg   map[*ast.FuncDecl]string
	memo  map[*ast.FuncDecl]int
	// sawCycle is set while judging a helper that reached one still active.
	sawCycle bool
}

const (
	memoActive = iota + 1
	memoNo
	memoYes
)

func newChecker() *checker {
	return &checker{
		funcs: map[string][]*ast.FuncDecl{},
		pkg:   map[*ast.FuncDecl]string{},
		memo:  map[*ast.FuncDecl]int{},
	}
}

// resolve finds the top-level function a bare identifier names, preferring a
// declaration in the caller's own package (an external x_test package shares
// the directory with x). It returns nil for anything else: a local variable,
// a builtin, a function of another directory.
func (c *checker) resolve(pkg, name string) *ast.FuncDecl {
	cands := c.funcs[name]
	for _, fn := range cands {
		if c.pkg[fn] == pkg {
			return fn
		}
	}
	if len(cands) > 0 {
		return cands[0]
	}
	return nil
}

// helperFails reports whether a resolved helper can fail the test that calls
// it, judged by the same rules as a test body. A helper whose doc comment
// carries `// setup-only: <reason>` never counts: it fails only when the test
// harness itself breaks, never on a production regression. A call back into a
// helper still being judged (recursion) counts as not failing; a "no" reached
// that way is not remembered, since the helper on the cycle may yet fail.
func (c *checker) helperFails(fn *ast.FuncDecl) bool {
	switch c.memo[fn] {
	case memoActive:
		c.sawCycle = true
		return false
	case memoNo:
		return false
	case memoYes:
		return true
	}
	if fn.Doc != nil && setupOnlyMarker.MatchString(fn.Doc.Text()) {
		c.memo[fn] = memoNo
		return false
	}
	outer := c.sawCycle
	c.sawCycle = false
	c.memo[fn] = memoActive
	fails := c.asserts(c.pkg[fn], fn.Type, fn.Body)
	switch {
	case fails:
		c.memo[fn] = memoYes
	case c.sawCycle:
		delete(c.memo, fn)
	default:
		c.memo[fn] = memoNo
	}
	c.sawCycle = outer || c.sawCycle
	return fails
}

// asserts reports whether a body can fail: it names t.Error*/Fatal*/Fail* on
// a testing handle (a call or a method value), hands a handle to a call whose
// callee is not a same-directory function (another package's assert helper, a
// method, a closure: assumed to assert), hands it to a same-directory helper
// that itself asserts, or lets the handle escape into a value (a struct field,
// a return, a channel send) whose later use the gate cannot follow. Closures
// are included, with their own handle names.
func (c *checker) asserts(pkg string, ft *ast.FuncType, body *ast.BlockStmt) bool {
	handles := map[string]bool{}
	params := map[*ast.Ident]bool{}
	addParams := func(ft *ast.FuncType) {
		for _, n := range testingParams(ft) {
			handles[n] = true
		}
		if ft.Params != nil {
			for _, f := range ft.Params.List {
				for _, n := range f.Names {
					params[n] = true
				}
			}
		}
	}
	addParams(ft)
	ast.Inspect(body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			addParams(lit.Type)
		}
		return true
	})
	isHandle := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && handles[id.Name]
	}

	// Every handle identifier must be accounted for: as the receiver of a
	// selector, as a call argument judged below, or as a blank assignment.
	// One that is not accounted for escapes, and an escaped handle may fail
	// the test later through code the gate does not read.
	accounted := map[*ast.Ident]bool{}
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch n := n.(type) {
		case *ast.SelectorExpr:
			accounted[n.Sel] = true // a field or method name, never the handle
			if id, ok := n.X.(*ast.Ident); ok && handles[id.Name] {
				accounted[id] = true
				m := n.Sel.Name
				if strings.HasPrefix(m, "Error") || strings.HasPrefix(m, "Fatal") || strings.HasPrefix(m, "Fail") {
					found = true
					return false
				}
			}
		case *ast.AssignStmt:
			for i, rhs := range n.Rhs {
				if i < len(n.Lhs) && isHandle(rhs) {
					if l, ok := n.Lhs[i].(*ast.Ident); ok && l.Name == "_" {
						accounted[rhs.(*ast.Ident)] = true
					}
				}
			}
		case *ast.CallExpr:
			var callee *ast.FuncDecl
			if id, ok := n.Fun.(*ast.Ident); ok {
				callee = c.resolve(pkg, id.Name)
			}
			for _, a := range n.Args {
				id, ok := a.(*ast.Ident)
				if !ok {
					continue
				}
				if handles[id.Name] {
					accounted[id] = true
					if callee == nil || c.helperFails(callee) {
						found = true
						return false
					}
					continue
				}
				// A same-directory function passed by name (t.Run("x",
				// subtest)) is judged like a helper the handle is given to.
				if fn := c.resolve(pkg, id.Name); fn != nil && len(testingParams(fn.Type)) > 0 && c.helperFails(fn) {
					found = true
					return false
				}
			}
		}
		return true
	})
	if found {
		return true
	}
	escaped := false
	ast.Inspect(body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && handles[id.Name] && !accounted[id] && !params[id] {
			escaped = true
		}
		return !escaped
	})
	return escaped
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
		fmt.Printf("::error file=src/%s,line=%d::%s asserts nothing: it has no t.Error*/t.Fatal*/t.Fail* call and passes t to no helper that can fail (a same-directory helper with no failure call, or one marked `// setup-only:`, does not count). Make it fail when the behavior breaks, or add `// vacuous: <reason>` if that is deliberate (#28798, #29365)\n", f.Path, f.Line, f.Name)
	}
	if len(fresh) > 0 {
		return 1
	}
	fmt.Printf("ok: %d grandfathered, 0 new assert-nothing tests\n", len(base))
	return 0
}
