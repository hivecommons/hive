package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func names(fs []Finding) []string {
	var n []string
	for _, f := range fs {
		n = append(n, f.Name)
	}
	return n
}

func TestFindVacuous(t *testing.T) {
	src := `package x
import "testing"
func assertOK(t *testing.T) { t.Helper(); t.Error("x") }
func TestEmpty(t *testing.T) {}
func TestDiscard(t *testing.T) { _ = 1; t.Logf("x") }
func TestErr(t *testing.T) { t.Errorf("x") }
func TestFatalF(t *testing.T) { t.Fatal("x") }
func TestHelper(t *testing.T) { assertOK(t) }
func TestSub(t *testing.T) { t.Run("a", func(t *testing.T) { t.Error("x") }) }
func TestSubEmpty(t *testing.T) { t.Run("a", func(tt *testing.T) { _ = 1 }) }
// TestDoc is deliberate.
// vacuous: race-detector smoke test
func TestDoc(t *testing.T) {}
func TestInline(t *testing.T) {
	// vacuous: panic contract
}
func TestBench(b *testing.B) {}
func Testlower(t *testing.T) {}
func helper(t *testing.T) {}
`
	got, err := FindVacuous("x_test.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "TestEmpty,TestDiscard,TestSubEmpty"
	if g := strings.Join(names(got), ","); g != want {
		t.Fatalf("findings = %s, want %s", g, want)
	}
}

// TestFindVacuousResolvesHelpers pins #29365: a call that hands t to a helper
// counts as an assertion only when that helper can fail the test. A helper of
// the same directory is read (transitively); one the gate cannot read is
// assumed to assert; a `setup-only:` helper never counts.
func TestFindVacuousResolvesHelpers(t *testing.T) {
	src := `package x
import "testing"
func setup(t *testing.T) { t.Helper(); t.Cleanup(func() {}) }
func check(t *testing.T) { t.Helper(); t.Errorf("x") }
func viaCheck(t testing.TB) { t.Helper(); check(t) }
func viaSetup(t *testing.T) { setup(t) }
// harness fails only when the fixture cannot be built.
//
// setup-only: harness breakage, never a production regression
func harness(t *testing.T) { t.Fatal("broken fixture") }
func loopA(t *testing.T) { loopB(t) }
func loopB(t *testing.T) { loopA(t) }
func cycA(t *testing.T) { cycB(t); t.Fatal("x") }
func cycB(t *testing.T) { cycA(t) }
type h struct{ t *testing.T }
func newH(t *testing.T) *h { return &h{t: t} }
func logTo(t *testing.T) func(string, ...any) { return t.Fatalf }
func subtest(t *testing.T) { t.Error("x") }
func TestSetupOnly(t *testing.T) { setup(t) }
func TestTransitiveSetup(t *testing.T) { viaSetup(t) }
func TestDirect(t *testing.T) { setup(t); check(t) }
func TestTransitive(t *testing.T) { viaCheck(t) }
func TestMarkedHarness(t *testing.T) { harness(t) }
func TestCycle(t *testing.T) { loopA(t) }
func TestCycleEntry(t *testing.T) { cycA(t) }
func TestCycleInner(t *testing.T) { cycB(t) }
func TestOtherPackage(t *testing.T) { require.NoError(t, nil) }
func TestMethod(t *testing.T) { var v h; v.check(t) }
func TestClosureVar(t *testing.T) { f := func(t *testing.T) {}; f(t) }
func TestEscapesViaHelper(t *testing.T) { _ = newH(t) }
func TestEscapesInLiteral(t *testing.T) { _ = h{t: t} }
func TestMethodValue(t *testing.T) { _ = logTo(t); fail := t.Fatalf; _ = fail }
func TestNamedSubtest(t *testing.T) { t.Run("a", subtest) }
func TestNamedSetupSubtest(t *testing.T) { t.Run("a", setup) }
func TestBlank(t *testing.T) { _ = t }
`
	got, err := FindVacuous("helpers_test.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "TestSetupOnly,TestTransitiveSetup,TestMarkedHarness,TestCycle,TestNamedSetupSubtest,TestBlank"
	if g := strings.Join(names(got), ","); g != want {
		t.Fatalf("findings = %s, want %s", g, want)
	}
}

// TestScanResolvesHelpersAcrossTheDirectory covers the resolution scope: a
// helper declared in another file of the same directory, test or not, is
// read; one in another directory is not in scope, so a same-named function
// there cannot vouch for a test; a non-test file that does not parse only
// drops its helpers.
func TestScanResolvesHelpersAcrossTheDirectory(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a/helpers_test.go": "package a\nimport \"testing\"\nfunc setup(t *testing.T) { t.Helper() }\n",
		"a/assert.go":       "package a\nimport \"testing\"\nfunc Check(t testing.TB) { t.Fatal(\"x\") }\n",
		"a/broken.go":       "package a\nfunc (",
		"a/a_test.go":       "package a\nimport \"testing\"\nfunc TestSetup(t *testing.T) { setup(t) }\nfunc TestCheck(t *testing.T) { Check(t) }\n",
		"a/ext_test.go":     "package a_test\nimport \"testing\"\nfunc TestExtCheck(t *testing.T) { Check(t) }\n",
		"b/b_test.go":       "package b\nimport \"testing\"\nfunc Check(t *testing.T) {}\nfunc TestLocal(t *testing.T) { Check(t) }\n",
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, f := range got {
		keys = append(keys, f.key())
	}
	want := "a/a_test.go TestSetup,b/b_test.go TestLocal"
	if g := strings.Join(keys, ","); g != want {
		t.Fatalf("findings = %s, want %s", g, want)
	}
}

func TestEvaluate(t *testing.T) {
	found := []Finding{{Path: "a_test.go", Name: "TestA"}, {Path: "b_test.go", Name: "TestB"}}
	base, err := ReadBaseline(strings.NewReader("# c\na_test.go TestA # why\nold_test.go TestOld\n"))
	if err != nil {
		t.Fatal(err)
	}
	fresh, stale := Evaluate(found, base)
	if len(fresh) != 1 || fresh[0].Name != "TestB" {
		t.Fatalf("fresh = %v, want only TestB", fresh)
	}
	if len(stale) != 1 || stale[0] != "old_test.go TestOld" {
		t.Fatalf("stale = %v", stale)
	}
}

func TestReadBaselineRejectsMalformed(t *testing.T) {
	if _, err := ReadBaseline(strings.NewReader("only-one-field\n")); err == nil {
		t.Fatal("want error for malformed line")
	}
	if _, err := ReadBaseline(strings.NewReader("a TestA\na TestA\n")); err == nil {
		t.Fatal("want error for duplicate line")
	}
}

// TestFindVacuousIgnoresWrongSignatures covers the declarations the gate is
// deliberately not about: only `func TestXxx(t *testing.T)` is a test go test
// runs, and a bodiless declaration is an assembly stub, not a test body.
func TestFindVacuousIgnoresWrongSignatures(t *testing.T) {
	src := `package x
import "testing"
var _ = 1
func (r T) TestMethod(t *testing.T) {}
func TestAsm(t *testing.T)
func TestNoParams() {}
func TestExtraParam(t *testing.T, x int) {}
func TestTwoNames(t, u *testing.T) {}
func TestValue(t testing.T) {}
func TestDoublePtr(t **testing.T) {}
func TestF(t *testing.F) {}
func TestFoo(t *foo.T) {}
`
	got, err := FindVacuous("sig_test.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("findings = %v, want none: go test never runs these signatures", names(got))
	}
}

// TestFindVacuousMarkerScope pins where a `// vacuous:` marker counts: inside
// the function's own span (doc comment or body), not after its closing brace.
func TestFindVacuousMarkerScope(t *testing.T) {
	src := `package x
import "testing"
func TestInside(t *testing.T) {}
// vacuous: this is the doc of the next function, not a marker for TestInside
func TestDoc(t *testing.T) {}
func TestTrail(t *testing.T) {
} // vacuous: after the closing brace, so it does not mark either
func TestOutside(t *testing.T) { t.Errorf("x") }
`
	got, err := FindVacuous("marker_test.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "TestInside,TestTrail"
	if g := strings.Join(names(got), ","); g != want {
		t.Fatalf("findings = %s, want %s", g, want)
	}
}

// TestFindVacuousClosureHandles covers the testing handles a closure can
// carry: *testing.B and testing.TB params are collected like *testing.T, and
// a non-testing parameter is not a handle at all.
func TestFindVacuousClosureHandles(t *testing.T) {
	src := `package x
import "testing"
func TestBErr(t *testing.T) { t.Run("a", func(b *testing.B) { b.Error("x") }) }
func TestTBFatal(t *testing.T) { t.Run("a", func(tb testing.TB) { tb.Fatal("x") }) }
func TestTwoHandleClosure(t *testing.T) { t.Run("a", func(x, y *testing.T) { y.Errorf("x") }) }
func TestBEmpty(t *testing.T) { t.Run("a", func(b *testing.B) { _ = b }) }
func TestTBEmpty(t *testing.T) { t.Run("a", func(tb testing.TB) { _ = tb }) }
func TestOtherHandle(t *testing.T) { t.Run("a", func(f *foo.Bar) { _ = f }) }
`
	got, err := FindVacuous("closures_test.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := "TestBEmpty,TestTBEmpty,TestOtherHandle"
	if g := strings.Join(names(got), ","); g != want {
		t.Fatalf("findings = %s, want %s", g, want)
	}
}

func TestFindVacuousParseError(t *testing.T) {
	if _, err := FindVacuous("bad_test.go", []byte("package x\nfunc (")); err == nil {
		t.Fatal("want parse error")
	}
}

func TestScan(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a/x_test.go":                 "package a\nimport \"testing\"\nfunc TestVac(t *testing.T) {}\n",
		"a/keep_test.go":              "package a\nimport \"testing\"\nfunc TestGood(t *testing.T) { t.Error(\"x\") }\n",
		"a/plain.go":                  "package a\n",
		"a/testdata/skip_test.go":     "package td\nimport \"testing\"\nfunc TestSkip(t *testing.T) {}\n",
		"a/vendor/skip_test.go":       "package v\nimport \"testing\"\nfunc TestSkip(t *testing.T) {}\n",
		"b/node_modules/skip_test.go": "package n\nimport \"testing\"\nfunc TestSkip(t *testing.T) {}\n",
		"b/.git/skip_test.go":         "package g\nimport \"testing\"\nfunc TestSkip(t *testing.T) {}\n",
		"deep/nest/m_test.go":         "package nest\nimport \"testing\"\nfunc TestDeep(t *testing.T) {}\n",
	}
	for rel, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, f := range got {
		keys = append(keys, f.key())
	}
	want := "a/x_test.go TestVac,deep/nest/m_test.go TestDeep"
	if g := strings.Join(keys, ","); g != want {
		t.Fatalf("findings = %s, want %s", g, want)
	}
}

func TestScanErrors(t *testing.T) {
	if _, err := Scan(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("want error for a missing root")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad_test.go"), []byte("package x\nfunc ("), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Scan(dir); err == nil {
		t.Fatal("want error for an unparsable _test.go")
	}
}

// gateTree writes a one-vacuous-test tree for the run() tests: TestVac
// asserts nothing, TestGood does.
func gateTree(t *testing.T) string {
	root := filepath.Join(t.TempDir(), "tree")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	src := "package tree\nimport \"testing\"\nfunc TestVac(t *testing.T) {}\nfunc TestGood(t *testing.T) { t.Error(\"x\") }\n"
	if err := os.WriteFile(filepath.Join(root, "tree_test.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRunGate(t *testing.T) {
	root := gateTree(t)
	dir := t.TempDir()
	base := filepath.Join(dir, "base.txt")

	if err := os.WriteFile(base, []byte("# empty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"-baseline", base, root}); code != 1 {
		t.Fatalf("exit = %d, want 1 for a new assert-nothing test", code)
	}
	if err := os.WriteFile(base, []byte("tree_test.go TestVac\ngone_test.go TestGone\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"-baseline", base, root}); code != 0 {
		t.Fatalf("exit = %d, want 0 when every finding is grandfathered", code)
	}
	if code := run([]string{"-baseline", filepath.Join(dir, "nope.txt"), root}); code != 2 {
		t.Fatalf("exit = %d, want 2 for a missing baseline", code)
	}
	if err := os.WriteFile(base, []byte("one-field\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"-baseline", base, root}); code != 2 {
		t.Fatalf("exit = %d, want 2 for a malformed baseline", code)
	}
	if code := run([]string{"-baseline", base, filepath.Join(dir, "missing")}); code != 2 {
		t.Fatalf("exit = %d, want 2 for a scan error", code)
	}
	if code := run([]string{"-bogus", root}); code != 2 {
		t.Fatalf("exit = %d, want 2 for a bad flag", code)
	}
}

func TestRunWrite(t *testing.T) {
	root := gateTree(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "seeded.txt")
	if code := run([]string{"-write", "-baseline", out, root}); code != 0 {
		t.Fatalf("exit = %d, want 0 for -write", code)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.HasPrefix(s, "# Grandfathered assert-nothing tests") {
		t.Fatalf("seeded baseline lost its header: %q", s)
	}
	if !strings.Contains(s, "tree_test.go TestVac\n") || strings.Contains(s, "TestGood") {
		t.Fatalf("seeded baseline must list the current findings and only those, got %q", s)
	}
	if code := run([]string{"-baseline", out, root}); code != 0 {
		t.Fatalf("exit = %d, want 0 when the seeded baseline gates its own tree", code)
	}
	if code := run([]string{"-write", "-baseline", filepath.Join(dir, "no-dir", "b.txt"), root}); code != 2 {
		t.Fatalf("exit = %d, want 2 when the baseline cannot be written", code)
	}
}

// TestRunDefaultRootIsPackageDir covers the no-positional-argument form: under
// go test the working directory is this package's directory, whose tests all
// assert, so an empty baseline passes without touching the repository tree.
func TestRunDefaultRootIsPackageDir(t *testing.T) {
	base := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(base, []byte("# none yet\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"-baseline", base}); code != 0 {
		t.Fatalf("exit = %d, want 0: this package's own tests all assert", code)
	}
}
